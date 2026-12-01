//go:build !race

package universe

import "testing"

// TestCellLoopTopologyReadsAllocateNothing pins the cell-loop readers that
// moved onto the published snapshot: BoundarySystem's destination lookup
// (meshBridge.CellOwnerAtPos) and the owner lookups cells make while
// touching sessions (Process.HostForCellID), plus the cell registry lookup
// the bridge makes per message to a local cell (Process.CellByID, MOD-2.6b).
// None may lock-and-copy or parse a cell ID per call. Skipped under -race,
// which allocates.
func TestCellLoopTopologyReadsAllocateNothing(t *testing.T) {
	coord, _ := newSplitMergeRaceFixture(t)
	_, bridge := stableCellBridge(t, coord)
	size := coord.CellSize()
	// A point inside cell_1_0, which is not the bridge's own cell.
	x, y := 1.5*size, 0.5*size
	if got := bridge.CellOwnerAtPos(x, y); got != "cell_1_0" {
		t.Fatalf("CellOwnerAtPos = %q, want cell_1_0", got)
	}
	reads := map[string]func(){
		"CellOwnerAtPos": func() { _ = bridge.CellOwnerAtPos(x, y) },
		"HostForCellID":  func() { _ = coord.HostForCellID("cell_1_0") },
		"CellByID":       func() { _ = coord.CellByID("cell_1_0") },
		"AllOwnedCells": func() {
			coord.Control.AllOwnedCells(func(string, string) bool { return true })
		},
	}
	for name, read := range reads {
		if got := testing.AllocsPerRun(200, read); got != 0 {
			t.Errorf("%s allocates %.1f times per call, want 0", name, got)
		}
	}
}
