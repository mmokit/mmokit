//go:build !linux

package slotclock

import "time"

// mechanism names how Timer sleeps on this platform, for benchmark labels.
const mechanism = "fallback"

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
type Timer struct{}

// NewTimer returns a Timer. The fallback holds no thread, so it may be used
// from any goroutine; the Linux Timer may not.
func NewTimer() *Timer {
	return &Timer{}
}

// Close releases the Timer. The fallback holds nothing.
func (*Timer) Close() {}

// SleepUntil blocks until Now() ≥ deadline. time.Sleep sleeps at least its
// duration; the loop re-checks in case it ever wakes early. A deadline already
// passed returns at once. It never fails.
func (*Timer) SleepUntil(deadline int64) error {
	for {
		d := deadline - Now()
		if d <= 0 {
			return nil
		}
		time.Sleep(time.Duration(d))
	}
}
