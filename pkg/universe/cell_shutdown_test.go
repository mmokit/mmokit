package universe

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/logger"
)

// newUnstartedCell builds a one-cell process whose cell has a real game loop
// that has not been started.
func newUnstartedCell(t *testing.T) *Cell {
	t.Helper()
	coord := New(Config{CellsX: 1, CellsY: 1, CellSize: 1024, Headless: true})
	coord.Build()
	t.Cleanup(coord.Shutdown)
	cell := coord.CellByID(CellID{}.MeshID())
	if cell == nil || cell.Loop == nil {
		t.Fatalf("fixture cell missing or has no loop: %v", cell)
	}
	return cell
}

// TestCellShutdownBeforeRunPreventsRun is archived CE-008 teardown gap (b).
// Shutdown on a cell whose Run has not started found no cancel func and
// returned, so a Run arriving afterwards (the executor starts cells with
// `go node.Run`, so an abort can win that race) started a loop nobody would
// ever stop. Shutdown is a latch: a later Run returns at once, and the cell's
// loop-job queue is closed, so a job queued before Shutdown and every job
// after it fail with ErrCellStopped instead of waiting for a loop that will
// never tick.
func TestCellShutdownBeforeRunPreventsRun(t *testing.T) {
	cell := newUnstartedCell(t)

	var ran atomic.Int32
	if err := cell.Engine.SubmitLoopJob(func() error { ran.Add(1); return nil }, nil); err != nil {
		t.Fatalf("SubmitLoopJob before Shutdown: %v, want queued", err)
	}
	queuedErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		queuedErr <- cell.Engine.RunOnLoop(ctx, func() error { ran.Add(1); return nil })
	}()

	cell.Shutdown()

	runCtx, stopRun := context.WithCancel(context.Background())
	defer stopRun()
	runReturned := make(chan struct{})
	go func() {
		cell.Run(runCtx)
		close(runReturned)
	}()
	select {
	case <-runReturned:
	case <-time.After(2 * time.Second):
		t.Errorf("Run after Shutdown did not return: a zombie loop is running (HasLoopRunning=%v)",
			cell.Engine.HasLoopRunning())
		stopRun()
		<-runReturned
	}

	if err := <-queuedErr; !errors.Is(err, engine.ErrCellStopped) {
		t.Errorf("RunOnLoop queued around Shutdown returned %v, want ErrCellStopped", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := cell.Engine.RunOnLoop(ctx, func() error { ran.Add(1); return nil }); !errors.Is(err, engine.ErrCellStopped) {
		t.Errorf("RunOnLoop after Shutdown returned %v, want ErrCellStopped", err)
	}
	if err := cell.Engine.SubmitLoopJob(func() error { ran.Add(1); return nil }, nil); !errors.Is(err, engine.ErrCellStopped) {
		t.Errorf("SubmitLoopJob after Shutdown returned %v, want ErrCellStopped", err)
	}
	if n := ran.Load(); n != 0 {
		t.Errorf("%d job(s) ran on a cell shut down before it started, want 0", n)
	}
}

// TestRunOnLoopBeforeStartStillAccepts guards the other half of the latch
// (plan §3 trap, archived CE-008): "not started" is not "stopped". The
// cell-transfer populate closure and partition's rewire directives schedule
// work between a cell's construction and its first tick, so a cell that has
// not started must accept jobs and run them on its loop once Run begins.
func TestRunOnLoopBeforeStartStillAccepts(t *testing.T) {
	cell := newUnstartedCell(t)

	submitted := make(chan bool, 1)
	if err := cell.Engine.SubmitLoopJob(func() error {
		submitted <- cell.Engine.IsLoopGoroutine()
		return nil
	}, nil); err != nil {
		t.Fatalf("SubmitLoopJob on a cell that has not started: %v, want queued", err)
	}
	waited := make(chan bool, 1)
	waitErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		waitErr <- cell.Engine.RunOnLoop(ctx, func() error {
			waited <- cell.Engine.IsLoopGoroutine()
			return nil
		})
	}()
	// Before Run, the waiting caller must still be waiting: an answer now can
	// only be a refusal of a cell that has merely not started.
	select {
	case err := <-waitErr:
		t.Fatalf("RunOnLoop on a cell that has not started returned %v before Run, want it to wait", err)
	case <-time.After(100 * time.Millisecond):
	}

	go cell.Run(context.Background())
	t.Cleanup(cell.Shutdown)

	if err := <-waitErr; err != nil {
		t.Fatalf("RunOnLoop queued before Run returned %v, want nil", err)
	}
	for name, ch := range map[string]chan bool{"SubmitLoopJob": submitted, "RunOnLoop": waited} {
		select {
		case onLoop := <-ch:
			if !onLoop {
				t.Errorf("%s job queued before Run ran off the loop goroutine", name)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("%s job queued before Run never ran", name)
		}
	}
}

// TestEntityCommandOnStoppedCellDoesNotRunInline is step 3 of MOD-0.23, found
// by MOD-0.17. runOnCell ran its job inline whenever the loop was not running,
// which is right for a loop-less fixture and wrong for a cell that has been
// shut down: an admin entity command then read and mutated ECS state off-loop
// on a cell that no longer owns anything. A stopped cell refuses the job, the
// owner lookup skips it, and the entity is left alone.
func TestEntityCommandOnStoppedCellDoesNotRunInline(t *testing.T) {
	coord := newTestCoordWithStage(t, "0_0", "host-a")
	withFreshRegistry(coord)
	if err := registerEntityCommands(coord); err != nil {
		t.Fatalf("registerEntityCommands: %v", err)
	}
	cell := coord.CellByID("0_0")
	cell.Log = logger.New()
	stage := cell.Stage
	stage.Spawn(component.Position{X: 100, Y: 100}, component.EntityKind{Type: 1})
	netID := findFirstLiveNetID(t, stage)

	// The loop-less fixture runs inline: that is what the inline path is for.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := runOnCell(ctx, cell, func() (bool, error) { return true, nil }); err != nil {
		t.Fatalf("runOnCell on a loop-less cell that has not started: %v, want inline", err)
	}

	cell.Shutdown()

	var ran atomic.Bool
	if _, err := runOnCell(ctx, cell, func() (bool, error) { ran.Store(true); return true, nil }); !errors.Is(err, engine.ErrCellStopped) {
		t.Errorf("runOnCell on a stopped cell returned %v, want ErrCellStopped", err)
	}
	if ran.Load() {
		t.Error("runOnCell ran its job inline on a stopped cell")
	}

	cmd, _ := coord.registry.Lookup("entity.despawn")
	if _, err := cmd.Handler(ctx, &cmdsys.Env{}, entityDespawnArgs{NetID: netID}); err == nil {
		t.Error("entity.despawn succeeded on a stopped cell, want not found")
	}
	cell.Engine.FlushRemovals()
	entity, pres, exists := stage.LookupNetID(netID)
	if !exists || pres != PresenceLive || !cell.Engine.ECS.Alive(entity) {
		t.Errorf("entity.despawn removed netID %d from a stopped cell off-loop", netID)
	}
}
