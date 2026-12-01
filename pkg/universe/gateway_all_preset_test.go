package universe

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/engine"
	pkgnet "github.com/mmokit/mmokit/pkg/net"
)

// These tests run the `all` preset's embedded gateway end to end under both
// --inproc-transport values: a connection binds an identity as onWSUpgrade
// binds a session cookie, and everything after that (the PlayerAssignment,
// client frames, the disconnect, the frames back to the client) must travel
// between the gateway and the local host as MeshFrames over the in-memory
// transport, through the host's VirtualConnManager, as it does between a
// standalone gateway and a remote host (MOD-2.5a).

// allPresetPlayerWait bounds a wait on a gateway-to-cell round trip: one
// mesh hop each way plus a 50 ms cell tick, a few milliseconds when idle.
const allPresetPlayerWait = 5 * time.Second

// forEachInprocTransport runs body as one subtest per --inproc-transport value.
func forEachInprocTransport(t *testing.T, body func(t *testing.T, transport string)) {
	for _, transport := range []string{inprocDirect, inprocMesh} {
		t.Run(transport, func(t *testing.T) { body(t, transport) })
	}
}

// newAllPresetFixture is a running `all` process whose players get an entity
// at their spawn location when they first join, and keep it through a
// reconnect, as a game's join hook does.
func newAllPresetFixture(t *testing.T, transport string, cellsX, cellsY uint32) *Process {
	t.Helper()
	fx := newColocatedFixture(t, FixtureConfig{
		CellsX: cellsX, CellsY: cellsY, CellSize: 1024,
		InprocTransport: transport,
		Systems: []engine.SystemDef{{
			Name:    "GracePeriod",
			Factory: func() engine.System { return &gracePeriodSystem{} },
		}},
		OnPlayerJoin: func(s *engine.PlayerSession, st *Stage) {
			if s.Entity != (ecs.Entity{}) && st.ECSWorld().Alive(s.Entity) {
				return // a reconnect: the lingering entity is the player's
			}
			st.SpawnPlayer(s, component.EntityKind{Type: 1}, component.Collider{Radius: 4})
		},
	})
	coord := fx.Coord()
	if coord.gateway == nil || coord.gateway.controlClient == nil {
		t.Fatal("the all preset built no in-process gateway")
	}
	return coord
}

// gracePeriodSystem keeps a disconnected player's session for a minute on
// every cell, split children included, as a game does, so a disconnect leaves
// a grace-period session to reconnect to.
type gracePeriodSystem struct {
	engine.SystemBase
}

func (s *gracePeriodSystem) InitStage(st *Stage) { st.Engine().Players.SetGracePeriod(time.Minute) }

// fakeClient is one client connection on the gateway's ConnManager: frames the
// gateway sends it are recorded, and frames queued on it are what the
// gateway's session pump drains.
type fakeClient struct {
	mu     sync.Mutex
	got    [][]byte
	events [][]byte
	ops    [][]byte
	closed bool
}

func (c *fakeClient) record(data []byte) pkgnet.SendResult {
	c.mu.Lock()
	c.got = append(c.got, append([]byte(nil), data...))
	c.mu.Unlock()
	return pkgnet.SendResult{Disposition: pkgnet.SendQueued, Delivery: pkgnet.DeliveryReliableOrdered}
}

func (c *fakeClient) SendReliable(data []byte) pkgnet.SendResult   { return c.record(data) }
func (c *fakeClient) SendUnreliable(data []byte) pkgnet.SendResult { return c.record(data) }

func (c *fakeClient) DrainInput() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.events
	c.events = nil
	return out
}

func (c *fakeClient) DrainOpInput() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.ops
	c.ops = nil
	return out
}

func (c *fakeClient) InjectInput(data []byte) {
	c.mu.Lock()
	c.events = append(c.events, data)
	c.mu.Unlock()
}

func (c *fakeClient) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
}

func (c *fakeClient) queueOp(frame []byte) {
	c.mu.Lock()
	c.ops = append(c.ops, frame)
	c.mu.Unlock()
}

func (c *fakeClient) received(want []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range c.got {
		if bytes.Equal(f, want) {
			return true
		}
	}
	return false
}

// connectPlayer opens a client connection on the embedded gateway and binds
// it to userID, as onWSUpgrade does for a valid session cookie.
func connectPlayer(coord *Process, userID uuid.UUID, username string) (uint32, *fakeClient) {
	client := &fakeClient{}
	connID := coord.ConnMgr.AddTransport(client, "127.0.0.1:40000")
	coord.gateway.onAuthSuccess(connID, userID, username, "token-"+username, 0)
	return connID, client
}

