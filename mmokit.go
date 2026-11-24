package mmokit

// Package-level documentation lives in doc.go.

import (
	"context"
	"flag"
	"fmt"

	"github.com/mlange-42/ark/ecs"

	"github.com/mmokit/mmokit/internal/tunectl"
	"github.com/mmokit/mmokit/internal/wasmctl"
	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/component"
	"github.com/mmokit/mmokit/pkg/coords"
	"github.com/mmokit/mmokit/pkg/engine"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/metrics"
	"github.com/mmokit/mmokit/pkg/net"
	"github.com/mmokit/mmokit/pkg/ops"
	"github.com/mmokit/mmokit/pkg/orderbook"
	"github.com/mmokit/mmokit/pkg/persist"
	"github.com/mmokit/mmokit/pkg/persist/postgres"
	"github.com/mmokit/mmokit/pkg/replication"
	"github.com/mmokit/mmokit/pkg/service"
	"github.com/mmokit/mmokit/pkg/spatial"
	"github.com/mmokit/mmokit/pkg/system"
	"github.com/mmokit/mmokit/pkg/universe"
)

// ---------------------------------------------------------------------------
// Components (pkg/component)
// ---------------------------------------------------------------------------

// Position is an entity's world-space position (X, Y in world units).
type Position = component.Position

// Velocity is an entity's movement speed in world units per second. Z is
// carried by every profile; only the 3D one integrates and replicates it.
type Velocity = component.Velocity

// Vec3 is the math type for positions, velocities and offsets. Position and
// Velocity convert to and from it directly.
type Vec3 = component.Vec3

// Rotation is an entity's orientation, stored as a unit quaternion. Reach it
// through the yaw helpers below rather than the storage fields.
type Rotation = component.Rotation

// Rotation constructors and accessors. Game code reads and writes orientation
// through these rather than the storage field.
var (
	RotationIdentity      = component.RotationIdentity
	RotationFromYaw       = component.RotationFromYaw
	RotationFromAxisAngle = component.RotationFromAxisAngle
)

// Collider defines a collision shape (circle or oriented rectangle) with a layer byte.
// For circles use Radius; for rects use Width/Height. Radius doubles as the bounding
// radius for broad-phase checks on rectangles.
type Collider = component.Collider

// ShapeKind discriminates a Collider's shape.
type ShapeKind = component.ShapeKind

// Motion selects how PhysicsSystem integrates an entity. Optional: an entity
// without it integrates as MoveFly, which is the behaviour every entity had
// before move modes existed.
type Motion = component.Motion

// MoveMode is Motion's integration rule.
type MoveMode = component.MoveMode

// Move modes. MoveFly is the zero value and applies no gravity; MoveWalk
// applies gravity and clamps to Motion.GroundZ; MoveBallistic applies gravity
// and does not clamp. Gravity itself comes from Config.Gravity and is only
// legal in a 3D profile.
const (
	// Motion is a 3D-profile component in practice. MoveFly is the zero value
	// and changes nothing, but MoveWalk and MoveBallistic make PhysicsSystem
	// write Position.Z — including in a 2D process, where nothing else does.
	// A 2D game that carries Motion{Mode: MoveWalk, GroundZ: k} parks every
	// entity at height k, and spatial queries and area of interest measure
	// real three-dimensional distances from there.
	MoveFly       = component.MoveFly
	MoveWalk      = component.MoveWalk
	MoveBallistic = component.MoveBallistic
)

// Tint is a render color hint (R, G, B bytes) replicated to clients when the
// entity kind's bundle includes it. The engine never touches it — game logic
// (systems, wasm modules) drives it to color entities client-side.
type Tint = component.Tint

// NetworkID is a stable identifier for an entity that is sent to clients.
type NetworkID = component.NetworkID

// EntityKind identifies the entity type for client-side rendering (Type uint8).
type EntityKind = component.EntityKind

// Lifetime tracks remaining seconds before an entity is automatically despawned.
type Lifetime = component.Lifetime

// PlayerConn links a player entity to its network connection ID (ConnID uint32).
type PlayerConn = component.PlayerConn

// CellCoord identifies which cell an entity belongs to in the server mesh grid.
type CellCoord = component.CellCoord

// Ghost marks an entity that is mid-transfer between cells. Ghost entities are
// visible in AoI but not simulated by game systems.
type Ghost = component.Ghost

// Replica is a read-only copy of an entity owned by a neighboring cell. Replicas
// participate in spatial queries and AoI but are never mutated by local systems.
type Replica = component.Replica

// Dormant marks an entity as sleeping. Dormant entities are excluded from border
// scanning, game system updates, and client replication. They wake when a player
// (local or represented by a neighbor) enters proximity on the authoritative cell.
type Dormant = component.Dormant

// TransferCooldown prevents rapid re-transfers after an entity arrives on a new cell.
type TransferCooldown = component.TransferCooldown

// MoveTarget holds a click-to-move destination with cell coordinates and active flag.
type MoveTarget = component.MoveTarget

// MoveParams holds per-entity movement configuration.
type MoveParams = component.MoveParams

// DirectionInput holds WASD/joystick direction state.
type DirectionInput = component.DirectionInput

// ---------------------------------------------------------------------------
// Engine (pkg/engine)
// ---------------------------------------------------------------------------

// Engine holds core platform state shared by all systems: the ECS world,
// connection manager, logger, tick counter, performance profiler, and metrics.
type Engine = engine.Engine

// System is the interface all game systems implement. Call Update(dt) each tick.
// Embed SystemBase for automatic dependency injection via SetDeps/Init.
type System = engine.System

// SystemDef pairs a name with a System for registration and profiling.
type SystemDef = engine.SystemDef

// Hooks allows the game to inject behavior into the engine's tick loop.
// All hooks are nil-safe (skipped if nil). Includes OnConnect, OnDisconnect,
// PreFlush, PostFlush, ClearTickState, and PostTick.
type Hooks = engine.Hooks

// GameLoop runs the fixed-timestep (default 20 Hz) tick loop: process events,
// drain loop jobs and client input, run systems in order, and flush removals.
type GameLoop = engine.GameLoop

// Console provides an interactive server CLI with readline support, tab completion,
// command categories, and subcommand groups. All ECS access is scheduled via
// engine.RunOnLoop to ensure thread safety.
type Console = engine.Console

// EntityDef describes a spawnable entity type for admin tooling and console commands.
// Includes name, description, entity type byte, and a Spawn(x, y) function.
type EntityDef = engine.EntityDef

// EntityRegistry maps entity type names to their EntityDef definitions.
type EntityRegistry = engine.EntityRegistry

// TickProfile records per-tick and per-system timing for performance monitoring.
type TickProfile = engine.TickProfile

// PerfStats holds aggregated performance statistics (tick duration, system timings).
type PerfStats = engine.PerfStats

// TimingStats holds min/max/average timing statistics for a measured operation.
type TimingStats = engine.TimingStats

// CellMetrics collects per-cell observability data: tick timing, entity counts,
// and bandwidth. Write methods are zero-alloc on the hot path; Snapshot() allocates
// and is intended for low-frequency scraping.
type CellMetrics = metrics.CellMetrics

// LoadSnapshot is a point-in-time health report for a single cell, including tick
// health, entity counts, network stats, and a composite load score (0.0-1.0+).
type LoadSnapshot = metrics.LoadSnapshot

