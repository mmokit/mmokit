package universe

import (
	"crypto/tls"
	"fmt"
	"reflect"
	"time"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/internal/mesh"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/metrics"
	pkgnet "github.com/mmokit/mmokit/pkg/net"
	"github.com/mmokit/mmokit/pkg/service"
)

// HostNetwork is one process's MeshData endpoint: a mesh.Transport (the peer
// links, queues and send methods) plus the routing that turns inbound frames
// into VCM, gateway, executor, service-bus and cell-inbox deliveries. In the
// `all` preset the embedded gateway and the local host each have an
// in-memory one (newInprocHostNetwork). A cell-bearing host's also has a self
// link (openSelfLink), which its send methods use for the host's own ID.
type HostNetwork struct {
	mesh.Transport

	hostID string
	log    *logger.Logger
	host   *Host

	// coord is the owning Process, set by SetCoord immediately after
	// construction. routeInboundFrame uses it to dispatch S7 CellTransfer
	// frames through the executor and orchestrator. Nil is tolerated: the
	// three CellTransfer variants log-and-drop in that case.
	coord *Process

	// vcm is set via SetVCM on a host that gateways reach: a remote host,
	// or the `all` preset's local host. Nil on gateways, coordinators and
	// service hosts. routeInboundFrame uses it to dispatch ClientInput /
	// PlayerAssignment / ClientDisconnect.
	vcm *VirtualConnManager

	// gw is set via SetGateway on a gateway's network. Nil on hosts and
	// coordinators. routeInboundFrame uses it to forward ClientFrame bytes
	// to the correct WebSocket connection.
	gw *Gateway

	// inproc marks an in-memory network (newInprocHostNetwork). Its address
	// is meaningful only inside this process, so it is never published
	// (publishedAddr).
	inproc bool

	// self is a cell-bearing host's link to itself (openSelfLink): an
	// in-memory transport on a MemNet of its own, whose only peer is this
	// host, delivering to the same Handler as Transport. Every message one of
	// the host's cells sends another rides it, whether Transport is gRPC (a
	// remote host) or in-memory (the coordinator's own host), so same-host
	// and cross-host cell traffic share one encode, route and deliver path
	// (MOD-2.4). Nil on gateway and service-host networks, which own no
	// cells. Its address is reachable from nowhere else and never published.
	self mesh.Transport
}

// NewHostNetwork binds a MeshData gRPC listener (mesh.ListenGRPC) and starts
// serving it. Addr() returns the bound address (useful when grpcAddr was
// ":0"). gracePeriod bounds Close's GracefulStop wait before hard-stopping;
// zero falls back to 5s.
//
// tlsCfg and secret are parameters rather than reads off host.coord because
// this constructor serves before returning and tests build hosts with no
// Process. A nil tlsCfg is a programming error, not a plaintext opt-out. An
// empty secret disables enforcement (CE-006 criterion 7: warn and continue).
//
// The transport serves before n.Transport is assigned, as SetVCM, SetCoord and
// SetGateway assign after return: no peer can reach the listener before its
// address is published, which happens after this returns.
func NewHostNetwork(host *Host, grpcAddr string, log *logger.Logger, gracePeriod time.Duration, tlsCfg *tls.Config, secret string) (*HostNetwork, error) {
	n := &HostNetwork{hostID: host.ID, log: log, host: host}
	t, err := mesh.ListenGRPC(mesh.GRPCConfig{
		ID:          host.ID,
		Addr:        grpcAddr,
		TLS:         tlsCfg,
		Secret:      secret,
		GracePeriod: gracePeriod,
		Handler:     n.handleInbound,
		Logf:        n.logMesh,
	})
	if err != nil {
		return nil, err
	}
	n.Transport = t
	return n, nil
}

// newInprocHostNetwork attaches host to the process's in-memory mesh network.
// MemNet reaches only this process, so its peers are this process's other
// roles: in the `all` preset the embedded gateway and the local host link to
// each other (Gateway.linkInprocHost, MOD-2.5a). Remote processes keep using
// gRPC, and never learn this address.
func newInprocHostNetwork(host *Host, memNet *mesh.MemNet, log *logger.Logger) (*HostNetwork, error) {
	n := &HostNetwork{hostID: host.ID, log: log, host: host, inproc: true}
	t, err := memNet.Listen(mesh.MemConfig{ID: host.ID, Handler: n.handleInbound, Logf: n.logMesh})
	if err != nil {
		return nil, err
	}
	n.Transport = t
	return n, nil
}