// playerView is a copy of a cell's session for username, read on the cell's
// loop.
type playerView struct {
	cell        *Cell
	sessionID   engine.SessionID
	connID      uint32
	state       engine.PlayerState
	userID      uuid.UUID
	entityConn  uint32 // the entity's PlayerConn.ConnID; 0 without an entity
	netID       uint32 // the entity's NetworkID; 0 without an entity
	hasEntity   bool
	sessionsFor int // sessions for username on this cell
	playerConns int // live entities with a PlayerConn on this cell
}

// findPlayer returns username's session on the cells this process hosts, or
// ok=false when no cell has one. It fails the test when two cells do.
func findPlayer(t *testing.T, coord *Process, username string) (view playerView, ok bool) {
	t.Helper()
	for _, cell := range coord.LocalCells() {
		var v playerView
		err := runOnLoop(t, cell, func() error {
			for _, s := range cell.Engine.Players.AllSessions() {
				if s.Username != username {
					continue
				}
				v.sessionsFor++
				v.sessionID, v.connID, v.state, v.userID = s.ID, s.ConnID, s.State, s.UserID
				if s.Entity != (ecs.Entity{}) && cell.Engine.ECS.Alive(s.Entity) && cell.Stage.playerMap.HasAll(s.Entity) {
					v.hasEntity = true
					v.entityConn = cell.Stage.playerMap.Get(s.Entity).ConnID
					if cell.Stage.netIDMap.HasAll(s.Entity) {
						v.netID = cell.Stage.netIDMap.Get(s.Entity).ID
					}
				}
			}
			q := ecs.NewFilter1[component.PlayerConn](cell.Engine.ECS).Query()
			for q.Next() {
				v.playerConns++
			}
			return nil
		})
		if err != nil || v.sessionsFor == 0 {
			continue // a cell retired by a split, or no session here
		}
		if ok {
			t.Fatalf("%s has sessions on both %s and %s", username, view.cell.MeshID(), cell.MeshID())
		}
		if v.sessionsFor > 1 {
			t.Fatalf("%s has %d sessions on %s", username, v.sessionsFor, cell.MeshID())
		}
		v.cell = cell
		view, ok = v, true
	}
	return view, ok
}

// awaitPlayer waits until username's session satisfies cond.
func awaitPlayer(t *testing.T, coord *Process, username, desc string, cond func(playerView) bool) playerView {
	t.Helper()
	var last playerView
	var found bool
	if !eventually(allPresetPlayerWait, func() bool {
		last, found = findPlayer(t, coord, username)
		return found && cond(last)
	}) {
		t.Fatalf("%s: %s never held (found=%v, last=%+v)", username, desc, found, last)
	}
	return last
}

// vcmLocalID is the host-local connection ID the local host's
// VirtualConnManager gave the gateway connection connID.
func vcmLocalID(t *testing.T, coord *Process, connID uint32) uint32 {
	t.Helper()
	if coord.vcm == nil {
		t.Fatal("the all preset's host has no VirtualConnManager: gateway traffic does not ride the transport")
	}
	localID, ok := coord.vcm.LookupByKey(SessionKey{GatewayID: coord.gateway.id, ConnID: connID})
	if !ok {
		t.Fatalf("the host's VirtualConnManager has no session for gateway conn %d", connID)
	}
	return localID
}

