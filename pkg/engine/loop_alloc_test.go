//go:build !race

package engine

import (
	"io"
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

// fakeFlight stands in for the runtime flight recorder in the allocation
// gate: the real one's reader goroutine allocates as trace data arrives, and
// AllocsPerRun counts every goroutine's allocations.
type fakeFlight struct{}

func (fakeFlight) Start() error { return nil }
func (fakeFlight) Stop()        {}
func (fakeFlight) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write([]byte("go 1.26 trace\x00\x00\x00"))
	return int64(n), err
}

// TestGameLoop_SteadyStateZeroAllocs_TraceRecorder: a configured flight
// recorder (MOD-0.30) adds no allocation to a tick on budget, nor to an
// over-budget tick whose dump the per-minute rate limit refuses. The one
// accepted dump allocates on the recorder's writer goroutine, never on the
// loop; it is taken and settled before measuring.
func TestGameLoop_SteadyStateZeroAllocs_TraceRecorder(t *testing.T) {
	dir := t.TempDir()
	rec, err := newTraceRecorder(dir, nil, fakeFlight{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rec.Close)

	eng := newLoopTestEngine()
	eng.Metrics = metrics.NewCellMetrics("alloc-gate", 50*time.Millisecond,
		func() metrics.TickStats { return metrics.TickStats{} },
		func() (uint64, uint64, int) { return 0, 0, 0 })
	eng.SetTraceRecorder(rec)
	clock := newManualClock()
	over := false
	var gl *GameLoop
	slow := updateFunc(func(float32) {
		if over {
			clock.advance(gl.sched.Period + time.Millisecond)
		}
	})
	gl = NewGameLoop(eng, []System{slow}, []string{"slow"}, Hooks{})
	gl.SetEventsCh(make(chan net.PlayerEvent, 1))
	gl.now = clock.now
	dt := gl.sched.Dt
	tick := func() {
		if f := gl.tick(dt); f != nil {
			t.Fatalf("tick faulted: %s", f)
		}
	}

	const warm, runs = 10, 200
	for range warm {
		tick()
	}
	if allocs := testing.AllocsPerRun(runs, tick); allocs != 0 {
		t.Errorf("on-budget tick with a trace recorder allocates %v times, want 0", allocs)
	}

	// One accepted dump, written and settled before measuring. runs+1
	// overrunning ticks of 51ms stay well inside the dump interval.
	over = true
	tick()
	deadline := time.Now().Add(5 * time.Second)
	for {
		files, err := ListTraceFiles(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d dumps after the first overrun, want 1", len(files))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if allocs := testing.AllocsPerRun(runs, tick); allocs != 0 {
		t.Errorf("rate-limited over-budget tick allocates %v times, want 0", allocs)
	}
	if files, _ := ListTraceFiles(dir); len(files) != 1 {
		t.Errorf("%d dumps after %d rate-limited overruns, want 1", len(files), runs+1)
	}
}

// TestSlotTickSource_WaitZeroAllocs extends the cell-loop gate to the
// production tick source (MOD-3.2): once its shutdown interrupt is armed by
// the first Wait, every later Wait (read the cluster clock, compute the next
// slot start, sleep the locked thread to it) allocates nothing. 1000 Hz keeps
// the sleeps to a millisecond each.
func TestSlotTickSource_WaitZeroAllocs(t *testing.T) {
	s := newSlotTickSource(newTickSchedule(1000), wallClockNs, newLoopTestEngine().Log)
	defer s.Stop()
	ctx := t.Context()
	if !s.Wait(ctx) {
		t.Fatal("Wait reported a cancelled context")
	}
	if n := testing.AllocsPerRun(50, func() {
		if !s.Wait(ctx) {
			t.Fatal("Wait reported a cancelled context")
		}
	}); n != 0 {
		t.Fatalf("slotTickSource.Wait allocates %.1f objects per tick, want 0", n)
	}
}
