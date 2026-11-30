package engine

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"
	rtmetrics "runtime/metrics"
	"sync/atomic"
	"time"

	"github.com/mmokit/mmokit/pkg/metrics"
	"github.com/mmokit/mmokit/pkg/net"
)

// Hooks allows the game to inject behavior into the engine's tick loop.
// All hooks are nil-safe — if a hook is nil, it is simply skipped.
type Hooks struct {
	OnConnect      func(connID uint32)
	OnDisconnect   func(connID uint32)
	ClearTickState func()
	AfterSystem    func() // called after each system's Update returns
	// PreFlush runs after every system and before FlushRemovals; the
	// universe layer runs its Lifecycle phase here. It takes the loop's dt
	// so lifecycle systems integrate against the same timestep the systems
	// did — before CE-008 the coordinator computed
	// its own and the two disagreed at any rate not dividing 1000.
	PreFlush  func(dt float32)
	PostFlush func()
	PostTick  func()
	// OnSystemPanic runs once, on the loop goroutine, after a system's
	// Update or any other tick phase panicked and the tick was abandoned
	// (see SystemFault), and
	// before the job queue closes. It must not block, must not touch the
	// ECS world (the panic may have left it locked or half-mutated) and
	// must not call RunOnLoop on this engine, which would run inline on that
	// world. A panic inside it is recovered and logged.
	OnSystemPanic func(f *SystemFault)
}

// SystemFault records the recovered panic that stopped a game loop.
//
// The barrier covers the whole tick, not only system Updates: a panic in a
// tick hook (ClearTickState, AfterSystem, PreFlush, PostFlush, PostTick),
// the removal flush or the engine's own input phases stops the cell the same
// way, so one bad callback costs its cell and never the host.
//
// A system that panics has unwound out of an arbitrary point in its Update:
// half its writes may have landed, an Ark query it was iterating may still
// hold the world lock, and the structural commands it queued were never
// flushed. Nothing that runs afterwards can tell which, so the loop does not
// carry on. It runs no later system, flush or hook for that tick, fails every
// queued and future loop job with ErrLoopStopped, and never ticks again —
// Run refuses to restart a faulted loop. The cell is lost; its host and
// every other cell keep running.
type SystemFault struct {
	Phase  string // tick phase that panicked: PhaseSystem, or a Hooks field or engine phase name
	System string // name the panicking system was registered under; empty unless Phase is PhaseSystem
	Tick   uint32 // engine tick the panic happened on
	Value  any    // the recovered panic value
	Stack  []byte // the panicking goroutine's stack, captured at the panic
}

// PhaseSystem is SystemFault.Phase for a panic inside a system's Update.
const PhaseSystem = "System"

// Tick phases other than system Updates, as SystemFault.Phase names them.
const (
	phaseEvents        = "Events"
	phaseAdminCmds     = "AdminCommands"
	phaseSessions      = "PendingSessions"
	phaseClientInput   = "ClientInput"
	phaseClearTick     = "ClearTickState"
	phaseAfterSystem   = "AfterSystem"
	phasePreFlush      = "PreFlush"
	phaseFlushRemovals = "FlushRemovals"
	phasePostFlush     = "PostFlush"
	phasePostTick      = "PostTick"
	phaseMetrics       = "Metrics"
)

// String renders the fault for logs and events, without the stack.
func (f *SystemFault) String() string {
	if f.Phase == PhaseSystem {
		return fmt.Sprintf("system %q panicked on tick %d: %v", f.System, f.Tick, f.Value)
	}
	return fmt.Sprintf("tick phase %s panicked on tick %d: %v", f.Phase, f.Tick, f.Value)
}

// MetricLabel is the mmokit_system_panics_total label for the fault: the
// system name, or "tick:<phase>" for any other phase.
func (f *SystemFault) MetricLabel() string {
	if f.Phase == PhaseSystem {
		return f.System
	}
	return "tick:" + f.Phase
}

// tickSource is the loop's tick clock, narrowed to what Run uses so a test
// can drive ticks explicitly instead of waiting for wall time. Run calls
// Ticked after every tick that completed without a fault; a TickDriver uses
// it as its completion barrier, and a timer ignores it.
type tickSource interface {
	C() <-chan time.Time
	Ticked()
	Stop()
}

// realTickSource is the production implementation: a plain time.Ticker.
type realTickSource struct{ t *time.Ticker }

