package universe

import (
	"fmt"
	"sync"

	meshpb "github.com/mmokit/mmokit/gen/go/meshpb"
	"github.com/mmokit/mmokit/pkg/coords"
	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/metrics"
)

// meshBridge is every cell's Bridge: it sends each message for another cell
// as a MeshFrame over its host's network (HostNetwork), and the receiving
// host's routeInboundFrame delivers it, whichever process the destination
// runs in. A destination on this host is reached over the host's self link
// (HostNetwork.self), one on another host over the host's transport to it;
// the topology snapshot (ControlPlane.OwnerOf) says which. There is no
// in-process shortcut: an `all` process and a remote host route their own
// cells' traffic the same way (MOD-2.7).
//
// Same-host sends are lossy on the self link and retained by the sender when
// it refuses them (retainedSends, flushed at the next PreTick), so none blocks
// the loop. Cross-host sends keep the transport's own classes: border frames
// lossy, the rest reliable.
type meshBridge struct {
	cell  *Cell
	coord *Process
	host  *Host
	net   *HostNetwork

	borderMu         sync.Mutex
	borderDispatcher *BorderDispatcher
	handoffDriver    *HandoffDriver

	// retained holds what this cell sent to a cell on its own host that the
	// self link's queue refused (MOD-0.22). Owned by the cell's loop
	// goroutine; see retainedSends.
	retained retainedSends
}

// newMeshBridge builds the bridge for cell, which runs on host. host.Network
// must already exist with its self link open (Process.openHostNetwork).
func newMeshBridge(cell *Cell, coord *Process, host *Host) *meshBridge {
	if host == nil || host.Network == nil || host.Network.self == nil {
		panic(fmt.Sprintf("universe: cell %s created on a host without a mesh network and self link", cell.MeshID()))
	}
	b := &meshBridge{cell: cell, coord: coord, host: host, net: host.Network}
	b.retained = retainedSends{
		log:     cell.Log,
		label:   func() string { return string(cell.MeshID()) },
		self:    cell,
		deliver: b.sendSameHost,
	}
	return b
}

// destHost returns the host that owns destCellID in this process's topology
// snapshot, or "" when no host does.
func (b *meshBridge) destHost(destCellID MeshCellID) string {
	h, _ := b.coord.Control.OwnerOf(destCellID)
	return h
}

// isLocal reports whether destHost is this cell's host. An unknown owner
// counts as local: the destination is then looked up in this process's cell
// registry, which does not have it, and the send fails as it would for a
// cell that just left.
func (b *meshBridge) isLocal(destHost string) bool {
	return destHost == "" || destHost == b.host.ID
}

// sendSameHost queues msg for dest on the self link without blocking and
// reports whether the link took it; it is retainedSends' deliver hook. A
// handoff stays addressed to addr, the ID it was sent to: if dest has been
// renamed since, the receiving host finds no cell there and drops it, as a
// retained handoff to a renamed cell must be. Anything else follows the cell
// to its current ID, as its inbox would.
func (b *meshBridge) sendSameHost(dest *Cell, addr MeshCellID, msg CellMessage) bool {
	to := addr
	if msg.Type != MsgHandoff && dest != nil {
		to = dest.MeshID()
	}
	frame, err := encodeCellMessage(msg, to)
	if err != nil {
		// Every message a bridge builds encodes; this is a bug, and retrying
		// the same message cannot fix it.
		b.cell.Log.Log(CatMeshMsg, "[%s] mesh encode %v -> %s failed, dropping: %v", b.cell.MeshID(), msg.Type, to, err)
		return true
	}
	return b.net.SendLossy(b.host.ID, frame)
}

