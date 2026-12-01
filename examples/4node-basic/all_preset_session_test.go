package main

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mmokit/mmokit"
	pkguniverse "github.com/mmokit/mmokit/pkg/universe"
)

// whoAmIRequest is a RoutePlayerCell op whose handler answers with the
// identity the framework dispatched it under, so a client can tell whose
// session its request ran in.
type whoAmIRequest struct {
	Nonce uint32
}

type whoAmIResponse struct {
	Username string
	Nonce    uint32
}

// TestAllPresetPlayerCellOpsStayWithTheirSession runs two players' cell-routed
// ops concurrently through an all-in-one process under both
// --inproc-transport values. The gateway forwards each op to the local host
// over the in-memory transport, the host dispatches it under the session its
// VirtualConnManager ID names, and the answer travels back to the gateway
// connection that sent it. Each player must get exactly its own answers, run
// under its own username: a request dispatched with another player's
// identity, or an answer delivered to the other player's socket, fails it.
func TestAllPresetPlayerCellOpsStayWithTheirSession(t *testing.T) {
	for _, transport := range []string{"direct", "mesh"} {
		t.Run(transport, func(t *testing.T) {
			process, base := startAllPreset(t, transport, func(p *mmokit.Process) {
				mmokit.RegisterOp[whoAmIRequest, whoAmIResponse](p, mmokit.RoutePlayerCell,
					func(ctx *mmokit.OpContext, req *whoAmIRequest) (*whoAmIResponse, error) {
						return &whoAmIResponse{Username: ctx.Username, Nonce: req.Nonce}, nil
					})
			})
			players := map[string]*chatClient{
				"alice": connectChatClient(t, process, base, "alice"),
				"bob":   connectChatClient(t, process, base, "bob"),
			}
			// A cell-routed op fails until the player is active on its cell;
			// the first success is the signal that it is.
			for name, c := range players {
				awaitPlayerCellOp(t, c, name)
			}

			const perPlayer = 20
			firstID := map[string]uint64{"alice": 1000, "bob": 2000}
			done := make(chan error, len(players))
			for name, c := range players {
				go func() {
					for i := range uint64(perPlayer) {
						if err := c.writeOp(firstID[name]+i, &whoAmIRequest{Nonce: uint32(firstID[name] + i)}); err != nil {
							done <- fmt.Errorf("%s: %w", name, err)
							return
						}
					}
					done <- nil
				}()
			}
			for range players {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			for name, c := range players {
				seen := make(map[uint64]bool, perPlayer)
				deadline := time.Now().Add(5 * time.Second)
				for len(seen) < perPlayer {
					reqID, resp, ok := c.readWhoAmI(t, deadline)
					if !ok {
						continue
					}
					if reqID < firstID[name] || reqID >= firstID[name]+perPlayer {
						t.Fatalf("%s received the answer to request %d, which it never sent", name, reqID)
					}
					if resp.Username != name || uint64(resp.Nonce) != reqID {
						t.Fatalf("%s's request %d ran as %q with nonce %d", name, reqID, resp.Username, resp.Nonce)
					}
					seen[reqID] = true
				}
			}
		})
	}
}

// awaitPlayerCellOp sends whoAmI until it succeeds.
func awaitPlayerCellOp(t *testing.T, c *chatClient, username string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	retry := time.NewTicker(20 * time.Millisecond)
	defer retry.Stop()
	for reqID := uint64(1); ; reqID++ {
		if err := c.writeOp(reqID, &whoAmIRequest{Nonce: uint32(reqID)}); err != nil {
			t.Fatal(err)
		}
		for {
			got, resp, ok := c.readWhoAmI(t, deadline)
			if got != reqID {
				continue
			}
			if ok {
				if resp.Username != username {
					t.Fatalf("%s's first cell op ran as %q", username, resp.Username)
				}
				return
			}
			break // an OperationError: the player is not active yet
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: cell-routed op never succeeded", username)
		}
		<-retry.C
	}
}

// writeOp writes one typed-op request frame on channel 0x01.
func (c *chatClient) writeOp(requestID uint64, req any) error {
	body, err := pkguniverse.ReflectMarshal(req)
	if err != nil {
		return err
	}
	frame := pkguniverse.EncodeTypedOpFrame(mmokit.TypeIDOf(reflect.TypeOf(req).Elem()), requestID, body)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.conn.Write(ctx, websocket.MessageBinary, frame)
}

// readWhoAmI reads op frames until one answers a request: ok reports whether
// it was a whoAmIResponse rather than an OperationError. Event frames are
// skipped.
func (c *chatClient) readWhoAmI(t *testing.T, deadline time.Time) (requestID uint64, resp whoAmIResponse, ok bool) {
	t.Helper()
	want := mmokit.TypeIDOf(reflect.TypeFor[whoAmIResponse]())
	for {
		frame := c.read(t, deadline, "a whoAmI answer")
		if len(frame) == 0 || frame[0] != 0x01 {
			continue
		}
		typeID, reqID, body, err := pkguniverse.DecodeTypedOpFrame(frame[1:])
		if err != nil {
			t.Fatal(err)
		}
		if typeID != want {
			return reqID, resp, false
		}
		if err := pkguniverse.ReflectUnmarshal(body, &resp); err != nil {
			t.Fatalf("decode whoAmIResponse: %v", err)
		}
		return reqID, resp, true
	}
}
