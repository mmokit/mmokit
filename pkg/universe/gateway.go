// Package universe — gateway.go
//
// Gateway is the worker type responsible for terminating WebSocket
// connections, holding per-connection authentication state, and proxying
// client I/O to authoritative hosts over its mesh transport. Clients log in
// over HTTPS (/auth/*, served by ext/auth); the gateway binds a
// connection to the session cookie at the WebSocket upgrade, or to the UDP
// session key at the handshake, and then sends a PlayerAssignment to the
// target cell's host.
//
// # Data path
//
// Every gateway reaches hosts the same way, as MeshFrames over its
// HostNetwork (MOD-2.5a): the PlayerAssignment, the client's event and
// cell-routed op frames (ClientInput, from the per-connection
// runSessionPump), the disconnect (ClientDisconnect), and, inbound, the
// ClientFrames hosts send its connections. A standalone gateway's network is
// gRPC. The `all` preset's is an in-memory endpoint linked to the local host,
// whose VirtualConnManager gives each gateway connection a host-local ID, as
// a remote host's does. Cell ownership comes from a hostView: the
// coordinator's own state when the gateway shares its Process, PeerList
// broadcasts when it does not.
//
// # Embedded vs standalone control
//
// Embedded (the gateway shares a Process with the coordinator) reads and
// writes the coordinator's session state directly: spawn resolution,
// duplicate-login and reconnect detection through activeUsers, and
// sessionRoutes. Standalone (`--mode=gateway`) does the same over its
// MeshControl stream: ResolveSpawn, SessionAnnounce and the disconnect
// tombstone. MOD-2.5b moves the embedded gateway onto MeshControl too.

package universe

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/internal/mesh"
	"github.com/mmokit/mmokit/pkg/authn"
	"github.com/mmokit/mmokit/pkg/coords"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/metrics"
	"github.com/mmokit/mmokit/pkg/net"
	"github.com/mmokit/mmokit/pkg/ops"
	"github.com/mmokit/mmokit/pkg/service"
)

// Gateway terminates WebSocket connections, gates ops on per-connection
// authentication state, and routes authenticated players to the correct cell
// over its mesh transport.
type Gateway struct {
	id      string
	connMgr *net.ConnManager // real WebSocket server (concrete)
	log     *logger.Logger

	mu       sync.RWMutex
	sessions map[uint32]*localSession

	// hosts answers which host owns a cell and which cell owns a spawn
	// point. Build picks the implementation (processHostView or
	// peerListHostView); the gateway never branches on which.
	hosts hostView
	// baseCellSize is this process's cell geometry, for the default spawn
	// point.
	baseCellSize float32

	// hostNetwork carries every frame between this gateway and the hosts:
	// gRPC for a standalone gateway or a coordinator without a host, an
	// in-memory endpoint in the `all` preset (linkInprocHost).
	hostNetwork *HostNetwork
	// inprocHost is the local host an in-memory hostNetwork was linked to at
	// Build, or "" when the network is gRPC.
	inprocHost string

	// Only non-nil when running standalone:
	controlClient *meshGatewayClient

	// wsAddr is the WebSocket listen address advertised to the coordinator.
	// Set by standalone gateway mode; empty in embedded mode.
	wsAddr string

	// spawnOrch tracks in-flight ResolveSpawn RPC requests (standalone mode only).
	spawnOrch *spawnOrchestrator

	// Embedded mode: coordinator reference for direct access to the
	// coordinator's session state. nil when standalone.
	coord *Process

	// process is the local *Process that owns this Gateway. Set in BOTH
	// embedded and standalone build paths (in embedded mode it equals
	// coord). Used to reach process-local infrastructure that exists in
	// both modes — e.g. the cmdsys dispatcher and transport for service-
	// routed commands arriving on the gateway control stream, and
	// serviceRouting for PeerList-driven service announcement updates.
	process *Process

	// cfg points at the LOCAL Process's Config — set in BOTH embedded and
	// standalone build paths. Used for late-bound config that gets populated
	// after Build() (notably AuthResolver / AuthCookieName, stamped by the auth
	// service's OnReady during startServices). Don't substitute g.coord.cfg
	// here: g.coord is nil for standalone gateways.
	cfg *Config

	// tickRate is copied from Config.TickRate at construction time and sent
	// to every newly connected client via the typed ServerConfig event so
	// the client knows the server tick cadence (used for interpolation
	// math). Must be set in BOTH embedded and standalone modes — the
	// client relies on it regardless of where the gateway lives.
	tickRate uint32

	// Gateway-plane state. Populated during Build() from Process's
	// corresponding fields.
	sessionRoutes *sessionRoutes
	httpServer    *http.Server

	// authMu guards authStates.
	authMu     sync.Mutex
	authStates map[uint32]connAuthState
}

// connAuthState is the gateway's authoritative per-connection auth record.
// Populated by onAuthSuccess when a connection binds to an identity: the
// session cookie at the WebSocket upgrade (onWSUpgrade), the UDP session key
// at the handshake (Process.bindUDPSession), or Config.AnonymousAuth.
type connAuthState struct {
	authenticated bool
	userID        uuid.UUID
	username      string
	sessionToken  string
	expiresAtMs   int64
	authedAt      time.Time
}

