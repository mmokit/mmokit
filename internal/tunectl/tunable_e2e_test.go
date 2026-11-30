package tunectl_test

import (
	"context"
	"testing"
	"time"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/internal/tunectl"
	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/universe"
)

// wavetuneSystem writes its Offset tunable into every entity's Position.Y
// each tick, so a test can watch a tune.set reach the running instance.
// NewSystem names it "wavetune".
type wavetuneSystem struct {
	mmokit.SystemBase

	Offset float32 `tune:"default=10,min=0,max=100,step=1"`

	q mmokit.Query[struct{ Pos *mmokit.Position }]
}

func (s *wavetuneSystem) Update(float32) {
	for _, b := range s.q.Iter {
		b.Pos.Y = s.Offset
	}
}

// readSingleY returns the Position.Y of the one spawned entity, read on the
// cell's loop goroutine via RunOnLoop (all ECS access stays on-loop).
func readSingleY(t *testing.T, cell *universe.Cell) float32 {
	t.Helper()
	var y float32
	if err := cell.Engine.RunOnLoop(context.Background(), func() error {
		q := mmokit.NewQuery[struct{ Pos *mmokit.Position }](cell.Stage)
		for _, b := range q.Iter {
			y = b.Pos.Y
		}
		return nil
	}); err != nil {
		t.Fatalf("read Position.Y on loop: %v", err)
	}
	return y
}

// waitForY polls Position.Y (on-loop) until it equals want or the deadline
// passes. The wavetune Update writes Offset into every entity's Y every tick,
// so once a couple of ticks elapse Y settles to the current Offset. Returns the
// last observed value for diagnostics on failure.
func waitForY(t *testing.T, cell *universe.Cell, want float32) (float32, bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last float32
	for time.Now().Before(deadline) {
		last = readSingleY(t, cell)
		if last == want {
			return last, true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return last, false
}

// TestTunableEndToEnd_ViaTuneSet is the end-to-end proof of the mmokit
// tunable layer: AddSystem registers a tune-tagged system, Build() fires
// OnCellSystemsReady → SyncCellTunables which harvests its Offset tunable
// (default 10) into the per-process registry and applies it to the live
// instance. We then drive the tune.set verb through the real
// cmdsys.Dispatcher and confirm the new value reaches the running system, mutating
// entity state on the next tick.
//
// Two non-negotiable assertions:
//  1. After boot, the wavetune system writes Offset's tag default (10) into Y.
//  2. After `tune set wavetune Offset 50`, it writes 50.
func TestTunableEndToEnd_ViaTuneSet(t *testing.T) {
	// Full Process build so the C5 hook fires and tune.* verbs are registered.
	proc := mmokit.New(mmokit.Config{
		CellsX: 1, CellsY: 1, CellSize: 1000, TickRate: 20, AoIRadius: 100,
		Headless: true,
	})
	// Register the system BEFORE Build so it boots into the cell and the tune
	// verbs find it by name.
	proc.AddSystem(mmokit.NewSystem(&wavetuneSystem{}))
	proc.Build()
	t.Cleanup(proc.Shutdown)

	// Grab the single cell.
	var cell *universe.Cell
	for _, c := range proc.CellsSnapshot() {
		cell = c
		break
	}
	if cell == nil {
		t.Fatal("no cells after Build")
	}

	// Start the cell's game loop live. tune.set routes through cmdsys.OnLoop →
	// RunOnLoop, which blocks until the loop drains the queue — so the loop must
	// actually be ticking. Stopped via Cleanup.
	loopCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		cell.Run(loopCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	// Spawn ONE entity at Y=0 on the loop goroutine.
	if err := cell.Engine.RunOnLoop(context.Background(), func() error {
		cell.Stage.Spawn(mmokit.Position{X: 0, Y: 0})
		return nil
	}); err != nil {
		t.Fatalf("spawn entity: %v", err)
	}

	// (1) After boot+ticks, the system applies Offset's tag default (10) to Y.
	// If this fails (e.g. Y stays 0), it's a real C5/C1 integration bug — the
	// hook didn't fire, no tunables were harvested, or the registry wasn't
	// seeded. Do NOT weaken the assertion to make it pass.
	if got, ok := waitForY(t, cell, 10); !ok {
		t.Fatalf("default Offset not applied: Position.Y=%v want 10 "+
			"(C5 hook / harvest / registry-seed integration bug)", got)
	}

	// (2) Drive tune.set through the real cmdsys.Dispatcher to set Offset=50.
	ctx, cancelCtx := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCtx()
	caller := cmdsys.NewOperatorIdentity("test-op")
	res, err := proc.CmdDispatcher().Invoke(ctx, caller, "tune.set", tunectl.SetArgs{
		System: "wavetune",
		Field:  "Offset",
		Value:  "50",
	})
	if err != nil {
		t.Fatalf("tune.set dispatch: %v", err)
	}
	if len(res.PerTarget) == 0 {
		t.Fatalf("tune.set produced no per-target results: %+v", res)
	}
	for _, tr := range res.PerTarget {
		if !tr.OK {
			t.Fatalf("tune.set target %q not OK: %s", tr.TargetID, tr.Error)
		}
	}

	// (3) The running system now writes 50 into Y on subsequent ticks.
	if got, ok := waitForY(t, cell, 50); !ok {
		t.Fatalf("tune.set Offset=50 did not reach the system: Position.Y=%v want 50", got)
	}
}
