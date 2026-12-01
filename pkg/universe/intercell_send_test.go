package universe

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mmokit/mmokit/pkg/coords"
	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/metrics"
)

// interCellSendBudget is the exit test's latency bound for one send against a
// full inbox (MOD-0.22). A blocking send waits for the destination's next
// drain, which is a whole tick away; a non-blocking one is a map lookup and an
// append.
const interCellSendBudget = time.Millisecond

// fillInbox tops a cell's inbox up to capacity with filler messages from a
// sender ID no assertion looks for, and returns how many it added.
func fillInbox(t *testing.T, c *Cell) int {
	t.Helper()
	n := 0
	for len(c.Inbox) < cap(c.Inbox) {
		c.Inbox <- CellMessage{Type: MsgCrossCellAction, FromCellID: "filler"}
		n++
	}
	return n
}

// sendsWithin runs every send on one goroutine and fails the test if they do
// not all return within a generous overall deadline: today's blocking send
// would otherwise hang the test binary rather than fail it. It reports the
// median send. The median, not the slowest, is held to interCellSendBudget:
// a blocking send already fails the deadline, and one GC pause or
// descheduling on a loaded runner must not fail a non-blocking one. unblock
// runs on timeout so the stuck goroutine can finish after the test has failed.
func sendsWithin(t *testing.T, unblock func(), sends []func()) time.Duration {
	t.Helper()
	done := make(chan []time.Duration, 1)
	go func() {
		took := make([]time.Duration, 0, len(sends))
		for _, send := range sends {
			start := time.Now()
			send()
			took = append(took, time.Since(start))
		}
		done <- took
	}()
	select {
	case took := <-done:
		slices.Sort(took)
		return took[len(took)/2]
	case <-time.After(2 * time.Second):
		unblock()
		t.Fatalf("%d sends against a full inbox did not return within 2s: a send blocked", len(sends))
		return 0
	}
}

// drainForever empties c's inbox until stop closes. Used only to release a
// sender the test has already failed on.
func drainForever(c *Cell, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-c.Inbox:
		}
	}
}

// receiveNonFiller reads every message currently in c's inbox and returns the
// ones that are not filler, in arrival order.
func receiveNonFiller(c *Cell) []CellMessage {
	var out []CellMessage
	for {
		select {
		case msg := <-c.Inbox:
			if msg.FromCellID != "filler" {
				out = append(out, msg)
			}
		default:
			return out
		}
	}
}

