package universe

import (
	"testing"
	"time"
)

// TestSameHostHandoffNotifiesCoordinator pins that, in multi-process mode, a
// boundary handoff between two cells on the SAME host still reaches the
// coordinator as a PlayerMigrated over MeshControl. On a host-role process
// b.coord is that host's local Process, not the coordinator, so the
// colocated shortcut (cellBridge.OnPlayerTransfer) would advance only a
// sessionRoutes table nobody reads. The real coordinator would keep routing
// the player to the old cell, and a later split, merge or migrate of the new
// cell would not find the session to remap: the player loses connectivity.
//
// Delete this test with the grpcBridge/cellBridge dual path in MOD-2.7; the
// single transport it introduces has no same-host shortcut to get wrong.
func TestSameHostHandoffNotifiesCoordinator(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{CellsX: 2, CellsY: 1, HostIDs: []string{"host-a"}})
	df := fx.(*distributedFixture)
	coord := df.coord
	host := df.hosts["host-a"]
	const srcKey, destKey = MeshCellID("cell_0_0"), MeshCellID("cell_1_0")
	src := fx.CellOn("host-a", string(srcKey))
	if src == nil || fx.CellOn("host-a", string(destKey)) == nil {
		t.Fatal("fixture did not place both cells on host-a")
	}
	if host.controlClient == nil {
		t.Fatal("host-role process has no MeshControl client; not multi-process mode")
	}

	key := SessionKey{GatewayID: "gateway-a", ConnID: 4711}
	const initialEpoch = uint64(3)
	localID := host.vcm.RegisterSession(key, "walker", initialEpoch, srcKey)
	coord.sessionRoutes.Set(&SessionRoute{
		Key: key, Username: "walker", HostID: "host-a", CellID: srcKey, Epoch: initialEpoch,
	})

	src.Bridge.OnPlayerTransfer(localID, destKey)

	// PlayerMigrated travels over MeshControl in real time.
	var route *SessionRoute
	var ok bool
	if !eventually(3*time.Second, func() bool {
		route, ok = coord.sessionRoutes.Get(key)
		return ok && route.CellID == destKey && route.HostID == "host-a" && route.Epoch > initialEpoch
	}) {
		t.Fatalf("coordinator route = %+v (ok=%v), want cell %s on host-a with epoch > %d: "+
			"a same-host handoff never reached the coordinator", route, ok, destKey, initialEpoch)
	}
}
