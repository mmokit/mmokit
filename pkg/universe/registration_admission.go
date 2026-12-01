package universe

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Registration admission. Without it, registerHostStream / registerGatewayStream
// resolve a same-ID collision last-writer-wins: the newcomer takes the map entry
// and the incumbent's kill channel is closed. Two processes sharing a --host-id
// therefore flap forever, each evicting the other every backoff interval, and a
// peer that merely knows a victim's ID can take its place.
//
// The fix is NOT "reject if an entry exists". Three verified scenarios break
// under that rule and each is closed by a distinct term below. See
// docs/archive/superpowers/specs/2026-07-28-mesh-authentication-design.md §4.2.
//
// What admission deliberately does NOT do is freeze the registry entry. An
// admitted registration still performs the full field refresh — GrpcAddr,
// State, OwnedCells/Sessions, LastHeartbeat — because crash-reconnect depends
// on all four. In particular every production NewHostNetwork binds ":0", so the
// advertised address changes on every restart; freezing GrpcAddr would leave a
// restarted host permanently unreachable on the payload plane while its control
// stream looked healthy.

// killClosed reports whether someone has already ordered cs down — the
// host.kill console verb via cancelStream, an eviction in flight, or the
// liveness watcher having declared the peer dead.
//
// This term is load-bearing. cancelStream closes the kill channel but does NOT
// delete the map entry; the delete happens later in the handler's own defer. A
// host killed by an operator redials after ~200ms, well inside deadThreshold,
// so a predicate looking only at map presence and heartbeat freshness would
// reject it and turn a documented ~3s reassignment into a lockout.
func killClosed(cs *controlStream) bool {
	select {
	case <-cs.kill:
		return true
	default:
		return false
	}
}

// reserveInprocHost reserves hostID for one of this process's own hosts,
// which registers over the in-memory listener (MOD-2.5c). Idempotent. An ID
// already reserved for the in-process gateway is refused: the two would
// share sendCoordMessageToHost's fallback.
func (s *meshControlServer) reserveInprocHost(hostID string) error {
	if hostID == "" || hostID == s.inprocGatewayID {
		return fmt.Errorf("in-process host id %q is empty or the in-process gateway's", hostID)
	}
	s.mu.Lock()
	s.inprocHostIDs[hostID] = struct{}{}
	s.mu.Unlock()
	return nil
}

// isInprocHost reports whether hostID is reserved for one of this
// process's own hosts.
func (s *meshControlServer) isInprocHost(hostID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.inprocHostIDs[hostID]
	return ok
}

// inprocHosts returns the reserved in-process host IDs, sorted.
func (s *meshControlServer) inprocHosts() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Sorted(maps.Keys(s.inprocHostIDs))
}

// admitHostRegistration returns nil to admit hostID, or a status error to
// reject. Call BEFORE registerHostStream, which unconditionally swaps the map
// entry and closes the predecessor's kill channel.
//
// inproc says the stream arrived on the in-memory listener, which only this
// process can dial. This process's own hosts' IDs are reserved both ways,
// as admitGatewayRegistration reserves its own gateway's (MOD-2.5c): the
// in-memory listener admits those IDs and no other host, always (a
// re-registration is that same host reconnecting, so it evicts its
// predecessor), and no stream from another process may take one.
func (s *meshControlServer) admitHostRegistration(hostID string, inproc bool) error {
	if inproc {
		if !s.isInprocHost(hostID) {
			return status.Errorf(codes.PermissionDenied,
				"the in-memory MeshControl listener admits only this process's hosts %v, not %q",
				s.inprocHosts(), hostID)
		}
		return nil
	}
	if s.isInprocHost(hostID) {
		return status.Errorf(codes.AlreadyExists,
			"host id %q belongs to one of the coordinator's in-process hosts", hostID)
	}

	var h *RemoteHost
	if s.registry != nil {
		h = s.registry.Get(hostID)
	}

	// (a) A Local entry can never be replaced by a remote stream, and this
	//     clause is unconditional on purpose. checkLiveness skips Local hosts
	//     BEFORE the staleness test, and Touch is unreachable without a
	//     control stream, so a Local entry's LastHeartbeat is frozen at
	//     RegisterLocal time and reads as stale forever. A staleness-only
	//     rule would therefore HAND the well-known IDs "local" and "inproc"
	//     to any caller after a few seconds of process uptime.
	if h != nil && h.Local {
		return status.Errorf(codes.AlreadyExists,
			"host id %q belongs to the coordinator's in-process host", hostID)
	}
	// The same holds for the in-process gateway's ID, reserved from the
	// moment the control plane starts, so a host stream cannot occupy it
	// before or after that gateway registers.
	if s.inprocGatewayID != "" && hostID == s.inprocGatewayID {
		return status.Errorf(codes.AlreadyExists,
			"id %q belongs to the coordinator's in-process gateway", hostID)
	}

	s.mu.RLock()
	cs, gwCS := s.streams[hostID], s.gatewayStreams[hostID]
	s.mu.RUnlock()

	// (b) Cross-map collision. sendCoordMessageToHost falls back to
	//     gatewayStreams when a host ID has no host stream, on the documented
	//     but unenforced assumption that host and gateway IDs never collide.
	//     A guard consulting only its own map is bypassable by registering a
	//     host under a live gateway's ID.
	if gwCS != nil && !killClosed(gwCS) {
		return status.Errorf(codes.AlreadyExists,
			"id %q is held by a live gateway control stream", hostID)
	}

	// (c) Still being defended: a stream record exists, nobody has ordered it
	//     down, and the registry says it is heartbeating.
	//
	//     State != Dead is sufficient but NOT necessary, which is why it is
	//     combined with staleness rather than used alone: checkLiveness
	//     requires State == Live before it even tests staleness, so a host
	//     that registers and never heartbeats stays Registered forever and is
	//     never marked Dead. Only the staleness term admits that one.
	if cs != nil && !killClosed(cs) &&
		h != nil && h.State != RemoteHostDead &&
		time.Since(h.LastHeartbeat) <= deadThreshold {
		return status.Errorf(codes.AlreadyExists,
			"host %q is already registered and heartbeated %s ago",
			hostID, time.Since(h.LastHeartbeat).Round(time.Millisecond))
	}

	return nil
}

