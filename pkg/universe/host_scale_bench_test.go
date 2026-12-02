package universe

import (
	"context"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/net"
	"github.com/mmokit/mmokit/pkg/query"
	"github.com/mmokit/mmokit/pkg/replication"
	"github.com/mmokit/mmokit/pkg/spatial"
	"github.com/mmokit/mmokit/pkg/system"
)

// Host-scale baseline (MOD-0.3). The endstate's open question on tick
// staggering and per-cell pool caps (endstate §18) is measured on one host
// running 32 cells; MOD-3.13 adds the staggered variant to this benchmark and
// MOD-5.6 profiles it for reflection on the tick path.
//
// Load shape, per cell (8×4 grid of 1024-unit cells, one colocated host):
//   - hostBenchBots moving entities (Position, Velocity, Collider, EntityKind),
//     spawned through Stage.Spawn at seeded random positions and headings.
//     The production PhysicsSystem integrates them; hostBenchSystem bounces
//     each one hostBenchEdgeBand inside the cell edge, so none ever crosses a
//     cell line (no handoffs), and keeps the spatial grid current the way the
//     facade's SpatialSystem does (spatial_system.go).
//   - The first hostBenchViewers bots are players: each has a fake connection
//     and receives a replication frame every tick from a production
//     ReplicationSystem with an AoI of hostBenchAoI.
//   - hostBenchAoI is also the process AoI, which is the border-replication
//     margin (border_replication.go:102), so bots within it of a neighbour
//     cell are border-replicated to that neighbour every tick and show up in
//     its viewers' frames, as on a real host.
//
// The cells run on their own goroutines and real slot timers at the engine
// default 20 Hz, exactly as the colocated fixture starts them; nothing is
// stepped by hand. Every cell wakes at the same slot boundary of the cluster
// clock, so the 32 ticks start together (no staggering). One op is one host
// tick: the benchmark waits until the 32 cells have completed 32 more ticks
// between them. ns/op is therefore the wall time of a host tick, about the
// 50 ms period while every cell keeps up and longer once overrunning cells
// start skipping slots.
//
// Tick timing is the engine's own. Each cell's GameLoop records its tick
// duration in Engine.Perf (TickProfile, pkg/engine/perf.go) and compares it
// against the tick budget in Engine.Metrics.RecordTick
// (pkg/metrics/cell_metrics.go). After a warm-up the benchmark resets each
// profile and samples each counter on that cell's loop goroutine through
// RunOnLoop, and reads both again after the timed loop. The reads go cell by
// cell and each waits for a loop drain, so a cell's window brackets the timed
// loop by up to about a second of ticks on each side:
//   - p50-tick-ms: median over cells of each cell's p50 tick duration.
//   - p99-tick-ms: worst cell's p99 tick duration. The budget is per cell, so
//     the worst cell is the one that dilates first.
//   - max-tick-ms: longest single tick on any cell.
//   - overruns: cell ticks in the window that took longer than the period,
//     from the engine's own over-budget counter.
//   - overrun-%: overruns as a percentage of the window's cell ticks.
//
// Density: 1000 bots and 50 players per cell (32,000 entities and 1,600
// players on the host) keeps every cell inside its budget on the 8 CPUs G-bench
// pins, with the worst cell's p99 within sight of the 50 ms period. A
// regression therefore shows up as overruns, and an improvement as headroom.
//
// TickProfile keeps the last 1000 ticks per cell, so above 1000 host ticks the
// percentiles describe the window's tail. Allocation figures from -benchmem are
// process-wide per host tick. Run it with -benchtime=10s (about 200 host
// ticks): the default 1 s gives about 20 ticks per cell, too few for a p99.
const (
	hostBenchCellsX           = 8
	hostBenchCellsY           = 4
	hostBenchCells            = hostBenchCellsX * hostBenchCellsY
	hostBenchBots             = 1000
	hostBenchViewers          = 50
	hostBenchAoI      float32 = 256
	hostBenchEdgeBand float32 = 32
	hostBenchSpeed    float32 = 60
	hostBenchKind     uint8   = 61
	// hostBenchWarmup host ticks before the window: the first frames are
	// fresh snapshots and the first border pushes create replicas.
	hostBenchWarmup = 20
	// hostBenchEnvTypeID stands in for the WorldDelta type ID, which only the
	// root package registers; the envelope is the production encoder.
	hostBenchEnvTypeID uint32 = 0x7e57f00d
	// hostBenchStall fails a wait that sees no host tick complete.
	hostBenchStall = 30 * time.Second
)

