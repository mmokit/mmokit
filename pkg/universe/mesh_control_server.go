package universe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/pkg/coords"
	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/metrics"
	"github.com/mmokit/mmokit/pkg/service"
)

// bindIdentity reports whether a payload-carried process ID may be acted on,
// given the identity its stream registered with.
//
// The rule is exact match. Every legitimate producer stamps its own ID —
// verified across mesh_control_client.go (RegisterHost, CellReady, Heartbeat),
// mesh_gateway_client.go (RegisterGateway, SessionAnnounce),
// cell_transfer_executor.go (CellTransferReady) and service_runtime.go
// (ServiceAnnounce, whose localServiceHostID resolves to the very ID the
// stream registers under) — so a divergence is either a misrouted producer or
// a peer claiming to be someone else.
//
// On mismatch the caller MUST drop the message. Rewriting the claim to the
// stream's own ID would keep the cluster working while hiding the sender,
// which is the failure mode this exists to prevent. An empty claim is a
// mismatch too: no producer omits the field, and accepting "" would let a
// caller bypass the check by simply not setting it.
//
// Callers must additionally act on the stream-bound ID rather than the claim,
// so a future edit that drops the check cannot silently reintroduce a
// body-trusted identity.
func (s *meshControlServer) bindIdentity(streamID, claimed, what string) bool {
	if claimed == streamID {
		return true
	}
	s.log.Log(CatMeshCell,
		"coordinator: dropping %s from %q claiming id %q — payload identity does not match the authenticated stream",
		what, streamID, claimed)
	metrics.Ingress().RecordRejected(metrics.SurfaceMesh, metrics.ReasonIdentityMismatch)
	return false
}

// gracefulLeaveDrainTimeout bounds how long the coordinator spends migrating
// a leaving host's cells before it gives up and sends CellsDrained anyway.
// The leaving node's Shutdown has a slightly larger timeout so the coord
// wins the race and surfaces a meaningful log before the node moves on.
const gracefulLeaveDrainTimeout = 30 * time.Second

// recvResult holds the result of a single stream.Recv() call.
type recvResult struct {
	msg *meshpb.HostMessage
	err error
}

// meshControlServer implements meshpb.MeshControl. It accepts bidi
// streams from remote nodes and gateway processes, dispatches inbound
// HostMessage variants based on the first message type:
//   - RegisterHost  → handleHostControl (node path, unchanged from S4)
//   - RegisterGateway → handleGatewayControl (new gateway path, T4+)
//
// Host streams are tracked in streams, gateway streams in gatewayStreams.
// One instance per coordinator process.
type meshControlServer struct {
	meshpb.UnimplementedMeshControlServer // forward-compat
	coord                                 *Process
	log                                   *logger.Logger
	registry                              *HostRegistry
	gatewayRegistry                       *GatewayRegistry
	engine                                *assignmentEngine

	// inprocGatewayID is the ID of this process's own gateway, which
	// registers over the in-memory listener (MOD-2.5b); "" without one.
	// Registration admission reserves it: no stream from another process may
	// take it, and the in-memory listener admits no other gateway.
	inprocGatewayID string

	mu             sync.RWMutex
	streams        map[string]*controlStream // hostID -> stream record
	gatewayStreams map[string]*controlStream // gatewayID -> stream record

	// inprocHostIDs are the IDs of this process's own cell-bearing hosts,
	// which register over the in-memory listener (MOD-2.5c), reserved like
	// inprocGatewayID: the in-memory listener admits no other host, and no
	// stream from another process may take one. Guarded by mu.
	inprocHostIDs map[string]struct{}

	// streamSeq stamps each controlStream with a monotonic generation so
	// reconnect races are legible in the log.
	streamSeq atomic.Uint64

	// clusterClockSeq is the monotonic counter for CoordTimeSync
	// broadcasts. Bumped for both the initial-sync on RegisterHost and
	// the periodic broadcast loop in Task C4.
	clusterClockSeq atomic.Uint64
}

// controlStream bundles one bidi control stream with everything scoped to
// that specific stream: its send mutex (grpc-go server streams are not safe
// for concurrent Send), its kill channel, and a generation stamp.
//
// Bundling matters for correctness, not tidiness. Identity used to be a
// payload-supplied hostID/gatewayID spread across three parallel maps, so a
// stale handler's teardown deleted whatever was registered under that ID —
// including a freshly reconnected stream's entry — and then ran MarkDead,
// UnregisterByHost, RemoveProcess, reassignOrphanedCells, and
// sessionRoutes.RemoveByGateway against a live registration. With one record
// per handler invocation, teardown can be gated on pointer identity.
type controlStream struct {
	stream meshpb.MeshControl_ControlServer
	sendMu sync.Mutex
	kill   chan struct{}
	gen    uint64
}

// closeKill closes cs.kill idempotently. Safe to call from any goroutine
// holding s.mu.
func (cs *controlStream) closeKill() {
	select {
	case <-cs.kill:
		// already closed
	default:
		close(cs.kill)
	}
}

// registerHostStream installs a fresh controlStream for hostID, evicting any
// predecessor deterministically (closing its kill channel so the stale
// handler actually returns instead of lingering) rather than only logging.
func (s *meshControlServer) registerHostStream(hostID string, stream meshpb.MeshControl_ControlServer) *controlStream {
	self := &controlStream{stream: stream, kill: make(chan struct{}), gen: s.streamSeq.Add(1)}
	s.mu.Lock()
	old := s.streams[hostID]
	s.streams[hostID] = self
	s.mu.Unlock()
	if old != nil {
		old.closeKill()
		s.log.Log(CatMeshCell, "coordinator: host %s replacing stale control stream (gen %d -> %d)",
			hostID, old.gen, self.gen)
	}
	return self
}

// registerGatewayStream is registerHostStream for the gateway side.
func (s *meshControlServer) registerGatewayStream(gatewayID string, stream meshpb.MeshControl_ControlServer) *controlStream {
	self := &controlStream{stream: stream, kill: make(chan struct{}), gen: s.streamSeq.Add(1)}
	s.mu.Lock()
	old := s.gatewayStreams[gatewayID]
	s.gatewayStreams[gatewayID] = self
	s.mu.Unlock()
	if old != nil {
		old.closeKill()
		s.log.Log(CatMeshCell, "coordinator: gateway %s replacing stale control stream (gen %d -> %d)",
			gatewayID, old.gen, self.gen)
	}
	return self
}

