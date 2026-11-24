package slotclock

import (
	"errors"
	"math"
	"math/big"
	"math/rand/v2"
	"testing"
)

// exactSlotStart is the reference: epoch + floor(k*den*1e9/num) in arbitrary
// precision. ok is false when the result does not fit in int64.
func exactSlotStart(r Rate, epoch int64, k uint64) (int64, bool) {
	n := new(big.Int).SetUint64(k)
	n.Mul(n, new(big.Int).SetUint64(uint64(r.Den)))
	n.Mul(n, big.NewInt(1e9))
	n.Quo(n, new(big.Int).SetUint64(uint64(r.Num))) // non-negative, so Quo is floor
	n.Add(n, big.NewInt(epoch))
	if !n.IsInt64() {
		return 0, false
	}
	return n.Int64(), true
}

// TestSlotGridNoDrift is MOD-0.33's first exit test: slot starts are computed
// from k, so slot 1e9 at 60 Hz (about 193 days in) is the exact rational time,
// and whole-second boundaries stay exact for 60, 120 and 59.94 Hz. The
// accumulated alternatives are shown drifting so the comparison means
// something.
func TestSlotGridNoDrift(t *testing.T) {
	const k = 1_000_000_000

	// floor(1e9 * 1e9 / 60) = floor(16666666666666666.67).
	const want60 = int64(16_666_666_666_666_666)
	for _, epoch := range []int64{0, 1_234_567_890_123, -5_000_000_000} {
		got, err := Rate{Num: 60, Den: 1}.SlotStart(epoch, k)
		if err != nil {
			t.Fatalf("SlotStart(%d, %d) at 60 Hz: %v", epoch, k, err)
		}
		if got != epoch+want60 {
			t.Fatalf("SlotStart(%d, %d) at 60 Hz = %d, want %d (off by %d ns)",
				epoch, k, got, epoch+want60, got-(epoch+want60))
		}
	}

	// Every whole second is a slot boundary, exactly, for as long as the grid
	// runs: slot hz*n starts at n*den seconds.
	rates := []struct {
		name string
		r    Rate
	}{
		{"60Hz", Rate{Num: 60, Den: 1}},
		{"120Hz", Rate{Num: 120, Den: 1}},
		{"59.94Hz", Rate{Num: 60000, Den: 1001}},
		{"30Hz", Rate{Num: 30, Den: 1}},
		{"20Hz", Rate{Num: 20, Den: 1}},
	}
	const epoch = int64(987_654_321)
	for _, tc := range rates {
		for _, n := range []uint64{1, 2, 3, 7, 3600, 86_400, 1_000_000, 100_000_000} {
			if n*uint64(tc.r.Den) > (math.MaxInt64-uint64(epoch))/1e9 {
				continue // n×den seconds is past int64 nanoseconds
			}
			kk := uint64(tc.r.Num) * n
			got, err := tc.r.SlotStart(epoch, kk)
			if err != nil {
				t.Fatalf("%s: SlotStart(slot %d): %v", tc.name, kk, err)
			}
			want := epoch + int64(n)*int64(tc.r.Den)*1e9
			if got != want {
				t.Fatalf("%s: slot %d starts at %d, want exactly %d (off by %d ns)",
					tc.name, kk, got, want, got-want)
			}
		}
		// And slot 1e9 agrees with arbitrary precision.
		got, err := tc.r.SlotStart(epoch, k)
		want, ok := exactSlotStart(tc.r, epoch, k)
		if err != nil || !ok || got != want {
			t.Fatalf("%s: SlotStart(slot 1e9) = %d, %v; exact = %d", tc.name, got, err, want)
		}
	}

	// The alternatives the ADR rejects, for contrast. Neither is the code under
	// test; they show what "no drift" rules out.
	exact := epoch + want60
	rounded := epoch + k*int64(16_666_667) // nearest whole-ns period, accumulated
	wholeMs := epoch + k*int64(17_000_000) // today's whole-ms period at 60 Hz
	if rounded == exact || wholeMs == exact {
		t.Fatalf("accumulated periods should drift: rounded %d, whole-ms %d, exact %d", rounded, wholeMs, exact)
	}
	t.Logf("slot 1e9 at 60 Hz: rounded-period drift %+d ns, whole-ms drift %+d ns",
		rounded-exact, wholeMs-exact)

	const steps = 1_000_000 // about 4.6 hours at 60 Hz
	acc := float64(epoch)
	for range steps {
		acc += 1e9 / 60.0
	}
	exactSteps, _ := Rate{Num: 60, Den: 1}.SlotStart(epoch, steps)
	if int64(acc) == exactSteps {
		t.Fatalf("float64 accumulation over %d steps should drift from %d", steps, exactSteps)
	}
	t.Logf("float64 accumulated period after %d slots: drift %+d ns", steps, int64(acc)-exactSteps)
}

