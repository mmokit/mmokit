//go:build !race

package universe

import "testing"

// MOD-0.4 allocation ratchets for the universe-side hot paths. Each budget is
// the exact steady-state count measured on 2026-11-25; allocation counts are
// deterministic, so any added allocation fails, and any removed one must lower
// the budget here. Build-tagged !race because the race detector allocates.

// borderEncodeAllocBudget is the allocation count of one border-encode tick
// for one neighbour with 100 entities in the edge strip, in either dimension
// profile (newBorderEncodeFixture; BenchmarkBorderEncode/{2d,3d}/100).
//
// Measured 2026-11-25: 319 per tick in both profiles, about 3 per entity plus
// 19 per tick (evidence-2026-11-25.md §3.3; 1,521 at 500 entities). The
// full-resync tick allocates the same as a steady one, because the Collider
// tail is marshalled every tick and only then compared with the baseline.
//
// Lowered by MOD-4.13 (one spatial pass instead of a closure per candidate and
// a serialize-and-compare per entity) and MOD-5.6 (reflection off the border
// blobs); endstate §14 makes the whole cell loop 0 in steady state.
const borderEncodeAllocBudget = 319

// reflectMarshalAllocBudget is ReflectMarshal's allocation count for the
// 6-field, 22-byte codecParallelMsg (evidence.md §3.3; BenchmarkCodecParallel).
//
// Measured 2026-11-25: 1 per call, the output buffer (reflect_marshal.go:186).
// Lowered by MOD-3.6, which writes the frame body once into a buffer with
// header headroom instead of a fresh ReflectMarshal buffer.
const reflectMarshalAllocBudget = 1

// TestBorderEncodeAllocBudget is the MOD-0.4 border-encode ratchet.
func TestBorderEncodeAllocBudget(t *testing.T) {
	const entities = 100
	for _, p := range borderBenchProfiles {
		t.Run(p.name, func(t *testing.T) {
			f := newBorderEncodeFixture(p.dim, entities)
			// Whole resync intervals, so the mean covers the steady and the
			// resync ticks in production's ratio whatever tick it starts on.
			allocs := testing.AllocsPerRun(int(2*borderFullResyncInterval), func() {
				if frame, _ := f.encodeTick(); len(frame.Entries) != entities {
					t.Fatalf("frame carries %d entries, want %d", len(frame.Entries), entities)
				}
			})
			t.Logf("border encode %s/%d: %.0f allocs/tick (budget %d)", p.name, entities, allocs, borderEncodeAllocBudget)
			if allocs > borderEncodeAllocBudget {
				t.Errorf("border encode allocates %.0f times per tick, budget %d: find the new allocation, or raise the budget only with the owner's sign-off", allocs, borderEncodeAllocBudget)
			}
		})
	}
}

// TestReflectMarshalAllocBudget is the MOD-0.4 reflection-codec ratchet.
func TestReflectMarshalAllocBudget(t *testing.T) {
	msg := codecParallelMsg{NetID: 4242, X: 1100.5, Y: -512.25, Heading: 1.5708, Speed: 320, Seq: 77}
	var wire []byte
	allocs := testing.AllocsPerRun(100, func() {
		var err error
		if wire, err = ReflectMarshal(&msg); err != nil {
			t.Fatalf("ReflectMarshal: %v", err)
		}
	})
	if len(wire) != codecParallelWireBytes {
		t.Fatalf("wire size = %d bytes, want %d", len(wire), codecParallelWireBytes)
	}
	t.Logf("ReflectMarshal: %.0f allocs/call (budget %d)", allocs, reflectMarshalAllocBudget)
	if allocs > reflectMarshalAllocBudget {
		t.Errorf("ReflectMarshal allocates %.0f times per call, budget %d: find the new allocation, or raise the budget only with the owner's sign-off", allocs, reflectMarshalAllocBudget)
	}
}
