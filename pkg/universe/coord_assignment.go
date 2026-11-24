package universe

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/pkg/logger"
)

// settleWindow is the production default for how long the coordinator
// waits after the first host registration before running the first
// cell-assignment pass. Extends on each subsequent registration so
// rapid startup bursts are handled in a single pass. Matches the S4
// spec's 5s setting. Configurable per-Process via Config.SettleWindow.
const settleWindow = 5 * time.Second

// assignmentEngine owns the settle-window timer, rendezvous-based
// placement of orphaned cells, and CellAssign / NetIDRangeGrant dispatch.
// It never moves a cell that a live host runs: that is a migrate, and
// migrates go through commit plans. One instance per coordinator
// process. Started by meshControlServer in Task 2's Build() wiring when
// Mode == "coordinator".
type assignmentEngine struct {
	coord    *Process
	registry *HostRegistry
	ctrl     *meshControlServer
	log      *logger.Logger

	// broadcastMu serializes broadcastPeerList. Without it, concurrent
	// broadcasts (assignment pass + service-change + cell-transfer commit, etc.)
	// race on coord.bus.SetRoutingCache: each broadcast takes an
	// independent snapshot of serviceEventRouter at start, then races to
	// publish its (potentially stale) view. Whichever SetRoutingCache
	// call wins last sticks — even if its snapshot was older. Holding
	// broadcastMu across each broadcast forces strict ordering: the
	// LATER broadcast always re-snapshots after the prior finishes, so
	// its view is fresher and no stale state can overwrite a current one.
	//
	// Held independently of `mu` (which guards the settle counters).
	// Network sends inside broadcastPeerList are non-trivial latency so
	// this lock can be held for milliseconds — that's acceptable; topology
	// broadcasts are infrequent (assignment pass, service-change, host-up/down).
	broadcastMu sync.Mutex

	mu              sync.Mutex
	firstRegistered bool
	settleDeadline  time.Time
	settled         bool
	// orphanPassPending is set by a post-settle registration and cleared
	// when runSettleLoop runs the orphan pass it scheduled.
	orphanPassPending bool

	// nextNetIDStart advances by netIDRangeSize on every NetIDRangeGrant
	// sent to a host. Starts from the coord's netIDAlloc base so we
	// don't reuse ID space already allocated in any prior in-process
	// Build() path. Reset semantics are deliberately simple: the range
	// grows forever; a restart reseeds from time.Now().UnixNano() via
	// the coordEpoch which guarantees uniqueness across coordinator
	// restarts (two different coordinator processes won't pick the
	// same starting base).
	nextNetIDStart uint32
}

// newAssignmentEngine constructs an engine bound to the given
// registry and control server. The caller is responsible for
// starting the settle-window goroutine via Start().
func newAssignmentEngine(coord *Process, registry *HostRegistry, ctrl *meshControlServer) *assignmentEngine {
	return &assignmentEngine{
		coord:    coord,
		registry: registry,
		ctrl:     ctrl,
		log:      coord.Log,
	}
}

const deadThreshold = 3 * time.Second

// gatewayDeadThreshold is intentionally longer than deadThreshold (nodes).
// Gateway death is more user-visible — live player connections drop — so we
// grant more grace time for restarts before cleaning up sessions.
const gatewayDeadThreshold = 5 * time.Second

// Start launches background goroutines that drive the settle-window
// timer, host liveness watcher, and gateway liveness watcher.
// All exit when ctx is cancelled.
func (e *assignmentEngine) Start(ctx context.Context) {
	go e.runSettleLoop(ctx)
	go e.runLivenessWatcher(ctx)
	go e.runGatewayLivenessWatcher(ctx)
}

// runLivenessWatcher polls the registry every 500ms. Any host in
// Live state whose LastHeartbeat is older than deadThreshold is
// marked Dead and its cells are reassigned via rendezvous hashing
// across the surviving live hosts.
func (e *assignmentEngine) runLivenessWatcher(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			e.checkLiveness()
		}
	}
}

