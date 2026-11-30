package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// drivenLoopRun is one loop attached to a TickDriver and running.
type drivenLoopRun struct {
	eng    *Engine
	gl     *GameLoop
	cancel context.CancelFunc
	done   chan struct{}
}

func newDrivenLoop(t *testing.T, d *TickDriver, name string, systems ...System) *drivenLoopRun {
	t.Helper()
	eng := newLoopTestEngine()
	names := make([]string, len(systems))
	for i := range systems {
		names[i] = name + "-sys"
	}
	gl := NewGameLoop(eng, systems, names, Hooks{})
	d.Attach(gl, name)
	return &drivenLoopRun{eng: eng, gl: gl}
}

func (r *drivenLoopRun) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.done = make(chan struct{})
	go func() {
		r.gl.Run(ctx)
		close(r.done)
	}()
	t.Cleanup(r.stop)
}

func (r *drivenLoopRun) stop() {
	if r.cancel == nil {
		return
	}
	r.cancel()
	<-r.done
}

var driverEpoch = time.Unix(1_700_000_000, 0)

// TestTickDriver_AdvancesEveryLoopInLockstep: N steps tick every attached
// loop exactly N times, move the clock exactly N periods, and hand the loops
// that clock, so their per-system timings read the driven (frozen) time.
func TestTickDriver_AdvancesEveryLoopInLockstep(t *testing.T) {
	d := NewTickDriver(20, driverEpoch)
	if d.Period() != 50*time.Millisecond {
		t.Fatalf("Period = %v, want 50ms at 20 Hz", d.Period())
	}
	var seen []time.Time
	var loops []*drivenLoopRun
	for i := range 3 {
		var sys System = updateFunc(func(float32) {})
		if i == 0 {
			sys = updateFunc(func(float32) { seen = append(seen, d.Now()) })
		}
		r := newDrivenLoop(t, d, "loop", sys)
		r.start(t)
		loops = append(loops, r)
	}

	const n = 200
	started := time.Now()
	if err := d.Advance(n); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	for i, r := range loops {
		if r.eng.Tick != n {
			t.Errorf("loop %d Tick = %d, want exactly %d", i, r.eng.Tick, n)
		}
		if got := r.gl.sysTimings[0]; got != 0 {
			t.Errorf("loop %d sysTimings[0] = %v, want 0 under the driven clock", i, got)
		}
	}
	if got, want := d.Now(), driverEpoch.Add(n*50*time.Millisecond); !got.Equal(want) {
		t.Errorf("Now = %v, want %v", got, want)
	}
	if d.Slot() != n {
		t.Errorf("Slot = %d, want %d", d.Slot(), n)
	}
	// The clock advances before the tick is delivered: tick k sees slot k.
	if len(seen) != n || !seen[0].Equal(driverEpoch.Add(50*time.Millisecond)) {
		t.Errorf("first tick saw %v (of %d), want epoch+1 period", seen[0], len(seen))
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("%d driven ticks took %v; the loops are still waiting on wall time", n, elapsed)
	}
}

// TestTickDriver_WaitsForAttachedLoopToStart: a loop attached before a step
// begins is ticked by that step even when its Run starts after the step does.
func TestTickDriver_WaitsForAttachedLoopToStart(t *testing.T) {
	d := NewTickDriver(20, driverEpoch)
	r := newDrivenLoop(t, d, "late")

	stepped := make(chan error, 1)
	go func() { stepped <- d.Step() }()
	r.start(t)
	if err := <-stepped; err != nil {
		t.Fatalf("Step: %v", err)
	}
	if r.eng.Tick != 1 {
		t.Fatalf("late-starting loop Tick = %d, want 1", r.eng.Tick)
	}
}

