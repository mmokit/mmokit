package universe

import (
	"strconv"
	"testing"

	"github.com/mlange-42/ark/ecs"
	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/replication"
	"github.com/mmokit/mmokit/pkg/spatial"
)

// borderBenchProfiles are the two dimension profiles the border benchmarks run
// under. The border header is dimension-selected (26 bytes in 2D, 37 in 3D;
// see border_header.go), so a single-profile number says nothing about the
// other profile's wire cost or decode work.
var borderBenchProfiles = []struct {
	name string
	dim  Dimension
}{
	{"2d", Dimension2D},
	{"3d", Dimension3D},
}

// newBorderBenchStage builds a Stage at cell running under profile d, with the
// replication registry production gives every Stage.
//
// Stage.Dimension reads the profile through the owning Process
// (pkg/universe/stage.go:552), and both border paths ask it per entry:
// ApplyBorderFrame via parseBorderHeader (stage.go:1320) and the encoder via
// appendBorderHeader (border_replication.go:202). A bare Process carrying only
// Config.Dimension is enough; nothing else on either path reads the process.
//
// newTestCellStage leaves the registry empty (NewStage creates a fresh one,
// stage.go:217-218), and an empty registry makes scanEntityComponents emit a
// bare 2-byte count: no Scan, no marshal, and a 2-byte baseline compare. So
// Motion and then Collider are registered here, in production's order
// (coordinator.go:2590 and :2553), which is unconditional there. Collider is
// not in skipOnBorder (component_registry.go:85-90), so it rides the border
// tail; Motion contributes nothing for an entity that lacks it.
func newBorderBenchStage(d Dimension, cell CellID) *Stage {
	stage := newTestCellStage(&testing.T{}, cell)
	stage.coord = &Process{cfg: Config{Dimension: d}}
	world := stage.ECSWorld()
	RegisterComponent(stage.ReplicationRegistry(), ecs.NewMap1[component.Motion](world))
	RegisterComponent(stage.ReplicationRegistry(), ecs.NewMap1[component.Collider](world))
	return stage
}

// reportBorderFrameBytes reports the wire size of frame measured from its
// real buffers: the mean DeltaBuf length per entity and the encoded frame
// length, which adds the frame header and the per-entry fixed fields.
func reportBorderFrameBytes(b *testing.B, frame replication.Frame) {
	b.Helper()
	if len(frame.Entries) == 0 {
		b.Fatal("border frame has no entries")
	}
	var deltaBytes int
	for _, e := range frame.Entries {
		deltaBytes += len(e.DeltaBuf)
	}
	b.ReportMetric(float64(deltaBytes)/float64(len(frame.Entries)), "bytes/entity")
	b.ReportMetric(float64(len(frame.Encode())), "bytes/frame")
}

// BenchmarkApplyBorderFrame_LargeFrame measures the per-entity cost of
// applying a decoded border frame to update existing replicas. Uses a single
// large frame with 500 entries to approximate a busy border with steady
// neighbor traffic. The frame is applied once before the timer so every timed
// iteration takes the update path; previously the first iteration created the
// replicas, so the result depended on b.N and a short run measured only
// creation.
//
// It runs once per dimension profile because the header layout, and with it
// the decode work and the bytes per entity, differ between them. Each entry is
// the production header encoder's output (appendBorderHeader) followed by an
// empty component tail, the minimum-tail case: in 2D that is byte-identical
// to buildWireEntry, so the 2d sub-benchmark keeps parity with the earlier
// numbers, and the Collider tail production also sends is left to
// BenchmarkBorderEncode. bytes/entity is the measured DeltaBuf length: it
// used to be the constant 14+18, which matched neither the DeltaBuf nor the
// wire.
func BenchmarkApplyBorderFrame_LargeFrame(b *testing.B) {
	for _, p := range borderBenchProfiles {
		b.Run(p.name, func(b *testing.B) {
			base := newBorderBenchStage(p.dim, CellID{X: 1, Y: 0})

			const n = 500
			entries := make([]replication.FrameEntry, n)
			for i := range n {
				buf := appendBorderHeader(nil, p.dim,
					1100+float32(i%200), 500+float32(i%100), 0, 10, 50, 25, 0,
					component.RotationIdentity(), 0)
				entries[i] = replication.FrameEntry{
					NetID:    replication.NetID{ID: uint32(i + 1), Epoch: 0},
					Kind:     1,
					DeltaBuf: append(buf, 0, 0), // empty component tail
				}
			}
			frame := replication.Frame{Entries: entries}

			// ApplyBorderFrame skips an entry whose header does not parse,
			// so a profile mismatch would benchmark an empty loop.
			if _, _, ok := parseBorderHeader(entries[0].DeltaBuf, base.Dimension()); !ok {
				b.Fatalf("%s entry does not parse under the stage's profile", p.name)
			}
			base.ApplyBorderFrame(frame, "source") // create the replicas

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				base.ApplyBorderFrame(frame, "source")
			}
			b.StopTimer()

			if got := len(base.replicaNetIDs); got != n {
				b.Fatalf("replicas after apply = %d, want %d", got, n)
			}
			reportBorderFrameBytes(b, frame)
		})
	}
}

