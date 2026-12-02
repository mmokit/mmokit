package slotclock

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// Mechanism names how Timer sleeps on this platform, for logs and benchmark
// labels.
const Mechanism = "nanosleep"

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
// thread. Interrupt is the one method safe from any goroutine.
type Timer struct {
	pid, tid    int // the thread NewTimer locked, for Interrupt's tgkill
	interrupted atomic.Bool
	closed      atomic.Bool
}

// NewTimer locks the calling goroutine to its OS thread and returns a Timer
// for that goroutine. Call Close on the same goroutine to unlock it; a
// goroutine that exits while locked takes its thread with it.
func NewTimer() *Timer {
	runtime.LockOSThread()
	return &Timer{pid: unix.Getpid(), tid: unix.Gettid()}
}

// Close unlocks the goroutine's OS thread. It is idempotent.
func (t *Timer) Close() {
	if t.closed.Swap(true) {
		return
	}
	runtime.UnlockOSThread()
}

// Interrupt wakes a SleepUntil in progress and makes every later one return
// ErrInterrupted at once; it is permanent, for shutdown. Safe from any
// goroutine. It signals the locked thread with SIGURG, the Go runtime's own
// preemption signal, which every Go thread already takes and the runtime
// ignores when it did not ask for a preemption; the signal makes
// clock_nanosleep return EINTR, and SleepUntil then sees the flag. A signal
// that lands in the instant between SleepUntil's flag check and its entry
// into clock_nanosleep is lost, and that sleep runs to its deadline: the
// worst case is one sleep, never a hang.
func (t *Timer) Interrupt() {
	t.interrupted.Store(true)
	if t.closed.Load() {
		return // the thread is no longer this Timer's; nothing sleeps on it
	}
	// A failure means the thread is gone, so nothing is sleeping on it.
	_ = unix.Tgkill(t.pid, t.tid, unix.SIGURG)
}

// SleepUntil blocks until Now() ≥ deadline, or returns ErrInterrupted once
// Interrupt has been called. A signal handler interrupts clock_nanosleep with
// EINTR (it is never restarted, signal(7)), and the Go runtime signals
// threads routinely, so SleepUntil sleeps again to the same absolute deadline
// unless the Timer was interrupted; because the deadline is absolute, a retry
// never extends the sleep. A deadline already passed returns at once.
func (t *Timer) SleepUntil(deadline int64) error {
	if t.interrupted.Load() {
		return ErrInterrupted
	}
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
		if t.interrupted.Load() {
			return ErrInterrupted
		}
	}
}