func BenchmarkHost32Cells(b *testing.B) {
	quietStdLog(b)
	run := newHostBenchRun(b)
	fx := newColocatedFixture(b, FixtureConfig{
		CellsX:    hostBenchCellsX,
		CellsY:    hostBenchCellsY,
		AoIRadius: hostBenchAoI,
		Systems: []engine.SystemDef{
			{Name: "Physics", Factory: func() engine.System { return &system.PhysicsSystem{} }},
			{Name: "HostBench", Factory: func() engine.System { return &hostBenchSystem{run: run} }},
		},
	})
	cells := make([]*Cell, 0, hostBenchCells)
	for _, key := range sortedKeys(defaultRoundRobinLayout(hostBenchCellsX, hostBenchCellsY, fx.HostIDs())) {
		cell := fx.AnyCell(key)
		if cell == nil {
			b.Fatalf("cell %s missing", key)
		}
		cells = append(cells, cell)
	}

	if !run.waitFor(hostBenchWarmup * hostBenchCells) {
		b.Fatal("cells stopped ticking during warm-up")
	}
	before := readHostBenchCells(b, cells, true)

	b.ReportAllocs()
	b.ResetTimer()
	target := run.ticks.Load()
	for range b.N {
		target += hostBenchCells
		if !run.waitFor(target) {
			b.Fatal("cells stopped ticking")
		}
	}
	b.StopTimer()
	after := readHostBenchCells(b, cells, false)

	var cellTicks, overruns, frames uint64
	p50s := make([]float64, 0, len(cells))
	var p99, maxTick time.Duration
	for i := range cells {
		cellTicks += after[i].tick - before[i].tick
		overruns += after[i].overruns - before[i].overruns
		frames += after[i].frames - before[i].frames
		p50s = append(p50s, float64(after[i].stats.P50))
		p99 = max(p99, after[i].stats.P99)
		maxTick = max(maxTick, after[i].stats.Max)
	}
	if frames == 0 {
		b.Fatal("no replication frames were sent in the window; the load is not running")
	}
	slices.Sort(p50s)
	ms := float64(time.Millisecond)
	b.ReportMetric(p50s[len(p50s)/2]/ms, "p50-tick-ms")
	b.ReportMetric(float64(p99)/ms, "p99-tick-ms")
	b.ReportMetric(float64(maxTick)/ms, "max-tick-ms")
	b.ReportMetric(float64(overruns), "overruns")
	b.ReportMetric(100*float64(overruns)/float64(cellTicks), "overrun-%")
}

// quietStdLog discards the standard logger, which pkg/logger writes through,
// until b's cleanups have run. Process startup and teardown log while the
// benchmark's result line is half printed, which breaks the line for
// benchstat, and Stage.Spawn logs one line per entity (spawn.go:158).
// Registered first, so it is restored after the fixture's teardown.
func quietStdLog(b *testing.B) {
	prev := log.Writer()
	log.SetOutput(io.Discard)
	b.Cleanup(func() { log.SetOutput(prev) })
}

// hostBenchRun is shared by every cell's hostBenchSystem and the benchmark
// goroutine. ticks counts completed cell ticks across the host.
type hostBenchRun struct {
	ticks  atomic.Int64
	want   atomic.Int64
	signal chan struct{}
	// stall fails a wait whose ticks never come. One timer re-armed per wait
	// (Reset does not allocate), so waiting adds nothing to allocs/op.
	stall *time.Timer
}

func newHostBenchRun(b *testing.B) *hostBenchRun {
	r := &hostBenchRun{signal: make(chan struct{}, 1), stall: time.NewTimer(hostBenchStall)}
	r.want.Store(math.MaxInt64)
	b.Cleanup(func() { r.stall.Stop() })
	return r
}