// localSession records the gateway-side routing state for one authenticated player.
type localSession struct {
	connID   uint32
	userID   uuid.UUID
	username string
	token    string // session token bound to the auth login
	hostID   string // current authoritative host; a mesh peer of the gateway
	cellID   MeshCellID
	epoch    uint64
	spawnLoc coords.Location // resolved at login; forwarded in PlayerAssignment

	// isReconnect is set when the login reattaches to a lingering
	// grace-period session: from the standalone gateway's resolveSpawn RPC,
	// or from the embedded gateway's activeUsers check in
	// dispatchPlayerAssignment. Carried on the PlayerAssignment so the
	// destination cell rebinds the lingering entity instead of spawning a
	// fresh one.
	isReconnect bool
}

// handleEvent handles a net.PlayerEvent (connect or disconnect) from ConnManager.Events().
// For connect events it sends the server-config tick rate; a connection that
// did not bind an identity at the upgrade or UDP handshake stays
// unauthenticated.
// For disconnect events it delegates to handleDisconnect.
func (g *Gateway) handleEvent(evt net.PlayerEvent) {
	if evt.Connected {
		// Send the typed ServerConfig event immediately so the client
		// has the tick rate before any world update arrives. The client divides
		// elapsed frame time by state.tickMs for interpolation, so a
		// missing config silently produces interp = Infinity (clamped
		// to 2.0, forcing extrapolation) or NaN at the exact tick-
		// arrival instant — causing entities to snap in 50ms steps
		// instead of interpolating smoothly, and to flicker to
		// (NaN, NaN) for one frame on every tick boundary.
		g.sendServerConfig(evt.ConnID)
		// Report the state rather than assume it. A UDP session is
		// authenticated by its handshake, and the binding frequently wins the
		// race against this event, so a hard-coded "(unauthenticated)" told
		// operators the opposite of the truth for a connection that already
		// had a player assigned.
		if g.isAuthenticated(evt.ConnID) {
			g.log.Log(CatNetConn, "gateway: conn %d connected (authenticated)", evt.ConnID)
		} else {
			g.log.Log(CatNetConn, "gateway: conn %d connected (unauthenticated)", evt.ConnID)
		}
		// The per-conn pump owns the connection's only drain: the pre-auth
		// window (RouteGatewayLocal ops dispatched inline) and post-auth
		// forwarding to the player's host.
		go g.runSessionPump(evt.ConnID)
		return
	}
	g.handleDisconnect(evt)
}

// isAuthenticated reports whether connID is in the authenticated set.
func (g *Gateway) isAuthenticated(connID uint32) bool {
	g.authMu.Lock()
	defer g.authMu.Unlock()
	return g.authStates[connID].authenticated
}

// authStateOf returns a copy of the auth state for connID.
func (g *Gateway) authStateOf(connID uint32) (connAuthState, bool) {
	g.authMu.Lock()
	defer g.authMu.Unlock()
	s, ok := g.authStates[connID]
	return s, ok
}

// clearAuthState removes any auth state for connID. Called on disconnect
// and when the gateway kicks a connection.
func (g *Gateway) clearAuthState(connID uint32) {
	g.authMu.Lock()
	defer g.authMu.Unlock()
	delete(g.authStates, connID)
}

// onAuthSuccess binds a connection to an identity: from onWSUpgrade for the
// session cookie (or Config.AnonymousAuth), and from Process.bindUDPSession
// for a UDP session key. It commits the per-connection auth record and then
// dispatches the downstream PlayerAssignment to the appropriate cell.
func (g *Gateway) onAuthSuccess(connID uint32, userID uuid.UUID, username, token string, expiresAtMs int64) {
	g.authMu.Lock()
	prev := g.authStates[connID]
	// A connection binds to one identity. Switching a live connection to a
	// DIFFERENT user would leave two PlayerAssignments dispatched against one
	// connection, with the second player's frames routed over a session the
	// first still believes is theirs. Each binding path runs once per
	// connection, so this guard is defence in depth.
	if prev.authenticated && prev.userID != userID {
		g.authMu.Unlock()
		g.log.Log(CatNetConn, "gateway: refusing to rebind conn=%d from user=%s to user=%s — one connection, one identity",
			connID, prev.username, username)
		return
	}
	g.authStates[connID] = connAuthState{
		authenticated: true,
		userID:        userID,
		username:      username,
		sessionToken:  token,
		expiresAtMs:   expiresAtMs,
		authedAt:      time.Now(),
	}
	g.authMu.Unlock()
	g.dispatchPostAuthAssignment(connID, userID, username, token)
}

// onWSUpgrade fires synchronously after a WebSocket upgrade succeeds,
// before any frames flow. If the request carries a valid auth cookie,
// the gateway binds the session at upgrade time through onAuthSuccess.
// If no cookie or the cookie is invalid, the connection upgrades
// unauthenticated; the web client's /auth/me or /auth/login round-trip
// will clear any stale cookie.
//
// Config.AnonymousAuth is the dev/example escape hatch: when no
// AuthResolver is registered, the gateway synthesizes a fresh session
// per upgrade so OnPlayerJoin fires without any login plumbing.
func (g *Gateway) onWSUpgrade(uc net.UpgradeContext) {
	if g.cfg == nil {
		return
	}
	if g.cfg.AuthResolver == nil {
		if g.cfg.AnonymousAuth {
			g.onAuthSuccess(uc.ConnID, uuid.New(), fmt.Sprintf("anon-%d", uc.ConnID), "", 0)
		}
		return
	}
	cookieName := g.cfg.AuthCookieName
	if cookieName == "" {
		cookieName = authn.DefaultCookieName
	}
	cookie, err := uc.Request.Cookie(cookieName)
	if err != nil || cookie.Value == "" {
		return
	}
	resolved, err := g.cfg.AuthResolver.Resolve(uc.Request.Context(), cookie.Value)
	if err != nil {
		g.log.Log(CatNetConn, "ws upgrade: cookie validate failed conn=%d: %v", uc.ConnID, err)
		return
	}
	g.onAuthSuccess(uc.ConnID, resolved.UserID, resolved.Username, cookie.Value, resolved.ExpiresAt.UnixMilli())
}

