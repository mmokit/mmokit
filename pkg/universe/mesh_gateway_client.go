// Package universe — mesh_gateway_client.go
//
// meshGatewayClient is the gateway-side long-lived connection to the
// coordinator's MeshControl service. It mirrors meshControlClient but
// sends RegisterGateway as the first message instead of RegisterHost.
//
// Lifecycle:
//  1. Start(ctx) spawns runConnectLoop and returns immediately.
//  2. runConnectLoop dials the coordinator with exponential backoff.
//     On each successful connection it opens a Control bidi stream,
//     sends RegisterGateway with the gateway's WS + gRPC addresses,
//     and runs the recv + heartbeat goroutines.
//  3. Shutdown cancels the root context; the connect loop exits after
//     the current attempt finishes.
//
// dispatch handles:
//   - RegisterAck  — logs success/failure
//   - PeerList     — calls gw.topology.applyPeerList + opens MeshData streams to nodes
//   - UpstreamSwitch — calls gw.OnUpstreamSwitch to flip session upstream
//
// One instance per gateway; stored on Gateway.controlClient. A standalone
// gateway dials the coordinator's TCP address; the gateway of a process that
// also runs the coordinator dials that process's in-memory MeshControl
// listener (MOD-2.5b), so both run this same client.

package universe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/internal/mesh"
)

// meshGatewayClient connects a gateway to the coordinator via the MeshControl
// service. It mirrors meshControlClient but sends RegisterGateway as the first
// message.
type meshGatewayClient struct {
	gw        *Gateway
	coordAddr string
	// dialOpts are appended to the mesh TLS and size options at every dial:
	// the in-process gateway's bufconn dialer, or nothing over TCP.
	dialOpts []grpc.DialOption
	// topology is the gateway's hostView, which every PeerList replaces.
	topology *peerListHostView

	// firstPeerList is closed once the first PeerList has been applied:
	// from then on the gateway can route a login. connectInprocGateway
	// waits on it.
	firstPeerList     chan struct{}
	firstPeerListOnce sync.Once

	rootCtx    context.Context
	rootCancel context.CancelFunc

	// connMu guards the per-connection state (conn, stream, streamCancel).
	connMu       sync.Mutex
	conn         *grpc.ClientConn
	stream       meshpb.MeshControl_ControlClient
	streamCancel context.CancelFunc

	sendMu sync.Mutex // grpc-go ClientStream is not safe for concurrent Send

	// streamReady is closed (idempotently via streamReadyOnce) on FIRST
	// successful stream open. send() waits up to streamReadyTimeout on
	// this gate when called before the dial loop has connected — closes
	// the subscribe-flush-during-dial race for standalone gateways that
	// run --mode=gateway,service. Mirrors the same gate on
	// meshControlClient. See mesh_control_client.go for design rationale.
	streamReady     chan struct{}
	streamReadyOnce sync.Once

	epochMu      sync.RWMutex
	highestEpoch uint64

	// done is closed when runConnectLoop exits.
	done chan struct{}
}

// newMeshGatewayClient constructs the client without dialing. Start kicks
// off the reconnect loop.
func newMeshGatewayClient(gw *Gateway, coordAddr string, topology *peerListHostView, dialOpts ...grpc.DialOption) *meshGatewayClient {
	return &meshGatewayClient{
		gw:            gw,
		topology:      topology,
		coordAddr:     coordAddr,
		dialOpts:      dialOpts,
		firstPeerList: make(chan struct{}),
		done:          make(chan struct{}),
		streamReady:   make(chan struct{}),
	}
}

// Start spawns the reconnect loop and returns immediately.
func (c *meshGatewayClient) Start(ctx context.Context) error {
	c.rootCtx, c.rootCancel = context.WithCancel(ctx)
	go c.runConnectLoop()
	return nil
}

