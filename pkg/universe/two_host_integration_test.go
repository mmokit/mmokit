package universe

import (
	"sync"
	"testing"
	"time"

	"github.com/mmokit/mmokit/internal/mesh"
)

// TestTwoHostHandoffPrepareRoundTrip stands up a 2-host cluster via the
// distributed fixture and exercises the full cross-host gRPC dispatch path:
// source cell's meshBridge encodes the HandoffPrepare payload through the
// meshpb codec, HostNetwork sender goroutine pushes it on the bidi stream,
// the peer's server receives it, routeInboundFrame decodes and delivers to
// the destination cell's Inbox.
//
// Cell assignment (round-robin):
//
//	cell_0_0 -> host-a
//	cell_1_0 -> host-b
//	cell_0_1 -> host-a
//	cell_1_1 -> host-b
//
// We send from cell_0_0 (host-a) to cell_1_0 (host-b) — a cross-host path.
func TestTwoHostHandoffPrepareRoundTrip(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{
		CellsX:  2,
		CellsY:  2,
		HostIDs: []string{"host-a", "host-b"},
	})

	// Sanity: confirm the cells landed on different hosts.
	srcID := CellID{X: 0, Y: 0}.MeshID()
	dstID := CellID{X: 1, Y: 0}.MeshID()
	srcHost := fx.CellOwner(string(srcID))
	dstHost := fx.CellOwner(string(dstID))
	if srcHost == dstHost {
		t.Fatalf("expected src and dst on different hosts; both on %q", srcHost)
	}

	src := fx.CellOn(srcHost, string(srcID))
	dst := fx.CellOn(dstHost, string(dstID))

	if src == nil {
		t.Fatalf("src cell %s not found on host %s", srcID, srcHost)
	}
	if dst == nil {
		t.Fatalf("dst cell %s not found on host %s", dstID, dstHost)
	}

	// Install a message spy on dst before sending. The spy fires inside
	// processMessage (on the game loop goroutine) — so it races neither
	// with message delivery nor with game-loop draining.
	var (
		mu       sync.Mutex
		received *CellMessage
		gotMsg   = make(chan struct{})
	)
	dst.onMessage = func(msg CellMessage) {
		if msg.Type != MsgHandoff {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if received != nil {
			return // capture only the first HandoffPrepare
		}
		cp := msg
		received = &cp
		close(gotMsg)
	}

	payload := &HandoffPayload{
		NetID:        789,
		Epoch:        5,
		CommitTick:   1000,
		TransferBlob: []byte("two-host handoff blob"),
	}

	// Send through the source cell's Bridge. dstHost != srcHost, so the
	// meshBridge encodes and dispatches via host.Network.SendReliable.
	src.Bridge.SendHandoff(dstID, payload)

	// Wait for the message spy to fire. The gRPC path is async:
	// sender goroutine -> stream.Send -> wire -> server.Recv ->
	// routeInboundFrame -> dst.Inbox -> processMessage -> spy.
	select {
	case <-gotMsg:
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for handoff on destination cell")
	}

	mu.Lock()
	msg := *received
	mu.Unlock()

	if msg.Type != MsgHandoff {
		t.Fatalf("expected MsgHandoff, got %d", msg.Type)
	}
	if msg.FromCellID != srcID {
		t.Errorf("FromCellID = %q, want %q", msg.FromCellID, srcID)
	}
	if msg.Handoff == nil {
		t.Fatal("Handoff payload is nil")
	}
	if msg.Handoff.NetID != 789 {
		t.Errorf("NetID = %d, want 789", msg.Handoff.NetID)
	}
	if msg.Handoff.Epoch != 5 {
		t.Errorf("Epoch = %d, want 5", msg.Handoff.Epoch)
	}
	if msg.Handoff.CommitTick != 1000 {
		t.Errorf("CommitTick = %d, want 1000", msg.Handoff.CommitTick)
	}
	if string(msg.Handoff.TransferBlob) != "two-host handoff blob" {
		t.Errorf("TransferBlob = %q, want %q", msg.Handoff.TransferBlob, "two-host handoff blob")
	}
}

