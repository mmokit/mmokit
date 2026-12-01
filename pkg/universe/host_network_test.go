package universe

import (
	"bytes"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/internal/mesh"
	"github.com/mmokit/mmokit/pkg/logger"
	pkgnet "github.com/mmokit/mmokit/pkg/net"
)

type clientFrameTransport struct {
	result pkgnet.SendResult
	closed bool
	sent   int
}

func (t *clientFrameTransport) SendReliable([]byte) pkgnet.SendResult {
	t.sent++
	return t.result
}
func (t *clientFrameTransport) SendUnreliable([]byte) pkgnet.SendResult {
	t.sent++
	return t.result
}
func (t *clientFrameTransport) DrainInput() [][]byte   { return nil }
func (t *clientFrameTransport) DrainOpInput() [][]byte { return nil }
func (t *clientFrameTransport) InjectInput([]byte)     {}
func (t *clientFrameTransport) Close()                 { t.closed = true }

// testHostNetworkLogger returns a default logger suitable for tests.
func testHostNetworkLogger(t *testing.T) *logger.Logger {
	t.Helper()
	return logger.New()
}

// stubTransport is a mesh.Transport that records what is sent instead of
// sending it, for tests of HostNetwork's routing and of the callers above it.
// The transport's own semantics are pinned by
// TestInMemoryTransportMatchesGRPCSemantics in internal/mesh.
type stubTransport struct {
	mu    sync.Mutex
	peers map[string]mesh.PeerKind
	sent  chan stubSend
}

// stubSend is one frame a stubTransport accepted.
type stubSend struct {
	to       string
	frame    *meshpb.MeshFrame
	reliable bool
}

func newStubTransport() *stubTransport {
	return &stubTransport{peers: make(map[string]mesh.PeerKind), sent: make(chan stubSend, 64)}
}

func (s *stubTransport) Addr() string { return "stub" }

func (s *stubTransport) Connect(peerID, _ string, kind mesh.PeerKind) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.peers[peerID] = kind
	return nil
}

func (s *stubTransport) Disconnect(peerID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.peers, peerID)
}

func (s *stubTransport) Peers() []mesh.Peer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]mesh.Peer, 0, len(s.peers))
	for id, kind := range s.peers {
		out = append(out, mesh.Peer{ID: id, Addr: "stub", Kind: kind})
	}
	return out
}

func (s *stubTransport) record(peerID string, frame *meshpb.MeshFrame, reliable bool) error {
	s.mu.Lock()
	_, ok := s.peers[peerID]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: no peer %q", mesh.ErrNoRoute, peerID)
	}
	s.sent <- stubSend{to: peerID, frame: frame, reliable: reliable}
	return nil
}

func (s *stubTransport) SendLossy(peerID string, frame *meshpb.MeshFrame) bool {
	return s.record(peerID, frame, false) == nil
}

func (s *stubTransport) SendOrdered(peerID string, frame *meshpb.MeshFrame) error {
	return s.record(peerID, frame, false)
}

func (s *stubTransport) SendReliable(peerID string, frame *meshpb.MeshFrame) error {
	return s.record(peerID, frame, true)
}

func (s *stubTransport) Close() error { return nil }

// newManualHostNetwork constructs a HostNetwork over a stubTransport: no
// listener, no gRPC server. The second result is the stub, for connecting
// peers and reading what the network sent.
func newManualHostNetwork(t *testing.T) (*HostNetwork, *stubTransport) {
	t.Helper()
	stub := newStubTransport()
	return &HostNetwork{Transport: stub, hostID: "test-manual", log: testHostNetworkLogger(t)}, stub
}

// hasPeer reports whether tr holds an outbound link to peerID.
func hasPeer(tr mesh.Transport, peerID string) bool {
	for _, p := range tr.Peers() {
		if p.ID == peerID {
			return true
		}
	}
	return false
}

// waitPeers waits until tr holds a link to every ID in want.
func waitPeers(t testing.TB, tr mesh.Transport, want ...string) {
	t.Helper()
	for _, id := range want {
		waitFor(t, 2*time.Second, "mesh peer "+id, func() bool { return hasPeer(tr, id) })
	}
}

