// Package mmotest is test support for mmokit systems.
//
// RunSystem is the per-system allocation gate: it runs one system over a
// seeded fixture world on a headless stage and fails the test when the
// system's Update allocates in steady state. Allocation counts are
// deterministic, so the gate is exact where a timing could only be advisory.
//
//	func TestMySystemAllocs(t *testing.T) {
//		mmotest.RunSystem(t, mmokit.NewSystem(&MySystem{}), mmotest.Movers(256))
//	}
//
// WireSystem prepares a hand-built system for a test that ticks it itself,
// and the multi-process harness (WaitForHost and its siblings) seeds a cell
// layout across separate coordinator-role and host-role processes. The
// mmokit facade exports no test helpers; they live here.
package mmotest

import (
	"math/rand/v2"
	"testing"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/universe"
)

// Defaults for RunSystem, each overridable by an Option.
const (
	defaultWarmup = 10
	defaultRuns   = 100
	defaultDt     = float32(1.0 / defaultTickRate)
)

// defaultTickRate is the headless stage's engine tick rate, the framework's
// default of 20 Hz.
const defaultTickRate = 20

// defaultAoIRadius is the headless stage's area-of-interest radius, the
// framework's default.
const defaultAoIRadius = 500

// Option adjusts one RunSystem call.
type Option func(*options)

type options struct {
	warmup int
	runs   int
	dt     float32
	budget float64
}

// WithWarmup sets how many ticks run before measuring (default 10). Warm-up
// is where first-touch growth of reusable buffers belongs.
func WithWarmup(ticks int) Option { return func(o *options) { o.warmup = ticks } }

// WithRuns sets how many measured ticks testing.AllocsPerRun averages over
// (default 100).
func WithRuns(ticks int) Option { return func(o *options) { o.runs = ticks } }

// WithDt sets the tick length in seconds passed to Update (default 1/20).
func WithDt(dt float32) Option { return func(o *options) { o.dt = dt } }

// WithBudget sets the steady-state allocations per Update the system is
// expected to make, for a system that cannot reach zero yet (default 0). The
// budget is a ratchet, not a ceiling: a count above it fails, and so does a
// count below it, so the budget comes down as soon as an allocation goes.
func WithBudget(allocs float64) Option { return func(o *options) { o.budget = allocs } }

// RunSystem builds a headless single-cell stage (no Process, network or
// persistence), spawns fx into it, builds the system from sys and initializes
// it as the Process does (dependencies, stage, queries, Init), runs the
// warm-up ticks, then measures testing.AllocsPerRun over the run ticks and
// fails t unless the count equals the budget (0 by default). Every tick is
// Stage.TickOne: Update, then the stage's command flush. RunSystem returns the
// stage so the caller can assert on the world the system left behind.
//
// sys.Configure is not called: it registers process-level handlers, and the
// stage has no Process. Entity removals the system marks are queued, not
// flushed, as with TickOne.
//
// Under -race every tick still runs, but the allocation count is not
// asserted, because the race detector allocates.
func RunSystem(t testing.TB, sys mmokit.SystemDef, fx Fixture, opts ...Option) *mmokit.Stage {
	t.Helper()
	o := options{warmup: defaultWarmup, runs: defaultRuns, dt: defaultDt}
	for _, opt := range opts {
		opt(&o)
	}
	name := sys.Name
	if name == "" {
		name = "system"
	}
	switch {
	case sys.Factory == nil:
		t.Fatalf("mmotest.RunSystem: %s has no Factory", name)
	case o.warmup < 0 || o.runs < 1 || o.dt <= 0 || o.budget < 0:
		t.Fatalf("mmotest.RunSystem: %s: invalid options (warmup %d, runs %d, dt %v, budget %v)",
			name, o.warmup, o.runs, o.dt, o.budget)
	}

	stage := newHeadlessStage()
	fx.spawn(t, stage)

	s := sys.Factory()
	WireSystem(s, stage.ECSWorld(), stage.Engine(), stage)

	tick := func() { stage.TickOne(s, o.dt) }
	for range o.warmup {
		tick()
	}

	if raceEnabled {
		for range o.runs + 1 { // as many ticks as AllocsPerRun drives
			tick()
		}
		t.Logf("mmotest.RunSystem: %s: allocation count not asserted under -race", name)
		return stage
	}

	allocs := testing.AllocsPerRun(o.runs, tick)
	t.Logf("mmotest.RunSystem: %s: %v allocs per Update in steady state (budget %v)", name, allocs, o.budget)
	switch {
	case allocs > o.budget:
		t.Errorf("mmotest.RunSystem: %s: %v allocs per Update in steady state, budget %v: find the allocation; "+
			"Update must not allocate once warm", name, allocs, o.budget)
	case allocs < o.budget:
		t.Errorf("mmotest.RunSystem: %s: %v allocs per Update in steady state, below its budget %v: "+
			"lower the budget to %v", name, allocs, o.budget, allocs)
	}
	return stage
}

// newHeadlessStage builds the minimum stage a system runs on: an engine with
// its ECS world, a stage with the default cluster clock and a spatial grid,
// and no Process, bridge, listener or database. The engine and wire-registry
// constructors are not in the facade, which game code uses to receive a
// stage rather than build one, so this file imports them directly.
func newHeadlessStage() *mmokit.Stage {
	eng := engine.New(engine.Config{TickRate: defaultTickRate}, mmokit.NewConnManager(), mmokit.NewLogger())
	stage := mmokit.NewStage(eng, mmokit.CellID{}, defaultAoIRadius, nil, universe.NewWireRegistry())
	stage.SetSpatialGrid(mmokit.NewHashGrid(mmokit.DefaultCellSize / 10))
	return stage
}

// Fixture is the world a system runs over: Entities entities, each spawned
// through Stage.Spawn from the components Components returns. Components
// receives a generator seeded from Seed, so one fixture always builds the
// same world. Components go by value with exactly one Position, as
// Stage.Spawn requires; the stage adds NetworkID, CellCoord and, when absent,
// a zero Velocity.
type Fixture struct {
	Seed       uint64
	Entities   int
	Components func(rng *rand.Rand, i int) []any
}

func (fx Fixture) spawn(t testing.TB, stage *mmokit.Stage) {
	t.Helper()
	if fx.Entities == 0 {
		return
	}
	if fx.Components == nil || fx.Entities < 0 {
		t.Fatalf("mmotest: fixture with %d entities needs a Components func", fx.Entities)
	}
	rng := rand.New(rand.NewPCG(fx.Seed, fx.Seed))
	for i := range fx.Entities {
		stage.Spawn(fx.Components(rng, i)...)
	}
}

// moverSeed seeds Movers; moverLifetime is its entities' Lifetime, an hour,
// which outlives any run.
const (
	moverSeed     = 1
	moverLifetime = 3600
)

// Movers is a fixture of n entities with only framework components: a
// Position inside the cell, a Velocity of up to 100 units/s per axis on X
// and Y, a sphere Collider on LayerEntity, and a Lifetime that outlives the
// run.
func Movers(n int) Fixture {
	return Fixture{
		Seed:     moverSeed,
		Entities: n,
		Components: func(rng *rand.Rand, _ int) []any {
			return []any{
				mmokit.Position{X: rng.Float32() * 1000, Y: rng.Float32() * 1000},
				mmokit.Velocity{X: rng.Float32()*200 - 100, Y: rng.Float32()*200 - 100},
				mmokit.Collider{Radius: 1 + rng.Float32()*4, Layer: mmokit.LayerEntity},
				mmokit.Lifetime{Remaining: moverLifetime},
			}
		},
	}
}