func (r realTickSource) C() <-chan time.Time { return r.t.C }
func (r realTickSource) Ticked()             {}
func (r realTickSource) Stop()               { r.t.Stop() }

// GameLoop runs the fixed-timestep tick loop.
type GameLoop struct {
	engine      *Engine
	systems     []System
	hooks       Hooks
	sysTimings  []time.Duration        // reusable scratch buffer
	systemNames []string               // profiling labels, parallel to systems
	eventsCh    <-chan net.PlayerEvent // per-cell events (nil = use ConnMgr.Events())

	// Per-system telemetry (MOD-0.6). sysAllocs parallels sysTimings and is
	// filled only while allocSampling is on; allocSample is the one reused
	// runtime/metrics read buffer, so sampling allocates nothing per call.
	// metricsBound is the CellMetrics this loop last registered its system
	// names with (and metricsSampling the sampling state it registered);
	// a changed engine.Metrics, system list or sampling state re-registers on
	// the next completed tick.
	sysAllocs       []uint64
	allocSampling   bool
	allocSample     []rtmetrics.Sample
	metricsBound    *metrics.CellMetrics
	metricsSampling bool

	// sched is the tick derivation this loop runs on: period, timestep and
	// loop-job drain allowance. Set in NewGameLoop and refreshed at the top
	// of Run, so a Config edit between construction and start is picked up.
	sched tickSchedule

	// newTickSource and now are the loop's only two reads of wall time.
	// NewGameLoop installs the real implementations; TickDriver.Attach and
	// the package's loop tests substitute deterministic ones. A GameLoop
	// built as a struct literal must set both before it ticks.
	newTickSource func(time.Duration) tickSource
	now           func() time.Time

	// fault is set once, on the loop goroutine, when a system panics, and
	// never cleared. Atomic because health readers (admin, tests) poll it
	// from other goroutines.
	fault atomic.Pointer[SystemFault]
	// phase and phaseSystem name the tick phase in progress, for the fault
	// recoverTick builds. Loop goroutine only.
	phase       string
	phaseSystem int
}

// Fault returns the panic that stopped this loop, or nil while it is healthy.
// Safe from any goroutine.
func (gl *GameLoop) Fault() *SystemFault { return gl.fault.Load() }

// SetEventsCh sets a per-cell events channel. When set, processEvents
// drains from this channel instead of ConnMgr.Events().
func (gl *GameLoop) SetEventsCh(ch <-chan net.PlayerEvent) {
	gl.eventsCh = ch
}

// Systems returns the slice of systems registered on this game loop.
// Used by schema introspection to walk systems and extract router metadata.
func (gl *GameLoop) Systems() []System { return gl.systems }

// EachSystem calls fn for every system in tick order with its registered name
// (parallel to systemNames). Call on the loop goroutine.
func (gl *GameLoop) EachSystem(fn func(name string, s System)) {
	for i, s := range gl.systems {
		name := ""
		if i < len(gl.systemNames) {
			name = gl.systemNames[i]
		}
		fn(name, s)
	}
}

// NewGameLoop creates a game loop with the given systems and lifecycle hooks.
// names provides profiling labels for each system (must match len(systems)).
func NewGameLoop(eng *Engine, systems []System, names []string, hooks Hooks) *GameLoop {
	perf := NewTickProfile(names)
	eng.Perf = perf

	// Merge PlayerManager hooks (first) with game hooks (second)
	pmHooks := eng.Players.hooks()
	merged := Hooks{
		OnConnect: func(connID uint32) {
			pmHooks.OnConnect(connID)
			if hooks.OnConnect != nil {
				hooks.OnConnect(connID)
			}
		},
		OnDisconnect: func(connID uint32) {
			pmHooks.OnDisconnect(connID)
			if hooks.OnDisconnect != nil {
				hooks.OnDisconnect(connID)
			}
		},
		ClearTickState: hooks.ClearTickState,
		AfterSystem:    hooks.AfterSystem,
		PreFlush:       hooks.PreFlush,
		PostFlush:      hooks.PostFlush,
		OnSystemPanic:  hooks.OnSystemPanic,
		PostTick: func() {
			if hooks.PostTick != nil {
				hooks.PostTick()
			}
			pmHooks.PostTick()
		},
	}

	metrics.SystemPanics().Register(names...)

	return &GameLoop{
		engine:        eng,
		systems:       systems,
		hooks:         merged,
		sysTimings:    make([]time.Duration, len(systems)),
		sysAllocs:     make([]uint64, len(systems)),
		systemNames:   names,
		sched:         newTickSchedule(eng.Config.TickRate),
		allocSampling: eng.Config.SystemAllocSampling,
		allocSample:   []rtmetrics.Sample{{Name: heapAllocsMetric}},
		newTickSource: func(d time.Duration) tickSource {
			return realTickSource{t: time.NewTicker(d)}
		},
		now: time.Now,
	}
}

