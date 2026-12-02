package system

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"runtime"
	"testing"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/engine/slotclock"
	"github.com/mmokit/mmokit/pkg/net"
	"github.com/mmokit/mmokit/pkg/quantize"
	"github.com/mmokit/mmokit/pkg/replication"
	"github.com/mmokit/mmokit/pkg/spatial"
)

// Production-scale replication baseline (MOD-0.1). Reproduces evidence.md §2.2.
//
// Kind: EntryPosition, QVelocity, QSize, QAngle, a 7-field reflected component
// and an initial-only component, both bound through ComponentByID exactly as
// RegisterKind does (kindreg.go:299). goldenScalars/goldenInitial
// (auto_replicator_golden_test.go:36-51) are that shape.
const (
	replScaleKind      uint8   = 42
	replScaleBucket    float32 = 100
	replScaleAoI       float32 = 200
	replScaleCols              = 40
	replScaleEnvHeader         = 9          // [channel u8][typeID u32][len u32], as EncodeTypedEventFrame
	replScaleEnvTypeID uint32  = 0x7e57f00d // stand-in; no WireRegistry in pkg/system
)

// replScaleConn is a byte-retaining net.ConnSender. It keeps the frame slice
// the writer hands it (the transport owns it on SendQueued, send_result.go:36-39;
// production Conn.Send enqueues without copying), so it adds no allocations.
// It deliberately implements neither TrackedReplicationSender nor
// ReplicationReceiptSource: ReliableOrdered + synchronous commit is the local
// production path (replication.go:1658).
type replScaleConn struct {
	last   [][]byte // index = connID
	bytes  uint64
	frames uint64
}

func (c *replScaleConn) Send(connID uint32, data []byte) net.SendResult {
	c.last[connID] = data
	c.bytes += uint64(len(data))
	c.frames++
	return net.SendResult{Disposition: net.SendQueued, Delivery: net.DeliveryReliableOrdered}
}
func (c *replScaleConn) SendReliable(connID uint32, data []byte) net.SendResult {
	return c.Send(connID, data)
}
func (*replScaleConn) InjectInput(uint32, []byte)   {}
func (*replScaleConn) DrainInput(uint32) [][]byte   { return nil }
func (*replScaleConn) DrainOpInput(uint32) [][]byte { return nil }

var _ net.ConnSender = (*replScaleConn)(nil)

// replScaleEnvelope stands in for mmokit's makeWorldDeltaFrame, which pkg/system
// cannot import. One make+copy, 9-byte typed-event prefix. The production
// envelope is measured by BenchmarkEnvelope in the root package (MOD-0.2).
func replScaleEnvelope(_ *ReplicationFrame, body []byte) []byte {
	out := make([]byte, replScaleEnvHeader+len(body))
	out[0] = net.ChannelEvent
	binary.LittleEndian.PutUint32(out[1:5], replScaleEnvTypeID)
	binary.LittleEndian.PutUint32(out[5:9], uint32(len(body)))
	copy(out[replScaleEnvHeader:], body)
	return out
}

// replScaleWorld holds the entities and the component maps "moving" mutates.
type replScaleWorld struct {
	world   *ecs.World
	vel     *ecs.Map1[component.Velocity]
	col     *ecs.Map1[component.Collider]
	rot     *ecs.Map1[component.Rotation]
	stats   *ecs.Map1[goldenScalars]
	entries []spatial.Entry
	phase   bool
}

func newReplScaleWorld(e int) *replScaleWorld {
	w := ecs.NewWorld()
	spawn := ecs.NewMap8[component.Position, component.NetworkID, component.EntityKind,
		component.Velocity, component.Collider, component.Rotation, goldenScalars, goldenInitial](w)
	s := &replScaleWorld{
		world:   w,
		vel:     ecs.NewMap1[component.Velocity](w),
		col:     ecs.NewMap1[component.Collider](w),
		rot:     ecs.NewMap1[component.Rotation](w),
		stats:   ecs.NewMap1[goldenScalars](w),
		entries: make([]spatial.Entry, e),
	}
	for i := range e {
		// One 80x50 patch inside grid bucket (0,0): every entity is within
		// replScaleAoI of every viewer and the ±0.25 motion never crosses a
		// bucket edge, so HashGrid.Update stays an in-place write (grid.go:126-129).
		x := float32(10 + 2*(i%replScaleCols))
		y := float32(10 + 2*(i/replScaleCols))
		rot := component.RotationFromYaw(0.5)
		ent := spawn.NewEntity(
			&component.Position{X: x, Y: y},
			&component.NetworkID{ID: uint32(i + 1)},
			&component.EntityKind{Type: replScaleKind},
			&component.Velocity{X: 1.25, Y: -2.5},
			&component.Collider{Radius: 8},
			&rot,
			&goldenScalars{F32: 1.5, U8: 7, U16: 600, U32: 70000, I16: -300, Flag: true, QNorm: 0.5},
			&goldenInitial{Label: fmt.Sprintf("npc-%04d", i), Tier: 3},
		)
		s.entries[i] = spatial.Entry{Entity: ent, X: x, Y: y}
	}
	return s
}

