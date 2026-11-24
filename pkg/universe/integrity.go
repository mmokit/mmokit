package universe

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mlange-42/ark/ecs"
	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/engine"
)

// InvariantMode controls how invariant violations are handled.
type InvariantMode uint8

const (
	// InvariantOff disables all invariant checking. Not recommended
	// outside microbenchmarks.
	InvariantOff InvariantMode = iota
	// InvariantLog records a violation via the commit log and the
	// InvariantViolations metric, then continues execution. Production
	// default — one latent inconsistency should not take down a shard.
	InvariantLog
	// InvariantPanic records the violation and then panics. Default for
	// tests and dev — fail loud at the point of violation rather than
	// chasing symptoms hours later.
	InvariantPanic
)

// Invariant is a named predicate over Process state. Check returns nil
// when the invariant holds and a descriptive error when it's been
// violated. The error's Error() value appears in the commit log and in
// any panic message, so it should identify enough of the offending state
// to be debuggable without extra logging.
type Invariant struct {
	Name  string
	Check func(c *Process) error
}

// CatInvariant is the logger category used for invariant-related output.
const CatInvariant = "integrity"

// CheckInvariants runs each invariant in order. On a violation it logs,
// records a commit-log event, bumps the metric, and — when mode is
// InvariantPanic — panics. Callers typically pass the default invariant
// set and a short context string identifying where the check fired
// (e.g. "commit 17 after apply-cell-to-host-map").
func (c *Process) CheckInvariants(invs []Invariant, contextMsg string) {
	if c.invariantMode == InvariantOff {
		return
	}
	for _, inv := range invs {
		if err := inv.Check(c); err != nil {
			msg := fmt.Sprintf("invariant %q violated during %s: %v",
				inv.Name, contextMsg, err)
			c.Log.Log(CatInvariant, "%s", msg)
			if c.commitLog != nil {
				c.commitLog.Append(CommitEvent{
					Kind:      EventInvariantViolation,
					StepIndex: -1, // not a plan step
					Step:      inv.Name,
					Success:   false,
					Error:     err.Error(),
					Context:   map[string]string{"where": contextMsg},
				})
			}
			if c.invariantMode == InvariantPanic {
				panic(msg)
			}
		}
	}
}

// invCoordMapsConsistent asserts that c.Cells and c.CellOwner are
// consistent two-way mappings: every cell present in one map must be
// resolvable in the other. Both maps are read under one c.mu.RLock, so the
// check sees them as a single commit step left them.
var invCoordMapsConsistent = Invariant{
	Name: "coord-maps-consistent",
	Check: func(c *Process) error {
		c.mu.RLock()
		defer c.mu.RUnlock()
		for key, cell := range c.Cells {
			if cell == nil {
				return fmt.Errorf("c.Cells[%q] is nil", key)
			}
			gotKey, ok := c.CellOwner[cell.CellID()]
			if !ok {
				return fmt.Errorf("c.Cells[%q] references CellID %v but c.CellOwner[%v] is missing",
					key, cell.CellID(), cell.CellID())
			}
			if gotKey != key {
				return fmt.Errorf("c.Cells[%q].Cell=%v but c.CellOwner[%v]=%q (mismatch)",
					key, cell.CellID(), cell.CellID(), gotKey)
			}
		}
		for cellID, key := range c.CellOwner {
			cell, ok := c.Cells[key]
			if !ok {
				return fmt.Errorf("c.CellOwner[%v]=%q but c.Cells[%q] is missing",
					cellID, key, key)
			}
			if cell.CellID() != cellID {
				return fmt.Errorf("c.CellOwner[%v]=%q but c.Cells[%q].Cell=%v (mismatch)",
					cellID, key, key, cell.CellID())
			}
		}
		return nil
	},
}

