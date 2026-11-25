package system

import (
	"slices"
	"testing"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/pkg/spatial"
)

// TestFarewellExcludesViewerSelf pins AGENTS.md §7: the source cell's last
// frame for a viewer whose own entity has just handed off never lists that
// entity as exited. At the commit tick the source demotes the player to a
// continuity replica and it leaves this cell's spatial grid, so it drops out
// of the viewer's visible set like any other entity. The destination cell
// already owns that netID and sends its own fresh frame; an "exited" for it
// from the source deletes the client's entity and its interpolation ring, and
// the client renders a black screen or a visible hop until the next reset.
// A neighbour that leaves AoI on the same tick must still be reported, so
// the exclusion is proven narrow.
func TestFarewellExcludesViewerSelf(t *testing.T) {
	const selfNetID, otherNetID = uint32(100), uint32(1)
	world := ecs.NewWorld()
	grid := spatial.NewHashGrid(100)
	em := newTestEntityMapper(world)
	fw := &scriptedFrameWriter{}

	reg := NewReplicatorRegistry()
	reg.Register(&testReplicator{entityType: 0})

	self := em.spawn(0, 0, selfNetID, 0)
	other := em.spawn(100, 0, otherNetID, 0)
	grid.Register(spatial.Entry{Entity: self, X: 0, Y: 0})
	grid.Register(spatial.Entry{Entity: other, X: 100, Y: 0})

	tick := uint32(1)
	sys := NewReplicationSystem(ReplicationConfig{
		World:       world,
		SpatialGrid: grid,
		Viewers: &fixedViewerSource{viewers: []ViewerInfo{
			{ConnID: 1, Entity: self, X: 0, Y: 0},
		}},
		Frame:       fw,
		Replicators: reg,
		AoIRadius:   1000,
		GetTick:     func() uint32 { return tick },
	})

	sys.Update(0.05)
	if !sys.IsVisible(1, selfNetID) || !sys.IsVisible(1, otherNetID) {
		t.Fatal("tick 1: viewer and neighbour not both visible")
	}

	// Commit tick: the viewer's own entity hands off (it stays alive as a
	// continuity replica but leaves this cell's grid) and the neighbour
	// leaves AoI.
	grid.Deregister(self)
	grid.Deregister(other)
	tick = 2
	sys.Update(0.05)

	last := fw.frames[len(fw.frames)-1]
	if slices.Contains(last.Exited, selfNetID) {
		t.Fatalf("handoff frame Exited=%v lists the viewer's own netID %d", last.Exited, selfNetID)
	}
	if !slices.Contains(last.Exited, otherNetID) {
		t.Fatalf("handoff frame Exited=%v, want the departing neighbour %d", last.Exited, otherNetID)
	}
}
