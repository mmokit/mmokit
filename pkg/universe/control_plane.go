package universe

import (
	"maps"
	stdnet "net"
	"sync"
	"sync/atomic"

	"google.golang.org/grpc"

	"github.com/mmokit/mmokit/internal/topo"
	"github.com/mmokit/mmokit/pkg/logger"
)

// ControlPlane holds the state belonging to the RoleCoordinator role.
// Always present on every Process. Fields migrate here from Process
// across Phases 1-8 of the role-separation refactor.
type ControlPlane struct {
	log *logger.Logger

	// process is the back-reference to the containing Process. Set in
	// New() right after ControlPlane is constructed. Used to read
	// Process-owned shared state (coordEpoch, Hosts map) without a
	// per-field bridge ref.
	process *Process

	// mu guards cellToHostMap and is the one lock topology writers hold:
	// every ownership write and every publication to topo happens under it,
	// so publishes are serialized and each reflects the writes before it.
	// Readers never take it; they Load the published snapshot.
	//
	// Lock ordering: when both Process.mu and Control.mu must be held,
	// always acquire Process.mu first, then Control.mu. A publish reads
	// hostRegistry under Control.mu, so HostRegistry.mu nests inside it and
	// is never held while taking Control.mu.
	mu sync.RWMutex

	// cellToHostMap maps each cell's mesh-form ID (e.g. "cell_0_0") to its
	// current host. Authoritative for this Process's view of cell
	// ownership. Populated by Build() for local cells, applyPeerList for
	// remote cells, and commit paths for split/merge/migrate deltas.
	cellToHostMap map[MeshCellID]string

	hostRegistry    *HostRegistry
	gatewayRegistry *GatewayRegistry

	controlServer     *meshControlServer
	controlGrpcServer *grpc.Server
	controlListener   stdnet.Listener

	controlClient *meshControlClient

	assignmentEngine *assignmentEngine

	// Pending host-op acks. Keyed by req_id. Populated by remote
	// hostOps.ReleaseCell / StartCell / RenameCell; drained by the
	// meshControlServer's handleHostControl when HostOpAck arrives.
	pendingOps   sync.Map      // map[uint64]chan hostOpResult
	nextHostOpID atomic.Uint64 // monotonic ID allocator (1-based; 0 = no-ack sentinel)

	// topo is this process's published topology: every cell it knows of,
	// its owner, and its neighbours. Written only by publishTopologyLocked;
	// read lock-free through topology().
	topo topo.View

	// onPublish, when set, sees every snapshot publishTopologyLocked
	// publishes. Test hook, guarded by mu like the publish itself; nil in
	// production.
	onPublish func(*topo.Snapshot)
}

func newControlPlane(log *logger.Logger) *ControlPlane {
	return &ControlPlane{log: log, cellToHostMap: make(map[MeshCellID]string)}
}

// mappedCellHosts returns a copy of cellToHostMap, the commit-path and
// PeerList ownership without hostRegistry's merge, taken under Control.mu
// for reading. Callers may hold Process.mu (the package order) but not
// Control.mu. Readers that want merged ownership use the published snapshot
// instead (OwnerOf, AllOwnedCells).
func (c *ControlPlane) mappedCellHosts() map[MeshCellID]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return maps.Clone(c.cellToHostMap)
}

// topology returns the current topology snapshot. Lock-free and
// allocation-free; safe on any goroutine, cell loops included.
func (c *ControlPlane) topology() *topo.Snapshot {
	return c.topo.Load()
}

// OwnerOf returns the host currently owning cellKey, or ("", false) if
// no host owns it, read from the published snapshot. Ownership merges
// hostRegistry (authoritative in distributed deployments) over the
// ControlPlane's own cellToHostMap (populated by Build() for local hosts, by
// commit paths, and by applyPeerList on remote hosts); see
// publishTopologyLocked.
func (c *ControlPlane) OwnerOf(cellKey MeshCellID) (string, bool) {
	cell, ok := c.topology().Lookup(string(cellKey))
	return cell.Owner, ok
}

// AllOwnedCells iterates every (cellKey, hostID) pair in the published
// snapshot, in cell order. The set is the cells the topology knows, which
// is not the configured grid: split children replace their parent.
//
// cellKey is yielded as a plain string (mesh form) to keep call-sites that
// feed it into ParseCellID or wire fields ergonomic; callers that need
// the typed form cast at use.
func (c *ControlPlane) AllOwnedCells(yield func(cellKey, hostID string) bool) {
	for cell := range c.topology().All() {
		if !yield(cell.Mesh, cell.Owner) {
			return
		}
	}
}

// CellsOwnedBy iterates cell keys owned by the named host. Empty if
// hostID is unknown.
func (c *ControlPlane) CellsOwnedBy(hostID string, yield func(cellKey string) bool) {
	c.AllOwnedCells(func(cellKey, owner string) bool {
		if owner != hostID {
			return true
		}
		return yield(cellKey)
	})
}

// setCellHosts applies one ownership mutation to cellToHostMap (removals
// first, then additions) and publishes the result, all under Control.mu.
// Commit steps call it while holding Process.mu, the package lock order.
func (c *ControlPlane) setCellHosts(remove []MeshCellID, add map[MeshCellID]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range remove {
		delete(c.cellToHostMap, k)
	}
	for k, v := range add {
		c.cellToHostMap[k] = v
	}
	c.publishTopologyLocked()
}