// runConnectLoop is the outer reconnect loop. Exits when rootCtx is cancelled.
func (c *meshGatewayClient) runConnectLoop() {
	defer close(c.done)

	backoff := connectBackoffMin
	firstAttempt := true

	for {
		if c.rootCtx.Err() != nil {
			return
		}

		if firstAttempt {
			c.gw.log.Log(CatMeshCell, "gateway: dialing coordinator %s", c.coordAddr)
			firstAttempt = false
		}

		err := c.runConnection()
		if c.rootCtx.Err() != nil {
			return
		}

		if err != nil {
			sleep := jitter(backoff)
			c.gw.log.Log(CatMeshCell, "gateway: control connection failed (%v), retrying in %s", err, sleep.Round(time.Millisecond))
			if !sleepCtx(c.rootCtx, sleep) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		// Clean EOF — coordinator restarted; retry quickly.
		c.gw.log.Log(CatMeshCell, "gateway: control stream ended cleanly, reconnecting")
		backoff = connectBackoffMin
		if !sleepCtx(c.rootCtx, connectBackoffMin) {
			return
		}
	}
}

// gatewayClusterSecret reads the join secret off the owning Process. The nil
// guard mirrors reannounceServices: a Gateway built by a test fixture may have
// no Process, and an empty secret is the unauthenticated posture rather than
// an error.
func (c *meshGatewayClient) gatewayClusterSecret() string {
	if c.gw == nil || c.gw.process == nil {
		return ""
	}
	return c.gw.process.cfg.ClusterSecret
}

// runConnection attempts one full connection lifetime. Returns nil on clean
// EOF; returns an error on dial failure, stream open failure, or recv error.
func (c *meshGatewayClient) runConnection() error {
	opts := append([]grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(mesh.ClientTLSConfig())),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                60 * time.Second,
			Timeout:             20 * time.Second,
			PermitWithoutStream: true,
		}),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(mesh.MaxMsgBytes),
			grpc.MaxCallRecvMsgSize(mesh.MaxMsgBytes),
		),
	}, c.dialOpts...)
	conn, err := grpc.NewClient(c.coordAddr, opts...)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}

	streamCtx, streamCancel := context.WithCancel(c.rootCtx)
	client := meshpb.NewMeshControlClient(conn)
	stream, err := client.Control(mesh.OutgoingMD(streamCtx, c.gatewayClusterSecret(), c.gw.id))
	if err != nil {
		streamCancel()
		_ = conn.Close()
		return fmt.Errorf("open stream: %w", err)
	}

	c.connMu.Lock()
	c.conn = conn
	c.stream = stream
	c.streamCancel = streamCancel
	c.connMu.Unlock()

	// First-open signal: unblock any sender waiting on a not-yet-ready
	// stream. Idempotent across reconnects via Once.
	c.streamReadyOnce.Do(func() { close(c.streamReady) })

	defer func() {
		c.connMu.Lock()
		c.conn = nil
		c.stream = nil
		c.streamCancel = nil
		c.connMu.Unlock()
		streamCancel()
		_ = conn.Close()
	}()

	// Determine WS + gRPC addresses to advertise. An in-memory network
	// publishes none: nothing outside this process can dial it.
	wsAddr := c.gw.wsAddr
	grpcAddr := ""
	if c.gw.hostNetwork != nil {
		grpcAddr = c.gw.hostNetwork.publishedAddr()
	}

	reg := &meshpb.HostMessage{
		Msg: &meshpb.HostMessage_RegisterGateway{
			RegisterGateway: &meshpb.RegisterGateway{
				GatewayId: c.gw.id,
				WsAddr:    wsAddr,
				GrpcAddr:  grpcAddr,
				// A gateway that disagrees with the coordinator is admitting
				// clients against a contract the cluster does not serve.
				SchemaFingerprint: c.gw.process.SchemaFingerprint(),
			},
		},
	}
	if err := c.send(reg); err != nil {
		return fmt.Errorf("send RegisterGateway: %w", err)
	}
	c.gw.log.Log(CatMeshCell, "gateway: registered as %q to coordinator %s (ws=%s grpc=%s)", c.gw.id, c.coordAddr, wsAddr, grpcAddr)

	c.reannounceSessions()
	c.reannounceServices()

	go c.runHeartbeatLoop(streamCtx)
	return c.runRecvLoop()
}

