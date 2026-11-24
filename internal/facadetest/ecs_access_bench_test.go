package facadetest

import (
	"testing"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/pkg/component"
)

// The benchmarks in this file put a number on what the mmokit ECS facade costs
// over calling Ark directly, so the facade rework has a committed baseline to
// beat. The first measurements (evidence.md §4.1 and §4.2) came from a scratch
// harness that was deleted; these rebuild it on a real Stage, through the same
// public calls game code makes.
//
// Each benchmark has an "mmokit" and an "ark" sub-benchmark so the two sides
// sit next to each other in one run. The absolute nanoseconds are
// machine-specific; the ratio between the pair is the number to watch.

// ecsAccessSink receives every value the loop bodies read, so the compiler
// cannot prove the reads dead and elide them.
var ecsAccessSink float32

// queryIterEntities matches the evidence harness: 10k entities, 2 fields.
const queryIterEntities = 10_000

// queryIterBundle is the 2-field bundle BenchmarkQueryIter/mmokit ranges over.
type queryIterBundle struct {
	Pos *component.Position
	Vel *component.Velocity
}

// BenchmarkQueryIter measures one full pass over 10k Position+Velocity
// entities through mmokit.Query against Ark's typed Filter2.
//
// The wrapper rebuilds the bundle per entity with one UnsafeQuery.Get per
// field and reaches the loop body through an indirect yield call
// (pkg/query/query.go:149-181); Filter2 hands back typed pointers inline.
// evidence.md §4.1 measured the wrapper at about 3.9x slower (4.1 against
// 1.05 ns/entity) plus 2 allocations per Iter call.
//
// The Ark side applies the same Ghost/Replica exclusion the wrapper adds by
// default (buildFilter in pkg/query/query.go), and neither filter is
// registered, so both walk the same archetypes under the same filter.
// The loop body is a movement integrate: stores into ECS-owned memory on both
// fields, which the compiler cannot elide. There is no accumulator: a sum
// captured by the range-over-func body escapes to the heap on the mmokit side
// only, which would charge the wrapper for a cost of the benchmark.
//
// Reports ns/entity; allocs/op is the per-Iter allocation count.
func BenchmarkQueryIter(b *testing.B) {
	const dt = float32(0.05)

	setup := func(b *testing.B) *mmokit.Stage {
		stage, _ := newTestStage(b)
		ecs.NewMap2[component.Position, component.Velocity](stage.ECSWorld()).
			NewBatchFn(queryIterEntities, func(_ ecs.Entity, _ *component.Position, v *component.Velocity) {
				v.X, v.Y = 1, 2
			})
		return stage
	}
	report := func(b *testing.B) {
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*queryIterEntities), "ns/entity")
	}

	b.Run("mmokit", func(b *testing.B) {
		stage := setup(b)
		q := mmokit.NewQuery[queryIterBundle](stage)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for _, e := range q.Iter {
				e.Pos.X += e.Vel.X * dt
				e.Pos.Y += e.Vel.Y * dt
			}
		}
		b.StopTimer()
		report(b)
	})

	b.Run("ark", func(b *testing.B) {
		stage := setup(b)
		filter := ecs.NewFilter2[component.Position, component.Velocity](stage.ECSWorld()).
			Without(ecs.C[component.Ghost](), ecs.C[component.Replica]())
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			q := filter.Query()
			for q.Next() {
				p, v := q.Get()
				p.X += v.X * dt
				p.Y += v.Y * dt
			}
		}
		b.StopTimer()
		report(b)
	})
}

// componentBenchNetID is the NetID of the one entity the component
// benchmarks read and write.
const componentBenchNetID = 42

// newComponentBenchEntity spawns one Position+NetworkID entity, registered in
// the stage's NetID index the way spawnTestEntity does (which takes a
// *testing.T and so cannot serve a benchmark).
func newComponentBenchEntity(b *testing.B) (*mmokit.Stage, ecs.Entity) {
	stage, _ := newTestStage(b)
	h := ecs.NewMap2[component.Position, component.NetworkID](stage.ECSWorld()).
		NewEntity(&component.Position{X: 1}, &component.NetworkID{ID: componentBenchNetID})
	stage.RegisterLiveNetID(componentBenchNetID, h)
	return stage, h
}

