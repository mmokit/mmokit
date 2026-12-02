package slotclock

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"
)

// BenchmarkSlotTimerLateness measures scheduled-wake lateness: each op sleeps
// to the next slot boundary of a real-time grid and records how late it woke
// (Now() − slot start). It reports p50, p99, p99.9 and max lateness in
// microseconds, and the slots skipped because a wake landed past the next
// boundary (the loop then targets the first slot it can still reach, as
// ADR-0003 rule 6 dilation does, rather than firing the missed ones back to
// back).
//
// Sub-benchmarks: <rate>/nanosleep is Timer (locked thread plus
// clock_nanosleep on Linux; "fallback" elsewhere), and <rate>/sleep is a plain
// time.Sleep loop on an unlocked goroutine, the comparison ADR-0003's revisit
// trigger names.
//
// An op lasts one slot period, so pass a fixed -benchtime=Nx: the percentiles
// need samples, and the default 1 s ramp yields only ~60–120. Lateness is
// sensitive to host load, nice level and virtualization (WSL2's hypervisor
// stalls show up in the tail); compare runs from one machine and setup only.
func BenchmarkSlotTimerLateness(b *testing.B) {
	for _, hz := range []uint32{60, 120} {
		r := Rate{Num: hz, Den: 1}
		b.Run(fmt.Sprintf("%dHz", hz), func(b *testing.B) {
			b.Run(Mechanism, func(b *testing.B) {
				tm := NewTimer()
				defer tm.Close()
				benchLateness(b, r, tm.SleepUntil)
			})
			b.Run("sleep", func(b *testing.B) {
				benchLateness(b, r, sleepUntil)
			})
		})
	}
}

// sleepUntil is the time.Sleep path the slot timer replaces.
func sleepUntil(deadline int64) error {
	for {
		d := deadline - Now()
		if d <= 0 {
			return nil
		}
		time.Sleep(time.Duration(d))
	}
}

func benchLateness(b *testing.B, r Rate, sleep func(deadline int64) error) {
	lateness := make([]int64, 0, b.N)
	epoch := Now()
	k, err := r.SlotOf(epoch, epoch)
	if err != nil {
		b.Fatal(err)
	}
	k++
	var skipped uint64

	b.ResetTimer()
	for range b.N {
		deadline, err := r.SlotStart(epoch, k)
		if err != nil {
			b.Fatal(err)
		}
		if err := sleep(deadline); err != nil {
			b.Fatal(err)
		}
		now := Now()
		lateness = append(lateness, now-deadline)
		cur, err := r.SlotOf(epoch, now)
		if err != nil {
			b.Fatal(err)
		}
		skipped += cur - k
		k = cur + 1
	}
	b.StopTimer()

	slices.Sort(lateness)
	us := func(q float64) float64 {
		return float64(percentile(lateness, q)) / 1e3
	}
	b.ReportMetric(us(0.50), "p50-us")
	b.ReportMetric(us(0.99), "p99-us")
	b.ReportMetric(us(0.999), "p99.9-us")
	b.ReportMetric(us(1), "max-us")
	b.ReportMetric(float64(skipped), "skipped")
}

// percentile returns the nearest-rank q-quantile of sorted samples.
func percentile(sorted []int64, q float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(q*float64(len(sorted)))) - 1
	return sorted[min(max(i, 0), len(sorted)-1)]
}
