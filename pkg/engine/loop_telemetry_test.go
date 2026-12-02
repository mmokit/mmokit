package engine

import (
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/metrics"
	"github.com/mmokit/mmokit/pkg/net"
)

// TestGameLoop_SystemTelemetry covers the loop half of MOD-0.6: each completed
// tick records every system's measured time into the cell's histograms under
// its registered name, and a faulted tick records nothing.
func TestGameLoop_SystemTelemetry(t *testing.T) {
	eng := newLoopTestEngine()
	eng.Metrics = metrics.NewCellMetrics("cell_0_0", 50*time.Millisecond, nil, nil)
	boom := false
	gl := NewGameLoop(eng, []System{
		updateFunc(func(float32) {}),
		updateFunc(func(float32) {}),
		updateFunc(func(float32) {
			if boom {
				panic("boom")
			}
		}),
	}, []string{"Movement", "Combat", "Loot"}, Hooks{})
	gl.SetEventsCh(make(chan net.PlayerEvent, 1))

	// A deterministic clock: every read advances 1 ms, so each system's
	// window (two reads) measures exactly 1 ms.
	base := time.Unix(1_000_000, 0)
	reads := 0
	gl.now = func() time.Time { reads++; return base.Add(time.Duration(reads) * time.Millisecond) }

	for range 4 {
		if f := gl.tick(gl.sched.Dt); f != nil {
			t.Fatalf("tick faulted: %s", f)
		}
	}

	want := map[string]uint64{"Movement": 4, "Combat": 4, "Loot": 4}
	snap := eng.Metrics.Snapshot()
	if len(snap.Systems) != len(want) {
		t.Fatalf("%d system series, want %d: %+v", len(snap.Systems), len(want), snap.Systems)
	}
	for _, sys := range snap.Systems {
		if sys.Count != want[sys.System] {
			t.Errorf("%s: count %d, want %d", sys.System, sys.Count, want[sys.System])
		}
		if wantSum := time.Duration(want[sys.System]) * time.Millisecond; sys.Sum != wantSum {
			t.Errorf("%s: sum %v, want %v (1 ms per tick)", sys.System, sys.Sum, wantSum)
		}
		// 1 ms sits in the le=1ms bucket (index 4) and every one above.
		if sys.Buckets[3] != 0 || sys.Buckets[4] != sys.Count {
			t.Errorf("%s: buckets %v, want 1 ms observations at le=0.001", sys.System, sys.Buckets)
		}
	}
	if snap.SystemAllocSampling {
		t.Errorf("allocation sampling on without SystemAllocSampling")
	}

	// A panicking tick abandons the tick before the record.
	boom = true
	if f := gl.tick(gl.sched.Dt); f == nil {
		t.Fatal("panicking system did not fault the tick")
	}
	for _, sys := range eng.Metrics.Snapshot().Systems {
		if sys.Count != want[sys.System] {
			t.Errorf("%s: faulted tick was recorded (count %d, want %d)", sys.System, sys.Count, want[sys.System])
		}
	}
}
