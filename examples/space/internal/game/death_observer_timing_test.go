package game

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mmokit/mmokit"
	gamecomp "github.com/mmokit/mmokit/examples/space/internal/component"
	gamepersisttest "github.com/mmokit/mmokit/examples/space/internal/persist/persisttest"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/net"
	"github.com/mmokit/mmokit/pkg/ops"
	"github.com/mmokit/mmokit/pkg/persist/persisttest"
	pkguniverse "github.com/mmokit/mmokit/pkg/universe"
)

// deathTimingProbe is the last game system, registered after GameSetup's
// NetworkSystem. On its first Update it drops the target's health to zero
// after Network has run — the latest point any game system can kill
// something. On its second Update, one tick later, it records whether the
// target is still alive.
type deathTimingProbe struct {
	mmokit.SystemBase
	netID  uint32
	calls  int
	killed deathTimingResult
	result chan deathTimingResult
}

type deathTimingResult struct {
	// firedOnKillTick is Health.DeathFired read at the start of the
	// Network call that zeroes the health: the observer must not have run
	// earlier in that tick.
	firedOnKillTick bool
	// aliveNextTick and firedNextTick describe the target as the next
	// tick's Network sees it.
	aliveNextTick bool
	firedNextTick bool
}

func (p *deathTimingProbe) Update(float32) {
	p.calls++
	e := mmokit.EntityByNetID(p.Stage(), p.netID)
	switch p.calls {
	case 1:
		h := mmokit.Get[gamecomp.Health](e)
		if h == nil {
			return
		}
		p.killed.firedOnKillTick = h.DeathFired
		h.Current = 0
		h.LastDamagedByNetID = 0
	case 2:
		r := p.killed
		r.aliveNextTick = e.Alive()
		if h := mmokit.Get[gamecomp.Health](e); h != nil {
			r.firedNextTick = h.DeathFired
		}
		p.result <- r
	}
}

// TestDeathObserverRunsAfterNetworkBeforeFlush pins where space's death
// observer runs in the tick (endstate §4.1, the Lifecycle phase): after the
// last game system, NetworkSystem included, and before the removal flush.
//
// The probe zeroes a target's health at the end of NetworkSystem.Update. An
// observer in the Lifecycle phase sees it in that same tick, and the
// removal killedHandler requests lands in that tick's FlushRemovals, so the
// next tick finds the target gone. An observer running before Network (as an
// ordinary system) or after the flush fires one tick later and leaves the
// target alive, DeathFired set, when the next Network runs: respawn timers,
// loot crates and the kill tombstone all slip a tick.
func TestDeathObserverRunsAfterNetworkBeforeFlush(t *testing.T) {
	cfg := DefaultGameConfig()
	cfg.AsteroidCount = 0
	coord := pkguniverse.New(pkguniverse.Config{
		CellsX:      1,
		CellsY:      1,
		TickRate:    20,
		Headless:    true,
		ConnManager: net.NewConnManager(),
		Logger:      logger.New(),
	})
	playerDB := NewPlayerRepo(nil, persisttest.NewPlayerRepoMock(), gamepersisttest.NewPlayerStateRepoMock(), nil)
	mmokit.AddState(coord, NewGameWorldStateFactory(&cfg, playerDB, ops.NewPlayerSessions(), nil, nil))
	GameSetup(coord)
	if defs := coord.SystemDefs(); len(defs) == 0 || defs[len(defs)-1].Name != "Network" {
		t.Fatal("GameSetup's last system is not Network, so the probe would not run right after it")
	}
	// The probe runs immediately after Network: the factory keeps the
	// instance the cell builds.
	var probe *deathTimingProbe
	coord.AddSystem(mmokit.SystemDef{
		Name: "DeathTimingProbe",
		Factory: func() mmokit.System {
			probe = &deathTimingProbe{result: make(chan deathTimingResult, 1)}
			return probe
		},
	})
	coord.Build()
	t.Cleanup(coord.Shutdown)

	// The observer is a Lifecycle system, not a Simulate one.
	var lifecycle []string
	for _, def := range coord.LifecycleSystemDefs() {
		lifecycle = append(lifecycle, def.Name)
	}
	if !slices.Equal(lifecycle, []string{"DeathObserver"}) {
		t.Fatalf("lifecycle systems = %v, want [DeathObserver]", lifecycle)
	}
	for _, def := range coord.SystemDefs() {
		if def.Name == "DeathObserver" {
			t.Fatal("DeathObserver is registered as a Simulate system; it must run in the Lifecycle phase")
		}
	}

	cells := coord.LocalCells()
	if len(cells) != 1 {
		t.Fatalf("cells = %d, want 1", len(cells))
	}
	cell := cells[0]
	size := coord.CellSize()
	target := cell.Stage.Spawn(
		mmokit.Position{X: size / 2, Y: size / 2},
		gamecomp.Health{Current: 100, Max: 100},
	)
	if probe == nil {
		t.Fatal("the cell did not build the probe system")
	}
	probe.netID = target.NetID()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go cell.Run(ctx)

	var r deathTimingResult
	select {
	case r = <-probe.result:
	case <-time.After(5 * time.Second):
		t.Fatal("the probe did not observe two ticks within 5s")
	}

	if r.firedOnKillTick {
		t.Fatal("DeathFired was already set when Network ran on the kill tick")
	}
	if r.aliveNextTick {
		t.Fatalf("target still alive on the tick after its health hit zero (DeathFired=%v): "+
			"the death observer did not run between Network and the removal flush", r.firedNextTick)
	}
}