// openSelfLink gives a cell-bearing host its link to itself (HostNetwork.self).
// The link's MemNet is private to this network, so nothing else can dial it,
// and Transport's peer table never sees it: a PeerList that drops or replaces
// peers (meshControlClient.applyPeerList) cannot take it away.
func (n *HostNetwork) openSelfLink() error {
	t, err := mesh.NewMemNet().Listen(mesh.MemConfig{ID: n.hostID, Handler: n.handleInbound, Logf: n.logMesh})
	if err != nil {
		return err
	}
	if err := t.Connect(n.hostID, t.Addr(), mesh.PeerNode); err != nil {
		_ = t.Close()
		return err
	}
	n.self = t
	n.log.Log(CatMeshCell, "host %s: its cells message each other over an in-memory self link (%s, never published)", n.hostID, t.Addr())
	return nil
}

// link is the transport that reaches peerID: the self link for this host's
// own ID when it has one, Transport for every other peer.
func (n *HostNetwork) link(peerID string) mesh.Transport {
	if peerID == n.hostID && n.self != nil {
		return n.self
	}
	return n.Transport
}

// SendLossy queues frame for peerID over the link that reaches it (link)
// without blocking, and reports whether it was queued.
func (n *HostNetwork) SendLossy(peerID string, frame *meshpb.MeshFrame) bool {
	return n.link(peerID).SendLossy(peerID, frame)
}

// SendOrdered queues frame for peerID over the link that reaches it (link),
// waiting up to the transport's send deadline for room.
func (n *HostNetwork) SendOrdered(peerID string, frame *meshpb.MeshFrame) error {
	return n.link(peerID).SendOrdered(peerID, frame)
}

// SendReliable queues frame for peerID over the link that reaches it (link)
// and waits until it is written.
func (n *HostNetwork) SendReliable(peerID string, frame *meshpb.MeshFrame) error {
	return n.link(peerID).SendReliable(peerID, frame)
}

// Close closes the self link, if any, then Transport.
func (n *HostNetwork) Close() error {
	if n.self != nil {
		_ = n.self.Close()
	}
	return n.Transport.Close()
}

// publishedAddr is the address remote processes may dial to reach this
// network, as the host registry and PeerList carry it: Addr for gRPC, and
// empty for the in-memory network, which nothing outside this process can
// reach.
func (n *HostNetwork) publishedAddr() string {
	if n.inproc {
		return ""
	}
	return n.Addr()
}

// logMesh is the transport's log sink: mesh link events log under mesh:msg.
func (n *HostNetwork) logMesh(format string, args ...any) {
	n.log.Log(CatMeshMsg, format, args...)
}

// handleInbound is the transport Handler: every inbound frame, from either
// end of a link, is routed here with the identity its link presented.
func (n *HostNetwork) handleInbound(senderID string, frame *meshpb.MeshFrame) {
	if err := n.routeInboundFrame(senderID, frame); err != nil {
		n.log.Log(CatMeshMsg, "[%s] mesh route from %s: %v", n.hostID, senderID, err)
	}
}

// HostID returns the owning host's ID.
func (n *HostNetwork) HostID() string { return n.hostID }

// VCM returns the VirtualConnManager associated with this HostNetwork, or
// nil if none has been set (a gateway's, coordinator's or service host's
// network).
func (n *HostNetwork) VCM() *VirtualConnManager { return n.vcm }

// SetVCM associates a VirtualConnManager with this HostNetwork. Called by
// Build for a host gateways reach, after construction, so routeInboundFrame
// can dispatch ClientInput / PlayerAssignment / ClientDisconnect to the VCM.
func (n *HostNetwork) SetVCM(vcm *VirtualConnManager) {
	n.vcm = vcm
}