// TestAllPresetSessionFollowsSplitThenReconnects is the `all` variant of the
// reconnect, duplicate-login and MOD-0.38 rows. One player logs in, a second
// window for the same user is refused, a split moves the player to a child
// cell, and the session state each row guards must follow it there: the child
// keys the player by its own VirtualConnManager ID (populateCell), the
// coordinator's activeUsers and session route point at the child, the
// gateway's route epoch matches the host's, the disconnect reaches the child
// and downgrades to the grace period, and the next login reattaches to the
// lingering player instead of spawning a duplicate.
func TestAllPresetSessionFollowsSplitThenReconnects(t *testing.T) {
	forEachInprocTransport(t, func(t *testing.T, transport string) {
		coord := newAllPresetFixture(t, transport, 1, 1)
		g := coord.gateway
		userID := uuid.MustParse("6b1e2f3a-4c5d-4e6f-8a9b-0c1d2e3f4a5b")
		const username = "walker"

		first, _ := connectPlayer(coord, userID, username)
		joined := awaitPlayer(t, coord, username, "active with an entity", func(v playerView) bool {
			return v.state == engine.StateActive && v.hasEntity
		})
		if want := vcmLocalID(t, coord, first); joined.connID != want || joined.entityConn != want {
			t.Fatalf("cell keys the player by conn %d (entity %d), want the host's VCM ID %d", joined.connID, joined.entityConn, want)
		}
		if joined.userID != userID {
			t.Fatalf("cell session UserID = %s, want %s", joined.userID, userID)
		}

		// A second window for the same user is refused and closed; the first
		// keeps playing.
		dup, _ := connectPlayer(coord, userID, username)
		waitFor(t, allPresetPlayerWait, "the duplicate login's connection to be closed", func() bool {
			return coord.ConnMgr.Get(dup) == nil
		})
		if s := g.lookupSession(dup); s != nil {
			t.Fatalf("the gateway kept a session for the refused duplicate: %+v", s)
		}
		if _, ok := coord.vcm.LookupByKey(SessionKey{GatewayID: g.id, ConnID: dup}); ok {
			t.Fatal("the refused duplicate reached the host")
		}

		if err := coord.SplitCell(CellID{X: 0, Y: 0}, true); err != nil {
			t.Fatalf("SplitCell: %v", err)
		}
		moved := awaitPlayer(t, coord, username, "active on a child cell", func(v playerView) bool {
			return v.state == engine.StateActive && v.hasEntity && v.cell.MeshID() != CellID{X: 0, Y: 0}.MeshID()
		})
		child := moved.cell.MeshID()
		if want := vcmLocalID(t, coord, first); moved.connID != want || moved.entityConn != want {
			t.Fatalf("child keys the player by conn %d (entity %d), want the host's VCM ID %d", moved.connID, moved.entityConn, want)
		}
		if moved.userID != userID {
			t.Fatalf("child session UserID = %s, want %s: transfer wiring lost the identity", moved.userID, userID)
		}

		coord.mu.RLock()
		au := coord.activeUsers[userID]
		var auCopy activeUser
		if au != nil {
			auCopy = *au
		}
		coord.mu.RUnlock()
		if au == nil || auCopy.CellID != child || auCopy.GatewayID != g.id || auCopy.ConnID != first {
			t.Fatalf("activeUsers[%s] = %+v, want cell %s via gateway %s conn %d", userID, auCopy, child, g.id, first)
		}

		key := SessionKey{GatewayID: g.id, ConnID: first}
		route, ok := coord.sessionRoutes.Get(key)
		if !ok || route.CellID != child {
			t.Fatalf("session route = %+v (ok=%v), want cell %s", route, ok, child)
		}
		gwSess := g.lookupSession(first)
		if gwSess == nil || gwSess.cellID != child || gwSess.epoch != route.Epoch {
			t.Fatalf("gateway session = %+v, want cell %s at the route's epoch %d", gwSess, child, route.Epoch)
		}
		if _, vcmEpoch, ok := coord.vcm.LookupRouteByLocal(moved.connID); !ok || vcmEpoch != route.Epoch {
			t.Fatalf("host VCM epoch = %d (ok=%v), want the route's %d: the gateway would drop the child's frames", vcmEpoch, ok, route.Epoch)
		}

		// The disconnect reaches the child and leaves the player in the grace
		// period; the coordinator keeps the user so the refresh reconnects.
		coord.ConnMgr.Unregister(first)
		awaitPlayer(t, coord, username, "disconnected on the child", func(v playerView) bool {
			return v.state == engine.StateDisconnected && v.cell.MeshID() == child
		})
		waitFor(t, allPresetPlayerWait, "the coordinator to downgrade the user to grace", func() bool {
			return !sessionActive(coord, userID)
		})
		coord.mu.RLock()
		_, kept := coord.activeUsers[userID]
		coord.mu.RUnlock()
		if !kept {
			t.Fatal("the disconnect removed the user from activeUsers; want a grace-period downgrade")
		}

		second, _ := connectPlayer(coord, userID, username)
		back := awaitPlayer(t, coord, username, "reattached on the child", func(v playerView) bool {
			return v.state == engine.StateActive && v.connID == vcmLocalID(t, coord, second)
		})
		if back.cell.MeshID() != child || back.sessionID != moved.sessionID {
			t.Fatalf("reconnect landed on %s in session %v, want the lingering session %v on %s",
				back.cell.MeshID(), back.sessionID, moved.sessionID, child)
		}
		if !back.hasEntity || back.entityConn != back.connID || back.playerConns != 1 {
			t.Fatalf("after the reconnect %s has %d player entities, walker's on conn %d (has=%v); want exactly one, on conn %d",
				child, back.playerConns, back.entityConn, back.hasEntity, back.connID)
		}
		if !sessionActive(coord, userID) {
			t.Fatal("the reconnect did not mark the user active again")
		}
	})
}

