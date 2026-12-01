package universe

import (
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/mmokit/mmokit/internal/topo"
)

// TestTopologySnapshotConsistentDuringSplitMerge drives split and merge
// commits on a live colocated cluster while readers load the published
// topology without a lock, and checks every snapshot two ways: each one
// published (through the onPublish hook, so none slips between samples) and
// each one a reader observes. A consistent snapshot validates (owners set,
// neighbours present and symmetric, no overlap), tiles the 2x2 world exactly
// (a split's parent and children never both present, never both absent), and
// a reader's versions never go back. Run under -race for the lock-free reads.
func TestTopologySnapshotConsistentDuringSplitMerge(t *testing.T) {
	coord, _ := newSplitMergeRaceFixture(t)
	const worldCells = 4 // the fixture's 2x2 base grid

	var (
		mu        sync.Mutex
		published []*topo.Snapshot
	)
	coord.Control.mu.Lock()
	coord.Control.onPublish = func(s *topo.Snapshot) {
		mu.Lock()
		published = append(published, s)
		mu.Unlock()
	}
	coord.Control.mu.Unlock()
	start := coord.Control.topology().Version()

	stop := make(chan struct{})
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			var last uint64
			for {
				select {
				case <-stop:
					return
				default:
				}
				s := coord.Control.topology()
				if s.Version() < last {
					errs <- fmt.Errorf("reader saw version %d after %d", s.Version(), last)
					return
				}
				last = s.Version()
				if err := checkTopologySnapshot(s, worldCells); err != nil {
					errs <- fmt.Errorf("reader: %w", err)
					return
				}
				// The lock-free accessors a cell loop uses, over the same
				// snapshot generation.
				for c := range s.All() {
					if _, ok := coord.Control.OwnerOf(MeshCellID(c.Mesh)); !ok && coord.Control.topology() == s {
						errs <- fmt.Errorf("OwnerOf(%s) missed a cell of the current snapshot", c.Mesh)
						return
					}
				}
			}
		})
	}

	err := splitMergeCycles(t, coord, CellID{X: 0, Y: 0}, raceSplitMergeCycles)
	close(stop)
	wg.Wait()
	close(errs)
	if err != nil {
		t.Fatal(err)
	}
	for e := range errs {
		t.Error(e)
	}

	mu.Lock()
	defer mu.Unlock()
	// Each cycle publishes at least the split commit and the merge commit.
	if len(published) < 2*raceSplitMergeCycles {
		t.Fatalf("%d publishes over %d split/merge cycles", len(published), raceSplitMergeCycles)
	}
	prev := start
	for _, s := range published {
		if s.Version() != prev+1 {
			t.Errorf("published version %d after %d: versions must rise by one", s.Version(), prev)
		}
		prev = s.Version()
		if err := checkTopologySnapshot(s, worldCells); err != nil {
			t.Errorf("published: %v", err)
		}
	}
}

// checkTopologySnapshot validates s and checks that its cells tile exactly
// worldCells base cells: their areas, 4^-depth each, sum to worldCells.
func checkTopologySnapshot(s *topo.Snapshot, worldCells int) error {
	if err := s.Validate(); err != nil {
		return fmt.Errorf("v%d: %w", s.Version(), err)
	}
	area := 0.0
	for c := range s.All() {
		area += math.Ldexp(1, -2*int(c.ID.Depth()))
	}
	if area != float64(worldCells) {
		return fmt.Errorf("v%d: cells cover %.4f base cells, want %d (%d cells)", s.Version(), area, worldCells, s.Len())
	}
	return nil
}