// replicator builds the kind the way RegisterKind does: built-in bindings plus
// ComponentByID for each bundle component (kindreg.go:299). With typed=true the
// 7-field component is the hand-written binding (evidence §2.2 "typed").
func (s *replScaleWorld) replicator(typed bool) EntityReplicator {
	st, it := reflect.TypeFor[goldenScalars](), reflect.TypeFor[goldenInitial]()
	var stats ComponentBinding = ComponentByID(s.world, ecs.TypeID(s.world, st), st)
	if typed {
		stats = replScaleTypedScalars{m: s.stats}
	}
	return AutoReplicator(replScaleKind,
		EntryPosition(), QVelocity(s.vel, 1000), QSize(s.col, 500), QAngle(s.rot),
		stats, ComponentByID(s.world, ecs.TypeID(s.world, it), it))
}

// move flips every entity between two states that differ in position (X,Y),
// velocity (X,Y, by > one qvel step at scale 1000) and one scalar (U16), so
// every pair emits a 16-byte delta: 2-byte mask (15 fields) + 4+4+2+2+2.
// Not QNorm: it hashes as uint8(v), which is 0 on [0,1) (field_writers.go:32-33).
// Allocation-free; grid may be nil (floor).
func (s *replScaleWorld) move(grid *spatial.HashGrid) {
	s.phase = !s.phase
	d, vx, vy, u := float32(-0.25), float32(1.25), float32(-2.5), uint16(600)
	if s.phase {
		d, vx, vy, u = 0.25, 2.5, -1.25, 601
	}
	for i := range s.entries {
		en := &s.entries[i]
		en.X += d
		en.Y += d
		if grid != nil {
			grid.Update(*en)
		}
		v := s.vel.Get(en.Entity)
		v.X, v.Y = vx, vy
		s.stats.Get(en.Entity).U16 = u
	}
}

type replScaleHarness struct {
	*replScaleWorld
	sys     *ReplicationSystem
	grid    *spatial.HashGrid
	conn    *replScaleConn
	viewers int
	tick    uint32
}

func newReplScaleHarness(v, e int) *replScaleHarness {
	if v > e {
		panic("viewers are a subset of the entities")
	}
	h := &replScaleHarness{
		replScaleWorld: newReplScaleWorld(e),
		grid:           spatial.NewHashGrid(replScaleBucket),
		conn:           &replScaleConn{last: make([][]byte, v+1)},
		viewers:        v,
	}
	for _, en := range h.entries {
		h.grid.Register(en)
	}
	// Viewers are the first V entities: each is in the grid, so it sees itself
	// and pairs = V*E (self is excluded only from `exited`, replication.go:1590-1596).
	vis := make([]ViewerInfo, v)
	for i := range vis {
		en := h.entries[i]
		vis[i] = ViewerInfo{ConnID: uint32(i + 1), Entity: en.Entity, X: en.X, Y: en.Y}
	}
	reg := NewReplicatorRegistry()
	reg.Register(h.replicator(false))
	h.sys = NewReplicationSystem(ReplicationConfig{
		World:       h.world,
		SpatialGrid: h.grid,
		Viewers:     &fixedViewerSource{viewers: vis},
		Frame:       NewBinaryFrameWriterWithMetadata(h.conn, replScaleEnvelope),
		Replicators: reg,
		// Production stamps through ClusterClock; nil falls back to time.Now per entry (replication.go:854-863).
		ClusterClock: &fakeClock{t: 1_000_000},
		SlotRate:     slotclock.Rate{Num: 20, Den: 1},
		AoIRadius:    replScaleAoI,
		// FullRefreshInterval and DormancyThreshold stay 0, as DefaultReplicationConfig leaves them.
		AckMode: replication.AckReliable,
		GetTick: func() uint32 { return h.tick },
	})
	return h
}

