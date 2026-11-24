package slotclock

import (
	"errors"
	"fmt"
	"runtime"

	"golang.org/x/sys/unix"
)

// mechanism names how Timer sleeps on this platform, for benchmark labels.
const mechanism = "nanosleep"

// Now returns CLOCK_MONOTONIC in nanoseconds: the clock Timer sleeps on, so a
// deadline derived from Now and the lateness measured against it share one
// time base. The origin is unspecified (on Linux, boot); only differences and
// deadlines derived from Now are meaningful. Go's time.Now reads the same
// clock but never exposes the absolute value, which TIMER_ABSTIME needs.
func Now() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		// CLOCK_MONOTONIC always exists and ts is valid memory, so this
		// cannot fail; a clock that does is not one to schedule against.
		panic(fmt.Sprintf("slotclock: clock_gettime(CLOCK_MONOTONIC): %v", err))
	}
	return ts.Nano()
}

// Timer sleeps its goroutine to absolute deadlines on the [Now] clock. On
// Linux it holds the goroutine on one OS thread (runtime.LockOSThread) and
// sleeps with clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME), which wakes
// about 0.15 ms late at p50 against about 0.6 ms for time.Sleep
// (docs/programs/modernization/evidence.md §5.3).
//
// The lock is per goroutine, so NewTimer, every SleepUntil and Close must run
// on the one goroutine that owns the loop. Go cannot check that cheaply; a
// Timer used from another goroutine still sleeps correctly but on an unlocked
// thread.
type Timer struct {
	closed bool
}

// NewTimer locks the calling goroutine to its OS thread and returns a Timer
// for that goroutine. Call Close on the same goroutine to unlock it; a
// goroutine that exits while locked takes its thread with it.
func NewTimer() *Timer {
	runtime.LockOSThread()
	return &Timer{}
}

// Close unlocks the goroutine's OS thread. It is idempotent.
func (t *Timer) Close() {
	if t.closed {
		return
	}
	t.closed = true
	runtime.UnlockOSThread()
}

// SleepUntil blocks until Now() ≥ deadline. A signal handler interrupts
// clock_nanosleep with EINTR (it is never restarted, signal(7)), and the Go
// runtime signals threads routinely, so SleepUntil sleeps again to the same
// absolute deadline; because the deadline is absolute, a retry never extends
// the sleep. A deadline already passed returns at once.
func (t *Timer) SleepUntil(deadline int64) error {
	if deadline <= 0 {
		// CLOCK_MONOTONIC is positive once the system is up, so this deadline
		// has passed; the kernel would reject a negative tv_sec with EINVAL.
		return nil
	}
	ts := unix.NsecToTimespec(deadline)
	for {
		err := unix.ClockNanosleep(unix.CLOCK_MONOTONIC, unix.TIMER_ABSTIME, &ts, nil)
		if err == nil {
			return nil
		}
		if !errors.Is(err, unix.EINTR) {
			return fmt.Errorf("slotclock: clock_nanosleep to %d: %w", deadline, err)
		}
	}
}