// releaseHostStream removes hostID's registration ONLY when it still points
// at self, and reports whether it did. A false return means this handler was
// already superseded by a reconnect: its caller must skip the whole teardown,
// not just the map delete, because MarkDead / UnregisterByHost /
// RemoveProcess / reassignOrphanedCells would otherwise run against the live
// replacement.
func (s *meshControlServer) releaseHostStream(hostID string, self *controlStream) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streams[hostID] != self {
		return false
	}
	delete(s.streams, hostID)
	return true
}

// releaseGatewayStream is releaseHostStream for the gateway side. Gating
// matters more here: the crash path runs sessionRoutes.RemoveByGateway, which
// against a reconnected gateway wipes the routes of live sessions.
func (s *meshControlServer) releaseGatewayStream(gatewayID string, self *controlStream) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gatewayStreams[gatewayID] != self {
		return false
	}
	delete(s.gatewayStreams, gatewayID)
	return true
}

// Control is the bidi streaming RPC entry point. Dispatches on the first
// message variant: RegisterHost opens a node control stream; RegisterGateway
// opens a gateway control stream. Any other first message is rejected.
func (s *meshControlServer) Control(stream meshpb.MeshControl_ControlServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	switch v := first.Msg.(type) {
	case *meshpb.HostMessage_Register:
		return s.handleHostControl(stream, v.Register)
	case *meshpb.HostMessage_RegisterGateway:
		return s.handleGatewayControl(stream, v.RegisterGateway)
	default:
		return fmt.Errorf("mesh control: first message must be RegisterHost or RegisterGateway, got %T", first.Msg)
	}
}

// handleHostControl manages a node's bidi control stream. This is the
// existing host path extracted from the old Control method; behaviour is
// unchanged.
// admitSchemaFingerprint refuses a peer whose client-visible protocol
// disagrees with the coordinator's.
//
// This closes the gap the /ws gate structurally cannot see. That gate
// validates client<->gateway, but the client's real peer for snapshot bytes is
// the HOST: a freshly-deployed gateway will happily admit a correctly-built
// client and forward it to a host still running last week's code, and the
// client then mis-decodes every WorldDelta with nothing anywhere reporting an
// error.
//
// Zero on either side disables the check — a process with no protocol
// installed has nothing to compare. It is a real equality test rather than
// trust-on-first-use because every process derives its fingerprint from its
// own registry, and that derivation stopped depending on roles in this same
// unit.
//
// This is the one refusal in CE-009 that is deliberately loud on the server
// console: it means a partial redeploy, which is an operator's problem to fix,
// not a client's.
func (s *meshControlServer) admitSchemaFingerprint(kind, id string, peer uint32) error {
	self := s.coord.SchemaFingerprint()
	if self == peer {
		// Subsumes the both-zero case, which is every fixture that builds a
		// Process through universe.New without the facade. Those have no
		// protocol on either side and nothing to compare.
		return nil
	}

	var err error
	switch {
	case peer == 0:
		// Previously admitted, by an escape that read `self == 0 || peer == 0`.
		// This is the shape a lost assembly race produced, so it must refuse
		// rather than wave through a peer whose protocol is unknown.
		err = fmt.Errorf("schema fingerprint missing: coordinator=%s but %s %q presented none — "+
			"it registered before its protocol was assembled, or was built through pkg/universe "+
			"without the mmokit facade",
			FormatSchemaFingerprint(self), kind, id)
	case self == 0:
		// Two causes, and the peer should retry for one of them: this
		// coordinator has not finished Build (protocol assembly is its last
		// step, deliberately — see the call site), or it was built through
		// pkg/universe without the mmokit facade and has no protocol at all.
		err = fmt.Errorf("schema fingerprint missing: %s %q presented %s but this coordinator has none "+
			"yet — it is still starting up, or was built through pkg/universe without the mmokit facade",
			kind, id, FormatSchemaFingerprint(peer))
	default:
		// A real disagreement. The dimension profile is part of this hash, so
		// name our own — the peer's is unrecoverable from a 32-bit digest,
		// and sending an operator to look for a version skew that does not
		// exist is the failure this message exists to avoid.
		err = fmt.Errorf("schema fingerprint mismatch: coordinator=%s (%s profile) %s %q=%s — "+
			"the two processes disagree on the client-visible protocol, and the dimension profile "+
			"is part of that hash. If the peer was built with a different Config.Dimension this is a "+
			"configuration mismatch and redeploying will not fix it; otherwise the peer is running a "+
			"different build. Compare \"dimension\" and \"fingerprint\" in --dump-schema on both processes",
			FormatSchemaFingerprint(self), s.coord.Dimension(), kind, id, FormatSchemaFingerprint(peer))
	}
	// err already names the kind and the id; repeating them here printed both twice.
	s.log.Log(CatMeshCell, "coordinator: %v", err)
	return err
}

