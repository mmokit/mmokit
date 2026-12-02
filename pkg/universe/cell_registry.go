package universe

import (
	"iter"
	"maps"
	"slices"
	"strings"
)

// cellRegistry is the set of cells this process hosts: each *Cell keyed by
// its mesh ID, and the reverse index from a cell's CellID to that key. It is
// the only code that touches the two maps (TestNoDirectCellsReaders in
// internal/archtest); every other reader goes through its methods or through
// the Process accessors below.
//
// Process.mu guards it. It has no lock of its own because the commit steps
// change it together with other Process.mu state (Hosts, the rewire
// directives) and then Control.mu's topology, in the package lock order
// Process.mu before Control.mu, and the integrity invariants read it with
// both held. Every cellRegistry method requires the caller to hold Process.mu:
// the read lock for get, keyOf, lookupCell, len, all, owners and list; the
// write lock for put, remove and takeAll. The Process accessors (CellByID,
// LocalCells, cellOwnerSnapshot, localCellKey) take the read lock themselves,
// so their callers must not hold it.
//
// The registry is not the topology: ownership of every cell in the cluster,
// local or remote, comes from the control plane's published snapshot
// (ControlPlane.OwnerOf). This holds only the *Cell values that run here.
type cellRegistry struct {
	cells     map[MeshCellID]*Cell
	cellOwner map[CellID]MeshCellID
}

func newCellRegistry() cellRegistry {
	return cellRegistry{
		cells:     make(map[MeshCellID]*Cell),
		cellOwner: make(map[CellID]MeshCellID),
	}
}

// get returns the cell registered under key. Caller holds Process.mu.
func (r *cellRegistry) get(key MeshCellID) (*Cell, bool) {
	cell, ok := r.cells[key]
	return cell, ok
}

// keyOf returns the mesh key the reverse index records for cell. Caller
// holds Process.mu.
func (r *cellRegistry) keyOf(cell CellID) (MeshCellID, bool) {
	key, ok := r.cellOwner[cell]
	return key, ok
}

// lookupCell returns the registered *Cell for cell through the reverse
// index, or nil. Caller holds Process.mu.
func (r *cellRegistry) lookupCell(cell CellID) *Cell {
	key, ok := r.cellOwner[cell]
	if !ok {
		return nil
	}
	return r.cells[key]
}

// len returns how many cells are registered. Caller holds Process.mu.
func (r *cellRegistry) len() int { return len(r.cells) }

// all yields every registered (key, cell) pair in map order. Caller holds
// Process.mu for the whole iteration.
func (r *cellRegistry) all() iter.Seq2[MeshCellID, *Cell] {
	return maps.All(r.cells)
}

// owners yields every reverse-index (CellID, key) pair in map order. Caller
// holds Process.mu for the whole iteration.
func (r *cellRegistry) owners() iter.Seq2[CellID, MeshCellID] {
	return maps.All(r.cellOwner)
}

// list returns a copy of the registered cells in map order. Caller holds
// Process.mu.
func (r *cellRegistry) list() []*Cell {
	out := make([]*Cell, 0, len(r.cells))
	for _, cell := range r.cells {
		out = append(out, cell)
	}
	return out
}

// sortCellsByMeshID sorts cells by mesh ID in place. It reads each cell's
// identity, not the registry, so it needs no lock.
func sortCellsByMeshID(cells []*Cell) {
	slices.SortFunc(cells, func(a, b *Cell) int {
		return strings.Compare(string(a.MeshID()), string(b.MeshID()))
	})
}

// put registers cell under key, with cell as its reverse-index entry. The
// key and CellID are explicit because a rename registers a cell under its
// new identity before its loop rewrites the cell's own. Caller holds
// Process.mu for writing.
func (r *cellRegistry) put(key MeshCellID, cell CellID, c *Cell) {
	r.cells[key] = c
	r.cellOwner[cell] = key
}

// remove drops key and the reverse-index entry for cell; either may be
// absent. Caller holds Process.mu for writing.
func (r *cellRegistry) remove(key MeshCellID, cell CellID) {
	delete(r.cells, key)
	delete(r.cellOwner, cell)
}

// removeIf drops key only while it still names c, and the reverse-index
// entry for cell only while it still points at key, and reports whether key
// was dropped. A host releasing or renaming its own cell uses it (MOD-2.5c):
// by then a split or merge commit may have removed the entry, and a migrate
// between two hosts in this process may have put the destination's new cell
// under the same key, which a plain remove would drop. Caller holds
// Process.mu for writing.
func (r *cellRegistry) removeIf(key MeshCellID, cell CellID, c *Cell) bool {
	if r.cells[key] != c {
		return false
	}
	delete(r.cells, key)
	if r.cellOwner[cell] == key {
		delete(r.cellOwner, cell)
	}
	return true
}

// takeAll empties the registry and returns the cells it held, for Shutdown.
// Caller holds Process.mu for writing.
func (r *cellRegistry) takeAll() []*Cell {
	out := r.list()
	clear(r.cells)
	clear(r.cellOwner)
	return out
}

// CellByID returns the cell this process hosts under the mesh-form id, or
// nil. The compiler keeps the forms apart: use cell.MeshID() for a typed
// MeshCellID. It takes Process.mu for reading, so callers must not hold it;
// split, merge and migrate commits rewrite the registry on other goroutines.
// Allocation-free, so a cell loop may call it per message.
func (c *Process) CellByID(id MeshCellID) *Cell {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cell, _ := c.hosted.get(id)
	return cell
}

// LocalCells returns the cells this process hosts, sorted by mesh ID and
// copied under Process.mu, which it takes for reading (and sorted after
// releasing it): callers must not hold it. It is the accessor for every reader outside this package. The slice is
// the caller's; the *Cell values are shared, and their Stage and Engine state
// still belongs to each cell's loop goroutine, so reach it through
// Engine.RunOnLoop. A cell in the copy can retire before the caller uses it;
// its RunOnLoop then returns engine.ErrCellStopped.
func (c *Process) LocalCells() []*Cell {
	c.mu.RLock()
	out := c.hosted.list()
	c.mu.RUnlock()
	sortCellsByMeshID(out)
	return out
}

// cellOwnerSnapshot returns a copy of the registry's reverse index taken
// under Process.mu, for readers that walk the local cell set. Callers must
// not hold Process.mu.
func (c *Process) cellOwnerSnapshot() map[CellID]MeshCellID {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return maps.Clone(c.hosted.cellOwner)
}

// localCellKey returns the mesh key the registry records for cell, read
// under Process.mu. ok is false when this process does not host cell.
// Callers must not hold Process.mu.
func (c *Process) localCellKey(cell CellID) (key MeshCellID, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.hosted.keyOf(cell)
}
