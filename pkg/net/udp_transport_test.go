package net

import (
	"net"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/net/udpcrypto"
	"github.com/mmokit/mmokit/pkg/net/udpproto"
)

// cryptoPair returns a server-role session for a transport plus the paired
// client-role session a test uses to seal packets that transport will accept.
//
// Inbound handlers take sealed bodies now, so a test cannot hand them plaintext
// — which is the point: there is no path into a session that skips
// authentication, including from a test.
func cryptoPair(t *testing.T) (server, client *udpcrypto.Session) {
	t.Helper()
	var key udpcrypto.Key
	for i := range key {
		key[i] = byte(i * 7)
	}
	salt := udpproto.SessionSalt(0xAAAA, 0xBBBB)
	srv, err := udpcrypto.NewSession(key, udpcrypto.RoleServer, salt)
	if err != nil {
		t.Fatalf("server session: %v", err)
	}
	cli, err := udpcrypto.NewSession(key, udpcrypto.RoleClient, salt)
	if err != nil {
		t.Fatalf("client session: %v", err)
	}
	return srv, cli
}

// cryptoTransport builds a bare transport wired to a fresh session pair.
func cryptoTransport(t *testing.T) (*UDPTransport, *udpcrypto.Session) {
	t.Helper()
	srv, cli := cryptoPair(t)
	return &UDPTransport{crypto: srv}, cli
}

// feedReliable seals payload as the client and delivers it to tr.
func feedReliable(t *testing.T, tr *UDPTransport, cli *udpcrypto.Session, seq uint16, payload []byte) {
	t.Helper()
	hdr, sealed, err := cli.SealWithHeader(payload, func(ctr uint64) []byte {
		return udpproto.EncodeReliableHeader(tr.token, seq, ctr)
	})
	if err != nil {
		t.Fatalf("seal reliable: %v", err)
	}
	counter := binaryBEUint64(hdr[8:16])
	tr.handleReliable(seq, counter, hdr, sealed)
}

// feedUnreliable seals payload as the client and delivers it to tr.
func feedUnreliable(t *testing.T, tr *UDPTransport, cli *udpcrypto.Session, payload []byte) {
	t.Helper()
	hdr, sealed, err := cli.SealWithHeader(payload, func(ctr uint64) []byte {
		return udpproto.EncodeUnreliableHeader(tr.token, ctr)
	})
	if err != nil {
		t.Fatalf("seal unreliable: %v", err)
	}
	tr.handleUnreliable(binaryBEUint64(hdr[6:14]), hdr, sealed)
}

// feedACK seals an ack body as the client and delivers it to tr.
func feedACK(t *testing.T, tr *UDPTransport, cli *udpcrypto.Session, ackSeq uint16, ackBits uint32) {
	t.Helper()
	body := udpproto.EncodeACKBody(ackSeq, ackBits)
	hdr, sealed, err := cli.SealWithHeader(body, func(ctr uint64) []byte {
		return udpproto.EncodeACKHeader(tr.token, ctr)
	})
	if err != nil {
		t.Fatalf("seal ack: %v", err)
	}
	tr.handleACK(binaryBEUint64(hdr[6:14]), hdr, sealed)
}

func binaryBEUint64(b []byte) uint64 {
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	return v
}

func TestUDPTransport_SendReliableClosedDoesNotRetainFrame(t *testing.T) {
	srvSess0, _ := cryptoPair(t)
	tr := &UDPTransport{closed: true, crypto: srvSess0}

	result := tr.SendReliable([]byte("critical"))
	if result.Disposition != SendClosed {
		t.Fatalf("SendReliable disposition = %v, want closed", result.Disposition)
	}
	if tr.sendSeq != 0 {
		t.Fatalf("SendReliable advanced sequence to %d on closed transport", tr.sendSeq)
	}
	for i := range tr.sendBuf {
		if tr.sendBuf[i].used {
			t.Fatalf("closed SendReliable retained retransmit slot %d", i)
		}
	}
}