func (h *replScaleHarness) step(moving bool) {
	if moving {
		h.move(h.grid)
	}
	h.tick++
	h.sys.Update(0.05)
}

// checkSteady fails unless the last frame of every viewer is a steady-state
// frame: no fresh flag, no Full entries, E deltas (moving) or none (static).
// Guards the forceFresh/pending traps (replication.go:1658-1718).
func (h *replScaleHarness) checkSteady(tb testing.TB, moving bool) {
	tb.Helper()
	want := 0
	if moving {
		want = len(h.entries)
	}
	for id := 1; id <= h.viewers; id++ {
		f := h.conn.last[id]
		if len(f) < replScaleEnvHeader+20 {
			tb.Fatalf("conn %d: frame too short (%d bytes)", id, len(f))
		}
		hd := quantize.NewFrameDecoder(f[replScaleEnvHeader:]).Header()
		if hd.Flags&quantize.FrameFlagFreshSnapshot != 0 || hd.FullCount != 0 || int(hd.DeltaCount) != want {
			tb.Fatalf("conn %d: not steady: %+v, want %d deltas", id, hd, want)
		}
	}
}

func BenchmarkRepl(b *testing.B) {
	for _, sz := range []struct{ v, e int }{{50, 500}, {100, 1000}} {
		for _, moving := range []bool{true, false} {
			mode := "static"
			if moving {
				mode = "moving"
			}
			b.Run(fmt.Sprintf("%dx%d/%s", sz.v, sz.e, mode), func(b *testing.B) {
				h := newReplScaleHarness(sz.v, sz.e)
				// Tick 1: fresh Full+InitialData; tick 2: first deltas and
				// scratch growth; tick 3: steady state.
				for range 3 {
					h.step(moving)
				}
				h.checkSteady(b, moving)
				h.conn.bytes, h.conn.frames = 0, 0

				var m0, m1 runtime.MemStats
				runtime.ReadMemStats(&m0)
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					h.step(moving)
				}
				b.StopTimer()
				runtime.ReadMemStats(&m1)
				h.checkSteady(b, moving)

				pairs := float64(b.N) * float64(sz.v) * float64(sz.e)
				b.ReportMetric(float64(m1.Mallocs-m0.Mallocs)/pairs, "allocs/pair")
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/pairs, "ns/pair")
				b.ReportMetric(float64(h.conn.bytes)/float64(h.conn.frames), "B/frame")
			})
		}
	}
}

// replScaleTypedScalars is a hand-written goldenScalars binding, wire- and
// hash-identical to the reflected one (field_writers.go:20-88, including the
// u16-as-Float32 and qnorm-as-uint8 hash quirks).
type replScaleTypedScalars struct{ m *ecs.Map1[goldenScalars] }

func (replScaleTypedScalars) snapshotFields() []int { return []int{4, 1, 2, 4, 2, 1, 1} }
func (b replScaleTypedScalars) hash(e ecs.Entity, h *Hasher, _ *ViewerInfo, _ spatial.Entry) {
	s := b.m.Get(e)
	h.Float32(s.F32)
	h.Uint8(s.U8)
	h.Float32(float32(s.U16))
	h.Uint32(s.U32)
	h.Int32(int32(s.I16))
	h.Bool(s.Flag)
	h.Uint8(uint8(s.QNorm))
}
func (b replScaleTypedScalars) snapshot(e ecs.Entity, w *quantize.SnapshotWriter, _ *ViewerInfo, _ spatial.Entry) {
	s := b.m.Get(e)
	w.Float32(s.F32)
	w.Uint8(s.U8)
	w.Uint16(s.U16)
	w.Uint32(s.U32)
	w.Int16(s.I16)
	w.Bool(s.Flag)
	w.QNorm(s.QNorm)
}
func (replScaleTypedScalars) hasInitial() bool                                            { return false }
func (replScaleTypedScalars) initialHash(ecs.Entity, *Hasher, *ViewerInfo, spatial.Entry) {}
func (replScaleTypedScalars) initialData(_ ecs.Entity, _ *ViewerInfo, _ spatial.Entry, buf []byte) []byte {
	return buf
}
func (replScaleTypedScalars) schema() BindingSchema {
	return BindingSchema{Type: "component", StructName: "goldenScalars"}
}