// TestHostNetworkTwoPeersRoundTrip stands up two real HostNetworks in-process
// via ":0", cross-connects them, encodes a MsgBorderFrame, sends it reliably
// from A to B, and asserts it arrives in the destination cell's Inbox on B.
func TestHostNetworkTwoPeersRoundTrip(t *testing.T) {
	hostA := NewHost("host-a")
	hostB := NewHost("host-b")

	netA, err := NewHostNetwork(hostA, ":0", testHostNetworkLogger(t), 50*time.Millisecond, testMeshTLS(t), "")
	if err != nil {
		t.Fatalf("NewHostNetwork A: %v", err)
	}
	netB, err := NewHostNetwork(hostB, ":0", testHostNetworkLogger(t), 50*time.Millisecond, testMeshTLS(t), "")
	if err != nil {
		t.Fatalf("NewHostNetwork B: %v", err)
	}
	t.Cleanup(func() {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = netA.Close() }()
		go func() { defer wg.Done(); _ = netB.Close() }()
		wg.Wait()
	})

	// Register a destination cell on host B.
	cellB := NewCell("cell_0_0", CellID{X: 0, Y: 0})
	cellB.Inbox = make(chan CellMessage, 16)
	hostB.AddCell(CellID{X: 0, Y: 0}, cellB)

	// Cross-connect.
	if err := netA.Connect("host-b", netB.Addr(), mesh.PeerNode); err != nil {
		t.Fatalf("A.Connect(B): %v", err)
	}
	if err := netB.Connect("host-a", netA.Addr(), mesh.PeerNode); err != nil {
		t.Fatalf("B.Connect(A): %v", err)
	}

	waitPeers(t, netA, "host-b")
	waitPeers(t, netB, "host-a")

	// Encode a MsgBorderFrame targeting "cell_0_0" on host B.
	msg := CellMessage{
		Type:        MsgBorderFrame,
		FromCellID:  "cell_1_0",
		BorderFrame: []byte{0x01, 0x02, 0x03},
	}
	frame, err := encodeCellMessage(msg, "cell_0_0")
	if err != nil {
		t.Fatalf("encodeCellMessage: %v", err)
	}

	if err := netA.SendReliable("host-b", frame); err != nil {
		t.Fatalf("SendReliable A→B: %v", err)
	}

	select {
	case got := <-cellB.Inbox:
		if got.Type != MsgBorderFrame {
			t.Errorf("got Type=%v, want MsgBorderFrame", got.Type)
		}
		if !bytes.Equal(got.BorderFrame, []byte{0x01, 0x02, 0x03}) {
			t.Errorf("BorderFrame payload = %v, want %v", got.BorderFrame, []byte{0x01, 0x02, 0x03})
		}
		if got.FromCellID != "cell_1_0" {
			t.Errorf("FromCellID = %q, want %q", got.FromCellID, "cell_1_0")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout: frame did not arrive in cellB.Inbox")
	}
}

func TestRouteInboundClientFrame_BackpressureClosesConnection(t *testing.T) {
	cm := pkgnet.NewConnManager()
	transport := &clientFrameTransport{
		result: pkgnet.SendResult{Disposition: pkgnet.SendBackpressure},
	}
	connID := cm.AddTransport(transport, "")

	n, _ := newManualHostNetwork(t)
	// A real ClientFrame always names the receiving gateway and carries a
	// non-zero authority epoch; production has no path that omits either.
	n.gw = &Gateway{
		id:      "gw-1",
		connMgr: cm,
		sessions: map[uint32]*localSession{
			connID: {connID: connID, hostID: "host-src", epoch: 1},
		},
	}
	frame := &meshpb.MeshFrame{Msg: &meshpb.MeshFrame_ClientFrame{
		ClientFrame: &meshpb.ClientFrame{
			GatewayId: "gw-1",
			ConnId:    connID,
			Epoch:     1,
			Data:      []byte{0x01},
		},
	}}

	if err := n.routeInboundFrame("host-src", frame); err != nil {
		t.Fatalf("routeInboundFrame: %v", err)
	}
	if !transport.closed {
		t.Fatal("backpressured client transport was not closed")
	}
	if got := cm.Get(connID); got != nil {
		t.Fatalf("backpressured connection remains registered: %T", got)
	}
}

