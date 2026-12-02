package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mmokit/mmokit/pkg/engine/slotclock"
)

// defaultStepTimeout bounds how long one step waits for a single loop to
// start, take its tick or finish it. It is a hang guard, not a schedule: a
// healthy loop finishes a test tick in microseconds, so hitting it means a
// loop is wedged and the test should fail with its name rather than hang.
const defaultStepTimeout = 10 * time.Second

// TickDriver advances every GameLoop attached to it in lockstep, one slot of
// the tick rate's grid at a time, and is the wall clock those loops read. It exists for
// tests (MOD-2.1): production loops sleep to each slot boundary on a locked
// thread (slotTickSource) against the real clock and never see one.
//
// A driven loop ticks only when the driver steps. Each step advances the
// driver's clock to the start of the next slot, delivers one tick to every attached
// loop, and returns once every one of them has finished that tick, so a test
// can assert what N ticks did without sleeping. The clock is computed from
// the step count on the exact ADR-0003 slot grid, start plus the start of
// slot n (slotclock.Rate.SlotStart), never accumulated (ADR-0003 rule 3), so
// at 60 Hz step n reads exactly floor(n×1e9/60) ns after start. A start that
// is a whole second, as every caller's is, is itself a slot boundary of every
// integer rate, so each step lands exactly on the cluster's slot grid and
// the cluster slot each step delivers (Engine.StepSlot) advances by exactly
// one per step.
//
// Loop lifecycle, as a step sees it:
//
//   - Attached but not yet running: the step waits for the loop to start
//     (Run builds its tick source) and then ticks it. A cell created before a
//     step begins is therefore ticked by that step. A loop retired before it
//     ever ran (Engine.RetireLoop, which Cell.Shutdown calls) is skipped.
//   - Running: ticked, and waited for.
//   - Stopped (its Run returned) or faulted (a system panicked and the loop
//     parked): skipped. A faulted tick counts as finished; the fault is on
//     GameLoop.Fault. A stopped loop that is run again rejoins from the
//     first step after its new Run has started; nothing orders a restart
//     against a step, so a test that restarts a loop must not count on the
//     next step ticking it.
//
// A loop attached during a step joins at the next step.
//
// Skip models overrun: it advances the clock without ticking, so every loop's
// next step lands slots later and the loops dilate (ADR-0003 rule 6), as a
// loop whose step ran past its slots would.
//
// A step that cannot finish within its timeout (a loop that never starts, or
// wedges mid-tick) fails, naming the loop, and the error sticks: every later
// step returns it, because the loops no longer agree on the tick.
//
// Advance, Step and AdvanceUntil serialize; Now and Period are safe from any
// goroutine, including the loops'.
type TickDriver struct {
	start       time.Time
	rate        slotclock.Rate
	period      time.Duration
	stepTimeout time.Duration

	// slot is the number of completed clock advances. Atomic because every
	// driven loop reads Now on its own goroutine, many times per tick.
	slot atomic.Int64

	// stepMu serializes steps; mu guards loops and err and is never held
	// while a step waits on a loop.
	stepMu sync.Mutex
	mu     sync.Mutex
	loops  []*drivenLoop
	err    error
}

// NewTickDriver returns a driver whose clock reads start and whose steps
// follow the slot grid of the rate a GameLoop derives from tickRate. Every
// loop attached to it must run at that rate; a loop that asks for another
// period fails the next step.
func NewTickDriver(tickRate int, start time.Time) *TickDriver {
	s := newTickSchedule(tickRate)
	return &TickDriver{
		start:       start,
		rate:        s.Rate,
		period:      s.Period,
		stepTimeout: defaultStepTimeout,
	}
}

// Period is the nominal clock advance per step, rounded to the nearest
// nanosecond; at a rate that does not divide 1e9 a step advances the clock by
// the floor or the ceiling of it, whichever keeps Now on the exact grid.
func (d *TickDriver) Period() time.Duration { return d.period }

