package mesh

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
)

// TestInMemoryTransportMatchesGRPCSemantics runs one conformance suite against
// GRPCTransport over loopback TLS and against MemTransport. Every assertion is
// on behaviour a caller can observe through Transport and the Handler, so a
// divergence between the two is a failure in exactly one of the subtests.
func TestInMemoryTransportMatchesGRPCSemantics(t *testing.T) {
	for _, h := range []harness{grpcHarness(), memHarness()} {
		t.Run(h.name, func(t *testing.T) {
			for _, c := range conformanceCases {
				t.Run(c.name, func(t *testing.T) { c.run(t, h.fresh(t)) })
			}
		})
	}
}

// harness builds transports of one implementation. fresh returns a factory
// scoped to one test: transports it makes are closed at cleanup.
type harness struct {
	name  string
	fresh func(t *testing.T) *factory
}

type factory struct {
	t *testing.T
	// listen starts a transport with peer ID id on addr ("" for a fresh
	// address).
	listen func(id, addr string, h Handler) Transport
	// deadAddr is an address no transport listens on.
	deadAddr func() string
}

func (f *factory) node(id string) (Transport, *recorder) {
	r := newRecorder()
	return f.listen(id, "", r.handle), r
}

func grpcHarness() harness {
	return harness{name: "grpc", fresh: func(t *testing.T) *factory {
		tlsCfg := testTLS(t)
		return &factory{
			t: t,
			listen: func(id, addr string, h Handler) Transport {
				if addr == "" {
					addr = "127.0.0.1:0"
				}
				tr, err := ListenGRPC(GRPCConfig{ID: id, Addr: addr, TLS: tlsCfg, GracePeriod: 50 * time.Millisecond, Handler: h})
				if err != nil {
					t.Fatalf("ListenGRPC(%s): %v", id, err)
				}
				t.Cleanup(func() { _ = tr.Close() })
				return tr
			},
			deadAddr: func() string {
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatalf("listen: %v", err)
				}
				addr := ln.Addr().String()
				_ = ln.Close()
				return addr
			},
		}
	}}
}

func memHarness() harness {
	return harness{name: "mem", fresh: func(t *testing.T) *factory {
		mn := NewMemNet()
		return &factory{
			t: t,
			listen: func(id, addr string, h Handler) Transport {
				tr, err := mn.Listen(MemConfig{ID: id, Addr: addr, Handler: h})
				if err != nil {
					t.Fatalf("Listen(%s): %v", id, err)
				}
				t.Cleanup(func() { _ = tr.Close() })
				return tr
			},
			deadAddr: func() string { return "mem:nobody" },
		}
	}}
}

var conformanceCases = []struct {
	name string
	run  func(t *testing.T, f *factory)
}{
	{"FIFOAcrossSendModes", testFIFOAcrossSendModes},
	{"RoutingAndSenderIdentity", testRoutingAndSenderIdentity},
	{"EmptyIdentityIsUnattributable", testEmptyIdentity},
	{"UnknownPeer", testUnknownPeer},
	{"StalledReceiverBackpressure", testStalledReceiverBackpressure},
	{"ReconnectSameAddrKeepsQueuedFrames", testReconnectSameAddrKeepsQueue},
	{"ConnectNewAddrReplacesLink", testConnectNewAddrReplaces},
	{"DisconnectDoesNotReconnect", testDisconnectDoesNotReconnect},
	{"PeerRestartReconnects", testPeerRestartReconnects},
	{"UnencodableFrameFailsAlone", testUnencodableFrameFailsAlone},
	{"ReceiverOwnsItsCopy", testReceiverOwnsItsCopy},
	{"ClosedTransportRefuses", testClosedTransportRefuses},
}

// testFIFOAcrossSendModes: the three send methods share one queue, so frames
// arrive in acceptance order whichever method accepted them.
func testFIFOAcrossSendModes(t *testing.T, f *factory) {
	a, _ := f.node("a")
	b, rb := f.node("b")
	connect(t, a, "b", b)

	const n = 300
	for i := range n {
		fr := seqFrame(i, 0)
		switch i % 3 {
		case 0:
			if !a.SendLossy("b", fr) {
				mustSend(t, a.SendOrdered("b", fr))
			}
		case 1:
			mustSend(t, a.SendOrdered("b", fr))
		case 2:
			mustSend(t, a.SendReliable("b", fr))
		}
	}
	got := rb.waitN(t, n)
	assertSeq(t, got, "a", 0, n)
}

