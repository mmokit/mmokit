package universe

import (
	"testing"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/pkg/component"
)

// TestDilatedDestinationCommitsOnFirstStepAtOrAfterCommitSlot is ADR-0003
// rule 7 with a dilated destination (MOD-3.3; endstate §18, "Dilation and
// handoff"). Commit-tick handoff is specified in slots, and a destination that
// is itself dilated can skip the commit slot: it never steps on it. The first
// step at or after the commit slot is authoritative, so the promote must land
// on that step, never wait for the exact slot (it would never come) and never
// fire on an earlier step.
//
// A driven one-cell process holds a pending promote for commit slot C. Its
// next step, in slot C-1, must not commit. The driver then skips C and the
// two slots after it, as an overrunning loop would (TickDriver.Skip), so the
// cell's next step runs in slot C+3: the promote commits there, the step's
// slot (Engine.StepSlot) is past C, and the cell has counted the three slots
// it skipped.
func TestDilatedDestinationCommitsOnFirstStepAtOrAfterCommitSlot(t *testing.T) {
	fx := newColocatedFixture(t, FixtureConfig{CellsX: 1, CellsY: 1, CellSize: 1024, Driven: true})
	d := fx.Driver()
	cell := fx.AnyCell("cell_0_0")
	if cell == nil {
		t.Fatal("fixture has no cell_0_0")
	}

	const netID = 77
	live := func() bool {
		_, pres, ok := cell.Stage.LookupNetID(netID)
		return ok && pres == PresenceLive
	}

	// Queue the promote on the cell's loop, for the slot two after the
	// current step's: the next step runs one slot short of it.
	var commit uint64
	if err := runOnLoop(t, cell, func() error {
		world := cell.Engine.ECS
		temp := world.NewEntity()
		ecs.NewMap1[component.Position](world).Add(temp, &component.Position{X: 50, Y: 60})
		ecs.NewMap1[component.Velocity](world).Add(temp, &component.Velocity{})
		ecs.NewMap1[component.NetworkID](world).Add(temp, &component.NetworkID{ID: netID, Epoch: 2})
		ecs.NewMap1[component.EntityKind](world).Add(temp, &component.EntityKind{Type: 1})
		ecs.NewMap1[component.Collider](world).Add(temp, &component.Collider{Radius: 4})
		ecs.NewMap1[component.Rotation](world).Add(temp, &component.Rotation{})
		ecs.NewMap1[component.CellCoord](world).Add(temp, &component.CellCoord{})
		blob, err := cell.Stage.SerializeEntity(temp)
		if err != nil {
			return err
		}
		world.RemoveEntity(temp)
		commit = cell.Engine.StepSlot() + 2
		if cell.pendingPromotes == nil {
			cell.pendingPromotes = make(map[uint64][]pendingPromote)
		}
		cell.pendingPromotes[commit] = append(cell.pendingPromotes[commit],
			pendingPromote{netID: netID, epoch: 2, transferBlob: blob})
		return nil
	}); err != nil {
		t.Fatalf("queue the promote: %v", err)
	}
	skippedBefore := cell.Engine.Metrics.Snapshot().Tick.SlotsSkipped

	// Between steps the driver's clock stays on the slot of the step just
	// taken, which is what StepSlot reads off the loop.
	if err := d.Step(); err != nil {
		t.Fatalf("step: %v", err)
	}
	slot := cell.Engine.StepSlot()
	if slot >= commit {
		t.Fatalf("the step after queueing ran in slot %d, at or past the commit slot %d", slot, commit)
	}
	if live() {
		t.Fatalf("promote committed on a step in slot %d, before the commit slot %d", slot, commit)
	}

	// The destination overruns the commit slot: it never steps on it.
	const skip = 3
	d.Skip(skip)
	if err := d.Step(); err != nil {
		t.Fatalf("step: %v", err)
	}
	if !live() {
		t.Fatalf("a destination that skipped commit slot %d did not commit on its first step after it", commit)
	}
	slot = cell.Engine.StepSlot()
	if slot < commit+skip {
		t.Errorf("the dilated step ran in slot %d, want %d", slot, commit+skip)
	}
	if got := cell.Engine.Metrics.Snapshot().Tick.SlotsSkipped - skippedBefore; got != skip {
		t.Errorf("the destination counted %d skipped slots, want %d", got, skip)
	}
	t.Logf("commit slot %d; the destination stepped past it to slot %d", commit, slot)
}