// invHostOwnershipMatchesCoord asserts that whenever c.CellOwner says
// host H owns cell K, the corresponding local Host struct (if H is a
// process-local host) has K in its Cells map. Remote hosts are skipped
// because the coordinator doesn't hold their internal state.
//
// Takes c.mu then Control.mu (the package order) so c.Cells and
// cellToHostMap are read together; Host.Cells is read through
// Host.CellByCellID, whose Host.mu is a leaf lock.
var invHostOwnershipMatchesCoord = Invariant{
	Name: "host-ownership-matches-coord",
	Check: func(c *Process) error {
		c.mu.RLock()
		defer c.mu.RUnlock()
		c.Control.mu.RLock()
		defer c.Control.mu.RUnlock()
		for cellKey, hostID := range c.Control.cellToHostMap {
			host, isLocal := c.Hosts[hostID]
			if !isLocal {
				continue
			}
			// Cell lookup: reverse-map cellKey -> CellID via c.Cells.
			cell, ok := c.Cells[cellKey]
			if !ok {
				return fmt.Errorf("cellToHostMap[%q]=%q but c.Cells[%q] is missing",
					cellKey, hostID, cellKey)
			}
			if host.CellByCellID(cell.CellID()) == nil {
				return fmt.Errorf("cellToHostMap[%q]=%q but host %q has no Cells entry for %v",
					cellKey, hostID, hostID, cell.CellID())
			}
		}
		return nil
	},
}

// invTopologyNeighborsOwned asserts that every cell appearing as a
// neighbor in the Topology.Neighbors map has a valid cluster-wide
// ownership entry. Catches the class of bugs where topology rewiring
// runs before ownership is registered — the merge blink we saw this
// session.
//
// Uses Control.OwnerOf, the unified cluster-wide ownership lookup
// (hostRegistry first, cellToHostMap fallback), rather than
// c.CellOwner (local-only, populated by createNode under RoleHost) so
// the check produces the same verdict on pure-coord processes (where
// ownership lives in hostRegistry), standalone hosts (where it lives
// in cellToHostMap via applyPeerList), and classic `all` processes
// (both populated). We snapshot neighbor pairs under c.mu.RLock and
// Control.mu.RLock, taken in the package order: Topology.Neighbors is
// written under Control.mu by rebuildTopologyForCell but under c.mu by the
// split and merge commit steps, so only holding both excludes every writer.
// Both are released before calling OwnerOf so the RWMutex doesn't
// deadlock on recursive-read (OwnerOf acquires Control.mu itself).
var invTopologyNeighborsOwned = Invariant{
	Name: "topology-neighbors-owned",
	Check: func(c *Process) error {
		type pair struct {
			cell, neighbor CellID
		}
		var cells []CellID
		var pairs []pair
		c.mu.RLock()
		c.Control.mu.RLock()
		for cell, neighbors := range c.Control.Topology.Neighbors {
			cells = append(cells, cell)
			for _, n := range neighbors {
				pairs = append(pairs, pair{cell: cell, neighbor: n})
			}
		}
		c.Control.mu.RUnlock()
		c.mu.RUnlock()
		for _, cell := range cells {
			key := cell.MeshID()
			if _, ok := c.Control.OwnerOf(key); !ok {
				return fmt.Errorf("Topology.Neighbors contains cell %v but Control.OwnerOf(%q) is missing",
					cell, key)
			}
		}
		for _, p := range pairs {
			nkey := p.neighbor.MeshID()
			if _, ok := c.Control.OwnerOf(nkey); !ok {
				return fmt.Errorf("Topology.Neighbors[%v] contains neighbor %v but Control.OwnerOf(%q) is missing",
					p.cell, p.neighbor, nkey)
			}
		}
		return nil
	},
}

// invSessionRouteHostLive asserts every session route points at either
// an empty HostID or a host that's currently registered. Catches stale
// routes after crashed-host cleanup.
var invSessionRouteHostLive = Invariant{
	Name: "session-route-host-live",
	Check: func(c *Process) error {
		if c.sessionRoutes == nil || c.hostRegistry == nil {
			return nil
		}
		var violation error
		c.sessionRoutes.ForEach(func(r *SessionRoute) bool {
			if r.HostID == "" {
				return true
			}
			if c.hostRegistry.Get(r.HostID) == nil {
				violation = fmt.Errorf("sessionRoutes[%v].HostID=%q but host is not registered",
					r.Key, r.HostID)
				return false
			}
			return true
		})
		return violation
	},
}