// sendOtherHost encodes msg for destCellID and sends it to destHost over the
// host's transport. reliable=true waits for the write (bounded by the
// transport's send deadline); reliable=false is fire-and-forget,
// drop-on-full. Reports whether the transport took it.
func (b *meshBridge) sendOtherHost(destHost string, destCellID MeshCellID, msg CellMessage, reliable bool) bool {
	frame, err := encodeCellMessage(msg, destCellID)
	if err != nil {
		b.cell.Log.Log(CatMeshGrpc, "[%s] mesh encode %v -> %s failed: %v", b.cell.MeshID(), msg.Type, destCellID, err)
		return false
	}
	if reliable {
		if err := b.net.SendReliable(destHost, frame); err != nil {
			b.cell.Log.Log(CatMeshGrpc, "[%s] reliable send to host=%s failed: %v", b.cell.MeshID(), destHost, err)
			return false
		}
		b.cell.Log.Log(CatMeshGrpc, "[%s] reliable -> host=%s cell=%s type=%v", b.cell.MeshID(), destHost, destCellID, msg.Type)
		return true
	}
	if !b.net.SendLossy(destHost, frame) {
		b.cell.Log.Log(CatMeshGrpc, "[%s] lossy drop to host=%s (%v)", b.cell.MeshID(), destHost, msg.Type)
		return false
	}
	b.cell.Log.Log(CatMeshGrpc, "[%s] lossy -> host=%s cell=%s type=%v", b.cell.MeshID(), destHost, destCellID, msg.Type)
	return true
}

// PreTick first hands destinations what this cell retained for them last
// tick, so a neighbour that has drained since gets it before anything this
// tick sends, then drains this cell's own inbox.
func (b *meshBridge) PreTick() {
	b.retained.flush()
	b.cell.DrainInbox()
}

func (b *meshBridge) PostSystems() {
	borderDispatcher := b.ensureBorderDispatcher()
	b.ensureHandoffDriver()
	// Cluster-coherent tick index for hard-cut handoff CommitTick
	// arithmetic. Both source (HandoffDriver.Tick) and destination
	// (Cell.drainPendingPromotes) derive commit ticks from this shared
	// axis so a CommitTick value commutes across asynchronously-ticking
	// cells. Falls back to local engine tick when the cluster clock is
	// missing (test stages without a Process wire a pre-observed
	// clock so this is normally always available).
	var clusterTick uint64
	if cc := b.cell.Stage.clusterClock; cc != nil {
		clusterTick = cc.ClusterTick(b.cell.Engine.TickIntervalMs())
	} else {
		clusterTick = uint64(b.cell.Engine.Tick)
	}
	// Drain destination-side promotes FIRST so the promoted entity is
	// included in this tick's outbound border frame and outbound client
	// replication — the first authoritative sample from the new owner.
	b.cell.drainPendingPromotes(clusterTick)
	if borderDispatcher != nil {
		borderDispatcher.Tick(clusterTick)
	}
	if b.handoffDriver != nil {
		b.handoffDriver.Tick(clusterTick)
	}
	b.cell.Stage.ExpireReplicas()
}

// ensureHandoffDriver lazily constructs the HandoffDriver on first
// PostSystems call. The driver drains the Stage crossing-event
// queue and emits Prepare+Commit messages to destination cells through
// this bridge.
func (b *meshBridge) ensureHandoffDriver() {
	if b.handoffDriver != nil {
		return
	}
	if b.cell == nil || b.cell.Stage == nil {
		return
	}
	b.handoffDriver = NewHandoffDriver(b.cell.Stage, b)
}

// ensureBorderDispatcher lazily constructs the BorderDispatcher on first
// PostSystems call, once the neighbor map is populated. It is also
// re-invoked implicitly after invalidateBorderDispatcher nils the field
// (e.g., after a cell split/merge rewires the Cell.Neighbors map).
func (b *meshBridge) ensureBorderDispatcher() *BorderDispatcher {
	if b.cell == nil || b.cell.Stage == nil {
		return nil
	}
	b.borderMu.Lock()
	cached := b.borderDispatcher
	b.borderMu.Unlock()
	if cached != nil {
		return cached
	}

	// Neighbors is owned by Process.mu. Take locks in the repository-wide
	// Process-before-child order also used by reconcileCellNeighbors, then
	// build/install one immutable dispatcher snapshot. If topology changes
	// immediately afterward, invalidation clears the cached pointer while this
	// tick may safely finish using the returned snapshot.
	b.coord.mu.RLock()
	defer b.coord.mu.RUnlock()
	b.borderMu.Lock()
	defer b.borderMu.Unlock()
	if b.borderDispatcher != nil {
		return b.borderDispatcher
	}
	neighbors := b.cell.Neighbors
	if len(neighbors) == 0 {
		return nil
	}
	viewers := make(map[string]*CellViewer, len(neighbors))
	baseCellSize := b.coord.CellSize()
	for destID, destCell := range neighbors {
		destStr := string(destID)
		if destCell == nil {
			continue
		}
		dx, dy := CellDirection(b.cell.CellID(), destCell.CellID(), baseCellSize)
		bx, by := neighborBoundaryMidpoint(b.cell.CellID(), dx, dy, baseCellSize)
		nv := NewCellViewer(MeshCellID(destStr), CellViewerID(destStr), bx, by, nil, b.cell, destCell, baseCellSize)
		nv.SetDirection(dx, dy)
		viewers[destStr] = nv
	}
	b.borderDispatcher = NewBorderDispatcher(b.cell.Stage, viewers)
	return b.borderDispatcher
}

