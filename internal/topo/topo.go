// Package topo is the cluster topology as an immutable, versioned snapshot:
// every known cell, the host that owns it, and its neighbours per direction.
//
// A writer builds a complete Snapshot and swaps it into a View through an
// atomic pointer; readers Load the current one and read it without a lock or
// an allocation (TestTopologySnapshotReadsAllocateNothing). A reader therefore
// never sees a half-applied change: a split's children and its neighbours'
// rewired lists arrive in one swap.
//
// Neighbours are derived from the cell set, never stored separately. The cells
// form a quadtree over a grid of base cells: a cell at depth d covers 1/4^d of
// a base cell, and two cells either nest or are disjoint. Two disjoint cells
// are neighbours when they touch along an edge or at a corner, the relation
// universe.AreAdjacent computes in world space. After a split several
// sub-cells share one direction, so neighbours are kept as a slice per
// direction.
//
// The package knows nothing of the text cell ID syntax (universe.ParseCellID
// stays its only parser) or of hosts beyond their IDs: the writer supplies
// each cell's mesh-form name and owner.
package topo

import "fmt"

// CellID is a quadtree cell packed into a uint64: the depth in the top
// depthBits bits, then Y and X as coordBits-bit two's-complement integers.
// Pack is the only constructor.
type CellID uint64

const (
	coordBits = 29
	depthBits = 64 - 2*coordBits
	coordMask = 1<<coordBits - 1

	// MaxDepth is the deepest quadtree level a CellID can carry.
	MaxDepth = 1<<depthBits - 1
	// MinCoord and MaxCoord bound a CellID's X and Y at any depth.
	MinCoord = -(1 << (coordBits - 1))
	MaxCoord = 1<<(coordBits-1) - 1
)

// Pack builds the CellID for quadtree coordinate (x, y) at depth. ok is false
// when a value is out of range; a caller holding a parsed wire ID must skip
// such a cell rather than alias it onto another.
func Pack(x, y int32, depth uint8) (id CellID, ok bool) {
	if depth > MaxDepth || x < MinCoord || x > MaxCoord || y < MinCoord || y > MaxCoord {
		return 0, false
	}
	return CellID(uint64(depth)<<(2*coordBits) |
		(uint64(uint32(y))&coordMask)<<coordBits |
		uint64(uint32(x))&coordMask), true
}

// X returns the cell's column at its depth.
func (c CellID) X() int32 { return signExtend(uint32(c) & coordMask) }

// Y returns the cell's row at its depth.
func (c CellID) Y() int32 { return signExtend(uint32(c>>coordBits) & coordMask) }

// Depth returns the cell's quadtree depth; 0 is a base cell.
func (c CellID) Depth() uint8 { return uint8(c >> (2 * coordBits)) }

// Unpack returns X, Y and Depth together.
func (c CellID) Unpack() (x, y int32, depth uint8) { return c.X(), c.Y(), c.Depth() }

// Contains reports whether o lies inside c: c itself or one of its
// descendants.
func (c CellID) Contains(o CellID) bool {
	cd, od := c.Depth(), o.Depth()
	if cd > od {
		return false
	}
	shift := od - cd
	return o.X()>>shift == c.X() && o.Y()>>shift == c.Y()
}

// Parent returns the cell one level up; ok is false for a base cell.
func (c CellID) Parent() (parent CellID, ok bool) {
	x, y, d := c.Unpack()
	if d == 0 {
		return 0, false
	}
	return Pack(x>>1, y>>1, d-1)
}

// String formats the cell for logs and test failures, never for the wire.
func (c CellID) String() string {
	x, y, d := c.Unpack()
	return fmt.Sprintf("d%d(%d,%d)", d, x, y)
}

func signExtend(v uint32) int32 {
	const shift = 32 - coordBits
	return int32(v<<shift) >> shift
}

// Dir is one of the eight directions from a cell to a neighbour. North is +Y.
type Dir uint8

const (
	West Dir = iota
	East
	South
	North
	SouthWest
	SouthEast
	NorthWest
	NorthEast

	// NumDirs is the number of directions.
	NumDirs = 8
)

var dirOffsets = [NumDirs][2]int32{
	West: {-1, 0}, East: {1, 0}, South: {0, -1}, North: {0, 1},
	SouthWest: {-1, -1}, SouthEast: {1, -1}, NorthWest: {-1, 1}, NorthEast: {1, 1},
}

// Offset returns the unit step (dx, dy) of the direction.
func (d Dir) Offset() (dx, dy int32) { return dirOffsets[d][0], dirOffsets[d][1] }

var dirNames = [NumDirs]string{"W", "E", "S", "N", "SW", "SE", "NW", "NE"}

func (d Dir) String() string {
	if d >= NumDirs {
		return fmt.Sprintf("Dir(%d)", uint8(d))
	}
	return dirNames[d]
}

// Cell is one cell of a snapshot: its packed ID, its mesh-form name (the
// "cell_X_Y" string the cluster addresses it by) and the ID of the host that
// owns it.
type Cell struct {
	ID    CellID
	Mesh  string
	Owner string
}