func TestRouteInboundPlayerAssignmentPreservesStreamGenerationAcrossVCMRewrite(t *testing.T) {
	host := NewHost("host-a")
	cell := NewCell("cell_0_0", CellID{X: 0, Y: 0})
	cell.Inbox = make(chan CellMessage, 1)
	host.AddCell(CellID{X: 0, Y: 0}, cell)

	n, _ := newManualHostNetwork(t)
	n.host = host
	n.vcm = NewVirtualConnManager(n, n.log)
	frame := &meshpb.MeshFrame{
		DestCellId: string(cell.MeshID()),
		Msg: &meshpb.MeshFrame_PlayerAssignment{
			PlayerAssignment: &meshpb.PlayerAssignment{
				ConnId:           71,
				GatewayId:        "gateway-a",
				Username:         "generation-rewrite",
				ToCellId:         string(cell.MeshID()),
				Epoch:            41,
				StreamGeneration: 17,
			},
		},
	}

	if err := n.routeInboundFrame("gateway-a", frame); err != nil {
		t.Fatalf("routeInboundFrame: %v", err)
	}
	select {
	case msg := <-cell.Inbox:
		if msg.Assignment == nil {
			t.Fatal("rewritten PlayerAssignment payload is nil")
		}
		if msg.Assignment.StreamGeneration != 17 {
			t.Fatalf("StreamGeneration = %d, want 17", msg.Assignment.StreamGeneration)
		}
		_, epoch, ok := n.vcm.LookupRouteByLocal(msg.Assignment.ConnID)
		if !ok {
			t.Fatalf("VCM route missing for local conn %d", msg.Assignment.ConnID)
		}
		if epoch != 41 {
			t.Fatalf("VCM route epoch = %d, want 41", epoch)
		}
	default:
		t.Fatal("target cell received no PlayerAssignment")
	}
}

func TestRouteInboundTrackedClientFrameSendsReceiptAfterReliableOrderedEnqueue(t *testing.T) {
	cm := pkgnet.NewConnManager()
	transport := &clientFrameTransport{result: pkgnet.SendResult{
		Disposition: pkgnet.SendQueued,
		Delivery:    pkgnet.DeliveryReliableOrdered,
	}}
	connID := cm.AddTransport(transport, "")

	n, stub := newManualHostNetwork(t)
	_ = stub.Connect("host-1", "", mesh.PeerNode)
	n.gw = &Gateway{
		id:      "gw-1",
		connMgr: cm,
		sessions: map[uint32]*localSession{
			connID: {connID: connID, hostID: "host-1", epoch: 7},
		},
	}

	const token uint64 = 0x102030405
	frame := &meshpb.MeshFrame{
		Msg: &meshpb.MeshFrame_ClientFrame{ClientFrame: &meshpb.ClientFrame{
			SourceHostId: "host-1",
			ReceiptToken: token,
			GatewayId:    "gw-1",
			ConnId:       connID,
			Epoch:        7,
			Data:         []byte{0x01},
		}},
	}
	if err := n.routeInboundFrame("host-src", frame); err != nil {
		t.Fatalf("routeInboundFrame: %v", err)
	}

	select {
	case queued := <-stub.sent:
		rr := queued.frame.GetReplicationReceipt()
		ok := rr != nil
		var gotHostID string
		var gotToken uint64
		var result pkgnet.SendResult
		if ok {
			gotHostID, gotToken = rr.GetSourceHostId(), rr.GetReceiptToken()
			result, ok = receiptResult(rr)
		}
		if !ok {
			t.Fatalf("queued frame is not a valid receipt: %+v", queued.frame)
		}
		if gotHostID != "host-1" {
			t.Fatalf("receipt host = %q, want host-1", gotHostID)
		}
		if gotToken != token {
			t.Fatalf("receipt token = %d, want %d", gotToken, token)
		}
		if !result.Supports(pkgnet.DeliveryReliableOrdered) {
			t.Fatalf("receipt result = %+v, want reliable ordered", result)
		}
		if rr.GetGatewayId() != "gw-1" || rr.GetConnId() != connID || rr.GetEpoch() != 7 {
			t.Fatalf("receipt route fields = %+v", rr)
		}
		// The receipt must not ride the ClientInput arm any more, or it
		// reaches game input decoding.
		if queued.frame.GetClientInput() != nil {
			t.Fatal("receipt still occupies the ClientInput arm")
		}
	default:
		t.Fatal("gateway did not enqueue a replication receipt")
	}
}

