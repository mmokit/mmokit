package universe

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/net"
)

// TestStandaloneGatewayReconnectThroughCoordinator pins the distributed
// reconnect contract. A standalone gateway has no coordinator pointer
// (g.coord == nil), so it cannot read activeUsers itself:
//
//   - SessionAnnounce must carry user_id, so the coordinator indexes the
//     session by UUID;
//   - a disconnect tombstone (SessionAnnounce with no target host) downgrades
//     that entry to the grace period; it never removes it, because the host
//     still holds the lingering session and entity;
//   - the next login asks ResolveSpawn(user_id) and is routed back to that
//     cell as a reconnect.
//
// Remove the user from activeUsers on the tombstone, or drop user_id from the
// announce, and a refresh spawns a duplicate entity beside the grace-period
// one. The duplicate-active rejection before the disconnect is asserted too.
func TestStandaloneGatewayReconnectThroughCoordinator(t *testing.T) {
	fx := newDistributedFixture(t, FixtureConfig{CellsX: 1, CellsY: 1, HostIDs: []string{"host-a"}})
	coord := fx.Coord()
	const gatewayID = "gateway-standalone"
	gwProc := New(Config{
		CellsX: 1, CellsY: 1, CellSize: 1024,
		Mode:                "gateway",
		GatewayID:           gatewayID,
		CoordinatorAddr:     coord.controlListener.Addr().String(),
		Headless:            true,
		ShutdownGracePeriod: 50 * time.Millisecond,
		ConnManager:         net.NewConnManager(),
		Logger:              logger.New(),
	})
	gwProc.Build()
	t.Cleanup(gwProc.Shutdown)
	gw := gwProc.gateway
	if gw == nil || gw.coord != nil || gw.controlClient == nil {
		t.Fatal("gateway-mode process did not build a standalone gateway")
	}

	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("gateway registration", func() bool { return coord.gatewayRegistry.Get(gatewayID) != nil })

	userID := uuid.MustParse("3f6e2a1b-7c8d-4e9f-a0b1-c2d3e4f5a6b7")
	const connID = uint32(21)
	sess := &localSession{
		connID: connID, userID: userID, username: "walker",
		hostID: "host-a", cellID: "cell_0_0", epoch: 1,
	}
	gw.mu.Lock()
	gw.sessions[connID] = sess
	gw.mu.Unlock()
	gw.announceSession(sess)
	waitFor("the announced session to be active on the coordinator", func() bool {
		return sessionActive(coord, userID)
	})

	ctx := context.Background()
	if res := gw.resolveSpawn(ctx, userID, "walker"); !res.Rejected || res.IsReconnect {
		t.Fatalf("second login while active = %+v, want Rejected", res)
	}

	gw.handleDisconnect(net.PlayerEvent{ConnID: connID})
	waitFor("the tombstone to downgrade the session to grace", func() bool {
		return !sessionActive(coord, userID)
	})
	coord.mu.RLock()
	_, kept := coord.activeUsers[userID]
	coord.mu.RUnlock()
	if !kept {
		t.Fatal("disconnect tombstone removed the user from activeUsers; want a grace-period downgrade")
	}

	res := gw.resolveSpawn(ctx, userID, "walker")
	if !res.IsReconnect || res.Rejected || res.TargetHostID != "host-a" || res.TargetCellID != "cell_0_0" {
		t.Fatalf("reconnect login = %+v, want IsReconnect to host-a/cell_0_0", res)
	}
}

// sessionActive reports whether userID holds a LIVE session on c (not the
// disconnected grace period): the state the gateway's duplicate-login check
// in dispatchPostAuthAssignment reads.
func sessionActive(c *Process, userID uuid.UUID) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	loc := c.activeUserLocked(userID)
	return loc != nil && loc.Active
}