// TestInterCellSend_FullInboxDoesNotBlock is MOD-0.22's exit test. Every
// cell-to-cell send that used to block on a full 256-deep inbox — action,
// handoff, forward-input and respawn spawn-transfer — must return within 1 ms,
// and every message must still arrive, in send order, once the destination
// drains and the sender's next tick flushes what it retained.
//
// Ordering is checked across the moment the inbox gains room: one filler is
// read after the first retained send, so a later send that took the channel
// instead of queueing behind the retained one would arrive first.
func TestInterCellSend_FullInboxDoesNotBlock(t *testing.T) {
	_, src, dest, bridge := newInterCellSendFixture(t, inprocDirect)
	retainedBefore := metrics.InterCell().Retained()

	if cap(dest.Inbox) != 256 {
		t.Fatalf("destination inbox capacity = %d, want the production 256", cap(dest.Inbox))
	}
	fillInbox(t, dest)

	// More actions than the inbox holds, so the flush needs several passes.
	const actions = 300
	handoff := &HandoffPayload{NetID: 4001, Epoch: 3, CommitTick: 99}
	forward := &ForwardInputPayload{ConnID: 4002, InputBlob: []byte{1, 2, 3}}

	var sends []func()
	sends = append(sends, func() {
		bridge.SendAction(dest.MeshID(), &CrossCellAction{Type: ActionTypedMessage, TargetNetID: 0})
	})
	// Room appears in the channel after the first retained send.
	sends = append(sends, func() { <-dest.Inbox })
	for i := 1; i < actions; i++ {
		sends = append(sends, func() {
			bridge.SendAction(dest.MeshID(), &CrossCellAction{Type: ActionTypedMessage, TargetNetID: uint32(i)})
		})
	}
	sends = append(sends,
		func() {
			if !bridge.SendHandoff(dest.MeshID(), handoff) {
				t.Error("SendHandoff refused a live destination")
			}
		},
		func() {
			if !bridge.SendForwardInput(dest.MeshID(), forward) {
				t.Error("SendForwardInput refused a live destination")
			}
		},
		func() { bridge.RequestRespawn(4003, "respawn-full-inbox") },
	)

	stop := make(chan struct{})
	defer close(stop)
	median := sendsWithin(t, func() { go drainForever(dest, stop) }, sends)
	if median > interCellSendBudget {
		t.Errorf("median send against a full inbox took %v, want under %v", median, interCellSendBudget)
	}

	// The destination drains (its next tick), then the sender's next tick
	// flushes what it retained. Repeat until everything has arrived.
	var got []CellMessage
	for pass := 0; pass < 8 && len(got) < actions+3; pass++ {
		got = append(got, receiveNonFiller(dest)...)
		bridge.PreTick()
		got = append(got, receiveNonFiller(dest)...)
	}
	if len(got) != actions+3 {
		t.Fatalf("destination received %d messages, want %d", len(got), actions+3)
	}
	for i := range actions {
		msg := got[i]
		if msg.Type != MsgCrossCellAction || msg.Action == nil || msg.Action.TargetNetID != uint32(i) {
			t.Fatalf("message %d = type %d action %+v, want action %d", i, msg.Type, msg.Action, i)
		}
		if msg.FromCellID != src.MeshID() {
			t.Fatalf("message %d from %q, want %q", i, msg.FromCellID, src.MeshID())
		}
	}
	if msg := got[actions]; msg.Type != MsgHandoff || msg.Handoff != handoff {
		t.Errorf("message %d = type %d, want the handoff", actions, msg.Type)
	}
	if msg := got[actions+1]; msg.Type != MsgForwardInput || msg.ForwardInput != forward {
		t.Errorf("message %d = type %d, want the forwarded input", actions+1, msg.Type)
	}
	if msg := got[actions+2]; msg.Type != MsgSpawnTransfer || msg.Spawn == nil || msg.Spawn.ConnID != 4003 {
		t.Errorf("message %d = type %d spawn %+v, want the spawn transfer for conn 4003", actions+2, msg.Type, msg.Spawn)
	}
	if n := bridge.retained.depth(); n != 0 {
		t.Errorf("sender still retains %d message(s) after delivering everything", n)
	}
	if got := metrics.InterCell().Retained() - retainedBefore; got < actions+3 {
		t.Errorf("mmokit_intercell_retained_total moved by %d, want at least %d", got, actions+3)
	}
}

// newInterCellSendFixture builds a two-cell process whose loops never run, so
// the test goroutine stands in for the source cell's loop: it alone sends and
// flushes. Respawns resolve into the destination cell. transport is
// Config.InprocTransport: the tests in this file pin inprocDirect, because
// they assert where a full inbox leaves a message on that path (the sender's
// retained queue); inproc_mesh_test.go covers the same contract under mesh.
func newInterCellSendFixture(t *testing.T, transport string) (coord *Process, src, dest *Cell, bridge *cellBridge) {
	t.Helper()
	coord = New(Config{CellsX: 2, CellsY: 1, CellSize: 1024, Headless: true, InprocTransport: transport})
	coord.Build()
	t.Cleanup(coord.Shutdown)

	src = coord.CellByID(CellID{X: 0, Y: 0}.MeshID())
	dest = coord.CellByID(CellID{X: 1, Y: 0}.MeshID())
	if src == nil || dest == nil {
		t.Fatalf("fixture cells missing: src=%v dest=%v", src, dest)
	}
	bridge = unwrapCellBridge(src.Bridge)
	if bridge == nil {
		t.Fatal("source cell has no cellBridge")
	}
	minX, minY, maxX, maxY := dest.CellID().WorldBounds(coord.CellSize())
	coord.OnResolveSpawn(func(*engine.PlayerSession) coords.Location {
		return coords.Location{X: (minX + maxX) / 2, Y: (minY + maxY) / 2}
	})
	return coord, src, dest, bridge
}

