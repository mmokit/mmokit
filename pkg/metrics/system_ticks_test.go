package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// scrapeCell renders /metrics for one cell's collector.
func scrapeCell(t *testing.T, id string, nm *CellMetrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler(func() map[string]LoadSnapshot { return map[string]LoadSnapshot{id: nm.Snapshot()} }, nil)(
		rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

// TestSystemTickMetricsExported is MOD-0.6's exit test: per-system tick time is
// exported as the histogram mmokit_system_tick_seconds{node,system}, one
// labelled series per registered system, with Prometheus bucket, sum and count
// lines that agree with each other.
func TestSystemTickMetricsExported(t *testing.T) {
	nm := NewCellMetrics("cell_0_0", 50*time.Millisecond, nil, nil)
	nm.SetSystems([]string{"Movement", "Combat"}, false)
	// Movement: 40µs and 3ms. Combat: 200ms (past the last bound) twice.
	nm.RecordSystemTicks([]time.Duration{40 * time.Microsecond, 200 * time.Millisecond}, nil)
	nm.RecordSystemTicks([]time.Duration{3 * time.Millisecond, 200 * time.Millisecond}, nil)

	body := scrapeCell(t, "cell_0_0", nm)
	for _, want := range []string{
		"# TYPE mmokit_system_tick_seconds histogram",
		`mmokit_system_tick_seconds_bucket{node="cell_0_0",system="Movement",le="5e-05"} 1`,
		`mmokit_system_tick_seconds_bucket{node="cell_0_0",system="Movement",le="0.0025"} 1`,
		`mmokit_system_tick_seconds_bucket{node="cell_0_0",system="Movement",le="0.005"} 2`,
		`mmokit_system_tick_seconds_bucket{node="cell_0_0",system="Movement",le="+Inf"} 2`,
		`mmokit_system_tick_seconds_sum{node="cell_0_0",system="Movement"} 0.00304`,
		`mmokit_system_tick_seconds_count{node="cell_0_0",system="Movement"} 2`,
		`mmokit_system_tick_seconds_bucket{node="cell_0_0",system="Combat",le="0.1"} 0`,
		`mmokit_system_tick_seconds_bucket{node="cell_0_0",system="Combat",le="+Inf"} 2`,
		`mmokit_system_tick_seconds_sum{node="cell_0_0",system="Combat"} 0.4`,
		`mmokit_system_tick_seconds_count{node="cell_0_0",system="Combat"} 2`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape missing %q:\n%s", want, grepLines(body, "mmokit_system_"))
		}
	}

	// Exactly two series: one bucket line per bound plus +Inf, and one sum
	// and one count line, for each of the two systems.
	wantBuckets := 2 * (len(systemTickBounds) + 1)
	if got := strings.Count(body, "mmokit_system_tick_seconds_bucket{"); got != wantBuckets {
		t.Errorf("%d bucket lines, want %d (two systems)", got, wantBuckets)
	}
	for _, fam := range []string{"_sum{", "_count{"} {
		if got := strings.Count(body, "mmokit_system_tick_seconds"+fam); got != 2 {
			t.Errorf("%d %s lines, want 2 (two systems)", got, fam)
		}
	}
	// Every series is keyed on node and system only (plus le on buckets).
	for _, line := range strings.Split(grepLines(body, "mmokit_system_tick_seconds"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, `{node="cell_0_0",system="`) {
			t.Errorf("series not keyed {node,system}: %s", line)
		}
	}
	// Allocation sampling is off: no allocation series.
	if strings.Contains(body, "mmokit_system_allocs_total") {
		t.Errorf("allocation series exported with sampling off:\n%s", grepLines(body, "mmokit_system_allocs_total"))
	}
}

// TestSystemAllocMetricsOptIn: mmokit_system_allocs_total exists only when the
// loop registered its systems with allocation sampling on, and then carries
// the summed per-system samples.
func TestSystemAllocMetricsOptIn(t *testing.T) {
	nm := NewCellMetrics("cell_0_0", 50*time.Millisecond, nil, nil)
	nm.SetSystems([]string{"Movement", "Combat"}, true)
	nm.RecordSystemTicks([]time.Duration{time.Millisecond, time.Millisecond}, []uint64{0, 7})
	nm.RecordSystemTicks([]time.Duration{time.Millisecond, time.Millisecond}, []uint64{0, 5})

	body := scrapeCell(t, "cell_0_0", nm)
	for _, want := range []string{
		"# TYPE mmokit_system_allocs_total counter",
		`mmokit_system_allocs_total{node="cell_0_0",system="Movement"} 0`,
		`mmokit_system_allocs_total{node="cell_0_0",system="Combat"} 12`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape missing %q:\n%s", want, grepLines(body, "mmokit_system_"))
		}
	}

	// Turning sampling off (a loop re-registering) removes the family.
	nm.SetSystems([]string{"Movement", "Combat"}, false)
	if body := scrapeCell(t, "cell_0_0", nm); strings.Contains(body, "mmokit_system_allocs_total") {
		t.Errorf("allocation series exported after sampling was turned off")
	}
}

// TestSystemTickMetrics_ReRegisterKeepsCounts: a live system add or remove
// re-registers the loop's names. Series for systems that remain must keep
// counting (Prometheus counters and histograms never go backwards), a removed
// system's series must go, and two systems registered under one name share a
// series rather than emitting a duplicate.
func TestSystemTickMetrics_ReRegisterKeepsCounts(t *testing.T) {
	nm := NewCellMetrics("cell_0_0", 50*time.Millisecond, nil, nil)
	nm.SetSystems([]string{"Movement", "Combat"}, false)
	nm.RecordSystemTicks([]time.Duration{time.Millisecond, time.Millisecond}, nil)

	// Combat removed, Loot added, and a second "Movement".
	nm.SetSystems([]string{"Movement", "Loot", "Movement"}, false)
	nm.RecordSystemTicks([]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}, nil)

	body := scrapeCell(t, "cell_0_0", nm)
	for _, want := range []string{
		`mmokit_system_tick_seconds_count{node="cell_0_0",system="Movement"} 3`,
		`mmokit_system_tick_seconds_count{node="cell_0_0",system="Loot"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape missing %q:\n%s", want, grepLines(body, "_count"))
		}
	}
	if strings.Contains(body, `system="Combat"`) {
		t.Errorf("removed system still exported:\n%s", grepLines(body, "Combat"))
	}
	if got := strings.Count(body, `mmokit_system_tick_seconds_count{node="cell_0_0",system="Movement"}`); got != 1 {
		t.Errorf("Movement exported %d times, want once", got)
	}
}

// TestSystemTickMetrics_NilAndUnregistered: recording before registration, or
// on a nil collector, is a no-op rather than a panic — the loop records every
// tick, and a cell without metrics wired is legal.
func TestSystemTickMetrics_NilAndUnregistered(t *testing.T) {
	var nilNM *CellMetrics
	nilNM.SetSystems([]string{"A"}, true)
	nilNM.RecordSystemTicks([]time.Duration{time.Millisecond}, []uint64{1})

	nm := NewCellMetrics("cell_0_0", 50*time.Millisecond, nil, nil)
	nm.RecordSystemTicks([]time.Duration{time.Millisecond}, nil)
	if s := nm.Snapshot().Systems; len(s) != 0 {
		t.Errorf("unregistered collector exported %d system series", len(s))
	}
}
