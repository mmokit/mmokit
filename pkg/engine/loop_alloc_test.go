//go:build !race

package engine

import (
	"testing"
	"time"

	"github.com/mlange-42/ark/ecs"
	"github.com/mmokit/mmokit/pkg/metrics"
	"github.com/mmokit/mmokit/pkg/net"
)

// TestGameLoop_SteadyStateZeroAllocs is MOD-0.4's cell-loop gate: once warm, a
// tick that carries only framework work allocates nothing. Allocation rate, not
// pause time, is what costs ticks at 60/120 Hz, and allocation counts are
// deterministic, so this is a hard gate rather than a timing.
//
// The loop is a real NewGameLoop with every framework phase live: the
// per-cell events channel, the loop-job drain, pending-session processing,
// the client-input hook, two systems behind the MOD-0.20 panic barrier with
// their AfterSystem flushes and timings, the removal flush and its tombstone
// double buffer (one authoritative removal sampled per tick, as replication
// does), the PlayerManager PostTick, the TickProfile record, and CellMetrics
// fed by an entity counter, including the per-system tick histograms (MOD-0.6). The systems do the least a system can: sample the
// tombstone batch and queue one removal. Game systems are out of scope;
// mmotest.RunSystem (MOD-0.5) gates those. The production entity counter is
// universe's makeEntityCounter, gated by TestEntityCounter_NoAllocsAndSameCounts
// (MOD-0.25); a stub stands in here because pkg/engine cannot import universe.
// The universe-side hooks (Bridge.PreTick/PostSystems, Commands.Flush, typed
// client-input dispatch) are not in this gate: they carry the border and
// replication allocators that the MOD-0.4 ratchets track.
//
// Build-tagged !race because the race detector allocates.
func TestGameLoop_SteadyStateZeroAllocs(t *testing.T) {
	assertFrameworkTickZeroAllocs(t, false)
}

// TestGameLoop_SteadyStateZeroAllocs_AllocSampling: turning on
// --system-alloc-sampling adds two runtime/metrics reads per system and no
// allocation; the sampler's buffer is reused.
func TestGameLoop_SteadyStateZeroAllocs_AllocSampling(t *testing.T) {
	assertFrameworkTickZeroAllocs(t, true)
}

func assertFrameworkTickZeroAllocs(t *testing.T, allocSampling bool) {
	t.Helper()
	eng := newLoopTestEngine()
	eng.Config.SystemAllocSampling = allocSampling
	eng.Metrics = metrics.NewCellMetrics("alloc-gate", 50*time.Millisecond,
		func() metrics.TickStats { return metrics.TickStats{} },
		func() (uint64, uint64, int) { return 0, 0, 0 })
	eng.EntityCounter = func() (int, int, int, int) { return 3, 2, 1, 1 }
	var inputs int
	eng.SetClientInputTick(func() { inputs++ })

	const warm, runs = 10, 200
	const ticks = warm + runs + 1 // AllocsPerRun adds one warm-up call

	// One pre-spawned entity per tick, so the removal flush has real work
	// without the measured closure spawning anything.
	mapper := ecs.NewMap1[testComp](eng.ECS)
	victims := make([]ecs.Entity, ticks)
	for i := range victims {
		victims[i] = mapper.NewEntity(&testComp{ID: uint32(i + 1)})
	}
	eng.GetNetID = func(e ecs.Entity) (uint32, bool) { return mapper.Get(e).ID, true }
	var next, tombstones int
	sample := updateFunc(func(float32) { tombstones += len(eng.SampleRemovedNetIDs()) })
	despawn := updateFunc(func(float32) {
		eng.MarkForRemoval(victims[next])
		next++
	})

	var afterSystem, preFlush, postFlush, postTick, cleared int
	gl := NewGameLoop(eng, []System{sample, despawn}, []string{"sample", "despawn"}, Hooks{
		ClearTickState: func() { cleared++ },
		AfterSystem:    func() { afterSystem++ },
		PreFlush:       func(float32) { preFlush++ },
		PostFlush:      func() { postFlush++ },
		PostTick:       func() { postTick++ },
	})
	gl.SetEventsCh(make(chan net.PlayerEvent, 1))
	dt := gl.sched.Dt

	// Warm up: first-touch growth of any reusable buffer happens here.
	for range warm {
		if f := gl.tick(dt); f != nil {
			t.Fatalf("warm-up tick faulted: %s", f)
		}
	}

	allocs := testing.AllocsPerRun(runs, func() {
		if f := gl.tick(dt); f != nil {
			t.Fatalf("tick faulted: %s", f)
		}
	})
	if allocs != 0 {
		t.Errorf("framework-only tick allocates %v times, want 0", allocs)
	}

	// Every phase ran on every tick, so the zero above is not the zero of a
	// tick that skipped its work.
	for name, got := range map[string]int{
		"ClearTickState": cleared, "client input": inputs, "PreFlush": preFlush,
		"PostFlush": postFlush, "PostTick": postTick,
	} {
		if got != ticks {
			t.Errorf("%s ran %d times, want %d", name, got, ticks)
		}
	}
	if afterSystem != 2*ticks {
		t.Errorf("AfterSystem ran %d times, want %d (once per system per tick)", afterSystem, 2*ticks)
	}
	if eng.Tick != ticks {
		t.Errorf("eng.Tick = %d, want %d", eng.Tick, ticks)
	}
	// Each removal is sampled on the tick after its flush.
	alive := 0
	for _, e := range victims {
		if eng.ECS.Alive(e) {
			alive++
		}
	}
	if alive != 0 || tombstones != ticks-1 {
		t.Errorf("removal flush: %d entities alive, %d tombstones sampled; want 0 and %d", alive, tombstones, ticks-1)
	}
	// Every tick reached the per-system histograms, in the sampling state
	// asked for.
	snap := eng.Metrics.Snapshot()
	if snap.SystemAllocSampling != allocSampling {
		t.Errorf("SystemAllocSampling = %t, want %t", snap.SystemAllocSampling, allocSampling)
	}
	if len(snap.Systems) != 2 {
		t.Fatalf("%d system series, want 2", len(snap.Systems))
	}
	for _, sys := range snap.Systems {
		if sys.Count != ticks {
			t.Errorf("system %q histogram count = %d, want %d", sys.System, sys.Count, ticks)
		}
	}
}