// TickHealthSnapshot contains tick timing health metrics (duration, budget usage).
type TickHealthSnapshot = metrics.TickHealthSnapshot

// EntitySnapshot is a breakdown of entity counts: real, replica, ghost, and player.
type EntitySnapshot = metrics.EntitySnapshot

// NetworkSnapshot contains bandwidth (bytes sent/recv) and connection count metrics.
type NetworkSnapshot = metrics.NetworkSnapshot

// MetricsTimingStats holds min/max/avg timing statistics from the metrics package.
type MetricsTimingStats = metrics.TimingStats

// MetricsTickStats contains per-system tick timing breakdown for detailed profiling.
type MetricsTickStats = metrics.TickStats

// Table builds column-aligned text output for the console (headers + rows).
type Table = engine.Table

// PlayerManager owns player sessions and enforces lifecycle state transitions
// (pending -> active -> dead, transferring, disconnected). Supports custom states,
// guards, actions, and OnEnter/OnExit callbacks.
type PlayerManager = engine.PlayerManager

// PlayerSession tracks a single player's connection ID, username, lifecycle state,
// ECS entity, and arbitrary Data payload.
type PlayerSession = engine.PlayerSession

// DebugFlag is a uint32 bitmask of enabled debug capabilities for a
// player session. Engine reserves bits 0-15; games reserve bits 16-31.
type DebugFlag = engine.DebugFlag

// DebugTopology covers cell-boundary overlay + AoI radius circle. The
// only built-in engine debug flag in v1.
const DebugTopology = engine.DebugTopology

// PlayerState represents a player's lifecycle state (uint8). Built-in states:
// StatePending, StateActive, StateTransferring, StateDisconnected.
// Games can define additional states via PlayerManager.
type PlayerState = engine.PlayerState

// SessionID uniquely identifies a player session (uint64).
type SessionID = engine.SessionID

// StateTransition defines a valid state change (From -> To) with an optional
// Guard (must return true) and Action (runs on transition).
type StateTransition = engine.StateTransition

// StateCallbacks provides OnEnter and OnExit hooks that fire when a player
// enters or exits a particular state.
type StateCallbacks = engine.StateCallbacks

// ---------------------------------------------------------------------------
// Universe (pkg/universe)
// ---------------------------------------------------------------------------

// CellID uniquely identifies a cell at any quadtree depth in the server mesh.
// Depth 0 is the original grid. X, Y are cell coordinates; Depth is the quadtree level.
type CellID = universe.CellID

// MeshCellID is the wire/internal string form of a CellID. See universe.MeshCellID
// for the typed string vs. plain string contract.
type MeshCellID = universe.MeshCellID

// InvariantMode controls how state-integrity violations are surfaced.
// Set on Config.InvariantMode. Production: InvariantOff. Dev/test:
// InvariantPanic so any latent regression fails loudly.
type InvariantMode = universe.InvariantMode

const (
	InvariantOff   = universe.InvariantOff
	InvariantLog   = universe.InvariantLog
	InvariantPanic = universe.InvariantPanic

	// StateBuiltinEnd is the first PlayerState value available for game-defined
	// custom states. Declare game states as compile-time consts off this anchor
	// so that input handler registrations (which read state IDs at process
	// startup) see correct values regardless of when PlayerManager.RegisterState
	// runs per-cell:
	//
	//	const (
	//	    StateDead    mmokit.PlayerState = mmokit.StateBuiltinEnd + iota
	//	    StateDocking
	//	    StateDocked
	//	)
	//
	// Games still need to call gw.Players.RegisterState in matching order to
	// populate name → state-ID mapping for state-name display.
	StateBuiltinEnd = engine.StateBuiltinEnd
)

// PartitionConfig configures dynamic cell partitioning (quadtree splitting/merging).
type PartitionConfig = universe.PartitionConfig

// DefaultPartitionConfig returns a PartitionConfig with sensible defaults for
// dynamic cell partitioning. Dynamic partitioning is OFF by default — games
// opt in by assigning this to Config.DynamicPartitioning.
var DefaultPartitionConfig = universe.DefaultPartitionConfig

// DisabledPartitionConfig returns a non-nil PartitionConfig with auto-split
// and auto-merge flags cleared. Nil DynamicPartitioning is now the canonical
// "off" — this helper only exists for callers that want a non-nil sentinel
// (e.g. to carry other runtime knobs while keeping auto-split/merge off).
var DisabledPartitionConfig = universe.DisabledPartitionConfig

// Config holds all Process configuration: grid dimensions (CellsX, CellsY),
// cell size, tick rate, AoI radius, roles, listeners, console, and services.
// Zero values use sensible defaults.
type Config = universe.Config

// Stage is the per-cell runtime surface: ECS access, spawning, spatial state,
// messaging, replication support, and cross-cell transfer hooks. Games normally
// receive it from system/player callbacks or resolve cell-local state from it.
type Stage = universe.Stage

// BroadcastEvent is one queued auto-broadcast event awaiting end-of-tick
// dispatch. TypeID is the framework's reflect-codec type ID; Body is the
// reflect-codec payload; Anchors are NetIDs whose positions drive the
// AoI filter applied by the framework's network system at drain time.
// See Stage.BroadcastQueue.
type BroadcastEvent = universe.BroadcastEvent

// EncodeTypedEventFrame produces a single-event 0x00 typed-event frame:
//
//	[0x00][typeID:u32 LE][body_len:u32 LE][body]
var EncodeTypedEventFrame = universe.EncodeTypedEventFrame

// EncodeBatchedTypedEventFrame packs multiple BroadcastEvents into a single
// 0x00 typed-event frame. Returns nil for an empty list — callers must skip
// writing empty frames.
var EncodeBatchedTypedEventFrame = universe.EncodeBatchedTypedEventFrame

// WorldBase is a deprecated compatibility alias for Stage. New code should use
// Stage and register game-owned per-cell state with AddState.
type WorldBase = universe.Stage

// Process composes coordinator, host, gateway, and service roles; owns or routes
// cells; and coordinates player sessions and entity transfers across hosts.
// Call Start() to run (blocks until shutdown).
type Process = universe.Process

// GrantDebug enables a debug flag on a player session both in-memory
// and in the persistent players row. Idempotent. Use from
// OnPlayerJoin to default-grant a flag to every player.
//
// The four `debug.*` console commands (grant/revoke/list/features)
// are auto-registered by Process.Build() when DBStore is configured;
// games no longer wire those manually.
var GrantDebug = universe.GrantDebug

// ErrUnknownDebugFlag is returned by GrantDebug when the supplied
// flag name isn't registered. Callers can check via errors.Is.
var ErrUnknownDebugFlag = universe.ErrUnknownDebugFlag

// ClusterCellInfo describes one cell's identity and its owning host —
// returned by Process.ClusterCells / Stage.ClusterCells. Games
// use this to build their own SE_DEBUG_INFO frames (the engine no
// longer ships a built-in topology broadcaster).
type ClusterCellInfo = universe.ClusterCellInfo

// Role identifies a single responsibility a process can run. A process has
// a set of roles (Roles) expressed as a bitmask. See universe.ParseRoles
// for the accepted CLI syntax ("coordinator,gateway,host" etc.).
type Role = universe.Role

// Roles is a bitmask set of Role values returned by ParseRoles.
type Roles = universe.Roles