// TestSlotOfInvertsSlotStart is MOD-0.33's second exit test: for random rates,
// epochs and slots, SlotOf maps every instant of slot k, first and last
// nanosecond, back to k, and SlotStart matches arbitrary-precision arithmetic.
func TestSlotOfInvertsSlotStart(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x5107c10c, 0x0d0033))
	common := []Rate{
		{Num: 60, Den: 1}, {Num: 120, Den: 1}, {Num: 30, Den: 1}, {Num: 20, Den: 1},
		{Num: 60000, Den: 1001}, {Num: 1, Den: 1}, {Num: 3, Den: 4}, {Num: 1_000_000_000, Den: 1},
		{Num: math.MaxUint32, Den: math.MaxUint32}, {Num: 1, Den: math.MaxUint32},
	}
	randRate := func() Rate {
		for {
			var r Rate
			switch rng.IntN(3) {
			case 0:
				return common[rng.IntN(len(common))]
			case 1:
				r = Rate{Num: uint32(1 + rng.IntN(1000)), Den: uint32(1 + rng.IntN(1000))}
			default:
				r = Rate{Num: rng.Uint32(), Den: rng.Uint32()}
			}
			if r.Validate() == nil {
				return r
			}
		}
	}

	const iterations = 200_000
	for i := range iterations {
		r := randRate()
		var epoch int64
		switch rng.IntN(3) {
		case 0:
			epoch = 0
		case 1:
			epoch = rng.Int64N(1 << 50)
		default:
			epoch = rng.Int64() - math.MaxInt64/2 // includes negative epochs
		}
		// The last slot whose successor still starts in range, so slot k's last
		// nanosecond is representable.
		top, err := r.SlotOf(epoch, math.MaxInt64)
		if err != nil {
			t.Fatalf("SlotOf(%d, MaxInt64) at %d/%d: %v", epoch, r.Num, r.Den, err)
		}
		if top == 0 {
			continue
		}
		var k uint64
		switch rng.IntN(4) {
		case 0:
			k = rng.Uint64N(1000) % top
		case 1:
			k = top - 1 - rng.Uint64N(min(top, 1000))
		default:
			k = rng.Uint64N(top)
		}

		start, err := r.SlotStart(epoch, k)
		if err != nil {
			t.Fatalf("SlotStart(%d, %d) at %d/%d: %v", epoch, k, r.Num, r.Den, err)
		}
		if want, ok := exactSlotStart(r, epoch, k); !ok || start != want {
			t.Fatalf("SlotStart(%d, %d) at %d/%d = %d, exact %d", epoch, k, r.Num, r.Den, start, want)
		}
		next, err := r.SlotStart(epoch, k+1)
		if err != nil {
			t.Fatalf("SlotStart(%d, %d) at %d/%d: %v", epoch, k+1, r.Num, r.Den, err)
		}
		if next <= start {
			t.Fatalf("slots %d and %d at %d/%d start at %d and %d; the grid must increase strictly",
				k, k+1, r.Num, r.Den, start, next)
		}
		for _, at := range []int64{start, next - 1, start + (next-start)/2} {
			got, err := r.SlotOf(epoch, at)
			if err != nil || got != k {
				t.Fatalf("iteration %d: SlotOf(%d, %d) at %d/%d = %d, %v; want slot %d (starts %d, next %d)",
					i, epoch, at, r.Num, r.Den, got, err, k, start, next)
			}
		}
	}
}

func TestRateValidate(t *testing.T) {
	for _, r := range []Rate{{0, 1}, {1, 0}, {0, 0}, {2_000_000_000, 1}, {math.MaxUint32, 4}} {
		if err := r.Validate(); !errors.Is(err, ErrInvalidRate) {
			t.Errorf("Rate%+v.Validate() = %v, want ErrInvalidRate", r, err)
		}
		if _, err := r.SlotStart(0, 1); !errors.Is(err, ErrInvalidRate) {
			t.Errorf("Rate%+v.SlotStart = %v, want ErrInvalidRate", r, err)
		}
		if _, err := r.SlotOf(0, 1); !errors.Is(err, ErrInvalidRate) {
			t.Errorf("Rate%+v.SlotOf = %v, want ErrInvalidRate", r, err)
		}
	}
	for _, r := range []Rate{{60, 1}, {60000, 1001}, {1_000_000_000, 1}, {math.MaxUint32, 5}} {
		if err := r.Validate(); err != nil {
			t.Errorf("Rate%+v.Validate() = %v, want nil", r, err)
		}
	}
}

func TestSlotOfBeforeEpoch(t *testing.T) {
	r := Rate{Num: 60, Den: 1}
	if _, err := r.SlotOf(1000, 999); !errors.Is(err, ErrBeforeEpoch) {
		t.Fatalf("SlotOf before the epoch = %v, want ErrBeforeEpoch", err)
	}
	if k, err := r.SlotOf(1000, 1000); err != nil || k != 0 {
		t.Fatalf("SlotOf at the epoch = %d, %v; want 0", k, err)
	}
	// The full int64 span is 2^64-1 ns, which only 128-bit arithmetic holds.
	k, err := r.SlotOf(math.MinInt64, math.MaxInt64)
	if err != nil {
		t.Fatalf("SlotOf over the full int64 span: %v", err)
	}
	if _, ok := exactSlotStart(r, math.MinInt64, k); !ok {
		t.Fatalf("SlotOf over the full int64 span = %d, which starts after MaxInt64", k)
	}
	if _, ok := exactSlotStart(r, math.MinInt64, k+1); ok {
		t.Fatalf("SlotOf over the full int64 span = %d, but slot %d also starts by MaxInt64", k, k+1)
	}
}

func TestSlotStartOutOfRange(t *testing.T) {
	r := Rate{Num: 60, Den: 1}
	for _, epoch := range []int64{0, math.MaxInt64 - 1e9, -1e18} {
		last, err := r.SlotOf(epoch, math.MaxInt64)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.SlotStart(epoch, last); err != nil {
			t.Fatalf("SlotStart(%d, last slot %d): %v", epoch, last, err)
		}
		if _, err := r.SlotStart(epoch, last+1); !errors.Is(err, ErrOutOfRange) {
			t.Fatalf("SlotStart(%d, %d) past the last slot = %v, want ErrOutOfRange", epoch, last+1, err)
		}
	}
	// The 128-bit quotient itself overflows 64 bits.
	if _, err := (Rate{Num: 1, Den: math.MaxUint32}).SlotStart(0, math.MaxUint64); !errors.Is(err, ErrOutOfRange) {
		t.Fatalf("SlotStart with a 128-bit quotient = %v, want ErrOutOfRange", err)
	}
}
