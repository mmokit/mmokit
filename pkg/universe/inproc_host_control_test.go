package universe

import (
	"testing"
	"time"
)

// TestInprocHostReleaseStopsExactlyTheReleasedCell is MOD-2.5c's exit test.
// The coordinator releases a cell on the host that ran it with CellRelease
// over that host's MeshControl stream, in-process hosts included, and the
// host's handler must stop the cell it was asked to release: not a cell the
// coordinator's commit has already put in its place, and not nothing because
// the commit already cleared the cell registry's entry.
//
// The split checks the second (the split commit removes the parent from the
// registry before the release step runs); the migrate between two in-process
// hosts checks the first (the destination's new cell is in the registry
// under the same mesh ID before the source releases its old one).
//
// Both run on the driven clock: the cell loops tick only when the test
// steps them, and every check reads a cell's loop state through its
// run-done channel rather than waiting for a loop to go quiet.
func TestInprocHostReleaseStopsExactlyTheReleasedCell(t *testing.T) {
	forEachInprocTransport(t, func(t *testing.T, transport string) {
		t.Run("split", func(t *testing.T) {
			fx := newColocatedFixture(t, FixtureConfig{CellsX: 2, CellsY: 2, CellSize: 1024, InprocTransport: transport, Driven: true})
			coord := fx.Coord()
			parent := CellID{X: 0, Y: 0}
			parentCell := coord.CellByID(parent.MeshID())
			if parentCell == nil {
				t.Fatalf("pre-split: no cell %s", parent.MeshID())
			}
			before := coord.LocalCells()

			var err error
			driveUntilDone(t, fx.Driver(), splitTimeout, func() { err = coord.SplitCell(parent, true) })
			if err != nil {
				t.Fatalf("SplitCell: %v", err)
			}

			assertLoopExits(t, parentCell)
			for _, cell := range before {
				if cell != parentCell {
					assertCellNotStopped(t, cell)
				}
			}
			after := coord.LocalCells()
			if len(after) != len(before)+3 {
				t.Fatalf("post-split: %d cells, want %d (the parent replaced by four children)", len(after), len(before)+3)
			}
			for _, cell := range after {
				if cell == parentCell {
					t.Fatalf("post-split: the released parent %s is still in the cell registry", parent.MeshID())
				}
				assertCellNotStopped(t, cell)
			}
		})

		t.Run("migrate", func(t *testing.T) {
			fx := newColocatedFixture(t, FixtureConfig{CellsX: 2, CellsY: 2, CellSize: 1024, InprocTransport: transport, Driven: true})
			coord := fx.Coord()
			const destID = "host-b"
			addInprocHost(t, coord, destID)

			src := CellID{X: 0, Y: 0}
			key := src.MeshID()
			srcCell := coord.CellByID(key)
			if srcCell == nil {
				t.Fatalf("pre-migrate: no cell %s", key)
			}
			before := coord.LocalCells()

			var req *CellTransferRequest
			var err error
			driveUntilDone(t, fx.Driver(), splitTimeout, func() {
				if req, err = coord.orchestrator.BeginMigrate(src, destID); err == nil {
					<-req.Done
				}
			})
			if err != nil {
				t.Fatalf("BeginMigrate: %v", err)
			}
			if req.Result != nil {
				t.Fatalf("migrate req=%d: %v", req.ID, req.Result)
			}

			destCell := fx.(*colocatedFixture).CellOn(destID, string(key))
			if destCell == nil || destCell == srcCell {
				t.Fatalf("post-migrate: %s has no fresh cell %s (got %p, source %p)", destID, key, destCell, srcCell)
			}
			assertLoopExits(t, srcCell)
			assertCellNotStopped(t, destCell)
			if got := coord.CellByID(key); got != destCell {
				t.Fatalf("post-migrate: the cell registry holds %p under %s, want the destination's %p", got, key, destCell)
			}
			for _, cell := range before {
				if cell != srcCell {
					assertCellNotStopped(t, cell)
				}
			}
		})
	})
}

// loopExitTimeout bounds, in wall time, the wait for a released cell's loop
// to exit. The release's HostOpAck follows Cell.Shutdown, which returns only
// once the loop has exited, so a correct release has already closed the
// channel when the commit completes; the bound is for a broken one.
const loopExitTimeout = 2 * time.Second