// Individual Role constants re-exported from pkg/universe for CLI plumbing.
const (
	RoleCoordinator = universe.RoleCoordinator
	RoleHost        = universe.RoleHost
	RoleGateway     = universe.RoleGateway
	RoleService     = universe.RoleService
)

// ParseRoles parses a CLI --mode string into a Roles bitmask. See the
// universe package for the accepted syntax and combination rules.
var ParseRoles = universe.ParseRoles

// ─── Player-target + entity-move facade ────────────────────────────────────
// These re-exports let game-side handlers use mmokit.ResolvePlayerTarget
// and Stage.MoveEntityTo without naming pkg/universe directly.

// MoveOpt configures a Stage.MoveEntityTo call. Build with the
// MoveBypassCooldown / MoveAsPlayer constructors below.
type MoveOpt = universe.MoveOpt

// MoveBypassCooldown skips HandoffCooldownTicks for an explicit teleport.
// Use for admin TP / scripted plot moves; natural boundary crossings
// keep the default cooldown.
var MoveBypassCooldown = universe.MoveBypassCooldown

// MoveAsPlayer attaches a player session's ConnID + Username to the
// emitted CrossingEvent so the destination cell can re-register the
// session on commit. Required for player-entity moves.
var MoveAsPlayer = universe.MoveAsPlayer

// PlayerTarget is the result of ResolvePlayerTarget. Exactly one of
// Online or Offline is non-nil when the player exists; both are nil
// when the player is unknown. DirtyMark is always non-nil.
type PlayerTarget = universe.PlayerTarget

// PlayerDataAccessor is the interface offline-player commands read +
// write through. Implemented by the game's persisted PlayerData.
type PlayerDataAccessor = universe.PlayerDataAccessor

// PlayerDataLocator is the universe-side hook the game installs at
// startup so ResolvePlayerTarget's offline branch can find players.
type PlayerDataLocator = universe.PlayerDataLocator

// ResolvePlayerTarget looks up a player across local cells (online
// branch) and falls back to the registered PlayerDataLocator (offline
// branch).
var ResolvePlayerTarget = universe.ResolvePlayerTarget

// RoutePlayerHomeOrOwner routes commands to the host owning an online
// player, or to a stable DB-bearing host when the player is offline.
const RoutePlayerHomeOrOwner = cmdsys.RoutePlayerHomeOrOwner

// Cell is a self-contained game simulation owning one cell in the mesh grid.
// Each cell runs its own ECS world, game loop, and systems independently.
type Cell = universe.Cell

// Bridge abstracts multi-cell coordination: entity transfers, replica updates,
// chat relay, spawn requests, and cross-cell actions. In single-cell mode, use
// NoopBridge.
type Bridge = universe.Bridge

// NoopBridge is a no-op Bridge implementation for single-cell mode.
// All methods are safe to call but do nothing.
type NoopBridge = universe.NoopBridge

// NeighborInfo describes a neighboring cell's offset (DX, DY) relative to
// the current cell. Used by border replication.
type NeighborInfo = universe.NeighborInfo

// BoundarySystem normalizes entity positions into [0, CellSize) and initiates
// cross-cell transfers when entities cross cell boundaries.
type BoundarySystem = universe.BoundarySystem

// TransferFrame is the wire format for entity transfers between cells. Contains
// core fields (position, velocity, rotation, collider, cell, IDs) plus a
// Components slice for game-specific serialized data.
type TransferFrame = universe.TransferFrame

// ComponentSlice holds a single component's serialized data (ID + bytes) within
// a TransferFrame.
type ComponentSlice = universe.ComponentSlice

// CrossCellAction is a request sent to the authoritative cell when a local entity
// acts on a replica. The authoritative cell processes it.
type CrossCellAction = universe.CrossCellAction

// ActionType is a game-defined uint16 identifier for a cross-cell action kind.
type ActionType = universe.ActionType

// ReplicationRegistry tracks which ECS components replicate across cell boundaries.
// Register components with RegisterComponent[T] to enable automatic border replication.
type ReplicationRegistry = universe.ReplicationRegistry

// ComponentReplicator handles one component type's replication: Scan serializes
// from a local entity, Apply updates an existing replica, Add attaches to a new replica.
//
// Apply and Add return an error. A hand-written replicator must report a body it
// could not decode instead of writing a partial component — the framework skips
// that one component and keeps the entity, because failing the surrounding
// cross-cell transfer would delete an entity the source has already handed off.
// RegisterComponent[T] builds all three closures for you and is the normal path.
type ComponentReplicator = universe.ComponentReplicator

// EntityKindDef describes an entity kind's components for transfer, client
// replication, and schema export. Built and registered automatically by
// mmokit.RegisterKind[T] from a typed component-bundle struct — game code
// never constructs one directly.
type EntityKindDef = universe.EntityKindDef

// ConsoleOpts provides game-specific console configuration for the Process.
// All fields are optional (omit what your game doesn't need).
type ConsoleOpts = universe.ConsoleOpts

// SpawnResolver decides the world-space spawn location for a player session
// at login (or post-death respawn). Games own the full decision (DB lookup,
// faction-based zones, fallback). Register via Process.OnResolveSpawn. If no
// resolver is registered, the engine defaults to the center of cell (0,0).
type SpawnResolver = universe.SpawnResolver

// ---------------------------------------------------------------------------
// Coords (pkg/coords)
// ---------------------------------------------------------------------------

// WorldPos is a position in the infinite universe: cell index (CellX, CellY) plus
// local offset (LX, LY) in [0, CellSize).
type WorldPos = coords.WorldPos

// DefaultCellSize is the cell width/height a process uses when Config.CellSize
// is left unset. A constant: it is a fallback, not the live value. Ask a Stage
// or a Process for that.
const DefaultCellSize = coords.DefaultCellSize

// Location is a world-space anchor for spawn/respawn/teleport targets.
// See coords.Location for the full doc.
type Location = coords.Location

// ---------------------------------------------------------------------------
// Net (pkg/net)
// ---------------------------------------------------------------------------

// ConnManager manages all active network connections across transports (WebSocket, UDP).
// Provides connection lookup, broadcasting, and event draining.
type ConnManager = net.ConnManager

// Transport is the interface for network transports. Implementations provide
// SendReliable, SendUnreliable, DrainInput, DrainOpInput, and Close.
type Transport = net.Transport

// Conn wraps a WebSocket connection with buffered read/write pumps.
type Conn = net.Conn

// PlayerEvent represents a player connecting or disconnecting (ConnID + flags).
type PlayerEvent = net.PlayerEvent

// UDPServer manages a single UDP socket and dispatches packets to per-connection transports.
type UDPServer = net.UDPServer

// ---------------------------------------------------------------------------
// Spatial (pkg/spatial)
// ---------------------------------------------------------------------------

// HashGrid is an incremental spatial hash for broad-phase collision detection and
// AoI queries. Entities are registered once and updated incrementally; only
// bucket-boundary crossings trigger rehashing. Supports transient entries for
// derived spatial data (e.g. body segments) that are cleared each tick.
type HashGrid = spatial.HashGrid

// SpatialEntry stores an entity with its position, shape (circle or rect),
// bounding radius, and collision layer for use in the HashGrid.
type SpatialEntry = spatial.Entry

// RayHit is where a raycast met a collider: the entity, the world-space
// contact point, the parameter along the ray and the distance to it.
type RayHit = spatial.RayHit

