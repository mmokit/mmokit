package universe

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/engine"
)

// TestTransferFrame_EpochRoundtrip locks down the wire-format guarantee that
// an entity's NetworkID.Epoch survives a Marshal → Unmarshal cycle.
//
// The motivating bug: Epoch was missing from TransferFrame entirely, so
// every cell_transfer (split / merge / migrate) populate-side spawn reset
// the entity's epoch to 0. Neighbors that had previously observed the
// netID at a higher epoch (e.g. via boundary handoffs between sibling
// sub-cells during a split) would then reject every subsequent border
// frame from the merged cell as stale — silently dropping ~half the
// bot replicas after a split+merge cycle.
func TestTransferFrame_EpochRoundtrip(t *testing.T) {
	in := &TransferFrame{
		NetworkID:  42,
		Epoch:      7,
		EntityType: 1,
		PosX:       100, PosY: 200,
		VelX: 1, VelY: 2,
		Rotation: component.RotationFromYaw(0.5),
		Collider: component.Collider{Radius: 10, Width: 20, Height: 30, Layer: 1, Shape: 2},
		CellX:    3, CellY: 4,
	}
	data, err := MarshalTransferFrame(in)
	if err != nil {
		t.Fatalf("MarshalTransferFrame: %v", err)
	}
	out, err := UnmarshalTransferFrame(data)
	if err != nil {
		t.Fatalf("UnmarshalTransferFrame: %v", err)
	}
	if out.Epoch != in.Epoch {
		t.Errorf("Epoch round-trip: got %d, want %d", out.Epoch, in.Epoch)
	}
	if out.NetworkID != in.NetworkID {
		t.Errorf("NetworkID round-trip: got %d, want %d", out.NetworkID, in.NetworkID)
	}
}

// A Collider shape byte this build does not implement is clamped to the
// sphere arm on decode rather than carried through. The byte comes off the
// mesh, so the value is peer-supplied: pkg/spatial's narrow phase falls
// through to the OBB routine for an unknown discriminant (a degenerate box),
// and the raycast skips it, hiding the entity from line-of-sight.
//
// 0xFF, not "the next value after the last shape": phase 4b added
// ShapeCapsule = 2, which turned an earlier 0x02 probe into a VALID shape.
func TestTransferFrame_ClampsAnUnknownColliderShape(t *testing.T) {
	in := &TransferFrame{
		NetworkID:  42,
		EntityType: 1,
		Collider:   component.Collider{Radius: 1, Width: 2, Height: 3, Depth: 4, Layer: 1, Shape: 0xFF},
	}
	data, err := MarshalTransferFrame(in)
	if err != nil {
		t.Fatalf("MarshalTransferFrame: %v", err)
	}
	out, err := UnmarshalTransferFrame(data)
	if err != nil {
		t.Fatalf("UnmarshalTransferFrame: %v", err)
	}
	if out.Collider.Shape != component.ShapeSphere {
		t.Fatalf("unknown shape byte became %v, want ShapeSphere", out.Collider.Shape)
	}
	if !out.Collider.Shape.Valid() {
		t.Fatal("clamped shape is not Valid()")
	}
	want := component.Collider{Radius: 1, Width: 2, Height: 3, Depth: 4, Layer: 1, Shape: component.ShapeSphere}
	if out.Collider != want {
		t.Fatalf("Collider round-trip = %+v, want %+v", out.Collider, want)
	}
}

