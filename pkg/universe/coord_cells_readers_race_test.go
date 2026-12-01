package universe

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/coords"
	"github.com/mmokit/mmokit/pkg/engine"
)

// TestCoordCellsReadersRaceFreeDuringSplitMerge drives split and merge commits
// on a live colocated cluster while every internal reader of the topology maps
// (Process.Cells, Process.CellOwner and Host.Cells) runs concurrently. Split,
// merge and their executor steps rewrite those maps on the commit goroutine, so
// any reader that ranges or indexes them without the owning lock is a data
// race the detector reports (evidence §6.8). Run under -race; without it the
// test only checks that the readers neither deadlock nor panic beside commits.
//
// Readers exercised, one goroutine each:
//   - partitionMonitor.evaluate (CellOwner snapshot and stale-tracking sweep)
//   - meshBridge.SendAction (Cells lookup)
//   - every defaultInvariants Check (Cells, CellOwner, Host.Cells and the
//     topology snapshot), which is what Cell.requestIntegrityReassert runs
//     off the loop
//   - Process.EntityHostForNetID (the RouteEntityOwner resolver)
//   - Process.CellsMatching, ResolvePlayerTarget, processDebugResolver
//   - the cell.list, cell.info, cell.snapshot and host.list handlers
//
// meshBridge.RequestRespawn and Process.Shutdown have their own tests below.
// ResolvePlayerTarget and the debug resolver read each cell's player
// registry on its loop (TestPlayerLookupsRunOnLoop); here they only cover
// the Cells walk.
func TestCoordCellsReadersRaceFreeDuringSplitMerge(t *testing.T) {
	coord, partCfg := newSplitMergeRaceFixture(t)

	// A cell the commits never touch carries the bridge the bridge readers
	// use, so its own loop keeps running for the whole test.
	_, bridge := stableCellBridge(t, coord)
	pm := newPartitionMonitor(coord, partCfg)
	env := &cmdsys.Env{Local: &cmdsys.LocalContext{Process: coord}}
	debugResolver := &processDebugResolver{coord: coord}
	lookup := func(verb string) cmdsys.Command {
		cmd, ok := coord.registry.Lookup(verb)
		if !ok {
			t.Fatalf("verb %q is not registered", verb)
		}
		return cmd
	}
	cellList, cellInfo := lookup("cell.list"), lookup("cell.info")
	cellSnapshot, hostList := lookup("cell.snapshot"), lookup("host.list")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	reader := func(pause time.Duration, read func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				read()
				// Pacing, not a wait: the readers run beside the commits on
				// real time (the real-time remainder in
				// cluster_fixture_test.go).
				time.Sleep(pause)
			}
		}()
	}

	reader(200*time.Microsecond, pm.evaluate)
	reader(200*time.Microsecond, func() {
		bridge.SendAction(MeshCellID("cell_99_99"), &CrossCellAction{})
	})
	reader(time.Millisecond, func() {
		// Check, not CheckInvariants: a mid-commit observation is not this
		// test's subject, and InvariantPanic would turn one into a crash.
		for _, inv := range defaultInvariants {
			_ = inv.Check(coord)
		}
	})
	reader(time.Millisecond, func() { _, _ = coord.EntityHostForNetID(ctx, 0xFFFF_FFF0) })
	reader(200*time.Microsecond, func() {
		_ = coord.CellsMatching("", "")
		_, _ = ResolvePlayerTarget(ctx, env, "nobody")
		_, _ = debugResolver.UpdateSession(ctx, "nobody", nil)
	})
	reader(time.Millisecond, func() {
		_, _ = cellList.Handler(ctx, env, cellListArgs{})
		_, _ = cellInfo.Handler(ctx, env, cellInfoArgs{CellID: "0_0"})
		_, _ = cellSnapshot.Handler(ctx, env, cellSnapshotArgs{})
		_, _ = hostList.Handler(ctx, env, hostListArgs{})
	})

	parent := CellID{X: 0, Y: 0}
	err := splitMergeCycles(t, coord, parent, raceSplitMergeCycles)
	// Some readers (cell.snapshot, ResolvePlayerTarget) wait on cell loops.
	stopDrivenReaders(t, coord, func() {
		close(stop)
		wg.Wait()
	})
	if err != nil {
		t.Fatal(err)
	}

	if coord.CellByID(parent.MeshID()) == nil {
		t.Errorf("after split/merge cycles: %s is not a local cell", parent.MeshID())
	}
}

