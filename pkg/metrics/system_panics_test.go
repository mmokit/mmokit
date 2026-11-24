package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSystemPanicsScrape pins the mmokit_system_panics_total family: every
// registered system has a series from registration on, zeros included, and a
// recorded panic moves only its own system's series.
func TestSystemPanicsScrape(t *testing.T) {
	var m SystemPanicMetrics
	m.Register("Movement", "Combat")
	m.RecordPanic("Combat")

	rec := httptest.NewRecorder()
	Handler(
		func() map[string]LoadSnapshot { return nil },
		func() ProcessSnapshot { return ProcessSnapshot{SystemPanics: m.Snapshot()} },
	)(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()

	for _, want := range []string{
		"# TYPE mmokit_system_panics_total counter",
		`mmokit_system_panics_total{system="Combat"} 1`,
		`mmokit_system_panics_total{system="Movement"} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("scrape missing %q:\n%s", want, body)
		}
	}
}

// TestSystemPanicsNilSafe covers the recover-barrier contract: recording on a
// nil tally must not panic.
func TestSystemPanicsNilSafe(t *testing.T) {
	var m *SystemPanicMetrics
	m.Register("A")
	m.RecordPanic("A")
	if m.Count("A") != 0 || m.Snapshot() != nil {
		t.Fatal("nil SystemPanicMetrics reported data")
	}
}