func (e *assignmentEngine) checkLiveness() {
	now := time.Now()
	for _, host := range e.registry.LiveHosts() {
		if host.State != RemoteHostLive {
			continue
		}
		if host.Local {
			// Local in-process hosts never heartbeat; skip liveness checks.
			continue
		}
		if now.Sub(host.LastHeartbeat) <= deadThreshold {
			continue
		}
		e.log.Log(CatMeshCell, "coordinator: host %s DEAD (no heartbeat for %s)", host.ID, now.Sub(host.LastHeartbeat).Round(time.Millisecond))
		e.registry.MarkDead(host.ID)
		// Kill the stream too, or a host marked Dead whose transport later
		// recovers becomes a permanent zombie: Touch has no Dead->Live arm and
		// Remove is only reached on the graceful path, so re-registration is
		// the sole exit from Dead — and a host whose stream never broke never
		// re-registers. It would heartbeat forever with State stuck at Dead,
		// excluded from reassignOrphanedCells' liveIDs and from placeOrphanedCells.
		//
		// Killing the stream converts that into a clean reconnect and is also
		// what makes registration admission's stream term honest.
		if e.coord != nil && e.coord.controlServer != nil {
			e.coord.controlServer.cancelStream(host.ID)
		}
		// Service framework: drop the dead host's instances + bus routing
		// so publishers stop dispatching at a peer that's gone. Idempotent.
		// reassignOrphanedCells below already triggers a PeerList rebroadcast
		// which picks up the cleared routing.
		if e.coord != nil && e.coord.coordServices != nil {
			e.coord.coordServices.UnregisterByHost(host.ID)
		}
		if e.coord != nil && e.coord.serviceEventRouter != nil {
			e.coord.serviceEventRouter.RemoveProcess(host.ID)
		}
		// Drop cached metrics from the dead host so the dashboard doesn't
		// keep showing its last-reported entity counts.
		if e.coord != nil {
			e.coord.dropRemoteCellMetricsForHost(host.ID)
		}
		e.reassignOrphanedCells(host)
	}
}

// runGatewayLivenessWatcher polls the gateway registry every 500ms. Any
// gateway in Live state whose LastHeartbeat is older than gatewayDeadThreshold
// is marked Dead and its sessions are removed from sessionRoutes. Clients
// will reconnect; sessions are not reassigned.
func (e *assignmentEngine) runGatewayLivenessWatcher(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			e.checkGatewayLiveness()
		}
	}
}

func (e *assignmentEngine) checkGatewayLiveness() {
	if e.coord.gatewayRegistry == nil {
		return
	}
	now := time.Now()
	for _, gw := range e.coord.gatewayRegistry.LiveGateways() {
		if gw.State != RemoteGatewayLive {
			continue
		}
		if gw.Local {
			// Embedded in-process gateway — lives and dies with the
			// coordinator process, doesn't heartbeat.
			continue
		}
		if now.Sub(gw.LastHeartbeat) <= gatewayDeadThreshold {
			continue
		}
		e.log.Log(CatMeshCell, "coordinator: gateway %s DEAD (no heartbeat for %s)", gw.ID, now.Sub(gw.LastHeartbeat).Round(time.Millisecond))
		e.coord.gatewayRegistry.MarkDead(gw.ID)
		n := e.coord.sessionRoutes.RemoveByGateway(gw.ID)
		// Service framework: a gateway,service process publishes services +
		// bus subscriptions keyed on the gatewayID. Drop both and rebroadcast
		// so publishers stop dispatching at a dead peer.
		if e.coord.coordServices != nil {
			e.coord.coordServices.UnregisterByHost(gw.ID)
		}
		if e.coord.serviceEventRouter != nil {
			e.coord.serviceEventRouter.RemoveProcess(gw.ID)
			e.broadcastPeerList()
		}
		e.log.Log(CatMeshCell, "coordinator: gateway %s DEAD, cleaned up %d sessions", gw.ID, n)
	}
}