// TestAllPresetSameHostHandoffAdvancesEveryRoute is the `all` variant of the
// same-host handoff notify row: a boundary handoff between two cells of the
// one local host must move the coordinator's session route, the gateway's
// session and the host's VCM record to the destination together, at one
// epoch, or the gateway drops the destination's frames as stale and a later
// disconnect goes to the source.
func TestAllPresetSameHostHandoffAdvancesEveryRoute(t *testing.T) {
	forEachInprocTransport(t, func(t *testing.T, transport string) {
		coord := newAllPresetFixture(t, transport, 2, 1)
		g := coord.gateway
		connID, _ := connectPlayer(coord, uuid.New(), "crosser")
		joined := awaitPlayer(t, coord, "crosser", "active", func(v playerView) bool {
			return v.state == engine.StateActive
		})
		src := joined.cell
		dest := CellID{X: 1, Y: 0}.MeshID()
		if src.MeshID() == dest {
			t.Fatalf("player spawned on %s; the test needs it on the other cell", dest)
		}
		key := SessionKey{GatewayID: g.id, ConnID: connID}
		before, ok := coord.sessionRoutes.Get(key)
		if !ok {
			t.Fatal("no session route for the player")
		}

		execOnLoop(t, src, func() { src.Bridge.OnPlayerTransfer(joined.connID, dest) })

		route, ok := coord.sessionRoutes.Get(key)
		if !ok || route.CellID != dest || route.Epoch <= before.Epoch {
			t.Fatalf("session route = %+v (ok=%v), want cell %s past epoch %d", route, ok, dest, before.Epoch)
		}
		if s := g.lookupSession(connID); s == nil || s.cellID != dest || s.epoch != route.Epoch {
			t.Fatalf("gateway session = %+v, want cell %s at epoch %d", s, dest, route.Epoch)
		}
		localID := vcmLocalID(t, coord, connID)
		if localID != joined.connID {
			t.Fatalf("the handoff re-keyed the host session: VCM ID %d, cell conn %d", localID, joined.connID)
		}
		if _, epoch, ok := coord.vcm.LookupRouteByLocal(localID); !ok || epoch != route.Epoch {
			t.Fatalf("host VCM epoch = %d (ok=%v), want %d", epoch, ok, route.Epoch)
		}
	})
}

// TestAllPresetFramesStayWithTheirSession pins session isolation across the
// switch to VirtualConnManager IDs: the gateway connection IDs and the host's
// VCM IDs are two numberings, so a frame keyed by the wrong one lands in
// another player's session. Two players are connected at once; each one's
// forwarded op frame must reach only its own host session, and a frame each
// host session sends must reach only its own client.
func TestAllPresetFramesStayWithTheirSession(t *testing.T) {
	forEachInprocTransport(t, func(t *testing.T, transport string) {
		coord := newAllPresetFixture(t, transport, 1, 1)

		// A filler connection that never authenticates shifts the gateway's
		// numbering away from the host's, so a mix-up cannot pass by luck.
		coord.ConnMgr.AddTransport(&fakeClient{}, "127.0.0.1:40001")

		type player struct {
			name    string
			connID  uint32
			client  *fakeClient
			localID uint32
			view    playerView
		}
		players := []*player{{name: "alice"}, {name: "bob"}}
		for _, p := range players {
			p.connID, p.client = connectPlayer(coord, uuid.New(), p.name)
		}
		for _, p := range players {
			p.view = awaitPlayer(t, coord, p.name, "active", func(v playerView) bool { return v.state == engine.StateActive })
			p.localID = vcmLocalID(t, coord, p.connID)
			if p.view.connID != p.localID {
				t.Fatalf("%s: cell conn %d, VCM ID %d", p.name, p.view.connID, p.localID)
			}
		}
		if players[0].localID == players[0].connID && players[1].localID == players[1].connID {
			t.Fatal("gateway and host numberings coincide; the test cannot tell them apart")
		}

		// Client to host: an op frame of a type this process does not
		// register is forwarded to the player's host as a RoutePlayerCell op
		// would be, and queues on the VCM session it arrived for.
		for i, p := range players {
			p.client.queueOp(EncodeTypedOpFrame(0xFEED0000+uint32(i), uint64(100+i), []byte(p.name))[1:])
		}
		for i, p := range players {
			var got [][]byte
			waitFor(t, allPresetPlayerWait, p.name+"'s op frame to reach the host", func() bool {
				got = append(got, coord.vcm.DrainOpInput(p.localID)...)
				return len(got) > 0
			})
			typeID, _, body, err := DecodeTypedOpFrame(got[0])
			if err != nil || len(got) != 1 || typeID != 0xFEED0000+uint32(i) || string(body) != p.name {
				t.Fatalf("%s's host session received %d frame(s), first type %#x body %q (err %v); want only its own",
					p.name, len(got), typeID, body, err)
			}
		}

		// Host to client: each cell session's sends reach only its own
		// connection.
		for _, p := range players {
			payload := []byte("for-" + p.name)
			execOnLoop(t, p.view.cell, func() { p.view.cell.Engine.ConnMgr.SendReliable(p.localID, payload) })
		}
		for _, p := range players {
			waitFor(t, allPresetPlayerWait, p.name+"'s client to receive its frame", func() bool {
				return p.client.received([]byte("for-" + p.name))
			})
		}
		for _, p := range players {
			for _, other := range players {
				if other != p && p.client.received([]byte("for-"+other.name)) {
					t.Fatalf("%s's client received the frame sent to %s", p.name, other.name)
				}
			}
		}
	})
}

