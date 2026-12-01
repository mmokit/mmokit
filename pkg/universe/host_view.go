package universe

import (
	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/internal/topo"
	"github.com/mmokit/mmokit/pkg/logger"
)

// hostView is the gateway's read-only view of cell ownership: the two lookups
// a login needs to address its PlayerAssignment. The gateway reads it and
// nothing else about the topology. Every gateway's is a peerListHostView,
// filled by the coordinator's PeerLists, the in-process gateway's included
// (MOD-2.5b).
type hostView interface {
	// HostForCell returns the ID of the host that owns cellID, or "" when
	// none does. An empty answer means the cell has no route: the gateway
	// sends nothing rather than guess.
	HostForCell(cellID MeshCellID) string
	// CellAtPosition returns the cell that owns the world point, or "" when
	// none does.
	CellAtPosition(worldX, worldY float32) MeshCellID
}

// peerListHostView is a gateway's own topology: a topo.View that every
// PeerList the coordinator pushes (meshGatewayClient) replaces whole. It is
// separate from any Process's view, so the gateway never reads coordinator
// state, and both lookups are lock-free.
type peerListHostView struct {
	// baseCellSize is this process's cell geometry, used to map a world
	// point to a cell.
	baseCellSize float32
	log          *logger.Logger

	topo topo.View
}

var _ hostView = (*peerListHostView)(nil)

func newPeerListHostView(baseCellSize float32, log *logger.Logger) *peerListHostView {
	return &peerListHostView{baseCellSize: baseCellSize, log: log}
}

// HostForCell implements hostView. It answers "" until the first PeerList.
func (v *peerListHostView) HostForCell(cellID MeshCellID) string {
	cell, _ := v.topo.Load().Lookup(string(cellID))
	return cell.Owner
}

// CellAtPosition implements hostView with one lookup per quadtree depth, so
// any split depth resolves.
func (v *peerListHostView) CellAtPosition(worldX, worldY float32) MeshCellID {
	cell, _ := v.topo.Load().CellAt(worldX, worldY, v.baseCellSize)
	return MeshCellID(cell.Mesh)
}

// applyPeerList publishes a PeerList's ownership table as the next snapshot.
//
// PeerList carries the FULL cell-to-host ownership table, so the snapshot is
// replaced rather than upserted. Otherwise cells removed by a merge (d1_*
// children collapsed back into a depth-0 parent) would linger, and
// CellAtPosition could route a login to a cell that no longer exists.
func (v *peerListHostView) applyPeerList(cells []*meshpb.CellOwnership) {
	owners := make(map[MeshCellID]string, len(cells))
	for _, co := range cells {
		owners[MeshCellID(co.CellId)] = co.HostId
	}
	s := v.topo.Publish(topoCells(owners, v.log))
	if v.log != nil {
		v.log.Log(CatMeshCell, "gateway: topology v%d (%d cells)", s.Version(), s.Len())
	}
}