// reassignOrphanedCells takes a dead host's OwnedCells snapshot and
// dispatches fresh CellAssign messages for each cell to the highest-
// scoring surviving live host via rendezvous hashing. If no live
// hosts remain, the cells are logged as orphaned — they'll be
// reassigned when a new host registers. Local and remote hosts are
// treated identically: the rendezvous ring is the single source of
// truth for cell ownership after T2.
func (e *assignmentEngine) reassignOrphanedCells(dead *RemoteHost) {
	// cellBearingHosts excludes ServiceOnly entries — orphaned cells
	// must only be redistributed across hosts that can run cells.
	live := e.registry.cellBearingHosts()
	liveIDs := make([]string, 0, len(live))
	for _, h := range live {
		if h.State == RemoteHostLive {
			liveIDs = append(liveIDs, h.ID)
		}
	}
	if len(liveIDs) == 0 {
		e.log.Log(CatMeshCell, "coordinator: no live hosts — %d cells orphaned from %s", len(dead.OwnedCells), dead.ID)
		return
	}
	for cellID := range dead.OwnedCells {
		cellIDStr := string(cellID)
		newHost := AssignCellToHost(cellIDStr, liveIDs)
		e.log.Log(CatMeshCell, "coordinator: reassigning %s: %s (dead) -> %s", cellIDStr, dead.ID, newHost)
		e.registry.ReleaseCell(dead.ID, cellID)
		e.dispatchCellAssign(newHost, cellIDStr)
	}
	e.broadcastPeerList()
}

// onHostRegistered is called by meshControlServer.Control after it
// inserts a newly-registered host into the registry. Starts or extends
// the settle-window deadline. Before the first pass, runSettleLoop runs
// placeOrphanedCells once the deadline elapses. After it, the
// registration schedules one more orphan pass on the same debounce, so
// the registering host's CellReady re-announcements (sent right behind
// RegisterHost) land in the registry before the pass decides which
// cells are orphaned.
func (e *assignmentEngine) onHostRegistered(host *RemoteHost) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	window := e.coord.cfg.SettleWindow
	e.settleDeadline = now.Add(window)
	switch {
	case !e.firstRegistered:
		e.firstRegistered = true
		e.log.Log(CatMeshCell, "coordinator: first host %s registered, settle window %s", host.ID, window)
	case e.settled:
		e.orphanPassPending = true
		e.log.Log(CatMeshCell,
			"coordinator: host %s registered post-settle, orphan assignment pass in %s (live cells stay with their owners)",
			host.ID, window)
	}
}

// runSettleLoop is the background goroutine that polls the settle
// deadline. Simpler than a resettable timer. The wake-up cadence
// scales with the configured settle window so short test-mode
// settings (e.g. 50ms) aren't masked by a coarse poll.
func (e *assignmentEngine) runSettleLoop(ctx context.Context) {
	period := e.coord.cfg.SettleWindow / 4
	if period < 10*time.Millisecond {
		period = 10 * time.Millisecond
	}
	if period > 200*time.Millisecond {
		period = 200 * time.Millisecond
	}
	tick := time.NewTicker(period)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if reason, ok := e.duePass(time.Now()); ok {
				e.placeOrphanedCells(reason)
			}
		}
	}
}

// duePass reports whether an assignment pass is due at now and why: the
// first pass once the settle window closes, then one per post-settle
// registration burst.
func (e *assignmentEngine) duePass(now time.Time) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.firstRegistered || now.Before(e.settleDeadline) {
		return "", false
	}
	switch {
	case !e.settled:
		e.settled = true
		return "settle window closed", true
	case e.orphanPassPending:
		e.orphanPassPending = false
		return "post-settle registration", true
	}
	return "", false
}

