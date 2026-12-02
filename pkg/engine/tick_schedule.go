package engine

import (
	"time"

	"github.com/mmokit/mmokit/pkg/engine/slotclock"
)

// defaultTickRate is the rate substituted when Config.TickRate is unset or
// nonsensical: 20 Hz, the rate every in-tree configuration uses.
const defaultTickRate = 20

// maxTickRate is the highest schedulable rate. The slot grid itself is exact
// far above it, but the v2 wire's producedAtMs is whole milliseconds of a
// slot's start (ADR-0003), and above 1000 Hz two consecutive slots would
// share one stamp.
const maxTickRate = 1000

// tickSchedule is the single derivation of a tick rate into everything the
// engine schedules against. Every consumer reads one of its fields rather than
// recomputing 1000/TickRate; before CE-008 there were six such recomputations
// and they did not agree.
//
// Rate is the ADR-0003 rational rate, and the cluster's slot grid is computed
// from it: slot k starts floor(k × Den × 1e9 / Num) ns after the epoch
// (slotclock.Rate.SlotStart). The loop's slot timer, each step's slot
// (Engine.StepSlot) and the producedAtMs stamp (Engine.StepTimeMs) all
// derive from that one grid of the cluster clock, so every integer rate up
// to maxTickRate, 60 and 120 Hz included, runs exactly. Before MOD-3.1 the period was whole
// milliseconds and 60 Hz ran at 58.8 Hz.
type tickSchedule struct {
	// Requested is the configured rate, recorded verbatim for logging.
	Requested int
	// Rate is the rate the loop runs at: Requested, or the substitute when
	// Requested is out of range. It is what Engine.SlotRate reports.
	Rate slotclock.Rate
	// Period is the slot length rounded to the nearest nanosecond, the
	// closest a time.Duration comes to Den/Num seconds: the budget a tick's
	// overrun is measured against. Nothing is scheduled by adding it up; the
	// loop's slot timer sleeps to each slot's computed start
	// (slotTickSource), and tick identity comes only from the grid.
	Period time.Duration
	// Dt is the fixed timestep handed to every system, in seconds: Den/Num,
	// the exact fraction rounded once to float32.
	Dt float32
	// Clamped reports that the requested rate was unusable and a substitute
	// rate was installed.
	Clamped bool
	// DrainBudget is the soft per-tick allowance the loop spends running
	// queued loop jobs. Derived from the period rather than fixed, so a
	// faster tick rate does not hand the admin queue most of the frame.
	DrainBudget time.Duration
	// SlowJobThreshold is the per-job wall time above which the drain logs
	// a warning, for handlers that claim to be fast and are not.
	SlowJobThreshold time.Duration
	// DilationWindow is how many of the latest steps the dilation factor
	// (steps run ÷ slots elapsed, endstate §4.5) is measured over: one
	// second of steps at the scheduled rate, and never fewer than
	// minDilationWindow, so the factor answers within about a second
	// undilated, and in proportionally longer while dilated.
	DilationWindow int
}

// minDilationWindow keeps the dilation factor from swinging on a single
// overrun at rates of a few hertz.
const minDilationWindow = 8

// maxDrainBudget caps the drain allowance at its historical value, so slowing
// the tick rate down does not let admin work grow without bound.
const maxDrainBudget = 8 * time.Millisecond

// newTickSchedule derives the schedule for tickRate. A rate at or below zero
// is replaced by defaultTickRate and one above maxTickRate by maxTickRate;
// every rate in between is exact.
func newTickSchedule(tickRate int) tickSchedule {
	s := tickSchedule{Requested: tickRate}
	hz := tickRate
	switch {
	case tickRate <= 0:
		hz = defaultTickRate
		s.Clamped = true
	case tickRate > maxTickRate:
		hz = maxTickRate
		s.Clamped = true
	}
	s.Rate = slotclock.Rate{Num: uint32(hz), Den: 1}
	periodNs := uint64(s.Rate.Den) * uint64(time.Second)
	num := uint64(s.Rate.Num)
	s.Period = time.Duration((2*periodNs + num) / (2 * num))
	s.Dt = float32(s.Rate.Den) / float32(s.Rate.Num)

	// A quarter of the frame, never more than 8ms and never less than 1ms.
	// The fixed 8ms this replaces was 16% of a 50ms tick but 80% of the
	// 10ms tick at 100Hz, and the fixed 5ms warning threshold exceeded the
	// entire period above 167Hz.
	s.DrainBudget = s.Period / 4
	if s.DrainBudget > maxDrainBudget {
		s.DrainBudget = maxDrainBudget
	}
	if s.DrainBudget < time.Millisecond {
		s.DrainBudget = time.Millisecond
	}
	s.SlowJobThreshold = s.DrainBudget / 2
	s.DilationWindow = max(int((s.Rate.Num+s.Rate.Den-1)/s.Rate.Den), minDilationWindow)
	return s
}

// EffectiveRate is the rate the loop runs at, in Hz: exactly Num/Den. It
// differs from Requested only when the request was clamped.
func (s tickSchedule) EffectiveRate() float64 {
	return s.Rate.Hz()
}

// WholeMs is d rounded to the nearest millisecond, for the integer budget
// fields operators read (perf snapshots); a 60 Hz tick shows as 17 ms.
func WholeMs(d time.Duration) int {
	return int(d.Round(time.Millisecond) / time.Millisecond)
}