// SetCoord associates a Process with this HostNetwork. Called by Build()
// for every Host that gets a HostNetwork. Used by routeInboundFrame to
// dispatch S7 CellTransfer frames through the executor + orchestrator.
func (n *HostNetwork) SetCoord(coord *Process) {
	n.coord = coord
}

// SetGateway associates a Gateway with this HostNetwork. Called by Build for
// every gateway so routeInboundFrame can forward inbound ClientFrame bytes to
// the correct WebSocket connection via gw.connMgr.Send.
func (n *HostNetwork) SetGateway(gw *Gateway) {
	n.gw = gw
}

// routeInboundFrame inspects a MeshFrame and dispatches it:
//
//   - ClientInput  → VCM.InjectInput (gateway→node I/O path)
//   - ClientFrame  → protocol error on a node (log and drop)
//   - ClientDisconnect → VCM.DropSession stub (T8 wires cell notification)
//   - PlayerAssignment with non-empty gateway_id → VCM.RegisterSession +
//     conn_id rewrite, then fall through to the cell inbox path
//   - all other variants → decodeMeshFrame + cell inbox delivery
//     (Cell.deliverFromMesh: a full inbox backlogs the message, except a
//     border frame, which is dropped)
//
// Dropped frames are logged.
//
// The recover is PER FRAME. Its caller, the transport's per-link receive
// goroutine (through handleInbound), has no barrier of its own, so a
// panic here (a malformed peer payload reaching decodeMeshFrame, a receipt
// marker with an unexpected shape) would take the process down rather than the
// frame. Recovering per frame keeps the receive loop draining, which matters:
// unwinding the loop would silently stop all mesh traffic from that peer.
//
// Recovering does NOT make the frame safe — it makes it survivable. The
// checked decoder is what makes it safe; this is the barrier that stops one
// bad frame from being remotely fatal in the meantime.
// bindFrameIdentity reports whether a payload-carried process ID on an inbound
// MeshData frame may be acted on, given the identity its stream presented.
//
// Deliberately NOT applied uniformly across arms — see routeInboundFrame. A
// blanket "payload identity == sender" rule would drop 100% of replication
// traffic, because ClientFrame.GatewayId names the RECEIVING gateway and every
// producer of it is a host.
//
// An empty want means the stream presented no identity, which is treated as
// unattributable rather than as a wildcard: the frame is dropped.
func (n *HostNetwork) bindFrameIdentity(want, claimed, what string) bool {
	if want != "" && claimed == want {
		return true
	}
	n.log.Log(CatMeshMsg,
		"[%s] dropping %s: payload identity %q does not match the authenticated stream %q",
		n.hostID, what, claimed, want)
	metrics.Ingress().RecordRejected(metrics.SurfaceMesh, metrics.ReasonIdentityMismatch)
	return false
}

