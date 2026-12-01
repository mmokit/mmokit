package topo

import (
	"cmp"
	"fmt"
	"iter"
	"math"
	"slices"
	"sync/atomic"
)

// Snapshot is one immutable version of the topology. Every method is safe on
// any goroutine and allocates nothing. Slices it returns belong to the
// snapshot: read them, never modify them.
type Snapshot struct {
	version  uint64
	entries  []entry // sorted by ID
	index    map[CellID]int32
	byMesh   map[string]int32
	maxDepth uint8
}

type entry struct {
	Cell
	neighbors []CellID // every direction, sorted, without duplicates
	dirs      [NumDirs][]CellID
}

var emptySnapshot = &Snapshot{}

// NewSnapshot builds the snapshot of cells at version, deriving every cell's
// neighbours. A repeated ID keeps its first occurrence, as does a repeated
// non-empty Mesh name. Cells that overlap (a cell and its own ancestor) are
// kept but never neighbours of each other; Validate reports them.
func NewSnapshot(version uint64, cells []Cell) *Snapshot {
	sorted := slices.Clone(cells)
	slices.SortStableFunc(sorted, func(a, b Cell) int { return cmp.Compare(a.ID, b.ID) })
	s := &Snapshot{
		version: version,
		entries: make([]entry, 0, len(sorted)),
		index:   make(map[CellID]int32, len(sorted)),
		byMesh:  make(map[string]int32, len(sorted)),
	}
	for _, c := range sorted {
		if _, dup := s.index[c.ID]; dup {
			continue
		}
		i := int32(len(s.entries))
		s.entries = append(s.entries, entry{Cell: c})
		s.index[c.ID] = i
		if _, dup := s.byMesh[c.Mesh]; c.Mesh != "" && !dup {
			s.byMesh[c.Mesh] = i
		}
		s.maxDepth = max(s.maxDepth, c.ID.Depth())
	}
	// interior holds every proper ancestor of a present cell, so the search
	// below descends only into regions that contain a cell.
	interior := make(map[CellID]struct{}, len(s.entries))
	for i := range s.entries {
		for p, ok := s.entries[i].ID.Parent(); ok; p, ok = p.Parent() {
			if _, seen := interior[p]; seen {
				break
			}
			interior[p] = struct{}{}
		}
	}
	for i := range s.entries {
		s.linkNeighbors(&s.entries[i], interior)
	}
	return s
}

// linkNeighbors fills e's per-direction and flat neighbour lists. For each
// direction it looks at the same-size square beside e: the cell covering that
// square (the square itself or an ancestor of it) is the one neighbour that
// way; otherwise the square is subdivided and the neighbours are the
// descendants along the side facing e.
func (s *Snapshot) linkNeighbors(e *entry, interior map[CellID]struct{}) {
	x, y, d := e.ID.Unpack()
	for dir := range Dir(NumDirs) {
		dx, dy := dir.Offset()
		rx, ry := x+dx, y+dy
		covered := false
		for k := uint8(0); k <= d; k++ {
			if x>>k == rx>>k && y>>k == ry>>k {
				break // this ancestor of the square contains e itself
			}
			anc, ok := Pack(rx>>k, ry>>k, d-k)
			if !ok {
				break
			}
			if _, ok := s.index[anc]; ok {
				e.dirs[dir] = append(e.dirs[dir], anc)
				covered = true
				break
			}
		}
		if !covered {
			if r, ok := Pack(rx, ry, d); ok {
				if _, sub := interior[r]; sub {
					e.dirs[dir] = s.descend(e.dirs[dir], r, dx, dy, interior)
				}
			}
		}
		slices.Sort(e.dirs[dir])
		e.neighbors = append(e.neighbors, e.dirs[dir]...)
	}
	slices.Sort(e.neighbors)
	e.neighbors = slices.Compact(e.neighbors)
}

// descend appends the present descendants of region r that touch the cell
// lying in direction (-dx, -dy) from r.
func (s *Snapshot) descend(out []CellID, r CellID, dx, dy int32, interior map[CellID]struct{}) []CellID {
	x, y, d := r.Unpack()
	if d >= s.maxDepth {
		return out
	}
	for _, i := range sideOffsets(dx) {
		for _, j := range sideOffsets(dy) {
			child, ok := Pack(2*x+i, 2*y+j, d+1)
			if !ok {
				continue
			}
			if _, ok := s.index[child]; ok {
				out = append(out, child)
			} else if _, sub := interior[child]; sub {
				out = s.descend(out, child, dx, dy, interior)
			}
		}
	}
	return out
}

// sideOffsets returns the child offsets along one axis that face back toward
// the cell a region was entered from: the near half for a step of ±1, both
// halves for no step on that axis.
func sideOffsets(step int32) []int32 {
	switch step {
	case 1:
		return []int32{0}
	case -1:
		return []int32{1}
	default:
		return []int32{0, 1}
	}
}

// Version is the snapshot's version; a View's versions increase by one per
// publish. The empty snapshot a View holds before its first publish is 0.
func (s *Snapshot) Version() uint64 { return s.version }

// Len returns the number of cells.
func (s *Snapshot) Len() int { return len(s.entries) }

