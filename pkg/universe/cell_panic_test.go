package universe

import (
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/metrics"
)

// panicOnCellSystem panics on one chosen cell once armed, and is a no-op on
// every other cell. It reads its cell from the Stage the coordinator injects.
type panicOnCellSystem struct {
	engine.SystemBase
	stage  *Stage
	target MeshCellID
	armed  *atomic.Bool
}

func (s *panicOnCellSystem) InitStage(st *Stage) { s.stage = st }

func (s *panicOnCellSystem) Update(float32) {
	if s.armed.Load() && s.stage.CellID() == s.target {
		var p *Stage
		_ = p.cellID // nil dereference: the failure mode the unit names
	}
}

// cellTick reads a cell's tick counter on its own loop, which also proves the
// loop is still serving jobs. A driven cell's job runs on a step cellTick
// takes.
func cellTick(t *testing.T, c *Cell) (uint32, error) {
	t.Helper()
	var tick uint32
	err := runOnLoop(t, c, func() error { tick = c.Engine.Tick; return nil })
	return tick, err
}

// TestHostSurvivesOneCellPanic is MOD-0.20's process-level exit test: with two
// cells on one host, a system panic on one stops that cell and leaves the
// host, and the other cell, running.
func TestHostSurvivesOneCellPanic(t *testing.T) {
	const faultedKey = MeshCellID("cell_0_0")
	const healthyKey = MeshCellID("cell_1_0")
	var armed atomic.Bool

	fx := newColocatedFixture(t, FixtureConfig{
		CellsX: 2, CellsY: 1,
		Driven: true,
		Systems: []engine.SystemDef{{
			Name: "PanicProbe",
			Factory: func() engine.System {
				return &panicOnCellSystem{target: faultedKey, armed: &armed}
			},
		}},
	})
	coord := fx.Coord()
	faulted := fx.AnyCell(string(faultedKey))
	healthy := fx.AnyCell(string(healthyKey))
	if faulted == nil || healthy == nil {
		t.Fatalf("fixture cells missing: faulted=%v healthy=%v", faulted, healthy)
	}

	if healthy.Fault() != nil || faulted.Fault() != nil {
		t.Fatal("a cell reports a fault before any system panicked")
	}
	panicsBefore := metrics.SystemPanics().Count("PanicProbe")

	armed.Store(true)

	// The armed cell faults on its next tick, and its loop stops serving jobs.
	d := fx.Driver()
	driveUntil(t, d, loopJobTimeout, "the armed cell to fault", func() bool { return faulted.Fault() != nil })
	if _, err := cellTick(t, faulted); !errors.Is(err, engine.ErrCellStopped) {
		t.Fatalf("faulted cell still serving loop jobs: err %v, want %v", err, engine.ErrCellStopped)
	}

	// The other cell keeps ticking: every step the test takes is a tick.
	const steps = 4
	before, err := cellTick(t, healthy)
	if err != nil {
		t.Fatalf("healthy cell: %v", err)
	}
	if err := d.Advance(steps); err != nil {
		t.Fatal(err)
	}
	after, err := cellTick(t, healthy)
	if err != nil {
		t.Fatalf("healthy cell after the fault: %v", err)
	}
	if after < before+steps {
		t.Fatalf("healthy cell stopped ticking: tick %d -> %d across %d steps", before, after, steps)
	}

	// A faulted cell must keep draining its inbox: a full one would push
	// every neighbour's and the gateway's sends onto their retained queues,
	// and a raw channel send like this one would wedge.
	sent := make(chan struct{})
	go func() {
		for i := 0; i < 4*cap(faulted.Inbox); i++ {
			faulted.Inbox <- CellMessage{Type: MsgCrossCellAction, FromCellID: healthyKey}
		}
		close(sent)
	}()
	select {
	case <-sent:
	case <-time.After(3 * time.Second):
		t.Fatal("sends into the faulted cell's inbox blocked")
	}

	// Health: the faulted cell reports its fault, the healthy one none.
	f := faulted.Fault()
	if f == nil {
		t.Fatal("faulted cell reports no fault")
	}
	if f.System != "PanicProbe" {
		t.Errorf("fault system = %q, want PanicProbe", f.System)
	}
	if healthy.Fault() != nil {
		t.Errorf("healthy cell reports a fault: %v", healthy.Fault())
	}

	// Metric: exactly one panic counted (the cell never ticked again), and
	// it is on the scrape.
	if got := metrics.SystemPanics().Count("PanicProbe") - panicsBefore; got != 1 {
		t.Errorf("mmokit_system_panics_total{system=PanicProbe} moved by %d, want 1", got)
	}
	rec := httptest.NewRecorder()
	coord.MetricsHandler()(rec, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(rec.Body.String(), `mmokit_system_panics_total{system="PanicProbe"}`) {
		t.Errorf("/metrics has no PanicProbe series:\n%s", rec.Body.String())
	}

	// Admin event: one fault event naming the cell and the system.
	var events []CommitEvent
	for _, ev := range coord.CommitLog().ByCell(string(faultedKey)) {
		if ev.Kind == EventCellFault {
			events = append(events, ev)
		}
	}
	if len(events) != 1 {
		t.Fatalf("commit log has %d fault event(s) for %s, want 1", len(events), faultedKey)
	}
	if ev := events[0]; ev.Success || ev.Context["system"] != "PanicProbe" || !strings.Contains(ev.Error, "PanicProbe") {
		t.Errorf("fault event = %+v", ev)
	}
	if ev := events[0]; len(ev.HostIDs) != 1 || ev.HostIDs[0] != fx.HostIDs()[0] {
		t.Errorf("fault event hosts = %v, want [%s]", ev.HostIDs, fx.HostIDs()[0])
	}

	// The faulted cell is not removed or reassigned: its region stays owned.
	if owner := fx.CellOwner(string(faultedKey)); owner == "" {
		t.Error("faulted cell lost its owner")
	}
}