// placeOrphanedCells is the assignment engine's placement pass. It
// enumerates the known cell set (quadtree-aware — split children and
// merge survivors come from the ownership maps), keeps every cell that
// has a live owner where it is, and assigns each orphaned cell (no owner,
// or an owner that is Dead or no longer registered) to a live host by
// locality-biased rendezvous, dispatching NetIDRangeGrant + CellAssign.
//
// It never sends CellRelease. Moving a live cell is a migrate, and every
// migrate runs through a commit plan: load-driven moves belong to the
// rebalance loop (rebalance.go), which calls BeginMigrate. A cold release
// and assign here would shut the cell down on its owner and start it
// empty elsewhere.
//
// Local and remote hosts participate on equal footing: the rendezvous
// ring picks the owner of an orphan regardless of whether a host is
// in-process or remote.
func (e *assignmentEngine) placeOrphanedCells(reason string) {
	// cellBearingHosts excludes ServiceOnly entries — service-only
	// processes (--mode=service alone) lack the executor/systemDefs/VCM
	// needed to run a cell, so they MUST NOT receive CellAssign.
	liveIDs := make([]string, 0)
	for _, h := range e.registry.cellBearingHosts() {
		// Include Registered hosts too — they become Live on first
		// Heartbeat, but we want to start assigning cells immediately
		// so the node can receive CellAssign and start its game loop.
		if h.State == RemoteHostRegistered || h.State == RemoteHostLive {
			liveIDs = append(liveIDs, h.ID)
		}
	}
	if len(liveIDs) == 0 {
		e.log.Log(CatMeshCell, "coordinator: assignment pass (%s) skipped — no live hosts", reason)
		return
	}
	sort.Strings(liveIDs)

	// Ownership snapshot. A registry claim counts as live while its host
	// is Registered, Live or Leaving (a Leaving host still runs its cells
	// until its drain migrates them). Post-snapshot mutations are fine:
	// a cell that gains a live owner between here and dispatch is
	// rejected by the CellReady arbitration in handleHostControl.
	states := make(map[string]RemoteHostState)
	liveOwner := make(map[MeshCellID]string)
	deadOwners := make(map[MeshCellID][]string)
	for _, h := range e.registry.LiveHosts() {
		states[h.ID] = h.State
		for cellID := range h.OwnedCells {
			if hostRunsCells(h.State) {
				liveOwner[cellID] = h.ID
			} else {
				deadOwners[cellID] = append(deadOwners[cellID], h.ID)
			}
		}
	}
	// cellToHostMap holds commit-path and in-process ownership the
	// registry may not (a host that re-registered after a stream blip has
	// an empty OwnedCells until its re-announcements land). Its claim
	// counts as live when its host does.
	mapOwner := make(map[MeshCellID]string)
	e.coord.Control.mu.RLock()
	for k, v := range e.coord.Control.cellToHostMap {
		mapOwner[k] = v
	}
	e.coord.Control.mu.RUnlock()
	for k, v := range mapOwner {
		if _, ok := liveOwner[k]; !ok && hostRunsCells(states[v]) {
			liveOwner[k] = v
		}
	}

	cells := e.enumerateCells()
	sort.Strings(cells)
	orphans := make([]string, 0, len(cells))
	kept := 0
	for _, id := range cells {
		if owner, ok := liveOwner[MeshCellID(id)]; ok {
			kept++
			e.log.Log(CatMeshCell, "coordinator: assignment (%s): keep %s on %s — live owner (%s)",
				reason, id, owner, states[owner])
			continue
		}
		orphans = append(orphans, id)
	}

	neighborsOf := func(cellIDStr string) []string {
		cid, err := ParseCellID(cellIDStr)
		if err != nil {
			return nil
		}
		out := make([]string, 0, 8)
		for _, n := range cid.Neighbors() {
			out = append(out, string(n.MeshID()))
		}
		return out
	}
	// Only live owners pull an orphan toward them; a dead neighbour's
	// host is not a placement candidate anyway.
	cellOwner := func(cellIDStr string) string {
		return liveOwner[MeshCellID(cellIDStr)]
	}
	assignments := AssignCellsAcrossHostsWithLocality(orphans, liveIDs, neighborsOf, cellOwner)

	e.log.Log(CatMeshCell, "coordinator: assignment pass (%s) — %d cells: %d kept on live owners, %d orphaned, %d live hosts",
		reason, len(cells), kept, len(orphans), len(liveIDs))
	for _, id := range orphans {
		key := MeshCellID(id)
		hostID := assignments[id]
		why := "no owner"
		if dead := deadOwners[key]; len(dead) > 0 {
			why = "owner " + strings.Join(dead, ",") + " is dead"
			// Bookkeeping only: the dead host has no stream to release on.
			for _, d := range dead {
				e.registry.ReleaseCell(d, key)
			}
		} else if owner, ok := mapOwner[key]; ok && owner != "" {
			if st, known := states[owner]; known {
				why = "owner " + owner + " is " + st.String()
			} else {
				why = "owner " + owner + " is not registered"
			}
		}
		e.log.Log(CatMeshCell, "coordinator: assignment (%s): place %s on %s — orphaned (%s)", reason, id, hostID, why)
		e.dispatchCellAssign(hostID, id)
	}
	e.broadcastPeerList()
}