// TestTickDriver_SkipsRetiredStoppedAndFaultedLoops: none of a loop retired
// before it ran, a loop whose Run returned, or a loop parked on a system
// panic stalls a step.
func TestTickDriver_SkipsRetiredStoppedAndFaultedLoops(t *testing.T) {
	d := NewTickDriver(20, driverEpoch)

	retired := newDrivenLoop(t, d, "retired")
	retired.eng.RetireLoop()

	stopped := newDrivenLoop(t, d, "stopped")
	stopped.start(t)

	var faultTick uint32 = 3
	var faulted *drivenLoopRun
	faulted = newDrivenLoop(t, d, "faulted", updateFunc(func(float32) {
		if faulted.eng.Tick == faultTick {
			panic("boom")
		}
	}))
	faulted.start(t)

	healthy := newDrivenLoop(t, d, "healthy")
	healthy.start(t)

	if err := d.Advance(2); err != nil {
		t.Fatalf("Advance(2): %v", err)
	}
	stopped.stop()
	if err := d.Advance(4); err != nil {
		t.Fatalf("Advance(4) past a stopped and a faulted loop: %v", err)
	}

	if retired.eng.Tick != 0 {
		t.Errorf("retired loop Tick = %d, want 0", retired.eng.Tick)
	}
	if stopped.eng.Tick != 2 {
		t.Errorf("stopped loop Tick = %d, want 2", stopped.eng.Tick)
	}
	if faulted.gl.Fault() == nil || faulted.eng.Tick != faultTick {
		t.Errorf("faulted loop: Fault = %v, Tick = %d, want a fault at tick %d", faulted.gl.Fault(), faulted.eng.Tick, faultTick)
	}
	if healthy.eng.Tick != 6 {
		t.Errorf("healthy loop Tick = %d, want 6", healthy.eng.Tick)
	}

}

// TestTickDriver_WedgedLoopFailsTheStep: a loop that never finishes its tick
// fails the step with its name instead of hanging the test, and the failure
// sticks.
func TestTickDriver_WedgedLoopFailsTheStep(t *testing.T) {
	d := NewTickDriver(20, driverEpoch)
	d.stepTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	r := newDrivenLoop(t, d, "wedged", updateFunc(func(float32) { <-release }))
	r.start(t)
	t.Cleanup(func() { close(release) })

	err := d.Step()
	if !errors.Is(err, errStepTimeout) || !strings.Contains(err.Error(), "wedged") {
		t.Fatalf("Step = %v, want a timeout naming the wedged loop", err)
	}
	if again := d.Step(); !errors.Is(again, errStepTimeout) {
		t.Fatalf("second Step = %v, want the sticky timeout", again)
	}
}

// TestTickDriver_RejectsLoopAtAnotherRate: a loop whose period differs from
// the driver's fails the next step rather than silently drifting.
func TestTickDriver_RejectsLoopAtAnotherRate(t *testing.T) {
	d := NewTickDriver(10, driverEpoch)
	r := newDrivenLoop(t, d, "twenty-hz")
	r.start(t)
	if err := d.Step(); err == nil || !strings.Contains(err.Error(), "twenty-hz") {
		t.Fatalf("Step = %v, want a period mismatch naming the loop", err)
	}
}

// TestTickDriver_AdvanceUntil steps until the condition holds and reports how
// many steps that took, or fails at the budget.
func TestTickDriver_AdvanceUntil(t *testing.T) {
	d := NewTickDriver(20, driverEpoch)
	r := newDrivenLoop(t, d, "loop")
	r.start(t)

	n, err := d.AdvanceUntil(100, func() bool { return r.eng.Tick >= 7 })
	if err != nil || n != 7 {
		t.Fatalf("AdvanceUntil = (%d, %v), want (7, nil)", n, err)
	}
	n, err = d.AdvanceUntil(0, func() bool { return true })
	if err != nil || n != 0 {
		t.Fatalf("AdvanceUntil(already true) = (%d, %v), want (0, nil)", n, err)
	}
	n, err = d.AdvanceUntil(5, func() bool { return false })
	if err == nil || n != 5 || r.eng.Tick != 12 {
		t.Fatalf("AdvanceUntil(never) = (%d, %v) at Tick %d, want (5, error) at Tick 12", n, err, r.eng.Tick)
	}
}