// TestCellBridgeRespawnLookupRaceFreeDuringSplitMerge covers the Cells lookup
// in meshBridge.RequestRespawn. The respawn runs on its cell's own loop, as it
// does in production, while split and merge commits rewrite the maps.
func TestCellBridgeRespawnLookupRaceFreeDuringSplitMerge(t *testing.T) {
	coord, _ := newSplitMergeRaceFixture(t)
	stable, bridge := stableCellBridge(t, coord)
	// Point the spawn resolver inside the stable cell, so every respawn is a
	// same-cell one and the Cells lookup is its only topology read.
	minX, minY, maxX, maxY := stable.CellID().WorldBounds(coord.CellSize())
	coord.OnResolveSpawn(func(*engine.PlayerSession) coords.Location {
		return coords.Location{X: (minX + maxX) / 2, Y: (minY + maxY) / 2}
	})

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			// Each respawn queues one message on the stable cell's own inbox.
			// The job runs on the next driven step and this goroutine waits
			// for it, so it queues at most one per tick, well under one
			// tick's drain.
			_ = stable.Engine.RunOnLoop(ctx, func() error {
				bridge.RequestRespawn(4242, "respawn-reader")
				return nil
			})
			cancel()
		}
	}()

	err := splitMergeCycles(t, coord, CellID{X: 0, Y: 0}, raceSplitMergeCycles)
	stopDrivenReaders(t, coord, func() {
		close(stop)
		<-done
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestProcessShutdownClearsCellMapsUnderLock pins archived CE-008 teardown
// gap (d): Process.Shutdown must take c.mu to read the cell set, and must
// leave the maps empty. A writer re-keys an entry under c.mu while Shutdown
// runs, so an unlocked range is a race the detector reports.
func TestProcessShutdownClearsCellMapsUnderLock(t *testing.T) {
	coord := New(Config{CellsX: 2, CellsY: 1, CellSize: 1024, Headless: true})
	coord.Build()
	live := coord.CellByID(CellID{X: 0, Y: 0}.MeshID())
	if live == nil {
		t.Fatal("fixture has no cell_0_0")
	}
	const extra = MeshCellID("cell_extra")

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			coord.mu.Lock()
			if i%2 == 0 {
				coord.hosted.cells[extra] = live
			} else {
				delete(coord.hosted.cells, extra)
			}
			coord.mu.Unlock()
		}
	}()
	coord.Shutdown()
	close(stop)
	<-done

	coord.mu.Lock()
	// The writer may have re-added its entry after Shutdown cleared the map;
	// it is not a cell Shutdown could have known about.
	delete(coord.hosted.cells, extra)
	cells, owners := len(coord.hosted.cells), len(coord.hosted.cellOwner)
	coord.mu.Unlock()
	if cells != 0 || owners != 0 {
		t.Errorf("after Shutdown: %d Cells and %d CellOwner entries remain, want none", cells, owners)
	}
}

// newSplitMergeRaceFixture returns a live single-host 2x2 colocated cluster
// with dynamic partitioning configured but its automatic split, merge and
// rebalance off, so only the test drives topology changes.
//
// The cluster is driven (FixtureConfig.Driven): cell loops tick only while
// splitMergeCycles, or a test stopping its loop-bound readers, steps them.
func newSplitMergeRaceFixture(t *testing.T) (*Process, *PartitionConfig) {
	t.Helper()
	partCfg := DefaultPartitionConfig()
	partCfg.AutoSplitEnabled = false
	partCfg.AutoMergeEnabled = false
	partCfg.AutoRebalance = false
	fx := newColocatedFixture(t, FixtureConfig{
		CellsX: 2, CellsY: 2, CellSize: 8192,
		HostIDs:             []string{"host-a"},
		DynamicPartitioning: partCfg,
		Driven:              true,
	})
	return fx.Coord(), partCfg
}

// stableCellBridge returns cell_1_1, which splitMergeCycles never touches, and
// its meshBridge, so a reader using them keeps a running loop throughout.
func stableCellBridge(t *testing.T, coord *Process) (*Cell, *meshBridge) {
	t.Helper()
	stable := coord.CellByID(CellID{X: 1, Y: 1}.MeshID())
	if stable == nil {
		t.Fatal("fixture has no cell_1_1")
	}
	bridge, ok := stable.Bridge.(*meshBridge)
	if !ok {
		t.Fatalf("cell_1_1 has bridge %T, want *meshBridge", stable.Bridge)
	}
	return stable, bridge
}

// raceSplitMergeCycles is how many split-and-merge cycles the race tests run.
// Driven, a cycle takes milliseconds rather than the seconds a real-time one
// took, so the tests run more of them for the readers to overlap.
const raceSplitMergeCycles = 8

// splitMergeCycles splits parent and merges it back n times, merging through
// a different child each cycle, stepping coord's tick driver through each.
func splitMergeCycles(t *testing.T, coord *Process, parent CellID, n int) error {
	t.Helper()
	d := coord.cfg.TickDriver
	for i := range n {
		var err error
		driveUntilDone(t, d, splitTimeout, func() { err = coord.SplitCell(parent, true) })
		if err != nil {
			return fmt.Errorf("cycle %d: SplitCell(%v): %w", i, parent, err)
		}
		child := parent.Children()[i%4]
		driveUntilDone(t, d, splitTimeout, func() { err = coord.MergeCell(child, true) })
		if err != nil {
			return fmt.Errorf("cycle %d: MergeCell(%v): %w", i, child, err)
		}
	}
	return nil
}

// stopDrivenReaders stops reader goroutines that may be blocked in a
// RunOnLoop on a driven cell, stepping the driver until stop returns.
func stopDrivenReaders(t *testing.T, coord *Process, stop func()) {
	t.Helper()
	driveUntilDone(t, coord.cfg.TickDriver, loopJobTimeout, stop)
}
