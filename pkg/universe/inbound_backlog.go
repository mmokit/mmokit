package universe

import "github.com/mmokit/mmokit/pkg/metrics"

// inboundBacklog is the receiving half of MOD-0.22's retained sends, for
// messages that reach a cell over a mesh.Transport: the in-memory one that
// carries the `all` preset's cell-to-cell traffic under
// --inproc-transport=mesh (MOD-2.4), and gRPC between hosts.
//
// A sender on the same process used to find the destination's full inbox
// itself and retain the message (retainedSends). Over a transport the sender
// sees only the link's queue, so a full inbox is discovered by the receiving
// goroutine instead (HostNetwork.routeInboundFrame, through
// Cell.deliverFromMesh). That goroutine serves every cell on the host: blocking
// it on one full inbox would stall the others, and dropping would lose control
// traffic. So the cell keeps the overflow itself, and its loop drains it right
// after the inbox at the start of the next tick (DrainInbox).
//
// The contract matches retainedSends:
//
//   - Order per (sender, destination) is kept. Once anything is in the
//     backlog, every later message that may enter it queues behind, even if
//     the inbox has room by then. Border frames never enter it: they are
//     dropped on a full inbox, as from a same-process sender (each frame is a
//     complete snapshot and the next one supersedes it).
//   - Control messages (spawn transfers, handoffs and their acceptances, player
//     assignments, session transfers) are never refused for depth. Lossy ones
//     (cross-cell actions, forwarded input) stop at retainedLossyCap.
//   - Nothing is queued for a cell whose loop has exited or faulted, and what
//     is queued when that happens is discarded (dropBacklog): nothing would
//     ever drain it.
//
// Cell.backlogMu guards it. The transport's receive goroutines append; the
// cell's loop goroutine takes.
type inboundBacklog struct {
	msgs    []CellMessage
	peak    int
	nextLog int
}

// meshLossy reports whether msg is refused at retainedLossyCap rather than
// queued without bound, the split retainedSends draws with retainLossy.
func meshLossy(msg CellMessage) bool {
	return msg.Type == MsgCrossCellAction || msg.Type == MsgForwardInput
}

// deliverFromMesh hands a message that arrived over a mesh.Transport to c
// without blocking: into the inbox when it has room and nothing is queued
// ahead, otherwise into the backlog. It reports why it dropped the message
// instead, or "" when it kept it. Safe from any goroutine.
func (c *Cell) deliverFromMesh(msg CellMessage) (dropped string) {
	if msg.Type == MsgBorderFrame {
		select {
		case c.Inbox <- msg:
			return ""
		default:
			return "inbox full"
		}
	}
	c.backlogMu.Lock()
	defer c.backlogMu.Unlock()
	b := &c.backlog
	if len(b.msgs) == 0 {
		select {
		case c.Inbox <- msg:
			return ""
		default:
		}
	}
	// Checked under backlogMu, so dropBacklog, which runs after the loop is
	// marked exited or faulted, sees every message appended before it.
	if gone, why := destGone(c); gone {
		metrics.InterCell().RecordDropped(metrics.RetainedDropDestStopped, 1)
		return "inbox full and its loop " + why
	}
	if meshLossy(msg) && len(b.msgs) >= retainedLossyCap {
		metrics.InterCell().RecordDropped(metrics.RetainedDropOverflow, 1)
		return "backlog at its lossy cap"
	}
	b.msgs = append(b.msgs, msg)
	metrics.InterCell().RecordRetained()
	if n := len(b.msgs); n > b.peak {
		b.peak = n
		if b.nextLog == 0 {
			b.nextLog = retainedLogFirst
		}
		if n >= b.nextLog {
			b.nextLog = n * 2
			c.Log.Log(CatMeshMsg, "[%s] inbox full: %d mesh message(s) backlogged (high water)", c.MeshID(), n)
		}
	}
	return ""
}

// takeBacklog removes and returns everything backlogged, oldest first. Called
// on the cell's loop goroutine once its inbox is empty.
func (c *Cell) takeBacklog() []CellMessage {
	c.backlogMu.Lock()
	defer c.backlogMu.Unlock()
	msgs := c.backlog.msgs
	if len(msgs) == 0 {
		return nil
	}
	if c.backlog.peak >= retainedLogFirst {
		c.Log.Log(CatMeshMsg, "[%s] mesh backlog drained (peak %d)", c.MeshID(), c.backlog.peak)
	}
	c.backlog = inboundBacklog{}
	metrics.InterCell().RecordReleased(len(msgs))
	return msgs
}

// dropBacklog discards the backlog of a cell whose loop has exited or
// faulted. Call it only once destGone reports the cell gone, so no later
// deliverFromMesh can queue behind it.
func (c *Cell) dropBacklog(why string) {
	c.backlogMu.Lock()
	n := len(c.backlog.msgs)
	c.backlog = inboundBacklog{}
	c.backlogMu.Unlock()
	if n == 0 {
		return
	}
	metrics.InterCell().RecordReleased(n)
	metrics.InterCell().RecordDropped(metrics.RetainedDropDestStopped, n)
	c.Log.Log(CatMeshMsg, "[%s] dropped %d backlogged mesh message(s): %s", c.MeshID(), n, why)
}