// BenchmarkBorderEncode measures the send side of border replication for one
// neighbor and one tick, which the repository had no benchmark for: the
// candidate walk with its edge-proximity filter (BorderDispatcher.candidatesFor),
// the shared Dispatcher.Walk that runs each entry's Build closure (header
// encode, component-tail scan and baseline compare), Frame.Encode as
// CellViewer.Send does it, and the push-set rotation. It is
// BorderDispatcher.Tick for a single viewer minus the bridge hand-off.
//
// The stage carries production's replication registry (newBorderBenchStage),
// and every entity a ship-like box Collider, so each Build runs the real
// Collider Scan and reflective marshal and compares a real tail against the
// baseline. Every entity sits inside the east edge strip, so all N reach the
// frame. The first borderLifecycleFullTailFrames ticks run before the timer:
// after them an unchanged tail is sent as the 2-byte sentinel, and the timed
// ticks keep the forced full resync every borderFullResyncInterval ticks, as
// production does. The timed loop does nothing but that work.
//
// The byte metrics come from the real DeltaBufs and encoded frames of one
// further resync interval, run after the timer: bytes/entity and bytes/frame
// are its means, which mix steady ticks and the resync tick in production's
// ratio; steady-bytes/entity is a tick that sends the sentinel and
// resync-bytes/entity the tick that sends the full Collider tail.
func BenchmarkBorderEncode(b *testing.B) {
	for _, p := range borderBenchProfiles {
		b.Run(p.name, func(b *testing.B) {
			for _, n := range []int{100, 500} {
				b.Run(strconv.Itoa(n), func(b *testing.B) {
					benchmarkBorderEncode(b, p.dim, n)
				})
			}
		})
	}
}

// borderEncodeFixture is one cell with n ship-like entities in its east edge
// strip and one east neighbour viewer, past the full-tail lifecycle: the
// workload BenchmarkBorderEncode times and TestBorderEncodeAllocBudget
// (MOD-0.4) ratchets.
type borderEncodeFixture struct {
	bd   *BorderDispatcher
	nv   *CellViewer
	tick uint64
}

// encodeTick runs one tick of border encode for the fixture's viewer and
// returns the frame and its wire bytes.
func (f *borderEncodeFixture) encodeTick() (replication.Frame, []byte) {
	frame := f.bd.disp.Walk(f.nv, f.tick, f.bd.candidatesFor(f.nv, f.tick))
	wire := frame.Encode()
	f.nv.SwapInSet()
	f.tick++
	return frame, wire
}

