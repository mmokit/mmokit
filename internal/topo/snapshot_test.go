package topo

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
)

func mustPack(t testing.TB, x, y int32, d uint8) CellID {
	t.Helper()
	id, ok := Pack(x, y, d)
	if !ok {
		t.Fatalf("Pack(%d, %d, %d) out of range", x, y, d)
	}
	return id
}

func meshName(id CellID) string {
	x, y, d := id.Unpack()
	if d == 0 {
		return fmt.Sprintf("cell_%d_%d", x, y)
	}
	return fmt.Sprintf("cell_d%d_%d_%d", d, x, y)
}

func cellsOf(ids []CellID) []Cell {
	out := make([]Cell, len(ids))
	for i, id := range ids {
		out[i] = Cell{ID: id, Mesh: meshName(id), Owner: fmt.Sprintf("host-%d", i%3)}
	}
	return out
}

// splitGrid is a 3x3 base grid with base cell (0,0) split into four.
func splitGrid(t testing.TB) []Cell {
	t.Helper()
	var ids []CellID
	for y := int32(0); y < 3; y++ {
		for x := int32(0); x < 3; x++ {
			if x == 0 && y == 0 {
				continue
			}
			ids = append(ids, mustPack(t, x, y, 0))
		}
	}
	for _, c := range [][2]int32{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
		ids = append(ids, mustPack(t, c[0], c[1], 1))
	}
	return cellsOf(ids)
}

func TestPackRoundTrip(t *testing.T) {
	for _, c := range []struct {
		x, y int32
		d    uint8
	}{{0, 0, 0}, {-1, -1, 0}, {MaxCoord, MinCoord, MaxDepth}, {MinCoord, MaxCoord, 3}, {12345, -678, 7}} {
		id := mustPack(t, c.x, c.y, c.d)
		if x, y, d := id.Unpack(); x != c.x || y != c.y || d != c.d {
			t.Errorf("Pack(%d,%d,%d).Unpack() = (%d,%d,%d)", c.x, c.y, c.d, x, y, d)
		}
	}
	for _, c := range []struct {
		x, y int32
		d    uint8
	}{{MaxCoord + 1, 0, 0}, {0, MinCoord - 1, 0}, {0, 0, MaxDepth + 1}} {
		if _, ok := Pack(c.x, c.y, c.d); ok {
			t.Errorf("Pack(%d,%d,%d) accepted an out-of-range value", c.x, c.y, c.d)
		}
	}
}

// adjacent is the brute-force definition: disjoint squares whose closures
// touch, compared at the finer of the two depths.
func adjacent(a, b CellID) bool {
	if a == b || a.Contains(b) || b.Contains(a) {
		return false
	}
	ax, ay, ad := a.Unpack()
	bx, by, bd := b.Unpack()
	d := max(ad, bd)
	aMinX, aMinY := int64(ax)<<(d-ad), int64(ay)<<(d-ad)
	aMaxX, aMaxY := aMinX+1<<(d-ad), aMinY+1<<(d-ad)
	bMinX, bMinY := int64(bx)<<(d-bd), int64(by)<<(d-bd)
	bMaxX, bMaxY := bMinX+1<<(d-bd), bMinY+1<<(d-bd)
	return aMinX <= bMaxX && bMinX <= aMaxX && aMinY <= bMaxY && bMinY <= aMaxY
}

