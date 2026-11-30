package mmotest

import (
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mmokit/mmokit"
)

// recordingTB is a testing.TB that records failures instead of failing the
// test that owns it, so a test can assert that RunSystem reports one.
// FailNow ends the calling goroutine with runtime.Goexit, as testing does;
// runRecorded therefore calls RunSystem on a goroutine of its own. Everything
// else (Log, Cleanup, Name, ...) goes to the owning test.
type recordingTB struct {
	testing.TB
	mu     sync.Mutex
	failed bool
	msgs   []string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Fail() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
}

func (r *recordingTB) Failed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *recordingTB) FailNow() {
	r.Fail()
	runtime.Goexit()
}

func (r *recordingTB) record(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.msgs = append(r.msgs, msg)
}

func (r *recordingTB) Error(args ...any)                 { r.record(fmt.Sprint(args...)) }
func (r *recordingTB) Errorf(format string, args ...any) { r.record(fmt.Sprintf(format, args...)) }
func (r *recordingTB) Fatal(args ...any)                 { r.Error(args...); runtime.Goexit() }
func (r *recordingTB) Fatalf(format string, args ...any) { r.Errorf(format, args...); runtime.Goexit() }

func (r *recordingTB) messages() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.msgs, "\n")
}

// runRecorded runs fn against a recordingTB on its own goroutine and waits
// for it, whether fn returns or a Fatal ends the goroutine.
func runRecorded(t *testing.T, fn func(tb testing.TB)) *recordingTB {
	t.Helper()
	rec := &recordingTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(rec)
	}()
	<-done
	return rec
}

// allocSink defeats escape analysis: anything stored here is on the heap.
var allocSink *[64]byte

// allocatingSystem allocates exactly once per Update.
type allocatingSystem struct {
	mmokit.SystemBase
}

func (s *allocatingSystem) Update(float32) { allocSink = new([64]byte) }

// idleSystem does nothing, so it allocates nothing.
type idleSystem struct {
	mmokit.SystemBase
}

func (s *idleSystem) Update(float32) {}

// TestRunSystem_FailsOnAllocatingSystem is MOD-0.5's first exit test: a
// system that allocates once per Update fails RunSystem, with the count in
// the report, and an idle one through the same recorder does not, so the
// failure is the allocation and not the recorder.
func TestRunSystem_FailsOnAllocatingSystem(t *testing.T) {
	if raceEnabled {
		t.Skip("RunSystem does not assert allocations under -race: the race detector allocates")
	}

	rec := runRecorded(t, func(tb testing.TB) {
		RunSystem(tb, mmokit.NewSystem(&allocatingSystem{}), Movers(16))
	})
	if !rec.Failed() {
		t.Fatal("RunSystem passed a system that allocates once per Update")
	}
	if msg := rec.messages(); !strings.Contains(msg, "allocating") || !strings.Contains(msg, "1 allocs per Update") {
		t.Errorf("failure does not name the system and its count; got:\n%s", msg)
	}

	if rec := runRecorded(t, func(tb testing.TB) {
		RunSystem(tb, mmokit.NewSystem(&idleSystem{}), Movers(16))
	}); rec.Failed() {
		t.Fatalf("RunSystem failed a system that allocates nothing:\n%s", rec.messages())
	}
}

// TestRunSystem_BudgetIsExact: WithBudget is a ratchet, not a ceiling. A
// count above the budget fails, and so does one below it, so a budget is
// lowered as soon as the allocation it covers is gone.
func TestRunSystem_BudgetIsExact(t *testing.T) {
	if raceEnabled {
		t.Skip("RunSystem does not assert allocations under -race: the race detector allocates")
	}
	for _, tc := range []struct {
		budget   float64
		wantFail string
	}{
		{budget: 0, wantFail: "budget 0"},
		{budget: 1},
		{budget: 2, wantFail: "lower the budget to 1"},
	} {
		rec := runRecorded(t, func(tb testing.TB) {
			RunSystem(tb, mmokit.NewSystem(&allocatingSystem{}), Movers(4), WithBudget(tc.budget))
		})
		switch {
		case tc.wantFail == "" && rec.Failed():
			t.Errorf("budget %v: failed a system that allocates exactly that:\n%s", tc.budget, rec.messages())
		case tc.wantFail != "" && !strings.Contains(rec.messages(), tc.wantFail):
			t.Errorf("budget %v: want a failure containing %q, got:\n%s", tc.budget, tc.wantFail, rec.messages())
		}
	}
}

// TestRunSystem_FatalStopsTheRun: a misconfigured run fails through Fatalf,
// not a panic, and does not go on to tick.
func TestRunSystem_FatalStopsTheRun(t *testing.T) {
	ticked := false
	rec := runRecorded(t, func(tb testing.TB) {
		RunSystem(tb, mmokit.NewSystem(&idleSystem{}), Fixture{Entities: 3})
		ticked = true
	})
	if !rec.Failed() || ticked {
		t.Fatalf("a fixture with entities and no Components: failed=%v, returned=%v; want a Fatal", rec.Failed(), ticked)
	}
}

