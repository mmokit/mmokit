package universe

import (
	"testing"
)

// codecParallelMsg is the 6-field, 22-byte struct of the codec-cost table in
// docs/programs/modernization/evidence.md §3.3 (414 ns, 1 alloc
// single-threaded): flat fixed-width fields, so every byte of the cost is the
// codec's per-field walk, not string or slice handling. ReflectMarshal needs no
// registration, so this type is invisible to every registry other tests touch.
type codecParallelMsg struct {
	NetID   uint32
	X       float32
	Y       float32
	Heading float32
	Speed   uint16
	Seq     uint32
}

// codecParallelWireBytes is codecParallelMsg's encoded size: five 4-byte
// fields and one 2-byte field.
const codecParallelWireBytes = 22

// BenchmarkCodecParallel measures how the reflection codec scales across cores.
//
// It exists because ReflectMarshal calls LookupReflectCodec once per exported
// field in each of its two walks, structSize (reflect_marshal.go:383) and
// marshalStruct (reflect_marshal.go:475): twelve registry reads for this
// six-field struct. The same codec encodes border and transfer component
// blobs for every entity on every cell of a host, so the registry is shared
// by every cell loop on the machine. Until MOD-0.19 each read took a
// process-wide RWMutex read lock; the registry is now an atomically swapped
// immutable map (pkg/universe/reflect_codec_registry.go). Evidence §3.1 measured 1.07-1.25x the single-core
// throughput on 20 threads, with 75.7% of parallel CPU in LookupReflectCodec,
// most of it the RWMutex reader-count atomic add. This is a committed
// reproduction of that measurement, using the §3.3 six-field struct; the
// original harness was never committed and did not name its struct.
//
// How to read it: run with G-bench-scale (-cpu 1,20, no taskset). Under
// RunParallel, ns/op is wall time divided by total ops across all goroutines,
// so
//
//	scaling = ns/op at -cpu 1 / ns/op at -cpu 20
//
// 20 is perfect scaling; 1 means twenty cores do the work of one. Before
// MOD-0.19 it was 1.02x; with the lock-free registry it is about 9.5x, and
// about 13x with GOGC=off. The gap is the one output buffer per call and
// the GC it drives, not contention (evidence-2026-11-25.md §5). allocs/op
// should stay at 1 at every -cpu: a change there is a codec change, not a
// contention change.
func BenchmarkCodecParallel(b *testing.B) {
	src := codecParallelMsg{NetID: 4242, X: 1100.5, Y: -512.25, Heading: 1.5708, Speed: 320, Seq: 77}

	// Check the shape once, outside the timer, so a struct edit that changes
	// the wire size cannot silently change what the benchmark measures.
	wire, err := ReflectMarshal(&src)
	if err != nil {
		b.Fatalf("ReflectMarshal: %v", err)
	}
	if len(wire) != codecParallelWireBytes {
		b.Fatalf("wire size = %d bytes, want %d", len(wire), codecParallelWireBytes)
	}

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		// A per-goroutine copy, so goroutines contend only on the codec's
		// lock and never on the cache line of a shared input.
		msg := src
		for pb.Next() {
			if _, err := ReflectMarshal(&msg); err != nil {
				b.Errorf("ReflectMarshal: %v", err)
				return
			}
		}
	})
	b.StopTimer()

	b.ReportMetric(float64(len(wire)), "wire-B/op")
}
