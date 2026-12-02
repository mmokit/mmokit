package universe

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/logger"
)

const msNs = int64(time.Millisecond)

// TestClusterClock_NowBeforeObserveFallsBackToLocalWall ensures pre-sync
// code paths still return a usable number (local wall-clock ms). The
// caller is responsible for gating on Observed() before taking any
// action that requires cluster-coherent timestamps.
func TestClusterClock_NowBeforeObserveFallsBackToLocalWall(t *testing.T) {
	c := NewClusterClock()
	if c.Observed() {
		t.Fatal("fresh clock must report Observed()=false")
	}
	before := uint64(time.Now().UnixMilli())
	got := c.Now()
	after := uint64(time.Now().UnixMilli())
	if got < before || got > after {
		t.Fatalf("pre-Observe Now() = %d; want in [%d,%d]", got, before, after)
	}
}

// TestClusterClock_FirstObserveSnapsOffset verifies the first observation
// sets the offset exactly to (coord - local), regardless of EMA alpha.
func TestClusterClock_FirstObserveSnapsOffset(t *testing.T) {
	c := NewClusterClock()
	local := time.Now().UnixMilli() * msNs
	coord := uint64(local/msNs) + 1_000 // coord is 1 second ahead of us
	c.observeAt(coord, 1, local)
	if !c.Observed() {
		t.Fatal("after Observe, Observed() must be true")
	}
	if got, want := c.nowAt(local), int64(coord)*msNs; got != want {
		t.Fatalf("NowNs() after first observe = %d; want %d (coord)", got, want)
	}
}

// TestClusterClock_SubMillisecondLocalClockKeepsZeroOffset pins the
// truncation in observeAt: CoordTimeSync carries whole milliseconds, so a
// host reading the coordinator's own wall clock in the middle of a
// millisecond must still get offset zero, or its cluster clock would read up
// to a millisecond early and its ticks would trail the coordinator's at
// every slot boundary of a rate that does not divide 1000.
func TestClusterClock_SubMillisecondLocalClockKeepsZeroOffset(t *testing.T) {
	c := NewClusterClock()
	local := int64(1_700_000_000_016_666_666) // inside a millisecond
	c.observeAt(uint64(local/msNs), 1, local)
	if got := c.nowAt(local); got != local {
		t.Fatalf("NowNs() = %d; want the local clock %d to the nanosecond", got, local)
	}
}

// TestClusterClock_EMAConvergesTowardCoord verifies subsequent
// observations converge the offset EMA toward coord's clock.
func TestClusterClock_EMAConvergesTowardCoord(t *testing.T) {
	c := NewClusterClock()
	local := int64(1_000_000) * msNs
	// First observation: offset = 1_000 ms.
	c.observeAt(uint64(local/msNs)+1_000, 1, local)
	// Second observation 10 seconds later: coord drifted to +1_100.
	local2 := local + 10_000*msNs
	c.observeAt(uint64(local2/msNs)+1_100, 2, local2)
	// Expected EMA with alpha=0.3 against prior 1_000 offset toward 1_100:
	// offset_new = 0.7*1_000 + 0.3*1_100 = 1_030 ms.
	if got, want := c.nowAt(local2), local2+1_030*msNs; got != want {
		t.Fatalf("NowNs() after EMA step = %d; want %d", got, want)
	}
}

// TestClusterClock_StaleSeqRejected ensures an out-of-order
// CoordTimeSync (seq lower than highest seen) is dropped.
func TestClusterClock_StaleSeqRejected(t *testing.T) {
	c := NewClusterClock()
	c.observeAt(2_000, 5, 1_000*msNs)  // offset = 1_000 ms
	c.observeAt(99_999, 3, 1_000*msNs) // lower seq — must be dropped
	if got := c.nowAt(1_000 * msNs); got != 2_000*msNs {
		t.Fatalf("stale observe mutated offset: NowNs=%d, want %d", got, 2_000*msNs)
	}
}

// TestClusterClock_CachedOffsetSurvivesCoordDeath models the coord
// dying after the first observation: subsequent Now() calls must
// continue to return (local + cached_offset), no panic, no reset.
func TestClusterClock_CachedOffsetSurvivesCoordDeath(t *testing.T) {
	c := NewClusterClock()
	c.observeAt(2_000, 1, 1_000*msNs) // offset = +1_000 ms
	// 5 minutes later, no new observation.
	local := (1_000 + 5*60*1_000) * msNs
	if got, want := c.nowAt(local), local+1_000*msNs; got != want {
		t.Fatalf("NowNs() after 5min idle = %d; want %d", got, want)
	}
}

// TestClusterClock_20HzGridIsTheMillisecondGrid is why every golden stays
// byte-identical at 20 Hz: on the slot grid, a cell's step slot and stamp
// (Engine.StepSlot and Engine.StepTimeMs, read outside a step from the
// cluster clock NewStage wires) are exactly the whole-millisecond
// quantization they replaced, (nowMs / 50) and (nowMs / 50) × 50.
func TestClusterClock_20HzGridIsTheMillisecondGrid(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 1))
	var now int64
	stage := NewStage(engine.New(engine.Config{TickRate: 20}, nil, logger.New()), CellID{}, 300, nil, NewWireRegistry())
	c := stage.ClusterClock()
	c.SetNowFn(func() int64 { return now })
	c.observeAt(0, 1, 0)
	eng := stage.Engine()
	for i := 0; i < 100_000; i++ {
		now = 1_700_000_000*int64(time.Second) + rng.Int64N(1_000*int64(time.Hour))
		if i%4 == 0 {
			now -= now % (50 * msNs) // land exactly on a boundary
			now -= int64(i % 3)      // and just before one
		}
		nowMs := uint64(now / msNs)
		if got, want := eng.StepSlot(), nowMs/50; got != want {
			t.Fatalf("now %d: StepSlot = %d, want %d", now, got, want)
		}
		if got, want := eng.StepTimeMs(), nowMs/50*50; got != want {
			t.Fatalf("now %d: StepTimeMs = %d, want %d", now, got, want)
		}
	}
}

// TestClusterClock_PreEpochIsZero: the tick goroutine never panics on a bad
// input; a clock before the epoch reads slot 0 and stamp 0, as the old zero
// interval did.
func TestClusterClock_PreEpochIsZero(t *testing.T) {
	stage := NewStage(engine.New(engine.Config{TickRate: 60}, nil, logger.New()), CellID{}, 300, nil, NewWireRegistry())
	c := stage.ClusterClock()
	c.SetNowFn(func() int64 { return -1 })
	c.observeAt(0, 1, 0)
	if got := stage.Engine().StepSlot(); got != 0 {
		t.Errorf("StepSlot before the epoch = %d, want 0", got)
	}
	if got := stage.Engine().StepTimeMs(); got != 0 {
		t.Errorf("StepTimeMs before the epoch = %d, want 0", got)
	}
	if got := c.Now(); got != 0 {
		t.Errorf("Now before the epoch = %d, want 0", got)
	}
}
