package engine

import (
	"sync/atomic"
	"time"

	"github.com/mlange-42/ark/ecs"
	"github.com/mmokit/mmokit/pkg/engine/slotclock"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/metrics"
	"github.com/mmokit/mmokit/pkg/net"
)

// Engine holds platform state that any game needs.
type Engine struct {
	ECS     *ecs.World
	ConnMgr net.ConnSender
	Log     *logger.Logger
	Tick    uint32
	Config  Config

	Perf *TickProfile

	// GetNetID is injected by the game layer to map ECS entities to network IDs.
	// Used during entity removal to track which network IDs were despawned.
	GetNetID func(ecs.Entity) (uint32, bool)

	// OnEntityRemoved is called for each entity just before it is removed from
	// the ECS through an Engine removal path. It is an optional lifecycle
	// observer; framework-owned cleanup is wired separately and cannot be
	// replaced by assigning this callback. The callback must not structurally
	// mutate the ECS world.
	OnEntityRemoved func(ecs.Entity)

	// Metrics collects per-cell observability data. Nil until wired by
	// the universe layer or game setup code.
	Metrics *metrics.CellMetrics

	// EntityCounter returns (real, replica, ghost, connected) counts.
	// Injected by the universe layer to avoid importing ECS component types.
	EntityCounter func() (real, replica, ghost, connected int)

	// traces is the process's flight recorder (MOD-0.30), shared by every
	// engine of the process; nil when no trace directory is configured.
	// Atomic because the universe layer installs it at process start, when
	// a cell assigned during Build may already be ticking.
	traces atomic.Pointer[TraceRecorder]

	netIDBase uint32
	// netIDRange is the size of the NetID range granted to this cell; zero
	// means none was granted (an engine built outside the universe layer)
	// and NextNetID raises no alarm. The two flags make each alarm fire once.
	netIDRange      uint32
	netIDHalfWarned atomic.Bool
	netIDExhausted  atomic.Bool
	// cellSize is the world's base cell width/height, injected per cell by the
	// universe layer. It lives here because systems in pkg/system need it and
	// cannot import pkg/universe (that is the direction of the dependency), so
	// the engine is the lowest common seam between them.
	cellSize  float32
	nextNetID atomic.Uint32

	toRemove          []removalRequest
	removalQueueIndex map[ecs.Entity]int

	// RemovedNetIDs is the authoritative tombstone batch available to the
	// replication system in the current publication phase. Call
	// SampleRemovedNetIDs rather than reading it directly in a tick consumer;
	// sampling freezes this batch and routes later removals to the next tick.
	RemovedNetIDs []uint32

	nextRemovedNetIDs  []uint32
	removalsSampled    bool
	entityRemovalClean func(ecs.Entity)

	// loopQ is the queue of jobs scheduled for execution on the game loop.
	// External callers go through RunOnLoop / SubmitLoopJob, not by posting
	// directly. See run_on_loop.go for the contract.
	loopQ *loopQueue

	// loopGID tracks the goroutine ID of the game loop while it is running,
	// enabling on-loop reentrance detection in RunOnLoop.
	loopGID loopGID

	Players *PlayerManager

	// clientInputTick is the per-tick hook for the typed client-input
	// dispatch (channel 0x00 post Plan 1 Phase 5 unification;
	// mmokit.HandleClient). Wired opaquely by universe.Process.createNode
	// (engine doesn't import universe). nil on engines used outside the
	// universe stack.
	clientInputTick func()

	// replicationAck is this cell's ReplicationSystem.AckFrame, installed at
	// system construction via ReplicationConfig.RegisterAck. The typed
	// client-input phase calls it when a client acknowledges a replication
	// frame. nil on engines with no replication system.
	replicationAck func(connID, streamEpoch, seq uint32)

	// step is one more than the slot the step in progress started in, and
	// 0 between steps; stepMs is that slot's start in whole milliseconds.
	// Written by the loop at the start and end of every step (beginStep,
	// endStep); atomic so an off-loop reader sees either a step's slot or
	// none. See StepSlot.
	step   atomic.Uint64
	stepMs atomic.Uint64

	// clusterNowNs is the clock the loop's slot timer schedules against, in
	// nanoseconds since the slot grid's epoch; nil means the local wall clock
	// (SetClusterClock).
	clusterNowNs func() int64
}

// SetReplicationAck installs this cell's explicit frame-ACK sink. Called once
// by NewReplicationSystem via ReplicationConfig.RegisterAck.
func (e *Engine) SetReplicationAck(fn func(connID, streamEpoch, seq uint32)) {
	e.replicationAck = fn
}

