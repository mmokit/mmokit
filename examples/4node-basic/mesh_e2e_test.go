package main

// End-to-end mesh integration test for the 4node-basic distributed harness.
//
// This test stands up a real multi-process coordinator (one coord-role +
// two host-role Coordinators connected via real gRPC MeshControl), registers
// the full 4node-basic system set and World on each host, spawns bots that
// wander continuously, and drives a sequence of splits and merges through the
// orchestrator. Between every topology change it asserts:
//
//   - entity conservation: every spawned bot netID is present on some cell.
//   - no duplicates: each netID appears on exactly one cell.
//   - no stranded replicas: every Replica's SourceNetID has a real entity
//     somewhere in the cluster (regression test for the interest-set diff
//     despawn fix).
//   - border traffic liveness: BorderFramesSent is increasing, proving bots
//     are actually crossing boundaries (catches BotSystem rewire regressions).
//
// Host IDs "test-node-0" + "test-node-3" match the names used in the
// pkg/universe S4/S7 tests for consistency. Cell layout is seeded explicitly
// (2 cells per host) rather than relying on rendezvous hash heuristics.
//
// Every process runs its cell loops on one mmotest.TickDriver (MOD-2.2), so
// the phases are measured in ticks of game time, not wall-clock sleeps: the
// test steps the driver, paced (e2eStepPace) because handoffs and border
// frames between the two hosts still cross real gRPC. Between two steps
// every loop is idle, which is when the test reads cells' ECS worlds.
//
// Gated behind testing.Short so `go test -short ./...` skips it.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/mmotest"
)

// ---------------------------------------------------------------------------
// testCluster holds the multi-process coordinator fixture.
// ---------------------------------------------------------------------------

type testCluster struct {
	// Coord is the coord-role Process (no local cells).
	Coord *mmokit.Process
	// driver steps every cell loop of every process in the cluster.
	driver *mmotest.TickDriver
	// Hosts maps hostID -> host-role Process (owns cells).
	Hosts map[string]*mmokit.Process
	// hostOrder is the declaration order (deterministic for iteration).
	hostOrder []string
}

// allCells returns a snapshot of every live *Cell across all host-role
// Coordinators, sorted by cell ID for deterministic iteration.
func (tc *testCluster) allCells() []*mmokit.Cell {
	var all []*mmokit.Cell
	for _, hid := range tc.hostOrder {
		host := tc.Hosts[hid]
		if host == nil {
			continue
		}
		all = append(all, mmotest.LocalHostCells(host)...)
	}
	// Sort by cell ID string.
	sort.Slice(all, func(i, j int) bool { return all[i].MeshID() < all[j].MeshID() })
	return all
}