// replFloor is the evidence §2.6 "Go floor": the same per-entity binding work
// (InitialHash, Hash, Snapshot) done once per entity per tick, then a dense
// per-viewer DeltaEncoder pass against [viewer][entity] baselines. No maps, no
// AoI query, no frame header, no per-pair allocation.
type replFloor struct {
	*replScaleWorld
	rep     EntityReplicator
	enc     *quantize.DeltaEncoder
	hasher  Hasher
	viewers int
	sz      int
	snaps   []byte // [entity] this tick's snapshot
	hashes  []uint64
	inits   []uint64
	base    []byte // [viewer][entity] baseline
	out     []byte // reused delta buffer, cap E*(mask+sz)
	sent    uint64
}

func newReplFloor(v, e int, typed bool) *replFloor {
	f := &replFloor{replScaleWorld: newReplScaleWorld(e), viewers: v}
	f.rep = f.replicator(typed)
	for _, n := range f.rep.SnapshotLayout() {
		f.sz += n
	}
	f.enc = quantize.NewDeltaEncoder(f.rep.SnapshotLayout()...) // as NewReplicationSystem does
	f.snaps = make([]byte, e*f.sz)
	f.hashes, f.inits = make([]uint64, e), make([]uint64, e)
	f.base = make([]byte, v*e*f.sz)
	f.out = make([]byte, 0, e*(f.enc.BitmaskSize()+f.sz))
	return f
}

// snapshotAll is the viewer-invariant pass. The per-entity SnapshotWriter
// escapes through the EntityReplicator interface: +1 alloc per entity, which is
// what evidence §2.2's 19 and 5 per entity include.
func (f *replFloor) snapshotAll() {
	for i, en := range f.entries {
		f.hasher.Reset()
		f.rep.InitialHash(&f.hasher, nil, en)
		f.inits[i] = f.hasher.Sum()
		f.hasher.Reset()
		f.rep.Hash(&f.hasher, nil, en)
		f.hashes[i] = f.hasher.Sum()
		f.rep.Snapshot(quantize.NewSnapshotWriter(f.snaps[i*f.sz:(i+1)*f.sz]), nil, en)
	}
}

// encodeAll is the per-viewer pass; MOD-4.8 replaces it with change-tick masks.
func (f *replFloor) encodeAll() {
	e := len(f.entries)
	for v := range f.viewers {
		out := f.out[:0]
		row := f.base[v*e*f.sz : (v+1)*e*f.sz]
		for i := range e {
			prev, curr := row[i*f.sz:(i+1)*f.sz], f.snaps[i*f.sz:(i+1)*f.sz]
			if d := f.enc.Encode(prev, curr, out); d != nil {
				out = d
				copy(prev, curr) // AckReliable-equivalent baseline advance
			}
		}
		f.sent += uint64(len(out))
	}
}

func (f *replFloor) tick() {
	f.move(nil)
	f.snapshotAll()
	f.encodeAll()
}

func BenchmarkReplFloor(b *testing.B) {
	for _, typed := range []bool{false, true} {
		name := "reflect"
		if typed {
			name = "typed"
		}
		b.Run(name+"/100x1000", func(b *testing.B) {
			const v, e = 100, 1000
			f := newReplFloor(v, e, typed)
			f.tick() // baselines fill from zero
			f.tick()
			f.sent = 0

			var m0, m1 runtime.MemStats
			runtime.ReadMemStats(&m0)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				f.tick()
			}
			b.StopTimer()
			runtime.ReadMemStats(&m1)

			pairs := float64(b.N) * v * e
			b.ReportMetric(float64(m1.Mallocs-m0.Mallocs)/pairs, "allocs/pair")
			b.ReportMetric(float64(m1.Mallocs-m0.Mallocs)/float64(b.N)/e, "allocs/entity")
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/pairs, "ns/pair")
			b.ReportMetric(float64(f.sent)/float64(b.N)/v, "B/viewer")
		})
	}
}
