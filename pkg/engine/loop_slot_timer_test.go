package engine

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/engine/slotclock"
)

// slotSample is what one tick of a slot-timed loop read from its cluster
// clock: the slot it ran in, how far past that slot's start it read the
// clock, and the OS thread it ran on.
type slotSample struct {
	slot  uint64
	phase time.Duration
	tid   int
}

// runSlotTimedLoop runs a production GameLoop, on the tick source NewGameLoop
// installs, at rate Hz for n ticks against clusterNow and returns what each
// tick read. perTick, when set, runs inside tick i after its sample is taken,
// on the loop goroutine.
func runSlotTimedLoop(tb testing.TB, rate, n int, clusterNow func() int64, perTick func(i int)) []slotSample {
	tb.Helper()
	eng := newLoopTestEngine()
	eng.Config.TickRate = rate
	eng.SetClusterClock(clusterNow)
	r := ScheduledRate(rate)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	samples := make([]slotSample, 0, n)
	probe := updateFunc(func(float32) {
		now := clusterNow()
		k, err := r.SlotOf(0, now)
		if err != nil {
			panic(err)
		}
		start, err := r.SlotStart(0, k)
		if err != nil {
			panic(err)
		}
		samples = append(samples, slotSample{slot: k, phase: time.Duration(now - start), tid: threadID()})
		if perTick != nil {
			perTick(len(samples) - 1)
		}
		if len(samples) == n {
			cancel()
		}
	})
	gl := NewGameLoop(eng, []System{probe}, []string{"probe"}, Hooks{})
	done := make(chan struct{})
	go func() {
		gl.Run(ctx)
		close(done)
	}()

	// n slots plus generous slack for a loaded CI host.
	limit := time.Duration(n+1)*eng.TickPeriod()*2 + 5*time.Second
	select {
	case <-done:
	case <-time.After(limit):
		cancel()
		<-done
		tb.Fatalf("%d ticks at %d Hz did not finish in %v", n, rate, limit)
	}
	if f := gl.Fault(); f != nil {
		tb.Fatalf("loop faulted: %s", f)
	}
	if len(samples) != n {
		tb.Fatalf("loop ran %d ticks, want %d", len(samples), n)
	}
	return samples
}

// midSlotClock is the wall clock shifted so that its first reading falls in
// the middle of a slot of r. A loop that ticks at an arbitrary phase to the
// grid (the time.Ticker this unit replaced first reads it in its first tick)
// then keeps reading mid-slot; one that sleeps to the grid's boundaries
// reads just past them however the offset falls.
func midSlotClock(r slotclock.Rate) func() int64 {
	var offset int64
	anchored := false
	return func() int64 {
		now := time.Now().UnixNano()
		if !anchored {
			anchored = true
			k, _ := r.SlotOf(0, now)
			start, _ := r.SlotStart(0, k)
			next, _ := r.SlotStart(0, k+1)
			offset = start + (next-start)/2 - now
		}
		return now + offset
	}
}

// slotStats summarizes a run: ticks that read the same slot as the tick
// before, slots no tick read, and the phase percentiles.
type slotStats struct {
	repeats, skips uint64
	p50, p99, max  time.Duration
}

func summarizeSlots(samples []slotSample) slotStats {
	var s slotStats
	for i := 1; i < len(samples); i++ {
		prev, cur := samples[i-1].slot, samples[i].slot
		switch {
		case cur <= prev:
			s.repeats++
		case cur > prev+1:
			s.skips += cur - prev - 1
		}
	}
	phases := make([]time.Duration, len(samples))
	for i, smp := range samples {
		phases[i] = smp.phase
	}
	slices.Sort(phases)
	at := func(q float64) time.Duration {
		i := int(q*float64(len(phases))+0.999999) - 1
		return phases[min(max(i, 0), len(phases)-1)]
	}
	s.p50, s.p99, s.max = at(0.50), at(0.99), phases[len(phases)-1]
	return s
}

// TestGameLoopUsesSlotTimer is MOD-3.2's exit test. A production loop at
// 120 Hz, against a cluster clock whose grid sits at an arbitrary phase to
// the host's wall clock, must wake just after each slot boundary of the
// cluster clock (median phase under a quarter period), read every slot at
// most once, and run every tick on one locked OS thread.
//
// Under the time.Ticker it replaced, the loop ticked at the phase Run
// happened to start at: against this clock every tick read about half a
// period past the boundary.
func TestGameLoopUsesSlotTimer(t *testing.T) {
	const rate, n = 120, 96
	r := ScheduledRate(rate)
	samples := runSlotTimedLoop(t, rate, n, midSlotClock(r), nil)
	st := summarizeSlots(samples)
	period := newTickSchedule(rate).Period
	t.Logf("%d ticks at %d Hz: phase p50 %v, p99 %v, max %v; %d repeated slots, %d skipped",
		n, rate, st.p50, st.p99, st.max, st.repeats, st.skips)

	if st.p50 >= period/4 {
		t.Errorf("median tick phase is %v past the slot boundary, want under %v: the loop is not waking on the cluster clock's grid", st.p50, period/4)
	}
	if st.repeats != 0 {
		t.Errorf("%d ticks read the same cluster slot as the tick before; every tick must start in a slot of its own", st.repeats)
	}
	// A wake later than a whole period skips a slot. That takes a stall
	// (a loaded CI host, a hypervisor pause), so allow a few, never many.
	if st.skips > n/8 {
		t.Errorf("%d slots skipped in %d ticks; the timer is missing boundaries", st.skips, n)
	}
	if tid := samples[0].tid; tid >= 0 {
		for i, smp := range samples {
			if smp.tid != tid {
				t.Fatalf("tick %d ran on thread %d, tick 0 on %d: the loop goroutine is not locked to its OS thread", i, smp.tid, tid)
			}
		}
	}
}

