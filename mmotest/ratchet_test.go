package mmotest

import (
	"math/rand/v2"
	"testing"

	"github.com/mmokit/mmokit"
)

// frameworkSystems is the MOD-0.5 ratchet: every framework system that runs on
// a headless stage, with its steady-state allocations per Update over
// frameworkFixture(256) and the unit that brings the count down. RunSystem's
// budget is exact, so a count that rises fails, and one that falls fails until
// the budget here is lowered to match. MOD-8.13 empties the table.
//
// Measured 2026-11-25. Every entry is at 0. The Query-ranging systems were at
// 2 until MOD-0.5 made Query.Iter loop in place: it had called a stored func
// value, so the range-over-func loop body passed to it escaped and Go
// heap-allocated the body closure and its #state variable on every Update.
//
// Not in the table:
//   - Network (NewNetworkSystem): Init reads stage.Process().ClusterClock, so it
//     needs a Process; its Update is ReplicationSystem, ratcheted with real
//     viewers by TestReplicationAllocBudget in pkg/system (MOD-0.4).
//   - Wasm (NewWasmSystem): needs a compiled guest module; MOD-1.1 deletes it.
//   - CellBoundary (pkg/universe BoundarySystem): not a SystemDef; the Process
//     appends it to every cell and the facade does not expose it.
var frameworkSystems = []struct {
	def    mmokit.SystemDef
	budget float64
	owner  string
}{
	{mmokit.NewPhysicsSystem(), 0, ""},
	{mmokit.NewLifetimeSystem(), 0, ""},
	{mmokit.NewClickToMoveSystem(), 0, ""},
	{mmokit.NewDirectionMoveSystem(), 0, ""},
	{mmokit.NewSpatialSystem(), 0, ""},
	{mmokit.NewDebugBroadcaster(), 0, ""}, // no player sessions headless, so only the idle path
}

// frameworkFixture is Movers plus the inputs the movement systems read: an
// active MoveTarget farther away than any run travels, an active
// DirectionInput, and a MoveParams speed.
func frameworkFixture(n int) Fixture {
	fx := Movers(n)
	movers := fx.Components
	fx.Components = func(rng *rand.Rand, i int) []any {
		return append(movers(rng, i),
			mmokit.MoveTarget{LocalX: 6000 + rng.Float32()*1000, LocalY: 6000 + rng.Float32()*1000, Active: true},
			mmokit.DirectionInput{X: rng.Float32()*2 - 1, Y: rng.Float32()*2 - 1, Active: true},
			mmokit.MoveParams{MaxSpeed: 50 + rng.Float32()*100},
		)
	}
	return fx
}

// TestFrameworkSystemAllocRatchet runs every frameworkSystems entry through
// RunSystem at its budget.
func TestFrameworkSystemAllocRatchet(t *testing.T) {
	for _, s := range frameworkSystems {
		t.Run(s.def.Name, func(t *testing.T) {
			if s.budget != 0 {
				t.Logf("budget %v, lowered by %s", s.budget, s.owner)
			}
			RunSystem(t, s.def, frameworkFixture(256), WithBudget(s.budget))
		})
	}
}