// reannounceServices replays service registrations and bus subscriptions for
// a gateway,service process, mirroring meshControlClient.reannounceServices.
func (c *meshGatewayClient) reannounceServices() {
	if c.gw == nil || c.gw.process == nil {
		return
	}
	proc := c.gw.process
	if err := proc.announceServices(); err != nil {
		c.gw.log.Log(CatServicesBus, "gateway: service re-announce failed: %v", err)
	}
	if proc.bus != nil {
		proc.sendServiceEventSubscribe(proc.bus.SubscribedTypeNames())
	}
}

// reannounceSessions replays a SessionAnnounce for every live local session
// after (re)registering with the coordinator, mirroring what
// meshControlClient.reannounceOwnedCells does for cells.
//
// Without it, a gateway<->coord blip leaves coord.sessionRoutes without
// entries for sessions whose WebSocket connections are still very much alive
// on this gateway, and client input routes nowhere after the next migrate.
// Announcing is idempotent — sessionRoutes.Set overwrites by key — so the
// first-connection replay of a still-empty session map is a no-op.
func (c *meshGatewayClient) reannounceSessions() {
	if c.gw == nil {
		return
	}
	sessions := c.gw.snapshotSessions()
	if len(sessions) == 0 {
		return
	}
	for _, sess := range sessions {
		c.gw.announceSession(sess)
	}
	c.gw.log.Log(CatMeshCell, "gateway: re-announced %d session(s) to coordinator %s", len(sessions), c.coordAddr)
}

// runHeartbeatLoop sends a Heartbeat every heartbeatInterval until ctx is cancelled.
func (c *meshGatewayClient) runHeartbeatLoop(ctx context.Context) {
	tick := time.NewTicker(heartbeatInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			hb := &meshpb.HostMessage{
				Msg: &meshpb.HostMessage_Heartbeat{
					Heartbeat: &meshpb.Heartbeat{
						HostId: c.gw.id,
					},
				},
			}
			if err := c.send(hb); err != nil {
				return
			}
		}
	}
}

// send pushes a HostMessage onto the current control stream using the
// per-connection send mutex.
//
// First-open slow path: blocks up to streamReadyTimeout if the stream
// is nil and the dial loop has not yet completed its first connect.
// See meshControlClient.send for design rationale.
func (c *meshGatewayClient) send(msg *meshpb.HostMessage) error {
	c.connMu.Lock()
	stream := c.stream
	c.connMu.Unlock()
	if stream == nil {
		select {
		case <-c.streamReady:
		case <-c.rootCtxDone():
			return c.rootCtxErr()
		case <-time.After(streamReadyTimeout):
			return fmt.Errorf("mesh gateway control: stream not ready (timeout after %s)", streamReadyTimeout)
		}
		c.connMu.Lock()
		stream = c.stream
		c.connMu.Unlock()
		if stream == nil {
			return fmt.Errorf("mesh gateway control: stream not ready")
		}
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return stream.Send(msg)
}

// rootCtxDone / rootCtxErr — defensive helpers for the rare case
// send is called before Start has run. Mirror the pair on
// meshControlClient.
func (c *meshGatewayClient) rootCtxDone() <-chan struct{} {
	if c.rootCtx == nil {
		return make(chan struct{})
	}
	return c.rootCtx.Done()
}

func (c *meshGatewayClient) rootCtxErr() error {
	if c.rootCtx == nil {
		return fmt.Errorf("mesh gateway control: not started")
	}
	return c.rootCtx.Err()
}

// Shutdown cancels the reconnect loop and waits for it to exit.
func (c *meshGatewayClient) Shutdown() {
	if c.rootCancel != nil {
		c.rootCancel()
	}
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		c.gw.log.Log(CatMeshCell, "gateway: control client shutdown timed out")
	}
}