func TestRouteInboundTrackedClientFrameDoesNotReceiptRejectedEnqueue(t *testing.T) {
	cm := pkgnet.NewConnManager()
	transport := &clientFrameTransport{result: pkgnet.SendResult{Disposition: pkgnet.SendBackpressure}}
	connID := cm.AddTransport(transport, "")

	n, stub := newManualHostNetwork(t)
	_ = stub.Connect("host-1", "", mesh.PeerNode)
	n.gw = &Gateway{
		id:      "gw-1",
		connMgr: cm,
		sessions: map[uint32]*localSession{
			connID: {connID: connID, hostID: "host-1", epoch: 3},
		},
	}

	frame := &meshpb.MeshFrame{
		Msg: &meshpb.MeshFrame_ClientFrame{ClientFrame: &meshpb.ClientFrame{
			SourceHostId: "host-1",
			ReceiptToken: 11,
			GatewayId:    "gw-1", ConnId: connID, Epoch: 3,
		}},
	}
	if err := n.routeInboundFrame("host-src", frame); err != nil {
		t.Fatalf("routeInboundFrame: %v", err)
	}
	if got := len(stub.sent); got != 0 {
		t.Fatalf("receipt queue length = %d after rejected client enqueue, want 0", got)
	}
}

// TestRouteInboundTrackedClientFrameReceiptsWeakerDelivery pins the CE-003
// distributed contract: a receipt is emitted for every SUCCESSFUL enqueue,
// carrying the delivery class actually achieved — not only for
// reliable-ordered ones.
//
// This deliberately inverts the previous assertion. Withholding the receipt
// meant a UDP client behind a separate gateway process got none at all, so the
// host's pending attempt timed out every PendingReceiptTimeoutTicks: a full
// snapshot every third tick with two dead ticks between. Reporting the real
// class is how the host learns to latch that connection to explicit client
// ACKs, and it needs no meshpb change because the payload already carries it.
func TestRouteInboundTrackedClientFrameReceiptsWeakerDelivery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		delivery pkgnet.DeliveryClass
	}{
		{"ordered", pkgnet.DeliveryOrdered},
		{"best-effort", pkgnet.DeliveryBestEffort},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cm := pkgnet.NewConnManager()
			transport := &clientFrameTransport{result: pkgnet.SendResult{
				Disposition: pkgnet.SendQueued,
				Delivery:    tc.delivery,
			}}
			connID := cm.AddTransport(transport, "")

			n, stub := newManualHostNetwork(t)
			_ = stub.Connect("host-1", "", mesh.PeerNode)
			n.gw = &Gateway{
				id:      "gw-1",
				connMgr: cm,
				sessions: map[uint32]*localSession{
					connID: {connID: connID, hostID: "host-1", epoch: 3},
				},
			}

			frame := &meshpb.MeshFrame{
				Msg: &meshpb.MeshFrame_ClientFrame{ClientFrame: &meshpb.ClientFrame{
					GatewayId: "gw-1", ConnId: connID, Epoch: 3,
					SourceHostId: "host-1", ReceiptToken: 12,
				}},
			}
			if err := n.routeInboundFrame("host-src", frame); err != nil {
				t.Fatalf("routeInboundFrame: %v", err)
			}
			if got := len(stub.sent); got != 1 {
				t.Fatalf("receipt queue length = %d, want 1", got)
			}
			queued := <-stub.sent
			rr := queued.frame.GetReplicationReceipt()
			if rr == nil {
				t.Fatal("queued frame is not a replication receipt")
			}
			result, ok := receiptResult(rr)
			if !ok {
				t.Fatal("queued receipt carries out-of-range enums")
			}
			if result.Delivery != tc.delivery {
				t.Fatalf("receipt Delivery = %v, want %v — the host latches its ACK mode from this",
					result.Delivery, tc.delivery)
			}
			if !result.Queued() {
				t.Fatalf("receipt Disposition = %v, want a queued result", result.Disposition)
			}
		})
	}
}

func TestRouteInboundTrackedClientFrameRequiresCurrentEpoch(t *testing.T) {
	cm := pkgnet.NewConnManager()
	transport := &clientFrameTransport{result: pkgnet.SendResult{
		Disposition: pkgnet.SendQueued,
		Delivery:    pkgnet.DeliveryReliableOrdered,
	}}
	connID := cm.AddTransport(transport, "")

	n, stub := newManualHostNetwork(t)
	_ = stub.Connect("host-new", "", mesh.PeerNode)
	n.gw = &Gateway{
		id:      "gw-1",
		connMgr: cm,
		sessions: map[uint32]*localSession{
			connID: {connID: connID, hostID: "host-new", epoch: 6},
		},
	}

	stale := &meshpb.MeshFrame{
		Msg: &meshpb.MeshFrame_ClientFrame{ClientFrame: &meshpb.ClientFrame{
			SourceHostId: "host-new",
			ReceiptToken: 13,
			GatewayId:    "gw-1", ConnId: connID, Epoch: 5,
		}},
	}
	if err := n.routeInboundFrame("host-src", stale); err != nil {
		t.Fatalf("routeInboundFrame: %v", err)
	}
	if transport.sent != 0 {
		t.Fatalf("stale tracked frame reached client transport %d times", transport.sent)
	}
	if got := len(stub.sent); got != 0 {
		t.Fatalf("stale tracked frame produced %d receipts", got)
	}
}