// kickConn tears down an existing connection — used by the duplicate-active
// rejection path in dispatchPostAuthAssignment when a second window logs in
// for an already-online user_id. Reason is logged; no SE_KICKED event is
// sent today (gateway-crash transparent reconnect will land in a follow-up
// phase). The client sees a clean WebSocket close and surfaces the rejection
// via the existing onClose → onLoginRejected handler.
func (g *Gateway) kickConn(connID uint32, reason string) {
	g.clearAuthState(connID)
	g.mu.Lock()
	delete(g.sessions, connID)
	g.mu.Unlock()
	g.log.Log(CatNetConn, "gateway: kicking conn=%d (%s)", connID, reason)
	g.connMgr.Remove(connID)
}

// dispatchPostAuthAssignment runs after auth succeeds: it looks up the spawn
// location, resolves the target cell via PlayerRouter (or the gateway's
// hostView) and the cell's host, records the localSession, and sends the
// PlayerAssignment to that host. A cell with no host gets no assignment.
func (g *Gateway) dispatchPostAuthAssignment(connID uint32, userID uuid.UUID, username, token string) {
	res := g.resolveSpawn(context.Background(), userID, username)

	// Duplicate-active rejection. Another window is already online for this
	// user_id; close the new WS without dispatching a PlayerAssignment so
	// the original session keeps playing uninterrupted. Standalone gateway
	// gets the flag piggybacked on SpawnResolved (set by
	// applyResolveSpawnReconnect on the coord); embedded gateway runs the
	// same check inline via activeUserLocked. Both paths converge here.
	rejected := res.Rejected
	if !rejected && g.coord != nil {
		g.coord.mu.RLock()
		if loc := g.coord.activeUserLocked(userID); loc != nil && loc.Active {
			rejected = true
		}
		g.coord.mu.RUnlock()
	}
	if rejected {
		g.log.Log(CatNetConn, "gateway: rejecting duplicate login conn=%d user=%s — another session is active", connID, username)
		g.kickConn(connID, "another session is active for this user")
		return
	}

	loc := res.Location

	var cellID MeshCellID
	var hostID string
	isReconnect := false

	// Standalone gateway: the coordinator may have piggybacked reconnect
	// routing onto the SpawnResolved response. Embedded mode runs the same
	// detection inline at dispatchPlayerAssignment via activeUserLocked, so
	// the override only fires for the standalone (g.coord == nil) path.
	if g.coord == nil && res.IsReconnect && res.TargetCellID != "" {
		cellID = MeshCellID(res.TargetCellID)
		hostID = res.TargetHostID
		isReconnect = true
	}

	if cellID == "" {
		if g.coord != nil && g.coord.cfg.PlayerRouter != nil {
			cellID = MeshCellID(g.coord.cfg.PlayerRouter(userID, username))
		}
		if cellID == "" {
			cellID = g.hosts.CellAtPosition(loc.X, loc.Y)
		}
		if cellID == "" {
			g.log.Log(CatNetConn, "gateway: no cell for user=%s loc=(%f,%f)", username, loc.X, loc.Y)
			return
		}
	}

	if hostID == "" {
		hostID = g.hosts.HostForCell(cellID)
	}
	if hostID == "" {
		g.log.Log(CatNetConn, "gateway: no host for cell %s (user=%s); no assignment sent", cellID, username)
		return
	}

	sess := &localSession{
		connID:      connID,
		userID:      userID,
		username:    username,
		token:       token,
		hostID:      hostID,
		cellID:      cellID,
		epoch:       1,
		spawnLoc:    loc,
		isReconnect: isReconnect,
	}
	g.mu.Lock()
	g.sessions[connID] = sess
	g.mu.Unlock()

	g.announceSession(sess)
	if err := g.dispatchPlayerAssignment(sess); err != nil {
		g.log.Log(CatNetConn, "gateway: dispatchPlayerAssignment conn=%d user=%s: %v",
			connID, username, err)
		return
	}

	// Stamp the UUID-keyed activeUsers index so reconnect detection
	// (activeUserLocked) and duplicate-active rejection can find this
	// session on a subsequent auth attempt for the same user_id.
	// Without this, activeUsers stays empty and every login creates a
	// fresh entity instead of reattaching to the lingering session.
	//
	// In standalone mode the gateway can't reach activeUsers directly;
	// announceSession carries user_id on SessionAnnounce and the coord-side
	// handler runs the same registration there.
	if g.coord != nil {
		// A snapshot: an embedded reconnect re-targeted the session, and
		// OnUpstreamSwitch may already be moving it.
		if cur := g.lookupSession(connID); cur != nil {
			g.coord.registerAuthenticatedSession(userID, username, g.id, connID, cur.hostID, cur.cellID)
		}
	}

	// Publish the session-enter event on the per-process bus. Any service
	// (chat presence, future presence service, achievements) subscribed
	// at Init time receives the event synchronously. No-op if Bus is nil
	// (defensive — Bus is always constructed in Process.New, but standalone
	// fixture tests may bypass that path).
	if g.process != nil && g.process.bus != nil {
		service.Publish(g.process.bus, service.SessionEnterEvent{
			ConnID:    connID,
			UserID:    userID.String(),
			Username:  username,
			GatewayID: g.id,
		})
		g.log.Log(CatServicesBus, "publish SessionEnterEvent conn=%d user=%s gw=%s",
			connID, username, g.id)
	}
}

