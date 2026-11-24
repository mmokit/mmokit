package metrics

import (
	"sync/atomic"
	"time"
)

// Per-system tick telemetry (MOD-0.6): every system's Update time as the
// histogram mmokit_system_tick_seconds{node,system}, and, when the operator
// opts in with --system-alloc-sampling, the heap objects allocated while it
// ran as the counter mmokit_system_allocs_total{node,system}.
//
// The system label is the name a system was registered under — never anything
// a client or peer supplies — so each cell exports one series per system it
// runs and the series count is bounded by the game's system list.

// systemTickBounds are the fixed upper bounds of the
// mmokit_system_tick_seconds buckets. They span one well-behaved system at 50
// µs to one that has eaten two 20 Hz ticks at 100 ms; anything slower lands
// only in +Inf. Fixed and few so recording is a short scan and an atomic add,
// and so the bucket set never depends on what a cell has observed.
var systemTickBounds = [...]time.Duration{
	50 * time.Microsecond,
	100 * time.Microsecond,
	250 * time.Microsecond,
	500 * time.Microsecond,
	1 * time.Millisecond,
	2500 * time.Microsecond,
	5 * time.Millisecond,
	10 * time.Millisecond,
	25 * time.Millisecond,
	50 * time.Millisecond,
	100 * time.Millisecond,
}

// systemTickBucketCount is the number of finite bounds; the +Inf bucket is the
// observation count.
const systemTickBucketCount = len(systemTickBounds)

// systemSeries is one system's telemetry in one cell. The game loop is its
// only writer; scrapes read it concurrently, so every field is atomic.
type systemSeries struct {
	name string
	// buckets[i] counts observations in (bound[i-1], bound[i]]; the final
	// slot counts those above the last bound. Stored non-cumulative so one
	// observation is one atomic add; the scrape accumulates.
	buckets [systemTickBucketCount + 1]atomic.Uint64
	sumNs   atomic.Uint64
	allocs  atomic.Uint64
}

func (s *systemSeries) observe(d time.Duration) {
	if d < 0 {
		d = 0
	}
	i := 0
	for i < systemTickBucketCount && d > systemTickBounds[i] {
		i++
	}
	s.buckets[i].Add(1)
	s.sumNs.Add(uint64(d))
}

// systemSeriesSet is the registered system list of one cell, published as an
// immutable value through CellMetrics.systems: re-registration swaps in a new
// set, so the loop and a scrape never see a half-built one.
type systemSeriesSet struct {
	series        []*systemSeries // one per distinct name, in first-seen tick order
	slots         []*systemSeries // loop index -> series; duplicates share one
	allocSampling bool
}

// SetSystems registers the systems a cell's game loop runs, in tick order:
// RecordSystemTicks's slices are indexed the same way. Called by the loop when
// it first records into this collector and again whenever its system list
// changes; it allocates, so it is never per-tick.
//
// A name present before and after keeps its series, so its histogram and
// counter stay monotonic across a live system add or remove; a name no longer
// present drops out of the scrape. Two systems registered under one name share
// one series rather than emitting a duplicate. allocSampling says whether the
// loop will pass allocation samples; mmokit_system_allocs_total is exported
// only while it is true.
func (nm *CellMetrics) SetSystems(names []string, allocSampling bool) {
	if nm == nil {
		return
	}
	prev := make(map[string]*systemSeries)
	if old := nm.systems.Load(); old != nil {
		for _, s := range old.series {
			prev[s.name] = s
		}
	}
	set := &systemSeriesSet{
		slots:         make([]*systemSeries, len(names)),
		allocSampling: allocSampling,
	}
	seen := make(map[string]*systemSeries, len(names))
	for i, n := range names {
		s, ok := seen[n]
		if !ok {
			if s = prev[n]; s == nil {
				s = &systemSeries{name: n}
			}
			seen[n] = s
			set.series = append(set.series, s)
		}
		set.slots[i] = s
	}
	nm.systems.Store(set)
}

// RecordSystemTicks records one tick's per-system Update times, indexed as the
// names last passed to SetSystems. allocs, when non-nil, holds the heap
// objects sampled over each system's run in the same order. Called once per
// completed tick from the game loop goroutine. Zero-alloc: an atomic load of
// the registered set, then a short bucket scan and atomic adds per system.
func (nm *CellMetrics) RecordSystemTicks(timings []time.Duration, allocs []uint64) {
	if nm == nil {
		return
	}
	set := nm.systems.Load()
	if set == nil {
		return
	}
	for i, d := range timings {
		if i >= len(set.slots) {
			return
		}
		s := set.slots[i]
		s.observe(d)
		if i < len(allocs) {
			s.allocs.Add(allocs[i])
		}
	}
}

// SystemTickSnapshot is one system's telemetry at scrape time.
type SystemTickSnapshot struct {
	System string
	// Buckets are cumulative observation counts at each systemTickBounds
	// bound, Prometheus-style; Count is the +Inf bucket.
	Buckets [systemTickBucketCount]uint64
	Count   uint64
	Sum     time.Duration
	// Allocs is the cumulative sampled heap-object count. Meaningful only
	// when the cell's LoadSnapshot.SystemAllocSampling is true.
	Allocs uint64
}

// systemSnapshots reads every registered series. The fields of one series are
// read one atomic at a time while the loop may be recording, so Sum can lead
// or trail the buckets by the observation in flight; Count is derived from the
// buckets, so the bucket lines and the count line always agree.
func (nm *CellMetrics) systemSnapshots() ([]SystemTickSnapshot, bool) {
	set := nm.systems.Load()
	if set == nil {
		return nil, false
	}
	out := make([]SystemTickSnapshot, len(set.series))
	for i, s := range set.series {
		snap := SystemTickSnapshot{System: s.name}
		var cum uint64
		for b := range s.buckets {
			cum += s.buckets[b].Load()
			if b < systemTickBucketCount {
				snap.Buckets[b] = cum
			}
		}
		snap.Count = cum
		snap.Sum = time.Duration(s.sumNs.Load())
		snap.Allocs = s.allocs.Load()
		out[i] = snap
	}
	return out, set.allocSampling
}