func (s *meshControlServer) handleHostControl(stream meshpb.MeshControl_ControlServer, reg *meshpb.RegisterHost) error {
	hostID := reg.HostId
	inproc := inprocControlPeer(stream.Context())

	// Admission runs BEFORE registerHostStream, which unconditionally swaps
	// the map entry and kills the predecessor. Returning the error closes the
	// stream so the client's own backoff retries; silently declining to
	// register would leave it heartbeating into a void for the life of the
	// process.
	if err := s.admitHostRegistration(hostID, inproc); err != nil {
		s.log.Log(CatMeshCell, "coordinator: rejecting RegisterHost for %q: %v", hostID, err)
		return err
	}

	if err := s.admitSchemaFingerprint("host", hostID, reg.GetSchemaFingerprint()); err != nil {
		return err
	}

	self := s.registerHostStream(hostID, stream)

	// Insert into HostRegistry and notify the assignment engine. One of this
	// process's own hosts keeps the Local entry Build registered for it
	// (RegisterLocal): the coordinator shares its cells, clock and netID
	// allocator, so it gets no fresh entry, CoordTimeSync, assignment
	// pass or PeerList below, and its stream closing is no host leaving
	// (MOD-2.5c).
	var host *RemoteHost
	if !inproc {
		host = s.registry.Register(hostID, reg.GrpcAddr, reg.GetHasPlayerDb(), reg.GetServiceOnly())
		if s.coord != nil && s.coord.commitLog != nil {
			s.coord.commitLog.Append(CommitEvent{
				Kind:    EventHostJoin,
				Step:    "registered",
				HostIDs: []string{hostID},
				Success: true,
			})
		}
	}

	// Send RegisterAck immediately so the node knows its registration was
	// accepted. Carries the current coord epoch so the node can fence out
	// stale state from a previous coordinator instance.
	ack := &meshpb.CoordMessage{
		CoordEpoch: s.coord.coordEpoch,
		Msg: &meshpb.CoordMessage_RegisterAck{
			RegisterAck: &meshpb.RegisterAck{Ok: true},
		},
	}
	if err := s.sendCoordMessageToHost(hostID, ack); err != nil {
		s.log.Log(CatMeshCell, "coordinator: RegisterAck to %s failed: %v", hostID, err)
		return err
	}

	if inproc {
		s.log.Log(CatMeshCell, "coordinator: in-process host %s registered over the in-memory listener (epoch=%d)", hostID, s.coord.coordEpoch)
		defer func() {
			if s.releaseHostStream(hostID, self) {
				s.log.Log(CatMeshCell, "coordinator: in-process host %s control stream (gen %d) closed", hostID, self.gen)
			}
		}()
		return s.serveHostStream(stream, hostID, self, true)
	}

	// Replication Timeline Redesign: send initial CoordTimeSync so the
	// host's ClusterClock.Observed() flips true before any CellAssign
	// can arrive. Without this, a remote host would start receiving cell
	// assignments before it has a cluster-coherent clock and would emit
	// samples stamped with local wall-time.
	if err := s.sendCoordMessageToHost(hostID, &meshpb.CoordMessage{
		Msg: &meshpb.CoordMessage_CoordTimeSync{
			CoordTimeSync: &meshpb.CoordTimeSync{
				CoordTimeMs: s.coordTimeMs(),
				Seq:         s.clusterClockSeq.Add(1),
			},
		},
	}); err != nil {
		s.log.Log(CatMeshCell, "coordinator: CoordTimeSync send (initial) to host=%s failed: %v", hostID, err)
	}

	if s.engine != nil {
		s.engine.onHostRegistered(host)
		// Send an initial PeerList so the new host knows about its peers
		// (and their cell ownership) before the settle window closes and
		// the first assignment pass runs. Targeted send to this one host.
		if initial := s.engine.buildPeerList(); initial != nil {
			if err := s.sendCoordMessageToHost(hostID, initial); err != nil {
				s.log.Log(CatMeshCell, "coordinator: initial PeerList to %s failed: %v", hostID, err)
			}
		}
	}

	s.log.Log(CatMeshCell, "coordinator: host %s registered from %s (epoch=%d)", hostID, reg.GrpcAddr, s.coord.coordEpoch)

	defer func() {
		// Pointer-identity gate. If this handler has already been superseded
		// by a reconnect, the newer stream owns the registration and none of
		// the teardown below may run against it.
		if !s.releaseHostStream(hostID, self) {
			s.log.Log(CatMeshCell,
				"coordinator: host %s stale control stream (gen %d) closing — superseded, skipping teardown",
				hostID, self.gen)
			return
		}

		if s.registry == nil {
			return
		}
		host := s.registry.Get(hostID)
		if host == nil {
			return
		}

		if len(host.OwnedCells) == 0 {
			// Graceful leave: the node reported every owned cell as
			// stopped before closing the stream. No reassignment needed.
			s.log.Log(CatMeshCell, "coordinator: host %s graceful leave — removing entry", hostID)
			s.registry.MarkLeaving(hostID)
			s.registry.Remove(hostID)
			// Service framework: clean up any service instances that lived
			// on this host. Idempotent — also handles cases where the host
			// only ran services and never owned cells.
			if s.coord != nil && s.coord.coordServices != nil {
				s.coord.coordServices.UnregisterByHost(hostID)
				if s.coord.serviceEventRouter != nil {
					s.coord.serviceEventRouter.RemoveProcess(hostID)
				}
				s.coord.broadcastPeerListOnServiceChange()
			} else if s.coord != nil && s.coord.serviceEventRouter != nil {
				// Even if no coordServices (no service framework on this
				// process) we still want to drop the routing entry so
				// publishers don't dispatch to a dead peer.
				s.coord.serviceEventRouter.RemoveProcess(hostID)
				s.coord.broadcastPeerListOnServiceChange()
			}
			if s.coord != nil && s.coord.commitLog != nil {
				s.coord.commitLog.Append(CommitEvent{
					Kind:    EventHostLeave,
					Step:    "removed",
					HostIDs: []string{hostID},
					Success: true,
					Context: map[string]string{"reason": "graceful"},
				})
			}
			return
		}

		// Stream closed with cells still owned. Treat as crash: mark
		// the host Dead and let the liveness watcher's reassignment
		// path pick up the orphaned cells on its next tick.
		s.log.Log(CatMeshCell, "coordinator: host %s stream closed with %d owned cells — treating as crash", hostID, len(host.OwnedCells))
		s.registry.MarkDead(hostID)
		// Service framework: drop any service instances + service-event
		// routing entries owned by the dead host so publishers don't keep
		// dispatching at it. Idempotent on processes without the service
		// framework wired.
		if s.coord != nil && s.coord.coordServices != nil {
			s.coord.coordServices.UnregisterByHost(hostID)
		}
		if s.coord != nil && s.coord.serviceEventRouter != nil {
			s.coord.serviceEventRouter.RemoveProcess(hostID)
			s.coord.broadcastPeerListOnServiceChange()
		}
		if s.coord != nil && s.coord.commitLog != nil {
			s.coord.commitLog.Append(CommitEvent{
				Kind:    EventHostLeave,
				Step:    "marked-dead",
				HostIDs: []string{hostID},
				Success: true,
				Context: map[string]string{"reason": "dead"},
			})
		}
		// The liveness watcher wakes every 500ms; its next tick will
		// see the Dead state and reassign. But for faster recovery on
		// stream close we trigger reassignment inline via the engine.
		if s.engine != nil {
			s.engine.reassignOrphanedCells(host)
		}
	}()

	return s.serveHostStream(stream, hostID, self, false)
}