func TestUDPTransport_MarkAckedRequiresExactSequenceIdentity(t *testing.T) {
	tr, _ := cryptoTransport(t)
	const currentSeq uint16 = 300
	idx := currentSeq % reliableBufSize
	tr.sendBuf[idx] = reliableEntry{
		seq:     currentSeq,
		payload: []byte("current"),
		used:    true,
	}

	// Sequence 44 aliases the same ring slot as 300. Its delayed ACK must not
	// clear the current packet occupying that slot.
	tr.markAcked(44)
	if !tr.sendBuf[idx].used || tr.sendBuf[idx].seq != currentSeq {
		t.Fatalf("stale ACK cleared current slot: %+v", tr.sendBuf[idx])
	}

	tr.markAcked(currentSeq)
	if tr.sendBuf[idx].used || tr.sendBuf[idx].payload != nil {
		t.Fatalf("exact ACK did not release slot: %+v", tr.sendBuf[idx])
	}
}

func TestUDPTransport_SendReliableDoesNotOverwriteFullWindow(t *testing.T) {
	tr, _ := cryptoTransport(t)
	tr.sendBuf[0] = reliableEntry{
		seq:     0,
		payload: []byte("unacked"),
		used:    true,
	}

	result := tr.SendReliable([]byte("replacement"))
	if result.Disposition != SendBackpressure {
		t.Fatalf("full-window disposition = %v, want backpressure", result.Disposition)
	}
	if tr.sendSeq != 0 {
		t.Fatalf("full-window send advanced sequence to %d", tr.sendSeq)
	}
	if got := string(tr.sendBuf[0].payload); got != "unacked" {
		t.Fatalf("full-window send overwrote payload with %q", got)
	}
}

// A channel-0x01 frame must land in the op queue (channel byte stripped),
// a channel-0x00 frame in the event queue, and the queues must be
// independent. This is the path auth + every typed op rides.
func TestUDPTransport_RoutePayloadDemuxesChannels(t *testing.T) {
	tr, _ := cryptoTransport(t)

	tr.routePayload([]byte{ChannelOperation, 0xAA, 0xBB}) // op
	tr.routePayload([]byte{ChannelEvent, 0x11, 0x22})     // event

	ops := tr.DrainOpInput()
	if len(ops) != 1 {
		t.Fatalf("DrainOpInput: got %d msgs, want 1", len(ops))
	}
	if !slices.Equal(ops[0], []byte{0xAA, 0xBB}) {
		t.Fatalf("op payload = %v, want [170 187]", ops[0])
	}

	evs := tr.DrainInput()
	if len(evs) != 1 {
		t.Fatalf("DrainInput: got %d msgs, want 1", len(evs))
	}
	if !slices.Equal(evs[0], []byte{0x11, 0x22}) {
		t.Fatalf("event payload = %v, want [17 34]", evs[0])
	}

	// Draining clears the queue.
	if got := tr.DrainOpInput(); got != nil {
		t.Fatalf("DrainOpInput after drain = %v, want nil", got)
	}
}

// A frame whose leading byte is neither 0x00 nor 0x01 names a channel this
// build does not implement, and is rejected.
//
// It used to be forwarded to the event queue as a "legacy pre-channel-prefix
// event" with its bytes intact — while the WebSocket path forwarded the same
// byte as an event with the byte STRIPPED. One wire byte, two payloads,
// decided by which transport carried it. Nothing produces such a frame: every
// generated SDK writes an explicit channel byte. Guessing on a framing
// disagreement is what CE-009 exists to stop, so both transports now reject.
func TestUDPTransport_RoutePayloadUnknownChannelRejected(t *testing.T) {
	tr, _ := cryptoTransport(t)
	tr.routePayload([]byte{0x42, 0x99})

	if evs := tr.DrainInput(); evs != nil {
		t.Fatalf("unknown-channel frame reached the event queue: %v", evs)
	}
	if got := tr.DrainOpInput(); got != nil {
		t.Fatalf("unknown-channel frame reached the op queue: %v", got)
	}
	if got := tr.UnknownChannelDrops(); got != 1 {
		t.Fatalf("UnknownChannelDrops = %d, want 1 — a rejected frame must be counted, not silent", got)
	}
}