// testRoutingAndSenderIdentity: frames reach only the named peer, the
// receiver sees the identity each sender presented at Connect, and frames
// from concurrent senders keep per-sender order.
func testRoutingAndSenderIdentity(t *testing.T, f *factory) {
	a, ra := f.node("a")
	b, rb := f.node("b")
	c, rc := f.node("c")
	connect(t, a, "b", b)
	connect(t, a, "c", c)
	connect(t, b, "c", c)

	const n = 100
	var wg sync.WaitGroup
	for _, s := range []struct {
		from Transport
		to   string
		base int
	}{{a, "b", 0}, {a, "c", 1000}, {b, "c", 2000}} {
		wg.Go(func() {
			for i := range n {
				if err := s.from.SendOrdered(s.to, seqFrame(s.base+i, 0)); err != nil {
					t.Errorf("SendOrdered → %s: %v", s.to, err)
					return
				}
			}
		})
	}
	wg.Wait()

	assertSeq(t, rb.waitN(t, n), "a", 0, n)
	gotC := rc.waitN(t, 2*n)
	var fromA, fromB []received
	for _, r := range gotC {
		switch r.from {
		case "a":
			fromA = append(fromA, r)
		case "b":
			fromB = append(fromB, r)
		default:
			t.Fatalf("c received a frame attributed to %q", r.from)
		}
	}
	assertSeq(t, fromA, "a", 1000, n)
	assertSeq(t, fromB, "b", 2000, n)
	if got := ra.count(); got != 0 {
		t.Fatalf("a received %d frames; nothing was sent to it", got)
	}
}

// testEmptyIdentity: a dialer that presents no ID is "" at the receiver,
// never something a binding check could mistake for a real peer.
func testEmptyIdentity(t *testing.T, f *factory) {
	anon, _ := f.node("")
	b, rb := f.node("b")
	connect(t, anon, "b", b)
	mustSend(t, anon.SendReliable("b", seqFrame(0, 0)))
	assertSeq(t, rb.waitN(t, 1), "", 0, 1)
}

func testUnknownPeer(t *testing.T, f *factory) {
	a, _ := f.node("a")
	if a.SendLossy("nobody", seqFrame(0, 0)) {
		t.Fatal("SendLossy to an unknown peer reported queued")
	}
	if err := a.SendOrdered("nobody", seqFrame(0, 0)); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("SendOrdered to an unknown peer = %v, want ErrNoRoute", err)
	}
	if err := a.SendReliable("nobody", seqFrame(0, 0)); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("SendReliable to an unknown peer = %v, want ErrNoRoute", err)
	}
	if err := a.Connect("ghost", f.deadAddr(), PeerNode); err == nil {
		t.Fatal("Connect to an address nobody listens on succeeded")
	}
	if p := a.Peers(); len(p) != 0 {
		t.Fatalf("failed Connect left peers %v", p)
	}
}

// testStalledReceiverBackpressure: a receiver that stops consuming backs the
// link up into the sender's queue; then SendLossy drops, SendOrdered and
// SendReliable fail with ErrBackpressure after the send deadline, and every
// frame that was accepted still arrives, in order, once the receiver resumes.
func testStalledReceiverBackpressure(t *testing.T, f *factory) {
	a, _ := f.node("a")
	b, rb := f.node("b")
	connect(t, a, "b", b)
	rb.stall(t)

	// Fill until the link and the queue behind it stay full: a single
	// SendLossy drop can be transient while the link still drains, so the
	// stall is established by SendOrdered running out its whole deadline.
	const payload = 4 << 10
	const maxAttempts = 20000
	accepted := 0
	var err error
	var elapsed time.Duration
	for ; accepted < maxAttempts; accepted++ {
		start := time.Now()
		err = a.SendOrdered("b", seqFrame(accepted, payload))
		elapsed = time.Since(start)
		if err != nil {
			break
		}
	}
	if !errors.Is(err, ErrBackpressure) {
		t.Fatalf("after %d frames to a stalled receiver SendOrdered = %v, want ErrBackpressure", accepted, err)
	}
	if elapsed < sendDeadline {
		t.Fatalf("SendOrdered gave up after %v, before the %v send deadline", elapsed, sendDeadline)
	}
	if a.SendLossy("b", seqFrame(-1, payload)) {
		t.Fatal("SendLossy queued a frame behind a full queue")
	}
	if err := a.SendReliable("b", seqFrame(-1, payload)); !errors.Is(err, ErrBackpressure) {
		t.Fatalf("SendReliable with a full queue = %v, want ErrBackpressure", err)
	}

	rb.resume()
	assertSeq(t, rb.waitN(t, accepted), "a", 0, accepted)
}