// sendServerConfig writes the typed ServerConfig event with the cached
// tick rate to the given connection via the local ConnManager. Works
// identically in embedded and standalone modes because g.connMgr is
// always the process's real WebSocket-serving ConnManager. Falls back
// silently when tickRate is zero (tests / misconfigured setup) or when the
// registry's ServerConfig encoder is unset (test paths that never import
// mmokit, so the framework wire types are undeclared).
func (g *Gateway) sendServerConfig(connID uint32) {
	if g.tickRate == 0 {
		return
	}
	build := g.process.Wire().FrameworkEncoders().ServerConfig
	if build == nil {
		return
	}
	// Read the fingerprint off the Process at send time rather than caching it
	// on the Gateway: both Gateway literals are constructed inside Build(),
	// before the protocol is assembled, so a captured field would be zero.
	frame := build(g.tickRate, g.process.SchemaFingerprint())
	if frame == nil {
		// Encoder guard rejected the payload — already counted and logged.
		return
	}
	g.connMgr.SendReliable(connID, frame)
}

// handleDisconnect owns the full disconnect cleanup for a connection:
//  1. Drop the session record and the connection's auth state.
//  2. Clean up the coordinator's session route (embedded) and publish
//     SessionLeaveEvent.
//  3. Send ClientDisconnect to the session's host, which delivers
//     MsgPlayerDisconnected to the owning cell so the engine's grace-period
//     state machine runs.
//  4. Standalone only: tombstone the session on the coordinator with a
//     SessionAnnounce that names no host.
func (g *Gateway) handleDisconnect(evt net.PlayerEvent) {
	connID := evt.ConnID

	g.mu.Lock()
	sess, found := g.sessions[connID]
	var snapshot localSession
	if found {
		snapshot = *sess
		delete(g.sessions, connID)
	}
	g.mu.Unlock()

	// Always drop any auth state for this connection.
	g.clearAuthState(connID)

	if !found {
		g.log.Log(CatNetConn, "gateway: conn %d disconnected before authentication", connID)
		return
	}
	sess = &snapshot

	g.log.Log(CatNetConn, "gateway: conn %d user=%s disconnected from cell=%s host=%s",
		connID, sess.username, sess.cellID, sess.hostID)

	// Embedded: clean up the coordinator's session route table directly.
	if g.coord != nil {
		g.coord.sessionRoutes.Remove(SessionKey{GatewayID: g.id, ConnID: connID})
	}

	// Publish the session-leave event on the per-process bus. Subscribers
	// (chat presence, future presence service, etc) drop per-conn state.
	// Idempotent on the chat-side handler.
	if g.process != nil && g.process.bus != nil {
		userIDStr := ""
		if sess.userID != uuid.Nil {
			userIDStr = sess.userID.String()
		}
		service.Publish(g.process.bus, service.SessionLeaveEvent{
			ConnID:    connID,
			UserID:    userIDStr,
			GatewayID: g.id,
		})
		g.log.Log(CatServicesBus, "publish SessionLeaveEvent conn=%d gw=%s",
			connID, g.id)
	}

	frame := &meshpb.MeshFrame{
		Msg: &meshpb.MeshFrame_ClientDisconnect{
			ClientDisconnect: &meshpb.ClientDisconnect{
				GatewayId: g.id,
				ConnId:    connID,
				Reason:    "client disconnected",
			},
		},
	}
	if err := g.hostNetwork.SendReliable(sess.hostID, frame); err != nil {
		g.log.Log(CatNetConn, "gateway: ClientDisconnect to host=%s conn=%d failed: %v", sess.hostID, connID, err)
	}

	// Standalone: notify the coordinator to remove the session from
	// sessionRoutes. A SessionAnnounce with empty target_host_id is the
	// tombstone convention: the coordinator removes the route rather than
	// setting it.
	if g.controlClient != nil {
		msg := &meshpb.HostMessage{
			Msg: &meshpb.HostMessage_SessionAnnounce{
				SessionAnnounce: &meshpb.SessionAnnounce{
					GatewayId:    g.id,
					ConnId:       connID,
					Username:     sess.username,
					TargetHostId: "", // empty = removal tombstone
					TargetCellId: "",
				},
			},
		}
		if err := g.controlClient.send(msg); err != nil {
			g.log.Log(CatNetConn, "gateway: session removal announce conn=%d failed: %v", connID, err)
		}
	}
}