// tick runs on a cell loop goroutine at the end of hostBenchSystem.Update.
func (r *hostBenchRun) tick() {
	if r.ticks.Add(1) >= r.want.Load() {
		select {
		case r.signal <- struct{}{}:
		default:
		}
	}
}

// waitFor blocks until ticks reaches n. It reports false if the host makes
// no progress to n within hostBenchStall.
func (r *hostBenchRun) waitFor(n int64) bool {
	r.want.Store(n)
	r.stall.Reset(hostBenchStall)
	for r.ticks.Load() < n {
		select {
		case <-r.signal:
		case <-r.stall.C:
			return false
		}
	}
	return true
}

// hostBenchCellSample is one cell's engine counters, read on its loop.
type hostBenchCellSample struct {
	tick     uint64
	overruns uint64
	frames   uint64
	stats    engine.TimingStats
}

// readHostBenchCells reads every cell's counters on that cell's loop
// goroutine. With reset set it also clears the tick profile, so the window's
// percentiles exclude warm-up.
//
// The engine's over-budget counter is cumulative and exposed only as
// OverbudgetPct (overbudget/total). Total is the number of RecordTick calls,
// which is Engine.Tick-1 here: a loop job runs mid-tick, after the increment
// and before that tick's RecordTick. Both are read in one job, so the product
// recovers the exact count.
func readHostBenchCells(b *testing.B, cells []*Cell, reset bool) []hostBenchCellSample {
	b.Helper()
	out := make([]hostBenchCellSample, len(cells))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i, cell := range cells {
		eng := cell.Engine
		err := eng.RunOnLoop(ctx, func() error {
			s := &out[i]
			s.tick = uint64(eng.Tick)
			recorded := float64(eng.Tick - 1)
			s.overruns = uint64(math.Round(eng.Metrics.Snapshot().Tick.OverbudgetPct * recorded))
			for _, sys := range cell.Loop.Systems() {
				if hs, ok := sys.(*hostBenchSystem); ok {
					s.frames = hs.sink.frames
				}
			}
			if reset {
				eng.Perf.Reset()
			} else {
				s.stats = eng.Perf.Stats().Total
			}
			return nil
		})
		if err != nil {
			b.Fatalf("read cell %s: %v", cell.MeshID(), err)
		}
	}
	return out
}

// hostBenchSystem is the per-cell game: bot steering, the spatial-grid
// update and replication to the cell's players, in that order, after the
// production PhysicsSystem has integrated positions.
type hostBenchSystem struct {
	engine.SystemBase
	run   *hostBenchRun
	stage *Stage
	grid  *spatial.HashGrid
	pos   *ecs.Map1[component.Position]
	vel   *ecs.Map1[component.Velocity]
	bots  []ecs.Entity
	sink  *hostBenchSink
	repl  *system.ReplicationSystem

	// Every entity the grid should hold, replicas included, as the facade's
	// SpatialSystem queries them.
	spatial query.Query[struct {
		Pos *component.Position
		Col *component.Collider
		Net *component.NetworkID
		Rot *component.Rotation `ecs:"optional"`
	}]
}

func (s *hostBenchSystem) InitStage(stage *Stage) { s.stage = stage }