func TestTransferFrame_StreamGenerationRoundtripAndPeek(t *testing.T) {
	userID := uuid.MustParse("8ebc2a6d-d92e-42a8-a8b9-a047b2b94ba7")
	for _, generation := range []uint32{0, 7, ^uint32(0)} {
		t.Run(fmt.Sprintf("generation_%d", generation), func(t *testing.T) {
			in := &TransferFrame{
				NetworkID:        42,
				Epoch:            9,
				StreamGeneration: generation,
				EntityType:       1,
				ConnID:           77,
				GatewayID:        "gateway-a",
				GatewayConnID:    88,
				Username:         "alice",
				UserID:           userID,
			}
			data, err := MarshalTransferFrame(in)
			if err != nil {
				t.Fatalf("MarshalTransferFrame: %v", err)
			}
			out, err := UnmarshalTransferFrame(data)
			if err != nil {
				t.Fatalf("UnmarshalTransferFrame: %v", err)
			}
			if out.StreamGeneration != generation {
				t.Fatalf("StreamGeneration round-trip = %d, want %d", out.StreamGeneration, generation)
			}
			connID, peekGeneration, gatewayID, gatewayConnID, username, peekUserID := PeekTransferPlayer(data)
			if connID != in.ConnID || peekGeneration != generation || gatewayID != in.GatewayID ||
				gatewayConnID != in.GatewayConnID || username != in.Username || peekUserID != userID {
				t.Fatalf("PeekTransferPlayer = (%d,%d,%q,%d,%q,%s), want (%d,%d,%q,%d,%q,%s)",
					connID, peekGeneration, gatewayID, gatewayConnID, username, peekUserID,
					in.ConnID, generation, in.GatewayID, in.GatewayConnID, in.Username, userID)
			}
		})
	}
}

func TestUnmarshalTransferFrame_RejectsShiftedVariableTail(t *testing.T) {
	data, err := MarshalTransferFrame(&TransferFrame{})
	if err != nil {
		t.Fatalf("MarshalTransferFrame: %v", err)
	}
	const gatewayLengthOffset = 4 + 4 + 4 + 1 + 4
	data[gatewayLengthOffset] = 60
	if _, err := UnmarshalTransferFrame(data); err == nil {
		t.Fatal("UnmarshalTransferFrame accepted a gateway length that shifts the fixed tail past the buffer")
	}
}

func TestUnmarshalTransferFrameRejectsImpossibleComponentCountBeforeAllocation(t *testing.T) {
	data, err := MarshalTransferFrame(&TransferFrame{})
	if err != nil {
		t.Fatalf("MarshalTransferFrame: %v", err)
	}
	binary.LittleEndian.PutUint16(data[len(data)-2:], ^uint16(0))
	if _, err := UnmarshalTransferFrame(data); err == nil || !strings.Contains(err.Error(), "component count") {
		t.Fatalf("UnmarshalTransferFrame error = %v, want impossible component count", err)
	}
}

func TestMarshalTransferFrameRejectsUnrepresentableLengths(t *testing.T) {
	tests := []struct {
		name  string
		frame *TransferFrame
		want  string
	}{
		{
			name:  "gateway id",
			frame: &TransferFrame{GatewayID: string(make([]byte, 256))},
			want:  "gateway id",
		},
		{
			name:  "username",
			frame: &TransferFrame{Username: string(make([]byte, 256))},
			want:  "username",
		},
		{
			name:  "component count",
			frame: &TransferFrame{Components: make([]ComponentSlice, 65536)},
			want:  "component count",
		},
		{
			name:  "component data",
			frame: &TransferFrame{Components: []ComponentSlice{{Data: make([]byte, 65536)}}},
			want:  "component 0 data",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := MarshalTransferFrame(tt.frame); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("MarshalTransferFrame error = %v, want error containing %q", err, tt.want)
			}
		})
	}
}

