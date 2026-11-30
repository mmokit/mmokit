package engine

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/metrics"
)

// TestGameLoop_SystemPanicStopsCell is MOD-0.20's engine exit test: a system
// that panics is recovered, and the loop stops that cell for good instead of
// taking the process down or carrying on against a world the panic may have
// left half-mutated.
func TestGameLoop_SystemPanicStopsCell(t *testing.T) {
	eng, logs := newRateTestEngine(20)
	panicsBefore := metrics.SystemPanics().Count("Boom")

	panicking := make(chan struct{})
	var laterRuns, afterSystems, preFlushes atomic.Int32
	hookFault := make(chan *SystemFault, 2)
	boom := updateFunc(func(float32) {
		close(panicking)
		var m map[string]int
		m["nil map write"] = 1 // a genuine runtime panic, not a test-only panic(value)
	})
	later := updateFunc(func(float32) { laterRuns.Add(1) })

	h := newLoopHarness(t, eng, []System{boom, later}, []string{"Boom", "Later"}, Hooks{
		AfterSystem: func() { afterSystems.Add(1) },
		PreFlush:    func(float32) { preFlushes.Add(1) },
		OnSystemPanic: func(f *SystemFault) {
			if !eng.IsLoopGoroutine() {
				t.Error("OnSystemPanic ran off the loop goroutine")
			}
			hookFault <- f
		},
	})
	h.start()

	h.src.fire(h.clock.now())
	select {
	case <-panicking:
	case <-time.After(2 * time.Second):
		t.Fatal("the panicking system never ran")
	}

	// A caller that reaches for the faulted cell's loop is told it is gone
	// rather than left waiting for a tick that will never come.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ran := false
	err := eng.RunOnLoop(ctx, func() error { ran = true; return nil })
	if !errors.Is(err, ErrLoopStopped) {
		t.Fatalf("RunOnLoop on a faulted loop = %v, want ErrLoopStopped", err)
	}
	if ran {
		t.Fatal("a loop job ran on the faulted loop")
	}

	// Nothing after the panicking system ran in that tick: no later system,
	// no command flush for the faulted system, no pre-flush, no PostTick
	// (the harness's PostTick barrier would otherwise be waiting on h.ticked).
	if n := laterRuns.Load(); n != 0 {
		t.Errorf("a later system ran %d time(s) after the panic", n)
	}
	if n := afterSystems.Load(); n != 0 {
		t.Errorf("AfterSystem ran %d time(s) for the panicking system", n)
	}
	if n := preFlushes.Load(); n != 0 {
		t.Errorf("PreFlush ran %d time(s) after the panic", n)
	}

	// The faulted loop never ticks again.
	select {
	case h.src.ch <- h.clock.now():
		t.Fatal("the faulted loop accepted another tick")
	case <-time.After(50 * time.Millisecond):
	}
	if eng.Tick != 1 {
		t.Errorf("eng.Tick = %d after the fault, want 1", eng.Tick)
	}

	// The fault is recorded, reported once through the hook, counted, and
	// logged with the system name and the panicking frame's stack.
	f := h.gl.Fault()
	if f == nil {
		t.Fatal("Fault() = nil on a faulted loop")
	}
	if f.System != "Boom" || f.Tick != 1 {
		t.Errorf("fault = {System:%q Tick:%d}, want {Boom 1}", f.System, f.Tick)
	}
	if !strings.Contains(string(f.Stack), "loop_panic_test.go") {
		t.Errorf("fault stack does not reach the panicking frame:\n%s", f.Stack)
	}
	select {
	case got := <-hookFault:
		if got != f {
			t.Errorf("OnSystemPanic got %+v, want the recorded fault", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnSystemPanic never ran")
	}
	if got := metrics.SystemPanics().Count("Boom") - panicsBefore; got != 1 {
		t.Errorf("mmokit_system_panics_total{system=Boom} moved by %d, want 1", got)
	}
	if got := metrics.SystemPanics().Count("Later"); got != 0 {
		t.Errorf("mmokit_system_panics_total{system=Later} = %d, want 0", got)
	}
	out := logs.joined()
	for _, want := range []string{`system "Boom" panicked on tick 1`, "assignment to entry in nil map", "loop_panic_test.go"} {
		if !strings.Contains(out, want) {
			t.Errorf("fault log missing %q:\n%s", want, out)
		}
	}

	// A parked loop still owns its goroutine, so callers that branch on
	// HasLoopRunning queue (and are refused) instead of running inline
	// against the faulted world.
	if !eng.HasLoopRunning() {
		t.Error("HasLoopRunning() = false while the faulted loop is parked")
	}

	// Cancelling releases the parked loop, and a faulted loop never runs
	// again: Run returns at once and the queue stays closed.
	h.stop()
	rerun := make(chan struct{})
	go func() {
		h.gl.Run(context.Background())
		close(rerun)
	}()
	select {
	case <-rerun:
	case <-time.After(2 * time.Second):
		t.Fatal("Run restarted a faulted loop")
	}
	if err := eng.RunOnLoop(ctx, func() error { return nil }); !errors.Is(err, ErrLoopStopped) {
		t.Errorf("RunOnLoop after a refused restart = %v, want ErrLoopStopped", err)
	}
	if extra := len(hookFault); extra != 0 {
		t.Errorf("OnSystemPanic ran %d extra time(s)", extra)
	}
}

// TestGameLoop_HookPanicStopsCell extends MOD-0.20's barrier to the rest of
// the tick: a panic in any tick hook stops that cell the way a system panic
// does, and names the phase, instead of taking down every cell on the host.
func TestGameLoop_HookPanicStopsCell(t *testing.T) {
	boom := func() {
		var m map[string]int
		m["nil map write"] = 1
	}
	cases := map[string]func(*Hooks){
		"ClearTickState": func(h *Hooks) { h.ClearTickState = boom },
		"AfterSystem":    func(h *Hooks) { h.AfterSystem = boom },
		"PreFlush":       func(h *Hooks) { h.PreFlush = func(float32) { boom() } },
		"PostFlush":      func(h *Hooks) { h.PostFlush = boom },
		"PostTick":       func(h *Hooks) { h.PostTick = boom },
	}
	for phase, install := range cases {
		t.Run(phase, func(t *testing.T) {
			eng, logs := newRateTestEngine(20)
			panicsBefore := metrics.SystemPanics().Count("tick:" + phase)
			hookFault := make(chan *SystemFault, 1)
			hooks := Hooks{OnSystemPanic: func(f *SystemFault) { hookFault <- f }}
			install(&hooks)

			h := newLoopHarness(t, eng, []System{updateFunc(func(float32) {})}, []string{"Noop"}, hooks)
			h.start()
			h.src.fire(h.clock.now())

			var f *SystemFault
			select {
			case f = <-hookFault:
			case <-time.After(2 * time.Second):
				t.Fatal("OnSystemPanic never ran")
			}
			if f != h.gl.Fault() {
				t.Errorf("OnSystemPanic got %+v, want the recorded fault %+v", f, h.gl.Fault())
			}
			if f.Phase != phase || f.System != "" || f.Tick != 1 {
				t.Errorf("fault = {Phase:%q System:%q Tick:%d}, want {%s \"\" 1}", f.Phase, f.System, f.Tick, phase)
			}
			if !strings.Contains(string(f.Stack), "loop_panic_test.go") {
				t.Errorf("fault stack does not reach the panicking frame:\n%s", f.Stack)
			}
			if got := metrics.SystemPanics().Count("tick:"+phase) - panicsBefore; got != 1 {
				t.Errorf("mmokit_system_panics_total{system=tick:%s} moved by %d, want 1", phase, got)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := eng.RunOnLoop(ctx, func() error { return nil }); !errors.Is(err, ErrLoopStopped) {
				t.Errorf("RunOnLoop on a faulted loop = %v, want ErrLoopStopped", err)
			}
			if want := "tick phase " + phase + " panicked on tick 1"; !strings.Contains(logs.joined(), want) {
				t.Errorf("fault log missing %q:\n%s", want, logs.joined())
			}
			h.stop()
		})
	}
}
