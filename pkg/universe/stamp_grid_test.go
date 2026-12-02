package universe

import (
	"encoding/binary"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/net"
)

// exactGrid is ADR-0003 rule 3 in math/big, independently of the code under
// test: the slot containing t (ns since the Unix epoch) at rate Hz, and the
// millisecond producer stamp of that slot's start.
func exactGrid(tNs int64, rate int) (slot, stampMs uint64) {
	// k = floor((t·N + N − 1) / 1e9): the largest k with floor(k·1e9/N) ≤ t.
	n := big.NewInt(int64(rate))
	k := new(big.Int).Mul(big.NewInt(tNs), n)
	k.Add(k, n).Sub(k, big.NewInt(1))
	k.Quo(k, big.NewInt(1e9))
	start := new(big.Int).Mul(k, big.NewInt(1e9))
	start.Quo(start, n)
	return k.Uint64(), start.Uint64() / 1e6
}

// newGridStage is one cell at rate Hz whose cluster clock reads wall time
// from the driver plus skew, the way a host whose wall clock is off by skew
// reads it.
func newGridStage(t *testing.T, cell CellID, rate int, d *engine.TickDriver, skew time.Duration) *Stage {
	t.Helper()
	cfg := engine.DefaultConfig()
	cfg.TickRate = rate
	eng := engine.New(cfg, net.NewConnManager(), logger.New())
	stage := NewStage(eng, cell, 300, nil, NewWireRegistry())
	stage.baseCellSize = 1024
	clock := NewClusterClock()
	clock.SetNowFn(func() int64 { return d.Now().Add(skew).UnixNano() })
	stage.clusterClock = clock
	return stage
}

// borderStamp walks stage's border dispatcher toward the neighbour at
// (dx, 0) for its one entity and returns the producedAtMs the encoder wrote
// into the border header, bytes [18:26].
func borderStamp(t *testing.T, stage *Stage, dx int32) uint64 {
	t.Helper()
	bd := NewBorderDispatcher(stage, nil)
	bx, by := neighborBoundaryMidpoint(stage.cell, dx, 0, stage.CellSize())
	nv := NewCellViewer("neighbor", CellViewerID("neighbor"), bx, by, nil, nil, nil, stage.CellSize())
	nv.SetDirection(dx, 0)
	got := bd.disp.Walk(nv, 5, bd.candidatesFor(nv, 5))
	if len(got.Entries) != 1 {
		t.Fatalf("cell %v: %d border entries, want 1", stage.cell, len(got.Entries))
	}
	return binary.LittleEndian.Uint64(got.Entries[0].DeltaBuf[18:26])
}

// spawnBorderEntity puts one entity inside stage's cell, 15 units from the
// edge it shares with the neighbour at (dx, 0).
func spawnBorderEntity(stage *Stage, dx int32, netID uint32) {
	world := stage.ECSWorld()
	x := stage.CellSize() - 15
	if dx < 0 {
		x = 15
	}
	e := world.NewEntity()
	ecs.NewMap1[component.Position](world).Add(e, &component.Position{X: x, Y: stage.CellSize() / 2})
	ecs.NewMap1[component.Velocity](world).Add(e, &component.Velocity{})
	ecs.NewMap1[component.NetworkID](world).Add(e, &component.NetworkID{ID: netID})
	ecs.NewMap1[component.EntityKind](world).Add(e, &component.EntityKind{Type: 1})
	ecs.NewMap1[component.Collider](world).Add(e, &component.Collider{Radius: 5})
}

// TestStampGridMatchesSlotGrid is MOD-3.1's universe exit test: ClusterTick,
// TickTime and the producer stamps derive from the one ADR-0003 slot grid,
// so two cells agree on the tick and the stamp at the same instant, and an
// authority handoff between them moves the client's stamp by exactly the
// grid's slot gap.
//
// Cell A reads the coordinator's clock; cell B is on another host whose wall
// clock runs 7 ms ahead and which synced from A's CoordTimeSync, taken
// inside a millisecond. One tick
// driver is the wall clock for both, stepped one slot at a time. At every
// step both cells must report the exact slot and the exact stamp of that
// slot's start: from ClusterTick, from TickTime, from Stage.ClusterTimeMs
// and from the border encoder's header. The handoff seam is A's stamp at
// slot k followed by B's at slot k+1, which must differ by exactly
// floor(S(k+1)/1e6) − floor(S(k)/1e6) ms, and a second of slots must span
// exactly 1000 ms of stamps. At 20 Hz the stamps are the whole-millisecond
// grid every golden was recorded on.
func TestStampGridMatchesSlotGrid(t *testing.T) {
	for _, rate := range []int{20, 30, 60, 120} {
		t.Run(fmt.Sprintf("%dHz", rate), func(t *testing.T) { testStampGrid(t, rate) })
	}
}

func testStampGrid(t *testing.T, rate int) {
	d := engine.NewTickDriver(rate, time.Unix(1_700_000_000, 0))
	src := newGridStage(t, CellID{X: 0, Y: 0}, rate, d, 0)
	dst := newGridStage(t, CellID{X: 1, Y: 0}, rate, d, 7*time.Millisecond)
	// The coordinator's CoordTimeSync, as MeshControl carries it: whole
	// milliseconds of the coordinator's cluster clock, sent one slot in, so
	// at 30, 60 and 120 Hz the sync instant is inside a millisecond.
	if err := d.Step(); err != nil {
		t.Fatal(err)
	}
	dst.clusterClock.Observe(src.clusterClock.Now(), 1)
	spawnBorderEntity(src, 1, 1)
	spawnBorderEntity(dst, -1, 2)

	stages := []*Stage{src, dst}
	var prevSrcStamp, prevWantStamp, firstStamp uint64
	steps := 3*rate + 1
	for step := 0; step < steps; step++ {
		wantSlot, wantStamp := exactGrid(d.Now().UnixNano(), rate)
		for i, s := range stages {
			clk := s.ClusterClock()
			if got := clk.ClusterTick(s.eng.SlotRate()); got != wantSlot {
				t.Fatalf("step %d cell %d: ClusterTick = %d, want slot %d", step, i, got, wantSlot)
			}
			if got := clk.TickTime(s.eng.SlotRate()); got != wantStamp {
				t.Fatalf("step %d cell %d: TickTime = %d, want the slot's start %d ms", step, i, got, wantStamp)
			}
			if got := s.ClusterTimeMs(); got != wantStamp {
				t.Fatalf("step %d cell %d: ClusterTimeMs = %d, want %d", step, i, got, wantStamp)
			}
		}
		srcStamp := borderStamp(t, src, 1)
		dstStamp := borderStamp(t, dst, -1)
		if srcStamp != wantStamp || dstStamp != wantStamp {
			t.Fatalf("step %d: border stamps src=%d dst=%d, want both %d", step, srcStamp, dstStamp, wantStamp)
		}
		if step > 0 {
			// The handoff seam: the source's last sample was stamped at the
			// previous slot, the destination's first at this one.
			if gap, want := dstStamp-prevSrcStamp, wantStamp-prevWantStamp; gap != want {
				t.Fatalf("step %d: handoff gap %d ms, want the grid's %d ms", step, gap, want)
			}
		} else {
			firstStamp = srcStamp
		}
		prevSrcStamp, prevWantStamp = srcStamp, wantStamp
		if err := d.Step(); err != nil {
			t.Fatalf("step %d: %v", step, err)
		}
	}
	if span := prevSrcStamp - firstStamp; span != 3000 {
		t.Errorf("%d slots at %d Hz span %d ms of stamps, want exactly 3000", steps-1, rate, span)
	}
}