// hostRunsCells reports whether a host in state s is still running the
// cells it owns. Dead and unknown hosts are not; their cells are orphans.
func hostRunsCells(s RemoteHostState) bool {
	return s == RemoteHostRegistered || s == RemoteHostLive || s == RemoteHostLeaving
}

// enumerateCells returns the list of cell string IDs that the
// assignment pass should operate over. The authoritative source is the
// coordinator's cellToHostMap — it reflects the live quadtree including
// any split children and merge survivors committed since the last
// pass. For cold start (before any cells have been committed into
// the map) we fall back to the configured depth-0 grid so the very
// first assignment pass has something to hand out.
func (e *assignmentEngine) enumerateCells() []string {
	var cells []string
	if e.coord.Control != nil {
		e.coord.Control.AllOwnedCells(func(id, _ string) bool {
			cells = append(cells, id)
			return true
		})
	} else {
		// Fallback for minimal test fixtures that wire cellToHostMap without
		// a hostRegistry.
		e.coord.Control.mu.RLock()
		for id := range e.coord.Control.cellToHostMap {
			cells = append(cells, string(id))
		}
		e.coord.Control.mu.RUnlock()
	}
	if len(cells) > 0 {
		return cells
	}

	// Cold-start fallback: no committed cells yet — enumerate the
	// configured depth-0 grid so the first pass can assign something.
	cells = make([]string, 0, int(e.coord.cfg.CellsX)*int(e.coord.cfg.CellsY))
	for sy := uint32(0); sy < e.coord.cfg.CellsY; sy++ {
		for sx := uint32(0); sx < e.coord.cfg.CellsX; sx++ {
			cells = append(cells, string(CellID{X: int32(sx), Y: int32(sy)}.MeshID()))
		}
	}
	return cells
}

// dispatchCellAssign sends NetIDRangeGrant + CellAssign to the target
// host via the control server. Updates the registry if both sends
// succeed. A partial failure (range grant sent but assign failed)
// leaves the host with an unused range — acceptable in S4.
func (e *assignmentEngine) dispatchCellAssign(hostID, cellID string) {
	// NetIDRangeGrant carries the next slice of ID space. 10M IDs per
	// grant (netIDRangeSize) is plenty for normal operation; a host
	// would need ~500k entity spawns to exhaust one grant.
	e.mu.Lock()
	if e.nextNetIDStart == 0 {
		e.nextNetIDStart = e.coord.netIDAlloc.Allocate()
	}
	start := e.nextNetIDStart
	e.nextNetIDStart += netIDRangeSize
	e.mu.Unlock()

	grant := &meshpb.CoordMessage{
		CoordEpoch: e.coord.coordEpoch,
		Msg: &meshpb.CoordMessage_NetidRange{
			NetidRange: &meshpb.NetIDRangeGrant{
				HostId: hostID,
				Start:  start,
				Count:  netIDRangeSize,
			},
		},
	}
	if err := e.ctrl.sendCoordMessageToHost(hostID, grant); err != nil {
		e.log.Log(CatMeshCell, "coordinator: NetIDRangeGrant to %s failed: %v", hostID, err)
		return
	}

	assign := &meshpb.CoordMessage{
		CoordEpoch: e.coord.coordEpoch,
		Msg: &meshpb.CoordMessage_CellAssign{
			CellAssign: &meshpb.CellAssign{CellId: cellID},
		},
	}
	if err := e.ctrl.sendCoordMessageToHost(hostID, assign); err != nil {
		e.log.Log(CatMeshCell, "coordinator: CellAssign %s -> %s failed: %v", cellID, hostID, err)
		return
	}

	if err := e.registry.AssignCell(hostID, MeshCellID(cellID)); err != nil {
		e.log.Log(CatMeshCell, "coordinator: AssignCell bookkeeping failed: %v", err)
	}
	e.log.Log(CatMeshCell, "coordinator: assigned %s -> %s (epoch=%d)", cellID, hostID, e.coord.coordEpoch)
}

