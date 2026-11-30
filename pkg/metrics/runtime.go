package metrics

import (
	"fmt"
	"io"
	"math"
	rtmetrics "runtime/metrics"
	"slices"
	"sync"
)

// The runtime/metrics names exported as the mmokit_go_* families (MOD-0.29).
// TestRuntimeMetricsNamesSupported fails when a toolchain drops or retypes one;
// until then a missing name is skipped (RuntimeSnapshot.Unsupported), never
// reported as zero.
const (
	rtGCPauses   = "/sched/pauses/total/gc:seconds"
	rtHeapLive   = "/gc/heap/live:bytes"
	rtScanHeap   = "/gc/scan/heap:bytes"
	rtHeapAllocs = "/gc/heap/allocs:bytes"
	rtGCCycles   = "/gc/cycles/total:gc-cycles"
)

// runtimeMetricNames is the order of the reader's sample slice.
var runtimeMetricNames = [...]string{rtGCPauses, rtHeapLive, rtScanHeap, rtHeapAllocs, rtGCCycles}

// gcPauseBounds are the le bounds, in seconds, of mmokit_go_gc_pause_seconds.
// The runtime's own histogram has about 160 buckets (sub-power-of-two
// resolution from nanoseconds to days); exposing them all would be ~160 series
// per process, almost all of them empty. These cover the range a GC
// stop-the-world pause actually takes (tens of microseconds to a few
// milliseconds healthy, tens of milliseconds pathological), like the
// per-system tick histogram's bounds.
var gcPauseBounds = [...]float64{
	5e-6, 10e-6, 25e-6, 50e-6, 100e-6, 250e-6, 500e-6,
	1e-3, 2.5e-3, 5e-3, 10e-3, 25e-3, 50e-3, 100e-3,
}

// PauseHistogram is the runtime's GC pause distribution folded onto
// gcPauseBounds. Every field is cumulative over the process's life, as the
// runtime keeps it.
type PauseHistogram struct {
	// Buckets[i] counts pauses known to be at most gcPauseBounds[i] seconds
	// (Prometheus le semantics: cumulative).
	Buckets [len(gcPauseBounds)]uint64
	// Count is every pause, the +Inf bucket.
	Count uint64
	// Sum is the pauses' total in seconds, estimated from the runtime
	// buckets' midpoints: the runtime keeps counts, not a sum. Its buckets
	// are narrower than an eighth of a power of two, so the error is a few
	// percent.
	Sum float64
}

// RuntimeSnapshot is one read of the Go runtime's GC metrics, process-wide.
type RuntimeSnapshot struct {
	// GCPauses is /sched/pauses/total/gc:seconds: every GC stop-the-world
	// pause, from deciding to stop the world until it restarts.
	GCPauses PauseHistogram
	// HeapLiveBytes is /gc/heap/live:bytes, the heap the last GC marked live.
	HeapLiveBytes uint64
	// ScanHeapBytes is /gc/scan/heap:bytes, the scannable part of the heap
	// (the GC's mark work).
	ScanHeapBytes uint64
	// HeapAllocsBytes is /gc/heap/allocs:bytes, cumulative bytes allocated
	// on the heap.
	HeapAllocsBytes uint64
	// GCCycles is /gc/cycles/total:gc-cycles, completed GC cycles.
	GCCycles uint64
	// Unsupported names the runtime metrics this toolchain does not export
	// with the expected kind; their series are omitted.
	Unsupported []string
}

// runtimeReader keeps one sample slice across scrapes: runtime/metrics.Read
// reuses a sample's histogram storage when it is read again, so a scrape
// allocates only what the exposition does. The mutex serializes concurrent
// scrapes over it. Nothing on a tick path reads it.
var runtimeReader = struct {
	mu      sync.Mutex
	samples []rtmetrics.Sample
}{samples: func() []rtmetrics.Sample {
	s := make([]rtmetrics.Sample, len(runtimeMetricNames))
	for i, name := range runtimeMetricNames {
		s[i].Name = name
	}
	return s
}()}