// serveHostStream reads a registered host's messages until EOF, a receive
// error, or its kill channel (the `host kill` console command, or a
// reconnect evicting it), and acts on each as sent by hostID. It runs for
// remote and in-process hosts alike (MOD-2.5c); inproc says hostID is one of
// this process's own hosts. The caller owns the teardown.
func (s *meshControlServer) serveHostStream(stream meshpb.MeshControl_ControlServer, hostID string, self *controlStream, inproc bool) error {
	kill := self.kill
	// Drain subsequent messages until EOF, error, or admin kill signal.
	// Recv runs in a goroutine so the main loop can also select on the
	// kill channel (populated by `host kill` console command).
	recvCh := make(chan recvResult, 1)
	recvOne := func() {
		msg, err := stream.Recv()
		recvCh <- recvResult{msg: msg, err: err}
	}
	go recvOne()

	for {
		select {
		case r := <-recvCh:
			if r.err != nil {
				if errors.Is(r.err, io.EOF) {
					s.log.Log(CatMeshCell, "coordinator: host %s stream closed", hostID)
					return nil
				}
				s.log.Log(CatMeshCell, "coordinator: host %s recv error: %v", hostID, r.err)
				return r.err
			}
			msg := r.msg
			switch v := msg.Msg.(type) {
			case *meshpb.HostMessage_CellReady:
				ready := v.CellReady
				if ready != nil && s.bindIdentity(hostID, ready.HostId, "CellReady") {
					// Ownership arbitration. AssignCell only ADDS to
					// host.OwnedCells and HostForCell is a map-order linear
					// scan, so a stale re-announce — reannounceOwnedCells
					// replays every locally running cell after a stream blip,
					// during which the coordinator may have reassigned them —
					// yields a nondeterministic two-owner registry. Reject it
					// and tell the announcer to release, using the CellRelease
					// path that is already wired end to end.
					//
					// This cannot fire on a legitimate assignment: the
					// coord-driven reassign path releases before it assigns,
					// and the split/merge/migrate executor never emits
					// CellReady.
					if s.registry != nil {
						if cur := s.registry.HostForCell(MeshCellID(ready.CellId)); cur != "" && cur != hostID {
							if h := s.registry.Get(cur); h != nil && h.State != RemoteHostDead {
								if s.engine != nil {
									s.engine.dispatchCellRelease(hostID, ready.CellId)
								}
								s.log.Log(CatMeshCell,
									"coordinator: rejecting stale CellReady %s from %s — owned by %s, sent CellRelease",
									ready.CellId, hostID, cur)
								break
							}
						}
						// Wire boundary: ready.CellId is proto string mesh form.
						_ = s.registry.AssignCell(hostID, MeshCellID(ready.CellId))
					}
					s.log.Log(CatMeshCell, "coordinator: host %s reports cell %s READY", hostID, ready.CellId)
				}

			case *meshpb.HostMessage_CellStopped:
				stopped := v.CellStopped
				if stopped != nil && s.bindIdentity(hostID, stopped.HostId, "CellStopped") {
					if s.registry != nil {
						// Wire boundary: stopped.CellId is proto string mesh form.
						s.registry.ReleaseCell(hostID, MeshCellID(stopped.CellId))
					}
					s.log.Log(CatMeshCell, "coordinator: host %s reports cell %s STOPPED", hostID, stopped.CellId)
				}

			case *meshpb.HostMessage_Heartbeat:
				hb := v.Heartbeat
				if hb != nil && s.registry != nil && s.bindIdentity(hostID, hb.HostId, "Heartbeat") {
					s.registry.Touch(hostID)
					// Always call apply — even with zero reports it serves as
					// the eviction signal that this host now owns no cells.
					// Poisoning another host's load signal would drive bogus
					// split/merge decisions, so this is bound too.
					s.coord.applyRemoteCellMetrics(hostID, hb.Metrics)
				}

			case *meshpb.HostMessage_LogBatch:
				if s.coord.remoteLogBatch != nil && v.LogBatch != nil {
					entries := make([]RemoteLogEntry, 0, len(v.LogBatch.Entries))
					for _, e := range v.LogBatch.Entries {
						entries = append(entries, RemoteLogEntry{
							HostID: hostID,
							Cat:    e.Cat,
							Msg:    e.Msg,
							TimeMs: e.TsUnixMs,
						})
					}
					s.coord.remoteLogBatch(entries)
				}

			case *meshpb.HostMessage_AdminTopicEvent:
				if ev := v.AdminTopicEvent; ev != nil {
					if fn := s.coord.remoteAdminTopic.Load(); fn != nil {
						(*fn)(ev.Topic, ev.Payload)
					}
				}

			case *meshpb.HostMessage_PlayerMigrated:
				pm := v.PlayerMigrated
				// Only FromHostId is bindable. GatewayId names the gateway
				// routing the player and ToHostId the handoff destination —
				// both legitimately third parties on a host→coord message
				// (meshBridge.notifyPlayerMigrated resolves GatewayId out of the VCM). Binding
				// them would break every cross-host handoff.
				if pm != nil && s.bindIdentity(hostID, pm.FromHostId, "PlayerMigrated") {
					s.coord.notifyPlayerMigrated(pm.GatewayId, pm.ConnId, hostID, pm.ToHostId, MeshCellID(pm.ToCellId))
				}

			case *meshpb.HostMessage_CellTransferReady:
				ready := v.CellTransferReady
				if ready != nil && s.coord.orchestrator != nil &&
					s.bindIdentity(hostID, ready.HostId, "CellTransferReady") {
					s.coord.orchestrator.OnReady(ready.RequestId, MeshCellID(ready.DestCellId), hostID, ready.Ok, ready.Error, ready.AdoptedUsers)
				}

			case *meshpb.HostMessage_HostOpAck:
				ack := v.HostOpAck
				if ack != nil && s.coord.Control != nil {
					s.coord.Control.completePendingOp(ack.ReqId, hostOpResult{
						ok:    ack.Ok,
						error: ack.Error,
					})
				}

			case *meshpb.HostMessage_GracefulLeave:
				gl := v.GracefulLeave
				if gl != nil {
					// S7-T7: drain every cell owned by the leaving host by
					// migrating to a surviving host, then reply with
					// CellsDrained so the node's Shutdown can proceed.
					// Runs in a goroutine so the drain loop keeps servicing
					// CellTransferReady messages from this same host as the
					// migrations progress — the source host for every
					// migration IS the leaving node, and BeginMigrate
					// dispatches CellTransfer commands back through this
					// very control stream.
					// Bound to the stream: GracefulLeave{HostId:"victim"} was
					// a one-message primitive for draining any other host's
					// cells. A host may only ever drain itself.
					if !s.bindIdentity(hostID, gl.HostId, "GracefulLeave") {
						break
					}
					// An in-process host stops with this process; draining
					// it would migrate the coordinator's own cells away.
					if inproc {
						s.log.Log(CatMeshCell, "coordinator: ignoring GracefulLeave from in-process host %s", hostID)
						break
					}
					s.log.Log(CatMeshCell, "coordinator: host %s requested GracefulLeave", hostID)
					go s.handleGracefulLeave(hostID)
				}

			case *meshpb.HostMessage_CommandResponse:
				// C3: host replied to a CommandRequest we sent. Deliver to orchestrator.
				resp := v.CommandResponse
				if resp != nil && s.coord.transport != nil {
					s.coord.transport.orch.OnResponse(resp)
				}

			case *meshpb.HostMessage_ServiceAnnounce:
				// Service framework: a remote service-host has spun up an
				// instance. Validate against the cluster registry and re-
				// broadcast PeerList so gateways pick up the new routing.
				ann := v.ServiceAnnounce
				// Bound to the stream: an unbound announce lets any peer
				// register itself as the auth or chat service and have the
				// coordinator route real traffic to it.
				if ann != nil && s.coord.coordServices != nil &&
					s.bindIdentity(hostID, ann.GetHostId(), "ServiceAnnounce") {
					inst := service.CoordInstance{
						Kind:       ann.GetKind(),
						InstanceID: ann.GetInstanceId(),
						HostID:     hostID,
						JoinedAt:   time.Now(),
					}
					if err := s.coord.coordServices.Register(inst); err != nil {
						s.log.Log(CatMeshCell, "coordinator: ServiceAnnounce %q from %s rejected: %v",
							ann.GetInstanceId(), hostID, err)
					} else {
						s.log.Log(CatMeshCell, "coordinator: registered service %s/%s on %s",
							inst.Kind, inst.InstanceID, inst.HostID)
						s.coord.broadcastPeerListOnServiceChange()
					}
				}

			case *meshpb.HostMessage_ServiceLeave:
				// Service framework: instance going away — remove and re-broadcast.
				lv := v.ServiceLeave
				if lv != nil && s.coord.coordServices != nil {
					s.coord.coordServices.Unregister(lv.GetInstanceId())
					s.log.Log(CatMeshCell, "coordinator: unregistered service %q (host=%s)", lv.GetInstanceId(), hostID)
					s.coord.broadcastPeerListOnServiceChange()
				}

			case *meshpb.HostMessage_ServiceEventSubscribe:
				// Service event bus: a remote process announced its complete
				// type-set. Whole-set replace; empty drops the entry.
				sub := v.ServiceEventSubscribe
				if sub != nil && s.coord.serviceEventRouter != nil {
					s.coord.serviceEventRouter.UpdateProcess(hostID, sub.GetTypeNames())
					s.log.Log(CatServicesBus, "coordinator: %s subscribes to %d types: %v",
						hostID, len(sub.GetTypeNames()), sub.GetTypeNames())
					// Rebroadcast PeerList so every process learns the new
					// routing table entry. Re-uses the existing service-
					// change broadcast path.
					s.coord.broadcastPeerListOnServiceChange()
				}

			default:
				s.log.Log(CatMeshMsg, "coordinator: host %s sent %T", hostID, msg.Msg)
			}
			go recvOne() // queue the next Recv

		case <-kill:
			// Two producers close this channel: the `host kill` console
			// command, and registerHostStream evicting this stream when the
			// same host reconnects. Word it neutrally so a reconnect is not
			// read as an operator action.
			s.log.Log(CatMeshCell, "coordinator: host %s control stream (gen %d) cancelled", hostID, self.gen)
			// The leaked recvOne goroutine will unblock with an error once
			// gRPC tears down the stream; its buffered result is discarded.
			return fmt.Errorf("host %s control stream cancelled (admin kill or reconnect eviction)", hostID)
		}
	}
}