// defaultInvariants is the set ExecuteCommitPlan runs at commit entry, after
// every step, and at commit exit; Cell.requestIntegrityReassert also runs it
// after a recovered handler panic. Nothing runs it inside a step.
//
// A commit is NOT atomic with respect to these checks. ExecuteCommitPlan
// holds no lock: each step takes c.mu (and Control.mu) for its own map
// mutations and releases them before the next step runs, and other writers
// (another commit, a host's CellAssign or CellRelease, the executor's
// Receive and Abort, localHostOps.ReleaseCell on Host.Cells) are not
// excluded between steps. Each invariant only reads under the locks that
// guard what it reads, in the package order (c.mu, then Control.mu; Host.mu
// as a leaf): invCoordMapsConsistent sees both coord maps at one instant,
// invHostOwnershipMatchesCoord sees c.Cells and cellToHostMap at one instant
// but each Host.Cells entry at its own, invTopologyNeighborsOwned snapshots
// the neighbor pairs and then asks OwnerOf per cell, and
// invNoDuplicatePresencePerCell snapshots the cell set and scans each cell
// on its own loop. Two checks, or a check and the step before it, can see
// different instants. Callers must not hold c.mu or Control.mu.
//
// The executor checks after every step because each step is built to leave
// the set satisfied. A check that runs beside another commit (a re-assert
// after a recovered panic, or a second commit) can still observe that commit
// part-way through a step, for example between renameCellOnNode re-keying the
// maps and the cell's loop adopting its new identity.
//
// The set is intentionally small — each invariant is O(n) on a coord-
// level map and runs at topology-event frequency (dozens of times per
// minute at the high end), not per-tick.
var defaultInvariants = []Invariant{
	invCoordMapsConsistent,
	invHostOwnershipMatchesCoord,
	invTopologyNeighborsOwned,
	invSessionRouteHostLive,
	invNoDuplicatePresencePerCell,
}

// invNoDuplicatePresencePerCell asserts that within each cell, no netID
// has more than one non-replica/non-ghost ECS entry. Replicas and ghosts
// are by design duplicates of a live entity living on another cell — they
// share the live netID intentionally for AoI rendering — so they must be
// excluded from this check. The invariant catches the real bug: two
// authoritative (live) entities with the same netID on the same cell,
// which would indicate a spawn path bypassed the netIDIndex.
//
// The per-cell ECS scan runs on each cell's own game-loop goroutine via
// RunOnLoop. Iterating a cell's world from the orchestrator goroutine while
// the cell's loop is concurrently writing (e.g. DemoteLiveToReplica adding
// a Replica component during a handoff commit) trips Ark's world-lock
// guard: the orchestrator's open Query holds a lock bit, and the loop's
// next Add panics with "cannot modify a locked world". RunOnLoop serializes
// the scan against the loop's own writes — same goroutine, no race.
var invNoDuplicatePresencePerCell = Invariant{
	Name: "no-duplicate-presence-per-cell",
	Check: func(c *Process) error {
		for _, cell := range c.CellsSnapshot() {
			cellKey := cell.MeshID()
			if cell.Stage == nil || cell.Stage.netIDIdx == nil {
				continue
			}
			netIDMap := cell.Stage.netIDMap
			seen := make(map[uint32]int)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			runErr := cell.Engine.RunOnLoop(ctx, func() error {
				filter := ecs.NewFilter1[component.NetworkID](cell.Stage.eng.ECS).
					Without(ecs.C[component.Ghost](), ecs.C[component.Replica]())
				q := filter.Query()
				defer q.Close()
				for q.Next() {
					e := q.Entity()
					if !netIDMap.HasAll(e) {
						continue
					}
					id := netIDMap.Get(e).ID
					seen[id]++
				}
				return nil
			})
			cancel()
			if errors.Is(runErr, engine.ErrLoopStopped) {
				// The cell retired between CellsSnapshot and the
				// scan. An unscannable cell is not a duplicate-presence
				// violation, and under InvariantPanic calling it one would
				// take the process down for an ordinary shutdown race.
				continue
			}
			if runErr != nil {
				return fmt.Errorf("cell %q: scan failed: %w", cellKey, runErr)
			}
			for id, count := range seen {
				if count > 1 {
					return fmt.Errorf("cell %q: netID %d has %d ECS entries",
						cellKey, id, count)
				}
			}
		}
		return nil
	},
}