// AckReplicationFrame routes a client frame acknowledgement to this cell's
// ReplicationSystem. No-op when replication is absent.
//
// Cell-loop goroutine only. Its only production caller is the typed
// client-input handler, which runs inside GameLoop.tick before the system
// loop — so an ACK that arrives before tick N is committed before tick N's
// frame is built, adding zero latency.
func (e *Engine) AckReplicationFrame(connID, streamEpoch, seq uint32) {
	if e.replicationAck != nil {
		e.replicationAck(connID, streamEpoch, seq)
	}
}

// SetClientInputTick wires the per-tick typed-client-input dispatch hook
// (channel 0x00 post Plan 1 Phase 5; mmokit.HandleClient). Called once
// by universe.Process.createNode at cell creation. Idempotent — re-wiring
// with the same fn is allowed; nil clears the hook.
func (e *Engine) SetClientInputTick(fn func()) {
	e.clientInputTick = fn
}

// SetClusterClock installs the clock this engine's loop schedules its ticks
// against: nowNs returns nanoseconds since the epoch of the ADR-0003 slot
// grid, so the loop wakes just after each slot boundary of the grid every
// cell shares and each tick reads its own slot; StepSlot reads it outside a
// step. The universe layer installs its stage's ClusterClock; an engine used
// on its own (nil, the default) schedules against the local wall clock, whose
// grid is the same while no cluster offset applies. nowNs is called on the
// loop goroutine and must not block. Call before the loop starts.
func (e *Engine) SetClusterClock(nowNs func() int64) { e.clusterNowNs = nowNs }

// clusterClock returns the clock SetClusterClock installed, or the local wall
// clock.
func (e *Engine) clusterClock() func() int64 {
	if e.clusterNowNs != nil {
		return e.clusterNowNs
	}
	return wallClockNs
}

// wallClockNs is the local wall clock in nanoseconds since the Unix epoch, the
// slot grid's epoch.
func wallClockNs() int64 { return time.Now().UnixNano() }

// SetNetIDRange sets the NetworkID range this cell allocates from: IDs run
// from base+1 upward, and base+size is the next cell's base. Each cell must
// receive a unique range to prevent ID collisions. size 0 means no range was
// granted, which disables the exhaustion alarm. Call before the loop starts.
func (e *Engine) SetNetIDRange(base, size uint32) {
	e.netIDBase = base
	e.netIDRange = size
}

// SetTraceRecorder installs the process's flight recorder: a tick of this
// engine's loop that runs past its period asks r for a trace dump. nil turns
// dumps off. Safe from any goroutine.
func (e *Engine) SetTraceRecorder(r *TraceRecorder) { e.traces.Store(r) }

// SetCellSize injects the world's base cell size. Called once per cell by the
// universe layer, before any system runs.
func (e *Engine) SetCellSize(size float32) { e.cellSize = size }

// CellSize returns the world's base cell width/height. Zero only on an engine
// built outside the universe layer, which is a test or benchmark harness.
func (e *Engine) CellSize() float32 { return e.cellSize }

// NetIDBase returns the base offset for NetworkID allocation.
func (e *Engine) NetIDBase() uint32 {
	return e.netIDBase
}

// New creates a new Engine.
func New(cfg Config, connMgr net.ConnSender, log *logger.Logger) *Engine {
	eng := &Engine{
		ECS:               ecs.NewWorld(1024),
		ConnMgr:           connMgr,
		Log:               log,
		Config:            cfg,
		toRemove:          make([]removalRequest, 0, 64),
		removalQueueIndex: make(map[ecs.Entity]int, 64),
		RemovedNetIDs:     make([]uint32, 0, 64),
		nextRemovedNetIDs: make([]uint32, 0, 64),
		loopQ:             newLoopQueue(64),
	}
	eng.Players = NewPlayerManager()
	eng.Players.eng = eng
	return eng
}

// RemovalPolicy controls whether an ECS teardown is a genuine authoritative
// destruction that clients must observe, or only the removal of a local
// representation such as a border replica or transfer ghost.
type RemovalPolicy uint8

const (
	// RemovalAuthoritative publishes the entity's network ID as a client
	// tombstone after cleanup and ECS removal complete.
	RemovalAuthoritative RemovalPolicy = iota

	// RemovalLocalOnly performs the same mandatory cleanup and ECS removal but
	// does not publish a client tombstone. Replica eviction, ghost expiry, and
	// rejected speculative rows use this policy.
	RemovalLocalOnly
)

type removalRequest struct {
	entity ecs.Entity
	policy RemovalPolicy
}

// SetEntityRemovalCleanup installs the framework-owned cleanup primitive run
// for every engine-mediated removal while the entity is still alive. It is
// separate from OnEntityRemoved so optional observers cannot accidentally
// replace mandatory spatial/index cleanup.
func (e *Engine) SetEntityRemovalCleanup(fn func(ecs.Entity)) {
	e.entityRemovalClean = fn
}

