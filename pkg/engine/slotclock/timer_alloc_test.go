//go:build !race

package slotclock

import "testing"

// TestTimerSleepUntilAllocatesNothing: the cell loop sleeps once per tick, so
// the sleep must cost the steady state no allocation. A deadline just passed
// still makes the clock_nanosleep call on Linux, which returns at once.
func TestTimerSleepUntilAllocatesNothing(t *testing.T) {
	tm := NewTimer()
	defer tm.Close()
	if n := testing.AllocsPerRun(1000, func() {
		if err := tm.SleepUntil(Now() - 1); err != nil {
			t.Fatal(err)
		}
		_ = Now()
	}); n != 0 {
		t.Fatalf("SleepUntil allocates %.1f objects per call, want 0", n)
	}
}