// Rate is the rate whose slot grid the driver's clock steps along.
func (d *TickDriver) Rate() slotclock.Rate { return d.rate }

// Slot is the number of steps taken so far.
func (d *TickDriver) Slot() int64 { return d.slot.Load() }

// Now is the driver's wall clock: start plus the start of slot Slot() on the
// rate's grid.
func (d *TickDriver) Now() time.Time {
	// SlotStart cannot fail here: the rate is valid, and a test cannot take
	// the 5.5e11 steps (292 years at 60 Hz) that would overflow int64.
	off, _ := d.rate.SlotStart(0, uint64(d.slot.Load()))
	return d.start.Add(time.Duration(off))
}

// Attach makes gl a driven loop: from its next Run, it ticks only when d
// steps, and its wall clock is d.Now. name labels the loop in step errors.
// Call it before Run, from the goroutine that built gl.
func (d *TickDriver) Attach(gl *GameLoop, name string) {
	m := &drivenLoop{
		name:    name,
		started: make(chan struct{}),
	}
	if q := gl.engine.loopQ; q != nil {
		m.retired = q.gate()
	}
	gl.newTickSource = func(s tickSchedule) tickSource { return d.subscribe(m, s.Period) }
	gl.now = d.Now

	d.mu.Lock()
	d.loops = append(d.loops, m)
	d.mu.Unlock()
}

// Step advances the clock one slot and ticks every attached loop once.
func (d *TickDriver) Step() error { return d.Advance(1) }

// Skip advances the clock n slots and ticks no loop, as if every attached
// loop had overrun them: each loop's next step runs n slots further on, in
// the next free slot, and the n slots are never simulated. It is how a test
// makes loops dilate (ADR-0003 rule 6) without consuming wall time.
func (d *TickDriver) Skip(n int) {
	d.stepMu.Lock()
	defer d.stepMu.Unlock()
	if n > 0 {
		d.slot.Add(int64(n))
	}
}

// Advance takes n steps, stopping at the first that fails.
func (d *TickDriver) Advance(n int) error {
	d.stepMu.Lock()
	defer d.stepMu.Unlock()
	for range n {
		if err := d.step(); err != nil {
			return err
		}
	}
	return nil
}

// AdvanceUntil steps until cond reports true, checking it before the first
// step and after each one, and returns the number of steps taken. It fails
// when cond is still false after maxTicks steps, or when a step fails. cond
// runs on the caller's goroutine between steps, while every driven loop is
// idle.
func (d *TickDriver) AdvanceUntil(maxTicks int, cond func() bool) (int, error) {
	d.stepMu.Lock()
	defer d.stepMu.Unlock()
	for i := 0; ; i++ {
		if cond() {
			return i, nil
		}
		if i == maxTicks {
			return i, fmt.Errorf("tick driver: condition still false after %d ticks", maxTicks)
		}
		if err := d.step(); err != nil {
			return i, err
		}
	}
}

// drivenLoop is one attached loop. src is the tick source of its current
// Run, nil before the first one; started closes when the first Run builds a
// source; retired is the loop queue's gate as of Attach, which only
// RetireLoop (or a stop after a Run) closes — so for a loop that has never
// run, its closing means "will never run".
type drivenLoop struct {
	name    string
	src     *drivenTickSource // guarded by TickDriver.mu
	started chan struct{}
	retired <-chan struct{}
}

// subscribe is a driven loop's newTickSource: it hands Run a fresh source
// and publishes it to the steps.
func (d *TickDriver) subscribe(m *drivenLoop, p time.Duration) tickSource {
	src := &drivenTickSource{
		ch:   make(chan uint64),
		ack:  make(chan struct{}, 1),
		done: make(chan struct{}),
	}
	d.mu.Lock()
	if p != d.period && d.err == nil {
		d.err = fmt.Errorf("tick driver: loop %s runs at period %v, driver steps %v", m.name, p, d.period)
	}
	first := m.src == nil
	m.src = src
	d.mu.Unlock()
	if first {
		close(m.started)
	}
	return src
}