// buildPeerList constructs a CoordMessage_PeerList from the current
// HostRegistry snapshot. Called by broadcastPeerList after assignment passes
// and by the control server for one-shot targeted sends.
func (e *assignmentEngine) buildPeerList() *meshpb.CoordMessage {
	live := e.registry.LiveHosts()
	hostRecs := make([]*meshpb.HostRecord, 0, len(live))
	for _, h := range live {
		if h.State != RemoteHostLive && h.State != RemoteHostRegistered {
			continue
		}
		hostRecs = append(hostRecs, &meshpb.HostRecord{
			HostId:      h.ID,
			GrpcAddr:    h.GrpcAddr,
			HasPlayerDb: h.HasPlayerDB,
		})
	}
	ownership := make([]*meshpb.CellOwnership, 0)
	for _, h := range live {
		for cellID := range h.OwnedCells {
			ownership = append(ownership, &meshpb.CellOwnership{
				CellId: string(cellID),
				HostId: h.ID,
			})
		}
	}
	// Include registered and live gateway records so nodes can open MeshData
	// streams back to gateways. We include RemoteGatewayRegistered (before the
	// first heartbeat) as well as RemoteGatewayLive so nodes learn about the
	// gateway immediately on registration, not only after the first heartbeat.
	var gwRecs []*meshpb.GatewayRecord
	if e.coord.gatewayRegistry != nil {
		for _, gw := range e.coord.gatewayRegistry.LiveGateways() {
			if gw.State != RemoteGatewayLive && gw.State != RemoteGatewayRegistered {
				continue
			}
			if gw.GRPCAddr == "" {
				continue
			}
			gwRecs = append(gwRecs, &meshpb.GatewayRecord{
				GatewayId: gw.ID,
				GrpcAddr:  gw.GRPCAddr,
			})
		}
	}
	var svcRecs []*meshpb.ServiceRecord
	if e.coord.coordServices != nil {
		for _, inst := range e.coord.coordServices.Snapshot() {
			svcRecs = append(svcRecs, &meshpb.ServiceRecord{
				Kind:       inst.Kind,
				InstanceId: inst.InstanceID,
				HostId:     inst.HostID,
				OpCodes:    append([]uint32(nil), inst.OpCodes...),
			})
		}
	}
	var eventRouting map[string]*meshpb.ProcessList
	if e.coord.serviceEventRouter != nil {
		snap := e.coord.serviceEventRouter.Snapshot()
		eventRouting = make(map[string]*meshpb.ProcessList, len(snap))
		for typeName, procs := range snap {
			eventRouting[typeName] = &meshpb.ProcessList{ProcessIds: procs}
		}
	}
	return &meshpb.CoordMessage{
		CoordEpoch: e.coord.coordEpoch,
		Msg: &meshpb.CoordMessage_PeerList{
			PeerList: &meshpb.PeerList{
				Hosts:        hostRecs,
				Cells:        ownership,
				Gateways:     gwRecs,
				Services:     svcRecs,
				EventRouting: eventRouting,
			},
		},
	}
}

