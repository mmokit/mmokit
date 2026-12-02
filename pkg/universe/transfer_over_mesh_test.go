package universe

import (
	"sync"
	"testing"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/internal/mesh"
)

// TestAllPresetTransfersRideMeshControlAndTheMesh is MOD-2.8's exit test. In
// the `all` preset a split, a merge and a migrate between two in-process
// hosts must take the path they take between processes: the coordinator
// sends each command, commit notice and abort as a CoordMessage on the source
// host's MeshControl stream, the source ships each payload as a
// MeshFrame.CellTransfer over its HostNetwork (its self link when it is also
// the destination, the transport otherwise), and the destination reports
// Ready as a HostMessage on its own MeshControl stream. Before MOD-2.8 the
// dispatcher called the in-process executors directly and every count below
// was zero.
//
// The counts come from wrappers around the legs themselves: the coordinator's
// end of each host's control stream (sends), each host's end of it (sends),
// and the source host's self link and transport (reliable sends). The test
// runs on the driven clock.
func TestAllPresetTransfersRideMeshControlAndTheMesh(t *testing.T) {
	fx := newColocatedFixture(t, FixtureConfig{CellsX: 1, CellsY: 1, CellSize: 1024, Driven: true})
	coord := fx.Coord()
	local := coord.localHost()
	if local == nil {
		t.Fatal("the all preset built no host")
	}
	legs := countTransferLegs(t, coord, local)

	parent := CellID{X: 0, Y: 0}
	var err error
	driveUntilDone(t, fx.Driver(), splitTimeout, func() { err = coord.SplitCell(parent, true) })
	if err != nil {
		t.Fatalf("SplitCell: %v", err)
	}
	legs.expect(t, "split", map[string]int{
		"dispatch":            4,
		"payload:" + local.ID: 4,
		"ready":               4,
		"commit":              1,
	})

	driveUntilDone(t, fx.Driver(), splitTimeout, func() { err = coord.MergeCell(parent.Children()[0], true) })
	if err != nil {
		t.Fatalf("MergeCell: %v", err)
	}
	legs.expect(t, "split+merge", map[string]int{
		"dispatch":            4 + 3,
		"payload:" + local.ID: 4 + 3,
		"ready":               4 + 3,
		"commit":              1 + 1,
	})

	const destID = "host-b"
	dest := addInprocHost(t, coord, destID)
	destLegs := countTransferLegs(t, coord, dest)
	var req *CellTransferRequest
	driveUntilDone(t, fx.Driver(), splitTimeout, func() {
		if req, err = coord.orchestrator.BeginMigrate(parent, destID); err == nil {
			<-req.Done
		}
	})
	if err != nil {
		t.Fatalf("BeginMigrate: %v", err)
	}
	if req.Result != nil {
		t.Fatalf("migrate req=%d: %v", req.ID, req.Result)
	}
	legs.expect(t, "split+merge+migrate (source)", map[string]int{
		"dispatch":            4 + 3 + 1,
		"payload:" + local.ID: 4 + 3,
		"payload:" + destID:   1,
		"ready":               4 + 3,
		"commit":              1 + 1 + 1,
	})
	destLegs.expect(t, "migrate (destination)", map[string]int{
		"ready":  1,
		"commit": 1,
	})
}

// transferLegs counts the cell-transfer messages one host's legs carry, by
// leg: dispatch, commit and abort (coordinator to host), ready (host to
// coordinator, successful only), and payload:<peer> (host to peer).
type transferLegs struct {
	mu sync.Mutex
	n  map[string]int
}

func (l *transferLegs) add(leg string) {
	l.mu.Lock()
	l.n[leg]++
	l.mu.Unlock()
}

// expect fails unless the counts are exactly want (legs absent from want are
// zero).
func (l *transferLegs) expect(t *testing.T, stage string, want map[string]int) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for leg, n := range want {
		if l.n[leg] != n {
			t.Errorf("after %s: %s leg carried %d transfer messages, want %d (all legs: %v)", stage, leg, l.n[leg], n, l.n)
		}
	}
	for leg, n := range l.n {
		if _, ok := want[leg]; !ok && n != 0 {
			t.Errorf("after %s: unexpected %s leg carried %d transfer messages (all legs: %v)", stage, leg, n, l.n)
		}
	}
}

// countTransferLegs wraps h's transfer legs with counters: the coordinator's
// end of h's MeshControl stream, h's end of it, and h's self link and
// transport. Call it before the transfers it counts, while the driven loops
// are idle.
func countTransferLegs(t *testing.T, coord *Process, h *Host) *transferLegs {
	t.Helper()
	legs := &transferLegs{n: make(map[string]int)}
	srv := coord.controlServer
	srv.mu.RLock()
	cs := srv.streams[h.ID]
	srv.mu.RUnlock()
	if cs == nil {
		t.Fatalf("the coordinator holds no control stream for host %s", h.ID)
	}
	cs.sendMu.Lock()
	cs.stream = countingCoordStream{MeshControl_ControlServer: cs.stream, legs: legs}
	cs.sendMu.Unlock()

	if h.control == nil {
		t.Fatalf("host %s has no control client", h.ID)
	}
	h.control.connMu.Lock()
	if h.control.stream == nil {
		h.control.connMu.Unlock()
		t.Fatalf("host %s's control stream is not open", h.ID)
	}
	h.control.stream = countingHostStream{MeshControl_ControlClient: h.control.stream, legs: legs}
	h.control.connMu.Unlock()

	hn := h.Network
	hn.Transport = countingLink{Transport: hn.Transport, legs: legs}
	hn.self = countingLink{Transport: hn.self, legs: legs}
	return legs
}

// countingCoordStream counts the transfer commands the coordinator sends a
// host (meshControlServer.sendCoordMessageToHost).
type countingCoordStream struct {
	meshpb.MeshControl_ControlServer
	legs *transferLegs
}

func (s countingCoordStream) Send(msg *meshpb.CoordMessage) error {
	switch msg.Msg.(type) {
	case *meshpb.CoordMessage_CellTransfer:
		s.legs.add("dispatch")
	case *meshpb.CoordMessage_CellTransferCommit:
		s.legs.add("commit")
	case *meshpb.CoordMessage_CellTransferAbort:
		s.legs.add("abort")
	}
	return s.MeshControl_ControlServer.Send(msg)
}

// countingHostStream counts the successful Readies a host sends the
// coordinator (meshControlClient.send).
type countingHostStream struct {
	meshpb.MeshControl_ControlClient
	legs *transferLegs
}

func (s countingHostStream) Send(msg *meshpb.HostMessage) error {
	if ready := msg.GetCellTransferReady(); ready != nil && ready.Ok {
		s.legs.add("ready")
	}
	return s.MeshControl_ControlClient.Send(msg)
}

// countingLink counts the transfer payloads a host ships on one of its links.
type countingLink struct {
	mesh.Transport
	legs *transferLegs
}

func (l countingLink) SendReliable(peerID string, frame *meshpb.MeshFrame) error {
	if frame.GetCellTransfer() != nil {
		l.legs.add("payload:" + peerID)
	}
	return l.Transport.SendReliable(peerID, frame)
}
