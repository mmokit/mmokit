package engine

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/metrics"
)

// simClock is a cluster clock that moves only when a test moves it: a system
// "works" by advancing it, and the slot timer "sleeps" by setting it to its
// deadline (simSleeper). Overrun is then exact and costs no wall time.
type simClock struct{ ns atomic.Int64 }

func (c *simClock) now() int64              { return c.ns.Load() }
func (c *simClock) time() time.Time         { return time.Unix(0, c.ns.Load()) }
func (c *simClock) advance(d time.Duration) { c.ns.Add(int64(d)) }

// simSleeper is the slot timer's sleeper on simulated time: a sleep to a
// deadline ends with the clock at the deadline.
type simSleeper struct{ c *simClock }

func (s simSleeper) SleepUntil(deadline int64) error {
	if deadline > s.c.now() {
		s.c.ns.Store(deadline)
	}
	return nil
}
func (simSleeper) Interrupt() {}
func (simSleeper) Close()     {}

// dilationStep is what one step of the dilation test observed.
type dilationStep struct {
	slot      uint64  // Engine.StepSlot at the start of the step
	slotAfter uint64  // Engine.StepSlot after the step's simulated work
	clockEnd  uint64  // the slot the cluster clock read when the work ended
	dt        float32 // the timestep the system was handed
	snap      metrics.TickHealthSnapshot
}