// handleGracefulLeave runs the coordinator side of a node's S7-T7 graceful
// leave: drain every cell owned by leavingID via BeginMigrate, then reply
// with CellsDrained on the node's control stream so it can finish shutdown.
// Runs in a goroutine so the caller (the handleHostControl drain loop)
// keeps servicing CellTransferReady messages from the same leaving host
// while the migrations progress — every BeginMigrate dispatches a
// CellTransfer command to the leaving node, which reports Ready back
// through the exact stream we must keep alive.
//
// The ack is sent unconditionally once drainHost returns (or its timeout
// fires). A half-drained state is strictly better than hanging the node's
// Shutdown forever — the leaving node is exiting regardless.
func (s *meshControlServer) handleGracefulLeave(leavingID string) {
	ctx, cancel := context.WithTimeout(context.Background(), gracefulLeaveDrainTimeout)
	defer cancel()
	if err := s.coord.drainHost(ctx, leavingID); err != nil {
		s.log.Log(CatMeshCell, "coordinator: drainHost %s: %v", leavingID, err)
	}

	// Reconcile HostRegistry bookkeeping with the post-drain reality.
	// The orchestrator's per-commit applyRegistryDelta already handled
	// every migrated cell at commit time, so by the time we reach this
	// point the leaving host's OwnedCells set should already be empty
	// for every cell that had a destination. This sweep covers cells
	// that had no destination (no surviving hosts) — they're simply
	// released so the handleHostControl defer treats the subsequent
	// EOF as a graceful leave.
	if s.registry != nil {
		host := s.registry.Get(leavingID)
		if host != nil {
			for cellID := range host.OwnedCells {
				s.registry.ReleaseCell(leavingID, cellID)
			}
		}
	}

	ack := &meshpb.CoordMessage{
		CoordEpoch: s.coord.coordEpoch,
		Msg: &meshpb.CoordMessage_CellsDrained{
			CellsDrained: &meshpb.CellsDrained{HostId: leavingID},
		},
	}
	if err := s.sendCoordMessageToHost(leavingID, ack); err != nil {
		s.log.Log(CatMeshCell, "coordinator: CellsDrained to %s failed: %v", leavingID, err)
		return
	}
	s.log.Log(CatMeshCell, "coordinator: host %s drain complete — CellsDrained sent", leavingID)
}

