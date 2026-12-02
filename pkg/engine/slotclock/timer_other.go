//go:build !linux

package slotclock

import (
	"sync"
	"time"
)

// Mechanism names how Timer sleeps on this platform, for logs and benchmark
// labels.
const Mechanism = "fallback"

// base anchors Now; time.Since reads Go's monotonic clock, so Now never steps
// with wall-clock adjustments.
var base = time.Now()

// Now returns a process-local monotonic clock in nanoseconds: the clock Timer
// sleeps on. Its origin is unspecified (here, package initialization); only
// differences and deadlines derived from Now are meaningful.
func Now() int64 {
	return int64(time.Since(base))
}

// Timer sleeps its goroutine to absolute deadlines on the [Now] clock. This is
// the portable fallback: clock_nanosleep with TIMER_ABSTIME is Linux-only, so
// it sleeps with time.Sleep, which wakes about 0.6 ms late at p50
// (docs/programs/modernization/evidence.md §5.3). It does not lock the OS
// thread: the runtime timer wakes the goroutine on whichever thread is free,
// and a locked thread would only add a hand-off. Production targets Linux.
type Timer struct {
	t    *time.Timer
	wake chan struct{} // closed by Interrupt
	once sync.Once
}

// NewTimer returns a Timer. The fallback holds no thread, so it may be used
// from any goroutine; the Linux Timer may not.
func NewTimer() *Timer {
	t := time.NewTimer(time.Hour)
	t.Stop()
	return &Timer{t: t, wake: make(chan struct{})}
}

// Close releases the Timer. The fallback holds no thread.
func (t *Timer) Close() { t.t.Stop() }

// Interrupt wakes a SleepUntil in progress and makes every later one return
// ErrInterrupted at once; it is permanent, for shutdown. Safe from any
// goroutine.
func (t *Timer) Interrupt() { t.once.Do(func() { close(t.wake) }) }

// SleepUntil blocks until Now() ≥ deadline, or returns ErrInterrupted once
// Interrupt has been called. A runtime timer fires no earlier than its
// duration; the loop re-checks in case it ever wakes early. A deadline already
// passed returns at once.
func (t *Timer) SleepUntil(deadline int64) error {
	for {
		select {
		case <-t.wake:
			return ErrInterrupted
		default:
		}
		d := deadline - Now()
		if d <= 0 {
			return nil
		}
		t.t.Reset(time.Duration(d))
		select {
		case <-t.wake:
			t.t.Stop()
			return ErrInterrupted
		case <-t.t.C:
		}
	}
}