// HandoffDriver returns the lazily-constructed HandoffDriver for this
// bridge, or nil if it has not yet been created.
func (b *meshBridge) HandoffDriver() *HandoffDriver {
	return b.handoffDriver
}

// invalidateBorderDispatcher drops the cached dispatcher and its
// CellViewer set so the next PostSystems tick will rebuild them from
// the current Cell.Neighbors map. Called by the coordinator after
// cell split/merge topology changes rewire neighbor relationships.
// Without this call, the cached viewers would keep pointing at stale
// neighbors and miss newly-split siblings.
func (b *meshBridge) invalidateBorderDispatcher() {
	b.borderMu.Lock()
	b.borderDispatcher = nil
	b.borderMu.Unlock()
}

// neighborBoundaryMidpoint computes the world-space midpoint of the shared
// edge between a cell and its neighbor in direction (dx, dy).
func neighborBoundaryMidpoint(cell CellID, dx, dy int32, baseCellSize float32) (float32, float32) {
	minX, minY, maxX, maxY := cell.WorldBounds(baseCellSize)
	cx := (minX + maxX) / 2
	cy := (minY + maxY) / 2
	halfW := (maxX - minX) / 2
	halfH := (maxY - minY) / 2
	return cx + float32(dx)*halfW, cy + float32(dy)*halfH
}

// CellOwnerAtPos returns the cell whose bounds contain the world point, from
// the published topology: lock-free and allocation-free, since BoundarySystem
// calls it on the cell loop for every entity outside its cell. The snapshot
// covers every cell in the cluster, local or learned from PeerList, so a
// multi-process handoff resolves its remote destination the same way.
func (b *meshBridge) CellOwnerAtPos(worldX, worldY float32) string {
	cell, _ := b.coord.Control.topology().CellAt(worldX, worldY, b.coord.CellSize())
	return cell.Mesh
}

// OnPlayerTransfer tells the coordinator that the player on connID now plays
// in destCellID, as a PlayerMigrated over this host's MeshControl stream,
// whether destCellID is on this host or another. The coordinator advances
// the session's route and epoch, re-registers the session on the
// destination host's VirtualConnManager (SessionRegister) and switches the
// gateway's upstream (UpstreamSwitch), each over MeshControl
// (Process.notifyPlayerMigrated). Without the same-host notification the
// coordinator would keep routing the player to the old cell, and a later
// split, merge or migrate of the new cell would not find the session to
// remap.
func (b *meshBridge) OnPlayerTransfer(connID uint32, destCellID MeshCellID) {
	b.notifyPlayerMigrated(connID, b.destHost(destCellID), destCellID)
	b.cell.Log.Log(CatMeshTransfer, "[%s] player transfer: conn=%d -> %s", b.cell.MeshID(), connID, destCellID)
}