// handleGatewayControl manages a gateway process's bidi control stream.
// Mirrors handleHostControl but with gateway-specific semantics:
//   - inserts into gatewayStreams / gatewayMu / gatewayKill
//   - registers with GatewayRegistry (no assignment engine involvement)
//   - sends RegisterAck but no initial PeerList (wired in T5)
//   - drain loop handles Heartbeat (touch registry) and SessionAnnounce
//     (log-only in T4; real tracking lands T5)
//   - graceful-vs-crash distinction uses Sessions map emptiness
//   - dead cleanup removes sessions from sessionRoutes via RemoveByGateway
func (s *meshControlServer) handleGatewayControl(stream meshpb.MeshControl_ControlServer, reg *meshpb.RegisterGateway) error {
	gatewayID := reg.GatewayId
	inproc := inprocControlPeer(stream.Context())

	// See handleHostControl: admission must precede the map swap.
	if err := s.admitGatewayRegistration(gatewayID, inproc); err != nil {
		s.log.Log(CatMeshCell, "coordinator: rejecting RegisterGateway for %q: %v", gatewayID, err)
		return err
	}

	if err := s.admitSchemaFingerprint("gateway", gatewayID, reg.GetSchemaFingerprint()); err != nil {
		return err
	}

	self := s.registerGatewayStream(gatewayID, stream)
	kill := self.kill

	// Register in GatewayRegistry; Local marks this process's own gateway.
	s.gatewayRegistry.Register(gatewayID, reg.WsAddr, reg.GrpcAddr, inproc)

	// Send RegisterAck so the gateway knows its registration was accepted.
	ack := &meshpb.CoordMessage{
		CoordEpoch: s.coord.coordEpoch,
		Msg: &meshpb.CoordMessage_RegisterAck{
			RegisterAck: &meshpb.RegisterAck{Ok: true},
		},
	}
	if err := s.sendCoordMessageToGateway(gatewayID, ack); err != nil {
		s.log.Log(CatMeshCell, "coordinator: RegisterAck to gateway %s failed: %v", gatewayID, err)
		return err
	}

	// No initial PeerList for gateways in T4 — wired in T5 once the gateway
	// has a topology cache to consume it.

	s.log.Log(CatMeshCell, "coordinator: gateway %s registered ws=%s grpc=%s in-process=%v (epoch=%d)", gatewayID, reg.WsAddr, reg.GrpcAddr, inproc, s.coord.coordEpoch)

	// Send an initial PeerList so the gateway's peerListHostView is populated
	// immediately. Without this the gateway only learns about nodes when the
	// next broadcastPeerList fires (after an assignment pass), which may never happen
	// if all nodes are already settled.
	if s.engine != nil {
		if initial := s.engine.buildPeerList(); initial != nil {
			if err := s.sendCoordMessageToGateway(gatewayID, initial); err != nil {
				s.log.Log(CatMeshCell, "coordinator: initial PeerList to gateway %s failed: %v", gatewayID, err)
			}
		}
	}

	// Broadcast the updated PeerList (now including this gateway) to all live
	// nodes so they open MeshData streams back to the gateway.
	if s.engine != nil {
		s.engine.broadcastPeerList()
	}

	defer func() {
		// Pointer-identity gate — see handleHostControl. The crash branch
		// below calls sessionRoutes.RemoveByGateway, which against a
		// reconnected gateway would wipe the routes of its live sessions.
		if !s.releaseGatewayStream(gatewayID, self) {
			s.log.Log(CatMeshCell,
				"coordinator: gateway %s stale control stream (gen %d) closing — superseded, skipping teardown",
				gatewayID, self.gen)
			return
		}

		if s.gatewayRegistry == nil {
			return
		}
		gw := s.gatewayRegistry.Get(gatewayID)
		if gw == nil {
			return
		}

		if len(gw.Sessions) == 0 {
			// Graceful leave: no live sessions when the stream closed.
			s.log.Log(CatMeshCell, "coordinator: gateway %s graceful leave — removing entry", gatewayID)
			s.gatewayRegistry.MarkLeaving(gatewayID)
			s.gatewayRegistry.Remove(gatewayID)
			// Service framework: a gateway,service process publishes
			// service instances + bus subscriptions keyed on its gatewayID.
			// Drop both so publishers don't dispatch at a dead peer.
			if s.coord != nil && s.coord.coordServices != nil {
				s.coord.coordServices.UnregisterByHost(gatewayID)
			}
			if s.coord != nil && s.coord.serviceEventRouter != nil {
				s.coord.serviceEventRouter.RemoveProcess(gatewayID)
				s.coord.broadcastPeerListOnServiceChange()
			}
			return
		}

		// Stream closed with sessions still tracked. Treat as crash: mark
		// the gateway Dead first (so checkGatewayLiveness cannot observe a
		// Live gateway while sessions are mid-cleanup), then remove routes.
		s.gatewayRegistry.MarkDead(gatewayID)
		n := s.coord.sessionRoutes.RemoveByGateway(gatewayID)
		// Service framework cleanup (mirrors graceful path above).
		if s.coord != nil && s.coord.coordServices != nil {
			s.coord.coordServices.UnregisterByHost(gatewayID)
		}
		if s.coord != nil && s.coord.serviceEventRouter != nil {
			s.coord.serviceEventRouter.RemoveProcess(gatewayID)
			s.coord.broadcastPeerListOnServiceChange()
		}
		s.log.Log(CatMeshCell, "coordinator: gateway %s stream closed with %d sessions — treating as crash, cleaned %d routes", gatewayID, len(gw.Sessions), n)
	}()

	recvCh := make(chan recvResult, 1)
	recvOne := func() {
		msg, err := stream.Recv()
		recvCh <- recvResult{msg: msg, err: err}
	}
	go recvOne()

	for {
		select {
		case r := <-recvCh:
			if r.err != nil {
				if errors.Is(r.err, io.EOF) {
					s.log.Log(CatMeshCell, "coordinator: gateway %s stream closed", gatewayID)
					return nil
				}
				s.log.Log(CatMeshCell, "coordinator: gateway %s recv error: %v", gatewayID, r.err)
				return r.err
			}
			msg := r.msg
			switch v := msg.Msg.(type) {
			case *meshpb.HostMessage_Heartbeat:
				hb := v.Heartbeat
				if hb != nil {
					s.gatewayRegistry.Touch(gatewayID)
				}

			case *meshpb.HostMessage_SessionAnnounce:
				sa := v.SessionAnnounce
				// Bound to the stream: an unbound announce lets any gateway
				// hijack or tombstone a session belonging to another gateway.
				// TargetHostId/TargetCellId are NOT bound — they name the host
				// the session is routed to, legitimately a third party.
				if sa != nil && s.bindIdentity(gatewayID, sa.GatewayId, "SessionAnnounce") {
					key := SessionKey{GatewayID: gatewayID, ConnID: sa.ConnId}
					if sa.TargetHostId == "" {
						// Tombstone: gateway connection closed. The host's
						// cell still holds a grace-period session for `Username`;
						// keep the activeUsers + players entries so the next
						// login for the same user can detect reconnect via
						// handleInboundResolveSpawn (Active=false). Drop only
						// the routing-layer entries (sessionRoutes,
						// gatewayRegistry) since the connID is dead.
						//
						// activeUsers leaks slowly when users never come back;
						// the next login for the same uuid replaces the entry.
						// Real grace-expired removal would require host→coord
						// signalling on session-removed (deferred).
						s.log.Log(CatMeshCell, "coordinator: gateway %s session conn=%d user=%s -> grace",
							gatewayID, sa.ConnId, sa.Username)
						s.coord.sessionRoutes.Remove(key)
						s.gatewayRegistry.RemoveSession(gatewayID, key)
						if sa.Username != "" {
							// Locate the existing route to recover host/cell
							// (gateway sent empty values in the tombstone).
							s.coord.mu.RLock()
							loc := s.coord.players[sa.Username]
							s.coord.mu.RUnlock()
							if loc != nil {
								s.coord.notifySessionDisconnected(sa.Username, loc.HostID, loc.CellID)
							}
						}
					} else {
						// New session announcement.
						s.log.Log(CatMeshCell, "coordinator: gateway %s announces session conn=%d user=%s target=%s/%s",
							gatewayID, sa.ConnId, sa.Username, sa.TargetHostId, sa.TargetCellId)
						// Populate the coordinator's routing table so notifyPlayerMigrated
						// and the disconnect cleanup path can find the session.
						s.coord.sessionRoutes.Set(&SessionRoute{
							Key:      key,
							Username: sa.Username,
							HostID:   sa.TargetHostId,
							CellID:   MeshCellID(sa.TargetCellId),
							Epoch:    1,
						})
						// Track the session on the RemoteGateway entry for crash cleanup.
						s.gatewayRegistry.AddSession(gatewayID, key)
						// Keep the username→hostID player index in sync so admin
						// dispatch (ActiveUserHost) resolves RoutePlayerOwner targets
						// in distributed mode where the host's local session callback
						// doesn't reach this process.
						if sa.Username != "" {
							s.coord.notifySessionActive(sa.Username, sa.TargetHostId, MeshCellID(sa.TargetCellId))
						}
						// Stamp the UUID-keyed activeUsers index so the next
						// login for this user_id can be refused or reconnected
						// via handleInboundResolveSpawn. Every gateway's
						// sessions reach activeUsers through here, the
						// in-process gateway's included (MOD-2.5b).
						if sa.UserId != "" {
							if uid, err := uuid.Parse(sa.UserId); err == nil && uid != uuid.Nil {
								s.coord.registerAuthenticatedSession(uid, sa.Username, gatewayID, sa.ConnId, sa.TargetHostId, MeshCellID(sa.TargetCellId))
							}
						}
					}
				}

			case *meshpb.HostMessage_PlayerMigrated:
				// PlayerMigrated is sent by nodes, not gateways. Log as protocol error.
				pm := v.PlayerMigrated
				if pm != nil {
					s.log.Log(CatMeshCell, "coordinator: gateway %s sent unexpected PlayerMigrated for %s:%d (protocol error — expected from nodes)",
						gatewayID, pm.GatewayId, pm.ConnId)
				}

			case *meshpb.HostMessage_ResolveSpawn:
				// Gateway asked us to resolve a login spawn position. Run the
				// coordinator's registered SpawnResolver and reply with the world
				// coords (or ok=false if no saved position).
				req := v.ResolveSpawn
				if req != nil {
					go s.handleInboundResolveSpawn(gatewayID, req)
				}

			case *meshpb.HostMessage_ServiceAnnounce:
				// Service framework: a gateway,service process announced an
				// instance via its mesh-gateway control stream. Same handling
				// as the host-stream case above — register + re-broadcast.
				// Without this, services hosted on standalone-gateway processes
				// never appear in coordServices and RouteService dispatch fails.
				ann := v.ServiceAnnounce
				// Same binding as the host-stream case. localServiceHostID
				// resolves to the gateway's own id for --mode=gateway,service,
				// which is also the key sendCoordMessageToHost routes back on,
				// so the authenticated stream id is the correct HostID here.
				if ann != nil && s.coord.coordServices != nil &&
					s.bindIdentity(gatewayID, ann.GetHostId(), "ServiceAnnounce") {
					inst := service.CoordInstance{
						Kind:       ann.GetKind(),
						InstanceID: ann.GetInstanceId(),
						HostID:     gatewayID,
						JoinedAt:   time.Now(),
					}
					if err := s.coord.coordServices.Register(inst); err != nil {
						s.log.Log(CatMeshCell, "coordinator: ServiceAnnounce %q from gateway %s rejected: %v",
							ann.GetInstanceId(), gatewayID, err)
					} else {
						s.log.Log(CatMeshCell, "coordinator: registered service %s/%s on %s via gateway %s",
							inst.Kind, inst.InstanceID, inst.HostID, gatewayID)
						s.coord.broadcastPeerListOnServiceChange()
					}
				}

			case *meshpb.HostMessage_ServiceLeave:
				// Service framework: instance going away on a gateway,service
				// process. Same handling as the host-stream path.
				lv := v.ServiceLeave
				if lv != nil && s.coord.coordServices != nil {
					s.coord.coordServices.Unregister(lv.GetInstanceId())
					s.log.Log(CatMeshCell, "coordinator: unregistered service %q (gateway=%s)", lv.GetInstanceId(), gatewayID)
					s.coord.broadcastPeerListOnServiceChange()
				}

			case *meshpb.HostMessage_ServiceEventSubscribe:
				// Service event bus: a standalone gateway (or gateway,service)
				// process announced its complete type-set. Whole-set replace
				// keyed on the gateway ID; empty drops the entry. Mirrors the
				// host-stream handler so subscriptions originating on
				// gateway-bearing processes populate the routing table.
				sub := v.ServiceEventSubscribe
				if sub != nil && s.coord.serviceEventRouter != nil {
					s.coord.serviceEventRouter.UpdateProcess(gatewayID, sub.GetTypeNames())
					s.log.Log(CatServicesBus, "coordinator: gw %s subscribes to %d types: %v",
						gatewayID, len(sub.GetTypeNames()), sub.GetTypeNames())
					s.coord.broadcastPeerListOnServiceChange()
				}

			case *meshpb.HostMessage_CommandResponse:
				// gateway,service replied to a CommandRequest the coord sent.
				// Deliver to the in-flight orchestrator. Mirrors the host-stream
				// handler so service-routed commands targeting a gateway,service
				// process complete instead of timing out.
				resp := v.CommandResponse
				if resp != nil && s.coord.transport != nil {
					s.coord.transport.orch.OnResponse(resp)
				}

			default:
				s.log.Log(CatMeshMsg, "coordinator: gateway %s sent %T", gatewayID, msg.Msg)
			}
			go recvOne()

		case <-kill:
			// Same two producers as the host path: `host kill` and
			// registerGatewayStream's reconnect eviction.
			s.log.Log(CatMeshCell, "coordinator: gateway %s control stream (gen %d) cancelled", gatewayID, self.gen)
			return fmt.Errorf("gateway %s control stream cancelled (admin kill or reconnect eviction)", gatewayID)
		}
	}
}