// errStepTimeout marks a step that gave up on a loop.
var errStepTimeout = errors.New("tick driver: step timed out")

// step advances the clock and runs one tick on every loop attached before
// it began. Caller holds stepMu.
func (d *TickDriver) step() error {
	d.mu.Lock()
	if d.err != nil {
		err := d.err
		d.mu.Unlock()
		return err
	}
	loops := append([]*drivenLoop(nil), d.loops...)
	d.mu.Unlock()

	slot := d.slot.Add(1)
	// The tick each loop takes is the cluster slot of the driver's clock,
	// the slot a slot timer reading this clock would wake in.
	tick, err := d.rate.SlotOf(0, d.Now().UnixNano())
	if err != nil {
		tick = uint64(slot) // a start before the Unix epoch: count steps instead
	}
	timeout := time.NewTimer(d.stepTimeout)
	defer timeout.Stop()

	// Deliver every tick before waiting for any, so the loops run the step
	// concurrently, as their real timers would. A send returns once the
	// loop has taken its tick.
	ticked := make([]*drivenLoop, 0, len(loops))
	ticking := make([]*drivenTickSource, 0, len(loops))
	for _, m := range loops {
		src, err := d.awaitStart(m, timeout.C)
		if err != nil {
			return d.fail(fmt.Errorf("%w: loop %s did not start for slot %d", err, m.name, slot))
		}
		if src == nil {
			continue // retired before it ever ran
		}
		select {
		case src.ch <- tick:
			ticked = append(ticked, m)
			ticking = append(ticking, src)
		case <-src.done:
			// Stopped or faulted: no tick to deliver.
		case <-timeout.C:
			return d.fail(fmt.Errorf("%w: loop %s did not take slot %d", errStepTimeout, m.name, slot))
		}
	}
	for i, src := range ticking {
		select {
		case <-src.ack:
		case <-src.done:
			// Faulted mid-tick (the loop stops its source before parking)
			// or stopped: either way it will not tick again this run.
		case <-timeout.C:
			return d.fail(fmt.Errorf("%w: loop %s did not finish slot %d", errStepTimeout, ticked[i].name, slot))
		}
	}
	// A loop that started during this step may have reported a period
	// mismatch after the check at the top.
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

// awaitStart returns m's current tick source, waiting for its first Run if it
// has not had one. It returns nil, nil for a loop retired before it ran.
func (d *TickDriver) awaitStart(m *drivenLoop, timeout <-chan time.Time) (*drivenTickSource, error) {
	select {
	case <-m.started:
	case <-m.retired:
		// Retired before it ran, or raced: Run may have started just
		// before the retire. Prefer a source if there is one.
		select {
		case <-m.started:
		default:
			return nil, nil
		}
	case <-timeout:
		return nil, errStepTimeout
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return m.src, nil
}

// fail records a sticky step error.
func (d *TickDriver) fail(err error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err == nil {
		d.err = err
	}
	return d.err
}

// drivenTickSource is one Run's tick source under a TickDriver. ch carries
// each step's slot and is unbuffered, so a step's send returns only once the
// loop has taken the tick; ack carries the loop's completion report back;
// done closes when Run stops the source.
type drivenTickSource struct {
	ch   chan uint64
	ack  chan struct{}
	done chan struct{}
	once sync.Once
}

// Wait takes the next step's slot, or reports false once ctx is done.
func (s *drivenTickSource) Wait(ctx context.Context) (uint64, bool) {
	select {
	case <-ctx.Done():
		return 0, false
	case slot := <-s.ch:
		return slot, true
	}
}

// Ticked reports a finished tick. ack holds one report and a step drains it
// before delivering the next tick, so this never blocks; the default arm
// only matters after a step gave up on this loop.
func (s *drivenTickSource) Ticked() {
	select {
	case s.ack <- struct{}{}:
	default:
	}
}

func (s *drivenTickSource) Stop() { s.once.Do(func() { close(s.done) }) }
