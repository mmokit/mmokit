package universe

import (
	"slices"
	"testing"
)

// registryWith returns a cell registry holding each cell under its given key,
// indexed by the cell's own CellID, for fixtures that build a Process by hand.
func registryWith(cells map[MeshCellID]*Cell) cellRegistry {
	r := newCellRegistry()
	for key, cell := range cells {
		r.put(key, cell.CellID(), cell)
	}
	return r
}

// TestCellRegistryKeepsBothIndexes walks the registry through the commit
// steps' mutations (a create, a rename as a merge survivor's rekey does it,
// a release, Shutdown's take) and checks the two maps stay mirror images.
func TestCellRegistryKeepsBothIndexes(t *testing.T) {
	r := newCellRegistry()
	a, b := CellID{X: 0, Y: 0}, CellID{X: 1, Y: 0}
	cellA, cellB := NewCell(a.MeshID(), a), NewCell(b.MeshID(), b)
	r.put(a.MeshID(), a, cellA)
	r.put(b.MeshID(), b, cellB)

	renamed := MeshCellID("cell_renamed")
	r.remove(a.MeshID(), a)
	r.put(renamed, a, cellA)
	if got, ok := r.get(renamed); !ok || got != cellA {
		t.Fatalf("get(%s) = %v, %v; want the renamed cell", renamed, got, ok)
	}
	if _, ok := r.get(a.MeshID()); ok {
		t.Fatalf("old key %s still registered after the rename", a.MeshID())
	}
	if key, ok := r.keyOf(a); !ok || key != renamed {
		t.Fatalf("keyOf(%v) = %q, %v; want %q", a, key, ok, renamed)
	}
	if got := r.lookupCell(a); got != cellA {
		t.Fatalf("lookupCell(%v) = %v; want the renamed cell", a, got)
	}

	r.remove(b.MeshID(), b)
	if r.lookupCell(b) != nil || r.len() != 1 {
		t.Fatalf("after remove: lookupCell(%v) = %v, len %d; want nil, 1", b, r.lookupCell(b), r.len())
	}

	r.put(b.MeshID(), b, cellB)
	// The sort reads each cell's own identity, which a rename rewrites on
	// the cell's loop afterwards; cellA still reads cell_0_0 here.
	got := r.list()
	sortCellsByMeshID(got)
	if want := []*Cell{cellA, cellB}; !slices.Equal(got, want) {
		t.Fatalf("sorted list = %v, want %v", got, want)
	}
	taken := r.takeAll()
	if len(taken) != 2 || r.len() != 0 || len(r.cellOwner) != 0 {
		t.Fatalf("takeAll returned %d cells and left %d cells, %d owners; want 2, 0, 0",
			len(taken), r.len(), len(r.cellOwner))
	}
}