// TestTransferFrame_DebugFlagsRoundtrip locks down the wire-format
// guarantee that a player session's DebugFlags bitmask survives a
// Marshal → Unmarshal cycle. Without it, per-player debug grants
// would be silently dropped on every cross-cell or cross-host handoff
// — the topology overlay (and any future debug-gated stream) would
// vanish the instant the player crossed a cell boundary, until a DB
// re-fetch on the destination side. Carrying the bitmask in the
// frame avoids that round-trip on the hot path.
func TestTransferFrame_DebugFlagsRoundtrip(t *testing.T) {
	src := &TransferFrame{
		NetworkID:     12345,
		Epoch:         7,
		EntityType:    1,
		ConnID:        99,
		GatewayID:     "gw1",
		GatewayConnID: 100,
		Username:      "alice",
		PosX:          1.5,
		PosY:          2.5,
		VelX:          0.1,
		VelY:          0.2,
		Rotation:      component.RotationFromYaw(1.57),
		Collider:      component.Collider{Radius: 5},
		CellX:         1,
		CellY:         2,
		DebugFlags:    0b101, // bits 0 and 2 set
	}

	bytes, err := MarshalTransferFrame(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	dst, err := UnmarshalTransferFrame(bytes)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if dst.DebugFlags != src.DebugFlags {
		t.Errorf("DebugFlags roundtrip: got 0b%b, want 0b%b", dst.DebugFlags, src.DebugFlags)
	}
}

// TestTransferFrame_EpochSurvivesSpawn verifies that SpawnFromTransferCore
// applies frame.Epoch to the spawned entity's NetworkID — so border frames
// emitted from the destination cell carry the entity's pre-transfer epoch
// and aren't rejected by neighbors with a higher highestSeenEpoch.
func TestTransferFrame_EpochSurvivesSpawn(t *testing.T) {
	base := newTestWorldBase(t, CellID{X: 0, Y: 0})

	source := base.Spawn(
		component.Position{X: 100, Y: 100},
		component.EntityKind{Type: 1},
		component.Collider{Radius: 5},
	).Handle()
	// Simulate prior boundary crossings by bumping epoch on the live
	// source entity before serialization.
	base.NetworkIDMap().Get(source).Epoch = 9

	blob, err := base.SerializeEntity(source)
	if err != nil {
		t.Fatalf("SerializeEntity: %v", err)
	}

	// Remove source to simulate the source cell handing the entity off
	// (donor-side teardown), then re-spawn from the blob on a fresh
	// destination — same flow as the merge populate path.
	base.eng.ECS.RemoveEntity(source)

	ent, frame, err := base.SpawnFromTransferCore(blob, PresenceLive)
	if err != nil {
		t.Fatalf("SpawnFromTransferCore: %v", err)
	}
	if frame.Epoch != 9 {
		t.Errorf("frame.Epoch = %d, want 9", frame.Epoch)
	}
	got := base.NetworkIDMap().Get(ent).Epoch
	if got != 9 {
		t.Errorf("spawned entity NetworkID.Epoch = %d, want 9 (epoch lost during transfer)", got)
	}
}

// TestSpawnFromTransferCoreWiresSessionBeforeGameHook pins that the framework,
// not the optional onPlayerTransferReceived hook, re-attaches a transferred
// player's pre-registered session: entity, stream generation, debug flags and
// auth UserID. Games replace that hook for their own work (the space game
// sends map data from it), so a field the framework left to the hook was lost
// whenever a game overrode it: debug overlays froze after the first boundary
// crossing and the next handoff out panicked on a zero UserID. The hook here
// does nothing but observe, and it must already see the wired session.
func TestSpawnFromTransferCoreWiresSessionBeforeGameHook(t *testing.T) {
	cell := newTestCell("cell_1_0", CellID{X: 1, Y: 0})
	const connID, generation = uint32(64), uint32(5)
	const flags = engine.DebugTopology
	userID := uuid.MustParse("8b1f0c2d-4e5a-4c6b-9d7e-0f1a2b3c4d5e")
	cell.Engine.Players.RegisterTransferSession(connID, "walker")

	var hookCalls int
	var hookSaw engine.PlayerSession
	cell.Stage.SetOnPlayerTransferReceived(func(_ ecs.Entity, _ *TransferFrame) {
		hookCalls++
		hookSaw = *cell.Engine.Players.ByConnID(connID)
	})

	blob, err := MarshalTransferFrame(&TransferFrame{
		NetworkID: 77, Epoch: 2, StreamGeneration: generation, EntityType: 1,
		ConnID: connID, Username: "walker", UserID: userID,
		PosX: 10, PosY: 10, Collider: component.Collider{Radius: 4},
		DebugFlags: uint32(flags),
	})
	if err != nil {
		t.Fatalf("MarshalTransferFrame: %v", err)
	}
	ent, _, err := cell.Stage.SpawnFromTransferCore(blob, PresenceLive)
	if err != nil {
		t.Fatalf("SpawnFromTransferCore: %v", err)
	}
	if hookCalls != 1 {
		t.Fatalf("game hook ran %d times, want 1", hookCalls)
	}
	sess := cell.Engine.Players.ByConnID(connID)
	for _, got := range []engine.PlayerSession{hookSaw, *sess} {
		if got.Entity != ent || got.StreamGeneration != generation || got.DebugFlags != flags || got.UserID != userID {
			t.Fatalf("session = entity %v generation %d flags %b user %s, want %v %d %b %s",
				got.Entity, got.StreamGeneration, got.DebugFlags, got.UserID, ent, generation, flags, userID)
		}
	}
}

// transferGoodComponent and transferBadComponent are the two replicated
// components the per-component failure-policy test registers. Separate types so
// each carries its own auto-assigned ComponentID and the assertion about one
// cannot be satisfied by the other.
type (
	transferGoodComponent struct{ Health float32 }
	transferBadComponent  struct{ Label string }
)

// TestSpawnFromTransfer_BadComponentSkipsComponentNotEntity pins the
// authority-boundary decision documented on noteComponentDecodeDrop: a
// component blob the checked decoder refuses skips THAT COMPONENT, and the
// transferred entity still arrives.
//
// The failure this forbids is entity loss. By the time a transfer blob reaches
// the destination the source cell has already demoted the entity, so a
// destination that refuses to spawn deletes it from the cluster outright — one
// malformed component would become a vanished player ship. The trade being
// bought is state divergence instead: the entity lands carrying a stale or
// absent copy of the offending component, which the next clean border scan
// repairs.
//
// The malformed component is ordered FIRST so the test also proves the apply
// walk continues past a rejection rather than stopping at it.
func TestSpawnFromTransfer_BadComponentSkipsComponentNotEntity(t *testing.T) {
	base := newTestWorldBase(t, CellID{X: 0, Y: 0})

	w := base.ECSWorld()
	badMap := ecs.NewMap1[transferBadComponent](w)
	goodMap := ecs.NewMap1[transferGoodComponent](w)
	reg := base.ReplicationRegistry()
	RegisterComponent(reg, badMap)  // auto-assigned ID 1
	RegisterComponent(reg, goodMap) // auto-assigned ID 2
	badID := reg.All()[0].ID
	goodID := reg.All()[1].ID

	goodBlob, err := ReflectMarshal(&transferGoodComponent{Health: 88})
	if err != nil {
		t.Fatalf("ReflectMarshal(good): %v", err)
	}

	frame := &TransferFrame{
		NetworkID:  77,
		Epoch:      3,
		EntityType: 1,
		PosX:       10, PosY: 20,
		Collider: component.Collider{Radius: 5},
		Components: []ComponentSlice{
			// A u16 string prefix declaring 65535 bytes with none following.
			{ID: badID, Data: []byte{0xFF, 0xFF}},
			{ID: goodID, Data: goodBlob},
		},
	}
	blob, err := MarshalTransferFrame(frame)
	if err != nil {
		t.Fatalf("MarshalTransferFrame: %v", err)
	}

	dropsBefore := DecodeDrops()
	ent, got, err := base.SpawnFromTransferCore(blob, PresenceLive)
	if err != nil {
		t.Fatalf("SpawnFromTransferCore refused the whole frame over one bad component: %v "+
			"(the source has already demoted this entity — failing here loses it)", err)
	}
	if !base.eng.ECS.Alive(ent) {
		t.Fatal("transferred entity is not alive after a malformed component blob")
	}
	if got.NetworkID != 77 {
		t.Errorf("frame.NetworkID = %d, want 77", got.NetworkID)
	}
	if nid := base.NetworkIDMap().Get(ent); nid.ID != 77 || nid.Epoch != 3 {
		t.Errorf("spawned NetworkID = %+v, want {ID:77 Epoch:3}", *nid)
	}

	// The component ordered after the rejected one must still have been
	// applied — a rejection skips one component, it does not stop the walk.
	if !goodMap.HasAll(ent) {
		t.Fatal("component queued behind the malformed one was never applied")
	}
	if h := goodMap.Get(ent).Health; h != 88 {
		t.Errorf("good component Health = %v, want 88", h)
	}

	// The refused component is absent rather than half-written: RegisterComponent's
	// Add decodes into a scratch value and only attaches it on success.
	if badMap.HasAll(ent) {
		t.Errorf("refused component was attached anyway as %+v; a partial decode is "+
			"indistinguishable from real data downstream", *badMap.Get(ent))
	}

	// Skipping must be visible. NoteDecodeDrop counts it whether or not the
	// mesh:cell log category is enabled, because silent state loss between two
	// cells is the failure mode this whole path exists to make observable.
	if DecodeDrops() == dropsBefore {
		t.Error("malformed component was skipped without being counted")
	}
}
