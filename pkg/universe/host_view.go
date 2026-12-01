package universe

import (
	"sync"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
)

// hostView is the gateway's read-only view of cell ownership: the two lookups
// a login needs to address its PlayerAssignment. The gateway reads it and
// nothing else about the topology, so it does not know whether the view is
// the coordinator's own state or a copy pushed to it; Build picks the
// implementation. MOD-2.6's topology snapshot implements it in place of both.
type hostView interface {
	// HostForCell returns the ID of the host that owns cellID, or "" when
	// none does. An empty answer means the cell has no route: the gateway
	// sends nothing rather than guess.
	HostForCell(cellID MeshCellID) string
	// CellAtPosition returns the cell that owns the world point, or "" when
	// none does.
	CellAtPosition(worldX, worldY float32) MeshCellID
}

// processHostView reads ownership live from the Process the gateway shares
// with the coordinator: the `all` preset and coordinator+gateway without a
// host.
type processHostView struct {
	p *Process
}

var _ hostView = processHostView{}

// HostForCell implements hostView through Control.OwnerOf, which covers the
// host registry (remote and registered local hosts) and cellToHostMap (every
// in-process cell).
func (v processHostView) HostForCell(cellID MeshCellID) string {
	hostID, _ := v.p.Control.OwnerOf(cellID)
	return hostID
}

// CellAtPosition implements hostView: this process's own cells first, then
// every cell the control plane knows an owner for, which is the whole
// cluster on a coordinator without a host of its own.
func (v processHostView) CellAtPosition(worldX, worldY float32) MeshCellID {
	if id := v.p.CellAtPosition(worldX, worldY); id != "" {
		return MeshCellID(id)
	}
	var found MeshCellID
	cellSize := v.p.CellSize()
	v.p.Control.AllOwnedCells(func(cellKey, _ string) bool {
		if cellContains(cellKey, cellSize, worldX, worldY) {
			found = MeshCellID(cellKey)
			return false
		}
		return true
	})
	return found
}

// peerListHostView is a standalone gateway's copy of cell ownership, replaced
// whole by every PeerList the coordinator pushes (meshGatewayClient).
type peerListHostView struct {
	// baseCellSize is this process's cell geometry, used to map a world
	// point to the cell IDs in the snapshot.
	baseCellSize float32

	mu    sync.RWMutex
	cells map[MeshCellID]string // cellID -> hostID
}

var _ hostView = (*peerListHostView)(nil)

func newPeerListHostView(baseCellSize float32) *peerListHostView {
	return &peerListHostView{baseCellSize: baseCellSize}
}

// HostForCell implements hostView. It answers "" until the first PeerList.
func (v *peerListHostView) HostForCell(cellID MeshCellID) string {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.cells[cellID]
}

// CellAtPosition implements hostView by walking the snapshot and parsing each
// cell ID into its quadtree coordinate, so any split depth resolves.
func (v *peerListHostView) CellAtPosition(worldX, worldY float32) MeshCellID {
	v.mu.RLock()
	defer v.mu.RUnlock()
	for cellID := range v.cells {
		if cellContains(string(cellID), v.baseCellSize, worldX, worldY) {
			return cellID
		}
	}
	return ""
}

// applyPeerList replaces the snapshot with a PeerList's ownership table.
//
// PeerList carries the FULL cell-to-host ownership table, so the map is
// replaced rather than upserted. Otherwise cells removed by a merge (d1_*
// children collapsed back into a depth-0 parent) linger in the snapshot, and
// CellAtPosition can route a login to a cell that no longer exists.
func (v *peerListHostView) applyPeerList(cells []*meshpb.CellOwnership) {
	next := make(map[MeshCellID]string, len(cells))
	for _, co := range cells {
		next[MeshCellID(co.CellId)] = co.HostId
	}
	v.mu.Lock()
	v.cells = next
	v.mu.Unlock()
}

// cellContains reports whether the cell named cellKey (mesh form) contains
// the world point. An unparseable key contains nothing.
func cellContains(cellKey string, baseCellSize, worldX, worldY float32) bool {
	cell, err := ParseCellID(cellKey)
	if err != nil {
		return false
	}
	minX, minY, maxX, maxY := cell.WorldBounds(baseCellSize)
	return worldX >= minX && worldX < maxX && worldY >= minY && worldY < maxY
}
