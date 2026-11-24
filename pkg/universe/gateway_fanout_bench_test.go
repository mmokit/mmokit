package universe

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	pkgnet "github.com/mmokit/mmokit/pkg/net"
)

// Gateway fan-out baseline (MOD-0.3). Gateway fan-out is the Phase 3 and
// Phase 7 gate (endstate §8): MOD-3.7 replaces one MeshFrame and one receipt
// per viewer per tick with one batch per gateway per tick, MOD-3.8 removes the
// per-connection 1 ms pump ticker, and MOD-7.4 adds a UDP leg.
//
// Topology: the distributed fixture with WithGateway, so the coordinator
// process embeds a gateway with its own HostNetwork and one host-role process
// owns a single cell; the two are joined by the production MeshData gRPC
// stream over 127.0.0.1. N fake viewers attach the way an authenticated
// player ends up attached, minus the auth exchange and PlayerAssignment:
//   - a stub transport registered with the gateway's ConnManager, whose
//     connect event starts the gateway's per-connection pump
//     (gateway.go:171) as for any client;
//   - a gateway session routed to the host at epoch 1, the record
//     dispatchPostAuthAssignment stores (gateway.go:404);
//   - a VirtualConnManager session on the host keyed by (gateway, connID),
//     the record a PlayerAssignment registers there.
//
// One op is one replication tick's fan-out: for every viewer, the host drains
// that viewer's receipts and sends one tracked frame through
// VirtualConnManager.SendReplication, the call a host-side ReplicationSystem
// makes per viewer per tick. The op ends when the gateway has handed all N
// frames to their transports (HostNetwork.routeInboundFrame → ConnManager.Send).
// Receipts flow back concurrently and are drained on the next op, as the
// replication system drains them on its next tick.
//
// Each frame is gwFanoutFrameBytes, the endstate's 48 KB/s per-viewer budget at
// 20 Hz (endstate §17). Metrics:
//   - frames/s: frames delivered to viewer transports per wall second.
//   - allocs/frame: process-wide heap allocations in the timed window per
//     frame: host send, both gRPC legs, gateway routing and the receipt.
//     It also includes what the gateway's per-connection pumps allocate while
//     the op runs (lookupSession copies the session on every 1 ms tick,
//     gateway.go:750), which scales with wall time rather than frames;
//     MOD-3.8 removes it.
//   - receipts/frame: receipts drained per frame sent; about 1 in steady
//     state. It proves the receipt leg is live.
const (
	gwFanoutFrameBytes        = 2400
	gwFanoutScope      uint64 = 1
	gwFanoutHost              = "host-a"
	gwFanoutCell              = "cell_0_0"
	// gwFanoutStall fails an op whose frames never all arrive.
	gwFanoutStall = 30 * time.Second
)

func BenchmarkGatewayFanout(b *testing.B) {
	for _, viewers := range []int{100, 1000} {
		b.Run(fmt.Sprintf("viewers=%d", viewers), func(b *testing.B) {
			benchGatewayFanout(b, viewers)
		})
	}
}

