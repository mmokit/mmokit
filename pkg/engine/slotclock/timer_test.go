package slotclock

import (
	"testing"
	"time"
)

func TestNowIsMonotonic(t *testing.T) {
	prev := Now()
	for range 1000 {
		now := Now()
		if now < prev {
			t.Fatalf("Now went backwards: %d after %d", now, prev)
		}
		prev = now
	}
	start := Now()
	time.Sleep(5 * time.Millisecond)
	if elapsed := Now() - start; elapsed < int64(5*time.Millisecond) {
		t.Fatalf("Now advanced %d ns across a 5 ms sleep", elapsed)
	}
}

// TestTimerSleepUntilNeverEarly checks the one property the loop relies on:
// SleepUntil returns at or after its absolute deadline, and at once for a
// deadline already passed.
func TestTimerSleepUntilNeverEarly(t *testing.T) {
	tm := NewTimer()
	defer tm.Close()

	r := Rate{Num: 120, Den: 1}
	epoch := Now()
	k, err := r.SlotOf(epoch, Now())
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		k++
		deadline, err := r.SlotStart(epoch, k)
		if err != nil {
			t.Fatal(err)
		}
		if err := tm.SleepUntil(deadline); err != nil {
			t.Fatalf("SleepUntil(%d): %v", deadline, err)
		}
		if now := Now(); now < deadline {
			t.Fatalf("SleepUntil(%d) returned %d ns early", deadline, deadline-now)
		}
	}

	for _, past := range []int64{Now() - int64(time.Second), 0, -1} {
		start := Now()
		if err := tm.SleepUntil(past); err != nil {
			t.Fatalf("SleepUntil(past %d): %v", past, err)
		}
		if took := Now() - start; took > int64(50*time.Millisecond) {
			t.Fatalf("SleepUntil(past %d) blocked for %d ns", past, took)
		}
	}
}
