package universe

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/mmokit/mmokit/pkg/coords"
)

// topoNeighbors returns cell's neighbours in c's published topology.
func topoNeighbors(c *Process, cell CellID) []CellID {
	k, ok := cell.key()
	if !ok {
		return nil
	}
	var out []CellID
	for _, n := range c.Control.topology().Neighbors(k) {
		out = append(out, cellFromKey(n))
	}
	return out
}

func newTopologyControl() *ControlPlane {
	return &ControlPlane{cellToHostMap: map[MeshCellID]string{}}
}

func cellLess(a, b CellID) int {
	if a.Depth != b.Depth {
		return int(a.Depth) - int(b.Depth)
	}
	if a.Y != b.Y {
		return int(a.Y - b.Y)
	}
	return int(a.X - b.X)
}

// TestTopologySnapshotMatchesAreAdjacent walks random splits and merges
// through the commit writer (setCellHosts) and checks every published
// neighbour list against AreAdjacent, the world-space definition the border
// dispatcher and reconcileCellNeighbors use.
func TestTopologySnapshotMatchesAreAdjacent(t *testing.T) {
	const base = coords.DefaultCellSize
	rng := rand.New(rand.NewPCG(1729, 3))
	for trial := range 40 {
		cp := newTopologyControl()
		leaves := map[CellID]bool{}
		grid := map[MeshCellID]string{}
		for y := int32(0); y < 4; y++ {
			for x := int32(0); x < 4; x++ {
				c := CellID{X: x - 1, Y: y - 1}
				leaves[c] = true
				grid[c.MeshID()] = "host-a"
			}
		}
		cp.setCellHosts(nil, grid)
		for step := range 12 {
			keys := make([]CellID, 0, len(leaves))
			for k := range leaves {
				keys = append(keys, k)
			}
			slices.SortFunc(keys, cellLess)
			target := keys[rng.IntN(len(keys))]
			siblingsPresent := target.Depth > 0
			if siblingsPresent {
				for _, s := range target.Siblings() {
					siblingsPresent = siblingsPresent && leaves[s]
				}
			}
			switch {
			case siblingsPresent && rng.IntN(3) == 0:
				parent := target.Parent()
				var remove []MeshCellID
				for _, s := range target.Siblings() {
					delete(leaves, s)
					remove = append(remove, s.MeshID())
				}
				leaves[parent] = true
				cp.setCellHosts(remove, map[MeshCellID]string{parent.MeshID(): "host-b"})
			case target.Depth < 3:
				delete(leaves, target)
				add := map[MeshCellID]string{}
				for _, ch := range target.Children() {
					leaves[ch] = true
					add[ch.MeshID()] = fmt.Sprintf("host-%d", step%3)
				}
				cp.setCellHosts([]MeshCellID{target.MeshID()}, add)
			}

			snap := cp.topology()
			if err := snap.Validate(); err != nil {
				t.Fatalf("trial %d step %d: %v", trial, step, err)
			}
			if snap.Len() != len(leaves) {
				t.Fatalf("trial %d step %d: snapshot has %d cells, want %d", trial, step, snap.Len(), len(leaves))
			}
			for a := range leaves {
				var want []CellID
				for b := range leaves {
					if AreAdjacent(a, b, base) {
						want = append(want, b)
					}
				}
				k, _ := a.key()
				var got []CellID
				for _, n := range snap.Neighbors(k) {
					got = append(got, cellFromKey(n))
				}
				slices.SortFunc(want, cellLess)
				slices.SortFunc(got, cellLess)
				if !slices.Equal(got, want) {
					t.Fatalf("trial %d step %d: neighbours of %v = %v, want %v", trial, step, a, got, want)
				}
			}
		}
	}
}

// TestPublishTopologyCommittedQuadtree pins how a publish merges
// hostRegistry into cellToHostMap: the registry wins a cell both name, but a
// registry-only cell that overlaps a mapped cell (a split parent the registry
// has not released yet) or lies inside another registry-only cell (a child a
// host reported before the commit) is left out.
func TestPublishTopologyCommittedQuadtree(t *testing.T) {
	parent := CellID{X: 0, Y: 0}
	children := parent.Children()
	other := CellID{X: 1, Y: 0}

	cp := newTopologyControl()
	cp.hostRegistry = NewHostRegistry(nil)
	cp.hostRegistry.SetOwnershipChangedCallback(cp.publishTopology)
	cp.hostRegistry.Register("host-a", "", false, false)
	cp.hostRegistry.Register("host-b", "", false, false)

	// Pre-commit: the registry knows the parent and one child a host
	// reported early; cellToHostMap knows nothing yet.
	_ = cp.hostRegistry.AssignCell("host-a", parent.MeshID())
	_ = cp.hostRegistry.AssignCell("host-b", children[0].MeshID())
	_ = cp.hostRegistry.AssignCell("host-a", other.MeshID())
	cp.setCellHosts(nil, map[MeshCellID]string{other.MeshID(): "host-stale"})
	snap := cp.topology()
	if err := snap.Validate(); err != nil {
		t.Fatalf("pre-commit: %v", err)
	}
	if h, _ := cp.OwnerOf(parent.MeshID()); h != "host-a" {
		t.Fatalf("pre-commit: parent owner %q, want host-a", h)
	}
	if _, ok := cp.OwnerOf(children[0].MeshID()); ok {
		t.Fatal("pre-commit: a child inside its registered parent was published")
	}
	if h, _ := cp.OwnerOf(other.MeshID()); h != "host-a" {
		t.Fatalf("registry must win a cell both name: owner %q", h)
	}

	// The commit flips cellToHostMap; the registry still claims the parent.
	add := map[MeshCellID]string{}
	for _, ch := range children {
		add[ch.MeshID()] = "host-b"
	}
	cp.setCellHosts([]MeshCellID{parent.MeshID()}, add)
	snap = cp.topology()
	if err := snap.Validate(); err != nil {
		t.Fatalf("post-commit: %v", err)
	}
	if _, ok := cp.OwnerOf(parent.MeshID()); ok {
		t.Fatal("post-commit: the parent still published while the registry lags")
	}
	for _, ch := range children {
		if h, _ := cp.OwnerOf(ch.MeshID()); h != "host-b" {
			t.Fatalf("post-commit: child %v owner %q, want host-b", ch, h)
		}
	}

	// The registry delta lands; nothing changes structurally.
	before := snap.Version()
	cp.hostRegistry.ReleaseCell("host-a", parent.MeshID())
	if v := cp.topology().Version(); v <= before {
		t.Fatalf("registry release did not publish: version %d after %d", v, before)
	}
	if got := cp.topology().Len(); got != 5 {
		t.Fatalf("after registry delta: %d cells, want 5", got)
	}

	// Removing a host republishes without its claims.
	cp.hostRegistry.Remove("host-a")
	if h, _ := cp.OwnerOf(other.MeshID()); h != "host-stale" {
		t.Fatalf("after Remove: owner %q, want the cellToHostMap fallback", h)
	}
}