// The reliable inbound path (handleReliable) is what typed ops use. Verify
// an op frame delivered reliably surfaces via DrainOpInput.
func TestUDPTransport_ReliableOpFrameReachesOpQueue(t *testing.T) {
	tr, cli := cryptoTransport(t)
	feedReliable(t, tr, cli, 1, []byte{ChannelOperation, 0x01, 0x02, 0x03})

	ops := tr.DrainOpInput()
	if len(ops) != 1 || !slices.Equal(ops[0], []byte{0x01, 0x02, 0x03}) {
		t.Fatalf("reliable op frame routing = %v, want [[1 2 3]]", ops)
	}
}

func TestUDPTransport_ReliableReceiveDeduplicatesRetransmits(t *testing.T) {
	tr, cli := cryptoTransport(t)
	payload := []byte{ChannelEvent, 0xAA}

	feedReliable(t, tr, cli, 7, payload)
	feedReliable(t, tr, cli, 7, payload)
	feedReliable(t, tr, cli, 8, []byte{ChannelEvent, 0xBB})
	feedReliable(t, tr, cli, 7, payload) // older duplicate already represented in recvBits

	events := tr.DrainInput()
	if len(events) != 2 {
		t.Fatalf("reliable retransmits delivered %d events, want 2", len(events))
	}
	if !slices.Equal(events[0], []byte{0xAA}) || !slices.Equal(events[1], []byte{0xBB}) {
		t.Fatalf("reliable event order/content = %v", events)
	}
}

func TestUDPTransport_ReliableReceiveAcceptsUnseenOutOfOrderPacket(t *testing.T) {
	tr, cli := cryptoTransport(t)

	feedReliable(t, tr, cli, 10, []byte{ChannelEvent, 10})
	feedReliable(t, tr, cli, 12, []byte{ChannelEvent, 12})
	feedReliable(t, tr, cli, 11, []byte{ChannelEvent, 11})
	feedReliable(t, tr, cli, 11, []byte{ChannelEvent, 11})

	events := tr.DrainInput()
	want := [][]byte{{10}, {12}, {11}}
	if !slices.EqualFunc(events, want, slices.Equal) {
		t.Fatalf("out-of-order reliable events = %v, want %v", events, want)
	}
}

func TestUDPTransport_ConcurrentDuplicateReliableDeliveredOnce(t *testing.T) {
	tr, cli := cryptoTransport(t)
	const callers = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(callers)
	for range callers {
		go func() {
			defer wg.Done()
			<-start
			feedReliable(t, tr, cli, 42, []byte{ChannelEvent, 0xCC})
		}()
	}

	close(start)
	wg.Wait()
	events := tr.DrainInput()
	if len(events) != 1 || !slices.Equal(events[0], []byte{0xCC}) {
		t.Fatalf("concurrent duplicate deliveries = %v, want [[204]]", events)
	}
}

func TestUDPTransport_ACKSnapshotDoesNotClearLaterReceive(t *testing.T) {
	tr, cli := cryptoTransport(t)
	feedReliable(t, tr, cli, 10, nil)

	ackSeq, ackBits, ok := tr.takePendingACK()
	if !ok || ackSeq != 10 || ackBits != 0 {
		t.Fatalf("first ACK snapshot = (%d, %08x, %v), want (10, 0, true)", ackSeq, ackBits, ok)
	}

	// This receive occurs after the earlier ACK was snapshotted but before its
	// hypothetical socket write completes. It must remain dirty.
	feedReliable(t, tr, cli, 11, nil)
	ackSeq, ackBits, ok = tr.takePendingACK()
	if !ok || ackSeq != 11 || ackBits != 1 {
		t.Fatalf("later ACK snapshot = (%d, %08x, %v), want (11, 1, true)", ackSeq, ackBits, ok)
	}
}

func TestAdvanceUDPClockNeverRegresses(t *testing.T) {
	var clock atomic.Int64
	clock.Store(100)
	advanceUDPClock(&clock, 90)
	if got := clock.Load(); got != 100 {
		t.Fatalf("clock regressed to %d, want 100", got)
	}
	advanceUDPClock(&clock, 110)
	if got := clock.Load(); got != 110 {
		t.Fatalf("clock did not advance: got %d, want 110", got)
	}
}

