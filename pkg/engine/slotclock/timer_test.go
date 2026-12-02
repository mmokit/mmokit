package slotclock

import (
	"errors"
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

// TestTimerInterruptWakesSleep checks the shutdown path the cell loop relies
// on: Interrupt, from another goroutine, ends a long SleepUntil early with
// ErrInterrupted, and every later SleepUntil returns it at once.
func TestTimerInterruptWakesSleep(t *testing.T) {
	tm := NewTimer()
	defer tm.Close()

	const sleep = 10 * time.Second
	go func() {
		time.Sleep(20 * time.Millisecond)
		tm.Interrupt()
	}()
	start := Now()
	err := tm.SleepUntil(start + int64(sleep))
	took := time.Duration(Now() - start)
	if !errors.Is(err, ErrInterrupted) {
		t.Fatalf("SleepUntil after Interrupt = %v, want ErrInterrupted", err)
	}
	// The interrupt lands about 20 ms in. The bound is far below the 10 s
	// deadline, but loose enough for a loaded CI host.
	if took > 2*time.Second {
		t.Fatalf("Interrupt woke a %v sleep only after %v", sleep, took)
	}

	start = Now()
	if err := tm.SleepUntil(start + int64(sleep)); !errors.Is(err, ErrInterrupted) {
		t.Fatalf("SleepUntil after Interrupt = %v, want ErrInterrupted at once", err)
	}
	if took := time.Duration(Now() - start); took > 100*time.Millisecond {
		t.Fatalf("an interrupted Timer slept %v", took)
	}
}
