package universe

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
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

// newManualHostNetwork constructs a HostNetwork without binding a listener or
// starting a gRPC server. Used for tests that only need to exercise the
// channel/queue semantics (SendLossy, SendReliable backpressure, dropPeer).
func newManualHostNetwork(t *testing.T) *HostNetwork {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n := &HostNetwork{
		hostID: "test-manual",
		peers:  make(map[string]*hostPeer),
		log:    testHostNetworkLogger(t),
		ctx:    ctx,
		cancel: cancel,
	}
	t.Cleanup(cancel)
	return n
}

// newIdlePeer creates a hostPeer with a channel of the standard capacity but
// no sender goroutine — the queue never drains.
// The conn field uses a lazy grpc.ClientConn (grpc.NewClient is non-blocking)
// so conn.Close() is safe to call.
func newIdlePeer(t *testing.T, hostID string) *hostPeer {
	t.Helper()
	// Non-routable sentinel address — grpc.NewClient is lazy so this never
	// actually dials. The idle peer has no sender/receiver goroutines.
	//
	// Deliberately still insecure creds: this connection never reaches a
	// handshake, so giving it the mesh TLS posture would only obscure that
	// it is a stub. Do not "fix" it to match the production dials.
	conn, err := grpc.NewClient("localhost:1", grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("newIdlePeer grpc.NewClient: %v", err)
	}
	streamCtx, cancelStream := context.WithCancel(context.Background())
	_ = streamCtx
	p := &hostPeer{
		hostID: hostID,
		outQ:   make(chan outboundFrame, peerOutQueueSize),
		done:   make(chan struct{}),
		conn:   conn,
		cancel: cancelStream,
	}
	// Close done immediately — no sender goroutine will close it.
	close(p.done)
	t.Cleanup(func() { _ = conn.Close() })
	return p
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
		go func() { defer wg.Done(); _ = netA.Shutdown() }()
		go func() { defer wg.Done(); _ = netB.Shutdown() }()
		wg.Wait()
	})

	// Register a destination cell on host B.
	cellB := NewCell("cell_0_0", CellID{X: 0, Y: 0})
	cellB.Inbox = make(chan CellMessage, 16)
	hostB.AddCell(CellID{X: 0, Y: 0}, cellB)

	// Cross-connect.
	if err := netA.ConnectPeer("host-b", netB.Addr(), peerKindNode); err != nil {
		t.Fatalf("A.ConnectPeer(B): %v", err)
	}
	if err := netB.ConnectPeer("host-a", netA.Addr(), peerKindNode); err != nil {
		t.Fatalf("B.ConnectPeer(A): %v", err)
	}

	if err := netA.WaitPeersReady([]string{"host-b"}, 2*time.Second); err != nil {
		t.Fatalf("A WaitPeersReady: %v", err)
	}
	if err := netB.WaitPeersReady([]string{"host-a"}, 2*time.Second); err != nil {
		t.Fatalf("B WaitPeersReady: %v", err)
	}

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

// TestHostNetworkSendLossyDropsOnFullQueue verifies that SendLossy returns
// false once the peer's outbound queue is at capacity.
func TestHostNetworkSendLossyDropsOnFullQueue(t *testing.T) {
	n := newManualHostNetwork(t)
	peer := newIdlePeer(t, "peer")
	n.peers["peer"] = peer

	frame := &meshpb.MeshFrame{DestCellId: "cell_0_0"}

	for i := 0; i < peerOutQueueSize; i++ {
		if ok := n.SendLossy("peer", frame); !ok {
			t.Fatalf("send %d unexpectedly failed; queue should not be full yet", i)
		}
	}

	if got := len(peer.outQ); got != cap(peer.outQ) {
		t.Fatalf("queue not full: len=%d cap=%d", got, cap(peer.outQ))
	}

	if ok := n.SendLossy("peer", frame); ok {
		t.Fatal("expected drop on full queue, got true")
	}
}

