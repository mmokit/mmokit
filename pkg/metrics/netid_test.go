package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestHandler_EmitsNetIDRangeUsedRatio: the NetID range alarm is visible to
// Prometheus for every cell with a granted range, and absent for one without.
func TestHandler_EmitsNetIDRangeUsedRatio(t *testing.T) {
	granted := NewCellMetrics("cell_0_0", 50*time.Millisecond, nil, nil)
	granted.SetNetIDUsage(3, 4)
	ungranted := NewCellMetrics("cell_1_0", 50*time.Millisecond, nil, nil)

	h := Handler(func() map[string]LoadSnapshot {
		return map[string]LoadSnapshot{
			"cell_0_0": granted.Snapshot(),
			"cell_1_0": ungranted.Snapshot(),
		}
	}, nil)
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()

	if !strings.Contains(body, `mmokit_netid_range_used_ratio{node="cell_0_0"} 0.75`) {
		t.Errorf("missing used ratio for the granted cell:\n%s", body)
	}
	if strings.Contains(body, `mmokit_netid_range_used_ratio{node="cell_1_0"}`) {
		t.Errorf("a cell with no granted range reported a used ratio:\n%s", body)
	}
}
