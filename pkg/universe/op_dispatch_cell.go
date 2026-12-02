package universe

import (
	"errors"
	"fmt"
	"reflect"

	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/ops"
)

// DispatchCellRoutedOp resolves the player's authoritative cell on this
// process and schedules the handler on that cell's engine via
// engine.RunOnLoop. The handler runs synchronously on the loop goroutine
// (so it has safe ECS access); the response frame is encoded and sent via
// the cell engine's connection manager after the handler returns.
//
// The cell engine's ConnMgr is the host's VirtualConnManager, on a remote
// host and in the `all` preset alike, so the response is wrapped in a
// MeshFrame.ClientFrame and forwarded to the originating gateway over its
// mesh transport.
//
// Returns nil on successful scheduling (response is sent asynchronously).
// Returns a non-nil OperationError frame synchronously when:
//   - The OpContext has no username (caller is unauthenticated)
//   - No active session exists for that username on this process
//     (player is offline, on a remote host's cell, or hasn't completed
//     auth yet)
//   - The named cell isn't owned by this process (transient — split /
//     merge / migrate may have moved it; the client should retry)
//
// A request body the decoder refuses is answered ASYNCHRONOUSLY, from inside
// the loop job, with OperationError{opErrorDecodeFailed} — it is found on the
// loop goroutine, after this function has already returned nil.
//
// Every accepted request is answered exactly once (endstate §4.5). The loop
// job settles through SubmitLoopJob's settle callback: when the cell stops,
// or merges or migrates away, before the job's tick, the queue fails it with
// engine.ErrCellStopped and the request is answered with
// OperationError{opErrorCellStopped}; a job that panicked is answered with
// opErrorHandlerFailed. A cell already stopped when the request arrives is
// refused synchronously with opErrorCellStopped. A cell that has not started
// yet accepts the request and runs it once it does.
//
// Implements universe.CellOpRouter for *Process. Wired into
// DispatchTypedOpInbound by Process.installTypedOpDispatch when the
// router goroutine starts.
func (p *Process) DispatchCellRoutedOp(
	reqType reflect.Type,
	resTypeID uint32,
	requestID uint64,
	body []byte,
	handler any,
	ctx *ops.OpContext,
) []byte {
	// The OpRouter drains this host's VirtualConnManager, so ctx.ConnID is a
	// host-local ID, and the session the gateway assigned under it names the
	// player. That identity wins over the router's own connID→username map,
	// which is keyed by whatever IDs a game chose to fill it with.
	if p.vcm != nil {
		if username := p.vcm.Username(ctx.ConnID); username != "" {
			ctx.Username = username
		}
	}
	if ctx.Username == "" {
		return encodeOpError(p.Wire(), requestID, opErrorHandlerFailed,
			fmt.Sprintf("op %s: unauthenticated session", reqType.String()))
	}

	cellID, ok := p.findActiveUserCell(ctx.Username)
	if !ok {
		return encodeOpError(p.Wire(), requestID, opErrorHandlerFailed,
			fmt.Sprintf("op %s: no active cell for user %q on this process",
				reqType.String(), ctx.Username))
	}
	cell := p.CellByID(cellID)
	if cell == nil {
		return encodeOpError(p.Wire(), requestID, opErrorHandlerFailed,
			fmt.Sprintf("op %s: cell %s not owned by this process",
				reqType.String(), cellID))
	}
	if cell.Stage == nil || cell.Stage.eng == nil {
		return encodeOpError(p.Wire(), requestID, opErrorHandlerFailed,
			fmt.Sprintf("op %s: cell %s has no engine",
				reqType.String(), cellID))
	}

	eng := cell.Stage.eng
	connID := ctx.ConnID
	// Resolve the profile off-loop: the closure below runs on the cell
	// goroutine and p.wireLimits is frozen at New(), but reading it here keeps
	// the loop job's captures to plain values.
	lim := p.clientWireLimits()

	// Schedule the handler on the cell engine loop. SubmitLoopJob is
	// fire-and-forget — the typed-op poll goroutine returns immediately
	// and the response frame is sent inside the closure once the handler
	// runs on the loop goroutine. RunOnLoop's blocking variant would
	// stall the poll goroutine for ~50ms (one tick) which would back up
	// every other op for that connection.
	// Stash the cell's Stage on the OpContext bag so handlers can reach
	// it via OpContextStage(ctx) without threading another argument
	// through the typed-op signature. See pkg/universe/op_dispatch_cell.go
	// (this file) for the contract; mmokit re-exports the helper.
	ctx.Bag().Store(opContextStageKey, cell.Stage)

	// settle answers a request whose job did not send its own response: it
	// failed with the cell's stop (engine.ErrCellStopped) or panicked. A job
	// that ran to completion returns nil, having already answered. It runs
	// on the loop goroutine, or on whichever goroutine stopped the loop, and
	// only encodes and sends.
	settle := func(err error) {
		if err == nil {
			return
		}
		code := opErrorHandlerFailed
		if errors.Is(err, engine.ErrCellStopped) {
			code = opErrorCellStopped
		}
		frame := encodeOpError(p.Wire(), requestID, code,
			fmt.Sprintf("op %s: cell %s did not run it: %v", reqType.String(), cellID, err))
		if frame != nil && eng.ConnMgr != nil {
			eng.ConnMgr.SendReliable(connID, frame)
		}
	}

	submitErr := eng.SubmitLoopJob(func() error {
		// Decode the request on the loop goroutine. We could decode
		// off-loop and capture the *Req pointer, but reflection-based
		// decode is the same cost either way and keeping it on-loop
		// means no allocations escape across goroutines.
		reqPtr := reflect.New(reqType)
		// Strict, and under the client profile: this body came off a client
		// socket, so a trailing surplus is a type disagreement rather than an
		// appended blob. Same rule as the RouteGatewayLocal arm in
		// DispatchTypedOpInbound.
		decodeErr := ReflectUnmarshalStrict(cell.Stage, body, reqPtr.Interface(), lim)

		var respFrame []byte
		if decodeErr != nil {
			// Answer here rather than returning the error: a refused body
			// has its own code, opErrorDecodeFailed, and settle answers
			// only a job that never ran or panicked.
			respFrame = encodeOpError(p.Wire(), requestID, opErrorDecodeFailed,
				fmt.Sprintf("op %s: decode request: %v", reqType.String(), decodeErr))
		} else {
			handlerVal := reflect.ValueOf(handler)
			results := handlerVal.Call([]reflect.Value{reflect.ValueOf(ctx), reqPtr})

			resPtr := results[0]
			errVal := results[1]

			if !errVal.IsNil() {
				respFrame = encodeOpError(p.Wire(), requestID, opErrorHandlerFailed,
					errVal.Interface().(error).Error())
			} else if resPtr.IsNil() {
				respFrame = EncodeTypedOpFrame(resTypeID, requestID, nil)
			} else if resBody, mErr := ReflectMarshal(resPtr.Interface()); mErr != nil {
				// Handler succeeded but its response does not fit the wire; answer
				// with a typed error so the client's requestID is not left pending.
				respFrame = encodeOpError(p.Wire(), requestID, opErrorHandlerFailed,
					fmt.Sprintf("encode response: %v", mErr))
			} else {
				respFrame = EncodeTypedOpFrame(resTypeID, requestID, resBody)
			}
		}

		if respFrame == nil {
			// MakeOperationErrorBody unwired — universe-only test path.
			// Drop silently; tests with real wiring will hit the success
			// branch above.
			return nil
		}
		if eng.ConnMgr != nil {
			eng.ConnMgr.SendReliable(connID, respFrame)
		}
		return nil
	}, settle)

	if submitErr != nil {
		// The handler did not run and will not run. Surface it as an
		// OperationError so the client does not hang on a pending promise.
		// The two causes get different codes: a full queue is backpressure
		// and retryable as is, a stopped cell means the client should
		// re-resolve it.
		code := opErrorHandlerFailed
		if errors.Is(submitErr, engine.ErrCellStopped) {
			code = opErrorCellStopped
		}
		return encodeOpError(p.Wire(), requestID, code,
			fmt.Sprintf("op %s: cell %s not dispatched: %v",
				reqType.String(), cellID, submitErr))
	}

	// Successful async dispatch — the job or settle sends the response.
	return nil
}

