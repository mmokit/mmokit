package metrics

import (
	"sort"
	"sync"
)

// SystemPanicMetrics counts recovered system panics by system name, scraped as
// mmokit_system_panics_total{system}.
//
// The label is the name a system was registered under, never anything a
// client or peer supplies, so the series set is the set of systems the game
// registered and stays bounded however many panics occur. Names are
// registered when a game loop is built, so every system has a zero series from
// process start: an alert can tell "never panicked" from "not exported".
//
// A mutex rather than a fixed array because the names are only known at run
// time; both the registration and the record path are rare (once per cell
// build, once per fault), so the lock is never on a hot path.
type SystemPanicMetrics struct {
	mu     sync.Mutex
	counts map[string]uint64
}

// Register creates a zero series for each name that has none yet.
func (m *SystemPanicMetrics) Register(names ...string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.counts == nil {
		m.counts = make(map[string]uint64, len(names))
	}
	for _, n := range names {
		if _, ok := m.counts[n]; !ok {
			m.counts[n] = 0
		}
	}
}

// RecordPanic counts one recovered panic in the named system. Safe on a nil
// receiver: it runs inside a recover barrier, where an observability call must
// never be the thing that fails.
func (m *SystemPanicMetrics) RecordPanic(system string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.counts == nil {
		m.counts = make(map[string]uint64)
	}
	m.counts[system]++
}

// Count reports the panics recorded for one system.
func (m *SystemPanicMetrics) Count(system string) uint64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.counts[system]
}

// SystemPanicCount is one series of the system-panic family.
type SystemPanicCount struct {
	System string
	Count  uint64
}

// Snapshot returns every registered series sorted by system name.
func (m *SystemPanicMetrics) Snapshot() []SystemPanicCount {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	out := make([]SystemPanicCount, 0, len(m.counts))
	for name, n := range m.counts {
		out = append(out, SystemPanicCount{System: name, Count: n})
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].System < out[j].System })
	return out
}

// processSystemPanics is the one system-panic tally per process. A
// package-level singleton for the reason processIngress is: the recording site
// (pkg/engine's game loop) cannot reach a universe.Process, and the number is
// process-wide by nature. Tests sharing a binary assert on deltas.
var processSystemPanics SystemPanicMetrics

// SystemPanics returns the process-wide system-panic tally.
func SystemPanics() *SystemPanicMetrics { return &processSystemPanics }