// notifyPlayerMigrated sends PlayerMigrated for the session on the host-local
// connID, keyed by its gateway session (the host's VirtualConnManager maps
// one to the other), over this host's MeshControl stream.
func (b *meshBridge) notifyPlayerMigrated(connID uint32, destHost string, destCellID MeshCellID) {
	vcm := b.host.vcm
	if vcm == nil {
		// A host no gateway reaches has no player sessions to route.
		b.cell.Log.Log(CatMeshMsg, "[%s] no VirtualConnManager on host %s, skipping PlayerMigrated for conn=%d", b.cell.MeshID(), b.host.ID, connID)
		return
	}
	key, ok := vcm.LookupByLocal(connID)
	if !ok {
		b.cell.Log.Log(CatMeshMsg, "[%s] no VCM session for localID=%d, skipping PlayerMigrated", b.cell.MeshID(), connID)
		return
	}
	if b.host.control == nil {
		b.cell.Log.Log(CatMeshMsg, "[%s] host %s has no MeshControl stream, skipping PlayerMigrated for conn=%d", b.cell.MeshID(), b.host.ID, connID)
		return
	}
	if err := b.host.control.send(&meshpb.HostMessage{
		Msg: &meshpb.HostMessage_PlayerMigrated{
			PlayerMigrated: &meshpb.PlayerMigrated{
				GatewayId:  key.GatewayID,
				ConnId:     key.ConnID, // gateway-side connID, not host-local
				FromHostId: b.host.ID,
				ToHostId:   destHost,
				ToCellId:   string(destCellID),
			},
		},
	}); err != nil {
		b.cell.Log.Log(CatMeshMsg,
			"[%s] PlayerMigrated send failed for conn=%d dest=%s: %v",
			b.cell.MeshID(), connID, destCellID, err)
	}
}

// RequestRespawn resolves the player's respawn location, and, when that is
// another cell, notifies the coordinator as a boundary handoff does
// (notifyPlayerMigrated) and sends the destination a spawn transfer. Only a
// cell on this host can take it: the spawn transfer carries the host-local
// connID.
func (b *meshBridge) RequestRespawn(connID uint32, username string) {
	b.cell.Log.Log(CatMeshMsg, "[%s] requesting respawn: conn=%d user=%s", b.cell.MeshID(), connID, username)
	b.coord.mu.RLock()
	resolver := b.coord.spawnResolver
	b.coord.mu.RUnlock()

	// A cross-cell respawn creates a fresh replication source. Carry N+1 to
	// the destination while leaving the source session pinned at N. Same-cell
	// respawns keep the existing stream because the cell's ReplicationSystem
	// and its per-viewer sequence continue.
	streamGeneration := uint32(0)
	if sourceSession := b.cell.Engine.Players.ByConnID(connID); sourceSession != nil {
		streamGeneration = sourceSession.StreamGeneration
	}

	var loc coords.Location
	if resolver != nil {
		// Respawn: we don't have UserID at this layer (the cell bridge takes
		// only connID + username). The resolver still gets a session with the
		// fields available; games that need UserID for respawn should add it
		// at a higher level.
		session := &engine.PlayerSession{ConnID: connID, Username: username}
		loc = resolver(session)
	} else {
		loc = defaultSpawnLocation(b.coord.CellSize())
	}

	targetCellID := b.coord.CellAtPosition(loc.X, loc.Y)
	if targetCellID == "" {
		b.cell.Log.Log(CatMeshMsg,
			"[%s] respawn rejected: location (%f,%f) outside world bounds (user=%s)",
			b.cell.MeshID(), loc.X, loc.Y, username)
		return
	}
	dest := b.coord.CellByID(MeshCellID(targetCellID))
	if dest == nil {
		b.cell.Log.Log(CatMeshMsg,
			"[%s] respawn rejected: cell %s is not on this host (user=%s)",
			b.cell.MeshID(), targetCellID, username)
		return
	}
	targetMeshID := MeshCellID(targetCellID)
	if targetMeshID != b.cell.MeshID() {
		streamGeneration++
		b.notifyPlayerMigrated(connID, b.host.ID, targetMeshID)
	}
	// Never refused for depth; dropped only if dest's loop has stopped, in
	// which case the player was bound for a cell that cannot spawn it.
	if b.retained.send(dest, targetMeshID, CellMessage{
		Type:       MsgSpawnTransfer,
		FromCellID: b.cell.MeshID(),
		Spawn: &SpawnTransfer{
			ConnID:           connID,
			Username:         username,
			StreamGeneration: streamGeneration,
			SpawnLocation:    loc,
		},
	}, retainControl) == sendDropped {
		b.cell.Log.Log(CatMeshMsg, "[%s] respawn LOST: cell %s stopped with its inbox full (conn=%d user=%s)",
			b.cell.MeshID(), targetMeshID, connID, username)
	}
}