// randomQuadtree starts from a w x h grid with origin (ox, oy) and splits
// random leaves up to maxDepth.
func randomQuadtree(rng *rand.Rand, w, h, ox, oy int32, splits int, maxDepth uint8) []CellID {
	leaves := map[CellID]struct{}{}
	for y := oy; y < oy+h; y++ {
		for x := ox; x < ox+w; x++ {
			id, _ := Pack(x, y, 0)
			leaves[id] = struct{}{}
		}
	}
	for range splits {
		keys := make([]CellID, 0, len(leaves))
		for k := range leaves {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		k := keys[rng.IntN(len(keys))]
		x, y, d := k.Unpack()
		if d >= maxDepth {
			continue
		}
		delete(leaves, k)
		for _, o := range [][2]int32{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
			c, _ := Pack(2*x+o[0], 2*y+o[1], d+1)
			leaves[c] = struct{}{}
		}
	}
	out := make([]CellID, 0, len(leaves))
	for k := range leaves {
		out = append(out, k)
	}
	return out
}

// TestNeighborsMatchBruteForce checks the derived neighbour lists against
// pairwise adjacency over random quadtrees, negative coordinates included, and
// that each direction's list holds exactly the neighbours lying that way.
func TestNeighborsMatchBruteForce(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	for trial := range 200 {
		ids := randomQuadtree(rng, 1+rng.Int32N(4), 1+rng.Int32N(4), rng.Int32N(5)-2, rng.Int32N(5)-2, rng.IntN(25), uint8(rng.IntN(5)))
		s := NewSnapshot(1, cellsOf(ids))
		if err := s.Validate(); err != nil {
			t.Fatalf("trial %d: %v", trial, err)
		}
		for _, a := range ids {
			var want []CellID
			for _, b := range ids {
				if adjacent(a, b) {
					want = append(want, b)
				}
			}
			slices.Sort(want)
			if got := s.Neighbors(a); !slices.Equal(got, want) {
				t.Fatalf("trial %d: Neighbors(%v) = %v, want %v", trial, a, got, want)
			}
			for dir := range Dir(NumDirs) {
				var wantDir []CellID
				for _, n := range want {
					if inDirection(a, n, dir) {
						wantDir = append(wantDir, n)
					}
				}
				if got := s.NeighborsIn(a, dir); !slices.Equal(got, wantDir) {
					t.Fatalf("trial %d: NeighborsIn(%v, %v) = %v, want %v", trial, a, dir, got, wantDir)
				}
			}
		}
	}
}

// inDirection reports whether neighbour n overlaps, with positive area, the
// square of a's size that lies one step from a in direction dir.
func inDirection(a, n CellID, dir Dir) bool {
	ax, ay, ad := a.Unpack()
	nx, ny, nd := n.Unpack()
	dx, dy := dir.Offset()
	d := max(ad, nd)
	span := func(v int32, vd uint8) (int64, int64) {
		lo := int64(v) << (d - vd)
		return lo, lo + 1<<(d-vd)
	}
	rMinX, rMaxX := span(ax+dx, ad)
	rMinY, rMaxY := span(ay+dy, ad)
	nMinX, nMaxX := span(nx, nd)
	nMinY, nMaxY := span(ny, nd)
	return nMinX < rMaxX && rMinX < nMaxX && nMinY < rMaxY && rMinY < nMaxY
}

// TestNeighborsPerDirectionAfterSplit pins the multi-neighbour rule: after a
// split, the base cell east of the split one has two sub-cells to its west.
func TestNeighborsPerDirectionAfterSplit(t *testing.T) {
	s := NewSnapshot(1, splitGrid(t))
	east := mustPack(t, 1, 0, 0)
	want := []CellID{mustPack(t, 1, 0, 1), mustPack(t, 1, 1, 1)}
	slices.Sort(want)
	if got := s.NeighborsIn(east, West); !slices.Equal(got, want) {
		t.Fatalf("NeighborsIn(%v, W) = %v, want %v", east, got, want)
	}
	// The base cell (1,1) touches the split cell's top-right child at a
	// corner only.
	diag := mustPack(t, 1, 1, 0)
	if got := s.NeighborsIn(diag, SouthWest); !slices.Equal(got, []CellID{mustPack(t, 1, 1, 1)}) {
		t.Fatalf("NeighborsIn(%v, SW) = %v", diag, got)
	}
	// A larger neighbour appears in every direction it borders.
	child := mustPack(t, 1, 1, 1)
	for _, dir := range []Dir{East, NorthEast, North} {
		if len(s.NeighborsIn(child, dir)) != 1 {
			t.Errorf("NeighborsIn(%v, %v) = %v, want one base cell", child, dir, s.NeighborsIn(child, dir))
		}
	}
}

func TestCellAtResolvesEveryDepthAndEdge(t *testing.T) {
	s := NewSnapshot(1, splitGrid(t))
	const base = 100
	for _, c := range []struct {
		x, y float32
		want string
	}{
		{10, 10, "cell_d1_0_0"},
		{50, 0, "cell_d1_1_0"}, // on the children's shared edge: the east child owns it
		{99.99, 99.99, "cell_d1_1_1"},
		{100, 0, "cell_1_0"},
		{250, 250, "cell_2_2"},
	} {
		got, ok := s.CellAt(c.x, c.y, base)
		if !ok || got.Mesh != c.want {
			t.Errorf("CellAt(%v, %v) = %q, %v; want %q", c.x, c.y, got.Mesh, ok, c.want)
		}
	}
	for _, p := range [][2]float32{{-1, 0}, {300, 0}, {0, 300}} {
		if got, ok := s.CellAt(p[0], p[1], base); ok {
			t.Errorf("CellAt(%v) = %q outside the world", p, got.Mesh)
		}
	}
}

func TestValidateReportsInconsistency(t *testing.T) {
	parent := mustPack(t, 0, 0, 0)
	child := mustPack(t, 0, 0, 1)
	if err := NewSnapshot(1, cellsOf([]CellID{parent, child})).Validate(); err == nil {
		t.Error("Validate accepted a cell overlapping its ancestor")
	}
	if err := NewSnapshot(1, []Cell{{ID: parent, Mesh: "cell_0_0"}}).Validate(); err == nil {
		t.Error("Validate accepted a cell without an owner")
	}
}

func TestLookupAndDuplicates(t *testing.T) {
	a := mustPack(t, 0, 0, 0)
	s := NewSnapshot(1, []Cell{{ID: a, Mesh: "cell_0_0", Owner: "first"}, {ID: a, Mesh: "cell_0_0", Owner: "second"}})
	if s.Len() != 1 {
		t.Fatalf("Len = %d, want 1", s.Len())
	}
	if c, ok := s.Lookup("cell_0_0"); !ok || c.Owner != "first" {
		t.Fatalf("Lookup = %+v, %v; want the first occurrence", c, ok)
	}
	if _, ok := s.Lookup("cell_9_9"); ok {
		t.Fatal("Lookup found an unknown cell")
	}
}

// TestViewPublishesMonotonicVersions publishes from several goroutines while
// readers load: every reader sees non-decreasing versions and every version
// is distinct.
func TestViewPublishesMonotonicVersions(t *testing.T) {
	var v View
	if v.Load().Version() != 0 || v.Load().Len() != 0 {
		t.Fatal("zero View does not hold the empty snapshot")
	}
	cells := splitGrid(t)
	const writers, perWriter = 4, 50
	var wg sync.WaitGroup
	stop := make(chan struct{})
	readErr := make(chan error, 1)
	go func() {
		var last uint64
		for {
			select {
			case <-stop:
				readErr <- nil
				return
			default:
			}
			s := v.Load()
			if s.Version() < last {
				readErr <- fmt.Errorf("version went back from %d to %d", last, s.Version())
				return
			}
			last = s.Version()
		}
	}()
	for range writers {
		wg.Go(func() {
			for range perWriter {
				v.Publish(cells)
			}
		})
	}
	wg.Wait()
	close(stop)
	if err := <-readErr; err != nil {
		t.Fatal(err)
	}
	if got := v.Load().Version(); got != writers*perWriter {
		t.Fatalf("final version %d, want %d", got, writers*perWriter)
	}
}
