package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/metrics"
)

// matching returns the captured lines that contain sub.
func (c *captureHook) matching(sub string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, l := range c.lines {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return out
}

// TestNetIDRangeExhaustionAlarms pins archived CE-011's NetID half: the
// coordinator grants each cell a range, but the engine kept only its base, so
// a busy cell walked silently into its neighbour's range. The engine now knows
// the range size, warns once at half, errors once when an ID leaves the range,
// and reports the used fraction as a metric.
func TestNetIDRangeExhaustionAlarms(t *testing.T) {
	eng, hook := newRateTestEngine(20)
	eng.Metrics = metrics.NewCellMetrics("cell_0_0", 50*time.Millisecond, nil, nil)

	const base, size = 1000, 10
	eng.SetNetIDRange(base, size)

	for i := uint32(1); i <= 4; i++ {
		if got := eng.NextNetID(); got != base+i {
			t.Fatalf("NextNetID #%d = %d, want %d", i, got, base+i)
		}
	}
	if w := hook.matching("NetID range"); len(w) != 0 {
		t.Fatalf("alarm before half the range was used: %q", w)
	}

	eng.NextNetID() // 5 of 10: half
	eng.NextNetID()
	if w := hook.matching("half"); len(w) != 1 {
		t.Fatalf("half-range warnings = %d (%q), want exactly 1", len(w), w)
	}
	if got := eng.Metrics.Snapshot().NetID.UsedRatio(); got != 0.6 {
		t.Errorf("used ratio after 6 of 10 = %v, want 0.6", got)
	}

	for range 3 {
		eng.NextNetID() // 7, 8, 9: still inside [base+1, base+size)
	}
	if e := hook.matching("exhausted"); len(e) != 0 {
		t.Fatalf("exhaustion error while IDs are still inside the range: %q", e)
	}
	if got := eng.NextNetID(); got != base+size {
		t.Fatalf("10th NextNetID = %d, want %d (the neighbour's base)", got, base+size)
	}
	eng.NextNetID()
	if e := hook.matching("exhausted"); len(e) != 1 {
		t.Fatalf("exhaustion errors = %d (%q), want exactly 1 once an ID reaches the next range", len(e), e)
	}
}

// TestNetIDRangeUnboundedHasNoAlarm: an engine built outside the universe
// layer (tests, benchmarks) has no granted range and must stay silent.
func TestNetIDRangeUnboundedHasNoAlarm(t *testing.T) {
	eng, hook := newRateTestEngine(20)
	for range 100 {
		eng.NextNetID()
	}
	if w := hook.matching("NetID range"); len(w) != 0 {
		t.Fatalf("alarm on an engine with no range: %q", w)
	}
}