// TestOverrunDilatesWithoutCatchUp is MOD-3.3's engine exit test (ADR-0003
// rule 6, endstate §4.5). A production slot timer, on a simulated cluster
// clock, drives a loop whose one system consumes simulated time: normal steps
// of a fifth of a period, one step of 2.5 periods, then a sustained overload
// of 1.5 periods a step, then normal steps again. It asserts that:
//
//   - every step runs in the next free slot (the first slot at or after the
//     clock when the previous step ended), never two steps in one slot, and
//     the missed slots are never simulated: dt is fixed and the step count
//     stays below the slots elapsed;
//   - each step is stamped with the slot it started in: Engine.StepSlot read
//     after an overrunning step's work is still its start slot, although the
//     clock has moved on;
//   - the skipped slots are counted, and the dilation factor (steps run ÷
//     slots elapsed over the window) and the overloaded flag (factor below the
//     floor) are per-cell metrics;
//   - the onset and the recovery of overload are each logged once, not once a
//     step.
func TestOverrunDilatesWithoutCatchUp(t *testing.T) {
	const rate = 20
	eng, hook := newRateTestEngine(rate)
	sched := newTickSchedule(rate)
	period := sched.Period
	eng.Metrics = metrics.NewCellMetrics("cell_0_0", period, nil, nil)

	clock := &simClock{}
	clock.ns.Store(1_700_000_000 * int64(time.Second)) // a boundary of every integer rate
	eng.SetClusterClock(clock.now)

	// The script, in periods of simulated work per step.
	var costs []float64
	repeat := func(n int, c float64) (first int) {
		first = len(costs)
		for range n {
			costs = append(costs, c)
		}
		return first
	}
	repeat(25, 0.2)
	overrun := repeat(1, 2.5)
	repeat(25, 0.2)
	overload := repeat(30, 1.5)
	recovery := repeat(150, 0.2)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	steps := make([]dilationStep, 0, len(costs))
	work := updateFunc(func(dt float32) {
		i := len(steps)
		s := dilationStep{slot: eng.StepSlot(), dt: dt, snap: eng.Metrics.Snapshot().Tick}
		clock.advance(time.Duration(costs[i] * float64(period)))
		s.slotAfter = eng.StepSlot()
		s.clockEnd, _ = sched.Rate.SlotOf(0, clock.now())
		steps = append(steps, s)
		if len(steps) == len(costs) {
			cancel()
		}
	})
	gl := NewGameLoop(eng, []System{work}, []string{"work"}, Hooks{})
	gl.newTickSource = func(s tickSchedule) tickSource {
		return newSlotTickSourceOn(s, clock.now, clock.now, simSleeper{clock}, eng.Log)
	}
	gl.now = clock.time

	done := make(chan struct{})
	go func() {
		gl.Run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		cancel()
		<-done
		t.Fatalf("loop ran %d of %d steps in 10s of wall time; simulated time should cost none", len(steps), len(costs))
	}
	if f := gl.Fault(); f != nil {
		t.Fatalf("loop faulted: %s", f)
	}
	if len(steps) != len(costs) {
		t.Fatalf("loop ran %d steps, want %d", len(steps), len(costs))
	}

	// Next free slot, no catch-up, fixed dt, start-slot stamps.
	var skipped uint64
	for i, s := range steps {
		if s.dt != sched.Dt {
			t.Fatalf("step %d: dt = %v, want the fixed %v", i, s.dt, sched.Dt)
		}
		if s.slotAfter != s.slot {
			t.Fatalf("step %d: Engine.StepSlot read %d after the step's work, want %d, the slot the step started in",
				i, s.slotAfter, s.slot)
		}
		if i == 0 {
			continue
		}
		prev := steps[i-1]
		want := max(prev.slot+1, prev.clockEnd)
		if s.slot != want {
			t.Fatalf("step %d ran in slot %d; the previous step started in %d and ended in %d, so the next free slot is %d",
				i, s.slot, prev.slot, prev.clockEnd, want)
		}
		skipped += s.slot - prev.slot - 1
	}
	if o := steps[overrun]; o.clockEnd <= o.slot {
		t.Fatalf("the overrunning step ended in slot %d, its own (%d): the script did not overrun", o.clockEnd, o.slot)
	}
	elapsed := steps[len(steps)-1].slot - steps[0].slot
	if n := uint64(len(steps) - 1); n >= elapsed {
		t.Fatalf("%d steps over %d slots: overrun was caught up", n, elapsed)
	}
	t.Logf("%d steps over %d slots; %d slots skipped", len(steps)-1, elapsed, skipped)

	// The window factor the loop should report as of step i.
	window := sched.DilationWindow
	factorAt := func(i int) float64 {
		lo := max(0, i-window)
		if i == lo {
			return 1
		}
		return float64(i-lo) / float64(steps[i].slot-steps[lo].slot)
	}
	floor := defaultDilationFloor

	// One overrun dilates the window without overloading the cell.
	afterOverrun := steps[overrun+1].snap
	if want := factorAt(overrun + 1); afterOverrun.DilationFactor != want || want >= 1 || want < floor {
		t.Errorf("after one overrun: dilation factor %v, want %v (below 1, at or above the %v floor)",
			afterOverrun.DilationFactor, want, floor)
	}
	if afterOverrun.Overloaded {
		t.Error("one overrun marked the cell overloaded")
	}
	if want := steps[overrun+1].slot - steps[overrun].slot - 1; afterOverrun.SlotsSkipped != want {
		t.Errorf("after one overrun: %d slots skipped, want %d", afterOverrun.SlotsSkipped, want)
	}

	// Sustained overload drops the factor below the floor.
	last := recovery - 1
	under := steps[last].snap
	if want := factorAt(last); under.DilationFactor != want || want >= floor {
		t.Errorf("under sustained overload: dilation factor %v, want %v (below the %v floor)",
			under.DilationFactor, want, floor)
	}
	if !under.Overloaded {
		t.Error("sustained overload did not mark the cell overloaded")
	}

	// Recovered: the counters cover every step, the factor is back to 1.
	final := eng.Metrics.Snapshot().Tick
	if final.SlotsSkipped != skipped {
		t.Errorf("slots skipped = %d, want %d", final.SlotsSkipped, skipped)
	}
	if final.DilationFactor != 1 || final.Overloaded {
		t.Errorf("after recovery: dilation factor %v, overloaded %t; want 1 and false", final.DilationFactor, final.Overloaded)
	}

	// Onset and recovery are logged once each, not per step.
	log := hook.joined()
	if n := strings.Count(log, "cell overloaded"); n != 1 {
		t.Errorf("%d overload onset lines in %d overloaded steps, want 1:\n%s", n, recovery-overload, log)
	}
	if n := strings.Count(log, "dilation recovered"); n != 1 {
		t.Errorf("%d recovery lines, want 1:\n%s", n, log)
	}
}