// BeginRemovalTick advances the authoritative-removal publication phase. A
// batch sampled last tick is retired and replaced by removals that happened
// after that sample. If no consumer sampled the batch, it remains pending so
// removals cannot disappear merely because replication was absent or skipped.
//
// The game loop calls this exactly once at the beginning of each tick.
func (e *Engine) BeginRemovalTick() {
	if e.removalsSampled {
		e.RemovedNetIDs, e.nextRemovedNetIDs = e.nextRemovedNetIDs, e.RemovedNetIDs[:0]
	}
	e.removalsSampled = false
}

// SampleRemovedNetIDs returns the stable authoritative-removal batch for this
// tick and closes its publication phase. Removals produced after this call are
// retained for the next tick, making removal delivery independent of system
// registration order. The returned slice is valid until BeginRemovalTick.
func (e *Engine) SampleRemovedNetIDs() []uint32 {
	e.removalsSampled = true
	return e.RemovedNetIDs
}

func (e *Engine) publishRemovedNetID(netID uint32) {
	if e.removalsSampled {
		e.nextRemovedNetIDs = append(e.nextRemovedNetIDs, netID)
		return
	}
	e.RemovedNetIDs = append(e.RemovedNetIDs, netID)
}

// NextNetID allocates and returns the next network entity ID.
func (e *Engine) NextNetID() uint32 {
	n := e.nextNetID.Add(1)
	if e.netIDRange != 0 {
		e.noteNetIDUse(n)
	}
	return e.netIDBase + n
}

// noteNetIDUse records how much of the granted range the n-th ID has used and
// raises the range alarms: a warning once half is gone, an error once an ID
// reaches the next cell's range, where it can collide with that cell's
// entities. A stopgap until MOD-6.6's leased never-reused uint64 NetIDs.
func (e *Engine) noteNetIDUse(n uint32) {
	size := e.netIDRange
	if e.Metrics != nil {
		e.Metrics.SetNetIDUsage(n, size)
	}
	if uint64(n)*2 >= uint64(size) && e.netIDHalfWarned.CompareAndSwap(false, true) {
		e.Log.Log("engine:loop", "WARNING: NetID range half used: %d of %d IDs from base %d", n, size, e.netIDBase)
	}
	if n >= size && e.netIDExhausted.CompareAndSwap(false, true) {
		e.Log.Log("engine:loop", "ERROR: NetID range exhausted: ID %d is in the next cell's range (base %d, size %d); new entities can collide with that cell's", e.netIDBase+n, e.netIDBase, size)
	}
}

// StepSlot is the slot of the cluster's ADR-0003 grid that the step in
// progress started in: the tick every output of the step is stamped with
// (producer stamps, border frames, the commit-tick comparisons of a handoff).
// It is fixed for the whole step, however long the step runs; a step that
// overruns into later slots still reports the slot it started in, and the
// next step runs in the next free slot (endstate §4.5). Outside a step (a
// loop that has not started, code driving systems directly in a test) it is
// the slot containing the cluster clock's current instant
// (SetClusterClock). Read it on the loop goroutine; off the loop it is only a
// reading.
func (e *Engine) StepSlot() uint64 {
	if v := e.step.Load(); v != 0 {
		return v - 1
	}
	k, err := e.SlotRate().SlotOf(0, e.clusterClock()())
	if err != nil {
		return 0 // a test clock before the epoch
	}
	return k
}

// StepTimeMs is the start of StepSlot in whole milliseconds of the cluster
// clock: floor(SlotStart(StepSlot) / 1e6), the v2 wire's producedAtMs for
// everything the step produces, and the cluster-coherent time of the step
// (Stage.ClusterTimeMs).
func (e *Engine) StepTimeMs() uint64 {
	if e.step.Load() != 0 {
		return e.stepMs.Load()
	}
	return slotStartMs(e.SlotRate(), e.StepSlot())
}

// beginStep marks the start of a step in slot. Loop goroutine only.
func (e *Engine) beginStep(r slotclock.Rate, slot uint64) {
	e.stepMs.Store(slotStartMs(r, slot))
	e.step.Store(slot + 1)
}

// endStep marks the end of the step in progress. Loop goroutine only.
func (e *Engine) endStep() { e.step.Store(0) }

// slotStartMs is the start of slot k of r's grid in whole milliseconds, or 0
// past the grid's int64 range (292 years after the epoch at 60 Hz).
func slotStartMs(r slotclock.Rate, k uint64) uint64 {
	start, err := r.SlotStart(0, k)
	if err != nil || start < 0 {
		return 0
	}
	return uint64(start / int64(time.Millisecond))
}