// markLoopExited makes c look like a cell whose Run has returned, without
// running it (a running loop would drain the filler this test relies on).
func markLoopExited(c *Cell) {
	done := make(chan struct{})
	close(done)
	c.runMu.Lock()
	c.runDone = done
	c.runMu.Unlock()
}

// TestInterCellSend_StoppedDestinationDropsInsteadOfGrowing pins the one case
// where a cell send is discarded: the destination's loop has exited, so nothing
// will drain its inbox. Messages already retained for it are dropped at the
// next flush, and new ones are not retained at all.
func TestInterCellSend_StoppedDestinationDropsInsteadOfGrowing(t *testing.T) {
	_, _, dest, bridge := newInterCellSendFixture(t, inprocDirect)
	fillInbox(t, dest)

	for i := range 5 {
		bridge.SendAction(dest.MeshID(), &CrossCellAction{TargetNetID: uint32(i)})
	}
	if n := bridge.retained.depth(); n != 5 {
		t.Fatalf("retained %d message(s) for a live destination, want 5", n)
	}

	droppedBefore := metrics.InterCell().Dropped(metrics.RetainedDropDestStopped)
	markLoopExited(dest)
	bridge.PreTick()
	if n := bridge.retained.depth(); n != 0 {
		t.Errorf("after the destination stopped, %d message(s) still retained", n)
	}
	bridge.SendAction(dest.MeshID(), &CrossCellAction{TargetNetID: 99})
	bridge.RequestRespawn(4100, "respawn-into-stopped-cell")
	if n := bridge.retained.depth(); n != 0 {
		t.Errorf("sends to a stopped destination were retained (%d), want dropped", n)
	}
	if got := metrics.InterCell().Dropped(metrics.RetainedDropDestStopped) - droppedBefore; got != 7 {
		t.Errorf("dest_stopped drops moved by %d, want 7 (5 retained + 2 new)", got)
	}
}

// TestInterCellSend_RetainedQueueIsBounded pins the memory bound for a
// destination that is live but never drains: lossy actions stop at the cap,
// forwarded input is refused there (the HandoffDriver keeps its backlog), and
// control messages still queue — a handoff retry collapsing onto its copy.
func TestInterCellSend_RetainedQueueIsBounded(t *testing.T) {
	_, _, dest, bridge := newInterCellSendFixture(t, inprocDirect)
	fillInbox(t, dest)

	for i := range retainedLossyCap {
		bridge.SendAction(dest.MeshID(), &CrossCellAction{TargetNetID: uint32(i)})
	}
	overflowBefore := metrics.InterCell().Dropped(metrics.RetainedDropOverflow)
	bridge.SendAction(dest.MeshID(), &CrossCellAction{TargetNetID: 1 << 20})
	if n := bridge.retained.depth(); n != retainedLossyCap {
		t.Fatalf("lossy queue depth = %d, want the cap %d", n, retainedLossyCap)
	}
	if got := metrics.InterCell().Dropped(metrics.RetainedDropOverflow) - overflowBefore; got != 1 {
		t.Errorf("overflow drops moved by %d, want 1", got)
	}
	if bridge.SendForwardInput(dest.MeshID(), &ForwardInputPayload{ConnID: 1}) {
		t.Error("SendForwardInput accepted past the cap; want false so the driver keeps its backlog")
	}

	handoff := &HandoffPayload{NetID: 4200, Epoch: 1, CommitTick: 10}
	for range 3 { // the first send and two retries
		if !bridge.SendHandoff(dest.MeshID(), handoff) {
			t.Fatal("SendHandoff refused for depth; control messages must queue")
		}
	}
	if n := bridge.retained.depth(); n != retainedLossyCap+1 {
		t.Errorf("depth after a handoff and two retries = %d, want %d (retries collapse)", n, retainedLossyCap+1)
	}
}

