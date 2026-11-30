package universe

import (
	"context"
	"fmt"
	"time"
)

// Test hooks for multi-process harnesses. mmotest wraps each Harness method
// (mmotest.WaitForHost and its siblings) so an integration test can seed a
// cell layout across separate coordinator-role and host-role processes joined
// by real MeshControl gRPC, as examples/4node-basic/mesh_e2e_test.go does.
// They read and drive the coordinator's assignmentEngine and hostRegistry,
// which no other exported API reaches, so they must live in this package.
// Production code never calls them.

// HarnessWaitForHost blocks until the named host has registered with this
// coordinator's hostRegistry, or ctx expires. Returns nil when the host is
// registered, or a context error. Only meaningful on a coord-role process.
func (c *Process) HarnessWaitForHost(ctx context.Context, hostID string) error {
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if c.hostRegistry != nil && c.hostRegistry.Get(hostID) != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("HarnessWaitForHost: host %q not registered before deadline", hostID)
		case <-tick.C:
		}
	}
}

// HarnessDispatchCellAssign sends a NetIDRangeGrant + CellAssign to the
// named host for the given cell key. Must be called on a coord-role process
// after the assignmentEngine is constructed (i.e. after Build()). The settle
// window should be bypassed (HarnessSetSettled) before calling this so the
// settle loop doesn't stomp the manual assignment.
func (c *Process) HarnessDispatchCellAssign(hostID, cellKey string) {
	if c.assignmentEngine != nil {
		c.assignmentEngine.dispatchCellAssign(hostID, cellKey)
	}
}

// HarnessBroadcastPeerList forces an immediate PeerList broadcast to all
// registered hosts. Call after all cell assignments have been dispatched so
// every host learns the full cell-ownership map. Must be called on a
// coord-role process.
func (c *Process) HarnessBroadcastPeerList() {
	if c.assignmentEngine != nil {
		c.assignmentEngine.broadcastPeerList()
	}
}

// HarnessSetSettled bypasses the 5-second settle window, marking the
// assignmentEngine as settled so the settle loop's first assignment pass does not
// stomp manually-seeded cell assignments. Call this on a coord-role process
// after all hosts have registered and before dispatching cell assignments.
func (c *Process) HarnessSetSettled() {
	if c.assignmentEngine != nil {
		c.assignmentEngine.mu.Lock()
		c.assignmentEngine.settled = true
		c.assignmentEngine.mu.Unlock()
	}
}

// HarnessWaitForCellOnLocalHost blocks until the local Host on this
// Process owns the named cell (i.e. the *Cell exists in its Cells map),
// or ctx expires. Returns nil when the cell is present. Call on a host-role
// process after the coord has dispatched CellAssign.
func (c *Process) HarnessWaitForCellOnLocalHost(ctx context.Context, cellKey string) error {
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		lh := c.localHost()
		if lh != nil && lh.CellByID(MeshCellID(cellKey)) != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("HarnessWaitForCellOnLocalHost: cell %q not present before deadline", cellKey)
		case <-tick.C:
		}
	}
}

// HarnessWaitForCellToHostMap blocks until every key in wantKeys is present
// in this process's cellToHostMap (populated by PeerList broadcasts). Call on
// a host-role process after HarnessBroadcastPeerList() fires on the coord,
// to close the async race before the test body starts sending cross-host
// messages.
func (c *Process) HarnessWaitForCellToHostMap(ctx context.Context, wantKeys []string) error {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		c.Control.mu.RLock()
		missing := 0
		for _, k := range wantKeys {
			if _, ok := c.Control.cellToHostMap[MeshCellID(k)]; !ok {
				missing++
			}
		}
		c.Control.mu.RUnlock()
		if missing == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("HarnessWaitForCellToHostMap: %d/%d cells missing before deadline", missing, len(wantKeys))
		case <-tick.C:
		}
	}
}

// HarnessLocalHostCells returns a snapshot of all *Cell instances on the
// local Host of this Process. Returns nil if this process has no local
// host. Call on a host-role process to iterate cells for assertions.
func (c *Process) HarnessLocalHostCells() []*Cell {
	lh := c.localHost()
	if lh == nil {
		return nil
	}
	lh.mu.RLock()
	out := make([]*Cell, 0, len(lh.Cells))
	for _, cell := range lh.Cells {
		out = append(out, cell)
	}
	lh.mu.RUnlock()
	return out
}