// testReconnectSameAddrKeepsQueuedFrames: a repeated Connect with an
// unchanged address and kind keeps the live link, so frames queued behind a
// stalled receiver survive it.
func testReconnectSameAddrKeepsQueue(t *testing.T, f *factory) {
	a, _ := f.node("a")
	b, rb := f.node("b")
	connect(t, a, "b", b)
	rb.stall(t)
	const n = 50
	for i := range n {
		mustSend(t, a.SendOrdered("b", seqFrame(i, 0)))
	}
	if err := a.Connect("b", b.Addr(), PeerNode); err != nil {
		t.Fatalf("repeat Connect: %v", err)
	}
	rb.resume()
	assertSeq(t, rb.waitN(t, n), "a", 0, n)
	if p := a.Peers(); len(p) != 1 || p[0] != (Peer{ID: "b", Addr: b.Addr(), Kind: PeerNode}) {
		t.Fatalf("Peers after repeat Connect = %v", p)
	}
}

// testConnectNewAddrReplaces: Connect with a different address moves the
// peer ID to the new transport, and the closed old link does not evict the
// replacement.
func testConnectNewAddrReplaces(t *testing.T, f *factory) {
	a, _ := f.node("a")
	b, rb := f.node("b")
	c, rc := f.node("c")
	connect(t, a, "b", b)
	mustSend(t, a.SendReliable("b", seqFrame(0, 0)))
	assertSeq(t, rb.waitN(t, 1), "a", 0, 1)

	if err := a.Connect("b", c.Addr(), PeerGateway); err != nil {
		t.Fatalf("Connect to the new address: %v", err)
	}
	for i := 1; i <= 3; i++ {
		mustSend(t, a.SendReliable("b", seqFrame(i, 0)))
	}
	assertSeq(t, rc.waitN(t, 3), "a", 1, 3)
	if got := rb.count(); got != 1 {
		t.Fatalf("the old address received %d frames, want only the first", got)
	}
	if p := a.Peers(); len(p) != 1 || p[0] != (Peer{ID: "b", Addr: c.Addr(), Kind: PeerGateway}) {
		t.Fatalf("Peers after replacement = %v", p)
	}
}

// testDisconnectDoesNotReconnect: Disconnect is the graceful removal; unlike
// a link failure it leaves the peer gone.
func testDisconnectDoesNotReconnect(t *testing.T, f *factory) {
	a, _ := f.node("a")
	b, rb := f.node("b")
	connect(t, a, "b", b)
	mustSend(t, a.SendReliable("b", seqFrame(0, 0)))
	rb.waitN(t, 1)

	a.Disconnect("b")
	a.Disconnect("b") // unknown now: a no-op
	if err := a.SendOrdered("b", seqFrame(1, 0)); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("SendOrdered after Disconnect = %v, want ErrNoRoute", err)
	}
	// Longer than reconnect's first backoff, so a reconnect would have run.
	time.Sleep(300 * time.Millisecond)
	if p := a.Peers(); len(p) != 0 {
		t.Fatalf("peer came back after Disconnect: %v", p)
	}
	if got := rb.count(); got != 1 {
		t.Fatalf("b received %d frames, want 1", got)
	}
}

// testPeerRestartReconnects: when a peer goes away the link fails, the peer
// is removed, and the transport reconnects on its own once something listens
// at the same address again.
func testPeerRestartReconnects(t *testing.T, f *factory) {
	a, _ := f.node("a")
	b, rb := f.node("b")
	connect(t, a, "b", b)
	mustSend(t, a.SendReliable("b", seqFrame(0, 0)))
	rb.waitN(t, 1)

	addr := b.Addr()
	if err := b.Close(); err != nil {
		t.Fatalf("Close b: %v", err)
	}
	rb2 := newRecorder()
	f.listen("b", addr, rb2.handle)

	sendUntilReceived(t, a, "a", "b", rb2, 1)
}