// TestRemoteHostOwnCellsRideTheSelfLink re-homes the deleted gateway-mode test
// (MOD-2.7): a message between two cells of one remote host crosses the
// host's in-memory self link, so it is encoded, routed by
// HostNetwork.routeInboundFrame and decoded exactly as a message from
// another host is. The host's gRPC transport has no link to itself, so
// nothing else could carry it: with the self link down the send is retained
// on the sender, and the sender's next tick delivers it once the link is
// back.
func TestRemoteHostOwnCellsRideTheSelfLink(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{
		CellsX:  2,
		CellsY:  2,
		HostIDs: []string{"host-a", "host-b"},
	})
	srcID := CellID{X: 0, Y: 0}.MeshID() // host-a
	dstID := CellID{X: 0, Y: 1}.MeshID() // host-a (same host)
	srcHost := fx.CellOwner(string(srcID))
	if dstHost := fx.CellOwner(string(dstID)); srcHost != dstHost {
		t.Fatalf("expected src and dst on the same host; src=%q dst=%q", srcHost, dstHost)
	}
	src := fx.CellOn(srcHost, string(srcID))
	dst := fx.CellOn(srcHost, string(dstID))
	if src == nil || dst == nil {
		t.Fatalf("cells not found on %s: src=%v dst=%v", srcHost, src, dst)
	}
	hn := fx.(*distributedFixture).hosts[srcHost].localHost().Network
	if hn == nil || hn.inproc || hn.self == nil {
		t.Fatalf("remote host %s has network %+v; want gRPC with a self link", srcHost, hn)
	}
	if hasPeer(hn, srcHost) {
		t.Fatalf("remote host %s's gRPC transport links to itself; the self link must carry its own cells' traffic", srcHost)
	}

	got := make(chan CellMessage, 4)
	dst.onMessage = func(msg CellMessage) {
		if msg.Type == MsgHandoff {
			got <- msg
		}
	}
	send := func(payload *HandoffPayload) {
		t.Helper()
		execOnLoop(t, src, func() {
			if !src.Bridge.SendHandoff(dstID, payload) {
				t.Error("SendHandoff refused a live same-host destination")
			}
		})
	}
	receive := func(within time.Duration) *CellMessage {
		select {
		case msg := <-got:
			return &msg
		case <-time.After(within):
			return nil
		}
	}

	payload := &HandoffPayload{NetID: 111, Epoch: 2, CommitTick: 1, TransferBlob: []byte("self-link")}
	send(payload)
	msg := receive(inprocMeshDeliveryTimeout)
	if msg == nil {
		t.Fatal("timeout: a same-host handoff never crossed the self link")
	}
	if msg.FromCellID != srcID || msg.Handoff == nil || msg.Handoff == payload ||
		msg.Handoff.NetID != 111 || string(msg.Handoff.TransferBlob) != "self-link" {
		t.Fatalf("delivered %+v (handoff %+v); want a decoded copy of %+v from %s", msg, msg.Handoff, payload, srcID)
	}

	// With the self link down nothing reaches the destination; the sender
	// keeps the handoff and delivers it when the link returns.
	hn.self.Disconnect(srcHost)
	send(&HandoffPayload{NetID: 112, Epoch: 1, CommitTick: 1})
	if msg := receive(100 * time.Millisecond); msg != nil {
		t.Fatalf("delivered %+v with the self link down: something other than the self link carries same-host traffic", msg)
	}
	if err := hn.self.Connect(srcHost, hn.self.Addr(), mesh.PeerNode); err != nil {
		t.Fatalf("reconnect the self link: %v", err)
	}
	if msg := receive(inprocMeshDeliveryTimeout); msg == nil || msg.Handoff.NetID != 112 {
		t.Fatalf("after the self link returned, delivered %+v; want the retained handoff 112", msg)
	}
}