func (s *hostBenchSystem) Init() {
	s.spatial.With(query.IncludeAll())
	w, eng := s.ECSWorld(), s.Engine()
	s.grid = s.stage.SpatialGrid()
	s.pos = ecs.NewMap1[component.Position](w)
	s.vel = ecs.NewMap1[component.Velocity](w)

	cell := s.stage.Cell()
	rng := rand.New(rand.NewPCG(uint64(cell.X), uint64(cell.Y)))
	lo, span := hostBenchEdgeBand, s.stage.CellSize()-2*hostBenchEdgeBand
	s.bots = make([]ecs.Entity, hostBenchBots)
	for i := range s.bots {
		heading := rng.Float64() * 2 * math.Pi
		s.bots[i] = s.stage.Spawn(
			component.Position{X: lo + rng.Float32()*span, Y: lo + rng.Float32()*span},
			component.Velocity{X: hostBenchSpeed * float32(math.Cos(heading)), Y: hostBenchSpeed * float32(math.Sin(heading))},
			component.Collider{Radius: 8},
			component.EntityKind{Type: hostBenchKind},
		).Handle()
	}

	viewers := make([]system.ViewerInfo, hostBenchViewers)
	for i := range viewers {
		viewers[i] = system.ViewerInfo{ConnID: uint32(i + 1), Entity: s.bots[i]}
	}
	s.sink = &hostBenchSink{}
	reg := system.NewReplicatorRegistry()
	reg.Register(system.AutoReplicator(hostBenchKind,
		system.EntryPosition(), system.QVelocity(s.vel, 1000),
		system.QSize(ecs.NewMap1[component.Collider](w), 500)))
	// The facade's DefaultReplicationConfig (mmokit.go:782) minus the
	// player-session plumbing: fixed viewers, a sink instead of ConnMgr.
	s.repl = system.NewReplicationSystem(system.ReplicationConfig{
		World:       w,
		SpatialGrid: s.grid,
		Viewers:     &hostBenchViewerSource{pos: s.pos, viewers: viewers},
		Frame: system.NewBinaryFrameWriterWithMetadata(s.sink, func(_ *system.ReplicationFrame, body []byte) []byte {
			return EncodeTypedEventFrame(hostBenchEnvTypeID, body)
		}),
		Replicators:  reg,
		GetTick:      func() uint32 { return eng.Tick },
		RemovedIDs:   eng.SampleRemovedNetIDs,
		ClusterClock: s.stage.ClusterClock(),
		SlotRate:     eng.SlotRate(),
		AoIRadius:    s.stage.GetAoIRadius(),
		AckMode:      replication.AckReliable,
	})
}

func (s *hostBenchSystem) Update(dt float32) {
	lo, hi := hostBenchEdgeBand, s.stage.CellSize()-hostBenchEdgeBand
	for _, e := range s.bots {
		p, v := s.pos.Get(e), s.vel.Get(e)
		if (p.X < lo && v.X < 0) || (p.X > hi && v.X > 0) {
			v.X = -v.X
		}
		if (p.Y < lo && v.Y < 0) || (p.Y > hi && v.Y > 0) {
			v.Y = -v.Y
		}
	}
	for e, q := range s.spatial.Iter {
		entry := spatial.EntryFrom(e, q.Pos, q.Col, q.Rot)
		if s.grid.IsRegistered(e) {
			s.grid.Update(entry)
		} else {
			s.grid.Register(entry)
		}
	}
	s.repl.Update(dt)
	s.run.tick()
}

// hostBenchViewerSource reports the player bots at their current positions.
type hostBenchViewerSource struct {
	pos     *ecs.Map1[component.Position]
	viewers []system.ViewerInfo
}

func (v *hostBenchViewerSource) ActiveViewers() []system.ViewerInfo {
	for i := range v.viewers {
		p := v.pos.Get(v.viewers[i].Entity)
		v.viewers[i].X, v.viewers[i].Y = p.X, p.Y
	}
	return v.viewers
}

// hostBenchSink is the cell's fake connections. It drops each frame after
// counting it, keeps no reference, and reports a reliable-ordered enqueue,
// as a WebSocket Conn.Send does, so baselines commit synchronously. Only the
// owning cell's loop goroutine touches it.
type hostBenchSink struct {
	frames uint64
}

func (s *hostBenchSink) Send(uint32, []byte) net.SendResult {
	s.frames++
	return net.SendResult{Disposition: net.SendQueued, Delivery: net.DeliveryReliableOrdered}
}
func (s *hostBenchSink) SendReliable(connID uint32, data []byte) net.SendResult {
	return s.Send(connID, data)
}
func (*hostBenchSink) InjectInput(uint32, []byte)   {}
func (*hostBenchSink) DrainInput(uint32) [][]byte   { return nil }
func (*hostBenchSink) DrainOpInput(uint32) [][]byte { return nil }

var _ net.ConnSender = (*hostBenchSink)(nil)
