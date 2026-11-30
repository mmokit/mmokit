package metrics

import (
	"math"
	"net/http/httptest"
	rtmetrics "runtime/metrics"
	"strings"
	"testing"
)

// TestRuntimeMetricsNamesSupported: every runtime/metrics name the
// mmokit_go_* families read exists in this toolchain with the kind the
// reader expects. A toolchain bump that renames or retypes one fails here
// rather than silently dropping a family from every scrape.
func TestRuntimeMetricsNamesSupported(t *testing.T) {
	want := map[string]rtmetrics.ValueKind{
		rtGCPauses:   rtmetrics.KindFloat64Histogram,
		rtHeapLive:   rtmetrics.KindUint64,
		rtScanHeap:   rtmetrics.KindUint64,
		rtHeapAllocs: rtmetrics.KindUint64,
		rtGCCycles:   rtmetrics.KindUint64,
	}
	if len(want) != len(runtimeMetricNames) {
		t.Fatalf("test covers %d names, the reader reads %d", len(want), len(runtimeMetricNames))
	}
	found := map[string]rtmetrics.ValueKind{}
	for _, d := range rtmetrics.All() {
		found[d.Name] = d.Kind
	}
	for name, kind := range want {
		got, ok := found[name]
		if !ok {
			t.Errorf("runtime/metrics has no %s in this toolchain", name)
		} else if got != kind {
			t.Errorf("runtime/metrics %s has kind %v, want %v", name, got, kind)
		}
	}
	if u := ReadRuntime().Unsupported; len(u) != 0 {
		t.Errorf("ReadRuntime reports unsupported metrics %v", u)
	}
}

// TestRuntimeMetricsPauseFold: the runtime's fine-grained pause histogram
// folds onto the exported bounds by each runtime bucket's upper edge, so no
// pause is counted under a bound it might exceed; the buckets are cumulative,
// +Inf is the total, and the sum is estimated from bucket midpoints.
func TestRuntimeMetricsPauseFold(t *testing.T) {
	h := &rtmetrics.Float64Histogram{
		Buckets: []float64{math.Inf(-1), 0, 4e-6, 5e-6, 7e-6, 2e-3, 1, math.Inf(1)},
		Counts:  []uint64{0, 3, 2, 4, 5, 1, 1},
	}
	p := foldPauses(h)

	// [0,4µs)=3 and [4µs,5µs)=2 end at or below 5µs; [5µs,7µs)=4 ends
	// below 10µs; [7µs,2ms)=5 ends at 2ms, under 2.5ms; [2ms,1s)=1 and
	// [1s,+Inf)=1 pass every bound.
	want := map[float64]uint64{5e-6: 5, 10e-6: 9, 1e-3: 9, 2.5e-3: 14, 100e-3: 14}
	for b, bound := range gcPauseBounds {
		if w, ok := want[bound]; ok && p.Buckets[b] != w {
			t.Errorf("le=%g: %d, want %d", bound, p.Buckets[b], w)
		}
		if b > 0 && p.Buckets[b] < p.Buckets[b-1] {
			t.Errorf("le=%g: %d is below le=%g's %d; buckets must be cumulative", bound, p.Buckets[b], gcPauseBounds[b-1], p.Buckets[b-1])
		}
	}
	if p.Count != 16 {
		t.Errorf("Count = %d, want 16", p.Count)
	}
	wantSum := 3*2e-6 + 2*4.5e-6 + 4*6e-6 + 5*(7e-6+2e-3)/2 + 1*(2e-3+1)/2 + 1*1
	if math.Abs(p.Sum-wantSum) > 1e-12 {
		t.Errorf("Sum = %g, want %g", p.Sum, wantSum)
	}
}

// TestRuntimeMetricsUnsupportedOmitted: a name the toolchain does not export
// drops its family from the scrape instead of reporting a zero.
func TestRuntimeMetricsUnsupportedOmitted(t *testing.T) {
	rec := httptest.NewRecorder()
	snap := RuntimeSnapshot{GCCycles: 7, Unsupported: []string{rtScanHeap, rtGCPauses}}
	Handler(func() map[string]LoadSnapshot { return nil },
		func() ProcessSnapshot { return ProcessSnapshot{Runtime: &snap} })(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, gone := range []string{"mmokit_go_scan_heap_bytes", "mmokit_go_gc_pause_seconds"} {
		if strings.Contains(body, gone) {
			t.Errorf("scrape has %s, whose runtime metric is unsupported", gone)
		}
	}
	if !strings.Contains(body, "mmokit_go_gc_cycles_total 7\n") {
		t.Errorf("scrape lost the supported families:\n%s", grepLines(body, "mmokit_go_"))
	}
}
