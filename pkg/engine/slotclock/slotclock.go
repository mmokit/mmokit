// Package slotclock is the ADR-0003 cluster clock prototype: a rational
// simulation rate, a slot grid computed in integer nanoseconds, and a timer
// that sleeps to an absolute slot boundary.
//
// The grid is computed, never accumulated. Slot k of a grid that starts at
// epoch begins at
//
//	epoch + floor(k × Den × 1e9 / Num) ns
//
// so 60, 120 and 59.94 (60000/1001) Hz are exact, there is no drift, and every
// node with the same epoch and rate computes the same boundaries. SlotOf is the
// inverse: the largest k whose start is at or before t.
//
// The engine's tick schedule holds its rate as a Rate, and the cluster clock
// (pkg/universe.ClusterClock) computes ticks and producer stamps with SlotOf
// and SlotStart (MOD-3.1). Every production cell loop sleeps to its next slot
// boundary with a [Timer] (MOD-3.2, the engine's slotTickSource;
// docs/adr/0003-rational-cluster-clock.md).
package slotclock

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
)

const nsPerSecond = 1_000_000_000

var (
	// ErrInvalidRate reports a Rate with a zero term or a period under 1 ns.
	ErrInvalidRate = errors.New("slotclock: invalid rate")
	// ErrBeforeEpoch reports an instant before the grid's epoch, which has no
	// slot.
	ErrBeforeEpoch = errors.New("slotclock: time before epoch")
	// ErrOutOfRange reports a slot whose start does not fit in int64
	// nanoseconds.
	ErrOutOfRange = errors.New("slotclock: slot start out of int64 range")
	// ErrInterrupted reports a Timer.SleepUntil cut short by Timer.Interrupt.
	ErrInterrupted = errors.New("slotclock: sleep interrupted")
)

// Rate is a simulation rate of Num/Den Hz, so one slot lasts Den/Num seconds.
//
// The terms are uint32 so that every intermediate fits in 128 bits: Den×1e9 is
// below 2^62 and k×Den×1e9 below 2^126 for any uint64 k. A Rate is valid when
// both terms are positive and the period is at least 1 ns (Num ≤ Den×1e9);
// a shorter period would give two slots the same start, and SlotOf could not
// invert SlotStart. Num/Den need not be in lowest terms: scaling both by the
// same factor yields the identical grid.
type Rate struct {
	Num uint32
	Den uint32
}

// Validate reports ErrInvalidRate when r has a zero term or a period under
// 1 ns.
func (r Rate) Validate() error {
	if r.Num == 0 || r.Den == 0 || uint64(r.Num) > r.periodNumerator() {
		return fmt.Errorf("%w: %d/%d Hz", ErrInvalidRate, r.Num, r.Den)
	}
	return nil
}

// Hz is the rate as a float, Num/Den: for reporting, never for slot math.
func (r Rate) Hz() float64 {
	return float64(r.Num) / float64(r.Den)
}

// periodNumerator is Den×1e9: the period is periodNumerator/Num ns.
func (r Rate) periodNumerator() uint64 {
	return uint64(r.Den) * nsPerSecond
}

// SlotStart returns the instant, in nanoseconds on the epoch's clock, at
// which slot k begins: epoch + floor(k × Den × 1e9 / Num), exact for every k.
// It returns ErrOutOfRange when that instant exceeds math.MaxInt64, which is
// the bound on k: k ≤ SlotOf(epoch, math.MaxInt64). At 60 Hz and epoch 0 that
// is about 5.5e11 slots, 292 years.
func (r Rate) SlotStart(epoch int64, k uint64) (int64, error) {
	if err := r.Validate(); err != nil {
		return 0, err
	}
	hi, lo := bits.Mul64(k, r.periodNumerator())
	// bits.Div64 panics when the quotient needs more than 64 bits, which is
	// exactly when hi ≥ Num.
	if hi >= uint64(r.Num) {
		return 0, fmt.Errorf("%w: slot %d at %d/%d Hz", ErrOutOfRange, k, r.Num, r.Den)
	}
	off, _ := bits.Div64(hi, lo, uint64(r.Num))
	// The room above epoch is MaxInt64 − epoch, which exceeds MaxInt64 for a
	// negative epoch but always fits in uint64; wrapping arithmetic computes it
	// for either sign, and the sum below in two's complement.
	if off > uint64(math.MaxInt64)-uint64(epoch) {
		return 0, fmt.Errorf("%w: slot %d at %d/%d Hz from epoch %d", ErrOutOfRange, k, r.Num, r.Den, epoch)
	}
	return int64(uint64(epoch) + off), nil
}

// SlotOf returns the slot that contains t: the largest k with
// SlotStart(epoch, k) ≤ t. An instant before the epoch belongs to no slot and
// returns ErrBeforeEpoch: the cluster clock never reads before its epoch, so
// such a t is a bug upstream (a wrong epoch or a foreign clock), and clamping it
// to slot 0 would hide that.
//
// With d = t − epoch, D = Den×1e9 and N = Num, slot k starts at or before t
// when floor(k·D/N) ≤ d, that is when k·D ≤ (d+1)·N − 1, so
// k = floor((d·N + N − 1) / D) exactly. The shortcut floor(d·N/D) is one slot
// low whenever a slot starts within the fractional nanosecond the floor in
// SlotStart dropped.
func (r Rate) SlotOf(epoch, t int64) (uint64, error) {
	if err := r.Validate(); err != nil {
		return 0, err
	}
	if t < epoch {
		return 0, fmt.Errorf("%w: %d < %d", ErrBeforeEpoch, t, epoch)
	}
	// t ≥ epoch, so the true difference is in [0, 2^64) and wrapping
	// subtraction yields it exactly even when t − epoch overflows int64.
	d := uint64(t) - uint64(epoch)
	n := uint64(r.Num)
	hi, lo := bits.Mul64(d, n)
	var carry uint64
	lo, carry = bits.Add64(lo, n-1, 0)
	hi += carry
	// d·N + N − 1 < 2^64·N, so hi < N ≤ D (Validate) and the quotient fits.
	k, _ := bits.Div64(hi, lo, r.periodNumerator())
	return k, nil
}