// SendAction sends a cross-cell action to the cell that owns its target.
func (b *meshBridge) SendAction(targetCellID MeshCellID, action *CrossCellAction) {
	b.cell.Log.Log(CatMeshAction, "[%s] sending action type=%d targetNetID=%d -> %s", b.cell.MeshID(), action.Type, action.TargetNetID, targetCellID)
	msg := CellMessage{
		Type:       MsgCrossCellAction,
		FromCellID: b.cell.MeshID(),
		Action:     action,
	}
	if destHost := b.destHost(targetCellID); !b.isLocal(destHost) {
		b.sendOtherHost(destHost, targetCellID, msg, true)
		return
	}
	dest := b.coord.CellByID(targetCellID)
	if dest == nil {
		return
	}
	if b.retained.send(dest, targetCellID, msg, retainLossy) == sendRefused {
		metrics.InterCell().RecordDropped(metrics.RetainedDropOverflow, 1)
		b.cell.Log.Log(CatMeshAction, "[%s] action DROPPED: %d message(s) already retained for %s (type=%d targetNetID=%d)",
			b.cell.MeshID(), retainedLossyCap, targetCellID, action.Type, action.TargetNetID)
	}
}

// SendBorderFrame wraps an encoded replication.Frame in a CellMessage and
// sends it lossy: dropped when the link's queue is full, and the 30-tick
// forced resync recovers the receiver. It is addressed by ID alone, never
// retained: the receiving host resolves the cell, and drops a frame for one
// it no longer has.
func (b *meshBridge) SendBorderFrame(destCellID, fromCellID MeshCellID, encoded []byte) {
	msg := CellMessage{
		Type:        MsgBorderFrame,
		FromCellID:  fromCellID,
		BorderFrame: encoded,
	}
	if destHost := b.destHost(destCellID); !b.isLocal(destHost) {
		b.sendOtherHost(destHost, destCellID, msg, false)
		return
	}
	b.sendSameHost(nil, destCellID, msg) // lossy: the next frame supersedes a dropped one
}

// SendHandoff sends a hard-cut authority-transfer payload. See the Bridge
// interface for the false-return semantics: a false return must NOT demote
// the source entity. A true return means only that the send was queued;
// destination acceptance arrives separately as MsgHandoffAccepted and is
// what arms the source's demote.
func (b *meshBridge) SendHandoff(destCellID MeshCellID, payload *HandoffPayload) bool {
	b.cell.Log.Log(CatMeshTransfer, "[%s] sending handoff: netID=%d -> %s epoch=%d commitTick=%d", b.cell.MeshID(), payload.NetID, destCellID, payload.Epoch, payload.CommitTick)
	msg := CellMessage{
		Type:       MsgHandoff,
		FromCellID: b.cell.MeshID(),
		Handoff:    payload,
	}
	if destHost := b.destHost(destCellID); !b.isLocal(destHost) {
		return b.sendOtherHost(destHost, destCellID, msg, true)
	}
	dest := b.coord.CellByID(destCellID)
	if dest == nil {
		// The caller abandons this handoff on false. Withdraw any copy still
		// retained for the cell that left, or it could be accepted after the
		// source stopped tracking it (two Live slots).
		purged := b.retained.purgeHandoffs(payload.NetID)
		b.cell.Log.Log(CatMeshTransfer, "[%s] handoff dest gone: netID=%d -> %s (cell no longer on this host, source will retry next tick; withdrew %d retained copy)",
			b.cell.MeshID(), payload.NetID, destCellID, purged)
		return false
	}
	// Queued or delivered counts as sent: as on the cross-host path, only
	// MsgHandoffAccepted arms the demote. A dropped one went to a stopped or
	// faulted cell, which can never promote; the source keeps retrying until
	// the cell leaves the topology. Never refused for depth: a retry of a
	// still-queued handoff collapses onto the queued copy.
	b.retained.send(dest, destCellID, msg, retainControl)
	return true
}

