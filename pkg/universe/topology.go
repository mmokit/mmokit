// topology.go — the bridge between universe's cell IDs and the topo
// package's packed snapshot (MOD-2.6a).

package universe

import (
	"github.com/mmokit/mmokit/internal/topo"
	"github.com/mmokit/mmokit/pkg/logger"
)

// key returns the packed topo ID of c. ok is false when a coordinate is out
// of topo's range; such a cell cannot be part of a snapshot.
func (c CellID) key() (topo.CellID, bool) {
	return topo.Pack(c.X, c.Y, c.Depth)
}

// cellFromKey is the inverse of CellID.key.
func cellFromKey(k topo.CellID) CellID {
	x, y, d := k.Unpack()
	return CellID{X: x, Y: y, Depth: d}
}

// topoCells turns a mesh-form ownership table (a PeerList's, or the
// ControlPlane's merged view) into snapshot cells. An entry whose key does
// not parse, falls outside topo's range, or names no host is logged and
// skipped: it cannot route anything.
func topoCells(owners map[MeshCellID]string, log *logger.Logger) []topo.Cell {
	out := make([]topo.Cell, 0, len(owners))
	for mesh, host := range owners {
		id, ok := topoKey(mesh)
		if !ok || host == "" {
			if log != nil {
				log.Log(CatMeshCell, "topology: skipping cell %q (host %q): not a routable cell ID", mesh, host)
			}
			continue
		}
		out = append(out, topo.Cell{ID: id, Mesh: string(mesh), Owner: host})
	}
	return out
}

// topoKey parses a mesh-form cell ID into its packed key.
func topoKey(mesh MeshCellID) (topo.CellID, bool) {
	cell, err := ParseCellID(string(mesh))
	if err != nil {
		return 0, false
	}
	return cell.key()
}