// runRecvLoop reads CoordMessages from the current stream and dispatches them.
// Returns nil on clean EOF; returns an error on any other Recv failure.
func (c *meshGatewayClient) runRecvLoop() error {
	c.connMu.Lock()
	stream := c.stream
	c.connMu.Unlock()
	if stream == nil {
		return fmt.Errorf("recv: no active stream")
	}

	for {
		msg, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				c.gw.log.Log(CatMeshCell, "gateway: control stream closed (EOF)")
				return nil
			}
			if c.rootCtx.Err() != nil {
				return nil
			}
			return fmt.Errorf("recv: %w", err)
		}

		// Epoch enforcement.
		if msg.CoordEpoch > 0 {
			c.epochMu.Lock()
			if msg.CoordEpoch < c.highestEpoch {
				prev := c.highestEpoch
				c.epochMu.Unlock()
				c.gw.log.Log(CatMeshCell, "gateway: dropping stale CoordMessage epoch=%d (highest=%d)", msg.CoordEpoch, prev)
				continue
			}
			if msg.CoordEpoch > c.highestEpoch {
				c.highestEpoch = msg.CoordEpoch
			}
			c.epochMu.Unlock()
		}

		c.dispatch(msg)
	}
}

// dispatch routes a received CoordMessage to the appropriate handler.
func (c *meshGatewayClient) dispatch(msg *meshpb.CoordMessage) {
	switch v := msg.Msg.(type) {
	case *meshpb.CoordMessage_RegisterAck:
		ack := v.RegisterAck
		if ack != nil && ack.Ok {
			c.gw.log.Log(CatMeshCell, "gateway: registered successfully (epoch=%d)", msg.CoordEpoch)
		} else {
			reason := ""
			if ack != nil {
				reason = ack.Reason
			}
			c.gw.log.Log(CatMeshCell, "gateway: registration rejected: %s", reason)
		}

	case *meshpb.CoordMessage_PeerList:
		c.applyPeerList(v.PeerList)

	case *meshpb.CoordMessage_UpstreamSwitch:
		us := v.UpstreamSwitch
		if us != nil {
			c.gw.OnUpstreamSwitch(us.ConnId, us.NewHostId, MeshCellID(us.NewCellId), us.NewEpoch)
		}

	case *meshpb.CoordMessage_SpawnResolved:
		resp := v.SpawnResolved
		if resp != nil && c.gw.spawnOrch != nil {
			c.gw.spawnOrch.OnResponse(resp)
		}

	case *meshpb.CoordMessage_CommandRequest:
		// Coordinator dispatched a cmdsys command to this gateway,service
		// process. Execute against the local Process dispatcher and reply
		// via HostMessage_CommandResponse on this same gateway control
		// stream. Mirrors the host-side handler in mesh_control_client.go.
		req := v.CommandRequest
		if req != nil && c.gw.process != nil && c.gw.process.dispatcher != nil {
			go c.handleInboundCommandRequest(req)
		}

	case *meshpb.CoordMessage_CommandResponse:
		// Response to a CommandRequest this gateway sent earlier. Deliver
		// to the local transport orchestrator so the waiting Invoke
		// unblocks.
		resp := v.CommandResponse
		if resp != nil && c.gw.process != nil && c.gw.process.transport != nil {
			c.gw.process.transport.orch.OnResponse(resp)
		}

	case *meshpb.CoordMessage_CommandCancel:
		// Coordinator wants to cancel an in-flight handler on this gateway.
		cc := v.CommandCancel
		if cc != nil && c.gw.process != nil && c.gw.process.transport != nil {
			c.gw.process.transport.orch.OnCancel(cc.RequestId)
		}

	default:
		c.gw.log.Log(CatMeshMsg, "gateway: received %T (handler not wired)", v)
	}
}

// handleInboundCommandRequest executes a CommandRequest that the
// coordinator dispatched to this gateway,service process and replies
// with a HostMessage_CommandResponse on this gateway's control stream.
// Runs in a goroutine so the recv loop stays live.
func (c *meshGatewayClient) handleInboundCommandRequest(req *meshpb.CommandRequest) {
	ctx, cancel := context.WithDeadline(
		context.Background(),
		clampRemoteDeadline(req.DeadlineUnixNanos),
	)
	defer cancel()

	// Use the gateway ID as the executing host identifier — it matches
	// what was registered in coordServices via ServiceAnnounce (see
	// localServiceHostID) so resp.TargetId stays consistent with the
	// route the coordinator used to reach us.
	hostID := c.gw.id
	resp := executeCommandRequest(ctx, c.gw.process.dispatcher, hostID, peerCoordinator, req)
	msg := &meshpb.HostMessage{
		Msg: &meshpb.HostMessage_CommandResponse{CommandResponse: resp},
	}
	if err := c.send(msg); err != nil {
		c.gw.log.Log(CatMeshMsg, "gateway: CommandResponse send failed: %v", err)
	}
}