// testUnencodableFrameFailsAlone: a frame the wire cannot encode (invalid
// UTF-8 in a proto3 string, or larger than MaxMsgBytes) is dropped by itself.
// The frames queued before and after it arrive in order over the same link,
// and SendReliable reports ErrUnencodable rather than an indeterminate
// outcome. Before 2026-12-01 the bad frame failed the link and the frames
// queued behind it were lost, which on the all preset's in-memory self link
// was every inter-cell message on the host.
func testUnencodableFrameFailsAlone(t *testing.T, f *factory) {
	a, _ := f.node("a")
	b, rb := f.node("b")
	connect(t, a, "b", b)

	badUTF8 := &meshpb.MeshFrame{DestCellId: "\xff\xfe"}
	oversized := seqFrame(99, MaxMsgBytes)

	mustSend(t, a.SendOrdered("b", seqFrame(0, 0)))
	mustSend(t, a.SendOrdered("b", badUTF8))
	mustSend(t, a.SendOrdered("b", seqFrame(1, 0)))
	mustSend(t, a.SendOrdered("b", oversized))
	mustSend(t, a.SendOrdered("b", seqFrame(2, 0)))
	for _, bad := range []*meshpb.MeshFrame{badUTF8, oversized} {
		err := a.SendReliable("b", bad)
		if !errors.Is(err, ErrUnencodable) || errors.Is(err, ErrIndeterminate) {
			t.Fatalf("SendReliable of an unencodable frame = %v, want ErrUnencodable and not ErrIndeterminate", err)
		}
	}
	// A failed link would have removed the peer: this would be ErrNoRoute,
	// or the frame would be lost while the link reconnects.
	mustSend(t, a.SendReliable("b", seqFrame(3, 0)))

	assertSeq(t, rb.waitN(t, 4), "a", 0, 4)
	if got := a.Peers(); len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("peers after the unencodable frames = %+v, want the one link to b", got)
	}
}

// testReceiverOwnsItsCopy: what the Handler receives is its own copy. A
// receiver that rewrites a frame (routeInboundFrame rewrites PlayerAssignment)
// changes neither the sender's frame nor a later delivery of it.
func testReceiverOwnsItsCopy(t *testing.T, f *factory) {
	a, _ := f.node("a")
	var mu sync.Mutex
	var seen []string
	b := f.listen("b", "", func(_ string, fr *meshpb.MeshFrame) {
		mu.Lock()
		seen = append(seen, fr.GetDestCellId())
		mu.Unlock()
		fr.DestCellId = "rewritten"
	})
	connect(t, a, "b", b)

	fr := &meshpb.MeshFrame{DestCellId: "cell_0_0"}
	mustSend(t, a.SendReliable("b", fr))
	mustSend(t, a.SendReliable("b", fr))
	waitUntil(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(seen) == 2 })
	mu.Lock()
	defer mu.Unlock()
	if seen[0] != "cell_0_0" || seen[1] != "cell_0_0" {
		t.Fatalf("receiver saw %v, want the sender's value both times", seen)
	}
	if fr.DestCellId != "cell_0_0" {
		t.Fatalf("sender's frame was changed to %q by the receiver", fr.DestCellId)
	}
}

func testClosedTransportRefuses(t *testing.T, f *factory) {
	a, _ := f.node("a")
	b, _ := f.node("b")
	connect(t, a, "b", b)
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := a.Connect("b", b.Addr(), PeerNode); !errors.Is(err, ErrClosed) {
		t.Fatalf("Connect after Close = %v, want ErrClosed", err)
	}
	if a.SendLossy("b", seqFrame(0, 0)) {
		t.Fatal("SendLossy after Close reported queued")
	}
	if err := a.SendOrdered("b", seqFrame(0, 0)); !errors.Is(err, ErrNoRoute) {
		t.Fatalf("SendOrdered after Close = %v, want ErrNoRoute", err)
	}
	if p := a.Peers(); len(p) != 0 {
		t.Fatalf("Peers after Close = %v", p)
	}
}

// ── helpers ─────────────────────────────────────────────────────────────

