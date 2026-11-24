//go:build !race

package system

import "testing"

// replAllocBudget is the steady-state allocation count of one moving tick of
// the 10x250 replication harness (newReplScaleHarness: 10 viewers, 250
// entities, all mutually visible, so 2,500 pairs).
//
// Measured 2026-11-25 (MOD-0.4): 50,073 = 20 per pair x 2,500 pairs + 73 per
// tick, the fixed 3 + V x (m + 3) of evidence-2026-11-25.md §2.3 with m = 4
// (the per-viewer visible map at E = 250). That is BenchmarkRepl's 20.01
// allocs/pair at the smaller size. Allocation counts are deterministic, so the
// budget is exact: any added allocation fails, and any removed one must lower
// it here.
//
// Lowered by MOD-3.6 (drops the writer's wireData copy: at least V per tick),
// then MOD-4.16 (≤ 0.5 per pair once the repl pipeline is the default), then
// MOD-6.13 (0 per tick in steady state). MOD-4.2 moves this test to
// internal/repl/bench.
const replAllocBudget = 50_073

// TestReplicationAllocBudget is the MOD-0.4 replication ratchet. Build-tagged
// !race because the race detector allocates.
func TestReplicationAllocBudget(t *testing.T) {
	const viewers, entities = 10, 250
	h := newReplScaleHarness(viewers, entities)
	// Tick 1: fresh Full+InitialData; tick 2: first deltas and scratch
	// growth; tick 3: steady state (as BenchmarkRepl warms up).
	for range 3 {
		h.step(true)
	}
	h.checkSteady(t, true)

	allocs := testing.AllocsPerRun(20, func() { h.step(true) })
	h.checkSteady(t, true)

	t.Logf("replication 10x250 moving: %.0f allocs/tick, %.2f allocs/pair (budget %d)",
		allocs, allocs/(viewers*entities), replAllocBudget)
	if allocs > replAllocBudget {
		t.Errorf("replication tick allocates %.0f times, budget %d: find the new allocation, or raise the budget only with the owner's sign-off", allocs, replAllocBudget)
	}
}
