package universe

import (
	"time"

	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/metrics"
)

// Retained sends (MOD-0.22): a sender that finds a cell's 256-deep inbox full
// queues the message itself instead of blocking until the destination drains.
// One slow or wedged cell used to stall every neighbour that sent to it, and
// the gateway's login path with them (evidence §3.5; archived CE-008 teardown
// gap (a)). This is a stopgap: MOD-3.4 replaces it with lossy and control
// message classes.
//
// The contract each sender gets:
//
//   - Order per (sender, destination) is kept. Once anything is retained for a
//     destination, every later message to it queues behind, even if the inbox
//     has room by then; only an empty queue may use the channel directly.
//   - Nothing is dropped while the destination can still act on it. A message
//     is discarded only when the destination's loop has exited or faulted,
//     or the destination was shut down before it started (it would have sat
//     in a dead inbox, or been discarded by
//     Cell.discardWhileFaulted), and three handoff-specific cases below.
//   - Memory is bounded without dropping control traffic. Lossy actions stop
//     at retainedLossyCap per destination; forwarded input is refused there
//     and stays in the HandoffDriver's own backlog; handoff retries collapse
//     onto the copy already queued. Spawn transfers and player assignments
//     are never refused: they are bounded by the respawn and login rates.
//
// Handoffs are the one message whose late delivery could break authority
// (one Live slot per netID per cell, AGENTS.md §7): a destination that accepts
// a handoff the source no longer tracks would promote an entity the source
// never demotes. So a retained handoff is dropped, never delivered, when the
// source abandons it (purgeHandoffs, on SendHandoff returning false), when
// the destination was renamed since it was queued (its ack would come from an
// ID the source does not match), and when the source stops (flushOnExit).
// Dropping a handoff is always safe: an unreceived handoff is never promoted.

const (
	// retainedLossyCap bounds the retained queue for lossy and
	// back-pressured messages (cross-cell actions, forwarded input) at four
	// inboxes' worth per destination.
	retainedLossyCap = 1024

	// retainedLogFirst is the depth of the first high-water log line per
	// destination episode; each later line doubles it. Shallow one-tick
	// retention stays out of the log and shows only in the metrics.
	retainedLogFirst = 16

	// retainedExitFlushTimeout bounds how long a stopping cell waits for its
	// destinations to take what it retained, the same bound SendReliable
	// puts on one send.
	retainedExitFlushTimeout = 250 * time.Millisecond

	// retainedExitRetryInterval is how often a stopping cell re-offers a
	// retained message to a transport queue that refused it (retainedSends'
	// deliver hook, which has no channel to wait on).
	retainedExitRetryInterval = time.Millisecond
)

// retainClass says what a send does when its destination's queue is at
// retainedLossyCap.
type retainClass uint8

const (
	// retainControl messages are never refused for depth.
	retainControl retainClass = iota
	// retainLossy messages are refused at retainedLossyCap; the caller
	// drops (actions) or keeps and retries (forwarded input).
	retainLossy
)

// sendOutcome is what retainedSends.send did with a message.
type sendOutcome uint8

const (
	sendDelivered sendOutcome = iota // put in the destination's inbox
	sendRetained                     // queued by the sender, behind a full inbox or earlier retained messages
	sendDropped                      // discarded: the destination's loop has stopped or faulted
	sendRefused                      // a lossy message at the destination's cap; nothing queued
)

// retainedMsg is one queued message and the destination ID the sender resolved
// for it; a handoff is only valid at that ID.
type retainedMsg struct {
	msg  CellMessage
	addr MeshCellID
}

// retainedQueue is one destination's FIFO. head indexes the oldest message.
type retainedQueue struct {
	msgs    []retainedMsg
	head    int
	peak    int
	nextLog int
}

func (q *retainedQueue) len() int { return len(q.msgs) - q.head }

func (q *retainedQueue) pop() {
	q.msgs[q.head] = retainedMsg{}
	q.head++
	if q.head == len(q.msgs) {
		q.msgs, q.head = q.msgs[:0], 0
	} else if q.head >= 64 && q.head*2 >= len(q.msgs) {
		n := copy(q.msgs, q.msgs[q.head:])
		clear(q.msgs[n:])
		q.msgs, q.head = q.msgs[:n], 0
	}
}