// TestInterCellSend_AbandonedHandoffIsWithdrawn: when SendHandoff returns
// false the HandoffDriver abandons the attempt and later re-bumps the epoch,
// so a retained copy delivered afterwards would be accepted by a destination
// whose ack the source no longer matches — two Live slots. The false must
// withdraw it.
func TestInterCellSend_AbandonedHandoffIsWithdrawn(t *testing.T) {
	coord, _, dest, bridge := newInterCellSendFixture(t, inprocDirect)
	fillInbox(t, dest)

	handoff := &HandoffPayload{NetID: 4300, Epoch: 2, CommitTick: 10}
	if !bridge.SendHandoff(dest.MeshID(), handoff) {
		t.Fatal("first SendHandoff refused")
	}
	bridge.SendAction(dest.MeshID(), &CrossCellAction{TargetNetID: 1})

	// The destination leaves the topology (a merge removes it).
	key := dest.MeshID()
	coord.mu.Lock()
	coord.hosted.remove(key, dest.CellID())
	coord.mu.Unlock()
	if bridge.SendHandoff(key, handoff) {
		t.Fatal("SendHandoff to a cell that left the topology returned true")
	}
	coord.mu.Lock()
	coord.hosted.put(key, dest.CellID(), dest)
	coord.mu.Unlock()

	receiveNonFiller(dest) // the destination drains
	bridge.PreTick()
	for _, msg := range receiveNonFiller(dest) {
		if msg.Type == MsgHandoff {
			t.Fatalf("an abandoned handoff (netID=%d) was delivered", msg.Handoff.NetID)
		}
	}
}

// TestInterCellSend_RenamedDestinationDropsHandoff: a handoff retained for a
// cell that a merge then renamed must not be delivered. Its ack would carry
// the new ID, which the source's (netID, epoch, commitTick, dest) fence
// ignores, while the destination promotes anyway.
func TestInterCellSend_RenamedDestinationDropsHandoff(t *testing.T) {
	_, _, dest, bridge := newInterCellSendFixture(t, inprocDirect)
	fillInbox(t, dest)

	oldKey := dest.MeshID()
	bridge.SendHandoff(oldKey, &HandoffPayload{NetID: 4400, Epoch: 1, CommitTick: 10})
	bridge.SendAction(oldKey, &CrossCellAction{TargetNetID: 7})

	dest.setIdentity(MeshCellID("cell_renamed_for_test"), dest.CellID())
	receiveNonFiller(dest)
	bridge.PreTick()
	got := receiveNonFiller(dest)
	if len(got) != 1 || got[0].Type != MsgCrossCellAction || got[0].Action.TargetNetID != 7 {
		t.Fatalf("after the rename, delivered %+v; want only the action", got)
	}
}

// TestInterCellSend_SenderExitDropsHandoffsDeliversRest: a cell that stops
// with messages retained drops its handoffs (nothing could match their acks)
// and still hands everything else — a respawn's spawn transfer above all, whose
// player the source already removed — to a destination that drains in time.
func TestInterCellSend_SenderExitDropsHandoffsDeliversRest(t *testing.T) {
	_, _, dest, bridge := newInterCellSendFixture(t, inprocDirect)
	fillInbox(t, dest)

	bridge.SendHandoff(dest.MeshID(), &HandoffPayload{NetID: 4500, Epoch: 1, CommitTick: 10})
	bridge.RequestRespawn(4501, "respawn-at-sender-exit")
	if n := bridge.retained.depth(); n != 2 {
		t.Fatalf("retained %d, want 2", n)
	}

	// The destination drains a little after the sender starts exiting. The
	// flush can land a message while the drain is still running, so the
	// drain keeps whatever is not filler instead of discarding it. The delay
	// is real time on purpose: flushOnExit retries against a wall-clock
	// budget, and that retry is what this exercises (the real-time remainder
	// in cluster_fixture_test.go).
	drained := make(chan []CellMessage, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		var kept []CellMessage
		for range cap(dest.Inbox) {
			if msg := <-dest.Inbox; msg.FromCellID != "filler" {
				kept = append(kept, msg)
			}
		}
		drained <- kept
	}()
	bridge.retained.flushOnExit(time.Second)
	if n := bridge.retained.depth(); n != 0 {
		t.Fatalf("after the exit flush, %d message(s) still retained", n)
	}
	got := append(<-drained, receiveNonFiller(dest)...)
	if len(got) != 1 || got[0].Type != MsgSpawnTransfer || got[0].Spawn.ConnID != 4501 {
		t.Fatalf("exit flush delivered %+v; want only the spawn transfer", got)
	}
}

