package mmotest

import (
	"fmt"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/engine"
)

// Driven clusters. A test that sets Config.TickDriver on every Process of its
// cluster owns time: cell loops tick, and the cluster clock advances, only
// when the test steps the driver, so it can say "60 ticks of wandering"
// instead of sleeping for three seconds and hoping the machine kept up. The
// control plane (registration, MeshControl, MeshData between processes,
// orchestrator deadlines) still runs on real time, which is why the waits
// here step at most once per pace and are bounded by wall time, never by a
// tick count. A driver stepping as fast as the loops finish would outrun
// them: it can spend any tick budget before a goroutine that queues a loop
// job is even scheduled, and it shrinks tick-denominated deadlines (the
// two-tick handoff lead, the replica TTL) to nothing in real time. Pace the
// steps so those deadlines keep a real-time floor that covers a delivery
// between processes, and assert exact tick counts only across Advance.
//
// Between two steps every driven loop is idle, so a test may read a cell's
// ECS world directly from the goroutine that steps instead of queuing a loop
// job.

// TickDriver steps every cell loop of the processes it is set on (as
// Config.TickDriver) in lockstep, and is the wall clock they read.
type TickDriver = engine.TickDriver

// NewTickDriver returns a driver for processes that run at tickRate. Its
// clock starts at the current wall time truncated to a whole second, a slot
// boundary at every integer rate, so each step lands on the cluster's slot
// grid and code that still compares a cluster-clock reading with time.Now
// sees a sane value.
func NewTickDriver(tickRate int) *TickDriver {
	return engine.NewTickDriver(tickRate, time.Now().Truncate(time.Second))
}

// DriveUntilDone runs fn on its own goroutine and steps d, at most once per
// pace, until fn returns, failing the test when fn is still running after
// timeout of wall time. It returns the steps taken. fn must not call
// t.FailNow; capture its error and check it after.
func DriveUntilDone(t testing.TB, d *TickDriver, pace, timeout time.Duration, fn func()) int {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	n, err := DriveUntil(d, pace, timeout, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
	if err == nil {
		return n
	}
	// Keep stepping at the real tick rate so fn can run into its own
	// timeouts and return before teardown shuts its processes down.
	stop := FreeRun(d)
	defer stop()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
	t.Fatalf("DriveUntilDone: %v", err)
	return n
}

// Advance takes n steps of d, at most one per pace.
func Advance(t testing.TB, d *TickDriver, n int, pace time.Duration) {
	t.Helper()
	tick := time.NewTicker(pace)
	defer tick.Stop()
	for range n {
		<-tick.C
		if err := d.Step(); err != nil {
			t.Fatalf("Advance: %v", err)
		}
	}
}

// DriveUntil steps d at most once per pace until cond holds, and returns the
// steps taken. It fails when cond is still false after timeout of wall time,
// or when a step fails. cond runs between steps, on the caller's goroutine,
// while every driven loop is idle.
func DriveUntil(d *TickDriver, pace, timeout time.Duration, cond func() bool) (int, error) {
	tick := time.NewTicker(pace)
	defer tick.Stop()
	deadline := time.Now().Add(timeout)
	for n := 0; ; n++ {
		if cond() {
			return n, nil
		}
		if time.Now().After(deadline) {
			return n, fmt.Errorf("condition still false after %v (%d steps)", timeout, n)
		}
		<-tick.C
		if err := d.Step(); err != nil {
			return n, err
		}
	}
}

// FreeRun steps d at its real tick period on a goroutine of its own until the
// returned stop is called; stop waits for the stepping to end. Use it around a
// teardown: a host's graceful shutdown migrates its cells, which under a
// driver happens only while something steps.
func FreeRun(d *TickDriver) (stop func()) {
	quit := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(d.Period())
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
				if d.Step() != nil {
					return
				}
			}
		}
	}()
	return func() {
		close(quit)
		<-done
	}
}
