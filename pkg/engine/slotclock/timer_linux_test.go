package slotclock

import (
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestTimerSleepUntilRetriesEINTR interrupts the sleeping thread with signals.
// clock_nanosleep is never restarted after a signal handler runs (signal(7)),
// so each signal returns EINTR; SleepUntil must sleep again to the same
// absolute deadline rather than return early or report an error. SIGURG is the
// Go runtime's preemption signal, which it handles silently.
func TestTimerSleepUntilRetriesEINTR(t *testing.T) {
	tm := NewTimer()
	defer tm.Close()
	pid, tid := unix.Getpid(), unix.Gettid() // the thread NewTimer locked

	deadline := Now() + int64(100*time.Millisecond)
	done := make(chan struct{})
	stopped := make(chan struct{})
	var sent atomic.Int64
	go func() {
		defer close(stopped)
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if unix.Tgkill(pid, tid, unix.SIGURG) == nil {
					sent.Add(1)
				}
			}
		}
	}()

	err := tm.SleepUntil(deadline)
	woke := Now()
	close(done)
	<-stopped

	if err != nil {
		t.Fatalf("SleepUntil under signals: %v", err)
	}
	if woke < deadline {
		t.Fatalf("SleepUntil returned %d ns before its deadline after %d signals", deadline-woke, sent.Load())
	}
	if sent.Load() < 5 {
		t.Fatalf("only %d signals reached the sleeping thread; the test needs several to mean anything", sent.Load())
	}
}