// handleInboundResolveSpawn answers a gateway's ResolveSpawn request by
// invoking the coordinator's registered SpawnResolver (if any) and sending
// SpawnResolved back on the gateway's stream. Runs in a goroutine so the
// recv loop stays live.
//
// When req.UserId is set and the coordinator's activeUsers index has a
// lingering disconnected session for that UUID, the response carries
// is_reconnect=true plus the existing host/cell so the gateway routes the
// PlayerAssignment to the user's existing entity instead of spawning a fresh
// one. An Active session for the same UUID refuses the new login instead
// (Rejected; see applyResolveSpawnReconnect).
func (s *meshControlServer) handleInboundResolveSpawn(gatewayID string, req *meshpb.ResolveSpawn) {
	s.coord.mu.RLock()
	resolver := s.coord.spawnResolver
	s.coord.mu.RUnlock()

	resp := &meshpb.SpawnResolved{RequestId: req.RequestId}

	var uid uuid.UUID
	if req.UserId != "" {
		if parsed, err := uuid.Parse(req.UserId); err == nil {
			uid = parsed
		}
	}
	session := engine.PlayerSession{Username: req.Username, UserID: uid}

	var loc coords.Location
	if resolver != nil {
		loc = resolver(&session)
	} else {
		loc = defaultSpawnLocation(s.coord.CellSize())
	}
	resp.WorldX = loc.X
	resp.WorldY = loc.Y

	if uid != uuid.Nil {
		s.coord.applyResolveSpawnReconnect(uid, resp)
	}

	if err := s.sendCoordMessageToGateway(gatewayID, &meshpb.CoordMessage{
		Msg: &meshpb.CoordMessage_SpawnResolved{SpawnResolved: resp},
	}); err != nil {
		s.log.Log(CatMeshMsg, "coordinator: SpawnResolved to gateway %s failed: %v", gatewayID, err)
	}
}

