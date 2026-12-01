package universe

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/mmokit/mmokit/internal/mesh"
	"github.com/mmokit/mmokit/pkg/metrics"
)

// inprocMeshDeliveryTimeout bounds, in wall time, how long a test waits for
// frames to cross the in-memory transport's goroutines. Healthy delivery
// takes microseconds; the margin is for -race on a loaded runner.
const inprocMeshDeliveryTimeout = 5 * time.Second

// newInprocMeshFixture is newInterCellSendFixture under
// --inproc-transport=mesh, checked to have the in-memory network attached.
func newInprocMeshFixture(t *testing.T) (coord *Process, src, dest *Cell, bridge *cellBridge) {
	t.Helper()
	coord, src, dest, bridge = newInterCellSendFixture(t, inprocMesh)
	host := coord.localHost()
	if host == nil || host.Network == nil || !host.Network.inproc {
		t.Fatal("under --inproc-transport=mesh the all preset's host has no in-memory network")
	}
	if bridge.mesh != host.Network {
		t.Fatal("the source cell's bridge does not send over the host's in-memory network")
	}
	return coord, src, dest, bridge
}

// takeInbound removes what reached c, in the order DrainInbox would process
// it (the inbox, then the mesh backlog), leaving filler out.
func takeInbound(c *Cell) []CellMessage {
	got := receiveNonFiller(c)
	for _, msg := range c.takeBacklog() {
		if msg.FromCellID != "filler" {
			got = append(got, msg)
		}
	}
	return got
}

// awaitInbound collects what reaches c until n messages have arrived, failing
// the test if they do not within inprocMeshDeliveryTimeout.
func awaitInbound(t *testing.T, c *Cell, n int) []CellMessage {
	t.Helper()
	var got []CellMessage
	eventually(inprocMeshDeliveryTimeout, func() bool {
		got = append(got, takeInbound(c)...)
		return len(got) >= n
	})
	if len(got) != n {
		t.Fatalf("%s received %d message(s) over the mesh, want %d: %+v", c.MeshID(), len(got), n, got)
	}
	return got
}

// backlogLen reports how many messages wait in c's mesh backlog.
func backlogLen(c *Cell) int {
	c.backlogMu.Lock()
	defer c.backlogMu.Unlock()
	return len(c.backlog.msgs)
}

// awaitBacklog waits until c's mesh backlog holds n messages. Each poll first
// flushes what the sender retained, as its next tick would: a burst can fill
// the transport's queue before its goroutines run, and the sender keeps what
// the queue refused.
func awaitBacklog(t *testing.T, bridge *cellBridge, c *Cell, n int) {
	t.Helper()
	if !eventually(inprocMeshDeliveryTimeout, func() bool {
		bridge.retained.flush()
		return backlogLen(c) == n
	}) {
		t.Fatalf("%s's backlog holds %d message(s), want %d (sender still retains %d)",
			c.MeshID(), backlogLen(c), n, bridge.retained.depth())
	}
}

