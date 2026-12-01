package universe

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mmokit/mmokit/internal/mesh"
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

// newInterCellSendFixture builds a two-cell process whose loops never run, so
// the test goroutine stands in for the source cell's loop: it alone sends and
// flushes. Respawns resolve into the destination cell. The source's bridge
// sends to the destination over the host's self link, checked here.
func newInterCellSendFixture(t *testing.T) (coord *Process, src, dest *Cell, bridge *meshBridge) {
	t.Helper()
	coord = New(Config{CellsX: 2, CellsY: 1, CellSize: 1024, Headless: true})
	coord.Build()
	t.Cleanup(coord.Shutdown)

	src = coord.CellByID(CellID{X: 0, Y: 0}.MeshID())
	dest = coord.CellByID(CellID{X: 1, Y: 0}.MeshID())
	if src == nil || dest == nil {
		t.Fatalf("fixture cells missing: src=%v dest=%v", src, dest)
	}
	var ok bool
	bridge, ok = src.Bridge.(*meshBridge)
	if !ok {
		t.Fatalf("source cell has bridge %T, want *meshBridge", src.Bridge)
	}
	host := coord.localHost()
	if host == nil || host.Network == nil || host.Network.self == nil || bridge.net != host.Network {
		t.Fatal("the source cell's bridge does not send over its host's network and self link")
	}
	minX, minY, maxX, maxY := dest.CellID().WorldBounds(coord.CellSize())
	coord.OnResolveSpawn(func(*engine.PlayerSession) coords.Location {
		return coords.Location{X: (minX + maxX) / 2, Y: (minY + maxY) / 2}
	})
	return coord, src, dest, bridge
}

// selfLinkDown takes the host's link to itself down, so the self link refuses
// every send and the bridge retains what it cannot hand on: the sender-side
// half of MOD-0.22's contract, which a full inbox no longer reaches (the
// receiving host backlogs it, inboundBacklog).
func selfLinkDown(bridge *meshBridge) {
	bridge.net.self.Disconnect(bridge.host.ID)
}

// selfLinkUp restores the host's link to itself.
func selfLinkUp(t *testing.T, bridge *meshBridge) {
	t.Helper()
	self := bridge.net.self
	if err := self.Connect(bridge.host.ID, self.Addr(), mesh.PeerNode); err != nil {
		t.Fatalf("reconnect the host's link to itself: %v", err)
	}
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
	_, _, dest, bridge := newInterCellSendFixture(t)
	selfLinkDown(bridge)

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
// destination the self link cannot reach: lossy actions stop at the cap,
// forwarded input is refused there (the HandoffDriver keeps its backlog), and
// control messages still queue — a handoff retry collapsing onto its copy.
func TestInterCellSend_RetainedQueueIsBounded(t *testing.T) {
	_, _, dest, bridge := newInterCellSendFixture(t)
	selfLinkDown(bridge)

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
	coord, src, dest, bridge := newInterCellSendFixture(t)
	selfLinkDown(bridge)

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

	selfLinkUp(t, bridge)
	bridge.PreTick() // the sender's next tick flushes what it retained
	// The link keeps order, so a delivered handoff would arrive first.
	if got := awaitInbound(t, dest, 1); got[0].Type != MsgCrossCellAction || got[0].FromCellID != src.MeshID() {
		t.Fatalf("after the flush, delivered %+v; want only the action (the abandoned handoff withdrawn)", got)
	}
}

// TestInterCellSend_RenamedDestinationDropsHandoff: a handoff retained for a
// cell that a merge then renamed must not be delivered. Its ack would carry
// the new ID, which the source's (netID, epoch, commitTick, dest) fence
// ignores, while the destination promotes anyway.
func TestInterCellSend_RenamedDestinationDropsHandoff(t *testing.T) {
	coord, _, dest, bridge := newInterCellSendFixture(t)
	selfLinkDown(bridge)

	oldKey := dest.MeshID()
	bridge.SendHandoff(oldKey, &HandoffPayload{NetID: 4400, Epoch: 1, CommitTick: 10})
	bridge.SendAction(oldKey, &CrossCellAction{TargetNetID: 7})

	// Rename as renameCellOnNode does: re-key the host, then swap the
	// cell's identity, so the receiving host resolves the new ID.
	renamed := CellID{X: 1, Y: 0, Depth: 1}
	host := coord.localHost()
	host.RemoveCell(dest.CellID())
	host.AddCell(renamed, dest)
	dest.setIdentity(renamed.MeshID(), renamed)
	renamedBefore := metrics.InterCell().Dropped(metrics.RetainedDropDestRenamed)

	selfLinkUp(t, bridge)
	bridge.PreTick()
	got := awaitInbound(t, dest, 1)
	if got[0].Type != MsgCrossCellAction || got[0].Action.TargetNetID != 7 {
		t.Fatalf("after the rename, delivered %+v; want only the action", got)
	}
	if n := metrics.InterCell().Dropped(metrics.RetainedDropDestRenamed) - renamedBefore; n != 1 {
		t.Errorf("dest_renamed drops moved by %d, want 1 (the handoff)", n)
	}
}

// TestInterCellSend_SenderExitDropsHandoffsDeliversRest: a cell that stops
// with messages retained drops its handoffs (nothing could match their acks)
// and still hands everything else — a respawn's spawn transfer above all, whose
// player the source already removed — to a destination that drains in time.
func TestInterCellSend_SenderExitDropsHandoffsDeliversRest(t *testing.T) {
	_, _, dest, bridge := newInterCellSendFixture(t)
	selfLinkDown(bridge)

	bridge.SendHandoff(dest.MeshID(), &HandoffPayload{NetID: 4500, Epoch: 1, CommitTick: 10})
	bridge.RequestRespawn(4501, "respawn-at-sender-exit")
	if n := bridge.retained.depth(); n != 2 {
		t.Fatalf("retained %d, want 2", n)
	}

	// The link comes back a little after the sender starts exiting. The
	// delay is real time on purpose: flushOnExit retries against a
	// wall-clock budget, and that retry is what this exercises (the
	// real-time remainder in cluster_fixture_test.go).
	go func() {
		time.Sleep(20 * time.Millisecond)
		self := bridge.net.self
		if err := self.Connect(bridge.host.ID, self.Addr(), mesh.PeerNode); err != nil {
			t.Errorf("reconnect the host's link to itself: %v", err)
		}
	}()
	bridge.retained.flushOnExit(time.Second)
	if n := bridge.retained.depth(); n != 0 {
		t.Fatalf("after the exit flush, %d message(s) still retained", n)
	}
	got := awaitInbound(t, dest, 1)
	if got[0].Type != MsgSpawnTransfer || got[0].Spawn.ConnID != 4501 {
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