// AddSystemLive appends a system to the running loop. MUST be called on the
// loop goroutine (e.g. via engine.RunOnLoop). It resizes the timing buffer and
// rebuilds the profiler so the new system appears in perf output.
func (gl *GameLoop) AddSystemLive(name string, s System) {
	gl.systems = append(gl.systems, s)
	gl.systemNames = append(gl.systemNames, name)
	gl.sysTimings = make([]time.Duration, len(gl.systems))
	gl.sysAllocs = make([]uint64, len(gl.systems))
	gl.metricsBound = nil
	gl.engine.Perf = NewTickProfile(gl.systemNames)
	metrics.SystemPanics().Register(name)
}

// RemoveSystemLive removes the first system registered under name. Returns
// false if no such system exists. MUST be called on the loop goroutine.
func (gl *GameLoop) RemoveSystemLive(name string) bool {
	for i, n := range gl.systemNames {
		if n == name {
			gl.systems = append(gl.systems[:i], gl.systems[i+1:]...)
			gl.systemNames = append(gl.systemNames[:i], gl.systemNames[i+1:]...)
			gl.sysTimings = make([]time.Duration, len(gl.systems))
			gl.sysAllocs = make([]uint64, len(gl.systems))
			gl.metricsBound = nil
			gl.engine.Perf = NewTickProfile(gl.systemNames)
			return true
		}
	}
	return false
}

// SystemByName returns the first system registered under name. MUST be called
// on the loop goroutine.
func (gl *GameLoop) SystemByName(name string) (System, bool) {
	for i, n := range gl.systemNames {
		if n == name {
			return gl.systems[i], true
		}
	}
	return nil, false
}

// ReplaceSystemLive swaps the system registered under name in place, preserving
// its tick-order slot and timing/profiler indices (name and count unchanged).
// Returns false if no such system exists. MUST be called on the loop goroutine.
func (gl *GameLoop) ReplaceSystemLive(name string, s System) bool {
	for i, n := range gl.systemNames {
		if n == name {
			gl.systems[i] = s
			return true
		}
	}
	return false
}

// Run starts the fixed-timestep game loop. Blocks until ctx is cancelled.
//
// A system panic does not end Run early: the loop parks (see park) and still
// returns only on ctx cancellation, so the cell's owner keeps one shutdown
// path. A loop that has faulted never runs again, nor does one whose engine
// was retired (Engine.RetireLoop); a later Run returns at once.
func (gl *GameLoop) Run(ctx context.Context) {
	if f := gl.fault.Load(); f != nil {
		gl.logFault("refusing to restart a faulted game loop (%s)", f)
		return
	}

	// Reopen the job queue first, before anything observable happens. A
	// loop can be run again on the same engine after its context was
	// cancelled, so the gate is per-run, not per-engine — and any caller
	// that can see this loop starting must already see an open gate, or it
	// would be told ErrLoopStopped by the very run it just watched begin.
	if !gl.engine.loopQ.start() {
		gl.logFault("refusing to run a retired game loop")
		return
	}

	gl.sched = newTickSchedule(gl.engine.Config.TickRate)
	gl.allocSampling = gl.engine.Config.SystemAllocSampling
	src := gl.newTickSource(gl.sched.Period)
	defer src.Stop()

	// Stash this goroutine's ID so RunOnLoop can detect reentrance from
	// handlers already running on the loop and short-circuit safely.
	gl.engine.loopGID.mark()
	defer gl.engine.loopGID.clear()

	gl.logSchedule(gl.sched)
	if gl.allocSampling {
		gl.engine.Log.Log("engine:loop",
			"per-system allocation sampling on: mmokit_system_allocs_total reads the process-wide %s counter around each system; approximate, meaningful as a rate on a process running one cell loop",
			heapAllocsMetric)
	}

	for {
		select {
		case <-ctx.Done():
			// Drain before the deferred loopGID.clear() so the loop is
			// still identifiable as itself while it settles the queue.
			failed := gl.engine.loopQ.stop()
			if failed > 0 {
				gl.engine.Log.Log("engine:loop",
					"game loop stopped: %d queued job(s) failed with %v", failed, ErrLoopStopped)
			} else {
				gl.engine.Log.Log("engine:loop", "game loop stopped")
			}
			return
		case <-src.C():
			if f := gl.tick(gl.sched.Dt); f != nil {
				src.Stop()
				gl.park(ctx, f)
				return
			}
			src.Ticked()
		}
	}
}