// applyPeerList updates the gateway's cached topology from a PeerList broadcast.
// It opens MeshData streams to any new nodes and updates the cell→host map.
func (c *meshGatewayClient) applyPeerList(pl *meshpb.PeerList) {
	if pl == nil {
		return
	}

	// Update cell→host topology snapshot.
	c.topology.applyPeerList(pl.Cells)
	c.firstPeerListOnce.Do(func() { close(c.firstPeerList) })

	// The process's service routing index and bus routing cache. A process
	// that also runs the coordinator already applies each PeerList it
	// builds to both (assignmentEngine.broadcastPeerList), in build order;
	// applying the copy that reaches its own gateway as well could put an
	// older list back over a newer one.
	if proc := c.gw.process; proc != nil && !proc.roles.Has(RoleCoordinator) {
		// Service framework: rebuild the gateway's routing index. A
		// standalone gateway owns the only RoutingIndex that drives its op
		// forwarding, so without this, services aren't reachable.
		proc.applyServicesToRoutingIndex(pl.Services)

		// Apply event-bus routing table from PeerList. Whole-map replace —
		// coord's snapshot is authoritative. The cache is read on every
		// service.Publish to resolve remote subscribers.
		if proc.bus != nil {
			table := make(map[string][]string, len(pl.GetEventRouting()))
			for typeName, procs := range pl.GetEventRouting() {
				table[typeName] = append([]string(nil), procs.GetProcessIds()...)
			}
			proc.bus.SetRoutingCache(table)
		}
	}

	if c.gw.hostNetwork == nil {
		c.gw.log.Log(CatMeshCell, "gateway: PeerList received but no hostNetwork (standalone mode not fully wired)")
		return
	}
	if c.gw.inprocHost != "" {
		// An in-memory network has one peer, the local host linked at
		// Build (linkInprocHost), which publishes no MeshData address and
		// so is never dialled from a PeerList; reconciling would tear the
		// link down. It cannot dial a remote host's gRPC address either, so
		// a remote host that joins an `all` coordinator stays unreachable
		// from this gateway.
		c.gw.log.Log(CatMeshCell, "gateway: applied PeerList (%d cells; in-memory network linked to %s)", len(pl.Cells), c.gw.inprocHost)
		return
	}

	// Open MeshData streams to each node in the peer list.
	// Connect is idempotent: an unchanged address keeps the existing stream.
	wanted := make(map[string]string, len(pl.Hosts))
	for _, hr := range pl.Hosts {
		wanted[hr.HostId] = hr.GrpcAddr
	}

	for hid, addr := range wanted {
		if addr == "" {
			continue
		}
		if err := c.gw.hostNetwork.Connect(hid, addr, mesh.PeerNode); err != nil {
			c.gw.log.Log(CatMeshCell, "gateway: Connect node %s (%s) failed: %v", hid, addr, err)
		} else {
			c.gw.log.Log(CatMeshCell, "gateway: connected to node %s (%s)", hid, addr)
		}
	}

	// Disconnect nodes no longer in the wanted set.
	for _, p := range c.gw.hostNetwork.Peers() {
		if p.Kind != mesh.PeerNode {
			continue
		}
		if _, keep := wanted[p.ID]; !keep {
			c.gw.hostNetwork.Disconnect(p.ID)
			c.gw.log.Log(CatMeshCell, "gateway: disconnected from node %s", p.ID)
		}
	}

	c.gw.log.Log(CatMeshCell, "gateway: applied PeerList (%d nodes, %d cells)", len(wanted), len(pl.Cells))
}