func TestRouteInboundTrackedClientFrameRequiresAuthoritativeHostAtCurrentEpoch(t *testing.T) {
	cm := pkgnet.NewConnManager()
	transport := &clientFrameTransport{result: pkgnet.SendResult{
		Disposition: pkgnet.SendQueued,
		Delivery:    pkgnet.DeliveryReliableOrdered,
	}}
	connID := cm.AddTransport(transport, "")

	n, stub := newManualHostNetwork(t)
	_ = stub.Connect("host-source", "", mesh.PeerNode)
	n.gw = &Gateway{
		id:      "gw-1",
		connMgr: cm,
		sessions: map[uint32]*localSession{
			connID: {connID: connID, hostID: "host-source", epoch: 6},
		},
	}

	// During handoff preparation the destination can have a VCM session at
	// the same epoch before the gateway's UpstreamSwitch. Its frame must not
	// reset client baselines or receive a token that belongs to either host.
	premature := &meshpb.MeshFrame{
		Msg: &meshpb.MeshFrame_ClientFrame{ClientFrame: &meshpb.ClientFrame{
			SourceHostId: "host-destination",
			ReceiptToken: 14,
			GatewayId:    "gw-1", ConnId: connID, Epoch: 6,
		}},
	}
	if err := n.routeInboundFrame("host-src", premature); err != nil {
		t.Fatalf("routeInboundFrame: %v", err)
	}
	if transport.sent != 0 {
		t.Fatalf("non-authoritative tracked frame reached client transport %d times", transport.sent)
	}
	if got := len(stub.sent); got != 0 {
		t.Fatalf("non-authoritative tracked frame produced %d receipts", got)
	}
}

// TestHostNetworkShutdownIsClean stands up two real HostNetworks, cross-
// connects them, then shuts both down and checks for goroutine leaks.
func TestHostNetworkShutdownIsClean(t *testing.T) {
	before := runtime.NumGoroutine()

	hostA := NewHost("shutdown-a")
	hostB := NewHost("shutdown-b")

	netA, err := NewHostNetwork(hostA, ":0", testHostNetworkLogger(t), 50*time.Millisecond, testMeshTLS(t), "")
	if err != nil {
		t.Fatalf("NewHostNetwork A: %v", err)
	}
	netB, err := NewHostNetwork(hostB, ":0", testHostNetworkLogger(t), 50*time.Millisecond, testMeshTLS(t), "")
	if err != nil {
		t.Fatalf("NewHostNetwork B: %v", err)
	}

	if err := netA.Connect("shutdown-b", netB.Addr(), mesh.PeerNode); err != nil {
		t.Fatalf("A.Connect: %v", err)
	}
	if err := netB.Connect("shutdown-a", netA.Addr(), mesh.PeerNode); err != nil {
		t.Fatalf("B.Connect: %v", err)
	}

	waitPeers(t, netA, "shutdown-b")
	waitPeers(t, netB, "shutdown-a")

	done := make(chan error, 2)
	go func() { done <- netA.Close() }()
	go func() { done <- netB.Close() }()

	deadline := time.After(10 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Shutdown error: %v", err)
			}
		case <-deadline:
			t.Fatal("Shutdown did not complete within 10 seconds")
		}
	}

	// grpc-go's internal goroutines drain on their own schedule after
	// Shutdown returns; poll to a deadline for the count to settle. Generous
	// slack for any that linger.
	const slack = 10
	var after int
	eventually(2*time.Second, func() bool {
		after = runtime.NumGoroutine()
		return after <= before+slack
	})
	if after > before+slack {
		t.Errorf("possible goroutine leak: before=%d after=%d (allowed slack=%d)", before, after, slack)
	}
}