// replaceCellHosts swaps in a whole ownership table (a PeerList's) and
// publishes it.
func (c *ControlPlane) replaceCellHosts(next map[MeshCellID]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cellToHostMap = next
	c.publishTopologyLocked()
}

// publishTopology republishes after an ownership change made outside
// Control.mu: hostRegistry's ownership callback.
func (c *ControlPlane) publishTopology() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.publishTopologyLocked()
}

// publishTopologyLocked builds the snapshot of the current ownership and
// makes it current. It is the only writer of topo. Caller holds c.mu.
//
// Ownership merges two writers. cellToHostMap carries commit-path and
// PeerList ownership; hostRegistry carries the coordinator's bookkeeping of
// what each host reported, and wins where both name a cell (the long-standing
// OwnerOf rule). The two disagree on structure only transiently: a split or
// merge commit flips cellToHostMap in one step but reconciles hostRegistry
// steps later, and a host can report a split child before the commit. So a
// cell claimed only by hostRegistry is left out when it overlaps (contains,
// or lies inside) a cellToHostMap cell, or lies inside another
// hostRegistry-only cell: the published quadtree is always the committed
// one, with no cell overlapping another.
func (c *ControlPlane) publishTopologyLocked() {
	owners := make(map[MeshCellID]string, len(c.cellToHostMap))
	for k, v := range c.cellToHostMap {
		owners[k] = v
	}
	var registryOnly map[MeshCellID]string
	if c.hostRegistry != nil {
		registryOnly = make(map[MeshCellID]string)
		c.hostRegistry.eachOwnedCell(func(hostID string, cell MeshCellID) {
			if _, mapped := owners[cell]; mapped {
				owners[cell] = hostID
			} else if _, claimed := registryOnly[cell]; !claimed {
				registryOnly[cell] = hostID
			}
		})
	}
	cells := topoCells(owners, c.log)
	if len(registryOnly) > 0 {
		cells = appendRegistryOnly(cells, topoCells(registryOnly, c.log))
	}
	s := c.topo.Publish(cells)
	if c.onPublish != nil {
		c.onPublish(s)
	}
	if c.log != nil {
		c.log.Log(CatMeshCell, "topology: published v%d (%d cells)", s.Version(), s.Len())
	}
}

// appendRegistryOnly adds the hostRegistry-only cells that overlap no
// cellToHostMap cell and no coarser hostRegistry-only cell (see
// publishTopologyLocked).
func appendRegistryOnly(mapped, registryOnly []topo.Cell) []topo.Cell {
	present := make(map[topo.CellID]struct{}, len(mapped))
	interior := make(map[topo.CellID]struct{}, len(mapped))
	for _, m := range mapped {
		present[m.ID] = struct{}{}
		for p, ok := m.ID.Parent(); ok; p, ok = p.Parent() {
			interior[p] = struct{}{}
		}
	}
	candidates := make(map[topo.CellID]struct{}, len(registryOnly))
	for _, r := range registryOnly {
		candidates[r.ID] = struct{}{}
	}
	out := mapped
	for _, r := range registryOnly {
		if _, covers := interior[r.ID]; covers {
			continue
		}
		inside := false
		for p, ok := r.ID.Parent(); ok && !inside; p, ok = p.Parent() {
			_, inMapped := present[p]
			_, inCandidate := candidates[p]
			inside = inMapped || inCandidate
		}
		if !inside {
			out = append(out, r)
		}
	}
	return out
}

type hostOpResult struct {
	ok    bool
	error string
}

func (c *ControlPlane) allocHostOpID() uint64 {
	return c.nextHostOpID.Add(1)
}

func (c *ControlPlane) registerPendingOp(id uint64) chan hostOpResult {
	ch := make(chan hostOpResult, 1)
	c.pendingOps.Store(id, ch)
	return ch
}

func (c *ControlPlane) completePendingOp(id uint64, result hostOpResult) {
	if v, ok := c.pendingOps.LoadAndDelete(id); ok {
		ch := v.(chan hostOpResult)
		ch <- result
	}
}

// cancelPendingOp unblocks any goroutine waiting on the registered
// channel with an error result, then deletes the entry. Safe to call
// multiple times — only the first call that wins LoadAndDelete observes
// the channel.
func (c *ControlPlane) cancelPendingOp(id uint64, reason string) {
	if v, ok := c.pendingOps.LoadAndDelete(id); ok {
		ch := v.(chan hostOpResult)
		ch <- hostOpResult{ok: false, error: reason}
	}
}

// coordEpoch returns the parent coordinator's epoch. coordEpoch lives on
// Process (cross-plane shared state read by the Gateway for MeshData
// frames). Access via the process back-reference set in New().
func (c *ControlPlane) coordEpoch() uint64 {
	if c.process != nil {
		return c.process.coordEpoch
	}
	return 0
}

// hostProxy returns a hostOps implementation for the named host. If the
// target hostID matches any Host in this process's local Hosts map,
// direct method calls are used (localHostOps). Otherwise MeshControl
// routing is used (remoteHostOps).
//
// Uses c.process.Hosts under c.process.mu (Process.mu → Control.mu ordering
// is not triggered here since we only hold Process.mu briefly for the lookup).
func (c *ControlPlane) hostProxy(hostID string) hostOps {
	if c.process != nil {
		c.process.mu.RLock()
		h, ok := c.process.Hosts[hostID]
		c.process.mu.RUnlock()
		if ok && h != nil {
			return &localHostOps{host: h}
		}
	}
	return &remoteHostOps{control: c, hostID: hostID}
}