// The component benchmarks below write each timed loop out in full rather
// than sharing one that takes a func value: the indirect call costs about as
// much as the cached Map1 Get it would wrap, which would halve the ratio they
// exist to show. One call per op, so ns/op and allocs/op are per call.

// BenchmarkComponentGet measures one mmokit.Get against a cached ecs.Map1 Get
// on the same entity.
//
// mmokit.Get builds a fresh ecs.Map1 on every call (components.go:18), on top
// of Entity.Stage and the handle resolve. evidence.md §4.2 measured raw
// ecs.NewMap1 at about 50 ns, 2 allocations and 113 B per call against 1.7 ns
// for a cached Map1 (about 29x), and called the 50 ns a lower bound because
// the real Get adds the resolve. These sub-benchmarks measure the real Get:
//
//   - mmokit: the entity comes from mmokit.EntityFromECS, the per-tick query
//     idiom, so the handle is cached and resolveHandle is one World.Alive.
//   - mmokit-bynetid: the entity comes from mmokit.EntityByNetID, so every
//     call also pays the LookupNetID map lookup; resolveHandle has a value
//     receiver (pkg/universe/entity.go:60), so the cache never fills.
//   - ark: a Map1 built once and reused, with Get's own HasAll-then-Get, so
//     the pair differs only in the facade overhead.
func BenchmarkComponentGet(b *testing.B) {
	b.Run("mmokit", func(b *testing.B) {
		stage, h := newComponentBenchEntity(b)
		e := mmokit.EntityFromECS(stage, h)
		var sum float32
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sum += mmokit.Get[component.Position](e).X
		}
		b.StopTimer()
		ecsAccessSink = sum
	})
	b.Run("mmokit-bynetid", func(b *testing.B) {
		stage, _ := newComponentBenchEntity(b)
		e := mmokit.EntityByNetID(stage, componentBenchNetID)
		var sum float32
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			sum += mmokit.Get[component.Position](e).X
		}
		b.StopTimer()
		ecsAccessSink = sum
	})
	b.Run("ark", func(b *testing.B) {
		stage, h := newComponentBenchEntity(b)
		m := ecs.NewMap1[component.Position](stage.ECSWorld())
		var sum float32
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if m.HasAll(h) {
				sum += m.Get(h).X
			}
		}
		b.StopTimer()
		ecsAccessSink = sum
	})
}

// BenchmarkComponentHas is the Has counterpart of BenchmarkComponentGet:
// mmokit.Has builds a fresh ecs.Map1 per call (components.go:35) against a
// cached Map1's HasAll.
func BenchmarkComponentHas(b *testing.B) {
	b.Run("mmokit", func(b *testing.B) {
		stage, h := newComponentBenchEntity(b)
		e := mmokit.EntityFromECS(stage, h)
		var n float32
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if mmokit.Has[component.Position](e) {
				n++
			}
		}
		b.StopTimer()
		ecsAccessSink = n
	})
	b.Run("ark", func(b *testing.B) {
		stage, h := newComponentBenchEntity(b)
		m := ecs.NewMap1[component.Position](stage.ECSWorld())
		var n float32
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if m.HasAll(h) {
				n++
			}
		}
		b.StopTimer()
		ecsAccessSink = n
	})
}

// BenchmarkComponentSet is the Set counterpart of BenchmarkComponentGet, on
// the overwrite path (the entity already has the component): mmokit.Set adds a
// World.Alive check and builds a fresh ecs.Map1 per call (components.go:76)
// against Set's own HasAll-then-write through a cached Map1.
func BenchmarkComponentSet(b *testing.B) {
	b.Run("mmokit", func(b *testing.B) {
		stage, h := newComponentBenchEntity(b)
		e := mmokit.EntityFromECS(stage, h)
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			mmokit.Set(e, component.Position{X: float32(i)})
		}
		b.StopTimer()
		ecsAccessSink = ecs.NewMap1[component.Position](stage.ECSWorld()).Get(h).X
	})
	b.Run("ark", func(b *testing.B) {
		stage, h := newComponentBenchEntity(b)
		m := ecs.NewMap1[component.Position](stage.ECSWorld())
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			if m.HasAll(h) {
				*m.Get(h) = component.Position{X: float32(i)}
			}
		}
		b.StopTimer()
		ecsAccessSink = m.Get(h).X
	})
}
