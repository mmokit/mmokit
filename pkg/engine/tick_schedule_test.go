package engine

import (
	"math"
	"math/big"
	"strconv"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/engine/slotclock"
)

func TestNewTickSchedule_Table(t *testing.T) {
	cases := []struct {
		rate    int
		hz      uint32
		period  time.Duration
		dt      float32
		clamped bool
	}{
		{rate: 20, hz: 20, period: 50 * time.Millisecond, dt: 0.05},
		{rate: 25, hz: 25, period: 40 * time.Millisecond, dt: 0.04},
		{rate: 100, hz: 100, period: 10 * time.Millisecond, dt: 0.01},
		// Rates that do not divide 1000: exact on the slot grid, and the
		// period budget is the nearest nanosecond.
		{rate: 30, hz: 30, period: 33_333_333, dt: float32(1) / 30},
		{rate: 60, hz: 60, period: 16_666_667, dt: float32(1) / 60},
		{rate: 120, hz: 120, period: 8_333_333, dt: float32(1) / 120},
		{rate: 144, hz: 144, period: 6_944_444, dt: float32(1) / 144},
		{rate: 1000, hz: 1000, period: time.Millisecond, dt: 0.001},
		{rate: 0, hz: 20, period: 50 * time.Millisecond, dt: 0.05, clamped: true},
		{rate: -1, hz: 20, period: 50 * time.Millisecond, dt: 0.05, clamped: true},
		{rate: 1500, hz: 1000, period: time.Millisecond, dt: 0.001, clamped: true},
	}
	for _, c := range cases {
		s := newTickSchedule(c.rate)
		if s.Requested != c.rate {
			t.Errorf("rate %d: Requested = %d, want %d", c.rate, s.Requested, c.rate)
		}
		if want := (slotclock.Rate{Num: c.hz, Den: 1}); s.Rate != want {
			t.Errorf("rate %d: Rate = %v, want %v", c.rate, s.Rate, want)
		}
		if s.Period != c.period {
			t.Errorf("rate %d: Period = %v, want %v", c.rate, s.Period, c.period)
		}
		if s.Dt != c.dt {
			t.Errorf("rate %d: Dt = %v, want %v", c.rate, s.Dt, c.dt)
		}
		if s.Clamped != c.clamped {
			t.Errorf("rate %d: Clamped = %v, want %v", c.rate, s.Clamped, c.clamped)
		}
	}
}

// TestNewTickSchedule_DrainBudget pins the loop-job allowance to the frame.
// The fixed 8ms it replaces was 16% of a 50ms tick but 80% of the 10ms tick
// at 100Hz — a rate this repository already runs in op_dispatch_cell_test —
// and the fixed 5ms warning threshold exceeded the entire period above 167Hz.
func TestNewTickSchedule_DrainBudget(t *testing.T) {
	cases := []struct {
		rate      int
		budget    time.Duration
		slowAfter time.Duration
	}{
		// 50ms/4 is 12.5ms, capped at the historical 8ms.
		{rate: 20, budget: 8 * time.Millisecond, slowAfter: 4 * time.Millisecond},
		{rate: 1, budget: 8 * time.Millisecond, slowAfter: 4 * time.Millisecond},
		{rate: 100, budget: 2500 * time.Microsecond, slowAfter: 1250 * time.Microsecond},
		{rate: 60, budget: 4_166_666, slowAfter: 2_083_333},
		// Floored: a 1ms period would otherwise budget 250us.
		{rate: 1000, budget: time.Millisecond, slowAfter: 500 * time.Microsecond},
	}
	for _, c := range cases {
		s := newTickSchedule(c.rate)
		if s.DrainBudget != c.budget {
			t.Errorf("rate %d: DrainBudget = %v, want %v", c.rate, s.DrainBudget, c.budget)
		}
		if s.SlowJobThreshold != c.slowAfter {
			t.Errorf("rate %d: SlowJobThreshold = %v, want %v", c.rate, s.SlowJobThreshold, c.slowAfter)
		}
	}
	for rate := 1; rate <= maxTickRate; rate++ {
		s := newTickSchedule(rate)
		if s.DrainBudget > s.Period {
			t.Fatalf("rate %d: drain budget %v exceeds the whole %v frame", rate, s.DrainBudget, s.Period)
		}
		if s.DrainBudget < time.Millisecond {
			t.Fatalf("rate %d: drain budget %v starves the queue", rate, s.DrainBudget)
		}
	}
}