// TestInprocMesh_CellSendsRideTheTransport is MOD-2.4's exit test for the
// send path: under --inproc-transport=mesh every cell-to-cell send (action,
// handoff, handoff acceptance, border frame, respawn) crosses the in-memory
// mesh.Transport rather than being written into the destination's inbox. The
// receiver gets a decoded copy, never the sender's pointer. With the host's
// link to itself down, control sends are retained rather than lost, lossy
// ones are dropped, and once the link is back the next tick flushes the
// retained ones in send order.
func TestInprocMesh_CellSendsRideTheTransport(t *testing.T) {
	_, src, dest, bridge := newInprocMeshFixture(t)
	network := bridge.mesh

	action := &CrossCellAction{Type: ActionTypedMessage, TargetNetID: 7, SourceCellID: string(src.MeshID()), Payload: []byte{9}}
	handoff := &HandoffPayload{NetID: 4001, Epoch: 3, CommitTick: 99, TransferBlob: []byte("blob"), ConnID: 12}
	ack := &HandoffAckPayload{NetID: 4002, Epoch: 4, CommitTick: 100}
	border := []byte{0xB0, 0x4D}

	bridge.SendAction(dest.MeshID(), action)
	if !bridge.SendHandoff(dest.MeshID(), handoff) {
		t.Fatal("SendHandoff refused a live destination")
	}
	if !bridge.SendHandoffAccepted(dest.MeshID(), ack) {
		t.Fatal("SendHandoffAccepted refused a live destination")
	}
	bridge.SendBorderFrame(dest.MeshID(), src.MeshID(), border)
	bridge.RequestRespawn(4003, "respawn-over-mesh")

	got := awaitInbound(t, dest, 5)
	if msg := got[0]; msg.Type != MsgCrossCellAction || msg.Action == action ||
		msg.Action.TargetNetID != action.TargetNetID || !bytes.Equal(msg.Action.Payload, action.Payload) {
		t.Errorf("message 0 = type %d action %+v, want a decoded copy of %+v", msg.Type, msg.Action, action)
	}
	if msg := got[1]; msg.Type != MsgHandoff || msg.Handoff == handoff || msg.Handoff.NetID != handoff.NetID ||
		msg.Handoff.Epoch != handoff.Epoch || msg.Handoff.CommitTick != handoff.CommitTick ||
		msg.Handoff.ConnID != handoff.ConnID || !bytes.Equal(msg.Handoff.TransferBlob, handoff.TransferBlob) {
		t.Errorf("message 1 = type %d handoff %+v, want a decoded copy of %+v", msg.Type, msg.Handoff, handoff)
	}
	if msg := got[2]; msg.Type != MsgHandoffAccepted || msg.HandoffAck == ack || *msg.HandoffAck != *ack {
		t.Errorf("message 2 = type %d ack %+v, want a decoded copy of %+v", msg.Type, msg.HandoffAck, ack)
	}
	if msg := got[3]; msg.Type != MsgBorderFrame || !bytes.Equal(msg.BorderFrame, border) || &msg.BorderFrame[0] == &border[0] {
		t.Errorf("message 3 = type %d border %v, want a copy of %v", msg.Type, msg.BorderFrame, border)
	}
	if msg := got[4]; msg.Type != MsgSpawnTransfer || msg.Spawn == nil || msg.Spawn.ConnID != 4003 {
		t.Errorf("message 4 = type %d spawn %+v, want the spawn transfer for conn 4003", msg.Type, msg.Spawn)
	}
	for i, msg := range got {
		if msg.FromCellID != src.MeshID() {
			t.Errorf("message %d from %q, want %q", i, msg.FromCellID, src.MeshID())
		}
	}

	// Take the host's link to itself down: nothing can cross.
	network.Disconnect(network.hostID)
	bridge.SendAction(dest.MeshID(), &CrossCellAction{Type: ActionTypedMessage, TargetNetID: 1})
	if !bridge.SendHandoff(dest.MeshID(), &HandoffPayload{NetID: 4100, Epoch: 1, CommitTick: 10}) {
		t.Fatal("SendHandoff refused while the link was down; control sends must be retained")
	}
	bridge.RequestRespawn(4101, "respawn-while-link-down")
	bridge.SendBorderFrame(dest.MeshID(), src.MeshID(), border)
	if bridge.SendHandoffAccepted(dest.MeshID(), ack) {
		t.Error("SendHandoffAccepted reported success with the link down; the destination would promote unacknowledged")
	}
	if n := bridge.retained.depth(); n != 3 {
		t.Fatalf("with the link down the sender retains %d message(s), want 3 (action, handoff, spawn transfer)", n)
	}

	if err := network.Connect(network.hostID, network.Addr(), mesh.PeerNode); err != nil {
		t.Fatalf("reconnect the host's link to itself: %v", err)
	}
	bridge.PreTick() // the sender's next tick flushes what it retained
	got = awaitInbound(t, dest, 3)
	if got[0].Type != MsgCrossCellAction || got[0].Action.TargetNetID != 1 ||
		got[1].Type != MsgHandoff || got[1].Handoff.NetID != 4100 ||
		got[2].Type != MsgSpawnTransfer || got[2].Spawn.ConnID != 4101 {
		t.Fatalf("after the link returned, delivered %+v; want action 1, handoff 4100, spawn 4101 in that order", got)
	}
	if n := bridge.retained.depth(); n != 0 {
		t.Errorf("sender still retains %d message(s) after the flush", n)
	}
}

// TestInprocMesh_FullInboxDoesNotBlockAndKeepsOrder is MOD-0.22's exit test
// under mesh: no send blocks on a full destination inbox, and every message
// still arrives in send order once the destination drains. Over the transport
// the sender cannot see the inbox, so the receiving side keeps the overflow
// (inboundBacklog) and, as soon as it holds anything, queues every later
// message behind it even when the inbox has room again.
func TestInprocMesh_FullInboxDoesNotBlockAndKeepsOrder(t *testing.T) {
	_, src, dest, bridge := newInprocMeshFixture(t)
	fillInbox(t, dest)

	const actions = 300
	handoff := &HandoffPayload{NetID: 4201, Epoch: 3, CommitTick: 99}
	forward := &ForwardInputPayload{ConnID: 4202, InputBlob: []byte{1, 2, 3}}

	var sends []func()
	sends = append(sends, func() {
		bridge.SendAction(dest.MeshID(), &CrossCellAction{Type: ActionTypedMessage, TargetNetID: 0})
	})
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
		func() { bridge.RequestRespawn(4203, "respawn-full-inbox-mesh") },
	)
	stop := make(chan struct{})
	defer close(stop)
	median := sendsWithin(t, func() { go drainForever(dest, stop) }, sends)
	if median > interCellSendBudget {
		t.Errorf("median send against a full inbox took %v, want under %v", median, interCellSendBudget)
	}

	// Everything crosses the transport and lands in the backlog. Then room
	// appears in the inbox; what arrives next must still queue behind.
	awaitBacklog(t, bridge, dest, actions+3)
	<-dest.Inbox
	bridge.SendAction(dest.MeshID(), &CrossCellAction{Type: ActionTypedMessage, TargetNetID: actions})
	awaitBacklog(t, bridge, dest, actions+4)

	got := takeInbound(dest)
	if len(got) != actions+4 {
		t.Fatalf("destination received %d messages, want %d", len(got), actions+4)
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
	if msg := got[actions]; msg.Type != MsgHandoff || msg.Handoff.NetID != handoff.NetID {
		t.Errorf("message %d = type %d, want the handoff", actions, msg.Type)
	}
	if msg := got[actions+1]; msg.Type != MsgForwardInput || msg.ForwardInput.ConnID != forward.ConnID ||
		!slices.Equal(msg.ForwardInput.InputBlob, forward.InputBlob) {
		t.Errorf("message %d = type %d, want the forwarded input", actions+1, msg.Type)
	}
	if msg := got[actions+2]; msg.Type != MsgSpawnTransfer || msg.Spawn == nil || msg.Spawn.ConnID != 4203 {
		t.Errorf("message %d = type %d spawn %+v, want the spawn transfer for conn 4203", actions+2, msg.Type, msg.Spawn)
	}
	if msg := got[actions+3]; msg.Type != MsgCrossCellAction || msg.Action.TargetNetID != actions {
		t.Errorf("message %d = type %d action %+v, want action %d", actions+3, msg.Type, msg.Action, actions)
	}
	if n := bridge.retained.depth(); n != 0 {
		t.Errorf("sender retains %d message(s); a full inbox is the receiver's to hold under mesh", n)
	}
}

