package universe

import (
	"testing"
	"time"

	"github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/pkg/logger"
)

// TestCoordTimeSync_HostObservesClock verifies that a CoordTimeSync
// message dispatched through meshControlClient reaches the host's
// ClusterClock.Observe. Exercises the dispatch path directly without
// the gRPC stack — bypasses Start/runConnection and constructs a bare
// client with only the clusterClock field populated.
func TestCoordTimeSync_HostObservesClock(t *testing.T) {
	cc := NewClusterClock()
	cli := &meshControlClient{clusterClock: cc}

	msg := &meshpb.CoordMessage{Msg: &meshpb.CoordMessage_CoordTimeSync{
		CoordTimeSync: &meshpb.CoordTimeSync{
			CoordTimeMs: uint64(time.Now().UnixMilli()) + 5_000,
			Seq:         1,
		},
	}}
	cli.dispatch(msg)

	if !cc.Observed() {
		t.Fatal("ClusterClock.Observed() must be true after CoordTimeSync dispatch")
	}
}

// TestCoordTimeSync_InitialSyncOnRegister verifies that a newly
// connecting remote host receives a CoordTimeSync on its MeshControl
// stream right after RegisterAck — without waiting for the periodic
// broadcast loop. Uses the distributed fixture so the full gRPC path
// (RegisterHost → RegisterAck → CoordTimeSync) is exercised.
//
// Task C3 closes the window where a remote host could start ticking
// cells before it has a cluster-coherent clock.
func TestCoordTimeSync_InitialSyncOnRegister(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{
		CellsX:  2,
		CellsY:  2,
		HostIDs: []string{"host-a"},
	}).(*distributedFixture)

	hostA := fx.hosts["host-a"]
	if hostA == nil {
		t.Fatal("host-a missing from distributed fixture")
	}
	if hostA.ClusterClock == nil {
		t.Fatal("host-a.ClusterClock is nil")
	}

	// Wait up to 2s for the host's ClusterClock to observe the initial
	// sync. The fixture already waits for RegisterHost to land on the
	// coord's registry, but the CoordTimeSync send races ahead of
	// registration bookkeeping — poll to close that window.
	if !eventually(10*time.Second, hostA.ClusterClock.Observed) {
		t.Fatal("host-a.ClusterClock did not Observe within 10s of RegisterHost — initial CoordTimeSync not delivered")
	}
}

// TestCoordTimeSync_PeriodicBroadcastAdvances verifies that after the
// initial observation, subsequent broadcasts continue to update the
// host's ClusterClock. Uses a short ClusterClockSyncInterval so the
// test completes in under a second.
//
// Task C4 adds a goroutine on the coordinator that ticks at
// Config.ClusterClockSyncInterval and pushes a fresh CoordTimeSync to
// every registered remote host. Without it, a host's EMA offset would
// only ever be seeded by the single initial sync and would never track
// the coordinator across transient latency spikes or long-running
// sessions.
func TestCoordTimeSync_PeriodicBroadcastAdvances(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{
		CellsX:                   2,
		CellsY:                   2,
		HostIDs:                  []string{"host-a"},
		ClusterClockSyncInterval: 100 * time.Millisecond,
	}).(*distributedFixture)

	hostA := fx.hosts["host-a"]
	if hostA == nil || hostA.ClusterClock == nil {
		t.Fatal("host-a or host-a.ClusterClock missing from fixture")
	}

	// Wait for the initial observation (sent synchronously from
	// handleHostControl right after RegisterAck).
	if !eventually(10*time.Second, hostA.ClusterClock.Observed) {
		t.Fatal("host-a.ClusterClock did not observe initial CoordTimeSync within 10s")
	}

	// Record current coordinator-space Now(), then wait for two more
	// periodic broadcasts (100ms interval) to be sent. After them the clock
	// must still be advancing. Primary assertion: the broadcast loop keeps
	// driving Observe, so Now() continues to advance. If the loop is wired
	// correctly, Now() advances roughly with wall-clock time.
	before := hostA.ClusterClock.Now()
	seqBefore := fx.coord.controlServer.clusterClockSeq.Load()
	waitFor(t, 10*time.Second, "two periodic CoordTimeSync broadcasts", func() bool {
		return fx.coord.controlServer.clusterClockSeq.Load() >= seqBefore+2
	})
	after := hostA.ClusterClock.Now()
	if after <= before {
		t.Fatalf("ClusterClock did not advance across periodic broadcasts: before=%d after=%d", before, after)
	}

	// Sanity check: the monotonic seq counter on the coord should have
	// moved past the initial handshake send. Initial + at least 2
	// periodic broadcasts → seq >= 3.
	seq := fx.coord.controlServer.clusterClockSeq.Load()
	if seq < 3 {
		t.Fatalf("expected >=3 CoordTimeSync broadcasts (initial + >=2 periodic); coord seq=%d", seq)
	}
}

// TestCellAssign_RequiresObservedClock verifies that the CellAssign
// dispatch path refuses to accept a cell assignment until the host's
// ClusterClock has observed at least one CoordTimeSync. In production
// the coordinator's RegisterAck path sends CoordTimeSync before any
// CellAssign, so this gate is purely defensive — but we pin the
// behavior so any orchestration regression that reorders the messages
// fails loudly here rather than silently emitting samples with local
// wall-time stamps.
func TestCellAssign_RequiresObservedClock(t *testing.T) {
	cc := NewClusterClock() // deliberately un-observed
	cli := &meshControlClient{
		clusterClock: cc,
		log:          logger.New(),
	}

	// With coord=nil, onCellAssign would panic in a goroutine if the
	// gate failed to short-circuit — the gate's early-return is the
	// only reason this test doesn't flake on a nil deref.
	cli.onCellAssign(&meshpb.CellAssign{CellId: "0_0"})

	if cc.Observed() {
		t.Fatal("sanity: un-observed ClusterClock unexpectedly became Observed")
	}
}