// SendHandoffAccepted returns the destination's acceptance to the source
// cell.
//
// Deliberately never retained. This runs on the destination cell's loop
// (from Cell.processMessage during PreTick) and targets the source cell; a
// false return is safe in both directions: the destination skips the promote
// and the source re-sends the identical Handoff after
// HandoffAcceptRetryTicks.
func (b *meshBridge) SendHandoffAccepted(destCellID MeshCellID, ack *HandoffAckPayload) bool {
	msg := CellMessage{
		Type:       MsgHandoffAccepted,
		FromCellID: b.cell.MeshID(),
		HandoffAck: ack,
	}
	if destHost := b.destHost(destCellID); !b.isLocal(destHost) {
		return b.sendOtherHost(destHost, destCellID, msg, true)
	}
	dest := b.coord.CellByID(destCellID)
	if dest == nil {
		b.cell.Log.Log(CatMeshTransfer, "[%s] handoff-ack dest gone: netID=%d -> %s (source cell deleted)",
			b.cell.MeshID(), ack.NetID, destCellID)
		return false
	}
	if b.retained.try(dest, destCellID, msg) {
		return true
	}
	b.cell.Log.Log(CatMeshTransfer, "[%s] handoff-ack refused (self link queue full): netID=%d -> %s (source will retry the handoff)",
		b.cell.MeshID(), ack.NetID, destCellID)
	return false
}

// SendForwardInput forwards a player input frame to the new owner cell.
func (b *meshBridge) SendForwardInput(destCellID MeshCellID, payload *ForwardInputPayload) bool {
	if destHost := b.destHost(destCellID); !b.isLocal(destHost) {
		return b.forwardInputToOtherHost(destHost, destCellID, payload)
	}
	dest := b.coord.CellByID(destCellID)
	if dest == nil {
		return false
	}
	// At the destination's cap, false: the HandoffDriver keeps the frame in
	// its backlog and re-sends it, in order, next tick.
	return b.retained.send(dest, destCellID, CellMessage{
		Type:         MsgForwardInput,
		FromCellID:   b.cell.MeshID(),
		ForwardInput: payload,
	}, retainLossy) != sendRefused
}

// forwardInputToOtherHost re-keys a forwarded input frame by its gateway
// session and sends it to destHost. A host-local connID has no meaning on
// another host: the destination's VirtualConnManager maps the key to its own
// local connID before injecting the frame.
func (b *meshBridge) forwardInputToOtherHost(destHost string, destCellID MeshCellID, payload *ForwardInputPayload) bool {
	if b.host.vcm == nil {
		b.cell.Log.Log(CatMeshMsg, "[%s] cannot forward input cross-host without VCM: conn=%d dest=%s",
			b.cell.MeshID(), payload.ConnID, destCellID)
		return false
	}
	key, sessionEpoch, ok := b.host.vcm.LookupRouteByLocal(payload.ConnID)
	if !ok {
		b.cell.Log.Log(CatMeshMsg, "[%s] cannot resolve forwarded input session: localConn=%d dest=%s",
			b.cell.MeshID(), payload.ConnID, destCellID)
		return false
	}
	wirePayload := *payload
	wirePayload.GatewayID = key.GatewayID
	wirePayload.ConnID = key.ConnID
	wirePayload.SessionEpoch = sessionEpoch
	return b.sendOtherHost(destHost, destCellID, CellMessage{
		Type:         MsgForwardInput,
		FromCellID:   b.cell.MeshID(),
		ForwardInput: &wirePayload,
	}, true)
}

// RequiresInputForwarding reports whether source-side grace forwarding is
// needed. Cells on one host share its VirtualConnManager, so the destination
// drains the existing input queue directly; only a cross-host boundary needs
// replay.
func (b *meshBridge) RequiresInputForwarding(destCellID MeshCellID) bool {
	return !b.isLocal(b.destHost(destCellID)) && b.host.vcm != nil
}

// compile-time interface assertion
var _ Bridge = (*meshBridge)(nil)