// assertLoopExits fails unless cell's game loop has exited, or exits within
// loopExitTimeout: a release that left it running leaves a zombie loop
// replicating beside its replacement.
func assertLoopExits(t *testing.T, cell *Cell) {
	t.Helper()
	done := cell.runDoneChan()
	if done == nil {
		t.Fatalf("cell %s never ran and was never shut down (zombie cell)", cell.MeshID())
	}
	select {
	case <-done:
	case <-time.After(loopExitTimeout):
		t.Fatalf("cell %s game loop still running %v after its release (zombie cell)", cell.MeshID(), loopExitTimeout)
	}
}

// assertCellNotStopped fails when cell has been shut down or its loop has
// exited: a release that stopped the wrong cell leaves a cell the topology
// still routes to without a loop.
func assertCellNotStopped(t *testing.T, cell *Cell) {
	t.Helper()
	cell.runMu.Lock()
	stopped := cell.stopped
	cell.runMu.Unlock()
	if stopped || cell.loopExited() {
		t.Fatalf("cell %s was shut down, but nothing released it", cell.MeshID())
	}
}

// addInprocHost adds a second cell-bearing host to a running colocated
// process, wired as Build wires its own host minus the in-memory network,
// registers it with the control plane as one of the coordinator's in-process
// hosts and connects its own MeshControl stream (connectInprocHost).
func addInprocHost(t *testing.T, coord *Process, id string) *Host {
	t.Helper()
	h := NewHost(id)
	h.Log = coord.Log
	h.coord = coord
	h.netIDAlloc = coord.netIDAlloc
	h.systemDefs = coord.systemDefs
	h.vcm = coord.vcm
	exec := newCellTransferExecutor(coord, h)
	h.executor = exec
	coord.mu.Lock()
	coord.Hosts[id] = h
	coord.hostExecutors[id] = exec
	coord.mu.Unlock()
	coord.hostRegistry.RegisterLocal(id, "", nil, false)
	if err := coord.connectInprocHost(h); err != nil {
		t.Fatalf("connectInprocHost(%s): %v", id, err)
	}
	return h
}

// TestInprocHostControlRidesMeshControl pins that a host in the
// coordinator's own process registers over the in-memory MeshControl
// listener under its own ID and that commits reach it there (MOD-2.5c): the
// coordinator holds an in-memory stream for it, its registry entry stays the
// Local one Build made, the process keeps no process-level controlClient (so
// none of the remote-host branches switch on), and a split's release
// completes through a HostOpAck. The coordinator sends it no NetIDRangeGrant,
// which would reset the allocator the two share.
func TestInprocHostControlRidesMeshControl(t *testing.T) {
	forEachInprocTransport(t, func(t *testing.T, transport string) {
		fx := newColocatedFixture(t, FixtureConfig{CellsX: 2, CellsY: 2, CellSize: 1024, InprocTransport: transport, Driven: true})
		coord := fx.Coord()
		const hostID = "host-a"
		coord.mu.RLock()
		h := coord.Hosts[hostID]
		coord.mu.RUnlock()
		if h == nil || h.control == nil || !h.control.inproc {
			t.Fatalf("host %s has no in-process control client", hostID)
		}
		if coord.controlClient != nil {
			t.Fatal("the all preset set Process.controlClient: remote-host branches are on")
		}
		if h.control.clusterClock != nil {
			t.Fatal("the in-process host's client observes a cluster clock: it would sync the coordinator's clock to itself")
		}

		srv := coord.controlServer
		srv.mu.RLock()
		cs := srv.streams[hostID]
		srv.mu.RUnlock()
		if cs == nil {
			t.Fatalf("the coordinator holds no control stream for its host %q", hostID)
		}
		if !inprocControlPeer(cs.stream.Context()) {
			t.Fatal("the host's control stream did not arrive on the in-memory listener")
		}
		if reg := coord.hostRegistry.Get(hostID); reg == nil || !reg.Local {
			t.Fatalf("hostRegistry[%s] = %+v, want the Local entry Build registered", hostID, reg)
		}

		ops := coord.Control.nextHostOpID.Load()
		var err error
		driveUntilDone(t, fx.Driver(), splitTimeout, func() { err = coord.SplitCell(CellID{X: 1, Y: 1}, true) })
		if err != nil {
			t.Fatalf("SplitCell: %v", err)
		}
		if coord.Control.nextHostOpID.Load() == ops {
			t.Fatal("the split released its parent without a host op on the control stream")
		}

		coord.assignmentEngine.dispatchCellAssign(hostID, string(CellID{X: 0, Y: 0}.MeshID()))
		coord.assignmentEngine.mu.Lock()
		granted := coord.assignmentEngine.nextNetIDStart
		coord.assignmentEngine.mu.Unlock()
		if granted != 0 {
			t.Fatalf("the coordinator drew a NetIDRangeGrant (next start %d) for its own host", granted)
		}
	})
}