// SlotRate is the rational rate this engine's loop runs at, and so the rate
// of the cluster's ADR-0003 slot grid: StepSlot and StepTimeMs take it, so
// the commit-tick handoff and every producedAtMs stamp sit on the grid the
// loop schedules against. It is
// Config.TickRate, or the substitute GameLoop.Run installs when that is out
// of range (20 Hz when unset), and is always valid.
func (e *Engine) SlotRate() slotclock.Rate {
	return ScheduledRate(e.Config.TickRate)
}

// TickPeriod is the length of one tick of SlotRate, rounded to the nearest
// nanosecond: the tick budget the loop measures overruns against.
func (e *Engine) TickPeriod() time.Duration {
	return newTickSchedule(e.Config.TickRate).Period
}

// TicksIn is how many whole ticks of SlotRate fit in d: the tick count for a
// game delay given in wall time. It counts slots of the exact grid, so 5 s is
// 300 ticks at 60 Hz with no rounding of the period. A negative d is 0.
func (e *Engine) TicksIn(d time.Duration) uint64 {
	if d <= 0 {
		return 0
	}
	n, err := e.SlotRate().SlotOf(0, int64(d))
	if err != nil {
		return 0 // unreachable: SlotRate is valid and d is positive
	}
	return n
}

// ScheduledRate is the rate a game loop configured with tickRate runs at:
// tickRate as Num/1 Hz, or the substitute for an out-of-range value. Every
// in-range integer rate is exact. Off-loop reporters (the gateway's
// ServerConfig, perf snapshots) read it so they state the rate the loop
// actually runs at.
func ScheduledRate(tickRate int) slotclock.Rate {
	return newTickSchedule(tickRate).Rate
}

// MarkForRemoval queues an entity for removal at the end of the tick.
func (e *Engine) MarkForRemoval(entity ecs.Entity) {
	e.MarkForRemovalWithPolicy(entity, RemovalAuthoritative)
}

// MarkForRemovalWithPolicy queues an entity for removal at the end of the
// tick using policy. Local representations must use RemovalLocalOnly.
func (e *Engine) MarkForRemovalWithPolicy(entity ecs.Entity, policy RemovalPolicy) {
	if idx, ok := e.removalQueueIndex[entity]; ok {
		// Authoritative destruction is the stronger request. This makes mixed
		// duplicate requests deterministic when, for example, lifecycle and
		// gameplay systems both classify the same entity in one tick.
		if policy == RemovalAuthoritative {
			e.toRemove[idx].policy = RemovalAuthoritative
		}
		return
	}
	e.removalQueueIndex[entity] = len(e.toRemove)
	e.toRemove = append(e.toRemove, removalRequest{entity: entity, policy: policy})
}

// RemoveEntityNow immediately removes an entity through the authoritative
// lifecycle path. It records the entity's network ID and invokes cleanup
// hooks exactly once while the entity is still alive. Returns true when the
// entity was removed, or false when the handle was already dead.
//
// Call only on the ECS owner goroutine at a structurally safe point (outside
// a locked query). Commands.Flush and FlushRemovals are the normal callers.
// This represents genuine entity destruction; replica eviction and authority
// transfer teardown must use their dedicated paths so they are not published
// to clients as authoritative removals.
func (e *Engine) RemoveEntityNow(entity ecs.Entity) bool {
	return e.RemoveEntityNowWithPolicy(entity, RemovalAuthoritative)
}

// RemoveEntityNowWithPolicy immediately removes an entity using the shared
// cleanup path and publishes a tombstone only for RemovalAuthoritative.
func (e *Engine) RemoveEntityNowWithPolicy(entity ecs.Entity, policy RemovalPolicy) bool {
	if !e.ECS.Alive(entity) {
		return false
	}
	var netID uint32
	var hasNetID bool
	if e.GetNetID != nil {
		netID, hasNetID = e.GetNetID(entity)
	}
	if e.entityRemovalClean != nil {
		e.entityRemovalClean(entity)
	}
	if e.OnEntityRemoved != nil {
		e.OnEntityRemoved(entity)
	}
	e.ECS.RemoveEntity(entity)
	if policy == RemovalAuthoritative && hasNetID {
		e.publishRemovedNetID(netID)
	}
	return true
}

// FlushRemovals removes all entities marked for removal.
// Uses the Engine's GetNetID callback to map entities to network IDs for
// despawn tracking. If GetNetID is nil, entities are removed silently.
func (e *Engine) FlushRemovals() {
	for _, req := range e.toRemove {
		e.RemoveEntityNowWithPolicy(req.entity, req.policy)
		delete(e.removalQueueIndex, req.entity)
	}
	e.toRemove = e.toRemove[:0]
}