// RayFilter decides whether a collider is eligible to be hit. Return false to
// make the ray pass through as though it were not there; a nil filter accepts
// everything.
//
// It exists because "ignore my own collider" cannot be done after the cast. A
// raycast returns the NEAREST hit, so a caller that casts and then checks
// `hit == self` is only correct while self is never actually nearest — and the
// moment it is, that check reports a clear line and masks everything behind
// it.
type RayFilter = spatial.RayFilter

// Contact describes how two overlapping shapes interpenetrate. Normal points
// from B toward A, so moving A by Normal*Depth separates them.
type Contact = spatial.Contact

// ---------------------------------------------------------------------------
// Logger (pkg/logger)
// ---------------------------------------------------------------------------

// Logger provides category-based debug logging with dynamic registration.
// Categories can be enabled/disabled at runtime via the console.
type Logger = logger.Logger

// ---------------------------------------------------------------------------
// Ops (pkg/ops)
// ---------------------------------------------------------------------------

// OpRouter polls connections for channel-0x01 operation messages, parses requests,
// resolves player identity, and dispatches to registered handlers on worker goroutines.
type OpRouter = ops.Router

// OpEventCode is any integer type usable as an operation code (proto enums are int32).
type OpEventCode = ops.EventCode

// PlayerSessions is a thread-safe map of connID to username, updated from
// the game loop and read by OpRouter worker goroutines.
type PlayerSessions = ops.PlayerSessions

// OpContext provides player identity (ConnID, Username) to operation handlers.
type OpContext = ops.OpContext

// ---------------------------------------------------------------------------
// Command system (pkg/cmdsys)
// ---------------------------------------------------------------------------

// CommandRegistry holds typed command registrations consumed by the
// console + cmdsys dispatcher. Game code adds commands via RegisterCommand
// or by passing a *CommandRegistry to a registration function.
type CommandRegistry = cmdsys.Registry

// Command is the typed-command descriptor: verb, capability, route,
// args/result schema, and the handler closure.
type Command = cmdsys.Command

// CommandEnv carries dispatch-time context (caller identity, target cell,
// etc.) into a command handler.
type CommandEnv = cmdsys.Env

// CommandRouteKind selects how a command is dispatched (local, fanned out
// across all hosts, routed to a specific cell's owner, etc.).
type CommandRouteKind = cmdsys.RouteKind

const (
	RouteLocal        = cmdsys.RouteLocal
	RouteAllHosts     = cmdsys.RouteAllHosts
	RouteSpecificCell = cmdsys.RouteSpecificCell
	RoutePlayerOwner  = cmdsys.RoutePlayerOwner
)

// CmdOnLoop is the ergonomic helper for cmdsys handlers that need ECS
// access — wraps engine.RunOnLoop and returns a typed result. Use:
//
//	return mmokit.CmdOnLoop(ctx, cell.Engine, func() (R, error) { ... })
func CmdOnLoop[R any](ctx context.Context, runner cmdsys.LoopRunner, fn func() (R, error)) (R, error) {
	return cmdsys.OnLoop(ctx, runner, fn)
}

// ErrLoopStopped is what CmdOnLoop and Engine.RunOnLoop return once a cell's
// game loop has exited. A handler that walks Process.CellsSnapshot treats it
// as "this cell retired after the snapshot" and skips the cell. A loop that
// has not started yet still accepts jobs and does not return it.
var ErrLoopStopped = engine.ErrLoopStopped

// ---------------------------------------------------------------------------
// Services (pkg/service)
// ---------------------------------------------------------------------------

// ServiceKind is the descriptor a game registers to make a service kind
// available to the engine. Hand it to Process.RegisterService before Build.
type ServiceKind = service.Kind

// Service is the runtime interface a service kind's instance implements
// (Init / RegisterOps / Shutdown).
type Service = service.Service

// ServiceContext bundles the runtime dependencies handed to a Service at
// Init: logger, DB, role set, SendEvent hook, instance/kind identifiers.
type ServiceContext = service.Context

// OpCodes builds a ServiceKind.OpCodes slice from any ~int32 / ~uint32
// values without per-element uint32 casts at the call site.
func OpCodes[T ~int32 | ~uint32](codes ...T) []uint32 {
	return service.OpCodes(codes...)
}

// ---------------------------------------------------------------------------
// Order Book (pkg/orderbook)
// ---------------------------------------------------------------------------

// OrderBookService is a generic price-time priority order matching engine.
// All methods are thread-safe. Handles order storage, matching, and lifecycle
// with no knowledge of currencies, banks, or persistence.
type OrderBookService = orderbook.Service

// OrderBookConfig holds tunable marketplace parameters: tax percentage,
// order expiry, min price, and max orders per player.
type OrderBookConfig = orderbook.Config

// Order represents a resting limit order in the order book (buy or sell).
type Order = orderbook.Order

// Trade represents a completed trade between two players.
type Trade = orderbook.Trade

// PlaceResult summarizes the outcome of placing an order: order ID, filled quantity,
// average price, and total cost.
type PlaceResult = orderbook.PlaceResult

// OrderBookView is an aggregated view of an order book for a single item,
// with sell and buy price levels.
type OrderBookView = orderbook.OrderBookView

// OrderSide identifies the side of an order (SideBuy or SideSell).
type OrderSide = orderbook.OrderSide

// ---------------------------------------------------------------------------
// Persistence (pkg/persist + pkg/persist/postgres)
// ---------------------------------------------------------------------------

// PlayerRepository persists engine-side player identity. See
// persist.PlayerRepository. Game-specific player state (currencies,
// cargo, equipment, etc.) is owned by game-side packages — for the
// space game, see its persist.PlayerStateRepository.
type PlayerRepository = persist.PlayerRepository

// PlayerSnapshot is the engine-side persistence DTO for player
// identity. See persist.PlayerSnapshot.
type PlayerSnapshot = persist.PlayerSnapshot

// PostgresStore is the PostgreSQL-backed engine persistence root.
// Open one via mmokit.OpenPostgres and pass its Players() handle to
// the game wiring. Game-side repos (PlayerState, Market, Config)
// live in a separate game-owned Store built from PostgresStore.Pool().
type PostgresStore = postgres.Store

// ---------------------------------------------------------------------------
// Systems (pkg/system)
// ---------------------------------------------------------------------------

// PhysicsSystem integrates velocity into position each tick. Skips Ghost and Replica entities.
type PhysicsSystem = system.PhysicsSystem

// LifetimeSystem despawns entities whose Lifetime component has expired.
// Skips Ghost and Replica entities.
type LifetimeSystem = system.LifetimeSystem

// ReplicationSystem manages per-viewer AoI visibility, hash-based diff detection,
// snapshot-based delta encoding, and frame dispatch to connected clients.
type ReplicationSystem = system.ReplicationSystem

// ClusterClock is the minimum surface ReplicationSystem needs from a
// cluster-coherent wall clock. pkg/universe.ClusterClock satisfies this
// structurally via its Now() + TickTime methods — games pass
// coord.ClusterClock directly into DefaultReplicationConfig.
type ClusterClock = system.ClusterClock

// ClickToMoveSystem moves entities toward their MoveTarget at MoveParams.MaxSpeed.
type ClickToMoveSystem = system.ClickToMoveSystem

// DirectionMoveSystem moves entities using DirectionInput at MoveParams.MaxSpeed.
type DirectionMoveSystem = system.DirectionMoveSystem