func TestRouteInboundClientFrame_BackpressureClosesConnection(t *testing.T) {
	cm := pkgnet.NewConnManager()
	transport := &clientFrameTransport{
		result: pkgnet.SendResult{Disposition: pkgnet.SendBackpressure},
	}
	connID := cm.AddTransport(transport, "")

	n := newManualHostNetwork(t)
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

	n := newManualHostNetwork(t)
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

	n := newManualHostNetwork(t)
	peer := newIdlePeer(t, "host-1")
	peer.kind = peerKindNode
	n.peers["host-1"] = peer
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
	case queued := <-peer.outQ:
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

	n := newManualHostNetwork(t)
	peer := newIdlePeer(t, "host-1")
	peer.kind = peerKindNode
	n.peers["host-1"] = peer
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
	if got := len(peer.outQ); got != 0 {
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

			n := newManualHostNetwork(t)
			peer := newIdlePeer(t, "host-1")
			peer.kind = peerKindNode
			n.peers["host-1"] = peer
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
			if got := len(peer.outQ); got != 1 {
				t.Fatalf("receipt queue length = %d, want 1", got)
			}
			queued := <-peer.outQ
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

	n := newManualHostNetwork(t)
	peer := newIdlePeer(t, "host-new")
	peer.kind = peerKindNode
	n.peers["host-new"] = peer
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
	if got := len(peer.outQ); got != 0 {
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

	n := newManualHostNetwork(t)
	authorityPeer := newIdlePeer(t, "host-source")
	authorityPeer.kind = peerKindNode
	n.peers["host-source"] = authorityPeer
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
	if got := len(authorityPeer.outQ); got != 0 {
		t.Fatalf("non-authoritative tracked frame produced %d receipts", got)
	}
}

// TestHostNetworkSendReliableQueueBackpressureDeadline fills a peer queue to
// capacity then asserts SendReliable returns a "queue backpressure" error
// within peerSendDeadline + reasonable slack.
func TestHostNetworkSendReliableQueueBackpressureDeadline(t *testing.T) {
	n := newManualHostNetwork(t)
	peer := newIdlePeer(t, "peer")
	n.peers["peer"] = peer

	frame := &meshpb.MeshFrame{DestCellId: "cell_0_0"}

	// Pre-fill the queue via the channel directly so we skip the mutex path.
	for i := 0; i < peerOutQueueSize; i++ {
		peer.outQ <- outboundFrame{frame: frame}
	}

	start := time.Now()
	err := n.SendReliable("peer", frame)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected error from SendReliable on full queue, got nil")
	}
	if !strings.Contains(err.Error(), "queue backpressure") {
		t.Errorf("error %q does not contain \"queue backpressure\"", err.Error())
	}

	const slack = time.Second
	if elapsed > peerSendDeadline+slack {
		t.Errorf("SendReliable took %v, want <= %v", elapsed, peerSendDeadline+slack)
	}
}

func TestHostNetworkSendReliablePostEnqueueTimeoutIsIndeterminate(t *testing.T) {
	n := newManualHostNetwork(t)
	peer := newIdlePeer(t, "peer")
	n.peers["peer"] = peer

	err := n.SendReliable("peer", &meshpb.MeshFrame{DestCellId: "cell_0_0"})
	if !errors.Is(err, errPeerIndeterminate) {
		t.Fatalf("SendReliable error = %v, want errPeerIndeterminate", err)
	}
	if errors.Is(err, errPeerBackpressure) {
		t.Fatalf("post-enqueue timeout was misclassified as backpressure: %v", err)
	}
}

// TestHostNetworkSendReliableUnknownPeer verifies SendReliable returns a
// "no peer" error when the target hostID is not registered.
func TestHostNetworkSendReliableUnknownPeer(t *testing.T) {
	n := newManualHostNetwork(t)

	frame := &meshpb.MeshFrame{DestCellId: "cell_0_0"}
	err := n.SendReliable("nope", frame)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "no peer") {
		t.Errorf("error %q does not contain \"no peer\"", err.Error())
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

	if err := netA.ConnectPeer("shutdown-b", netB.Addr(), peerKindNode); err != nil {
		t.Fatalf("A.ConnectPeer: %v", err)
	}
	if err := netB.ConnectPeer("shutdown-a", netA.Addr(), peerKindNode); err != nil {
		t.Fatalf("B.ConnectPeer: %v", err)
	}

	if err := netA.WaitPeersReady([]string{"shutdown-b"}, 2*time.Second); err != nil {
		t.Fatalf("A WaitPeersReady: %v", err)
	}
	if err := netB.WaitPeersReady([]string{"shutdown-a"}, 2*time.Second); err != nil {
		t.Fatalf("B WaitPeersReady: %v", err)
	}

	done := make(chan error, 2)
	go func() { done <- netA.Shutdown() }()
	go func() { done <- netB.Shutdown() }()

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

// TestHostNetworkDropPeerIdempotent verifies that dropPeer is idempotent
// and that pointer-identity prevents a stale peer from evicting a replacement.
func TestHostNetworkDropPeerIdempotent(t *testing.T) {
	n := newManualHostNetwork(t)

	peer1 := newIdlePeer(t, "peer")
	peer2 := newIdlePeer(t, "peer")

	// Subtest 1: double-drop the same peer must not panic.
	n.peers["peer"] = peer1
	n.dropPeer(peer1)
	if _, ok := n.peers["peer"]; ok {
		t.Error("peer still in map after first dropPeer")
	}
	n.dropPeer(peer1) // second call — must be a no-op
	if _, ok := n.peers["peer"]; ok {
		t.Error("peer re-appeared in map after second dropPeer")
	}

	// Subtest 2: pointer-identity guard — peer2 replaces peer1 in the map;
	// a stale dropPeer(peer1) must not evict peer2.
	n.peers["peer"] = peer2
	n.dropPeer(peer1)
	got, ok := n.peers["peer"]
	if !ok || got != peer2 {
		t.Error("pointer-identity guard failed: peer2 was incorrectly removed by dropPeer(peer1)")
	}

	// Clean up peer2.
	n.dropPeer(peer2)
	if _, ok := n.peers["peer"]; ok {
		t.Error("peer2 still in map after explicit dropPeer(peer2)")
	}
}

// TestConnectPeerAfterShutdownDoesNotPanic covers the window between
// ConnectPeer opening its stream and writing the peer into the map.
//
// The production interleaving: reconnectPeer checks n.ctx.Err() and dials,
// the dial and stream-open succeed while the network is still live, the
// goroutine is descheduled, Shutdown runs to completion — cancelling the root
// context AND nilling the peers map, both under the same lock — and ConnectPeer
// then resumes at its map write. That write panicked with "assignment to entry
// in nil map", reproducing roughly one run in three under
// `go test -race ./pkg/universe ./examples/cube3d`.
//
// The test nils the map directly rather than calling Shutdown, and that is
// deliberate: Shutdown cancels the context first, so a post-Shutdown
// ConnectPeer fails at stream-open and never reaches the guard. Only the
// intermediate state — stream opened, map gone — exercises it, and ordering
// that against a real Shutdown needs a hook in production code that exists
// solely for the test.
func TestConnectPeerAfterShutdownDoesNotPanic(t *testing.T) {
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
		_ = netA.Shutdown()
		_ = netB.Shutdown()
	})

	netA.mu.Lock()
	netA.peers = nil
	netA.mu.Unlock()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ConnectPeer panicked on a shut-down network: %v", r)
		}
	}()
	err = netA.ConnectPeer("host-b", netB.Addr(), peerKindNode)
	if !errors.Is(err, ErrHostNetworkClosed) {
		t.Fatalf("ConnectPeer returned %v, want ErrHostNetworkClosed", err)
	}
}