func TestUDPTransport_ConcurrentHandlersMaintenanceAndClose(t *testing.T) {
	// A zero UDPConn returns a normal write error, which lets this test exercise
	// all synchronization paths without binding a port or depending on sleeps.
	srvSess, cli := cryptoPair(t)
	tr := &UDPTransport{
		crypto: srvSess,
		server: &UDPServer{conn: &net.UDPConn{}},
		addr:   netip.AddrPort{},
		done:   make(chan struct{}),
	}
	nowTick := udpClockStamp(time.Now())
	tr.lastRecvTick.Store(nowTick)
	tr.lastSendTick.Store(nowTick)

	const iterations = 500
	start := make(chan struct{})
	var wg sync.WaitGroup
	run := func(fn func(int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := range iterations {
				fn(i)
			}
		}()
	}

	run(func(i int) { feedReliable(t, tr, cli, uint16(i), nil) })
	run(func(int) { feedUnreliable(t, tr, cli, nil) })
	run(func(i int) { feedACK(t, tr, cli, uint16(i), uint32(i)) })
	run(func(int) {
		if !tr.maintenanceTick(time.Now()) {
			t.Error("maintenance tick unexpectedly stopped")
		}
	})
	run(func(i int) {
		tr.SendUnreliable([]byte{byte(i)})
		tr.Close()
	})

	close(start)
	wg.Wait()
}

func TestUDPTransport_ReliableLifetimeSurvivesRetransmits(t *testing.T) {
	server := &UDPServer{
		conn:    &net.UDPConn{},
		byToken: make(map[uint32]*UDPTransport),
		byAddr:  make(map[netip.AddrPort]*UDPTransport),
		connIDs: make(map[*UDPTransport]uint32),
	}
	srvSessX, _ := cryptoPair(t)
	tr := &UDPTransport{
		crypto: srvSessX,
		server: server,
		addr:   netip.AddrPort{},
		token:  0xABCDEF01,
		done:   make(chan struct{}),
	}
	server.byToken[tr.token] = tr
	server.byAddr[tr.addr] = tr

	firstSentAt := time.Now()
	tr.lastRecvTick.Store(udpClockStamp(firstSentAt))
	tr.lastSendTick.Store(udpClockStamp(firstSentAt))
	tr.sendBuf[0] = reliableEntry{
		seq:         0,
		payload:     []byte("never-acked"),
		firstSentAt: firstSentAt,
		lastSentAt:  firstSentAt,
		used:        true,
	}

	// Repeated maintenance retransmits the frame and advances only the cadence
	// timestamp. Peer traffic keeps the connection itself alive.
	for _, elapsed := range []time.Duration{
		retransmitInterval,
		2 * time.Second,
		4*time.Second + 900*time.Millisecond,
	} {
		now := firstSentAt.Add(elapsed)
		advanceUDPClock(&tr.lastRecvTick, udpClockStamp(now))
		if !tr.maintenanceTick(now) {
			t.Fatalf("maintenance stopped at %v before reliable lifetime expired", elapsed)
		}
		if !tr.sendBuf[0].used {
			t.Fatalf("reliable slot released early at %v", elapsed)
		}
		if !tr.sendBuf[0].firstSentAt.Equal(firstSentAt) {
			t.Fatalf("retransmit moved firstSentAt from %v to %v", firstSentAt, tr.sendBuf[0].firstSentAt)
		}
		if !tr.sendBuf[0].lastSentAt.Equal(now) {
			t.Fatalf("lastSentAt = %v after maintenance at %v", tr.sendBuf[0].lastSentAt, now)
		}
	}

	deadline := firstSentAt.Add(reliableTimeout + time.Nanosecond)
	advanceUDPClock(&tr.lastRecvTick, udpClockStamp(deadline))
	if tr.maintenanceTick(deadline) {
		t.Fatal("maintenance continued after reliable lifetime expired")
	}
	select {
	case <-tr.done:
	default:
		t.Fatal("reliable timeout did not close transport")
	}
	if tr.sendBuf[0].used || tr.sendBuf[0].payload != nil {
		t.Fatalf("reliable timeout retained ring slot: %+v", tr.sendBuf[0])
	}
	if server.byToken[tr.token] != nil || server.byAddr[tr.addr] != nil {
		t.Fatal("reliable timeout did not remove transport routes")
	}
}