// TestAllPresetGatewayRunsMeshControl is the MOD-2.5b exit test for the
// gateway: the `all` preset's gateway reaches its own coordinator only over
// MeshControl on the in-memory listener, as a standalone gateway does over
// TCP. The coordinator holds a gateway control stream for it, arrived on the
// in-memory listener, and registered it Local; a login's SessionAnnounce
// reaches the coordinator over that stream (only the stream handler records
// the session on the gateway's registry entry); and the gateway's ID is
// reserved, so no stream from another process can take it and the in-memory
// listener admits no other.
func TestAllPresetGatewayRunsMeshControl(t *testing.T) {
	forEachInprocTransport(t, func(t *testing.T, transport string) {
		coord := newAllPresetFixture(t, transport, 1, 1)
		g := coord.gateway
		srv := coord.controlServer
		if srv == nil || coord.controlInproc == nil {
			t.Fatal("the all preset serves no in-memory MeshControl")
		}
		if coord.controlListener != nil {
			t.Fatalf("the all preset without --control-listen listens on %s", coord.controlListener.Addr())
		}

		srv.mu.RLock()
		cs := srv.gatewayStreams[g.id]
		srv.mu.RUnlock()
		if cs == nil {
			t.Fatalf("the coordinator holds no control stream for its gateway %q", g.id)
		}
		if !inprocControlPeer(cs.stream.Context()) {
			t.Fatal("the gateway's control stream did not arrive on the in-memory listener")
		}
		if reg := coord.gatewayRegistry.Get(g.id); reg == nil || !reg.Local {
			t.Fatalf("gatewayRegistry[%s] = %+v, want a Local entry", g.id, reg)
		}

		connID, _ := connectPlayer(coord, uuid.New(), "announcer")
		awaitPlayer(t, coord, "announcer", "active", func(v playerView) bool { return v.state == engine.StateActive })
		key := SessionKey{GatewayID: g.id, ConnID: connID}
		waitFor(t, allPresetPlayerWait, "the SessionAnnounce to reach the coordinator's stream handler", func() bool {
			reg := coord.gatewayRegistry.Get(g.id)
			return reg != nil && reg.Sessions[key]
		})
		if _, ok := coord.sessionRoutes.Get(key); !ok {
			t.Fatal("the announce recorded the session on the gateway but set no route")
		}

		if err := srv.admitGatewayRegistration(g.id, false); err == nil {
			t.Fatalf("a stream from another process may register as the in-process gateway %q", g.id)
		}
		if err := srv.admitHostRegistration(g.id, false); err == nil {
			t.Fatalf("a host stream may take the in-process gateway's ID %q", g.id)
		}
		if err := srv.admitGatewayRegistration("intruder", true); err == nil {
			t.Fatal("the in-memory listener admits a gateway other than the process's own")
		}
		if err := srv.admitGatewayRegistration(g.id, true); err != nil {
			t.Fatalf("the in-process gateway's own re-registration is refused: %v", err)
		}
	})
}
