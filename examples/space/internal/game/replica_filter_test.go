package game

import (
	"slices"
	"testing"

	"github.com/mmokit/mmokit"
	gamecomp "github.com/mmokit/mmokit/examples/space/internal/component"
	"github.com/mmokit/mmokit/examples/space/internal/item"
	"github.com/mmokit/mmokit/examples/space/internal/world"
)

// These tests pin which game-layer entity scans see neighbour-owned border
// replicas. Sites that mutate, despawn or claim what they find, or report it
// as this cell's own, must see only the entities this cell owns (AGENTS.md
// §6, §7). Sites that only read nearby state for a decision, and route any
// effect through a cross-cell-aware path such as Entity.Send, deliberately
// keep seeing replicas.

// demoteToReplica turns a live entity into a border replica owned by a
// neighbouring cell, through the same sanctioned path a handoff commit uses.
func demoteToReplica(t *testing.T, gw *GameWorld, netID uint32) {
	t.Helper()
	if err := gw.stage.DemoteLiveToReplica(netID, "cell_1_0"); err != nil {
		t.Fatalf("demote netID=%d: %v", netID, err)
	}
}

func spawnReplicaStation(t *testing.T, gw *GameWorld, id string, x, y float32) uint32 {
	t.Helper()
	netID := gw.SpawnStation(x, y, world.Station{ID: id, Name: "NEIGHBOUR"})
	demoteToReplica(t, gw, netID)
	return netID
}

func TestReplicaFilter_DespawnPlacedByIDSparesReplicas(t *testing.T) {
	gw, _ := newTestGameWorld()
	netID := spawnReplicaStation(t, gw, "st-replica", 100, 100)

	if n := gw.DespawnPlacedByID("station", "st-replica"); n != 0 {
		t.Errorf("DespawnPlacedByID despawned %d entities, want 0 (the only match is a replica)", n)
	}
	gw.stage.Commands().Flush()
	if !mmokit.EntityByNetID(gw.stage, netID).Alive() {
		t.Error("DespawnPlacedByID despawned a neighbour-owned replica")
	}
}

func TestReplicaFilter_DespawnAllPlacedSparesReplicas(t *testing.T) {
	gw, _ := newTestGameWorld()
	replica := spawnReplicaStation(t, gw, "st-replica", 100, 100)
	gw.SpawnStation(200, 200, world.Station{ID: "st-live", Name: "OWN"})

	if n := gw.DespawnAllPlaced(); n != 1 {
		t.Errorf("DespawnAllPlaced despawned %d entities, want 1 (the live station only)", n)
	}
	gw.stage.Commands().Flush()
	if !mmokit.EntityByNetID(gw.stage, replica).Alive() {
		t.Error("DespawnAllPlaced despawned a neighbour-owned replica")
	}
}

func TestReplicaFilter_HasStationIgnoresReplicas(t *testing.T) {
	gw, _ := newTestGameWorld()
	if gw.hasStation() {
		t.Fatal("precondition: test world already has a station")
	}
	spawnReplicaStation(t, gw, "st-replica", 100, 100)
	if gw.hasStation() {
		t.Error("hasStation counted a neighbour's replica station; respawns would stay on a cell with no station")
	}
}

func TestReplicaFilter_StationMapDataOmitsReplicas(t *testing.T) {
	gw, _ := newTestGameWorld()
	spawnReplicaStation(t, gw, "st-replica", 100, 100)
	if got := gw.CollectStationMapData(); len(got) != 0 {
		t.Errorf("CollectStationMapData = %+v, want no markers (the only station is a replica)", got)
	}
}

func TestReplicaFilter_RosterOmitsReplicas(t *testing.T) {
	gw, _ := newTestGameWorld()
	poiNetID := gw.SpawnPOIWithRoster(500, 500, 0, StarterArenaIdx, 1)
	roster := gw.poiRosters[poiNetID]
	if len(roster) == 0 {
		t.Fatal("precondition: POI spawned no roster")
	}
	replica := roster[0]
	demoteToReplica(t, gw, replica)

	if got := gw.collectRosterNetIDs(poiNetID); slices.Contains(got, replica) {
		t.Errorf("collectRosterNetIDs = %v, includes replica netID %d; the roster is leashed and tagged in place", got, replica)
	}
}

func TestReplicaFilter_ChannelTickSkipsReplicas(t *testing.T) {
	gw, _ := newTestGameWorld()
	abSys := wireAbilitySystem(t, gw)
	caster := spawnAbilityTestPlayer(t, gw, 6101, 1, 0, 0, item.BeamMortarBattery, 0)
	mmokit.Set(caster, gamecomp.Channeling{
		SlotID:        gamecomp.AbilityQ,
		RemainingTime: 3.0,
		NextTickIn:    1.0,
		AimX:          20,
	})
	demoteToReplica(t, gw, caster.NetID())

	gw.stage.TickOne(abSys, 0.05)

	ch := mmokit.Get[gamecomp.Channeling](caster)
	if ch == nil {
		t.Fatal("tickChannels removed a replica's Channeling")
	}
	if ch.RemainingTime != 3.0 {
		t.Errorf("replica Channeling.RemainingTime = %v, want 3 (untouched: its owner ticks it)", ch.RemainingTime)
	}
}

// The scans below deliberately include replicas; these tests fail if one is
// narrowed to owned entities.

func TestReplicaFilter_StationProximitySeesReplicas(t *testing.T) {
	gw, _ := newTestGameWorld()
	spawnReplicaStation(t, gw, "st-replica", 100, 100)
	pos := mmokit.Position{X: 110, Y: 100}
	if !nearAnyStation(gw, &pos, 20*20) {
		t.Error("nearAnyStation ignored a replica station across the seam")
	}
	if got := gw.collectStationPositions(); len(got) != 1 {
		t.Errorf("collectStationPositions found %d stations, want the replica", len(got))
	}
}

func TestReplicaFilter_NPCAggroSeesReplicaShips(t *testing.T) {
	gw, _ := newTestGameWorld()
	ai, _ := newWiredNPCAISystem(t, gw)
	npc := gw.SpawnNPC(0, 0, ArchetypeBrawler, 0, NPCSpawnModifiers{})
	target := newTestPlayerAt(t, gw, 8101, 20, 0)
	demoteToReplica(t, gw, 8101)

	npcAI := mmokit.Get[gamecomp.NPCAI](npc)
	pos := mmokit.Get[mmokit.Position](npc)
	if got := ai.findNearestEnemy(npc, pos, npcAI.AggroRadius); got != target {
		t.Errorf("findNearestEnemy = %v, want the replica ship %v across the seam", got, target)
	}
}