// resolveClusterCell looks up a cell by string ID across all hosts.
// If cellKey is empty, returns the first live cell (lexicographic order).
func (tc *testCluster) resolveClusterCell(cellKey string) *mmokit.Cell {
	cells := tc.allCells()
	if len(cells) == 0 {
		return nil
	}
	if cellKey == "" {
		return cells[0]
	}
	for _, c := range cells {
		if string(c.MeshID()) == cellKey {
			return c
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Test
// ---------------------------------------------------------------------------

func TestE2EMeshSplitMergeWithBotTraffic(t *testing.T) {
	if testing.Short() {
		t.Skip("mesh e2e test; skipped in -short mode")
	}

	cluster := buildTestCluster(t)

	// Phase 1: spawn 60 bots in cell 0_0.
	const botCount = 60
	parent := mmokit.CellID{X: 0, Y: 0}
	spawned := spawnBotsForTest(t, cluster, parent, botCount)
	t.Logf("phase 1: spawned %d bots in %s (netIDs=%v)",
		len(spawned), parent.MeshID(), summariseIDs(spawned))
	if len(spawned) != botCount {
		t.Fatalf("expected to spawn %d bots, got %d", botCount, len(spawned))
	}

	// Phase 2: baseline wander so some bots cross natural cell boundaries.
	wanderAndAssert(t, cluster, 3*time.Second, spawned, "baseline")

	// Phase 3: split 0_0 into four depth-1 children.
	mustSplit(t, cluster, parent)
	wanderAndAssert(t, cluster, 3*time.Second, spawned, "post-split-0_0")

	// Phase 4: merge the four children back into 0_0.
	mustMerge(t, cluster, parent.Children()[0])
	wanderAndAssert(t, cluster, 3*time.Second, spawned, "post-merge-0_0")

	// Phase 5: split a different quadrant to cover rendezvous asymmetry.
	other := mmokit.CellID{X: 1, Y: 0}
	mustSplit(t, cluster, other)
	wanderAndAssert(t, cluster, 3*time.Second, spawned, "post-split-1_0")

	// Phase 6: merge back.
	mustMerge(t, cluster, other.Children()[0])
	wanderAndAssert(t, cluster, 3*time.Second, spawned, "post-merge-1_0")

	// Phase 7: re-split 0_0 right on the heels of a merge to stress the
	// cooldown-bypass + repeated-transition paths.
	mustSplit(t, cluster, parent)
	wanderAndAssert(t, cluster, 3*time.Second, spawned, "post-resplit-0_0")

	// Final invariants.
	assertNoStrandedReplicas(t, cluster, "final")
	assertBorderTrafficWasLive(t, cluster)
}

// ---------------------------------------------------------------------------
// Process setup
// ---------------------------------------------------------------------------

const (
	hostA = "test-node-0"
	hostB = "test-node-3"
)

// cellLayout is the explicit 2-2 cell assignment for the 2x2 grid.
// cell_0_0 + cell_1_0 → test-node-0; cell_0_1 + cell_1_1 → test-node-3.
var cellLayout = map[string]string{
	"cell_0_0": hostA,
	"cell_1_0": hostA,
	"cell_0_1": hostB,
	"cell_1_1": hostB,
}

// buildTestCluster constructs a coord-role + 2 host-role Coordinators
// connected via real gRPC MeshControl. Each host-role process has the full
// 4node-basic system set + World registered. Cells are seeded explicitly
// (bypassing the 5-second settle window). Returns a testCluster whose
// Coord + Hosts fields are ready for use.
// registerNodeProtocol applies the registrations every process in the cluster
// must agree on. See the note in buildTestCluster: kinds are protocol, and so
// are the systems whose Configure hooks register wire types.
func registerNodeProtocol(p *mmokit.Process) {
	mmokit.RegisterKind[PlayerComponents](p, KindPlayer, "Player")
	mmokit.RegisterKind[BotComponents](p, KindBot, "Bot")
	p.AddSystem(mmokit.NewClickToMoveSystem())
	p.AddSystem(mmokit.NewPhysicsSystem())
	p.AddSystem(mmokit.NewSpatialSystem())
	p.AddSystem(mmokit.NewSystem(&BotSystem{}))
	p.AddSystem(mmokit.NewNetworkSystem())
}

func buildTestCluster(t *testing.T) *testCluster {
	t.Helper()

	// 0. One tick driver for every process. Shutdown runs with the driver
	// free-running: a host's graceful leave migrates its cells, which under
	// a driver happens only while something steps. Hosts shut down before
	// the coordinator, newest first.
	driver := mmotest.NewTickDriver(TickRate)
	var procs []*mmokit.Process
	t.Cleanup(func() {
		stop := mmotest.FreeRun(driver)
		defer stop()
		for i := len(procs) - 1; i >= 0; i-- {
			procs[i].Shutdown()
		}
	})

	// 1. Coord-role process on an ephemeral port.
	coord := mmokit.New(mmokit.Config{
		CellsX:              CellsX,
		CellsY:              CellsY,
		CellSize:            CellSize,
		Mode:                "coordinator",
		ControlListen:       "127.0.0.1:0",
		TickRate:            TickRate,
		AoIRadius:           AoIRadius,
		Headless:            true,
		ConnManager:         mmokit.NewConnManager(),
		Logger:              mmokit.NewLogger(),
		DynamicPartitioning: mmokit.DisabledPartitionConfig(),
		TickDriver:          driver,
	})
	// Every process registers the same protocol, whatever its roles — the rule
	// main.go follows by registering everything on one process. The
	// coordinator now refuses a peer whose schema fingerprint disagrees, and
	// registering on the hosts alone made this harness disagree with itself.
	//
	// The systems are here for the same reason, which is less obvious: several
	// SystemDefs carry a Configure hook that registers wire types —
	// NewClickToMoveSystem installs HandleClient[MoveTargetMsg] — so in this
	// framework AddSystem is protocol as well as behaviour. Harmless on a
	// coordinator: it owns no cells, so no system ever runs.
	registerNodeProtocol(coord)
	coord.OnResolveSpawn(func(s *mmokit.PlayerSession) mmokit.Location {
		return mmokit.Location{X: CellSize * 0.85, Y: CellSize * 0.85}
	})
	coord.Build()
	procs = append(procs, coord)

	// Resolve the ephemeral control listen address from the coord.
	coordAddr := coord.ControlListenAddr()
	if coordAddr == "" {
		t.Fatal("buildTestCluster: coord has no control listener address after Build()")
	}

	// 2. One host-role process per host ID, each dialing the coord.
	hostIDs := []string{hostA, hostB}
	hosts := make(map[string]*mmokit.Process, len(hostIDs))
	for _, hid := range hostIDs {
		host := mmokit.New(mmokit.Config{
			CellsX:              CellsX,
			CellsY:              CellsY,
			CellSize:            CellSize,
			Mode:                "host",
			CoordinatorAddr:     coordAddr,
			HostID:              hid,
			TickRate:            TickRate,
			AoIRadius:           AoIRadius,
			Headless:            true,
			ConnManager:         mmokit.NewConnManager(),
			Logger:              mmokit.NewLogger(),
			DynamicPartitioning: mmokit.DisabledPartitionConfig(),
			TickDriver:          driver,
		})
		registerNodeProtocol(host)
		host.Build()
		procs = append(procs, host)
		hosts[hid] = host
	}

	// 3. Wait until both hosts have registered with the coord.
	regCtx, regCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer regCancel()
	for _, hid := range hostIDs {
		if err := mmotest.WaitForHost(regCtx, coord, hid); err != nil {
			t.Fatalf("buildTestCluster: %v", err)
		}
	}

	// 4. Bypass the 5-second settle window so the rebalance loop doesn't
	// stomp our explicit layout seeding.
	mmotest.SetSettled(coord)

	// 4b. Broadcast PeerList so all hosts learn each other's gRPC addresses
	// before we dispatch cell assignments (hosts need to know each other as
	// peers for cross-host split/merge to work).
	mmotest.BroadcastPeerList(coord)

	// 5. Dispatch cell assignments explicitly.
	sortedCells := sortedClusterKeys(cellLayout)
	for _, cellKey := range sortedCells {
		mmotest.DispatchCellAssign(coord, cellLayout[cellKey], cellKey)
	}

	// 6. Wait for every cell to land on its host-role process.
	seedCtx, seedCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer seedCancel()
	for _, cellKey := range sortedCells {
		hostCoord := hosts[cellLayout[cellKey]]
		if err := mmotest.WaitForCellOnLocalHost(seedCtx, hostCoord, cellKey); err != nil {
			t.Fatalf("buildTestCluster: seed %s -> %s: %v", cellKey, cellLayout[cellKey], err)
		}
	}

	// 6b. Broadcast a fresh PeerList with full cell-ownership now that all
	// cells have been confirmed on their hosts.
	mmotest.BroadcastPeerList(coord)

	// 7. Wait for every host's cellToHostMap to contain all 4 seeded cells.
	// The PeerList broadcast above is async — close the race before handing
	// control to the test body.
	mapCtx, mapCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer mapCancel()
	for _, hid := range hostIDs {
		if err := mmotest.WaitForCellToHostMap(mapCtx, hosts[hid], sortedCells); err != nil {
			t.Fatalf("buildTestCluster: host %s cellToHostMap: %v", hid, err)
		}
	}

	tc := &testCluster{
		Coord:     coord,
		driver:    driver,
		Hosts:     hosts,
		hostOrder: hostIDs,
	}

	// Let the game loops reach steady state before spawning bots.
	tc.advance(t, 200*time.Millisecond)

	// Verify both hosts actually own cells (sanity-check the layout seeding).
	hostCount := map[string]int{}
	for _, hid := range hostIDs {
		hostCount[hid] = len(mmotest.LocalHostCells(hosts[hid]))
	}
	for hid, n := range hostCount {
		if n == 0 {
			t.Fatalf("buildTestCluster: host %s owns 0 cells — cell assignment failed", hid)
		}
	}

	return tc
}

// sortedClusterKeys returns map keys in sorted order.
func sortedClusterKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// Bot spawn with netID capture
// ---------------------------------------------------------------------------

// spawnBotsForTest spawns bots into cell cellID and captures the resulting
// NetworkIDs. Returns the sorted slice for deterministic assertion output.
func spawnBotsForTest(t *testing.T, cluster *testCluster, cellID mmokit.CellID, count int) []uint32 {
	t.Helper()

	cell := cluster.resolveClusterCell(string(cellID.MeshID()))
	if cell == nil {
		t.Fatalf("spawnBotsForTest: no cell at %s in cluster", cellID.MeshID())
	}

	var spawned int
	mmotest.DriveUntilDone(t, cluster.driver, e2eStepPace, loopJobTimeout, func() { spawned = spawnBotsInCell(cell, count) })
	if spawned != count {
		t.Fatalf("spawnBotsInCell: got %d, want %d", spawned, count)
	}

	var netIDs []uint32
	readIdleCell(cell, func() {
		w := cell.Stage
		netMap := ecs.NewMap1[mmokit.NetworkID](w.ECSWorld())
		filter := ecs.NewFilter2[BotBehavior, mmokit.NetworkID](w.ECSWorld())
		q := filter.Query()
		for q.Next() {
			netIDs = append(netIDs, netMap.Get(q.Entity()).ID)
		}
	})
	sort.Slice(netIDs, func(i, j int) bool { return netIDs[i] < netIDs[j] })
	return netIDs
}

// ---------------------------------------------------------------------------
// Split / merge drivers
// ---------------------------------------------------------------------------

// settleAfterTransition is the game time run after a split/merge commit to
// let in-flight handoffs land, cell game loops drain their inboxes, and
// TransferCooldowns tick down before the next assertion.
const settleAfterTransition = 2 * time.Second

// conservationBudget is how long, in wall time, the cluster gets to converge
// on every bot being Live on exactly one cell after a topology change, and
// strandedReplicaBudget the same for every replica's source being real. Wall
// time, not ticks: what they wait for includes handoffs and border frames
// crossing real gRPC. Generous on purpose: exceeding one is a real failure,
// so the cost of a large value is only a slower red, while the cost of a
// small one is a flaky green.
const (
	conservationBudget    = 8 * time.Second
	strandedReplicaBudget = 5 * time.Second
)

// e2eStepPace is the wall-clock floor between two steps the test paces: 25
// times the 50 ms tick. The two-tick handoff lead (HandoffLeadTicks) then
// still leaves 4 ms of real time for a cross-host handoff, and one arriving
// later commits late rather than being lost.
const e2eStepPace = 2 * time.Millisecond

// loopJobTimeout and transitionTimeout bound, in wall time, a driven wait on
// a loop job and on a split or merge. transitionTimeout sits above the
// transfer's own 5 s deadlines, so a stuck transfer reports its own error.
const (
	loopJobTimeout    = 5 * time.Second
	transitionTimeout = 20 * time.Second
)

// advance runs dur of game time on every cell, paced.
func (tc *testCluster) advance(t *testing.T, dur time.Duration) {
	t.Helper()
	mmotest.Advance(t, tc.driver, int(dur/tc.driver.Period()), e2eStepPace)
}

func mustSplit(t *testing.T, cluster *testCluster, parent mmokit.CellID) {
	t.Helper()
	var err error
	mmotest.DriveUntilDone(t, cluster.driver, e2eStepPace, transitionTimeout, func() { err = cluster.Coord.SplitCell(parent, true) })
	if err != nil {
		t.Fatalf("SplitCell(%v): %v", parent, err)
	}
	cluster.advance(t, settleAfterTransition)
	t.Logf("split: %s -> children", parent.MeshID())
}

func mustMerge(t *testing.T, cluster *testCluster, child mmokit.CellID) {
	t.Helper()
	var err error
	mmotest.DriveUntilDone(t, cluster.driver, e2eStepPace, transitionTimeout, func() { err = cluster.Coord.MergeCell(child, true) })
	if err != nil {
		t.Fatalf("MergeCell(%v): %v", child, err)
	}
	cluster.advance(t, settleAfterTransition)
	t.Logf("merge: %s -> parent", child.MeshID())
}

// ---------------------------------------------------------------------------
// Wander + assert
// ---------------------------------------------------------------------------

func wanderAndAssert(
	t *testing.T,
	cluster *testCluster,
	dur time.Duration,
	spawned []uint32,
	phase string,
) {
	t.Helper()

	borderBefore := sumBorderFrames(cluster)
	cluster.advance(t, dur)

	// Poll to a DEADLINE, not for a fixed number of attempts.
	//
	// A bot mid-handoff is Ghost on the source and not yet Live on the
	// destination, and botLocations walks cells one at a time — so it is
	// legitimately counted nowhere for the duration of the transfer. The
	// property worth asserting is that the cluster CONVERGES to every bot,
	// not that it has already converged at the instant of the first sample.
	//
	// This used to be 4 attempts 120 ms apart: a 480 ms budget fixed at
	// authoring time on an unloaded machine. A cross-host handoff under the
	// race detector on a loaded CI runner exceeds it, which is what made this
	// test the repository's best-known flake — one bot of sixty missing for
	// one phase, present again by the next. A wall-clock deadline scales with
	// the machine instead of assuming one. The cluster keeps ticking, paced,
	// while it converges; each sample runs between two steps.
	var foundIn map[uint32]string
	var missing []uint32
	started := time.Now()
	steps, convergeErr := mmotest.DriveUntil(cluster.driver, e2eStepPace, conservationBudget, func() bool {
		foundIn = botLocations(cluster)
		missing = missing[:0]
		for _, id := range spawned {
			if _, ok := foundIn[id]; !ok {
				missing = append(missing, id)
			}
		}
		return len(missing) == 0
	})
	// Report the convergence wait whenever it took a step, so the margin
	// against conservationBudget is visible in a passing run instead of only
	// discovered by a red. If this starts printing seconds, the budget is
	// nearly spent and the handoff path has slowed down.
	if steps > 0 {
		t.Logf("[%s] conservation converged after %v (%d ticks, budget %v)",
			phase, time.Since(started).Round(time.Millisecond), steps, conservationBudget)
	}
	if convergeErr != nil && len(missing) == 0 {
		t.Errorf("[%s] conservation wait: %v", phase, convergeErr)
	}
	if len(missing) > 0 {
		// Say WHERE they are, not just that they are absent. "1 of 60 bots
		// missing" is what §6.7 called "needs a targeted investigation";
		// naming each one's presence turns the next red into a diagnosis:
		// a ghost or replica means a handoff slower than the budget, and
		// "nowhere" means the entity is genuinely lost.
		t.Errorf("[%s] entity conservation: %d of %d bots missing after %v. %s",
			phase, len(missing), len(spawned), conservationBudget,
			describeMissing(cluster, missing))
	}
	spawnedSet := make(map[uint32]struct{}, len(spawned))
	for _, id := range spawned {
		spawnedSet[id] = struct{}{}
	}
	var extras []uint32
	for id := range foundIn {
		if _, ok := spawnedSet[id]; !ok {
			extras = append(extras, id)
		}
	}
	if len(extras) > 0 {
		t.Errorf("[%s] unexpected bot netIDs found that were not spawned by the test: %v",
			phase, summariseIDs(extras))
	}

	borderAfter := sumBorderFrames(cluster)
	if borderAfter <= borderBefore {
		t.Errorf("[%s] border-frame counter did not advance during wander: before=%d after=%d (bots may have stopped moving across cells)",
			phase, borderBefore, borderAfter)
	}

	t.Logf("[%s] seen=%d spawned=%d border-frames-delta=%d",
		phase, len(foundIn), len(spawned), borderAfter-borderBefore)

	counts := map[string]int{}
	for _, cell := range foundIn {
		counts[cell]++
	}
	cellKeys := make([]string, 0, len(counts))
	for k := range counts {
		cellKeys = append(cellKeys, k)
	}
	sort.Strings(cellKeys)
	var distParts []string
	for _, k := range cellKeys {
		distParts = append(distParts, fmt.Sprintf("%s:%d", k, counts[k]))
	}
	t.Logf("[%s] distribution: %s", phase, strings.Join(distParts, " "))
}

// ---------------------------------------------------------------------------
// Bot location walk
// ---------------------------------------------------------------------------

// botLocations reads every cell directly; call it only between steps.
func botLocations(cluster *testCluster) map[uint32]string {
	out := map[uint32]string{}
	for _, cell := range cluster.allCells() {
		cellKey := string(cell.MeshID())
		readIdleCell(cell, func() {
			w := cell.Stage
			if w == nil {
				return
			}
			netMap := ecs.NewMap1[mmokit.NetworkID](w.ECSWorld())
			filter := ecs.NewFilter2[BotBehavior, mmokit.NetworkID](w.ECSWorld()).
				Without(ecs.C[mmokit.Ghost](), ecs.C[mmokit.Replica]())
			q := filter.Query()
			for q.Next() {
				out[netMap.Get(q.Entity()).ID] = cellKey
			}
		})
	}
	return out
}

// ---------------------------------------------------------------------------
// Stranded replica assertion
// ---------------------------------------------------------------------------

func assertNoStrandedReplicas(t *testing.T, cluster *testCluster, phase string) {
	t.Helper()

	type replicaLoc struct {
		cell        string
		sourceCell  string
		sourceNetID uint32
	}

	// Replicas follow their sources over border frames that cross real gRPC,
	// so poll to a wall-clock deadline with the cluster ticking, paced; each
	// sample runs between two steps.
	var stranded []replicaLoc
	_, err := mmotest.DriveUntil(cluster.driver, e2eStepPace, strandedReplicaBudget, func() bool {
		var replicas []replicaLoc
		realNetIDs := map[uint32]struct{}{}

		for _, cell := range cluster.allCells() {
			cellKey := string(cell.MeshID())
			readIdleCell(cell, func() {
				w := cell.Stage
				if w == nil {
					return
				}

				repMap := ecs.NewMap1[mmokit.Replica](w.ECSWorld())
				repFilter := ecs.NewFilter1[mmokit.Replica](w.ECSWorld())
				repQ := repFilter.Query()
				for repQ.Next() {
					if !repMap.HasAll(repQ.Entity()) {
						continue
					}
					rep := repMap.Get(repQ.Entity())
					replicas = append(replicas, replicaLoc{
						cell:        cellKey,
						sourceCell:  rep.SourceCellID,
						sourceNetID: rep.SourceNetID,
					})
				}

				netMap := ecs.NewMap1[mmokit.NetworkID](w.ECSWorld())
				realFilter := ecs.NewFilter1[mmokit.NetworkID](w.ECSWorld()).
					Without(ecs.C[mmokit.Ghost](), ecs.C[mmokit.Replica]())
				realQ := realFilter.Query()
				for realQ.Next() {
					if !netMap.HasAll(realQ.Entity()) {
						continue
					}
					realNetIDs[netMap.Get(realQ.Entity()).ID] = struct{}{}
				}
			})
		}

		stranded = stranded[:0]
		for _, r := range replicas {
			if _, ok := realNetIDs[r.sourceNetID]; ok {
				continue
			}
			stranded = append(stranded, r)
		}
		return len(stranded) == 0
	})
	if err != nil && len(stranded) == 0 {
		t.Errorf("[%s] stranded-replica wait: %v", phase, err)
	}

	for i, r := range stranded {
		if i >= 10 {
			t.Errorf("[%s] ...%d additional stranded replicas omitted", phase, len(stranded)-10)
			break
		}
		t.Errorf("[%s] stranded replica: cell=%s sourceCell=%s sourceNetID=%d (no real entity anywhere within %v)",
			phase, r.cell, r.sourceCell, r.sourceNetID, strandedReplicaBudget)
	}
}

// ---------------------------------------------------------------------------
// Misc helpers
// ---------------------------------------------------------------------------

// readIdleCell runs fn, which reads cell's ECS world, on the caller's
// goroutine. Call it only from the goroutine that steps the cluster's driver,
// between steps: every driven loop is idle then, and the step's completion
// orders the loop's writes before fn's reads.
func readIdleCell(cell *mmokit.Cell, fn func()) {
	fn()
}

// sumBorderFrames sums BorderFramesSent across every live cell on all hosts.
func sumBorderFrames(cluster *testCluster) uint64 {
	var total uint64
	for _, cell := range cluster.allCells() {
		if cell.Metrics == nil {
			continue
		}
		total += cell.Metrics.InterNodeSnapshot().BorderFramesSent
	}
	return total
}

// assertBorderTrafficWasLive is a final sanity check: total border frames
// sent + received across all cells must exceed a loose minimum.
func assertBorderTrafficWasLive(t *testing.T, cluster *testCluster) {
	t.Helper()
	var sent, recv uint64
	for _, cell := range cluster.allCells() {
		if cell.Metrics == nil {
			continue
		}
		snap := cell.Metrics.InterNodeSnapshot()
		sent += snap.BorderFramesSent
		recv += snap.BorderFramesRecv
	}
	total := sent + recv
	const floor = 100
	if total < floor {
		t.Errorf("final: border traffic too low to be real: sent=%d recv=%d total=%d (floor=%d) — did bots ever cross a boundary?",
			sent, recv, total, floor)
	} else {
		t.Logf("final: border traffic sent=%d recv=%d total=%d", sent, recv, total)
	}
}

// summariseIDs trims long netID slices for readable failure output.
func summariseIDs(ids []uint32) string {
	if len(ids) <= 8 {
		return fmt.Sprintf("%v", ids)
	}
	return fmt.Sprintf("%v...%v (len=%d)", ids[:4], ids[len(ids)-4:], len(ids))
}

// describeMissing reports where each missing netID actually is, including the
// presences botLocations deliberately filters out.
//
// A conservation failure has three very different causes and the bare count
// distinguishes none of them:
//
//   - "ghost on X" — the source has released it and the destination has not
//     yet spawned it. The handoff is slower than the budget; that is a
//     performance or budget question, not a lost entity.
//   - "replica on X" — it is only present as a border mirror, which means the
//     authoritative copy went missing while a neighbour kept mirroring it.
//   - "nowhere" — genuinely lost, and the only one of the three that is a
//     conservation bug.
//
// This exists because §6.7 recorded this test as needing "a targeted
// investigation, not a re-run", which was true precisely because the failure
// message carried no evidence.
func describeMissing(cluster *testCluster, missing []uint32) string {

	want := make(map[uint32]struct{}, len(missing))
	for _, id := range missing {
		want[id] = struct{}{}
	}
	where := make(map[uint32][]string, len(missing))

	for _, cell := range cluster.allCells() {
		cellKey := string(cell.MeshID())
		readIdleCell(cell, func() {
			w := cell.Stage
			if w == nil {
				return
			}
			world := w.ECSWorld()
			netMap := ecs.NewMap1[mmokit.NetworkID](world)
			ghostMap := ecs.NewMap1[mmokit.Ghost](world)
			repMap := ecs.NewMap1[mmokit.Replica](world)
			// No Without: the whole point is to see the presences the
			// conservation walk filters out.
			q := ecs.NewFilter1[mmokit.NetworkID](world).Query()
			defer q.Close()
			for q.Next() {
				e := q.Entity()
				id := netMap.Get(e).ID
				if _, ok := want[id]; !ok {
					continue
				}
				kind := "live"
				switch {
				case ghostMap.HasAll(e):
					kind = "ghost"
				case repMap.HasAll(e):
					kind = "replica"
				}
				where[id] = append(where[id], fmt.Sprintf("%s on %s", kind, cellKey))
			}
		})
	}

	sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
	parts := make([]string, 0, len(missing))
	for i, id := range missing {
		if i >= 8 {
			parts = append(parts, fmt.Sprintf("...and %d more", len(missing)-8))
			break
		}
		locs := where[id]
		if len(locs) == 0 {
			parts = append(parts, fmt.Sprintf("%d=NOWHERE (genuinely lost)", id))
			continue
		}
		sort.Strings(locs)
		parts = append(parts, fmt.Sprintf("%d=%s", id, strings.Join(locs, "+")))
	}
	return strings.Join(parts, "; ")
}