func newBorderEncodeFixture(d Dimension, n int) *borderEncodeFixture {
	base := newBorderBenchStage(d, CellID{X: 0, Y: 0})
	world := base.ECSWorld()
	posMap := ecs.NewMap1[component.Position](world)
	velMap := ecs.NewMap1[component.Velocity](world)
	rotMap := ecs.NewMap1[component.Rotation](world)
	nidMap := ecs.NewMap1[component.NetworkID](world)
	kindMap := ecs.NewMap1[component.EntityKind](world)
	colMap := ecs.NewMap1[component.Collider](world)

	// A ship-like box, as examples/space's ships spawn: LayerEntity, with
	// Radius bounding the box in every axis the profile uses.
	col := component.Collider{Radius: 10, Width: 16, Height: 12, Layer: spatial.LayerEntity, Shape: component.ShapeBox}
	if d == Dimension3D {
		col.Depth, col.Radius = 8, 11
	}

	cellSize := base.CellSize()
	for i := range n {
		// A 2D profile never carries Z; giving it one only in 3D keeps the
		// 2D entities shaped like real 2D entities.
		var z, vz float32
		if d == Dimension3D {
			z, vz = float32(i%16), 3
		}
		ent := world.NewEntity()
		// 10-249 units inside the east edge: within the enter margin
		// (the stage's 300-unit AoI radius), spread along the whole edge.
		posMap.Add(ent, &component.Position{
			X: cellSize - 10 - float32(i%240),
			Y: float32(i) * cellSize / float32(n),
			Z: z,
		})
		velMap.Add(ent, &component.Velocity{X: 50, Y: -25, Z: vz})
		rot := component.RotationFromYaw(float32(i%360) * 0.0174533)
		rotMap.Add(ent, &rot)
		nidMap.Add(ent, &component.NetworkID{ID: uint32(i + 1), Epoch: 1})
		kindMap.Add(ent, &component.EntityKind{Type: 1})
		colMap.Add(ent, &col)
	}

	bd := NewBorderDispatcher(base, nil)
	bx, by := neighborBoundaryMidpoint(CellID{X: 0, Y: 0}, 1, 0, cellSize)
	nv := NewCellViewer("east-neighbor", CellViewerID("east-neighbor"), bx, by, nil, nil, nil, cellSize)
	nv.SetDirection(1, 0)

	f := &borderEncodeFixture{bd: bd, nv: nv, tick: 1}
	for range borderLifecycleFullTailFrames {
		f.encodeTick()
	}
	return f
}

func benchmarkBorderEncode(b *testing.B, d Dimension, n int) {
	f := newBorderEncodeFixture(d, n)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		f.encodeTick()
	}
	b.StopTimer()

	var deltaBytes, wireBytes int
	var steady, resync float64
	for range borderFullResyncInterval {
		isResync := uint32(f.tick)%borderFullResyncInterval == 0
		frame, wire := f.encodeTick()
		if len(frame.Entries) != n {
			b.Fatalf("frame carries %d entries, want %d", len(frame.Entries), n)
		}
		var frameDelta int
		for _, e := range frame.Entries {
			frameDelta += len(e.DeltaBuf)
		}
		if isResync {
			resync = float64(frameDelta) / float64(n)
		} else {
			steady = float64(frameDelta) / float64(n)
		}
		deltaBytes += frameDelta
		wireBytes += len(wire)
	}
	// Equal sizes mean the tail is empty, so no Scan or marshal ran and the
	// timed ticks measured the header alone.
	if resync <= steady {
		b.Fatalf("resync tail (%v bytes/entity) is not larger than the sentinel (%v)", resync, steady)
	}

	b.ReportMetric(float64(deltaBytes)/float64(n*int(borderFullResyncInterval)), "bytes/entity")
	b.ReportMetric(float64(wireBytes)/float64(borderFullResyncInterval), "bytes/frame")
	b.ReportMetric(steady, "steady-bytes/entity")
	b.ReportMetric(resync, "resync-bytes/entity")
}

// BenchmarkBorderFrame_EncodeDecodeRoundTrip measures the cost of one
// full Frame encode + decode cycle at a typical per-tick frame size.
// Matches what CellViewer.Send + Cell.processMessage will exercise in
// production.
func BenchmarkBorderFrame_EncodeDecodeRoundTrip(b *testing.B) {
	const n = 100
	entries := make([]replication.FrameEntry, n)
	for i := 0; i < n; i++ {
		entries[i] = replication.FrameEntry{
			NetID:    replication.NetID{ID: uint32(i + 1), Epoch: 0},
			Kind:     1,
			DeltaBuf: buildWireEntry(float32(100+i), float32(200+i), 5, 10, -10),
		}
	}
	frame := replication.Frame{
		ViewerID:   1,
		SenderNode: 42,
		Tick:       0,
		Entries:    entries,
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		wire := frame.Encode()
		decoded, err := replication.DecodeFrame(wire)
		if err != nil {
			b.Fatal(err)
		}
		if len(decoded.Entries) != n {
			b.Fatalf("round-trip lost entries: got %d", len(decoded.Entries))
		}
	}
	b.StopTimer()

	// Report encoded frame size so regressions are visible in the bench output.
	wire := frame.Encode()
	b.ReportMetric(float64(len(wire)), "bytes/frame")
	b.ReportMetric(float64(len(wire))/float64(n), "bytes/entity")
}