// NewSpatialSystem returns a SystemDef for the standard spatial grid update
// with no game-specific hooks. Queries Position+Collider+NetworkID, reads Rotation
// if present, registers/updates entities in the HashGrid each tick.
//
//	mmo.AddSystem(mmokit.NewSpatialSystem())
func NewSpatialSystem() SystemDef {
	return SystemDef{
		Name:    "Spatial",
		Factory: func() engine.System { return &SpatialSystem{} },
	}
}

// NewSpatialSystemWith returns a SystemDef with stage-aware hooks.
// The hooks function runs at Init time with the cell's *Stage and returns
// per-tick callbacks (PreTick, OnEntity, PostTick).
//
//	mmo.AddSystem(mmokit.NewSpatialSystemWith(func(stage *mmokit.Stage) mmokit.SpatialHooks {
//	    return mmokit.SpatialHooks{
//	        OnEntity: func(entity ecs.Entity, entry mmokit.SpatialEntry) { ... },
//	    }
//	}))
func NewSpatialSystemWith(hooks func(stage *Stage) SpatialHooks) SystemDef {
	return SystemDef{
		Name: "Spatial",
		Factory: func() engine.System {
			sys := &SpatialSystem{}
			sys.SetInitHook(hooks)
			return sys
		},
	}
}

// NewPhysicsSystem returns a SystemDef for velocity→position integration.
func NewPhysicsSystem() SystemDef {
	return SystemDef{
		Name:    "Physics",
		Factory: func() engine.System { return &PhysicsSystem{} },
	}
}

// NewClickToMoveSystem returns a SystemDef for click-to-move entity movement.
//
// Registering this system also installs the default HandleClient handler
// for MoveTargetMsg: an active player's MoveTarget is set to (msg.X, msg.Y)
// on every inbound frame. Games that need a different wire shape (extra
// fields, sequence/ack semantics, stop semantics, ...) should skip this
// helper and wire ClickToMoveSystem + their own HandleClient manually.
func NewClickToMoveSystem() SystemDef {
	return SystemDef{
		Name:    "ClickToMove",
		Factory: func() engine.System { return &ClickToMoveSystem{} },
		Configure: func(host any) {
			p := host.(*universe.Process)
			HandleClient(p, func(player Entity, msg *MoveTargetMsg) {
				if PlayerStateOf(player) != StateActive {
					return
				}
				mt := Get[MoveTarget](player)
				if mt == nil {
					return
				}
				mt.SetTarget(msg.X, msg.Y, p.CellSize())
			})
		},
	}
}

// NewDirectionMoveSystem returns a SystemDef for direction-input entity movement.
func NewDirectionMoveSystem() SystemDef {
	return SystemDef{
		Name:    "DirectionMove",
		Factory: func() engine.System { return &DirectionMoveSystem{} },
	}
}

// NewLifetimeSystem returns a SystemDef for despawning expired entities.
func NewLifetimeSystem() SystemDef {
	return SystemDef{
		Name:    "Lifetime",
		Factory: func() engine.System { return &LifetimeSystem{} },
	}
}

// ComponentBinding is a composable binding that encodes one or more fields into
// an AutoReplicator snapshot/delta payload.
type ComponentBinding = system.ComponentBinding

// ReplicationConfig holds all dependencies for the ReplicationSystem: ECS world,
// spatial grid, viewer source, frame writer, replicator registry, AoI radius,
// ack mode, and optional lifecycle callbacks.
type ReplicationConfig = system.ReplicationConfig

// ReplicationFrame is a single tick's replication payload for one viewer.
type ReplicationFrame = system.ReplicationFrame

// FullPayload is a complete entity snapshot sent as a keyframe.
type FullPayload = system.FullPayload

// DeltaPayload is a diff-encoded entity update sent between keyframes.
type DeltaPayload = system.DeltaPayload

// ViewerInfo describes a connection that receives replicated entity state
// (ConnID, Entity, and position X/Y for AoI center).
type ViewerInfo = system.ViewerInfo

// ViewerLiveness is the optional ViewerSource capability used to distinguish
// temporarily inactive viewers from sessions that are truly gone.
type ViewerLiveness = system.ViewerLiveness

// AckMode controls how replication baselines advance: AckReliable auto-advances
// on send (TCP/WebSocket), AckExplicit waits for client acks (UDP).
type AckMode = replication.AckMode

// ReplicatorRegistry maps entity type constants (uint8) to their EntityReplicator,
// which handles snapshot and delta encoding for that entity type.
type ReplicatorRegistry = system.ReplicatorRegistry

// Hasher computes a hash of entity state for diff detection in the ReplicationSystem.
type Hasher = system.Hasher

// ReplicationTier configures per-entity-type replication behavior: custom AoI
// radius, update frequency divisor, and priority weight. Implement TierProvider
// on an EntityReplicator to return a tier.
type ReplicationTier = system.ReplicationTier

// DefaultReplicationConfig returns a ReplicationConfig with the standard
// boilerplate fields pre-filled: World, SpatialGrid, Viewers, Frame,
// GetTick, RemovedIDs, and ClusterClock. Games set game-specific fields
// (Replicators, AoIRadius, callbacks, etc.) on the returned struct before
// passing it to NewReplicationSystem. The clock argument is typically the
// Process's shared *universe.ClusterClock (from Coordinator/host/Stage) — it
// satisfies the small system.ClusterClock interface structurally.
//
// src names the registry the per-tick WorldDelta frames are keyed against —
// pass whichever of the *Process or *Stage is in scope.
func DefaultReplicationConfig(src WireSource, eng *engine.Engine, grid *spatial.HashGrid, clock system.ClusterClock) ReplicationConfig {
	wire := src.Wire()
	return ReplicationConfig{
		World:       eng.ECS,
		SpatialGrid: grid,
		Viewers:     system.NewPlayerViewerSource(eng.ECS, eng.Players, engine.StateActive),
		Frame: system.NewBinaryFrameWriterWithMetadata(eng.ConnMgr,
			func(frame *system.ReplicationFrame, body []byte) []byte {
				return makeWorldDeltaFrame(wire, frame, body)
			}),
		GetTick:        func() uint32 { return eng.Tick },
		RemovedIDs:     eng.SampleRemovedNetIDs,
		ClusterClock:   clock,
		TickIntervalMs: eng.TickIntervalMs(),
		StreamGeneration: func(viewer *system.ViewerInfo) (uint32, bool) {
			session := eng.Players.ByConnID(viewer.ConnID)
			if session == nil {
				return 0, false
			}
			return session.StreamGeneration, true
		},
		AckModeFor: func(connID uint32) replication.AckMode {
			src, ok := eng.ConnMgr.(net.ConnDeliveryClassSource)
			if !ok {
				// Host-side VirtualConnManager: the client transport lives on
				// a remote gateway and this process cannot see its class.
				// Start reliable; drainFrameReceipts latches explicit ACK if
				// the gateway's mesh receipt reports a weaker class.
				return replication.AckReliable
			}
			if src.DeliveryClassFor(connID) < net.DeliveryReliableOrdered {
				eng.Log.Log(universe.CatNetConn,
					"replication: conn=%d datagram transport, using explicit frame ACKs", connID)
				return replication.AckExplicit
			}
			return replication.AckReliable
		},
		RegisterAck: eng.SetReplicationAck,
	}
}