// park takes a faulted loop out of service and holds it until ctx is
// cancelled.
//
// It reports the fault first (metric, log with stack, OnSystemPanic), then
// stops the job queue, so every queued and future RunOnLoop caller gets
// ErrLoopStopped instead of waiting on a tick that will never come. Reporting
// first means anyone who has seen ErrLoopStopped from this loop can also see
// every trace of the fault. Then it waits.
//
// It waits rather than returning because returning clears loopGID, and a
// cleared loopGID reads as "not started" to HasLoopRunning — whose callers
// then run their work inline, off-loop, against the very world the panic may
// have left corrupt or locked. Parked, the goroutine is still this engine's
// loop, so those callers queue and are refused.
func (gl *GameLoop) park(ctx context.Context, f *SystemFault) {
	metrics.SystemPanics().RecordPanic(f.MetricLabel())
	gl.logFault("%s; game loop stopped, no further ticks will run\n%s", f, f.Stack)
	gl.reportFault(f)
	if failed := gl.engine.loopQ.stop(); failed > 0 {
		gl.logFault("faulted game loop: %d queued job(s) failed with %v", failed, ErrLoopStopped)
	}

	<-ctx.Done()
	gl.logFault("faulted game loop released (%s)", f)
}

// reportFault runs the OnSystemPanic hook behind its own barrier: a second
// panic here must not undo the first recovery.
func (gl *GameLoop) reportFault(f *SystemFault) {
	if gl.hooks.OnSystemPanic == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			gl.logFault("OnSystemPanic hook panicked: %v\n%s", r, debug.Stack())
		}
	}()
	gl.hooks.OnSystemPanic(f)
}

// logFault writes a fault line under engine:loop. A system panic is the one
// loop event that must not depend on a log category being on — it used to be
// a process crash that printed its own stack — so it falls back to the
// standard logger when the category is off or there is no process logger.
func (gl *GameLoop) logFault(format string, args ...any) {
	const cat = "engine:loop"
	if l := gl.engine.Log; l != nil && l.IsEnabled(cat) {
		l.Log(cat, format, args...)
		return
	}
	log.Printf("[%s] %s", cat, fmt.Sprintf(format, args...))
}

// recoverTick is tick's panic barrier, deferred once per tick. It turns a
// panic in whatever phase gl.phase names into the tick's fault. debug.Stack
// runs here, before the stack unwinds, so it captures the panicking frame.
func (gl *GameLoop) recoverTick(fault **SystemFault) {
	r := recover()
	if r == nil {
		return
	}
	f := &SystemFault{Phase: gl.phase, Tick: gl.engine.Tick, Value: r, Stack: debug.Stack()}
	if gl.phase == PhaseSystem && gl.phaseSystem < len(gl.systemNames) {
		f.System = gl.systemNames[gl.phaseSystem]
	}
	gl.fault.Store(f)
	*fault = f
}

// logSchedule reports what the loop will actually run at. It names the
// requested rate and the effective one separately whenever they differ,
// because a line that prints only the configured rate next to a rounded
// period states a contradiction and invites the reader past it.
func (gl *GameLoop) logSchedule(s tickSchedule) {
	switch {
	case s.Clamped:
		gl.engine.Log.Log("engine:loop",
			"game loop: tick rate %d is out of range; substituting %.0fHz (%dms per tick)",
			s.Rate, s.EffectiveRate(), s.PeriodMs)
	case !s.Exact:
		gl.engine.Log.Log("engine:loop",
			"game loop started: %dHz requested -> %.2fHz effective (%dms per tick, dt=%.6f); tick periods quantize to whole milliseconds",
			s.Rate, s.EffectiveRate(), s.PeriodMs, s.Dt)
		return
	}
	gl.engine.Log.Log("engine:loop", "game loop started: %.0fHz (%dms per tick, dt=%.6f)",
		s.EffectiveRate(), s.PeriodMs, s.Dt)
}

