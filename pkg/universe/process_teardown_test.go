package universe

import (
	"bytes"
	"runtime"
	"testing"
	"time"
)

// processTeardownFrames are the background goroutines a Process starts that
// its Shutdown must stop: the cmdsys Dispatcher's pending-request janitor
// (one per Process) and the MeshControl log forwarder (one per host-role
// Process). Before 2026-12-01 both outlived Shutdown.
var processTeardownFrames = []string{
	"cmdsys.(*Dispatcher).janitor",
	"universe.(*meshLogForwarder).Run",
}

// countGoroutinesIn returns, per frame, how many live goroutines have that
// frame on their stack.
func countGoroutinesIn(frames []string) map[string]int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	counts := make(map[string]int, len(frames))
	for _, g := range bytes.Split(buf, []byte("\n\n")) {
		for _, f := range frames {
			if bytes.Contains(g, []byte(f)) {
				counts[f]++
			}
		}
	}
	return counts
}

// TestProcessShutdownStopsBackgroundGoroutines builds a colocated and a
// distributed fixture, lets their cleanups run Shutdown, and requires every
// janitor and log forwarder they started to have exited. It compares against
// a count taken before the fixtures, because earlier tests in the package
// build Processes they never shut down; universe tests that run here are
// sequential, so nothing else starts one meanwhile.
func TestProcessShutdownStopsBackgroundGoroutines(t *testing.T) {
	before := countGoroutinesIn(processTeardownFrames)

	t.Run("colocated", func(t *testing.T) {
		newColocatedFixture(t, FixtureConfig{})
	})
	t.Run("distributed", func(t *testing.T) {
		newDistributedFixture(t, FixtureConfig{})
	})

	// Shutdown signals the goroutines; give them a moment to unwind.
	deadline := time.Now().Add(2 * time.Second)
	var after map[string]int
	for {
		after = countGoroutinesIn(processTeardownFrames)
		leaked := false
		for _, f := range processTeardownFrames {
			if after[f] > before[f] {
				leaked = true
			}
		}
		if !leaked || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, f := range processTeardownFrames {
		if after[f] > before[f] {
			t.Errorf("%s: %d goroutine(s) outlived Shutdown (before %d, after %d)",
				f, after[f]-before[f], before[f], after[f])
		}
	}
}
