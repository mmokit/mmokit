package main

import (
	"slices"
	"testing"

	"github.com/mmokit/mmokit"
)

// TestFourNodeBasicSystemsList pins the systems a built 4node-basic cell runs,
// in tick order. The schema golden cannot: --dump-schema pins the replicated
// layout, not whether anything writes it, so a Tint that nothing animates (or
// a Network system that is missing) dumps byte-identically.
//
// Tint runs before Network so the colour a tick computes rides that tick's
// frame. CellBoundary is appended by the framework after every game system.
func TestFourNodeBasicSystemsList(t *testing.T) {
	process := mmokit.New(mmokit.Config{
		CellsX:    CellsX,
		CellsY:    CellsY,
		CellSize:  CellSize,
		TickRate:  TickRate,
		AoIRadius: AoIRadius,
		Headless:  true,
	})
	mmokit.RegisterKind[PlayerComponents](process, KindPlayer, "Player")
	mmokit.RegisterKind[BotComponents](process, KindBot, "Bot")
	addGameSystems(process)
	process.Build()
	t.Cleanup(process.Shutdown)

	cells := process.CellsSnapshot()
	if len(cells) == 0 {
		t.Fatal("no cells after Build")
	}
	want := []string{"ClickToMove", "Physics", "Spatial", "DebugBroadcaster", "Bot", "Tint", "Network", "CellBoundary"}
	for _, cell := range cells {
		var got []string
		cell.Loop.EachSystem(func(name string, _ mmokit.System) { got = append(got, name) })
		if !slices.Equal(got, want) {
			t.Fatalf("cell %s systems = %v, want %v", cell.CellID(), got, want)
		}
	}
}