// tick runs one tick. It returns non-nil when any phase panicked: the fault
// is already recorded, and the tick stopped in that phase. A system panic
// skips every later system and its own AfterSystem flush (the queued
// commands are discarded with the cell); any panic skips PreFlush,
// FlushRemovals, PostFlush and PostTick if they had not run yet, so nothing
// is replicated from the faulted tick. The caller must not tick again.
//
// One deferred recover covers the whole tick; gl.phase names the phase in
// progress so the fault can say where the panic came from. The phase
// markers are plain stores, so the barrier costs the steady-state tick no
// allocation.
func (gl *GameLoop) tick(dt float32) (fault *SystemFault) {
	defer gl.recoverTick(&fault)
	tickStart := gl.now()
	eng := gl.engine
	eng.Tick++
	eng.BeginRemovalTick()

	// Clear per-tick state
	gl.phase = phaseClearTick
	if gl.hooks.ClearTickState != nil {
		gl.hooks.ClearTickState()
	}

	// Process connect/disconnect events
	gl.phase = phaseEvents
	gl.processEvents()

	// Drain admin commands from console
	gl.phase = phaseAdminCmds
	gl.processAdminCmds()

	// Process logins from pending connections (engine-internal, not a game hook)
	gl.phase = phaseSessions
	eng.Players.processPendingSessions()

	// Drain typed client-input frames (channel 0x00 post Plan 1
	// Phase 5 unification) → dispatch through the mmokit.HandleClient
	// registry via the universe-side typed message dispatcher.
	// Engine-internal phase: every input for tick N is visible to
	// every system that runs below.
	gl.phase = phaseClientInput
	if eng.clientInputTick != nil {
		eng.clientInputTick()
	}

	// Run all systems in order, measuring each. A panic in an Update ends
	// the tick here, as one in any phase does (MOD-0.20). The
	// measured window is Update plus the AfterSystem flush of the commands
	// it queued. Allocation sampling, when on, brackets the same window from
	// outside the timing so its own cost is not billed to the system.
	sampling := gl.allocSampling
	for i, sys := range gl.systems {
		var allocsBefore uint64
		if sampling {
			allocsBefore = gl.heapAllocObjects()
		}
		sysStart := gl.now()
		gl.phase, gl.phaseSystem = PhaseSystem, i
		sys.Update(dt)
		gl.phase = phaseAfterSystem
		if gl.hooks.AfterSystem != nil {
			gl.hooks.AfterSystem()
		}
		gl.sysTimings[i] = gl.now().Sub(sysStart)
		if sampling {
			gl.sysAllocs[i] = gl.heapAllocObjects() - allocsBefore
		}
	}

	// Pre-flush: pre-removal notifications
	gl.phase = phasePreFlush
	if gl.hooks.PreFlush != nil {
		gl.hooks.PreFlush(dt)
	}

	// Flush entity removals. If replication already sampled this tick's
	// tombstones, these removals are published next tick; otherwise they remain
	// in the current pending batch until a consumer samples them.
	gl.phase = phaseFlushRemovals
	eng.FlushRemovals()

	// Post-flush: post-removal work (spawns, state changes)
	gl.phase = phasePostFlush
	if gl.hooks.PostFlush != nil {
		gl.hooks.PostFlush()
	}

	// Post-tick: periodic saves, etc.
	gl.phase = phasePostTick
	if gl.hooks.PostTick != nil {
		gl.hooks.PostTick()
	}

	gl.phase = phaseMetrics

	tickTotal := gl.now().Sub(tickStart)
	eng.Perf.Record(gl.sysTimings, tickTotal)
	// Over budget is the comparison CellMetrics.RecordTick counts: the tick
	// period is the budget (TestEngine_TickIntervalMsMatchesScheduledPeriod).
	if tickTotal > gl.sched.Period {
		gl.traceOverBudget(tickStart.Add(tickTotal), tickTotal)
	}

	if eng.Metrics != nil {
		gl.bindSystemMetrics(eng.Metrics, sampling)
		var allocs []uint64
		if sampling {
			allocs = gl.sysAllocs
		}
		eng.Metrics.RecordSystemTicks(gl.sysTimings, allocs)

		var real, replica, ghost, connected int
		if eng.EntityCounter != nil {
			real, replica, ghost, connected = eng.EntityCounter()
		}
		eng.Metrics.RecordTick(tickStart, tickTotal, real, replica, ghost, connected)
	}
	return nil
}

