package universe

import (
	"testing"

	"github.com/mmokit/mmokit/pkg/engine/slotclock"
)

// TestDrivenClockAdvancesAllCells pins the MOD-2.1 tick driver end to end
// through the cluster fixtures: with FixtureConfig.Driven set, one
// engine.TickDriver owns every cell loop of every Process in the fixture and
// the cluster clock they stamp from.
//
//   - Advance(N) advances every cell's engine Tick by exactly N, and returns
//     only once each of those ticks has completed;
//   - every Process's ClusterClock advances by exactly what the driver's
//     clock did, N slots of the grid, and its slot by exactly N, and all
//     of them read the coordinator's time to the nanosecond;
//   - the four children of a cell split while the test drives the cluster
//     join the driver, so a later Advance(N) moves them by exactly N too,
//     and the stopped parent does not stall the step.
//
// Nothing here sleeps or polls wall time for a tick: before the driver, the
// only way to see a cell tick was to wait for one.
func TestDrivenClockAdvancesAllCells(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hosts []string
		rate  int
	}{
		{name: "one-host", hosts: []string{"host-a"}},
		{name: "two-hosts", hosts: []string{"host-a", "host-b"}},
		// 60 Hz slots are not whole milliseconds, and CoordTimeSync
		// carries milliseconds: a remote host must still read the
		// coordinator's slot grid to the nanosecond (MOD-3.1).
		{name: "two-hosts-60Hz", hosts: []string{"host-a", "host-b"}, rate: 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forEachTopology(t, FixtureConfig{
				CellsX: 2, CellsY: 2, CellSize: 1024,
				HostIDs:  tc.hosts,
				Driven:   true,
				TickRate: tc.rate,
			}, func(t *testing.T, fx clusterFixture) {
				testDrivenClockAdvancesAllCells(t, fx)
			})
		})
	}
}

func testDrivenClockAdvancesAllCells(t *testing.T, fx clusterFixture) {
	d := fx.Driver()
	if d == nil {
		t.Fatal("FixtureConfig.Driven fixture has no tick driver")
	}
	keys := []string{
		string(CellID{X: 0, Y: 0}.MeshID()),
		string(CellID{X: 1, Y: 0}.MeshID()),
		string(CellID{X: 0, Y: 1}.MeshID()),
		string(CellID{X: 1, Y: 1}.MeshID()),
	}

	const n = 25
	assertAdvance(t, fx, keys, n)

	// Split one cell while the driver runs the cluster. The split's loop
	// jobs (serialize on the parent, populate on each child) need ticks, so
	// the call can only return while the driver keeps stepping.
	parent := CellID{X: 0, Y: 0}
	var splitErr error
	ticks := driveUntilDone(t, d, splitTimeout, func() {
		splitErr = fx.Coord().SplitCell(parent, true)
	})
	if splitErr != nil {
		t.Fatalf("SplitCell(%s): %v", parent.MeshID(), splitErr)
	}
	t.Logf("split of %s completed in %d driven ticks", parent.MeshID(), ticks)

	// The parent's release can trail req.Done on a remote host; nothing
	// below depends on it, but a stopped parent must not stall a step.
	after := keys[1:]
	for _, ch := range parent.Children() {
		after = append(after, string(ch.MeshID()))
	}
	assertAdvance(t, fx, after, n)
}

// assertAdvance advances the driver by n ticks and checks that every cell in
// keys ticked exactly n times and every Process's cluster clock moved exactly
// n slots.
func assertAdvance(t *testing.T, fx clusterFixture, keys []string, n int) {
	t.Helper()
	d := fx.Driver()
	rate := d.Rate()

	cells := make([]*Cell, len(keys))
	before := make([]uint32, len(keys))
	for i, k := range keys {
		c := fx.AnyCell(k)
		if c == nil {
			t.Fatalf("cell %s has no owner", k)
		}
		cells[i] = c
		before[i] = c.Engine.Tick
	}
	clocks := fixtureClocks(fx, cells)
	clockBefore := make([]int64, len(clocks))
	tickBefore := make([]uint64, len(clocks))
	for i, c := range clocks {
		clockBefore[i] = c.NowNs()
		tickBefore[i] = clockSlot(t, c, rate)
	}
	driverBefore := d.Now()

	if err := d.Advance(n); err != nil {
		t.Fatalf("Advance(%d): %v", n, err)
	}

	for i, c := range cells {
		if got := c.Engine.Tick - before[i]; got != uint32(n) {
			t.Errorf("cell %s ticked %d times over Advance(%d), want exactly %d", keys[i], got, n, n)
		}
	}
	// One driver is one cluster time: every Process reads the same value,
	// the coordinator's, which is what its CoordTimeSync carried.
	coordNow := fx.Coord().ClusterClock.NowNs()
	advanced := d.Now().Sub(driverBefore).Nanoseconds()
	for i, c := range clocks {
		if got := c.NowNs(); got != coordNow {
			t.Errorf("cluster clock %d reads %dns, coordinator reads %dns; a driven cluster has one time", i, got, coordNow)
		}
		if got := c.NowNs() - clockBefore[i]; got != advanced {
			t.Errorf("cluster clock %d advanced %dns over Advance(%d), want exactly the driver's %dns", i, got, n, advanced)
		}
		if got := clockSlot(t, c, rate) - tickBefore[i]; got != uint64(n) {
			t.Errorf("cluster clock %d slot advanced %d over Advance(%d), want exactly %d", i, got, n, n)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

// clockSlot is the slot of rate's grid that c's current instant is in.
func clockSlot(t *testing.T, c *ClusterClock, rate slotclock.Rate) uint64 {
	t.Helper()
	k, err := rate.SlotOf(clusterEpochNs, c.NowNs())
	if err != nil {
		t.Fatalf("slot of %d ns: %v", c.NowNs(), err)
	}
	return k
}

// fixtureClocks returns every distinct cluster clock in the fixture: the
// coord-role Process's and each cell-owning Process's (reached through its
// cells, which share their Process's clock).
func fixtureClocks(fx clusterFixture, cells []*Cell) []*ClusterClock {
	seen := map[*ClusterClock]bool{}
	var out []*ClusterClock
	add := func(c *ClusterClock) {
		if c != nil && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	add(fx.Coord().ClusterClock)
	for _, c := range cells {
		add(c.Stage.ClusterClock())
	}
	return out
}