// announceSession registers the session in coord.sessionRoutes.
// In embedded mode this is a direct write. In standalone mode it emits a
// SessionAnnounce message over the MeshControl stream.
func (g *Gateway) announceSession(sess *localSession) {
	if g.coord != nil {
		// Embedded mode: write directly into the coordinator's routing table.
		g.coord.sessionRoutes.Set(&SessionRoute{
			Key:      SessionKey{GatewayID: g.id, ConnID: sess.connID},
			Username: sess.username,
			HostID:   sess.hostID,
			CellID:   sess.cellID,
			Epoch:    sess.epoch,
		})
		return
	}
	// Standalone mode: emit SessionAnnounce via the gateway control client.
	if g.controlClient == nil {
		g.log.Log(CatNetConn, "gateway: announceSession — no controlClient in standalone mode")
		return
	}
	var userIDStr string
	if sess.userID != uuid.Nil {
		userIDStr = sess.userID.String()
	}
	msg := &meshpb.HostMessage{
		Msg: &meshpb.HostMessage_SessionAnnounce{
			SessionAnnounce: &meshpb.SessionAnnounce{
				GatewayId:    g.id,
				ConnId:       sess.connID,
				Username:     sess.username,
				TargetHostId: sess.hostID,
				TargetCellId: string(sess.cellID),
				UserId:       userIDStr,
			},
		},
	}
	if err := g.controlClient.send(msg); err != nil {
		g.log.Log(CatNetConn, "gateway: SessionAnnounce send failed conn=%d user=%s: %v", sess.connID, sess.username, err)
	}
}

// dispatchPlayerAssignment sends a PlayerAssignment for sess to its host as a
// MeshFrame, which the host's VirtualConnManager registers under a host-local
// connection ID before the cell sees it. The embedded gateway first checks the
// coordinator's activeUsers for a lingering grace-period session and, when one
// exists on a live cell, re-targets the assignment there as a reconnect.
//
// Duplicate-active rejection happens upstream in dispatchPostAuthAssignment
// (single early-exit before any session state is mutated). By the time we
// reach this method the user is either fresh-login or grace-period reconnect.
func (g *Gateway) dispatchPlayerAssignment(sess *localSession) error {
	if g.coord != nil {
		g.retargetEmbeddedReconnect(sess)
	}

	g.mu.RLock()
	route := *sess
	g.mu.RUnlock()
	frame := &meshpb.MeshFrame{
		DestCellId: string(route.cellID),
		Msg: &meshpb.MeshFrame_PlayerAssignment{
			PlayerAssignment: &meshpb.PlayerAssignment{
				ConnId:           route.connID,
				GatewayId:        g.id,
				UserId:           route.userID.String(),
				Username:         route.username,
				SessionToken:     route.token,
				ToCellId:         string(route.cellID),
				Epoch:            route.epoch,
				StreamGeneration: uint32(route.epoch),
				SpawnLocation:    locationToProto(route.spawnLoc),
				IsReconnect:      route.isReconnect,
			},
		},
	}
	if err := g.hostNetwork.SendReliable(route.hostID, frame); err != nil {
		// Clean up the session we just added.
		g.mu.Lock()
		delete(g.sessions, route.connID)
		g.mu.Unlock()
		if g.coord != nil {
			g.coord.sessionRoutes.Remove(SessionKey{GatewayID: g.id, ConnID: route.connID})
		}
		return fmt.Errorf("gateway: PlayerAssignment to host=%s cell=%s: %w", route.hostID, route.cellID, err)
	}
	g.log.Log(CatNetConn, "gateway: conn=%d user=%s -> host=%s cell=%s reconnect=%v",
		route.connID, route.username, route.hostID, route.cellID, route.isReconnect)

	// The per-conn pump was already started in handleEvent at connect time —
	// it will pick up the freshly recorded session on its next tick and start
	// forwarding RoutePlayerCell ops + event frames to the assigned host.
	return nil
}

// retargetEmbeddedReconnect points sess at the user's lingering grace-period
// session, when the coordinator this gateway shares a Process with has one on
// a cell some host still owns, and records the route there. Otherwise sess is
// left as a fresh login. A standalone gateway gets the same answer from
// ResolveSpawn instead; MOD-2.5b moves this onto that path.
func (g *Gateway) retargetEmbeddedReconnect(sess *localSession) {
	var reconnectCellID MeshCellID
	g.coord.mu.RLock()
	if loc := g.coord.activeUserLocked(sess.userID); loc != nil && !loc.Active {
		reconnectCellID = loc.CellID
	}
	g.coord.mu.RUnlock()
	if reconnectCellID == "" {
		return
	}
	hostID := g.hosts.HostForCell(reconnectCellID)
	if hostID == "" {
		// Cell gone (e.g. merged): a fresh login.
		g.log.Log(CatNetConn, "gateway: lingering cell %s for user=%s has no host; fresh login", reconnectCellID, sess.username)
		return
	}
	g.mu.Lock()
	sess.hostID = hostID
	sess.cellID = reconnectCellID
	sess.isReconnect = true
	route := *sess
	g.mu.Unlock()
	g.coord.sessionRoutes.Set(&SessionRoute{
		Key:      SessionKey{GatewayID: g.id, ConnID: route.connID},
		Username: route.username,
		HostID:   route.hostID,
		CellID:   route.cellID,
		Epoch:    route.epoch,
	})
	g.log.Log(CatNetConn, "gateway: reconnect conn=%d user=%s -> host=%s cell=%s", route.connID, route.username, route.hostID, route.cellID)
}