// moverState is one entity's Position and Velocity, keyed by spawn order.
type moverState struct {
	netID uint32
	pos   mmokit.Position
	vel   mmokit.Velocity
}

// TestRunSystem_PassesPhysics is MOD-0.5's second exit test: the framework's
// PhysicsSystem allocates nothing per Update in steady state. It also checks
// that the run did the work it measured: every fixture entity moved by
// exactly its velocity over every tick RunSystem drove, starting from the
// position the fixture's seed gives it.
func TestRunSystem_PassesPhysics(t *testing.T) {
	const n = 256
	fx := Movers(n)
	stage := RunSystem(t, mmokit.NewPhysicsSystem(), fx)

	var got []moverState
	q := mmokit.NewQuery[struct {
		Pos   *mmokit.Position
		Vel   *mmokit.Velocity
		NetID *mmokit.NetworkID
	}](stage)
	for _, b := range q.Iter {
		got = append(got, moverState{netID: b.NetID.ID, pos: *b.Pos, vel: *b.Vel})
	}
	if len(got) != n {
		t.Fatalf("stage holds %d movers, want %d", len(got), n)
	}
	// NetIDs are issued in spawn order, so sorting by them recovers the
	// fixture index.
	slices.SortFunc(got, func(a, b moverState) int { return int(a.netID) - int(b.netID) })

	rng := rand.New(rand.NewPCG(fx.Seed, fx.Seed))
	ticks := float32(defaultWarmup + defaultRuns + 1) // AllocsPerRun adds one call
	moved := 0
	for i := range n {
		var want mmokit.Position
		var vel mmokit.Velocity
		for _, c := range fx.Components(rng, i) {
			switch c := c.(type) {
			case mmokit.Position:
				want = c
			case mmokit.Velocity:
				vel = c
			}
		}
		if got[i].vel != vel {
			t.Fatalf("mover %d: velocity %+v, want the fixture's %+v", i, got[i].vel, vel)
		}
		want.X += vel.X * defaultDt * ticks
		want.Y += vel.Y * defaultDt * ticks
		want.Z += vel.Z * defaultDt * ticks
		if d := dist(got[i].pos, want); d > 0.05 {
			t.Errorf("mover %d at %+v, want %+v (off by %.3f)", i, got[i].pos, want, d)
		}
		if vel != (mmokit.Velocity{}) {
			moved++
		}
	}
	if moved == 0 {
		t.Fatal("no fixture entity has a velocity, so the run proved nothing")
	}
}

// TestRunSystem_PassesLifetime applies the gate to LifetimeSystem over a
// fixture where half the entities have already expired, so the steady state
// covers both the countdown and the re-mark of an entity already queued for
// removal (RunSystem drives Stage.TickOne, which does not flush removals).
func TestRunSystem_PassesLifetime(t *testing.T) {
	const n = 256
	movers := Movers(n)
	fx := movers
	fx.Components = func(rng *rand.Rand, i int) []any {
		comps := movers.Components(rng, i)
		if i%2 == 0 {
			for j, c := range comps {
				if _, ok := c.(mmokit.Lifetime); ok {
					comps[j] = mmokit.Lifetime{}
				}
			}
		}
		return comps
	}
	stage := RunSystem(t, mmokit.NewLifetimeSystem(), fx)

	ticks := float32(defaultWarmup + defaultRuns + 1)
	expired, counting := 0, 0
	q := mmokit.NewQuery[struct{ Lifetime *mmokit.Lifetime }](stage)
	for _, b := range q.Iter {
		switch lt := b.Lifetime; {
		case lt.Remaining < 0:
			expired++
		case math.Abs(float64(moverLifetime-defaultDt*ticks-lt.Remaining)) < 0.05:
			counting++
		}
	}
	if expired != n/2 || counting != n/2 {
		t.Errorf("after the run: %d expired and %d counting down, want %d of each", expired, counting, n/2)
	}
}

// TestFixture_Deterministic: one seed, one world.
func TestFixture_Deterministic(t *testing.T) {
	a, b := Movers(32), Movers(32)
	ra := rand.New(rand.NewPCG(a.Seed, a.Seed))
	rb := rand.New(rand.NewPCG(b.Seed, b.Seed))
	for i := range 32 {
		if ca, cb := fmt.Sprint(a.Components(ra, i)), fmt.Sprint(b.Components(rb, i)); ca != cb {
			t.Fatalf("entity %d: %s vs %s", i, ca, cb)
		}
	}
}

func dist(a, b mmokit.Position) float64 {
	dx, dy, dz := float64(a.X-b.X), float64(a.Y-b.Y), float64(a.Z-b.Z)
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}