// ---------------------------------------------------------------------------
// Constructors & Functions
// ---------------------------------------------------------------------------

// New constructs a Process from the given config. Auto-wires
// DefaultAdminServerFactory when the game enables admin without
// supplying its own factory, and synthesizes the schema-dump Protocol
// from cfg.Name.
//
// Flags are parsed here (before the admin auto-wire check) so games
// can drive admin via CLI flags alone without populating Config.Admin
// in their main.go. Games that need to register their own flags
// should call cfg.BindFlags() + flag.Parse() themselves first; the
// flag.Parsed() guard makes this idempotent.
func New(cfg Config) *Process {
	if !flag.Parsed() {
		cfg.BindFlags()
		flag.Parse()
	}
	if cfg.AdminListen != "" && cfg.Admin.Enabled && cfg.Admin.ServerFactory == nil {
		cfg.Admin.ServerFactory = DefaultAdminServerFactory()
	}
	proc := universe.New(cfg)
	// Everything the framework itself puts on this process's wire: the
	// engine-level typed events, the typed-op error encoder, and the
	// engine-default client inputs. Per-Process, not per-binary.
	bootstrapWire(proc)
	proc.SetProtocol(NewProtocol(proc, cfg.Name))
	if err := wasmctl.RegisterVerbs(proc); err != nil {
		panic(fmt.Sprintf("mmokit.New: register wasm verbs: %v", err))
	}
	if err := tunectl.RegisterVerbs(proc); err != nil {
		panic(fmt.Sprintf("mmokit.New: register tune verbs: %v", err))
	}
	proc.Log.RegisterCategories(catAdmin)
	return proc
}

var (
	// DefaultEngineConfig returns the default Engine configuration (listen addr, tick rate).
	DefaultEngineConfig = engine.DefaultConfig

	// NewConsole creates an interactive server console with readline support.
	NewConsole = engine.NewConsole

	// NewEntityRegistry creates an empty EntityRegistry for registering entity types.
	NewEntityRegistry = engine.NewEntityRegistry

	// NewPlayerManager creates a PlayerManager with built-in states and transitions.
	NewPlayerManager = engine.NewPlayerManager

	// NewTable creates a Table with the given column headers for console output.
	NewTable = engine.NewTable

	// FmtDuration formats a time.Duration as a human-readable string.
	FmtDuration = engine.FmtDuration

	// NewStage creates a Stage from low-level engine/cell dependencies. Normal game
	// code receives pre-wired stages from Process callbacks and state factories.
	NewStage = universe.NewStage

	// NewReplicationRegistry creates an empty registry for cross-cell component replication.
	NewReplicationRegistry = universe.NewReplicationRegistry

	// EntryFrom builds a spatial grid entry from an entity's components. The
	// one place components become an Entry — see pkg/spatial/entry.go.
	EntryFrom = spatial.EntryFrom

	// Collision layer bits for Collider.Layer. Masks, so they combine:
	// LayerStatic|LayerProp is "everything that blocks a shot".
	//
	// LAYER 0 IS MEMBERSHIP IN NOTHING, and an entity with it is invisible to
	// every layer-masked query — raycasts and collision alike filter on
	// Layer&mask before testing any geometry. A collider with no layer set is
	// therefore not a collider that hits everything, it is one that hits
	// nothing. Named for what they OCCLUDE rather than for a genre's nouns.
	LayerStatic = spatial.LayerStatic // blocks movement, sight, locks and shots
	LayerProp   = spatial.LayerProp   // blocks shots; transparent to sight and selection
	LayerEntity = spatial.LayerEntity // blocks nothing; exists so queries can select it

	// UnmarshalCollider deserializes a Collider from bytes.
	UnmarshalCollider = universe.UnmarshalCollider

	// MarshalTransferFrame serializes a TransferFrame to bytes for cross-cell transfer.
	MarshalTransferFrame = universe.MarshalTransferFrame

	// UnmarshalTransferFrame deserializes a TransferFrame from bytes.
	UnmarshalTransferFrame = universe.UnmarshalTransferFrame

	// ParseCellID parses any of the supported cell-ID string formats
	// (X_Y, dN_X_Y, cell_X_Y, cell_dN_X_Y) into a CellID.
	ParseCellID = universe.ParseCellID

	// NewReplicationSystem creates a ReplicationSystem with the given configuration.
	NewReplicationSystem = system.NewReplicationSystem

	// AutoReplicator creates an EntityReplicator from composable component bindings.
	AutoReplicator = system.AutoReplicator

	// EntryPosition uses the spatial entry's X/Y as two float32 fields.
	EntryPosition = system.EntryPosition

	// ViewerRelativePos computes world-absolute position relative to the viewer's cell.
	ViewerRelativePos = system.ViewerRelativePos

	// QVelocity quantizes a Velocity component's X/Y as two int16 fields.
	QVelocity = system.QVelocity

	// QAngle quantizes a Rotation component's angle as a uint16 field.
	QAngle = system.QAngle

	// QSize quantizes a Collider's Radius as a uint16 field.
	QSize = system.QSize

	// NewReplicatorRegistry creates an empty registry mapping entity types to replicators.
	NewReplicatorRegistry = system.NewReplicatorRegistry

	// NewBinaryFrameWriter creates a FrameWriter that encodes replication frames as binary.
	NewBinaryFrameWriter = system.NewBinaryFrameWriter

	// NewBinaryFrameWriterWithMetadata also exposes ReplicationFrame metadata
	// to the typed envelope builder.
	NewBinaryFrameWriterWithMetadata = system.NewBinaryFrameWriterWithMetadata

	// NewPlayerViewerSource creates a ViewerSource backed by PlayerManager sessions.
	NewPlayerViewerSource = system.NewPlayerViewerSource

	// AckReliable is the AckMode for TCP/WebSocket: baselines auto-advance on send.
	AckReliable = replication.AckReliable

	// AckExplicit is the AckMode for UDP: baselines advance only when AckSequence() is called.
	AckExplicit = replication.AckExplicit

	// NewCellMetrics creates a per-cell metrics collector for tick timing, entity counts,
	// and bandwidth tracking.
	NewCellMetrics = metrics.NewCellMetrics

	// MetricsHandler returns an http.Handler that serves Prometheus-compatible
	// metrics. It takes two snapshot callbacks: the per-cell load map, and the
	// process-scoped counters (ingress rejections, UDP packet refusals). Pass
	// nil for the second to omit the process-scoped families. Process.MetricsHandler
	// wires both and is what /metrics is mounted from in a normal game.
	MetricsHandler = metrics.Handler

	// NewConnManager creates a connection manager for WebSocket and UDP transports.
	NewConnManager = net.NewConnManager

	// NewUDPServer creates a UDP server bound to the given address.
	NewUDPServer = net.NewUDPServer

	// NewHashGrid creates a spatial hash grid with the given bucket size for AoI
	// queries and collision detection.
	NewHashGrid = spatial.NewHashGrid

	// NewLogger creates a Logger with the specified categories enabled by default.
	NewLogger = logger.New

	// MeshCategories lists all framework-level log categories (mesh:*, net:*, engine:*).
	// These are auto-registered by Stage; games can reference them for initial enable lists.
	MeshCategories = universe.MeshCategories

	// StartupCategories are always enabled so server lifecycle and the
	// command audit trail are visible (mesh:cell, engine:loop, net:conn,
	// cmdsys:audit).
	StartupCategories = universe.StartupCategories

	// NewOpRouter creates an operation router that dispatches channel-0x01 messages
	// to registered handlers on worker goroutines.
	NewOpRouter = ops.NewRouter

	// NewPlayerSessions creates a thread-safe connID-to-username map for OpRouter.
	NewPlayerSessions = ops.NewPlayerSessions

	// NewOrderBookService creates a generic order matching service with the given config.
	NewOrderBookService = orderbook.NewService

	// DefaultOrderBookConfig returns sensible marketplace defaults (2% tax, 7-day expiry, etc.).
	DefaultOrderBookConfig = orderbook.DefaultConfig

	// OpenPostgres opens a PostgreSQL connection pool, pings the
	// server, runs any pending schema migrations, and returns a
	// ready-to-use PostgresStore. The caller must call Close when
	// finished.
	OpenPostgres = postgres.Open

	// WithExtraMigrations queues a migration source applied after engine
	// migrations. Used by direct OpenPostgres callers; service kinds
	// should attach migrations via ServiceKind.Migrations instead so the
	// engine wires them automatically.
	WithExtraMigrations = postgres.WithExtraMigrations
)

