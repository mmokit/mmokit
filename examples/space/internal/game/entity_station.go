package game

import (
	"github.com/mmokit/mmokit"
	gamecomp "github.com/mmokit/mmokit/examples/space/internal/component"
	"github.com/mmokit/mmokit/examples/space/internal/world"
	"github.com/mmokit/mmokit/pkg/spatial"
)

// StationBundle is the entity-kind component bundle for trade stations.
// The Station component is local-only — replication needs only the
// position + EntityKind so the client can render the station marker.
// PlacedID carries the world-manifest id so world.* verbs can despawn
// the station cleanly; optional so future non-manifest spawn paths
// (admin verbs, tests) can omit it.
type StationBundle struct {
	Station  *gamecomp.Station  `mmokit:"local"`
	PlacedID *gamecomp.PlacedID `mmokit:"optional"`
}

// SpawnStation creates a trade station entity at (localX, localY) inside
// the current cell using the provided world-manifest definition. When
// def.Radius is zero, falls back to gw.Config.StationRadius so dev
// manifests can omit the field and still get the sane default. Returns
// the station entity's NetID so admin verbs that spawn-then-track (e.g.
// world.place) can locate it post-spawn.
func (gw *GameWorld) SpawnStation(localX, localY float32, def world.Station) uint32 {
	radius := def.Radius
	if radius == 0 {
		radius = gw.Config.StationRadius
	}
	e := gw.stage.Spawn(
		mmokit.Position{X: localX, Y: localY},
		mmokit.EntityKind{Type: gamecomp.KindStation},
		mmokit.Collider{
			Radius: radius,
			Shape:  mmokit.ShapeSphere,
			Layer:  spatial.LayerStatic,
		},
		gamecomp.Station{Name: def.Name},
		gamecomp.PlacedID{ID: def.ID},
	)
	gw.eng.Log.Log(CatPlayerSpawn, "station spawned: id=%s netID=%d pos=(%.1f,%.1f) name=%q",
		def.ID, e.NetID(), localX, localY, def.Name)
	return e.NetID()
}

// stationBundle is the shape of every station scan.
type stationBundle struct {
	Station *gamecomp.Station
	Pos     *mmokit.Position
	NetID   *mmokit.NetworkID
	Col     *mmokit.Collider `ecs:"optional"`
}

// stationQuery returns a one-off query over every station this cell can see:
// the ones it owns and neighbour-owned stations replicated across the seam.
// It serves the proximity checks (selling, banking, docking), which only read
// a station's position, radius and NetworkID, so a player at a seam can use
// the station just across it. Ghost entities are stale mid-transfer copies
// and stay excluded. Anything that reports or acts on this cell's own
// stations uses the default-filtered query instead.
func stationQuery(gw *GameWorld) mmokit.Query[stationBundle] {
	return mmokit.NewQuery[stationBundle](gw.stage, mmokit.IncludeAll(), mmokit.Without[mmokit.Ghost]())
}

// CollectStationMapData returns map marker data for the stations this stage
// owns. A neighbour's station replicated across the seam is left out: the
// owning cell reports it, and a replica's local-only Station carries no name.
func (gw *GameWorld) CollectStationMapData() []MapStationInfo {
	var stations []MapStationInfo
	q := mmokit.NewQuery[struct {
		Station *gamecomp.Station
		Pos     *mmokit.Position
		Cell    *mmokit.CellCoord
	}](gw.stage)
	for _, b := range q.Iter {
		name := b.Station.Name
		if name == "" {
			name = "TRADE STATION"
		}
		stations = append(stations, MapStationInfo{
			CellX:  b.Cell.CellX,
			CellY:  b.Cell.CellY,
			LocalX: b.Pos.X,
			LocalY: b.Pos.Y,
			Name:   name,
		})
	}
	return stations
}