// lookupSession returns an immutable-by-convention snapshot of the localSession
// for connID, or nil if absent. Never expose the map-owned pointer after
// releasing g.mu: OnUpstreamSwitch mutates route fields concurrently with the
// session pump, and a torn hostID/epoch pair sends an otherwise valid frame to
// the wrong routing generation.
func (g *Gateway) lookupSession(connID uint32) *localSession {
	g.mu.RLock()
	defer g.mu.RUnlock()
	sess := g.sessions[connID]
	if sess == nil {
		return nil
	}
	snapshot := *sess
	return &snapshot
}

// snapshotSessions returns a slice of copies of every live local session,
// taken under g.mu with the same discipline as lookupSession: the map-owned
// pointers are never exposed, because OnUpstreamSwitch mutates route fields
// concurrently with the session pump. Used by the control client to replay
// SessionAnnounce after a coordinator reconnect.
func (g *Gateway) snapshotSessions() []*localSession {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]*localSession, 0, len(g.sessions))
	for _, sess := range g.sessions {
		if sess == nil {
			continue
		}
		snapshot := *sess
		out = append(out, &snapshot)
	}
	return out
}

// replicationReceiptHost snapshots the current upstream route for a tracked
// replication frame. Receipt traffic is stricter than ordinary frame routing:
// both the gateway identity and epoch must match exactly so an enqueue from a
// superseded authority cannot acknowledge a new cell's pending transaction.
func (g *Gateway) replicationReceiptHost(connID uint32, gatewayID string, epoch uint64, sourceHostID string) (string, bool) {
	if g == nil || epoch == 0 || gatewayID == "" || gatewayID != g.id || sourceHostID == "" {
		return "", false
	}
	g.mu.RLock()
	sess, ok := g.sessions[connID]
	if !ok || sess.epoch != epoch || sess.hostID == "" || sess.hostID != sourceHostID {
		g.mu.RUnlock()
		return "", false
	}
	hostID := sess.hostID
	g.mu.RUnlock()
	return hostID, true
}

// removeSession removes the session record for the given connID.
func (g *Gateway) removeSession(connID uint32) {
	g.mu.Lock()
	delete(g.sessions, connID)
	g.mu.Unlock()
}

// OnUpstreamSwitch updates the session's authoritative host, cell, and epoch
// after a cross-host entity handoff or cell-structure change (split/merge).
// Called by the coordinator (embedded mode) or by the standalone gateway's
// meshControlClient dispatch (standalone) when a CoordMessage.UpstreamSwitch
// arrives. newCell may be empty when only the host changes (migrate keeps
// the same cellID).
func (g *Gateway) OnUpstreamSwitch(connID uint32, newHost string, newCell MeshCellID, newEpoch uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	sess, ok := g.sessions[connID]
	if !ok {
		g.log.Log(CatNetConn, "gateway: UpstreamSwitch for unknown conn %d", connID)
		return
	}
	sess.hostID = newHost
	if newCell != "" {
		sess.cellID = newCell
	}
	sess.epoch = newEpoch
	g.log.Log(CatNetConn, "gateway: upstream switched conn=%d -> host=%s cell=%s epoch=%d", connID, newHost, sess.cellID, newEpoch)
}

// reconcileRemotePeers opens MeshData streams to every host listed in pl
// and tears down streams to hosts no longer present. Mirror of the
// applyPeerList peer-reconcile loop in mesh_gateway_client.go, but callable
// directly from the embedded-gateway path where there is no MeshControl
// stream to the coordinator (because the coordinator is in-process).
//
// Called by assignmentEngine.broadcastPeerList after rebalance/register so
// the embedded gateway's outbound peer set stays in sync with the live
// cluster topology. Cell ownership needs no copy here: the embedded
// gateway's processHostView reads it live.
//
// An in-memory gateway network (the `all` preset) is left alone. Its one
// peer is the local host, linked at Build (linkInprocHost), which publishes
// no MeshData address and so is absent from pl.Hosts: reconciling would tear
// the link down. And it cannot dial a remote host's gRPC address, so a remote
// host that joins an `all` coordinator stays unreachable from this gateway,
// as it was when the embedded gateway had no network at all.
func (g *Gateway) reconcileRemotePeers(pl *meshpb.PeerList) {
	if g == nil || g.hostNetwork == nil || pl == nil || g.inprocHost != "" {
		return
	}
	wanted := make(map[string]string, len(pl.Hosts))
	for _, hr := range pl.Hosts {
		if hr.HostId == g.id {
			continue // don't dial ourselves
		}
		if hr.GrpcAddr == "" {
			continue
		}
		wanted[hr.HostId] = hr.GrpcAddr
	}
	for hid, addr := range wanted {
		if err := g.hostNetwork.Connect(hid, addr, mesh.PeerNode); err != nil {
			g.log.Log(CatMeshCell, "gateway: Connect node %s (%s) failed: %v", hid, addr, err)
		}
	}
	// Drop outbound streams to hosts no longer present.
	for _, p := range g.hostNetwork.Peers() {
		if p.Kind != mesh.PeerNode {
			continue
		}
		if _, keep := wanted[p.ID]; !keep {
			g.hostNetwork.Disconnect(p.ID)
			g.log.Log(CatMeshCell, "gateway: disconnected from node %s", p.ID)
		}
	}
}