// TestNewTickSchedule_EveryRateIsExact pins the properties every consumer
// relies on, across the whole schedulable range: the rate is the request, the
// timestep is the exact fraction rounded once (bit-identical to the
// coordinator's old float32(1.0)/float32(TickRate)), the period is the
// nearest nanosecond of the slot length, and no two slots share a
// millisecond producer stamp.
func TestNewTickSchedule_EveryRateIsExact(t *testing.T) {
	for rate := 1; rate <= maxTickRate; rate++ {
		s := newTickSchedule(rate)
		if s.Clamped {
			t.Fatalf("rate %d: Clamped, want a schedulable rate", rate)
		}
		if s.EffectiveRate() != float64(rate) {
			t.Fatalf("rate %d: EffectiveRate = %v, want exactly %d", rate, s.EffectiveRate(), rate)
		}
		want := float32(1.0) / float32(rate)
		if math.Float32bits(s.Dt) != math.Float32bits(want) {
			t.Fatalf("rate %d: Dt = %v (%#x), exact fraction = %v (%#x)",
				rate, s.Dt, math.Float32bits(s.Dt), want, math.Float32bits(want))
		}
		if err := s.Rate.Validate(); err != nil {
			t.Fatalf("rate %d: %v", rate, err)
		}
		if exact := 1e9 / float64(rate); math.Abs(float64(s.Period)-exact) > 0.5 {
			t.Fatalf("rate %d: Period = %dns, want the nearest nanosecond to %.3f", rate, s.Period, exact)
		}
		if s.Period < time.Millisecond {
			t.Fatalf("rate %d: Period %v is under a millisecond; two slots would share a producedAtMs stamp", rate, s.Period)
		}
	}
}

// exactSlotOffsetNs is ADR-0003 rule 3 computed in math/big, independently of
// the code under test: slot k of a rate-Hz grid starts floor(k×1e9/rate) ns
// after the epoch.
func exactSlotOffsetNs(k uint64, rate int) int64 {
	n := new(big.Int).Mul(new(big.Int).SetUint64(k), big.NewInt(1e9))
	return n.Quo(n, big.NewInt(int64(rate))).Int64()
}

// TestTickSchedule_Exact60And120Hz is MOD-3.1's engine exit test: 30, 60 and
// 120 Hz schedule exactly on the ADR-0003 slot grid. The effective rate is
// the requested rate, dt is the exact fraction, the period budget is the
// nearest nanosecond, and the tick driver's clock (what every driven test's
// cluster clock reads) sits on the exact grid with no drift over millions of
// consecutive slots and at slot indices a billion in. Before MOD-3.1 the
// period was whole milliseconds: 60 Hz ran at 58.8 Hz and 120 Hz at 125.
func TestTickSchedule_Exact60And120Hz(t *testing.T) {
	for _, rate := range []int{20, 30, 60, 120} {
		t.Run(strconv.Itoa(rate)+"Hz", func(t *testing.T) { testExactSlotGrid(t, rate) })
	}
}

func testExactSlotGrid(t *testing.T, rate int) {
	s := newTickSchedule(rate)
	if got := s.EffectiveRate(); got != float64(rate) {
		t.Errorf("rate %d: EffectiveRate = %v, want exactly %d", rate, got, rate)
	}
	if want := float32(1) / float32(rate); math.Float32bits(s.Dt) != math.Float32bits(want) {
		t.Errorf("rate %d: Dt = %v, want the exact fraction %v", rate, s.Dt, want)
	}
	// The nearest representable Duration: the budget a tick's overrun is
	// measured against. The slot timer never paces by it.
	if want := time.Duration((2_000_000_000 + rate) / (2 * rate)); s.Period != want {
		t.Errorf("rate %d: Period = %v, want %v", rate, s.Period, want)
	}

	d := NewTickDriver(rate, driverEpoch)
	// Two million consecutive slots, each checked against floor(k×1e9/rate)
	// (exact in uint64 for k below 1.8e10): computed, never accumulated, so
	// every boundary is the rational one and steps alternate between the
	// floor and the ceiling of the period.
	const consecutive = 2_000_000
	for k := uint64(0); k <= consecutive; k++ {
		d.slot.Store(int64(k))
		want := time.Duration(k * 1_000_000_000 / uint64(rate))
		if got := d.Now().Sub(driverEpoch); got != want {
			t.Fatalf("rate %d: slot %d is %v after the epoch, want exactly %v (drift %v)",
				rate, k, got, want, got-want)
		}
	}
	// Far slots, against math/big: a second of slots is exactly a second,
	// and a billion slots in the grid has not moved by a nanosecond.
	for _, k := range []uint64{uint64(rate), 1_000_000_007, 1_000_000_000 * uint64(rate) / 60} {
		d.slot.Store(int64(k))
		if got, want := d.Now().Sub(driverEpoch), time.Duration(exactSlotOffsetNs(k, rate)); got != want {
			t.Errorf("rate %d: slot %d is %v after the epoch, want exactly %v (drift %v)",
				rate, k, got, want, got-want)
		}
	}
}
