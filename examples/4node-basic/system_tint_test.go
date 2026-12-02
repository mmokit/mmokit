package main

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/mmotest"
)

// tintFixture is n entities carrying a Tint, the only component TintSystem
// reads.
func tintFixture(n int) mmotest.Fixture {
	return mmotest.Fixture{
		Seed:     1,
		Entities: n,
		Components: func(rng *rand.Rand, _ int) []any {
			return []any{
				mmokit.Position{X: rng.Float32() * 1000, Y: rng.Float32() * 1000},
				DefaultTint,
			}
		},
	}
}

// TestTintSystemAllocs is TintSystem's steady-state allocation gate.
func TestTintSystemAllocs(t *testing.T) {
	mmotest.RunSystem(t, mmokit.NewSystem(&TintSystem{}), tintFixture(256))
}

// tintAfter pins a fresh stage's cluster clock to nowMs, ticks one TintSystem
// instance the given number of times, and returns the colour it left on every
// entity (failing if two entities disagree).
func tintAfter(t *testing.T, nowMs uint64, ticks int) Tint {
	t.Helper()
	stage := mmotest.RunSystem(t, mmokit.NewSystem(&TintSystem{}), tintFixture(4), mmotest.WithWarmup(0), mmotest.WithRuns(1))
	stage.ClusterClock().SetNowFn(func() int64 { return int64(nowMs) * int64(time.Millisecond) })

	sys := &TintSystem{Rate: 4}
	mmotest.WireSystem(sys, stage.ECSWorld(), stage.Engine(), stage)
	for range ticks {
		stage.TickOne(sys, 0.05)
	}

	var got []Tint
	q := mmokit.NewQuery[struct{ Tint *Tint }](stage)
	for _, b := range q.Iter {
		got = append(got, *b.Tint)
	}
	if len(got) == 0 {
		t.Fatal("no tinted entities")
	}
	for _, c := range got[1:] {
		if c != got[0] {
			t.Fatalf("entities disagree at one cluster time: %+v", got)
		}
	}
	return got[0]
}

// TestTintSystem_DrivesEntityColor: at cluster time 0 the hue is 0, pure red,
// overwriting the spawn colour.
func TestTintSystem_DrivesEntityColor(t *testing.T) {
	if got, want := tintAfter(t, 0, 1), (Tint{R: 255}); got != want {
		t.Fatalf("Tint = %+v, want %+v (hue 0 at cluster time 0)", got, want)
	}
}

// TestTintSystem_PhaseFollowsClusterTimeNotCell guards the cell-boundary hue
// jump: the phase must come from the cluster clock, not a per-cell tick
// count. Two cells pinned to the same cluster time but ticked a different
// number of times must show the same colour, and it must not be the phase-0
// red (which would mean cluster time was ignored).
func TestTintSystem_PhaseFollowsClusterTimeNotCell(t *testing.T) {
	const nowMs = 1000 // 4 rad at Rate 4: hue ~0.64
	early, resident := tintAfter(t, nowMs, 1), tintAfter(t, nowMs, 11)
	if early != resident {
		t.Fatalf("colour diverged across cells at equal cluster time: %+v vs %+v", early, resident)
	}
	if early == (Tint{R: 255}) || early == DefaultTint {
		t.Fatalf("Tint = %+v: cluster time %dms was not applied", early, nowMs)
	}
	if want := tintAt(nowMs, 4); early != want {
		t.Fatalf("Tint = %+v, want %+v", early, want)
	}
}