// linkInprocHost links an in-memory gateway network to the local host's
// in-memory network, both ways: the gateway sends assignments, client frames
// and disconnects to the host, and the host's VirtualConnManager sends
// ClientFrames back. Called once from Build in the `all` preset.
func (g *Gateway) linkInprocHost(host *HostNetwork) error {
	if host.HostID() == g.id {
		return fmt.Errorf("gateway and host share the mesh peer ID %q; set distinct --gateway-id and --host-id", g.id)
	}
	if err := host.Connect(g.id, g.hostNetwork.Addr(), mesh.PeerGateway); err != nil {
		return fmt.Errorf("host %s to gateway %s: %w", host.HostID(), g.id, err)
	}
	if err := g.hostNetwork.Connect(host.HostID(), host.Addr(), mesh.PeerNode); err != nil {
		return fmt.Errorf("gateway %s to host %s: %w", g.id, host.HostID(), err)
	}
	g.inprocHost = host.HostID()
	g.log.Log(CatNetConn, "gateway %s: linked to local host %s over the in-memory mesh transport", g.id, g.inprocHost)
	return nil
}

// runSessionPump is the per-conn goroutine that owns the connection's
// inbound drain on every gateway. Started at connect time from handleEvent so
// it covers BOTH pre-auth and post-auth traffic — in the pre-auth window
// the pump dispatches RouteGatewayLocal typed-ops inline and answers every
// other op with an OperationError; post-auth, RoutePlayerCell ops are
// forwarded to the player's authoritative host via MeshData.
//
// Forking on RouteKind inside the pump is what closes the race that
// previously caused chat (RouteGatewayLocal) ops to be silently forwarded
// to a host that doesn't run the chat service. Before the fork, the OpRouter
// (5ms) and the pump (1ms) drained the same queue concurrently; the faster
// pump wired everything to the host, so the local dispatch never ran. The
// OpRouter now drains only a host's VirtualConnManager, never a client
// connection (Process.Start).
//
// The pump exits when the underlying connection is gone (Get(connID)==nil),
// regardless of session state — disconnect tears the conn down before the
// session is reaped, so this is a strict superset of "session removed".
func (g *Gateway) runSessionPump(connID uint32) {
	ticker := time.NewTicker(1 * time.Millisecond)
	defer ticker.Stop()

	for range ticker.C {
		if g.connMgr.Get(connID) == nil {
			return // connection closed
		}
		sess := g.lookupSession(connID) // may be nil pre-auth

		// Plan 1 Phase 5 unified the typed client-input channel (0x02)
		// with the event channel (0x00); Phase 7 then deleted the 0x02
		// constant entirely. The gateway drains two queues: events
		// (carries framework-level ServerEvent envelopes and typed-input
		// frames) and ops.
		//
		// Events have no gateway-local route kind — every event frame is
		// forwarded to the player's host. Skip when there's no session
		// (pre-auth window): event frames before authentication have
		// nowhere to go.
		if sess != nil {
			g.forwardChannel(sess, connID, g.connMgr.DrainInput(connID), net.ChannelEvent, "event")
		} else {
			// Drain anyway so frames don't accumulate; pre-auth event
			// frames are not expected, but we don't want them to wedge
			// the queue.
			g.connMgr.DrainInput(connID)
		}

		// Op frames are forked on RouteKind — see processOpFrame.
		for _, raw := range g.connMgr.DrainOpInput(connID) {
			g.processOpFrame(connID, sess, raw)
		}
	}
}