// TestGameLoopSlotTimerOverrunRunsNextFreeSlot pins the overrun behaviour
// MOD-3.3 builds dilation on (ADR-0003 rule 6, endstate §4.5): a tick that
// runs past the next boundary is followed at once by a tick in the slot it
// overran into, late within that slot, and a tick that runs past two
// boundaries skips the slot it lost entirely; no slot is caught up, and the
// tick after either is back on the boundary. 20 Hz gives each assertion
// 25 ms of slack.
func TestGameLoopSlotTimerOverrunRunsNextFreeSlot(t *testing.T) {
	const rate, n = 20, 8
	r := ScheduledRate(rate)
	clock := func() int64 { return time.Now().UnixNano() }
	period := newTickSchedule(rate).Period
	// overrunTo busy-waits until the clock reaches half a period into the
	// slot `boundaries` past the current one.
	overrunTo := func(boundaries uint64) {
		k, _ := r.SlotOf(0, clock())
		until, _ := r.SlotStart(0, k+boundaries)
		until += int64(period / 2)
		for clock() < until {
			time.Sleep(time.Millisecond)
		}
	}
	samples := runSlotTimedLoop(t, rate, n, clock, func(i int) {
		switch i {
		case 1:
			overrunTo(1)
		case 4:
			overrunTo(2)
		}
	})
	for i, s := range samples {
		t.Logf("tick %d: slot %d, phase %v", i, s.slot, s.phase)
	}
	want := func(i int, slot uint64, late bool) {
		t.Helper()
		s := samples[i]
		if s.slot != slot {
			t.Errorf("tick %d ran in slot %d, want %d", i, s.slot, slot)
		}
		if late && s.phase < period/2 {
			t.Errorf("tick %d ran %v into its slot; it should have started at once, half a period in", i, s.phase)
		}
		if !late && s.phase >= period/2 {
			t.Errorf("tick %d ran %v into its slot; it should have waited for the boundary", i, s.phase)
		}
	}
	k1 := samples[1].slot
	want(2, k1+1, true)  // overran one boundary: runs at once in that slot
	want(3, k1+2, false) // and the next tick is back on the grid
	k4 := samples[4].slot
	want(5, k4+2, true) // overran two: slot k4+1 is never simulated
	want(6, k4+3, false)
}

// TestGameLoopSlotTimerStopsPromptly: cancelling a loop's context wakes the
// slot timer mid-sleep, so a cell stops at once rather than at its next
// boundary. At 1 Hz a sleep lasts up to a second.
func TestGameLoopSlotTimerStopsPromptly(t *testing.T) {
	eng := newLoopTestEngine()
	eng.Config.TickRate = 1
	gl := NewGameLoop(eng, nil, nil, Hooks{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		gl.Run(ctx)
		close(done)
	}()
	for !eng.HasLoopRunning() {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // into the timer's sleep
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("loop did not stop after cancellation")
	}
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Fatalf("loop took %v to stop; the timer slept on to its boundary", took)
	}
}

// BenchmarkGameLoopSlotTimer measures a production loop's wake phase on the
// slot grid of the real wall clock: how far past each boundary every tick
// read the clock, and how many slots were read twice (repeats) or not at all
// (skips). Pass a fixed -benchtime=Nx; each op is one tick period.
func BenchmarkGameLoopSlotTimer(b *testing.B) {
	for _, rate := range []int{60, 120} {
		b.Run(fmt.Sprintf("%dHz", rate), func(b *testing.B) {
			samples := runSlotTimedLoop(b, rate, b.N, func() int64 { return time.Now().UnixNano() }, nil)
			st := summarizeSlots(samples)
			b.ReportMetric(float64(st.p50)/1e3, "p50-us")
			b.ReportMetric(float64(st.p99)/1e3, "p99-us")
			b.ReportMetric(float64(st.max)/1e3, "max-us")
			b.ReportMetric(float64(st.repeats), "repeats")
			b.ReportMetric(float64(st.skips), "skipped")
		})
	}
}