// PostgresOption customizes OpenPostgres behavior.
type PostgresOption = postgres.Option

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

var (
	// ChannelEvent is the channel byte (0x00) for game event frames.
	ChannelEvent = net.ChannelEvent

	// ChannelOperation is the channel byte (0x01) for request/response operation frames.
	ChannelOperation = net.ChannelOperation

	// SideBuy represents the buy side of an order book.
	SideBuy = orderbook.SideBuy

	// SideSell represents the sell side of an order book.
	SideSell = orderbook.SideSell

	// ShapeSphere and ShapeBox are a Collider's shapes. A sphere IS a circle
	// in a 2D profile, so these are the only spellings — the older
	// ShapeCircle/ShapeRect pair is gone rather than aliased.
	ShapeSphere = component.ShapeSphere
	ShapeBox    = component.ShapeBox

	// StatePending is the initial player state before login is processed.
	StatePending = engine.StatePending

	// StateActive is the player state after successful login (normal gameplay).
	StateActive = engine.StateActive

	// StateTransferring is the player state during cross-cell transfer.
	StateTransferring = engine.StateTransferring

	// StateDisconnected is the player state after network disconnect (grace period).
	StateDisconnected = engine.StateDisconnected

	// ErrInvalidTransition is returned when a PlayerManager state transition is not allowed.
	ErrInvalidTransition = engine.ErrInvalidTransition

	// ErrTransitionGuardFailed is returned when a state transition's guard function returns false.
	ErrTransitionGuardFailed = engine.ErrTransitionGuardFailed

	// ErrNotFound is returned by repository Load methods when the
	// requested record doesn't exist.
	ErrNotFound = persist.ErrNotFound
)

// ---------------------------------------------------------------------------
// Generic functions (can't alias generic funcs in Go)
// ---------------------------------------------------------------------------

// RegisterComponent registers an ECS component type for automatic cross-cell
// replication and transfer. IDs are auto-assigned in registration order.
func RegisterComponent[T any](reg *universe.ReplicationRegistry, m *ecs.Map1[T], opts ...universe.ComponentOption) {
	universe.RegisterComponent(reg, m, opts...)
}

// WithMarshal overrides the default reflection-based marshal/unmarshal for a
// registered component with custom serialization functions.
func WithMarshal[T any](marshal func(*T) []byte, unmarshal func([]byte, *T)) universe.ComponentOption {
	return universe.WithMarshal(marshal, unmarshal)
}

// WithPreMarshal registers a function that runs on a copy of the component
// before marshaling. Use to sanitize or transform data before serialization.
func WithPreMarshal[T any](fn func(*T)) universe.ComponentOption {
	return universe.WithPreMarshal(fn)
}

// BuildReplicators constructs a ReplicatorRegistry from EntityKindDefs.
// Used for schema export and auto-discovery by NewNetworkSystem. When
// coord is non-nil, quant scales come from coord.Cfg(); when nil (some
// unit-test harnesses build a Stage without a Process), the same
// defaults that universe.New applies (2000 / 500) are used so schema
// and runtime agree on the wire format. Keep these in sync with the
// defaults in coordinator.New() — drift breaks the invariant that
// `--dump-schema` matches server bytes.
//
// Var-tail bindings (those implementing system.VarTailProvider) are automatically
// moved to the end of each entity's binding list so games don't need to worry
// about registration order. At most one var-tail binding is allowed per entity;
// AutoReplicator will panic if there are more.
func BuildReplicators(w *ecs.World, coord *universe.Process, defs ...universe.EntityKindDef) *system.ReplicatorRegistry {
	velScale := float32(2000) // matches universe.New default
	sizeScale := float32(500) // matches universe.New default
	cellSize := float32(coords.DefaultCellSize)
	dimension := system.Dimension2D
	if coord != nil {
		velScale = coord.Cfg().VelQuantScale
		sizeScale = coord.Cfg().SizeQuantScale
		cellSize = coord.CellSize()
		dimension = coord.Dimension()
	}
	// The process's dimension profile selects which engine-level bindings every
	// entity kind carries. This is the one call site — the profile is resolved
	// once here rather than consulted per binding.
	engine := system.EngineBindingsFor(dimension)
	replicators := system.NewReplicatorRegistry()
	for _, def := range defs {
		var bindings []system.ComponentBinding
		engineBinding := engine.Bindings(w, velScale, sizeScale, cellSize)
		bindings = append(bindings, engineBinding)

		// Refuse the one composition that silently produces garbage: a
		// profile whose engine set already emits orientation, plus a game
		// that also attaches its own. The 3D set owns orientation; a game
		// ported from the 2D profile keeps its per-kind QAngle, and the two
		// together would put a second orientation field in every snapshot
		// that no generated client reads. This is the only site that can see
		// both halves.
		if system.ProvidesOrientation(engineBinding) {
			for _, cb := range def.NetworkBindings {
				if system.ProvidesOrientation(cb) {
					panic(fmt.Sprintf(
						"mmokit.BuildReplicators: entity kind %d attaches its own orientation binding, "+
							"but the %s profile's engine bindings already emit orientation — "+
							"drop the WithExtraBinding(QAngle(...)) from this kind",
						def.Kind, dimension))
				}
			}
		}

		// Partition game bindings: var-tail bindings go to the end.
		var regular, varTails []system.ComponentBinding
		for _, cb := range def.NetworkBindings {
			if _, isVarTail := cb.(system.VarTailProvider); isVarTail {
				varTails = append(varTails, cb)
			} else {
				regular = append(regular, cb)
			}
		}
		bindings = append(bindings, regular...)
		bindings = append(bindings, varTails...)

		replicators.Register(system.AutoReplicator(def.Kind, bindings...))
	}
	return replicators
}

// NewNetworkSystem returns a SystemDef that creates a ReplicationSystem
// with DefaultReplicationConfig pre-filled. Replicators are auto-discovered
// from registered EntityKindDefs. AoIRadius is inherited from the coordinator
// config.
func NewNetworkSystem() SystemDef {
	return SystemDef{
		Name:    "Network",
		Factory: func() engine.System { return &defaultNetworkSystem{} },
	}
}

type defaultNetworkSystem struct {
	SystemBase
	replSys *ReplicationSystem
}