// processOpFrame forks per-frame on the typed-op RouteKind. RouteGatewayLocal
// ops are dispatched inline via DispatchTypedOpInbound and the response is
// shipped back to the client over the WS reliable channel. Everything else
// (RoutePlayerCell, unknown typeIDs) is forwarded to the player's host via
// the existing MeshData ClientInput path so the cell can route it.
//
// A connection that has not authenticated runs no op at all: players
// authenticate over HTTPS and present the cookie at the WebSocket upgrade
// (onWSUpgrade), so an op frame before that is refused before decode and
// counted as ingress reason "unauthenticated". No op needs the window since
// the op-channel auth ops were deleted (MOD-1.2).
//
// An authenticated connection may still have no session until its cell
// assignment lands; without one, RoutePlayerCell ops have no destination.
// The ops registry rejects RouteGatewayLocal handlers from being registered
// with stale typeIDs, so an unknown typeID there is either a malformed frame
// or a misconfigured client; we drop with an OperationError back to the
// client (best-effort) rather than silently swallowing it.
// The recover is PER FRAME, not per goroutine: runSessionPump owns the
// connection's only drain, so unwinding it would leave the queues to fill until
// the connection is torn down. Recovering here drops exactly the offending
// frame and the pump keeps draining.
//
// The barrier is deliberately here and NOT inside DispatchTypedOpInbound. That
// function must stay panic-transparent so the codec fuzz targets report
// crashers instead of silently passing.
//
// sess is nil until the authenticated connection is assigned. The reflection
// decoder reached from here no longer trusts
// wire-supplied lengths: DispatchTypedOpInbound decodes the body through
// ReflectUnmarshalStrict under this process's client ingress profile, which
// bounds every read and charges every allocation before making it. The recover
// stays because it also covers the registered handler, which is game code.
func (g *Gateway) processOpFrame(connID uint32, sess *localSession, raw []byte) {
	if !g.isAuthenticated(connID) {
		metrics.Ingress().RecordRejected(metrics.SurfaceClient, metrics.ReasonUnauthenticated)
		g.log.Log(CatNetConn, "gateway: refused op frame from unauthenticated conn=%d (%d bytes)", connID, len(raw))
		return
	}
	defer func() {
		if r := recover(); r != nil {
			metrics.Ingress().RecordRejected(metrics.SurfaceClient, metrics.ReasonPanicRecovered)
			g.log.Log(CatNetConn, "gateway: op frame panic conn=%d bytes=%d panic=%v",
				connID, len(raw), r)
		}
	}()

	typeID, _, _, decErr := DecodeTypedOpFrame(raw)
	if decErr != nil {
		// Structurally invalid frame: nothing we can do. The dispatcher
		// would also drop it (no request_id to correlate an error).
		g.log.Log(CatNetConn, "gateway: op decode conn=%d: %v", connID, decErr)
		return
	}

	entry, routeKnown := g.process.Wire().LookupTypedOp(typeID)

	if routeKnown && entry.Kind == RouteGatewayLocal {
		// Build OpContext with ConnID + Username + ClientIP, matching
		// pkg/ops/router.go's poll() construction so handlers see the
		// same context shape regardless of which drain path delivered
		// the frame.
		username := ""
		if sess != nil {
			username = sess.username
		}
		opCtx := &ops.OpContext{
			ConnID:   connID,
			Username: username,
			ClientIP: ops.ParseClientIP(g.connMgr.RemoteAddrString(connID)),
		}
		// nil router: RouteGatewayLocal handlers don't use cell routing.
		// DispatchTypedOpInbound returns the response frame with the
		// channel byte (0x01) already prepended, suitable for direct
		// SendReliable.
		// g.process is set in BOTH embedded and standalone build paths, unlike
		// g.coord which is nil for a standalone gateway. clientWireLimits
		// tolerates a nil receiver for the fixtures that build a bare Gateway.
		if respFrame := DispatchTypedOpInbound(g.process.Wire(), raw, opCtx, nil, g.process.clientWireLimits()); respFrame != nil {
			g.connMgr.SendReliable(connID, respFrame)
		}
		return
	}

	// RoutePlayerCell or unknown typeID → forward to the host. Without
	// a session, there's nowhere to forward; drop with a best-effort
	// OperationError so the client sees a failure instead of hanging.
	if sess == nil {
		if respFrame := encodeTypedOpUnroutable(g.process.Wire(), raw); respFrame != nil {
			g.connMgr.SendReliable(connID, respFrame)
		}
		return
	}
	g.forwardOpFrame(sess, connID, raw)
}

// encodeTypedOpUnroutable builds an OperationError response correlated to
// the request_id in raw. Used for op frames that arrive before authentication
// completes (no session → no host to forward to). Returns nil when the
// registry has no OperationError encoder or the frame is structurally bad.
func encodeTypedOpUnroutable(wire *WireRegistry, raw []byte) []byte {
	_, requestID, _, err := DecodeTypedOpFrame(raw)
	if err != nil {
		return nil
	}
	return encodeOpError(wire, requestID, opErrorHandlerFailed,
		"op requires an authenticated session")
}

// forwardOpFrame wraps a single op-channel payload in a MeshFrame.ClientInput
// and ships it to the player's authoritative host. Extracted from
// forwardChannel so the per-frame fork in processOpFrame can call it directly.
func (g *Gateway) forwardOpFrame(sess *localSession, connID uint32, raw []byte) {
	frame := &meshpb.MeshFrame{
		Msg: &meshpb.MeshFrame_ClientInput{
			ClientInput: &meshpb.ClientInput{
				GatewayId: g.id,
				ConnId:    connID,
				Epoch:     sess.epoch,
				Data:      raw,
				Channel:   uint32(net.ChannelOperation),
			},
		},
	}
	if err := g.hostNetwork.SendOrdered(sess.hostID, frame); err != nil {
		g.log.Log(CatNetConn, "gateway: ClientInput (op) forward conn=%d host=%s: %v", connID, sess.hostID, err)
	}
}

// forwardChannel wraps each drained payload in a MeshFrame.ClientInput tagged
// with its source wire channel and forwards to the authoritative host. The
// channel tag lets the host dispatch into the matching per-session queue
// without sniffing payload bytes. Op-channel forwarding now goes through
// processOpFrame → forwardOpFrame; this function remains for the event
// channel.
func (g *Gateway) forwardChannel(sess *localSession, connID uint32, msgs [][]byte, channel byte, kind string) {
	for _, raw := range msgs {
		frame := &meshpb.MeshFrame{
			Msg: &meshpb.MeshFrame_ClientInput{
				ClientInput: &meshpb.ClientInput{
					GatewayId: g.id,
					ConnId:    connID,
					Epoch:     sess.epoch,
					Data:      raw,
					Channel:   uint32(channel),
				},
			},
		}
		if err := g.hostNetwork.SendOrdered(sess.hostID, frame); err != nil {
			g.log.Log(CatNetConn, "gateway: ClientInput (%s) forward conn=%d host=%s: %v", kind, connID, sess.hostID, err)
		}
	}
}