// TestClusterClock_ConvergenceOverMinute spins up coord + 2 remote hosts
// and lets the periodic CoordTimeSync broadcast fire six times at a 200ms
// cadence. After the broadcasts have had time to seed both hosts with
// cluster-coherent offsets, cross-host drift in Now() must be within a
// handful of milliseconds — the single-host network path off the coord
// sees sub-ms RTT jitter in-process, and the EMA converges to the mean.
//
// 20 ms is a generous-but-tight bound: on the test machine each host
// sees sub-ms offsets from the shared coord wall clock, so the
// difference between their Now() calls is dominated by the two RLock
// reads plus local-wall drift in the few microseconds between them.
// This test pins L1 of the Replication Timeline Redesign — if cross-
// host drift ever exceeds this bound, replication stamps can disagree
// across cell boundaries and client interpolation can teleport.
func TestClusterClock_ConvergenceOverMinute(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{
		CellsX:                   2,
		CellsY:                   2,
		HostIDs:                  []string{"host-a", "host-b"},
		ClusterClockSyncInterval: 200 * time.Millisecond,
	}).(*distributedFixture)

	hostA := fx.hosts["host-a"]
	hostB := fx.hosts["host-b"]
	if hostA == nil || hostB == nil {
		t.Fatal("distributed fixture: host-a or host-b missing")
	}
	if hostA.ClusterClock == nil || hostB.ClusterClock == nil {
		t.Fatal("distributed fixture: host ClusterClock unexpectedly nil")
	}

	waitFor(t, 2*time.Second, "host-a should observe its initial CoordTimeSync", func() bool {
		return hostA.ClusterClock.Observed()
	})
	waitFor(t, 2*time.Second, "host-b should observe its initial CoordTimeSync", func() bool {
		return hostB.ClusterClock.Observed()
	})

	// Let six periodic broadcasts go out; the sequence counter advances
	// once per broadcast.
	seq0 := fx.coord.controlServer.clusterClockSeq.Load()
	waitFor(t, 5*time.Second, "six periodic CoordTimeSync broadcasts", func() bool {
		return fx.coord.controlServer.clusterClockSeq.Load() >= seq0+6
	})

	// Read both clocks back-to-back; the gap between the reads should
	// be sub-millisecond on any reasonable machine. Any drift above 20ms
	// is a real convergence failure, not measurement noise.
	nowA := int64(hostA.ClusterClock.Now())
	nowB := int64(hostB.ClusterClock.Now())
	diff := nowA - nowB
	if diff < 0 {
		diff = -diff
	}
	if diff > 20 {
		t.Fatalf("cross-host ClusterClock drift = %d ms (hostA=%d hostB=%d), want ≤ 20 ms",
			diff, nowA, nowB)
	}
}

// TestClusterClock_ResilientToCoordDeath verifies that once a host has
// cached an offset from an initial CoordTimeSync, it continues stamping
// samples on approximately the cluster timeline even if the coordinator
// stops broadcasting. Loss of future broadcasts causes OS-clock drift to
// accumulate (microseconds per second), but the host does not lurch
// backward to local-wall time — its cached offset keeps it coherent
// within a small tolerance for the lifetime of the connection.
//
// Rather than stopping only the broadcast goroutine (the fixture's coord
// ctx controls all its goroutines together), we install a very long
// ClusterClockSyncInterval (1 hour). The initial sync fires at register
// time and seeds the offset; no periodic broadcast ever follows. After
// 3 seconds of wall time, the host's offset must still be close to its
// initial value — drift is bounded by the OS clock's short-term
// stability, typically sub-millisecond over seconds.
func TestClusterClock_ResilientToCoordDeath(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{
		CellsX:                   2,
		CellsY:                   2,
		HostIDs:                  []string{"host-a"},
		ClusterClockSyncInterval: 1 * time.Hour, // effectively never
	}).(*distributedFixture)

	hostA := fx.hosts["host-a"]
	if hostA == nil || hostA.ClusterClock == nil {
		t.Fatal("distributed fixture: host-a or its ClusterClock missing")
	}

	waitFor(t, 2*time.Second, "host-a should observe initial CoordTimeSync", func() bool {
		return hostA.ClusterClock.Observed()
	})

	offsetBefore := int64(hostA.ClusterClock.Now()) - time.Now().UnixMilli()

	// With a 1-hour broadcast interval, no periodic sync can fire during
	// the 3-second test window. This simulates coord death without needing
	// fixture-level surgery — the host must ride on its cached offset. The
	// wait is the subject: wall time passing with no sync (the real-time
	// remainder in cluster_fixture_test.go).
	time.Sleep(3 * time.Second)

	offsetAfter := int64(hostA.ClusterClock.Now()) - time.Now().UnixMilli()

	drift := offsetAfter - offsetBefore
	if drift < 0 {
		drift = -drift
	}
	if drift > 50 {
		t.Fatalf("offset drift after 3s with no broadcasts = %d ms, want ≤ 50 ms (before=%d after=%d)",
			drift, offsetBefore, offsetAfter)
	}
}