type received struct {
	from string
	seq  int
}

// recorder is a Handler that records what arrives and can stall, to stand
// in for a receiver that stops consuming.
type recorder struct {
	mu   sync.Mutex
	got  []received
	gate chan struct{} // non-nil while stalled
	wake chan struct{}
}

func newRecorder() *recorder { return &recorder{wake: make(chan struct{}, 1)} }

func (r *recorder) handle(from string, fr *meshpb.MeshFrame) {
	r.mu.Lock()
	gate := r.gate
	r.mu.Unlock()
	if gate != nil {
		<-gate
	}
	seq, err := strconv.Atoi(fr.GetDestCellId())
	if err != nil {
		seq = -1
	}
	r.mu.Lock()
	r.got = append(r.got, received{from: from, seq: seq})
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// stall blocks the Handler until resume. A failing test still resumes at
// cleanup, before the transports close: a gRPC server's stop waits for its
// handlers to return.
func (r *recorder) stall(t *testing.T) {
	r.mu.Lock()
	r.gate = make(chan struct{})
	r.mu.Unlock()
	t.Cleanup(r.resume)
}

func (r *recorder) resume() {
	r.mu.Lock()
	gate := r.gate
	r.gate = nil
	r.mu.Unlock()
	if gate != nil {
		close(gate)
	}
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.got)
}

// waitN waits until at least n frames have arrived and returns a copy.
func (r *recorder) waitN(t *testing.T, n int) []received {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		r.mu.Lock()
		if len(r.got) >= n {
			out := append([]received(nil), r.got...)
			r.mu.Unlock()
			return out
		}
		have := len(r.got)
		r.mu.Unlock()
		select {
		case <-r.wake:
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatalf("received %d frames, want %d", have, n)
		}
	}
}

// seqFrame carries its sequence number in DestCellId and pads the body to
// payload bytes.
func seqFrame(seq, payload int) *meshpb.MeshFrame {
	return &meshpb.MeshFrame{
		DestCellId: strconv.Itoa(seq),
		Msg: &meshpb.MeshFrame_BorderFrame{BorderFrame: &meshpb.BorderFrame{
			FromCellId: "conformance",
			Data:       make([]byte, payload),
		}},
	}
}

// assertSeq requires got to be exactly first, first+1, … first+n-1 from one
// sender.
func assertSeq(t *testing.T, got []received, from string, first, n int) {
	t.Helper()
	if len(got) != n {
		t.Fatalf("got %d frames, want %d", len(got), n)
	}
	var bad []string
	for i, r := range got {
		if r.from != from || r.seq != first+i {
			bad = append(bad, fmt.Sprintf("#%d=%s/%d", i, r.from, r.seq))
		}
		if len(bad) == 5 {
			break
		}
	}
	if len(bad) > 0 {
		t.Fatalf("want %d frames from %q numbered %d.., got out of order or misattributed: %s",
			n, from, first, strings.Join(bad, " "))
	}
}

// sendUntilReceived resends frame seq to peerID until r has received it,
// then requires every arrival to be that frame from fromID.
// It retries even after a send reports success: a write accepted by a link
// whose far end has just died is lost in flight over gRPC, and both
// transports promise only that the link fails and the peer reconnects.
func sendUntilReceived(t *testing.T, from Transport, fromID, peerID string, r *recorder, seq int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for r.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("frame never reached %s; peers=%v", peerID, from.Peers())
		}
		_ = from.SendReliable(peerID, seqFrame(seq, 0))
		time.Sleep(20 * time.Millisecond)
	}
	got := r.waitN(t, 1)
	for _, g := range got {
		if g.from != fromID || g.seq != seq {
			t.Fatalf("received %+v, want only frame %d from the sender", got, seq)
		}
	}
}

func connect(t *testing.T, from Transport, peerID string, to Transport) {
	t.Helper()
	if err := from.Connect(peerID, to.Addr(), PeerNode); err != nil {
		t.Fatalf("Connect %s: %v", peerID, err)
	}
}

func mustSend(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("send: %v", err)
	}
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached within 10s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// testTLS is a throwaway self-signed server certificate. Peers dial with
// ClientTLSConfig, which does not verify it, exactly as in production.
func testTLS(t *testing.T) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "mesh-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("cert: %v", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS12,
	}
}