// timeFromUnixNanos converts a deadline expressed as Unix nanoseconds to a
// time.Time. Returns a time 30s from now when nanos is zero or negative.
func timeFromUnixNanos(nanos int64) time.Time {
	if nanos <= 0 {
		return time.Now().Add(30 * time.Second)
	}
	return time.Unix(0, nanos)
}

// cancelStream force-closes the control stream for the given host,
// simulating a crash. Used by the admin console `host kill` command.
// Closes the per-host kill channel which the Control recv loop selects on.
// Returns true if a stream was found and cancelled.
func (s *meshControlServer) cancelStream(hostID string) bool {
	s.mu.Lock()
	cs, ok := s.streams[hostID]
	s.mu.Unlock()
	if !ok {
		return false
	}
	cs.closeKill()
	return true
}

// coordTimeMs is the time a CoordTimeSync carries: the coordinator's own
// cluster clock, which reads its local wall clock (or a test's tick driver,
// Config.TickDriver) at offset 0. A server with no Process falls back to the
// wall clock.
func (s *meshControlServer) coordTimeMs() uint64 {
	if s.coord != nil && s.coord.ClusterClock != nil {
		return s.coord.ClusterClock.Now()
	}
	return uint64(time.Now().UnixMilli())
}

// broadcastCoordTimeSync sends CoordTimeSync to every currently
// registered remote host. Per-stream errors are logged but do not
// prevent the remaining hosts from receiving the update. In-process
// (Local) hosts are skipped: their MeshControl stream (MOD-2.5c) carries
// cell operations only, and their ClusterClock is the coordinator's own,
// at offset 0, which a sync would make observe itself.
func (s *meshControlServer) broadcastCoordTimeSync() {
	if s.registry == nil {
		return
	}
	nowMs := s.coordTimeMs()
	seq := s.clusterClockSeq.Add(1)
	msg := &meshpb.CoordMessage{
		Msg: &meshpb.CoordMessage_CoordTimeSync{
			CoordTimeSync: &meshpb.CoordTimeSync{
				CoordTimeMs: nowMs,
				Seq:         seq,
			},
		},
	}
	for _, h := range s.registry.LiveHosts() {
		if h.Local {
			continue
		}
		if err := s.sendCoordMessageToHost(h.ID, msg); err != nil {
			s.log.Log(CatMeshCell,
				"coordinator: CoordTimeSync broadcast to host=%s failed: %v",
				h.ID, err)
		}
	}
}

// sendCoordMessageToHost pushes a CoordMessage onto the given host's control
// stream. Returns an error if there is no stream for the host or the
// Send call fails. Uses a per-stream mutex because grpc-go server
// streams are not safe for concurrent Send.
//
// Falls back to the gateway control stream when no host stream is found
// for the same identifier. This handles gateway,service processes that
// announce services with the gateway's ID — RouteService dispatch then
// targets that ID, but the only live control stream for it is the
// gateway-stream, not a host-stream. Cheap and unambiguous: gatewayID
// and hostID never legitimately collide on the same coord, so the
// fallback is a no-op when both maps are populated correctly.
func (s *meshControlServer) sendCoordMessageToHost(hostID string, msg *meshpb.CoordMessage) error {
	s.mu.RLock()
	cs := s.streams[hostID]
	if cs == nil {
		// Fallback: try gateway control streams. A gateway,service process
		// registers via the gateway control stream and announces services
		// keyed on its gatewayID, so service-routed commands targeting
		// that ID need to traverse this stream.
		cs = s.gatewayStreams[hostID]
	}
	s.mu.RUnlock()
	if cs == nil {
		return fmt.Errorf("no control stream for host or gateway %q", hostID)
	}
	cs.sendMu.Lock()
	defer cs.sendMu.Unlock()
	return cs.stream.Send(msg)
}

// sendCoordMessageToGateway pushes a CoordMessage onto the given gateway's
// control stream. Returns an error if there is no stream for the gateway or
// the Send call fails. Uses a per-stream mutex because grpc-go server streams
// are not safe for concurrent Send.
func (s *meshControlServer) sendCoordMessageToGateway(gatewayID string, msg *meshpb.CoordMessage) error {
	s.mu.RLock()
	cs := s.gatewayStreams[gatewayID]
	s.mu.RUnlock()
	if cs == nil {
		return fmt.Errorf("no control stream for gateway %q", gatewayID)
	}
	cs.sendMu.Lock()
	defer cs.sendMu.Unlock()
	return cs.stream.Send(msg)
}