func (n *HostNetwork) routeInboundFrame(senderID string, frame *meshpb.MeshFrame) (err error) {
	defer func() {
		if r := recover(); r != nil {
			metrics.Ingress().RecordRejected(metrics.SurfaceMesh, metrics.ReasonPanicRecovered)
			n.log.Log(CatMeshMsg, "[%s] routeInboundFrame panic dest=%s: %v",
				n.hostID, frame.GetDestCellId(), r)
			err = nil
		}
	}()

	// ── ReplicationReceipt: gateway answering a tracked ClientFrame ───────
	// The receipt names the host it is FOR, which must be this one. Note it
	// is not bound to senderID: the gateway is answering on behalf of a frame
	// this host sent, so the sender is the gateway and the named host is us.
	if rr := frame.GetReplicationReceipt(); rr != nil {
		if n.vcm == nil {
			n.log.Log(CatMeshMsg, "[%s] ReplicationReceipt received but no VCM configured, dropping", n.hostID)
			return nil
		}
		if rr.GetSourceHostId() != n.hostID {
			n.log.Log(CatMeshMsg, "[%s] replication receipt targeted host=%s gw=%s conn=%d, dropping",
				n.hostID, rr.GetSourceHostId(), rr.GetGatewayId(), rr.GetConnId())
			return nil
		}
		result, ok := receiptResult(rr)
		if !ok {
			n.log.Log(CatMeshMsg, "[%s] malformed replication receipt gw=%s conn=%d, dropping",
				n.hostID, rr.GetGatewayId(), rr.GetConnId())
			metrics.Ingress().RecordRejected(metrics.SurfaceMesh, metrics.ReasonIdentityMismatch)
			return nil
		}
		key := SessionKey{GatewayID: rr.GetGatewayId(), ConnID: rr.GetConnId()}
		localID, known := n.vcm.LookupByKey(key)
		if !known {
			n.log.Log(CatMeshMsg, "[%s] replication receipt for unknown session gw=%s conn=%d, dropping",
				n.hostID, rr.GetGatewayId(), rr.GetConnId())
			return nil
		}
		if !n.vcm.recordReplicationReceipt(localID, rr.GetEpoch(), rr.GetReceiptToken(), result) {
			n.log.Log(CatMeshMsg, "[%s] stale or unknown replication receipt gw=%s conn=%d epoch=%d token=%d, dropping",
				n.hostID, rr.GetGatewayId(), rr.GetConnId(), rr.GetEpoch(), rr.GetReceiptToken())
		}
		return nil
	}

	// ── ClientInput: gateway forwarding client bytes to node ──────────────
	if ci := frame.GetClientInput(); ci != nil {
		if n.vcm == nil {
			n.log.Log(CatMeshMsg, "[%s] ClientInput received but no VCM configured, dropping", n.hostID)
			return nil
		}
		// Both producers of an ordinary ClientInput stamp their own gateway id
		// (gateway.go forwardOpFrame / forwardChannel), so this is bindable —
		// and it is the client-input INJECTION primitive, so it must be.
		if !n.bindFrameIdentity(senderID, ci.GatewayId, "ClientInput") {
			return nil
		}
		key := SessionKey{GatewayID: ci.GatewayId, ConnID: ci.ConnId}
		localID, ok := n.vcm.LookupByKey(key)
		if !ok {
			n.log.Log(CatMeshMsg, "[%s] ClientInput for unknown session gw=%s conn=%d, dropping", n.hostID, ci.GatewayId, ci.ConnId)
			return nil
		}
		if ci.Epoch == 0 {
			n.log.Log(CatMeshMsg, "[%s] ClientInput with zero epoch gw=%s conn=%d, dropping", n.hostID, ci.GatewayId, ci.ConnId)
			metrics.Ingress().RecordRejected(metrics.SurfaceMesh, metrics.ReasonIdentityMismatch)
			return nil
		}
		n.vcm.InjectChannelInputWithEpoch(localID, ci.Data, ci.Epoch, byte(ci.Channel))
		return nil
	}

	// ── ClientFrame: node→gateway direction ─────────────────────────────
	// Receiving this on a gateway process: route to the WebSocket connection.
	// Receiving this on a node: protocol error (log and drop).
	if cf := frame.GetClientFrame(); cf != nil {
		if n.gw != nil {
			// A tracked frame is one that asks for a receipt: both fields are
			// typed now rather than packed into DestCellId.
			sourceHostID := cf.GetSourceHostId()
			receiptToken := cf.GetReceiptToken()
			tracked := receiptToken != 0
			if tracked {
				if sourceHostID == "" {
					n.log.Log(CatMeshMsg, "[%s] tracked ClientFrame with no source host for conn=%d, dropping", n.hostID, cf.ConnId)
					return nil
				}
				if _, valid := n.gw.replicationReceiptHost(cf.ConnId, cf.GatewayId, cf.Epoch, sourceHostID); !valid {
					n.log.Log(CatMeshMsg, "[%s] tracked ClientFrame route mismatch source=%s gw=%s conn=%d epoch=%d, dropping", n.hostID, sourceHostID, cf.GatewayId, cf.ConnId, cf.Epoch)
					return nil
				}
			}
			// ClientFrame.GatewayId names the RECEIVING gateway, not the
			// sender: every producer is a host forwarding world state to the
			// gateway that owns the session (virtual_conn_manager copies it
			// straight out of the session key). So this binds against THIS
			// gateway's own id — a sender check here would drop 100% of
			// replication traffic, one frame per player per tick.
			//
			// The tracked path is exempt because replicationReceiptHost
			// already enforces a strictly stronger predicate.
			if !tracked && !n.bindFrameIdentity(n.gw.id, cf.GatewayId, "ClientFrame") {
				return nil
			}
			// Validate authority epoch — drop stale frames from hosts that
			// have lost authority for this session.
			//
			// The untracked path previously had three ways past this check
			// (tracked, Epoch==0 and sess==nil), and reaching connMgr.Send
			// below is an arbitrary write to any client socket. Only the
			// tracked bypass is legitimate.
			if !tracked {
				sess := n.gw.lookupSession(cf.ConnId)
				switch {
				case cf.Epoch == 0:
					n.log.Log(CatMeshMsg, "[%s] ClientFrame with zero epoch for conn=%d, dropping", n.hostID, cf.ConnId)
					metrics.Ingress().RecordRejected(metrics.SurfaceMesh, metrics.ReasonIdentityMismatch)
					return nil
				case sess == nil:
					n.log.Log(CatMeshMsg, "[%s] ClientFrame for unknown session conn=%d, dropping", n.hostID, cf.ConnId)
					return nil
				case cf.Epoch < sess.epoch:
					n.log.Log(CatMeshMsg, "[%s] ClientFrame stale epoch %d < %d for conn=%d, dropping", n.hostID, cf.Epoch, sess.epoch, cf.ConnId)
					return nil
				}
			}
			result := n.gw.connMgr.Send(cf.ConnId, cf.Data)
			if !result.Queued() {
				n.log.Log(CatMeshMsg,
					"[%s] ClientFrame delivery rejected conn=%d disposition=%d err=%v",
					n.hostID, cf.ConnId, result.Disposition, result.Err)
				// Once an ordered world frame is rejected, later deltas on the
				// same client stream may depend on a baseline the client never
				// received. Closing a pressured or already-closed route forces the
				// normal reconnect path to establish a fresh replication stream.
				if result.Disposition == pkgnet.SendBackpressure || result.Disposition == pkgnet.SendClosed {
					n.gw.connMgr.Remove(cf.ConnId)
				}
			}
			if tracked && result.Queued() {
				// Emit a receipt for every SUCCESSFUL enqueue, not only for
				// reliable-ordered ones. The payload carries the class actually
				// achieved (see encodeReplicationReceiptResult), so this is how
				// a host behind a gateway learns its client is on a datagram
				// transport — without any meshpb change. Restricting it to
				// reliable-ordered meant a UDP client behind a separate gateway
				// process got NO receipt at all, so the host's pending attempt
				// timed out every PendingReceiptTimeoutTicks: a full snapshot
				// every third tick with two dead ticks between.
				//
				// The non-queued branch above (which removes the connection on
				// backpressure or close) still returns no receipt; the host's
				// receipt timeout covers that.
				//
				// Re-read the route after final transport admission. A handoff may
				// have switched authority while the frame was being enqueued; in
				// that case the old epoch intentionally receives no acknowledgement.
				hostID, current := n.gw.replicationReceiptHost(cf.ConnId, cf.GatewayId, cf.Epoch, sourceHostID)
				if !current {
					n.log.Log(CatMeshMsg, "[%s] tracked ClientFrame route changed before receipt conn=%d epoch=%d, dropping receipt", n.hostID, cf.ConnId, cf.Epoch)
					return nil
				}
				receipt := newReplicationReceiptFrame(sourceHostID, cf.GatewayId, cf.ConnId, cf.Epoch, receiptToken, result)
				if err := n.SendOrdered(hostID, receipt); err != nil {
					n.log.Log(CatMeshMsg, "[%s] replication receipt enqueue to host=%s conn=%d token=%d: %v", n.hostID, hostID, cf.ConnId, receiptToken, err)
				}
			}
			return nil
		}
		n.log.Log(CatMeshMsg, "[PROTO ERROR] [%s] unexpected ClientFrame received on node (protocol error), dropping", n.hostID)
		return nil
	}

	// ── ClientDisconnect: graceful disconnect notification from gateway ────
	// Drop VCM session and route MsgPlayerDisconnected to the owning cell
	// through Cell.deliverFromMesh, so a full inbox backlogs it rather than
	// losing it: a lost disconnect leaves the player Active, and the next
	// login is refused as a duplicate.
	if cd := frame.GetClientDisconnect(); cd != nil {
		if !n.bindFrameIdentity(senderID, cd.GatewayId, "ClientDisconnect") {
			return nil
		}
		if n.vcm != nil {
			key := SessionKey{GatewayID: cd.GatewayId, ConnID: cd.ConnId}
			localID, cellID, ok := n.vcm.DropSession(key)
			if ok {
				n.log.Log(CatMeshMsg, "[%s] ClientDisconnect gw=%s conn=%d → localID=%d cell=%s", n.hostID, cd.GatewayId, cd.ConnId, localID, cellID)
				if cellID != "" {
					cell := n.host.CellByID(cellID)
					if cell != nil {
						msg := CellMessage{
							Type:       MsgPlayerDisconnected,
							Disconnect: &DisconnectPayload{ConnID: localID, Reason: cd.Reason},
						}
						if why := cell.deliverFromMesh(msg); why != "" {
							n.log.Log(CatMeshMsg, "[%s] %s for %s, dropping MsgPlayerDisconnected conn=%d", n.hostID, why, cellID, localID)
						}
					} else {
						n.log.Log(CatMeshMsg, "[%s] ClientDisconnect: no cell %s for conn=%d", n.hostID, cellID, localID)
					}
				}
			} else {
				n.log.Log(CatMeshMsg, "[%s] ClientDisconnect for unknown session gw=%s conn=%d", n.hostID, cd.GatewayId, cd.ConnId)
			}
		}
		return nil
	}

	// ── CellTransfer: inbound entity payload to this target host ─────────
	if ct := frame.GetCellTransfer(); ct != nil {
		if n.coord == nil {
			n.log.Log(CatMeshMsg, "[%s] CellTransfer received but no coord ref, dropping req=%d", n.hostID, ct.RequestId)
			return nil
		}
		exec := n.coord.localHostExecutor(n.hostID)
		if exec == nil {
			n.log.Log(CatMeshMsg, "[%s] CellTransfer received but no executor, dropping req=%d", n.hostID, ct.RequestId)
			return nil
		}
		// Receive may block on the target cell's game loop — run it on a
		// goroutine so the peer's receiver loop keeps draining.
		go func() {
			if err := exec.Receive(ct); err != nil {
				n.log.Log(CatMeshMsg, "[%s] CellTransfer req=%d receive error: %v", n.hostID, ct.RequestId, err)
			}
		}()
		return nil
	}

	// ── CellTransferReady: target host → coordinator ack on the coord process ──
	// This path fires when a target host SendReliable-s Ready back over the
	// MeshData stream (e.g. in the in-process 2-host integration tests). In
	// production the Ready travels via MeshControl (HostMessage_CellTransferReady).
	if ctr := frame.GetCellTransferReady(); ctr != nil {
		if !n.bindFrameIdentity(senderID, ctr.HostId, "CellTransferReady") {
			return nil
		}
		if n.coord != nil && n.coord.orchestrator != nil {
			n.coord.orchestrator.OnReady(ctr.RequestId, MeshCellID(ctr.DestCellId), senderID, ctr.Ok, ctr.Error, ctr.AdoptedUsers)
		}
		return nil
	}

	// ── PlayerAssignment with gateway_id: register VCM session, rewrite connID ─
	if pa := frame.GetPlayerAssignment(); pa != nil && pa.GatewayId != "" {
		if !n.bindFrameIdentity(senderID, pa.GatewayId, "PlayerAssignment") {
			return nil
		}
		if n.vcm != nil {
			key := SessionKey{GatewayID: pa.GatewayId, ConnID: pa.ConnId}
			epoch := pa.Epoch
			if epoch == 0 {
				epoch = 1
			}
			localID := n.vcm.RegisterSession(key, pa.Username, epoch, MeshCellID(pa.ToCellId))
			// Construct a new PlayerAssignment rather than mutating the gRPC-owned
			// inbound proto. The gRPC runtime may retain the original buffer; logging
			// or retry paths would see corrupted values if we mutated in place.
			// Copy all fields explicitly — proto structs embed sync.Mutex so struct
			// assignment is unsafe.
			rewritten := &meshpb.PlayerAssignment{
				ConnId:           localID,
				GatewayId:        "", // cleared so downstream cell sees a plain assignment
				UserId:           pa.UserId,
				Username:         pa.Username,
				SessionToken:     pa.SessionToken,
				IsReconnect:      pa.IsReconnect,
				Epoch:            epoch,
				StreamGeneration: pa.StreamGeneration,
				FromCellId:       pa.FromCellId,
				ToCellId:         pa.ToCellId,
				SpawnLocation:    pa.SpawnLocation,
			}
			frame.Msg = &meshpb.MeshFrame_PlayerAssignment{PlayerAssignment: rewritten}
			n.log.Log(CatMeshMsg, "[%s] PlayerAssignment gw=%s → localID=%d for %s", n.hostID, key.GatewayID, localID, pa.Username)
		}
		// Fall through to decodeMeshFrame below with the rewritten connID.
	}

	// ── ServiceEvent: typed event from a remote process's Bus.Publish ────
	if se := frame.GetServiceEvent(); se != nil {
		if !n.bindFrameIdentity(senderID, se.GetSourceProcessId(), "ServiceEvent") {
			return nil
		}
		n.deliverServiceEvent(se)
		return nil
	}

	// ── All other variants: decode + deliver to destination cell ──────────
	msg, err := decodeMeshFrame(frame)
	if err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	destCellID := frame.DestCellId
	if destCellID == "" {
		return fmt.Errorf("missing dest_cell_id")
	}
	cell := n.host.CellByID(MeshCellID(destCellID))
	if cell == nil {
		return fmt.Errorf("no cell %q on host %s", destCellID, n.hostID)
	}
	if why := cell.deliverFromMesh(msg); why != "" {
		n.log.Log(CatMeshMsg, "[%s] %s for %s, dropping %v", n.hostID, why, destCellID, msg.Type)
	}
	return nil
}

