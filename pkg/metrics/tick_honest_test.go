package metrics

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestTickMetrics_MedianAndStartIntervalRate pins MOD-0.31 (archived CE-008's
// effective-rate residual, first half): the series labelled quantile="0.5"
// carried the mean, and tick_rate_hz was derived from how long ticks took to
// run, so an idle 20 Hz cell reported hundreds of Hz.
func TestTickMetrics_MedianAndStartIntervalRate(t *testing.T) {
	stats := func() TickStats {
		return TickStats{Total: TimingStats{
			Avg: 2800 * time.Microsecond, // skewed by one slow tick
			P50: 1 * time.Millisecond,
			P95: 10 * time.Millisecond,
			P99: 10 * time.Millisecond,
		}}
	}
	nm := NewCellMetrics("cell_0_0", 50*time.Millisecond, stats, nil)

	// Twenty ticks that start every 50 ms (20 Hz) and each take 5 ms of work.
	start := time.Unix(1_000_000, 0)
	for i := range 20 {
		nm.RecordTick(start.Add(time.Duration(i)*50*time.Millisecond), 5*time.Millisecond, 0, 0, 0, 0)
	}

	snap := nm.Snapshot()
	if hz := snap.Tick.EffectiveHz; hz < 19.9 || hz > 20.1 {
		t.Errorf("EffectiveHz = %.2f, want 20 (ticks start every 50 ms; 5 ms of work each)", hz)
	}

	rec := httptest.NewRecorder()
	Handler(func() map[string]LoadSnapshot { return map[string]LoadSnapshot{"cell_0_0": snap} }, nil)(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `mmokit_tick_duration_seconds{node="cell_0_0",quantile="0.5"} 0.001`) {
		t.Errorf("quantile=\"0.5\" is not the median (1 ms):\n%s", grepLines(body, "mmokit_tick_duration_seconds"))
	}
}

// TestNoConnectionLabels: per-connection label values make metric cardinality
// unbounded (plan §3 traps). No series the handler emits may carry a label
// keyed on a connection, player or session. The per-system families (MOD-0.6)
// are registered with allocation sampling on, and the Go runtime's families
// (MOD-0.29) are read, so every family is in the scrape.
func TestNoConnectionLabels(t *testing.T) {
	nm := NewCellMetrics("cell_0_0", 50*time.Millisecond, func() TickStats { return TickStats{} },
		func() (uint64, uint64, int) { return 10, 20, 3 })
	nm.RecordTick(time.Unix(1, 0), time.Millisecond, 1, 1, 1, 1)
	nm.SetSystems([]string{"Movement", "Combat"}, true)
	nm.RecordSystemTicks([]time.Duration{time.Millisecond, time.Millisecond}, []uint64{1, 2})
	nm.SetNetIDUsage(1, 10)
	rt := ReadRuntime()
	rec := httptest.NewRecorder()
	Handler(func() map[string]LoadSnapshot { return map[string]LoadSnapshot{"cell_0_0": nm.Snapshot()} },
		func() ProcessSnapshot { return ProcessSnapshot{Runtime: &rt} })(rec, httptest.NewRequest("GET", "/metrics", nil))

	body := rec.Body.String()
	for _, fam := range []string{"mmokit_system_tick_seconds_bucket{", "mmokit_system_allocs_total{", "mmokit_go_gc_pause_seconds_bucket{"} {
		if !strings.Contains(body, fam) {
			t.Fatalf("scrape has no %s series; the label check would not cover it", fam)
		}
	}

	labelKey := regexp.MustCompile(`[{,]([a-zA-Z_][a-zA-Z0-9_]*)=`)
	forbidden := regexp.MustCompile(`(?i)conn|player|session|user|addr|ip$`)
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		for _, m := range labelKey.FindAllStringSubmatch(line, -1) {
			if forbidden.MatchString(m[1]) {
				t.Errorf("series carries a per-connection label %q: %s", m[1], line)
			}
		}
	}
}

func grepLines(body, sub string) string {
	var out []string
	for _, l := range strings.Split(body, "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