// retainedSends is one sender's per-destination overflow for cell inbox sends.
//
// It is not synchronized. A cell's instance lives in its cellBridge and is
// touched only on that cell's loop goroutine: the send sites are reached from
// systems, deferred commands, inbox handlers and PostSystems, and it is
// flushed from PreTick and, once the loop has exited, from Cell.Run on the same
// goroutine. Code that sends from a cell bridge off the loop is already
// breaking AGENTS.md §6, since every send site reads that cell's ECS or player
// state. The gateway's instance is reached from several goroutines and is
// guarded by Gateway.retainedMu.
type retainedSends struct {
	log   *logger.Logger
	label func() string // the sender, for log lines
	self  *Cell         // the owning cell; nil for the gateway
	// queues is keyed by the destination *Cell, not its ID: a merge renames
	// its survivor in place, and the inbox, which is what order is kept on,
	// is the pointer's.
	queues map[*Cell]*retainedQueue

	// deliver hands one message on without blocking and reports whether it
	// was taken. Nil puts it straight into the destination's inbox. Under
	// --inproc-transport=mesh a cell's sends use cellBridge.sendOverMesh,
	// so "taken" means queued on the in-memory transport, whose receiving
	// side backlogs what a full inbox cannot hold (inboundBacklog); what is
	// retained here is then what the transport's queue refused.
	deliver func(dest *Cell, addr MeshCellID, msg CellMessage) bool
}

// try hands msg to dest without blocking and reports whether it was taken.
func (r *retainedSends) try(dest *Cell, addr MeshCellID, msg CellMessage) bool {
	if r.deliver != nil {
		return r.deliver(dest, addr, msg)
	}
	select {
	case dest.Inbox <- msg:
		return true
	default:
		return false
	}
}

// depth returns the number of messages retained across all destinations.
func (r *retainedSends) depth() int {
	n := 0
	for _, q := range r.queues {
		n += q.len()
	}
	return n
}

func (r *retainedSends) logf(format string, args ...any) {
	if r.log == nil {
		return
	}
	who := "?"
	if r.label != nil {
		who = r.label()
	}
	r.log.Log(CatMeshMsg, "[%s] "+format, append([]any{who}, args...)...)
}

// destGone reports whether nothing will ever drain dest's inbox again.
func destGone(dest *Cell) (gone bool, why string) {
	if dest.Fault() != nil {
		return true, "faulted"
	}
	if dest.loopExited() {
		return true, "stopped"
	}
	return false, ""
}

// send delivers msg to dest's inbox without blocking, or queues it behind a
// full inbox or earlier retained messages for the same destination. addr is
// the ID the sender resolved dest by.
func (r *retainedSends) send(dest *Cell, addr MeshCellID, msg CellMessage, class retainClass) sendOutcome {
	q := r.queues[dest]
	if (q == nil || q.len() == 0) && r.try(dest, addr, msg) {
		return sendDelivered
	}
	if gone, why := destGone(dest); gone {
		metrics.InterCell().RecordDropped(metrics.RetainedDropDestStopped, 1)
		r.logf("inbox of %s full and its loop %s: dropped type=%d (it would never be drained)", addr, why, msg.Type)
		return sendDropped
	}
	if q != nil && class == retainLossy && q.len() >= retainedLossyCap {
		return sendRefused
	}
	if q != nil && msg.Type == MsgHandoff && q.holdsHandoff(msg.Handoff) {
		// A retry of a handoff that has not even left yet: the queued copy
		// is the one the destination will see.
		return sendRetained
	}
	if q == nil {
		if r.queues == nil {
			r.queues = make(map[*Cell]*retainedQueue)
		}
		q = &retainedQueue{nextLog: retainedLogFirst}
		r.queues[dest] = q
	}
	q.msgs = append(q.msgs, retainedMsg{msg: msg, addr: addr})
	metrics.InterCell().RecordRetained()
	if n := q.len(); n > q.peak {
		q.peak = n
		if n >= q.nextLog {
			q.nextLog = n * 2
			r.logf("inbox of %s full: %d message(s) retained for it (high water)", addr, n)
		}
	}
	return sendRetained
}

// holdsHandoff reports whether p (by identity: the HandoffDriver re-sends the
// same payload pointer) is still queued.
func (q *retainedQueue) holdsHandoff(p *HandoffPayload) bool {
	for i := q.head; i < len(q.msgs); i++ {
		if m := q.msgs[i].msg; m.Type == MsgHandoff && m.Handoff == p {
			return true
		}
	}
	return false
}