// ReadRuntime reads the Go runtime's GC metrics. Safe for concurrent use.
func ReadRuntime() RuntimeSnapshot {
	runtimeReader.mu.Lock()
	defer runtimeReader.mu.Unlock()
	rtmetrics.Read(runtimeReader.samples)

	var snap RuntimeSnapshot
	for _, s := range runtimeReader.samples {
		if s.Name == rtGCPauses {
			if s.Value.Kind() != rtmetrics.KindFloat64Histogram {
				snap.Unsupported = append(snap.Unsupported, s.Name)
				continue
			}
			snap.GCPauses = foldPauses(s.Value.Float64Histogram())
			continue
		}
		if s.Value.Kind() != rtmetrics.KindUint64 {
			snap.Unsupported = append(snap.Unsupported, s.Name)
			continue
		}
		v := s.Value.Uint64()
		switch s.Name {
		case rtHeapLive:
			snap.HeapLiveBytes = v
		case rtScanHeap:
			snap.ScanHeapBytes = v
		case rtHeapAllocs:
			snap.HeapAllocsBytes = v
		case rtGCCycles:
			snap.GCCycles = v
		}
	}
	return snap
}

// foldPauses folds a runtime histogram onto gcPauseBounds. A runtime bucket
// [lo, hi) counts toward the first bound at or above hi, so a pause is never
// reported under a bound it might exceed; one whose hi is past the last bound
// reaches only +Inf.
func foldPauses(h *rtmetrics.Float64Histogram) PauseHistogram {
	var p PauseHistogram
	var perBound [len(gcPauseBounds)]uint64
	for i, n := range h.Counts {
		if n == 0 {
			continue
		}
		lo, hi := h.Buckets[i], h.Buckets[i+1]
		p.Count += n
		p.Sum += float64(n) * bucketMidpoint(lo, hi)
		for b, bound := range gcPauseBounds {
			if hi <= bound {
				perBound[b] += n
				break
			}
		}
	}
	var cum uint64
	for b, n := range perBound {
		cum += n
		p.Buckets[b] = cum
	}
	return p
}

// bucketMidpoint is the value a runtime bucket [lo, hi) contributes to the
// estimated sum per sample. An open end takes the finite one; a pause is
// never negative.
func bucketMidpoint(lo, hi float64) float64 {
	switch {
	case math.IsInf(lo, -1) && math.IsInf(hi, 1):
		return 0
	case math.IsInf(lo, -1):
		return max(hi, 0)
	case math.IsInf(hi, 1):
		return max(lo, 0)
	}
	return max((lo+hi)/2, 0)
}

// writeRuntimeMetrics emits the mmokit_go_* families. They carry no labels
// but the histogram's le.
func writeRuntimeMetrics(w io.Writer, r RuntimeSnapshot) {
	has := func(name string) bool { return !slices.Contains(r.Unsupported, name) }

	if has(rtGCPauses) {
		fmt.Fprintln(w, "# HELP mmokit_go_gc_pause_seconds Go GC stop-the-world pauses (runtime/metrics "+rtGCPauses+"); _sum is estimated from the runtime's bucket midpoints")
		fmt.Fprintln(w, "# TYPE mmokit_go_gc_pause_seconds histogram")
		for b, bound := range gcPauseBounds {
			fmt.Fprintf(w, "mmokit_go_gc_pause_seconds_bucket{le=\"%g\"} %d\n", bound, r.GCPauses.Buckets[b])
		}
		fmt.Fprintf(w, "mmokit_go_gc_pause_seconds_bucket{le=\"+Inf\"} %d\n", r.GCPauses.Count)
		fmt.Fprintf(w, "mmokit_go_gc_pause_seconds_sum %g\n", r.GCPauses.Sum)
		fmt.Fprintf(w, "mmokit_go_gc_pause_seconds_count %d\n", r.GCPauses.Count)
	}
	scalar := func(name, family, kind, help string, v uint64) {
		if !has(name) {
			return
		}
		fmt.Fprintf(w, "# HELP %s %s (runtime/metrics %s)\n", family, help, name)
		fmt.Fprintf(w, "# TYPE %s %s\n", family, kind)
		fmt.Fprintf(w, "%s %d\n", family, v)
	}
	scalar(rtHeapLive, "mmokit_go_heap_live_bytes", "gauge", "Heap bytes the last GC cycle marked live", r.HeapLiveBytes)
	scalar(rtScanHeap, "mmokit_go_scan_heap_bytes", "gauge", "Scannable heap bytes, the GC's mark work", r.ScanHeapBytes)
	scalar(rtHeapAllocs, "mmokit_go_heap_allocs_bytes_total", "counter", "Bytes allocated on the heap", r.HeapAllocsBytes)
	scalar(rtGCCycles, "mmokit_go_gc_cycles_total", "counter", "Completed GC cycles", r.GCCycles)
}