// admitGatewayRegistration is admitHostRegistration for the gateway side.
// It uses gatewayDeadThreshold so the guard and checkGatewayLiveness agree on
// what "still alive" means, and cross-checks the host map for the same reason
// clause (b) exists above.
//
// inproc says the stream arrived on the in-memory listener, which only this
// process can dial. The in-process gateway's ID is reserved both ways: the
// in-memory listener admits that one ID and nothing else, always (a
// re-registration is that same gateway reconnecting, so it evicts its
// predecessor), and no stream from another process may take the ID, before
// that gateway registers or after its stream drops. This is clause (a)'s
// guarantee for a gateway that now registers over MeshControl instead of
// being written into the registry (MOD-2.5b).
func (s *meshControlServer) admitGatewayRegistration(gatewayID string, inproc bool) error {
	if inproc {
		if s.inprocGatewayID == "" || gatewayID != s.inprocGatewayID {
			return status.Errorf(codes.PermissionDenied,
				"the in-memory MeshControl listener admits only this process's gateway %q, not %q",
				s.inprocGatewayID, gatewayID)
		}
		return nil
	}
	if s.inprocGatewayID != "" && gatewayID == s.inprocGatewayID {
		return status.Errorf(codes.AlreadyExists,
			"gateway id %q belongs to the coordinator's in-process gateway", gatewayID)
	}
	if s.isInprocHost(gatewayID) {
		return status.Errorf(codes.AlreadyExists,
			"id %q belongs to one of the coordinator's in-process hosts", gatewayID)
	}

	var g *RemoteGateway
	if s.gatewayRegistry != nil {
		g = s.gatewayRegistry.Get(gatewayID)
	}

	s.mu.RLock()
	gwCS, cs := s.gatewayStreams[gatewayID], s.streams[gatewayID]
	s.mu.RUnlock()

	if cs != nil && !killClosed(cs) {
		return status.Errorf(codes.AlreadyExists,
			"id %q is held by a live host control stream", gatewayID)
	}

	if gwCS != nil && !killClosed(gwCS) &&
		g != nil && time.Since(g.LastHeartbeat) <= gatewayDeadThreshold {
		return status.Errorf(codes.AlreadyExists,
			"gateway %q is already registered and heartbeated %s ago",
			gatewayID, time.Since(g.LastHeartbeat).Round(time.Millisecond))
	}

	return nil
}

// cancelGatewayStream is cancelStream for the gateway side.
//
// Without it there is no way to unstick a wedged gateway ID, and admission
// makes that fatal rather than untidy: a locked-out gateway sends resolveSpawn
// down its 2s-deadline fallback, so every reconnecting player becomes a fresh
// spawn at the centre of cell (0,0) instead of resuming its live entity.
func (s *meshControlServer) cancelGatewayStream(gatewayID string) bool {
	s.mu.Lock()
	cs, ok := s.gatewayStreams[gatewayID]
	s.mu.Unlock()
	if !ok {
		return false
	}
	cs.closeKill()
	return true
}
