package mmokit

import (
	"strconv"
	"testing"

	"github.com/mmokit/mmokit/pkg/system"
	pkguniverse "github.com/mmokit/mmokit/pkg/universe"
)

// BenchmarkEnvelope measures the per-viewer WorldDelta envelope: the step that
// wraps one viewer's already-encoded replication body as a typed-event frame,
// once per viewer per tick (MOD-0.2, reproducing evidence.md §3.2).
//
// The call is makeWorldDeltaFrame, the closure body DefaultReplicationConfig
// installs as the BinaryFrameWriter's envelope (mmokit.go:839-842). It boxes a
// WorldDelta and hands it to BuildTypedEventFrameRaw (pkg/universe/stage.go:818),
// which allocates and copies twice:
//
//   - ReflectMarshal sizes the struct and copies the body into a fresh buffer
//     behind its u32 length prefix (pkg/universe/reflect_marshal.go:186);
//   - EncodeTypedEventFrame allocates the frame and copies that buffer again
//     behind the 9-byte channel/typeID/length header
//     (pkg/universe/typed_event_frame.go:12-18).
//
// The third allocation is the *WorldDelta itself, which escapes through the
// any parameter of ReflectMarshal. A hand-written envelope is one make and one
// copy. The first copy evidence §3.2 counts, encoder buffer to wireData
// (pkg/system/frame_writer.go:126-127), happens in the writer before the
// envelope is called and is deliberately outside this benchmark, so B/op and
// allocs/op here are the envelope's own and compare directly with the table.
//
// Sizes are bytes of replication body: a small delta, a busy viewer, and the
// roughly 35 KB per-viewer frame of evidence §2.2 (100 viewers x 1000
// entities). The body content is opaque to the envelope (it is only copied),
// so a fixed fill is as good as a real delta stream. wire-B/frame is the frame
// length the transport receives.
func BenchmarkEnvelope(b *testing.B) {
	// The registry WorldDelta is registered on in production: New calls
	// bootstrapWire (mmokit.go:900), which calls registerEngineTypedEvents
	// (bootstrap_wire.go:34, event_messages.go:145-152). Building a whole
	// Process for one map entry would only add noise to the setup.
	wire := pkguniverse.NewWireRegistry()
	registerEngineTypedEvents(wire)

	// Mid-session frame metadata as BinaryFrameWriter passes it. Only
	// StreamEpoch reaches the wire; the rest is there so the frame is not a
	// zero value standing in for a real one.
	frame := &system.ReplicationFrame{
		Tick:        12_000,
		Seq:         11_874,
		StreamEpoch: 3,
		Viewer:      &system.ViewerInfo{ConnID: 17, X: 512, Y: 384, StreamEpoch: 3},
	}

	for _, size := range []int{512, 4096, 35840} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			body := make([]byte, size)
			for i := range body {
				body[i] = byte(i * 31)
			}
			out := makeWorldDeltaFrame(wire, frame, body)
			if out == nil {
				b.Fatal("makeWorldDeltaFrame returned nil: WorldDelta not registered or marshal failed")
			}

			b.SetBytes(int64(size))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				out = makeWorldDeltaFrame(wire, frame, body)
			}
			b.StopTimer()

			b.ReportMetric(float64(len(out)), "wire-B/frame")
			envelopeSink = out
		})
	}
}

// envelopeSink keeps the last frame reachable so the compiler cannot discard
// the envelope work.
var envelopeSink []byte