// TestInterCellSend_GatewayFullInboxDoesNotBlock is the gateway half of the
// exit test: the embedded gateway's player assignment must not block on a full
// cell inbox, and the assignments must reach the cell in order. The assignment
// travels to the local host over the in-memory transport (MOD-2.5a), so the
// host's inbound backlog (Cell.deliverFromMesh) holds what a full inbox cannot
// take, a later arrival queues behind it even once the inbox has room, and the
// cell sees each player under the host-local connection ID its
// VirtualConnManager gave.
func TestInterCellSend_GatewayFullInboxDoesNotBlock(t *testing.T) {
	coord := New(Config{CellsX: 1, CellsY: 1, CellSize: 1024, Headless: true})
	coord.Build()
	t.Cleanup(coord.Shutdown)
	g := coord.gateway
	if g == nil || g.controlClient == nil {
		t.Fatal("in-process gateway missing")
	}
	cell := coord.CellByID(CellID{X: 0, Y: 0}.MeshID())
	if cell == nil {
		t.Fatal("fixture has no cell_0_0")
	}

	fillInbox(t, cell)

	assign := func(i int) func() {
		sess := &localSession{
			connID:   uint32(5000 + i),
			userID:   uuid.New(),
			username: fmt.Sprintf("gateway-full-inbox-%d", i),
			hostID:   "local",
			cellID:   cell.MeshID(),
			epoch:    1,
		}
		return func() {
			if err := g.dispatchPlayerAssignment(sess); err != nil {
				t.Errorf("dispatchPlayerAssignment(%d): %v", sess.connID, err)
			}
		}
	}
	const logins = 3
	var sends []func()
	for i := range logins {
		sends = append(sends, assign(i))
	}

	stop := make(chan struct{})
	defer close(stop)
	median := sendsWithin(t, func() { go drainForever(cell, stop) }, sends)
	if median > interCellSendBudget {
		t.Errorf("median assignment against a full inbox took %v, want under %v", median, interCellSendBudget)
	}

	// Every assignment crosses the transport into the backlog. Then room
	// appears in the inbox; the next assignment must still queue behind.
	awaitBacklogLen := func(n int) {
		t.Helper()
		if !eventually(inprocMeshDeliveryTimeout, func() bool { return backlogLen(cell) == n }) {
			t.Fatalf("the host backlogged %d assignment(s), want %d", backlogLen(cell), n)
		}
	}
	awaitBacklogLen(logins)
	<-cell.Inbox
	assign(logins)()
	awaitBacklogLen(logins + 1)

	got := takeInbound(cell)
	if len(got) != logins+1 {
		t.Fatalf("cell received %d assignments, want %d", len(got), logins+1)
	}
	for i, msg := range got {
		want, ok := coord.vcm.LookupByKey(SessionKey{GatewayID: g.id, ConnID: uint32(5000 + i)})
		if !ok || msg.Type != MsgPlayerAssignment || msg.Assignment == nil || msg.Assignment.ConnID != want {
			t.Fatalf("message %d = type %d assignment %+v, want the host conn %d of gateway conn %d", i, msg.Type, msg.Assignment, want, 5000+i)
		}
	}
}
