package engine

import (
	"context"
	"errors"
	"time"

	"github.com/mmokit/mmokit/pkg/engine/slotclock"
	"github.com/mmokit/mmokit/pkg/logger"
)

// maxClockStepBack is how far the cluster clock may step backwards before the
// slot timer stops waiting for it to come back. Within it the timer sleeps
// until the clock reaches the slot after the last one ticked, so no slot is
// ticked twice; past it (a wall-clock step on the host, which the cluster
// clock's EMA never produces) the timer re-anchors on the clock's new slot,
// logs it, and carries on rather than idling the cell for the size of the step.
const maxClockStepBack = time.Second

// slotTickSource is the production tick source (ADR-0003 rule 5): the cell
// loop's goroutine is locked to its OS thread for the whole Run
// (slotclock.NewTimer), and each Wait sleeps that thread to the start of the
// next slot of the cluster's grid with clock_nanosleep on an absolute
// CLOCK_MONOTONIC deadline. Slot k of the grid starts
// SlotStart(0, k) ns on the cluster clock (Engine.SetClusterClock), the grid
// ClusterClock.ClusterTick reads, so the loop wakes just after each boundary
// and every tick reads its own slot; time.NewTicker, which this replaces, ran
// at an arbitrary phase to the grid and woke about 0.6 ms late at p50
// (docs/programs/modernization/evidence.md §5.3).
//
// The cluster clock is wall time plus the coordinator's offset, while the
// timer sleeps on the monotonic clock, so each Wait converts the boundary to a
// monotonic deadline from one pair of readings (cluster first, so any skew
// wakes the loop late, never early) and, on waking, re-reads the cluster clock
// and sleeps again if an offset change left it short of the boundary. Nothing
// accumulates across ticks: every deadline is a slot start computed from k.
//
// Overrun (ADR-0003 rule 6, endstate §4.5): Wait returns at once when a slot
// later than the last one ticked has already begun, so a step that overran
// its slot is followed immediately by one in the slot it overran into, late
// within that slot; slots that passed entirely during the overrun are never
// simulated, and nothing catches up. MOD-3.3 counts those skipped slots and
// reports dilation.
//
// Every method runs on the loop goroutine, which owns the locked thread. The
// one cross-goroutine path is shutdown: Wait arms context.AfterFunc to
// interrupt the sleep, so cancelling the loop's context wakes it at once
// rather than at the next boundary.
type slotTickSource struct {
	timer      *slotclock.Timer
	rate       slotclock.Rate
	period     time.Duration
	clusterNow func() int64
	log        *logger.Logger

	primed      bool
	last        uint64      // the slot the previous Wait returned in
	stopWake    func() bool // disarms the shutdown interrupt; nil until the first Wait
	clockWarned bool
}

// newSlotTickSource locks the calling goroutine, the loop's, to its OS thread
// until Stop, and returns a source that ticks on s's slot grid of clusterNow.
func newSlotTickSource(s tickSchedule, clusterNow func() int64, log *logger.Logger) *slotTickSource {
	return &slotTickSource{
		timer:      slotclock.NewTimer(),
		rate:       s.Rate,
		period:     s.Period,
		clusterNow: clusterNow,
		log:        log,
	}
}

// Wait sleeps until the next slot the loop has not ticked has begun and
// reports true, or reports false once ctx is done. The first Wait of a Run
// aligns to the next boundary rather than ticking mid-slot.
func (s *slotTickSource) Wait(ctx context.Context) bool {
	if s.stopWake == nil {
		s.stopWake = context.AfterFunc(ctx, s.timer.Interrupt)
	}
	for ctx.Err() == nil {
		now := s.clusterNow()
		cur, err := s.rate.SlotOf(0, now)
		if err != nil {
			// Only an injected clock that reads before the Unix epoch gets
			// here. Keep the cell ticking at the period instead of stalling.
			s.warnClock("cluster clock reads %d ns, before the slot grid's epoch (%v); pacing ticks by the %v period instead of the grid", now, err, s.period)
			s.sleep(slotclock.Now() + int64(s.period))
			return ctx.Err() == nil
		}
		if !s.primed {
			s.primed, s.last = true, cur
		}
		if cur > s.last {
			s.last = cur
			return true
		}
		next, err := s.rate.SlotStart(0, s.last+1)
		if err != nil {
			// Slot starts overflow int64 292 years after the epoch at 60 Hz.
			s.warnClock("slot %d is past the grid's range (%v); pacing ticks by the %v period instead of the grid", s.last+1, err, s.period)
			s.sleep(slotclock.Now() + int64(s.period))
			return ctx.Err() == nil
		}
		ahead := next - now
		if ahead > int64(s.period+maxClockStepBack) {
			s.log.Log("engine:loop",
				"slot timer: the cluster clock stepped back %v past slot %d; re-anchoring on slot %d",
				time.Duration(ahead)-s.period, s.last, cur)
			s.last = cur
			continue
		}
		s.sleep(slotclock.Now() + ahead)
	}
	return false
}

// sleep sleeps the locked thread to a monotonic deadline. Interruption is not
// an error: Wait's loop sees the cancelled context. clock_nanosleep has no
// other failure for a valid deadline, but should one occur, the time.Sleep
// fallback keeps the cell ticking.
func (s *slotTickSource) sleep(deadline int64) {
	err := s.timer.SleepUntil(deadline)
	if err == nil || errors.Is(err, slotclock.ErrInterrupted) {
		return
	}
	s.warnClock("slot timer: %v; sleeping with time.Sleep instead", err)
	if d := deadline - slotclock.Now(); d > 0 {
		time.Sleep(time.Duration(d))
	}
}

// warnClock logs a scheduling anomaly once per Run, so a broken clock cannot
// flood the log at the tick rate.
func (s *slotTickSource) warnClock(format string, args ...any) {
	if s.clockWarned {
		return
	}
	s.clockWarned = true
	s.log.Log("engine:loop", format, args...)
}

// Ticked is a no-op: the timer paces itself.
func (s *slotTickSource) Ticked() {}

// Stop disarms the shutdown interrupt and unlocks the loop's OS thread. Call
// on the loop goroutine; it is idempotent.
func (s *slotTickSource) Stop() {
	if s.stopWake != nil {
		s.stopWake()
	}
	s.timer.Close()
}