// opContextStageKeyType is a private type used as the bag key for the
// OpContext-stashed *Stage so handler code can recover it via
// OpContextStage(ctx). Using a unique unexported type avoids collisions
// with any other key strings callers might try.
type opContextStageKeyType struct{}

var opContextStageKey = opContextStageKeyType{}

// OpContextStage returns the *Stage stashed on the OpContext by
// Process.DispatchCellRoutedOp. Returns nil when the OpContext was not
// produced by the cell-routed dispatch path (e.g. RouteGatewayLocal ops,
// tests). RoutePlayerCell handlers can rely on a non-nil return.
func OpContextStage(ctx *ops.OpContext) *Stage {
	if ctx == nil {
		return nil
	}
	v, ok := ctx.Bag().Load(opContextStageKey)
	if !ok {
		return nil
	}
	stage, _ := v.(*Stage)
	return stage
}

// findActiveUserCell looks up the active session's cell for username on
// this process. Returns ("", false) when the user has no active session
// here (either offline globally, or routed to a remote host in
// distributed mode).
func (p *Process) findActiveUserCell(username string) (MeshCellID, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	loc := p.players[username]
	if loc == nil || !loc.Active {
		return "", false
	}
	if loc.CellID == "" {
		return "", false
	}
	return loc.CellID, true
}
