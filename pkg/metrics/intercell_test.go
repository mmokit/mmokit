package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// TestInterCellScrape pins the retained-send families: depth and the retained
// counter move together, a release lowers only the depth, every drop reason has
// a series (zeros included), and a process with no cell loops emits none.
func TestInterCellScrape(t *testing.T) {
	var m InterCellMetrics
	m.RecordRetained()
	m.RecordRetained()
	m.RecordRetained()
	m.RecordReleased(1)
	m.RecordDropped(RetainedDropOverflow, 2)

	scrape := func(p ProcessSnapshot) string {
		rec := httptest.NewRecorder()
		Handler(
			func() map[string]LoadSnapshot { return nil },
			func() ProcessSnapshot { return p },
		)(rec, httptest.NewRequest("GET", "/metrics", nil))
		return rec.Body.String()
	}

	snap := m.Snapshot()
	body := scrape(ProcessSnapshot{InterCell: &snap})
	for _, want := range []string{
		"# TYPE mmokit_intercell_retained_messages gauge",
		"mmokit_intercell_retained_messages 2",
		"mmokit_intercell_retained_total 3",
		`mmokit_intercell_retained_dropped_total{reason="overflow"} 2`,
		`mmokit_intercell_retained_dropped_total{reason="dest_stopped"} 0`,
		`mmokit_intercell_retained_dropped_total{reason="dest_renamed"} 0`,
		`mmokit_intercell_retained_dropped_total{reason="abandoned"} 0`,
		`mmokit_intercell_retained_dropped_total{reason="sender_stopped"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape missing %q:\n%s", want, body)
		}
	}

	if body := scrape(ProcessSnapshot{}); strings.Contains(body, "mmokit_intercell_") {
		t.Errorf("a process without cell loops emitted inter-cell series:\n%s", body)
	}
}