// traceOverBudget asks the process's flight recorder, when there is one, to
// dump the trace window of a tick that ran past its period. The recorder
// rate-limits and writes off the loop; this costs an atomic load and, at most,
// a compare-and-swap and a non-blocking send, with no allocation. The cell is
// named by its metrics label, which follows the cell through a rename.
func (gl *GameLoop) traceOverBudget(end time.Time, took time.Duration) {
	r := gl.engine.traces.Load()
	if r == nil {
		return
	}
	cell := ""
	if m := gl.engine.Metrics; m != nil {
		cell = m.CellID()
	}
	r.overBudget(cell, gl.engine.Tick, end, took, gl.sched.Period)
}

// heapAllocsMetric is the runtime/metrics counter allocation sampling reads:
// cumulative heap objects allocated by the whole process. The runtime adds a
// small-object span's allocations to it when the span leaves a P's cache, not
// per allocation, so a delta over one system's run can include objects other
// code allocated earlier and miss some of the system's own.
const heapAllocsMetric = "/gc/heap/allocs:objects"

// heapAllocObjects reads heapAllocsMetric into the loop's reused sample.
// runtime/metrics.Read does not allocate for a uint64 metric, so sampling adds
// no allocation of its own to the tick.
func (gl *GameLoop) heapAllocObjects() uint64 {
	rtmetrics.Read(gl.allocSample)
	if gl.allocSample[0].Value.Kind() != rtmetrics.KindUint64 {
		return 0
	}
	return gl.allocSample[0].Value.Uint64()
}

// bindSystemMetrics registers the loop's system names with m when m, the
// system list or the sampling state changed since the last registration. It
// runs on the first completed tick (engine.Metrics is wired after NewGameLoop)
// and after a live add or remove; it allocates, but never in steady state.
func (gl *GameLoop) bindSystemMetrics(m *metrics.CellMetrics, sampling bool) {
	if gl.metricsBound == m && gl.metricsSampling == sampling {
		return
	}
	m.SetSystems(gl.systemNames, sampling)
	gl.metricsBound, gl.metricsSampling = m, sampling
	if l := gl.engine.Log; l != nil {
		l.Log("engine:loop", "per-system telemetry: %d systems registered (allocation sampling %t)",
			len(gl.systemNames), sampling)
	}
}

// processAdminCmds drains the loop queue with a per-tick time budget. Jobs
// that overrun the schedule's SlowJobThreshold log a warning; once the
// cumulative budget is exceeded, the remaining jobs stay queued until next
// tick. This keeps a slow admin job from eating the tick while still giving
// fast interactive commands instant turnaround. Both numbers come from the
// tick schedule, so they scale with the frame instead of being a fixed 8ms
// that happened to be sized for 20Hz.
func (gl *GameLoop) processAdminCmds() {
	deadline := gl.now().Add(gl.sched.DrainBudget)
	for {
		select {
		case job := <-gl.engine.loopQ.ch:
			if !job.claim() {
				// The caller's context expired and it abandoned the job.
				// Running it now would apply a mutation nobody is waiting
				// for. Skip it, but still respect the drain budget.
				if gl.now().After(deadline) {
					return
				}
				continue
			}
			start := gl.now()
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("loop job panicked: %v", r)
					}
				}()
				if job.fn != nil {
					err = job.fn()
				}
			}()
			job.err = err
			close(job.done)
			if d := gl.now().Sub(start); d > gl.sched.SlowJobThreshold {
				gl.engine.Log.Log("engine:loop", "slow admin job: %v", d)
			}
			if gl.now().After(deadline) {
				return
			}
		default:
			return
		}
	}
}

func (gl *GameLoop) processEvents() {
	var ch <-chan net.PlayerEvent
	if gl.eventsCh != nil {
		ch = gl.eventsCh
	} else if ev, ok := gl.engine.ConnMgr.(interface{ Events() <-chan net.PlayerEvent }); ok {
		// Fallback path for engines constructed without SetEventsCh — typically
		// test harnesses that hold a real *ConnManager. Normal coordinator-mode
		// loops get their events channel via SetEventsCh during bridge wiring;
		// node-mode loops backed by VirtualConnManager (T6+) also use SetEventsCh.
		ch = ev.Events()
	} else {
		return
	}
	for {
		select {
		case evt := <-ch:
			if evt.Connected {
				if gl.hooks.OnConnect != nil {
					gl.hooks.OnConnect(evt.ConnID)
				}
			} else {
				if gl.hooks.OnDisconnect != nil {
					gl.hooks.OnDisconnect(evt.ConnID)
				}
			}
		default:
			return
		}
	}
}