// Cell returns the cell with the given ID.
func (s *Snapshot) Cell(id CellID) (Cell, bool) {
	i, ok := s.index[id]
	if !ok {
		return Cell{}, false
	}
	return s.entries[i].Cell, true
}

// Owner returns the host that owns the cell.
func (s *Snapshot) Owner(id CellID) (string, bool) {
	c, ok := s.Cell(id)
	return c.Owner, ok
}

// Lookup returns the cell with the given mesh-form name.
func (s *Snapshot) Lookup(mesh string) (Cell, bool) {
	i, ok := s.byMesh[mesh]
	if !ok {
		return Cell{}, false
	}
	return s.entries[i].Cell, true
}

// Neighbors returns every neighbour of the cell in ID order, or nil when the
// cell is unknown.
func (s *Snapshot) Neighbors(id CellID) []CellID {
	i, ok := s.index[id]
	if !ok {
		return nil
	}
	return s.entries[i].neighbors
}

// NeighborsIn returns the cell's neighbours in one direction. A neighbour
// larger than the cell appears in every direction it borders.
func (s *Snapshot) NeighborsIn(id CellID, dir Dir) []CellID {
	i, ok := s.index[id]
	if !ok || dir >= NumDirs {
		return nil
	}
	return s.entries[i].dirs[dir]
}

// CellAt returns the cell containing the world point (worldX, worldY), where
// a base cell is baseCellSize wide and cell (X, Y) at depth d spans
// [X·size, X·size+size) on each axis with size = baseCellSize/2^d. It is the
// containment test universe.CellID.WorldBounds implies, answered with one
// lookup per depth instead of a scan.
func (s *Snapshot) CellAt(worldX, worldY, baseCellSize float32) (Cell, bool) {
	if len(s.entries) == 0 || !(baseCellSize > 0) {
		return Cell{}, false
	}
	for d := uint8(0); d <= s.maxDepth; d++ {
		size := baseCellSize / float32(uint64(1)<<d)
		x, okX := axisIndex(worldX, size)
		y, okY := axisIndex(worldY, size)
		if !okX || !okY {
			continue
		}
		id, ok := Pack(x, y, d)
		if !ok {
			continue
		}
		if i, ok := s.index[id]; ok {
			return s.entries[i].Cell, true
		}
	}
	return Cell{}, false
}

// axisIndex returns the i with i·size <= v < i·size+size, computed in float32
// exactly as the bounds test it replaces so a point on a cell edge resolves
// the same way.
func axisIndex(v, size float32) (int32, bool) {
	f := math.Floor(float64(v / size))
	if math.IsNaN(f) || f < MinCoord-1 || f > MaxCoord+1 {
		return 0, false
	}
	i := int32(f)
	if lo := float32(i) * size; v < lo {
		i--
	} else if v >= lo+size {
		i++
	}
	return i, true
}

// All yields every cell in ID order.
func (s *Snapshot) All() iter.Seq[Cell] {
	return func(yield func(Cell) bool) {
		for i := range s.entries {
			if !yield(s.entries[i].Cell) {
				return
			}
		}
	}
}

// Validate reports the first internal inconsistency: a cell without an
// owner, a neighbour that is not a cell or does not list the cell back, or
// two cells that overlap. A snapshot built from a consistent writer state
// always validates; tests and the integrity checks call it.
func (s *Snapshot) Validate() error {
	for i := range s.entries {
		e := &s.entries[i]
		if e.Owner == "" {
			return fmt.Errorf("cell %v (%q) has no owner", e.ID, e.Mesh)
		}
		for p, ok := e.ID.Parent(); ok; p, ok = p.Parent() {
			if _, overlap := s.index[p]; overlap {
				return fmt.Errorf("cell %v overlaps its ancestor %v", e.ID, p)
			}
		}
		for _, n := range e.neighbors {
			j, ok := s.index[n]
			if !ok {
				return fmt.Errorf("cell %v lists neighbour %v, which is not a cell", e.ID, n)
			}
			if _, back := slices.BinarySearch(s.entries[j].neighbors, e.ID); !back {
				return fmt.Errorf("cell %v lists neighbour %v, which does not list it back", e.ID, n)
			}
		}
	}
	return nil
}

// View holds the current Snapshot behind an atomic pointer: Load is
// lock-free, and Publish swaps in a complete new version. A process holds one
// View per topology it tracks; the zero View is ready and holds the empty
// snapshot at version 0.
type View struct {
	cur atomic.Pointer[Snapshot]
}

// Load returns the current snapshot, never nil.
func (v *View) Load() *Snapshot {
	if s := v.cur.Load(); s != nil {
		return s
	}
	return emptySnapshot
}

// Publish builds a snapshot of cells at the next version and makes it
// current. Concurrent publishers each get a distinct version and the last to
// swap wins, so a writer that needs its own state to be the one readers see
// serializes its publishes (universe does so under Control.mu).
func (v *View) Publish(cells []Cell) *Snapshot {
	for {
		old := v.cur.Load()
		next := uint64(1)
		if old != nil {
			next = old.version + 1
		}
		s := NewSnapshot(next, cells)
		if v.cur.CompareAndSwap(old, s) {
			return s
		}
	}
}