// TestInprocMesh_BacklogBoundsLossyAndStopsForAStoppedCell pins the receiving
// side's bounds: cross-cell actions stop at retainedLossyCap while control
// messages still queue, a border frame is dropped on a full inbox rather than
// queued, and a cell whose loop has exited neither keeps its backlog nor
// queues anything new.
func TestInprocMesh_BacklogBoundsLossyAndStopsForAStoppedCell(t *testing.T) {
	_, src, dest, bridge := newInprocMeshFixture(t)
	fillInbox(t, dest)

	overflowBefore := metrics.InterCell().Dropped(metrics.RetainedDropOverflow)
	for i := range retainedLossyCap + 1 {
		bridge.SendAction(dest.MeshID(), &CrossCellAction{TargetNetID: uint32(i)})
	}
	bridge.SendBorderFrame(dest.MeshID(), src.MeshID(), []byte{1})
	if !bridge.SendHandoff(dest.MeshID(), &HandoffPayload{NetID: 4300, Epoch: 1, CommitTick: 10}) {
		t.Fatal("SendHandoff refused a live destination")
	}
	awaitBacklog(t, bridge, dest, retainedLossyCap+1) // the lossy cap, then the handoff
	if got := metrics.InterCell().Dropped(metrics.RetainedDropOverflow) - overflowBefore; got != 1 {
		t.Errorf("overflow drops moved by %d, want 1", got)
	}
	dest.backlogMu.Lock()
	last := dest.backlog.msgs[len(dest.backlog.msgs)-1]
	dest.backlogMu.Unlock()
	if last.Type != MsgHandoff {
		t.Errorf("last backlogged message is type %d, want the handoff past the lossy cap", last.Type)
	}

	stoppedBefore := metrics.InterCell().Dropped(metrics.RetainedDropDestStopped)
	markLoopExited(dest)
	dest.dropBacklog("test: loop exited")
	bridge.RequestRespawn(4301, "respawn-into-stopped-cell-mesh")
	if !eventually(inprocMeshDeliveryTimeout, func() bool {
		return metrics.InterCell().Dropped(metrics.RetainedDropDestStopped)-stoppedBefore == retainedLossyCap+2
	}) {
		t.Errorf("dest_stopped drops moved by %d, want %d (the backlog, then the respawn)",
			metrics.InterCell().Dropped(metrics.RetainedDropDestStopped)-stoppedBefore, retainedLossyCap+2)
	}
	if n := backlogLen(dest); n != 0 {
		t.Errorf("a stopped cell's backlog holds %d message(s), want 0", n)
	}
}

// TestInprocMesh_AddressIsNeverPublished: the in-memory network's address
// means nothing outside the process, so a process that also accepts remote
// hosts (a control listener) registers its local host with no MeshData
// address, exactly as under direct, and a remote host never dials it.
func TestInprocMesh_AddressIsNeverPublished(t *testing.T) {
	c := New(Config{
		Mode: "all", CellsX: 1, CellsY: 1, Headless: true,
		ControlListen: "127.0.0.1:0", InprocTransport: inprocMesh,
	})
	c.Build()
	t.Cleanup(c.Shutdown)

	host := c.localHost()
	if host == nil || host.Network == nil || !host.Network.inproc {
		t.Fatal("local host has no in-memory network")
	}
	rec := c.hostRegistry.Get(host.ID)
	if rec == nil {
		t.Fatalf("host %s is not in the host registry", host.ID)
	}
	if rec.GrpcAddr != "" {
		t.Errorf("host registry publishes %q for the local host; the in-memory address %q must never leave the process",
			rec.GrpcAddr, host.Network.Addr())
	}
}
