package mmotest

import (
	"context"

	"github.com/mmokit/mmokit"
)

// Multi-process harness. These seed a cell layout by hand across separate
// coordinator-role and host-role processes joined by real MeshControl gRPC,
// as examples/4node-basic/mesh_e2e_test.go does: wait for every host to
// register, SetSettled, DispatchCellAssign each cell, BroadcastPeerList, then
// wait on each host with WaitForCellOnLocalHost and WaitForCellToHostMap.

// WaitForHost blocks until hostID has registered with the coordinator-role
// process coord, or ctx expires.
func WaitForHost(ctx context.Context, coord *mmokit.Process, hostID string) error {
	return coord.HarnessWaitForHost(ctx, hostID)
}

// DispatchCellAssign makes the coordinator-role process coord send a
// NetIDRangeGrant and a CellAssign for cellKey to hostID. Call SetSettled
// first so the settle loop does not replace the manual assignment.
func DispatchCellAssign(coord *mmokit.Process, hostID, cellKey string) {
	coord.HarnessDispatchCellAssign(hostID, cellKey)
}

// BroadcastPeerList makes the coordinator-role process coord broadcast its
// PeerList to every registered host now, rather than on its next interval.
func BroadcastPeerList(coord *mmokit.Process) {
	coord.HarnessBroadcastPeerList()
}

// SetSettled ends the coordinator-role process coord's 5-second settle window
// at once, so its first assignment pass does not replace cells seeded with
// DispatchCellAssign.
func SetSettled(coord *mmokit.Process) {
	coord.HarnessSetSettled()
}

// WaitForCellOnLocalHost blocks until the host-role process host runs
// cellKey, or ctx expires.
func WaitForCellOnLocalHost(ctx context.Context, host *mmokit.Process, cellKey string) error {
	return host.HarnessWaitForCellOnLocalHost(ctx, cellKey)
}

// WaitForCellToHostMap blocks until the host-role process host knows the
// owner of every key in wantKeys from a PeerList, or ctx expires.
func WaitForCellToHostMap(ctx context.Context, host *mmokit.Process, wantKeys []string) error {
	return host.HarnessWaitForCellToHostMap(ctx, wantKeys)
}

// LocalHostCells returns a snapshot of the cells the host-role process host
// runs, or nil when it has no local host.
func LocalHostCells(host *mmokit.Process) []*mmokit.Cell {
	return host.HarnessLocalHostCells()
}
