package universe

import (
	"testing"
	"time"
)

// TestSplitNeighborsShareADirection pins that neighbour state is keyed by
// cell, never by direction. After cell_1_0 splits, two of its children both
// lie east of cell_0_0. A map keyed by direction keeps one of them: cell_0_0
// then sends border frames and boundary handoffs to half its east edge only,
// and entities near the other half vanish for its viewers.
func TestSplitNeighborsShareADirection(t *testing.T) {
	const cellSize = float32(1024)
	fx := newColocatedFixture(t, FixtureConfig{CellsX: 2, CellsY: 1, CellSize: cellSize})
	coord := fx.Coord()
	if err := coord.SplitCell(CellID{X: 1, Y: 0}, true); err != nil {
		t.Fatalf("SplitCell: %v", err)
	}
	west := fx.AnyCell("cell_0_0")
	if west == nil {
		t.Fatal("cell_0_0 missing")
	}

	// The children touching cell_0_0's east edge: both in direction (1, 0).
	east := map[MeshCellID]bool{}
	for _, child := range (CellID{X: 1, Y: 0}).Children() {
		minX, _, _, _ := child.WorldBounds(cellSize)
		dx, dy := CellDirection(west.CellID(), child, cellSize)
		if minX == cellSize && dx == 1 && dy == 0 {
			east[child.MeshID()] = true
		}
	}
	if len(east) != 2 {
		t.Fatalf("expected two children on cell_0_0's east edge, got %v", east)
	}

	// Rewire directives apply at cell_0_0's next tick boundary.
	deadline := time.Now().Add(3 * time.Second)
	for {
		missing := 0
		execOnLoop(t, west, func() {
			for id := range east {
				if west.Neighbors[id] == nil {
					missing++
				}
			}
		})
		if missing == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cell_0_0.Neighbors lacks %d of its east children %v", missing, east)
		}
		time.Sleep(10 * time.Millisecond)
	}

	var bridge *cellBridge
	switch b := west.Bridge.(type) {
	case *cellBridge:
		bridge = b
	case *grpcBridge:
		bridge = b.local
	default:
		t.Fatalf("unexpected bridge type %T", west.Bridge)
	}
	viewersEast := map[MeshCellID]bool{}
	execOnLoop(t, west, func() {
		d := bridge.ensureBorderDispatcher()
		if d == nil {
			return
		}
		for _, v := range d.neighbors {
			if v.dirDX == 1 && v.dirDY == 0 {
				viewersEast[v.cellID] = true
			}
		}
	})
	for id := range east {
		if !viewersEast[id] {
			t.Errorf("border dispatcher has no viewer for east neighbour %s (east viewers: %v)", id, viewersEast)
		}
	}
}