func (s *defaultNetworkSystem) Init() {
	stage := s.Stage()
	cfg := DefaultReplicationConfig(stage, s.Engine(), stage.SpatialGrid(), stage.Process().ClusterClock)
	cfg.AoIRadius = stage.GetAoIRadius()
	wireBlinkDetector(&cfg, stage.Process(), s.Engine().Log)
	autoDiscoverReplicators(stage, &cfg)
	if cfg.Replicators == nil {
		return // no entity kinds registered — nothing to replicate
	}
	s.replSys = NewReplicationSystem(cfg)
}

func (s *defaultNetworkSystem) Update(dt float32) {
	if s.replSys != nil {
		s.replSys.Update(dt)
	}
}

func (s *defaultNetworkSystem) ReplicationSystem() *ReplicationSystem {
	return s.replSys
}

// wireBlinkDetector populates cfg.BlinkDetectorTicks and OnBlinkDetected
// from the coordinator (if this world has one). Called from the network
// system Init paths.
func wireBlinkDetector(cfg *ReplicationConfig, coord *universe.Process, log *logger.Logger) {
	if coord == nil {
		return
	}
	ticks := coord.BlinkDetectorTicks()
	if ticks == 0 {
		return
	}
	cfg.BlinkDetectorTicks = ticks
	cfg.OnBlinkDetected = func(connID, netID uint32, ticksSinceRemove uint64) {
		mode := coord.InvariantMode()
		if mode == universe.InvariantOff {
			return
		}
		msg := fmt.Sprintf("blink: conn=%d netID=%d ticksSinceRemove=%d",
			connID, netID, ticksSinceRemove)
		log.Log(universe.CatEventsReplication, "[BLINK] %s", msg)
		if cl := coord.CommitLog(); cl != nil {
			cl.Append(universe.CommitEvent{
				Kind:      universe.EventInvariantViolation,
				StepIndex: -1,
				Step:      "no-blink-for-conn",
				Success:   false,
				Error:     msg,
				Context: map[string]string{
					"connID":           fmt.Sprintf("%d", connID),
					"netID":            fmt.Sprintf("%d", netID),
					"ticksSinceRemove": fmt.Sprintf("%d", ticksSinceRemove),
				},
			})
		}
		if mode == universe.InvariantPanic {
			panic("invariant no-blink-for-conn violated: " + msg)
		}
	}
}

// autoDiscoverReplicators populates cfg.Replicators from registered EntityKindDefs
// if no replicators were set explicitly.
func autoDiscoverReplicators(stage *universe.Stage, cfg *ReplicationConfig) {
	if cfg.Replicators != nil {
		return
	}
	defs := stage.EntityKindDefs()
	if len(defs) == 0 {
		return
	}
	defSlice := make([]universe.EntityKindDef, 0, len(defs))
	for _, d := range defs {
		defSlice = append(defSlice, *d)
	}
	cfg.Replicators = BuildReplicators(stage.ECSWorld(), stage.Process(), defSlice...)
}

// makeWorldDeltaFrame wraps the encoded delta body bytes as a typed-event
// frame for WorldDelta. Used by BinaryFrameWriter (per-tick replication)
// to publish entity-state deltas on the typed channel-0x00 path. The body
// passes through the reflection codec's []byte fast path
// ([u32 len][N bytes]), so the wire layout is:
//
//	[0x00][typeID(WorldDelta):u32 LE][bodyLen:u32 LE][u32 LE bodyByteLen][delta bytes][streamEpoch:u32 LE]
//
// where bodyLen == 8 + bodyByteLen. StreamEpoch scopes the delta header's
// frame sequence to the session's replication generation, so a delayed frame
// from the previous source can be rejected before its FreshSnapshot flag is applied.
func makeWorldDeltaFrame(wire *WireRegistry, frame *system.ReplicationFrame, body []byte) []byte {
	return universe.BuildTypedEventFrameRaw(wire, &WorldDelta{
		Body:        body,
		StreamEpoch: frame.StreamEpoch,
	})
}

// Component creates a ComponentBinding by reflecting on T's net:"..." struct tags.
func Component[T any](ecsMap *ecs.Map1[T]) ComponentBinding {
	return system.Component(ecsMap)
}

// OptionalComponent is like Component but writes zero bytes if the component is absent.
func OptionalComponent[T any](ecsMap *ecs.Map1[T]) ComponentBinding {
	return system.OptionalComponent(ecsMap)
}

// ---------------------------------------------------------------------------
// Test-harness shim re-exports
//
// These wrap Process.HarnessXxx methods so multi-process integration
// tests (e.g. examples/4node-basic/mesh_e2e_test.go) can seed cell layout
// without importing the universe package directly.
// ---------------------------------------------------------------------------

// HarnessWaitForHost blocks until the named host has registered with this
// (coord-role) Process's host registry, or ctx expires.
func HarnessWaitForHost(c *universe.Process, ctx context.Context, hostID string) error {
	return c.HarnessWaitForHost(ctx, hostID)
}

// HarnessDispatchCellAssign sends NetIDRangeGrant + CellAssign to the named
// host for the given cell key on this (coord-role) Process.
func HarnessDispatchCellAssign(c *universe.Process, hostID, cellKey string) {
	c.HarnessDispatchCellAssign(hostID, cellKey)
}

// HarnessBroadcastPeerList forces an immediate PeerList broadcast on this
// (coord-role) Process to all registered hosts.
func HarnessBroadcastPeerList(c *universe.Process) {
	c.HarnessBroadcastPeerList()
}

// HarnessSetSettled bypasses the 5-second settle window on this (coord-role)
// Process so manual cell assignments are not stomped by the rebalance loop.
func HarnessSetSettled(c *universe.Process) {
	c.HarnessSetSettled()
}

// HarnessWaitForCellOnLocalHost blocks until the local Host on this
// (host-role) Process owns the named cell, or ctx expires.
func HarnessWaitForCellOnLocalHost(c *universe.Process, ctx context.Context, cellKey string) error {
	return c.HarnessWaitForCellOnLocalHost(ctx, cellKey)
}

// HarnessWaitForCellToHostMap blocks until every key in wantKeys is present
// in this (host-role) Process's cellToHostMap, or ctx expires.
func HarnessWaitForCellToHostMap(c *universe.Process, ctx context.Context, wantKeys []string) error {
	return c.HarnessWaitForCellToHostMap(ctx, wantKeys)
}

// HarnessLocalHostCells returns a snapshot of all *Cell instances on the local
// Host of this (host-role) Process. Returns nil if no local host exists.
func HarnessLocalHostCells(c *universe.Process) []*universe.Cell {
	return c.HarnessLocalHostCells()
}

// CountRealEntities returns the number of entities with a NetworkID that are
// not replicas or ghosts (i.e. entities owned by this cell).
func CountRealEntities(w *ecs.World) int {
	count := 0
	filter := ecs.NewFilter1[component.NetworkID](w).
		Without(ecs.C[component.Replica](), ecs.C[component.Ghost]())
	query := filter.Query()
	for query.Next() {
		count++
	}
	return count
}

// WireSystem wires a system as the coordinator does — SetDeps, InitStage (if
// applicable), BindQueries, Init, BuildQueries — in one call. Use in tests
// where you want a fully-initialized system without spinning up a coordinator.
// Pass stage=nil for engine-only systems that don't embed mmokit.SystemBase.
var WireSystem = universe.WireSystem
