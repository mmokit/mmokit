//go:build !race

package universe

import (
	"testing"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/pkg/component"
)

// TestEntityCounter_NoAllocsAndSameCounts pins MOD-0.25: the per-tick entity
// counter built four Ark filters and walked every entity on every tick, which
// allocated and blocked the zero-alloc cell-loop gate (MOD-0.4). It must report
// the same four numbers without allocating. Build-tagged !race because the
// race detector allocates.
func TestEntityCounter_NoAllocsAndSameCounts(t *testing.T) {
	w := ecs.NewWorld()
	nid := ecs.NewMap1[component.NetworkID](w)
	conn := ecs.NewMap2[component.NetworkID, component.PlayerConn](w)
	replica := ecs.NewMap2[component.NetworkID, component.Replica](w)
	ghost := ecs.NewMap2[component.NetworkID, component.Ghost](w)
	connReplica := ecs.NewMap3[component.NetworkID, component.PlayerConn, component.Replica](w)
	bare := ecs.NewMap1[component.Position](w)

	for i := range 7 {
		nid.NewEntity(&component.NetworkID{ID: uint32(i + 1)})
	}
	for i := range 3 {
		conn.NewEntity(&component.NetworkID{ID: uint32(100 + i)}, &component.PlayerConn{ConnID: uint32(i + 1)})
	}
	for i := range 5 {
		replica.NewEntity(&component.NetworkID{ID: uint32(200 + i)}, &component.Replica{})
	}
	for i := range 2 {
		ghost.NewEntity(&component.NetworkID{ID: uint32(300 + i)}, &component.Ghost{})
	}
	connReplica.NewEntity(&component.NetworkID{ID: 400}, &component.PlayerConn{ConnID: 9}, &component.Replica{})
	bare.NewEntity(&component.Position{})

	count := makeEntityCounter(w)
	real, rep, gh, connected := count()
	// real: NetworkID, not Replica, not Ghost = 7 plain + 3 connected.
	// replica: 5 + the connected replica. ghost: 2.
	// connected: PlayerConn + NetworkID, not Replica, not Ghost = 3.
	if real != 10 || rep != 6 || gh != 2 || connected != 3 {
		t.Fatalf("counts = (real %d, replica %d, ghost %d, connected %d), want (10, 6, 2, 3)", real, rep, gh, connected)
	}

	if allocs := testing.AllocsPerRun(100, func() { count() }); allocs != 0 {
		t.Errorf("entity counter allocates %v times per call, want 0", allocs)
	}
}
