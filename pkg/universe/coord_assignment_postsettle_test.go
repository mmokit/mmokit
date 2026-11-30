package universe

import (
	"testing"
	"time"
)

// TestPostSettleReRegistrationMovesNoLiveCell pins MOD-0.21a step 1: a host
// that registers after the settle window has closed must not take a cell
// that another live host is running. Moving a live cell is a migrate, and
// migrates go through a commit plan (rebalance.go -> BeginMigrate); the
// assignment engine only places cells that have no live owner.
//
// The precondition below proves the test is not vacuous: rendezvous over
// {alpha, beta} with alpha's current ownership as the locality input would
// hand at least one cell to beta, which is exactly what the deleted
// post-settle rendezvous rebalance did with a raw CellRelease to alpha.
func TestPostSettleReRegistrationMovesNoLiveCell(t *testing.T) {
	const cellsX, cellsY = 3, 3
	const total = cellsX * cellsY

	coord := New(Config{
		CellsX:              cellsX,
		CellsY:              cellsY,
		Mode:                "coordinator",
		ControlListen:       "127.0.0.1:0",
		Headless:            true,
		SettleWindow:        50 * time.Millisecond,
		ShutdownGracePeriod: 50 * time.Millisecond,
	})
	coord.Build()
	t.Cleanup(coord.Shutdown)
	coordAddr := coord.controlListener.Addr().String()

	newNode := func(id string) *Process {
		n := New(Config{
			CellsX:              cellsX,
			CellsY:              cellsY,
			Mode:                "host",
			CoordinatorAddr:     coordAddr,
			HostID:              id,
			Headless:            true,
			ShutdownGracePeriod: 50 * time.Millisecond,
		})
		n.Build()
		t.Cleanup(n.Shutdown)
		return n
	}

	alpha := newNode("node-alpha")
	waitFor(t, 3*time.Second, "node-alpha should own every cell after settle", func() bool {
		h := coord.hostRegistry.Get("node-alpha")
		return h != nil && len(h.OwnedCells) == total
	})
	waitFor(t, 3*time.Second, "node-alpha should run every cell locally", func() bool {
		alpha.mu.RLock()
		defer alpha.mu.RUnlock()
		return len(alpha.Cells) == total
	})

	// Non-vacuity: the old rendezvous pass would move at least one of
	// alpha's live cells to beta.
	var cells []string
	ownership := map[string]string{}
	coord.Control.AllOwnedCells(func(k, v string) bool {
		cells = append(cells, k)
		ownership[k] = v
		return true
	})
	neighborsOf := func(id string) []string {
		cid, err := ParseCellID(id)
		if err != nil {
			return nil
		}
		var out []string
		for _, n := range cid.Neighbors() {
			out = append(out, string(n.MeshID()))
		}
		return out
	}
	wouldMove := 0
	for _, h := range AssignCellsAcrossHostsWithLocality(cells, []string{"node-alpha", "node-beta"},
		neighborsOf, func(id string) string { return ownership[id] }) {
		if h == "node-beta" {
			wouldMove++
		}
	}
	if wouldMove == 0 {
		t.Fatal("precondition: rendezvous would move no cell to node-beta; pick other host IDs or a larger grid")
	}

	// A second host registers after settle.
	newNode("node-beta")
	waitFor(t, 3*time.Second, "node-beta should register", func() bool {
		return coord.hostRegistry.Get("node-beta") != nil
	})

	// Give a post-registration pass many settle windows to run, checking
	// throughout that no live cell left alpha. An absence check over the
	// assignment engine's real-time settle windows: nothing signals that a
	// pass declined to move a cell, so this one watches for a window (the
	// real-time remainder in cluster_fixture_test.go).
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if h := coord.hostRegistry.Get("node-alpha"); h == nil || len(h.OwnedCells) != total {
			n := 0
			if h != nil {
				n = len(h.OwnedCells)
			}
			t.Fatalf("registry: node-alpha owns %d cells, want %d — a live cell was released outside a commit plan", n, total)
		}
		if h := coord.hostRegistry.Get("node-beta"); h != nil && len(h.OwnedCells) != 0 {
			t.Fatalf("registry: node-beta owns %v, want none — it took a live cell outside a commit plan", h.OwnedCells)
		}
		alpha.mu.RLock()
		running := len(alpha.Cells)
		alpha.mu.RUnlock()
		if running != total {
			t.Fatalf("node-alpha runs %d cells, want %d — a CellRelease reached a live owner", running, total)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