// flush moves retained messages into their destinations' inboxes, oldest
// first, until each queue is empty or its inbox is full again. Returns how
// many messages remain retained. Never blocks.
func (r *retainedSends) flush() int {
	remaining := 0
	for dest, q := range r.queues {
		if gone, why := destGone(dest); gone {
			r.dropQueue(dest, q, metrics.RetainedDropDestStopped, "destination loop "+why)
			continue
		}
		current := dest.MeshID()
	drain:
		for q.len() > 0 {
			m := q.msgs[q.head]
			if m.msg.Type == MsgHandoff && m.addr != current {
				r.dropOne(q, metrics.RetainedDropDestRenamed)
				r.logf("dropped retained handoff netID=%d for %s: destination is now %s (source retries against it)",
					m.msg.Handoff.NetID, m.addr, current)
				continue
			}
			if !r.try(dest, m.addr, m.msg) {
				break drain
			}
			q.pop()
			metrics.InterCell().RecordReleased(1)
		}
		if n := q.len(); n > 0 {
			remaining += n
			continue
		}
		if q.peak >= retainedLogFirst {
			r.logf("retained queue for %s drained (peak %d)", current, q.peak)
		}
		delete(r.queues, dest)
	}
	return remaining
}

func (r *retainedSends) dropOne(q *retainedQueue, reason metrics.RetainedDropReason) {
	q.pop()
	metrics.InterCell().RecordReleased(1)
	metrics.InterCell().RecordDropped(reason, 1)
}

func (r *retainedSends) dropQueue(dest *Cell, q *retainedQueue, reason metrics.RetainedDropReason, why string) {
	n := q.len()
	delete(r.queues, dest)
	if n == 0 {
		return
	}
	metrics.InterCell().RecordReleased(n)
	metrics.InterCell().RecordDropped(reason, n)
	r.logf("dropped %d retained message(s) for %s: %s", n, dest.MeshID(), why)
}

// purgeHandoffs withdraws every retained handoff for netID. Called when the
// source abandons the handoff (SendHandoff returned false), so the false is
// true: no copy is left that a destination could still accept.
func (r *retainedSends) purgeHandoffs(netID uint32) int {
	purged := 0
	for dest, q := range r.queues {
		kept := q.msgs[:q.head]
		for _, m := range q.msgs[q.head:] {
			if m.msg.Type == MsgHandoff && m.msg.Handoff.NetID == netID {
				purged++
				continue
			}
			kept = append(kept, m)
		}
		clear(q.msgs[len(kept):])
		q.msgs = kept
		if q.len() == 0 {
			delete(r.queues, dest)
		}
	}
	if purged > 0 {
		metrics.InterCell().RecordReleased(purged)
		metrics.InterCell().RecordDropped(metrics.RetainedDropAbandoned, purged)
	}
	return purged
}

// dropAll discards everything retained, for a sender that is going away.
func (r *retainedSends) dropAll(why string) {
	for dest, q := range r.queues {
		r.dropQueue(dest, q, metrics.RetainedDropSenderStopped, why)
	}
}

// flushOnExit runs once on a cell's loop goroutine after its loop has exited.
// Handoffs are dropped: their source is leaving, so nothing could match the
// destination's ack, and a promote without that would put the entity Live on
// two cells. Everything else (spawn transfers above all, whose player the
// source has already removed) gets until timeout for its destination to take
// it; a destination that stops or faults meanwhile drops the rest.
func (r *retainedSends) flushOnExit(timeout time.Duration) {
	if len(r.queues) == 0 {
		return
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for dest, q := range r.queues {
		if dest == r.self {
			r.dropQueue(dest, q, metrics.RetainedDropSenderStopped, "sender's own inbox, and its loop has exited")
			continue
		}
		done := dest.runDoneChan()
	drain:
		for q.len() > 0 {
			m := q.msgs[q.head]
			if m.msg.Type == MsgHandoff {
				r.dropOne(q, metrics.RetainedDropSenderStopped)
				r.logf("dropped retained handoff netID=%d for %s: the source cell stopped", m.msg.Handoff.NetID, m.addr)
				continue
			}
			if dest.Fault() != nil {
				break drain
			}
			if r.deliver != nil {
				// A transport queue has no channel to wait on: retry until
				// it takes the message, its destination stops, or time runs
				// out. Its receiving side never blocks, so the queue is full
				// only for as long as a burst takes to cross it.
				if r.try(dest, m.addr, m.msg) {
					q.pop()
					metrics.InterCell().RecordReleased(1)
					continue
				}
				select {
				case <-done:
					break drain
				case <-deadline.C:
					r.dropAll("the source cell stopped and its destinations did not drain within " + timeout.String())
					return
				case <-time.After(retainedExitRetryInterval):
				}
				continue
			}
			select {
			case dest.Inbox <- m.msg:
				q.pop()
				metrics.InterCell().RecordReleased(1)
			case <-done:
				break drain
			case <-deadline.C:
				r.dropAll("the source cell stopped and its destinations did not drain within " + timeout.String())
				return
			}
		}
		if q.len() > 0 {
			r.dropQueue(dest, q, metrics.RetainedDropDestStopped, "destination stopped while the source was exiting")
			continue
		}
		delete(r.queues, dest)
	}
}