func benchGatewayFanout(b *testing.B, viewers int) {
	quietStdLog(b)
	fx := newDistributedFixture(b, FixtureConfig{CellsX: 1, CellsY: 1, WithGateway: true}).(*distributedFixture)
	gw := fx.coord.gateway
	host := fx.hosts[gwFanoutHost]
	if gw == nil || gw.hostNetwork == nil || host == nil || host.vcm == nil {
		b.Fatal("fixture has no MeshData gateway or no host VirtualConnManager")
	}
	hostNet := host.localHost().Network
	waitForGatewayFanoutPeers(b, hostNet, gw)

	sink := &gwFanoutSink{done: make(chan struct{}, 1)}
	cm := fx.coord.ConnMgr
	localIDs := make([]uint32, viewers)
	connIDs := make([]uint32, viewers)
	for i := range viewers {
		connID := cm.AddTransport(&gwFanoutViewer{sink: sink}, "")
		username := fmt.Sprintf("fanout-%d", i)
		gw.mu.Lock()
		gw.sessions[connID] = &localSession{
			connID:   connID,
			username: username,
			hostID:   gwFanoutHost,
			cellID:   gwFanoutCell,
			epoch:    1,
		}
		gw.mu.Unlock()
		connIDs[i] = connID
		localIDs[i] = host.vcm.RegisterSession(SessionKey{GatewayID: gw.id, ConnID: connID}, username, 1, gwFanoutCell)
	}
	// Removing the connections stops their pumps (gateway.go:1055). Registered
	// after the fixture, so it runs before the fixture's teardown.
	b.Cleanup(func() {
		for _, id := range connIDs {
			cm.Remove(id)
		}
	})

	frame := make([]byte, gwFanoutFrameBytes)
	frame[0] = pkgnet.ChannelEvent
	// One timer re-armed per op (Reset does not allocate), so a lost frame
	// fails the op instead of hanging until the G-bench timeout.
	stall := time.NewTimer(gwFanoutStall)
	defer stall.Stop()
	var seq uint32
	var receipts int
	fanout := func() {
		sink.remaining.Store(int64(viewers))
		stall.Reset(gwFanoutStall)
		seq++
		for _, id := range localIDs {
			receipts += len(host.vcm.DrainReplicationReceipts(id, gwFanoutScope))
			if r := host.vcm.SendReplication(id, gwFanoutScope, 1, seq, frame); !r.Queued() {
				b.Fatalf("SendReplication conn=%d: disposition %d err %v", id, r.Disposition, r.Err)
			}
		}
		select {
		case <-sink.done:
		case <-stall.C:
			b.Fatalf("gateway delivered %d of %d frames", int64(viewers)-sink.remaining.Load(), viewers)
		}
	}
	// Warm-up: gRPC stream buffers and session maps reach steady size.
	for range 3 {
		fanout()
	}
	receipts = 0

	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		fanout()
	}
	b.StopTimer()
	runtime.ReadMemStats(&m1)

	frames := float64(b.N) * float64(viewers)
	if receipts == 0 {
		b.Fatal("no replication receipts came back; the receipt leg is not running")
	}
	b.ReportMetric(frames/b.Elapsed().Seconds(), "frames/s")
	b.ReportMetric(float64(m1.Mallocs-m0.Mallocs)/frames, "allocs/frame")
	b.ReportMetric(float64(receipts)/frames, "receipts/frame")
}

// waitForGatewayFanoutPeers waits until the host can reach the gateway and the
// gateway can reach the host (for receipts). Both links come from PeerList
// broadcasts that land asynchronously after the fixture returns.
func waitForGatewayFanoutPeers(b *testing.B, hostNet *HostNetwork, gw *Gateway) {
	b.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for hostNet.findGatewayPeer(gw.id) == nil {
		if time.Now().After(deadline) {
			b.Fatalf("host has no gateway peer %q", gw.id)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := gw.hostNetwork.WaitPeersReady([]string{gwFanoutHost}, 5*time.Second); err != nil {
		b.Fatalf("gateway has no peer %q: %v", gwFanoutHost, err)
	}
}

// gwFanoutSink counts frames across every viewer and signals when the op's
// last one arrives.
type gwFanoutSink struct {
	remaining atomic.Int64
	done      chan struct{}
}

// gwFanoutViewer is one fake client transport. SendUnreliable is the
// ClientFrame path (ConnManager.Send); it keeps no reference to the frame and
// reports a reliable-ordered enqueue, as a WebSocket Conn does.
type gwFanoutViewer struct{ sink *gwFanoutSink }

func (v *gwFanoutViewer) SendUnreliable([]byte) pkgnet.SendResult {
	if v.sink.remaining.Add(-1) == 0 {
		v.sink.done <- struct{}{}
	}
	return pkgnet.SendResult{Disposition: pkgnet.SendQueued, Delivery: pkgnet.DeliveryReliableOrdered}
}

// SendReliable carries only gateway-originated traffic such as ServerConfig;
// it is not part of the fan-out.
func (*gwFanoutViewer) SendReliable([]byte) pkgnet.SendResult {
	return pkgnet.SendResult{Disposition: pkgnet.SendQueued, Delivery: pkgnet.DeliveryReliableOrdered}
}
func (*gwFanoutViewer) DrainInput() [][]byte   { return nil }
func (*gwFanoutViewer) DrainOpInput() [][]byte { return nil }
func (*gwFanoutViewer) InjectInput([]byte)     {}
func (*gwFanoutViewer) Close()                 {}

var _ pkgnet.Transport = (*gwFanoutViewer)(nil)