// TestRemoteHostHandsAnEntityBetweenItsOwnCells: an entity that walks from
// one cell of a remote host into another cell of the same host is handed
// over by the full hard-cut protocol (BoundarySystem, HandoffDriver, the
// destination's acceptance, the commit-tick demote and promote), every
// message of which crosses the host's self link. With the self link down the
// entity stays Live on the source; once it is back the handoff completes.
func TestRemoteHostHandsAnEntityBetweenItsOwnCells(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{
		CellsX: 2, CellsY: 1, CellSize: 1024,
		HostIDs: []string{"host-a"},
		Driven:  true,
	})
	const hostID = "host-a"
	src := fx.CellOn(hostID, string(CellID{X: 0, Y: 0}.MeshID()))
	dst := fx.CellOn(hostID, string(CellID{X: 1, Y: 0}.MeshID()))
	if src == nil || dst == nil {
		t.Fatalf("cells not found on %s: src=%v dst=%v", hostID, src, dst)
	}
	hn := fx.(*distributedFixture).hosts[hostID].localHost().Network
	if hn == nil || hn.inproc || hn.self == nil {
		t.Fatalf("remote host %s has network %+v; want gRPC with a self link", hostID, hn)
	}

	presence := func(c *Cell, netID uint32) (EntityPresence, bool) {
		_, p, ok := c.Stage.netIDIdx.Lookup(netID)
		return p, ok
	}
	handedOver := func(netID uint32) func() bool {
		return func() bool {
			p, ok := presence(dst, netID)
			sp, sok := presence(src, netID)
			return ok && p == PresenceLive && (!sok || sp != PresenceLive)
		}
	}
	// Base-cell-local coordinates: x past the source cell's east edge is
	// in the destination cell.
	walkEast := func(netID uint32) {
		execOnLoop(t, src, func() { spawnTestEntity(src, netID, 1024+100, 100) })
	}

	walkEast(31001)
	driveUntil(t, fx.Driver(), loopJobTimeout, "entity 31001 Live on the destination cell", handedOver(31001))

	hn.self.Disconnect(hostID)
	walkEast(31002)
	if err := fx.Driver().Advance(20); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if p, ok := presence(src, 31002); !ok || p != PresenceLive {
		t.Fatalf("with the self link down, entity 31002 on the source is (%v, %v); want still Live", p, ok)
	}
	if _, ok := presence(dst, 31002); ok {
		t.Fatal("with the self link down, entity 31002 reached the destination cell")
	}
	if err := hn.self.Connect(hostID, hn.self.Addr(), mesh.PeerNode); err != nil {
		t.Fatalf("reconnect the self link: %v", err)
	}
	driveUntil(t, fx.Driver(), loopJobTimeout, "entity 31002 Live on the destination cell", handedOver(31002))
}

// TestTwoHostHandoffAcceptedRoundTrip is the end-to-end proof that the CE-004
// acceptance survives the real encode/route/decode path. The destination cell
// answers a cross-host MsgHandoff with a MsgHandoffAccepted that travels back
// through the CrossCellAction carrier, and the source cell decodes it as a
// typed acceptance rather than a cross-cell action.
func TestTwoHostHandoffAcceptedRoundTrip(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{
		CellsX:  2,
		CellsY:  2,
		HostIDs: []string{"host-a", "host-b"},
	})

	srcID := CellID{X: 0, Y: 0}.MeshID()
	dstID := CellID{X: 1, Y: 0}.MeshID()
	srcHost := fx.CellOwner(string(srcID))
	dstHost := fx.CellOwner(string(dstID))
	if srcHost == dstHost {
		t.Fatalf("expected src and dst on different hosts; both on %q", srcHost)
	}
	src := fx.CellOn(srcHost, string(srcID))
	dst := fx.CellOn(dstHost, string(dstID))
	if src == nil || dst == nil {
		t.Fatalf("cells not found: src=%v dst=%v", src, dst)
	}

	var (
		mu      sync.Mutex
		gotAck  *HandoffAckPayload
		ackChan = make(chan struct{})
	)
	src.onMessage = func(msg CellMessage) {
		if msg.Type != MsgHandoffAccepted {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if gotAck != nil {
			return
		}
		if msg.Action != nil {
			t.Error("acceptance surfaced a CrossCellAction; the carrier must be intercepted")
		}
		clone := *msg.HandoffAck
		gotAck = &clone
		close(ackChan)
	}

	payload := &HandoffPayload{NetID: 4242, Epoch: 9, CommitTick: 1000}
	if !src.Bridge.SendHandoff(dstID, payload) {
		t.Fatal("SendHandoff returned false")
	}

	select {
	case <-ackChan:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for MsgHandoffAccepted on the source cell")
	}

	mu.Lock()
	ack := *gotAck
	mu.Unlock()
	if ack.NetID != 4242 || ack.Epoch != 9 || ack.CommitTick != 1000 {
		t.Fatalf("ack = %+v, want {4242 9 1000}", ack)
	}
}
