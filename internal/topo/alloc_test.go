//go:build !race

package topo

import "testing"

// TestTopologySnapshotReadsAllocateNothing pins the contract cell loops rely
// on: every read a loop makes (owner, mesh lookup, neighbours, the cell at a
// point, iteration) costs no allocation, so topology reads never feed the
// garbage collector from a tick. Skipped under -race, which allocates.
func TestTopologySnapshotReadsAllocateNothing(t *testing.T) {
	var v View
	v.Publish(splitGrid(t))
	center := mustPack(t, 1, 1, 0)
	child := mustPack(t, 0, 0, 1)

	reads := map[string]func(){
		"Load": func() { _ = v.Load() },
		"Owner": func() {
			if _, ok := v.Load().Owner(center); !ok {
				t.Fatal("center has no owner")
			}
		},
		"Lookup": func() {
			if _, ok := v.Load().Lookup("cell_1_1"); !ok {
				t.Fatal("cell_1_1 not found")
			}
		},
		"Neighbors": func() {
			if len(v.Load().Neighbors(child)) == 0 {
				t.Fatal("child has no neighbours")
			}
		},
		"NeighborsIn": func() { _ = v.Load().NeighborsIn(center, West) },
		"CellAt": func() {
			if _, ok := v.Load().CellAt(150, 150, 100); !ok {
				t.Fatal("no cell at (150,150)")
			}
		},
		"All": func() {
			n := 0
			for range v.Load().All() {
				n++
			}
			if n == 0 {
				t.Fatal("empty snapshot")
			}
		},
	}
	for name, read := range reads {
		if got := testing.AllocsPerRun(200, read); got != 0 {
			t.Errorf("%s allocates %.1f times per read, want 0", name, got)
		}
	}
}