// broadcastPeerList sends the current PeerList to every registered
// host. Called after placeOrphanedCells() and after reassignOrphanedCells()
// so every node has a fresh peer roster + cell ownership view.
func (e *assignmentEngine) broadcastPeerList() {
	// Serialize against concurrent callers (assignment pass, service-change,
	// commit paths, etc.). See broadcastMu's docstring for why.
	e.broadcastMu.Lock()
	defer e.broadcastMu.Unlock()

	msg := e.buildPeerList()
	live := e.registry.LiveHosts()
	sent := 0
	for _, h := range live {
		if h.State != RemoteHostLive && h.State != RemoteHostRegistered {
			continue
		}
		if err := e.ctrl.sendCoordMessageToHost(h.ID, msg); err != nil {
			e.log.Log(CatMeshCell, "coordinator: PeerList to %s failed: %v", h.ID, err)
			continue
		}
		sent++
	}
	e.log.Log(CatMeshCell, "coordinator: broadcast PeerList to %d host(s) (%d hosts, %d cells)",
		sent, len(msg.GetPeerList().GetHosts()), len(msg.GetPeerList().GetCells()))

	// Reconcile the in-process gateway's outbound peer set. Standalone
	// gateways learn about peers via the CoordMessage broadcast on their
	// MeshControl stream; an embedded gateway shares the coordinator
	// process so there's no control stream to receive on — we call
	// reconcileRemotePeers directly with the same PeerList we just built.
	// The call is a no-op when gateway.hostNetwork is nil (classic
	// `all` preset with local cells needs no outbound mesh peers).
	if e.coord.gateway != nil {
		e.coord.gateway.reconcileRemotePeers(msg.GetPeerList())
	}

	// Service framework: refresh the in-process routing index from the
	// freshly-built PeerList so colocated gateways and any in-process
	// hosts see the latest service roster without waiting for a wire-
	// level broadcast (which the coordinator process doesn't receive).
	e.coord.applyServicesToRoutingIndex(msg.GetPeerList().GetServices())

	// Same path the wire receivers take in mesh_control_client.applyPeerList:
	// the coord process must also see its own routing table so locally-hosted
	// services can publish through the bus to remote subscribers.
	if e.coord.bus != nil && msg.GetPeerList() != nil {
		table := make(map[string][]string, len(msg.GetPeerList().GetEventRouting()))
		for typeName, procs := range msg.GetPeerList().GetEventRouting() {
			table[typeName] = append([]string(nil), procs.GetProcessIds()...)
		}
		e.coord.bus.SetRoutingCache(table)
	}

	// Also broadcast to all registered/live gateways so their cached topology stays fresh.
	if e.coord.gatewayRegistry != nil {
		gwSent := 0
		for _, gw := range e.coord.gatewayRegistry.LiveGateways() {
			if gw.State != RemoteGatewayLive && gw.State != RemoteGatewayRegistered {
				continue
			}
			if err := e.ctrl.sendCoordMessageToGateway(gw.ID, msg); err != nil {
				e.log.Log(CatMeshCell, "coordinator: PeerList to gateway %s failed: %v", gw.ID, err)
				continue
			}
			gwSent++
		}
		if gwSent > 0 {
			e.log.Log(CatMeshCell, "coordinator: broadcast PeerList to %d gateway(s)", gwSent)
		}
	}
}

// dispatchCellRelease tells a host to stop owning the given cell.
// Used during reassignment (the same cell moves from host A to host B).
func (e *assignmentEngine) dispatchCellRelease(hostID, cellID string) {
	rel := &meshpb.CoordMessage{
		CoordEpoch: e.coord.coordEpoch,
		Msg: &meshpb.CoordMessage_CellRelease{
			CellRelease: &meshpb.CellRelease{CellId: cellID},
		},
	}
	if err := e.ctrl.sendCoordMessageToHost(hostID, rel); err != nil {
		e.log.Log(CatMeshCell, "coordinator: CellRelease %s -> %s failed: %v", cellID, hostID, err)
		return
	}
	e.registry.ReleaseCell(hostID, MeshCellID(cellID))
	e.log.Log(CatMeshCell, "coordinator: released %s from %s", cellID, hostID)
}
