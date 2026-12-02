// Real-loop parity test for CE-008: a game system's dt and a lifecycle
// system's dt are the same number. Both reach the game through the actual
// mergedHooks wiring in coordinator.go — the lifecycle system via PreFlush,
// the game system via GameLoop.tick — and before CE-008 the coordinator
// derived its own exact 1.0/TickRate for PreFlush while the loop truncated,
// so the two disagreed at any rate that does not divide 1000.
package facadetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mmokit/mmokit"
)

// dtProbeSink is package-level because NewSystem's argument is a prototype
// for type information only — the framework builds a fresh zero value per
// cell, so a field on the prototype is nil by the time Update runs.
var (
	dtProbeMu   sync.Mutex
	dtProbeSeen []float32

	lifecycleDtMu   sync.Mutex
	lifecycleDtSeen []float32
)

type dtProbeSystem struct {
	mmokit.SystemBase
}

func (s *dtProbeSystem) Update(dt float32) {
	dtProbeMu.Lock()
	dtProbeSeen = append(dtProbeSeen, dt)
	dtProbeMu.Unlock()
}

type dtLifecycleProbeSystem struct {
	mmokit.SystemBase
}

func (s *dtLifecycleProbeSystem) Update(dt float32) {
	lifecycleDtMu.Lock()
	lifecycleDtSeen = append(lifecycleDtSeen, dt)
	lifecycleDtMu.Unlock()
}

func TestSystemAndLifecycleSystemShareOneDt(t *testing.T) {
	// 60Hz is deliberate: it does not divide 1000, so it is the rate where
	// the two derivations used to differ (0.016 vs 0.0166667). At the
	// default 20Hz this test would pass on the unfixed tree.
	p := mmokit.New(mmokit.Config{
		Mode:     "all",
		CellsX:   1,
		CellsY:   1,
		TickRate: 60,
		Headless: true,
		HTTPPort: -1,
	})

	dtProbeMu.Lock()
	dtProbeSeen = nil
	dtProbeMu.Unlock()
	lifecycleDtMu.Lock()
	lifecycleDtSeen = nil
	lifecycleDtMu.Unlock()
	p.AddSystem(mmokit.NewSystem(&dtProbeSystem{}))
	p.AddLifecycleSystem(mmokit.NewSystem(&dtLifecycleProbeSystem{}))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Start(ctx)
	}()
	// 16.67ms per tick; 300ms is comfortably more than the 3 ticks asserted.
	time.Sleep(300 * time.Millisecond)
	cancel()
	<-done

	dtProbeMu.Lock()
	systemDt := append([]float32(nil), dtProbeSeen...)
	dtProbeMu.Unlock()
	lifecycleDtMu.Lock()
	lifecycleDt := append([]float32(nil), lifecycleDtSeen...)
	lifecycleDtMu.Unlock()

	if len(systemDt) < 3 || len(lifecycleDt) < 3 {
		t.Fatalf("system ticked %d times, lifecycle system %d; want at least 3 each",
			len(systemDt), len(lifecycleDt))
	}
	// 60Hz is exact on the slot grid (MOD-3.1), so dt is 1/60 rounded once
	// to float32; see pkg/engine/tick_schedule.go.
	const want = float32(1) / 60
	if systemDt[0] != want {
		t.Errorf("system dt = %v, want %v", systemDt[0], want)
	}
	if lifecycleDt[0] != want {
		t.Errorf("lifecycle system dt = %v, want %v", lifecycleDt[0], want)
	}
	if systemDt[0] != lifecycleDt[0] {
		t.Errorf("system dt %v != lifecycle system dt %v inside the same loop",
			systemDt[0], lifecycleDt[0])
	}
}