// deliverServiceEvent decodes a wire ServiceEvent into a Go value via the
// service event-type registry and re-enters the local Bus dispatch path.
// Self-echo (sourceProcessID == this process's ID) is dropped defensively.
//
// A corrupt payload is now reported by the decoder rather than panicking, and
// is dropped below. The recover is kept anyway: it runs on the MeshData
// recv-loop goroutine, which has no barrier of its own, and it still covers
// service.LookupEventType and the reflect calls around the Bus hand-off.
// Local-bus handler panics are already recovered inside service.publishAny.
func (n *HostNetwork) deliverServiceEvent(se *meshpb.ServiceEvent) {
	defer func() {
		if r := recover(); r != nil {
			metrics.Ingress().RecordRejected(metrics.SurfaceMesh, metrics.ReasonPanicRecovered)
			n.log.Log(CatServicesBus, "[%s] deliverServiceEvent panic: type=%s from=%s: %v",
				n.hostID, se.GetTypeName(), se.GetSourceProcessId(), r)
		}
	}()
	if n.coord == nil || n.coord.bus == nil {
		return
	}
	if se.GetSourceProcessId() == n.coord.processID() {
		return
	}
	typ, ok := service.LookupEventType(se.GetTypeName())
	if !ok {
		// Type not registered locally — coord routed to us erroneously
		// (we never subscribed) OR a binary skew between publisher and
		// subscriber. Drop with a log.
		n.log.Log(CatServicesBus, "[%s] ServiceEvent unknown type %q from %s, dropping",
			n.hostID, se.GetTypeName(), se.GetSourceProcessId())
		return
	}
	instance := reflect.New(typ).Interface()
	if err := ReflectUnmarshal(se.GetPayload(), instance); err != nil {
		// MeshData is unauthenticated until CE-006, so this payload is
		// attacker-shaped input. Publishing a partial decode would put a
		// half-zeroed event on the local Bus, where subscribers cannot tell it
		// from a real one — drop it instead.
		n.log.Log(CatServicesBus, "[%s] ServiceEvent %q from %s failed to decode, dropping: %v",
			n.hostID, se.GetTypeName(), se.GetSourceProcessId(), err)
		return
	}
	// Dereference: instance is *T, we want T to enter the Bus.
	val := reflect.ValueOf(instance).Elem().Interface()
	service.PublishAny(n.coord.bus, typ, val)
}
