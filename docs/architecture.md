# Current Architecture

**Last verified:** 2026-10-30 (HEAD `f9e5ebf4`) for the spatial-profile, narrow-phase and messaging paragraphs; the rest 2026-08-23.

MMOKIT is a server-authoritative multiplayer game framework. The reusable engine lives under `pkg/`; four examples under `examples/` consume it, the largest being a reference space game and the newest a 3D reference process. Games normally import the `mmokit` facade rather than assembling engine packages directly.

The implementation carries one component set across two spatial profiles; `Config.Dimension` selects which at construction. For project scope, goals, and planned direction see [`roadmap.md`](roadmap.md) and the [modernization program](programs/modernization/README.md).

This page describes the current implementation. It is not a future design proposal.

The editable visual companion is [`architecture.excalidraw`](../architecture.excalidraw). Keep the diagram focused on durable relationships; this page remains the detailed narrative source of truth.

## Runtime topology

A `mmokit.Process` composes one or more open-set roles:

| Role | Responsibility |
| --- | --- |
| `coordinator` | MeshControl server, process registries, cell assignment, split/merge/migrate orchestration, and cluster admin state |
| `host` | Owns cells; every cell has its own ECS world, stage, and fixed-rate game loop |
| `gateway` | Terminates client HTTP, WebSocket, and optional UDP traffic; authenticates sessions and routes input/output to the owning host |
| `service` | Runs selected service kinds such as auth, chat, or game-defined services |

`--mode=all` is the development preset and includes all four roles. A service role is inert unless registered services are selected. Production can split the same game binary into independently deployed processes.

```mermaid
flowchart LR
    C[Web / native client]
    G[Gateway<br/>HTTP, WebSocket, UDP]
    H1[Host A<br/>cells and ECS loops]
    H2[Host B<br/>cells and ECS loops]
    S[Service process<br/>auth, chat, game services]
    K[Coordinator<br/>control plane and assignments]

    C -->|client protocol| G
    G <-->|MeshData: input and frames| H1
    G <-->|MeshData: input and frames| H2
    G <-->|service requests/events| S
    K -.->|MeshControl| G
    K -.->|MeshControl| H1
    K -.->|MeshControl| H2
    K -.->|MeshControl| S
    H1 <-->|MeshData: handoff and border state| H2
```

The coordinator is a control plane. Per-tick gameplay, replication payloads, and service events flow directly between gateways, hosts, and services rather than through it.

Every gateway reaches the coordinator only over its MeshControl stream, with the same client (`meshGatewayClient`): it asks `ResolveSpawn` for the spawn point and for the coordinator's verdict on the login (refused when another session for the user is active, a reconnect to the lingering session's cell when one is in its grace period), announces each session with `SessionAnnounce` before sending its player assignment, and tombstones it on disconnect, which drops the route and downgrades the user to grace. Cell ownership reaches every gateway as PeerLists. A process that runs the coordinator and a gateway (the `all` preset, or `coordinator,gateway`) serves MeshControl on an in-memory `bufconn` listener as well as on TCP when it accepts remote peers, from one gRPC server with one TLS and cluster-secret posture; its own gateway dials that listener, and `Build` returns once that gateway has registered and received its first PeerList. Such a process therefore always runs the control plane (host and gateway registries, assignment engine), with or without `--control-listen`. The coordinator registers its own gateway as `Local` (`gateway.list` marks it `*`) and reserves its ID: no stream from another process may register under it, and the in-memory listener admits no other. After a player's handoff, respawn into another cell, split, merge or migrate, the coordinator advances the session's route and tells the gateway (`UpstreamSwitch`) and the destination host (`SessionRegister`) over their MeshControl streams, its own gateway and host included. Every host, in the coordinator's process or another, reaches the coordinator over its own MeshControl stream (`meshControlClient`, one per `Host`), and split, merge and migrate commits release and rename its cells by sending it `CellRelease` and `CellRename` there and waiting for its `HostOpAck`. A host reports every player who changes cells on it, whether the destination cell is on the same host or another, as a `PlayerMigrated` over that stream. A host without the coordinator role in its process must run alone (`--mode=host --coordinator-addr=...`): `Build` refuses `host,gateway` and `host,service` without `coordinator`, whose host would have no stream to take cells from or ack their release on. A process that runs the coordinator and a host (the `all` preset, or `coordinator,host`) therefore also always runs the control plane: its host dials the in-memory listener under its own ID, which the coordinator reserves as it reserves its gateway's, and keeps the `Local` registry entry `Build` gave it. A host releasing a cell finds it in its own cell map, and drops the process's cell registry entry only while that entry still names the released cell, since a commit in the coordinator's process has already removed or replaced it. Such an in-process host shares the coordinator's state, so its stream carries cell operations only: the coordinator sends it no PeerList, `CoordTimeSync` or NetID range grant, it sends no heartbeats or re-announcements, it reads topology from the coordinator's published snapshot, and it stops with the process rather than asking to be drained.

Cell placement has two paths. The assignment pass places only orphaned cells, those with no owner or with an owner marked dead, on a live host chosen by locality-biased rendezvous hashing. It runs once the settle window (`Config.SettleWindow`) closes after the first host registers, and again one settle window after any later registration. It never releases a cell that a live host runs, so a host that joins a settled cluster receives no cells until one is orphaned. Moving a live cell is a migrate: the opt-in auto-rebalance loop (`PartitionConfig.AutoRebalance`), drain and the `cell migrate` command all start one through `BeginMigrate`, and it commits through a commit plan like split and merge. A dead host's cells are reassigned when the liveness watcher or the closed control stream marks it dead.

### Common deployments

| Deployment | Example invocation | Notes |
| --- | --- | --- |
| Single process | `--mode=all` | Coordinator, host, gateway, and service capability in one process; services still require selection/registration |
| Control plane | `--mode=coordinator` | Owns no cells unless combined with `host` |
| Remote host | `--mode=host --coordinator-addr=HOST:9100` | Registers with the coordinator and receives assignments; runs alone in its process |
| Standalone gateway | `--mode=gateway --coordinator-addr=HOST:9100` | Owns client listeners but no cells |
| Service process | `--mode=service --services=auth,chat --coordinator-addr=HOST:9100` | Runs selected registered service kinds |

The space example's distributed recipe and `examples/4node-basic` demonstrate concrete multi-process layouts:

- `cd examples/space && just distributed`
- `cd examples/4node-basic && just distributed`

## Game composition

The normal game setup sequence is:

1. Construct `mmokit.Config` and call `mmokit.New`.
2. Register cell-local state factories with `mmokit.AddState`.
3. Register entity kinds, typed input/events/operations, handlers, and player lifecycle hooks.
4. Add systems in semantic execution order.
5. Register optional services and admin panels.
6. Call `Process.Start`; explicit `Build` is only needed when callers must finish route/schema setup before listeners start.

See [`examples/simple/main.go`](../examples/simple/main.go) for the smallest composition and [`examples/space/internal/game/factory.go`](../examples/space/internal/game/factory.go) for the space game's system order.

## Per-cell simulation

Each owned cell contains an independent `Stage` backed by an Ark ECS world and `engine.GameLoop`. The default loop is 20 Hz and performs these broad phases:

1. Process connection lifecycle events and queued loop jobs.
2. Resolve pending player sessions.
3. Drain typed client input before gameplay systems.
4. Run registered systems in order, flushing deferred structural commands after each system. Replication is one of these systems; games register it last.
5. Run the Lifecycle phase: the systems registered with `Process.AddLifecycleSystem`, in order, then the game's `PreFlush` hook. A removal they request lands in this tick's flush; commands they queue are flushed at the next tick's first system boundary.
6. Flush authoritative removals, run the post-flush and post-tick hooks, and record metrics.

The engine's own share of a tick (event and job drains, session processing, the system barrier and timings, the removal flush, the tick profile and the cell metrics) allocates nothing once warm, and `TestGameLoop_SteadyStateZeroAllocs` gates it. The universe-side work inside the tick does allocate: client replication, border encode and the reflection codec. The tests `TestReplicationAllocBudget`, `TestBorderEncodeAllocBudget` and `TestReflectMarshalAllocBudget` hold each of these at its measured count and fail if it grows.

Game systems are single-writer: authoritative ECS mutation belongs on the cell-loop goroutine. Admin, service, and other off-loop work must route through `RunOnLoop`, typed commands, or another sanctioned queue. `RunOnLoop` runs inline when called from the loop itself; a job whose caller's context expires before the loop starts it is abandoned rather than applied later, and once a cell's loop exits it returns `engine.ErrLoopStopped` instead of queueing into a channel nothing drains. A cell whose loop has not started yet still accepts jobs and runs them once it starts. `Cell.Shutdown` is a latch: it stops a running loop and waits for it, then retires the cell's loop-job queue (`Engine.RetireLoop`), so jobs queued for a cell shut down before it started fail with `engine.ErrLoopStopped` and a later `Cell.Run` returns without starting a loop. It saves no game state; persistence is the game's. Off-loop code enumerates a process's cells with `Process.LocalCells()`, a copy sorted by mesh ID and taken under the process lock, because split, merge and migrate rewrite the cell set from other goroutines; the `*Cell` values it returns still route their ECS access through `RunOnLoop`. The admin entity commands (`entity.despawn`, `entity.inspect`, `entity.modify`, `entity.tp`) find an entity's owning cell the same way, reading each cell's netID index on that cell's loop and skipping a cell whose loop has stopped; they run inline only on a cell whose loop has never started (`Engine.LoopStopped` tells that apart from a stopped one). The `RouteEntityOwner` resolver (`Process.EntityHostForNetID`) uses that lookup too. A process's cells live in one registry (`pkg/universe/cell_registry.go`) guarded by `Process.mu`: its methods require the caller to hold that lock, the accessors `Process.LocalCells` and `Process.CellByID` take it themselves, and no other non-test file reads the maps (`TestNoDirectCellsReaders`). The integrity invariants take `Process.mu` before `Control.mu`, and `Process.Shutdown` empties the registry under the lock before stopping the cells outside it.

Each system's `Update` runs behind a recover barrier. A panic stops that cell for good: the tick ends at the panicking system (no later system, command flush, removal flush or replication), the panic is counted in `mmokit_system_panics_total{system}`, logged under `engine:loop` with its stack, and recorded as a `fault` commit-log event, and the loop then fails every loop job with `engine.ErrLoopStopped` and parks until the cell is shut down. A parked loop still reports `HasLoopRunning`, so callers queue and are refused rather than touching a world the panic may have left locked or half-written. `GameLoop.Run` refuses to restart a faulted loop. The faulted cell stays registered and keeps discarding its inbox and events, and senders that find its inbox full drop what they hold for it instead of retaining it; its players stay connected but receive nothing until the host restarts. Other cells on the host are unaffected. Inbox messages keep their own, different barrier (`Cell.processMessageGuarded`): a decode panic drops one frame, and a panic in a mutating handler arm is counted and forces a cluster-integrity re-assert instead of stopping the cell.

A cell never writes into another cell's 256-deep `Inbox` channel. Every message it sends another cell (border frames, actions, handoffs and their acceptances, respawn spawn transfers, forwarded input) is encoded as a MeshFrame and sent over its host's `HostNetwork` (`meshBridge`): to a cell on the same host over the host's in-memory self link, to a cell on another host over the transport to that host, and the receiving host delivers it through `HostNetwork.routeInboundFrame`. No send to a cell on the same host blocks the sender. Border frames and handoff acceptances are dropped when the self link's queue is full (each has its own recovery). Spawn transfers, cross-cell actions, handoffs and forwarded input are retained instead: a sender whose message the link refuses, or that already holds messages for that cell, queues the message itself, so order per sender and destination is kept. A cell's queue belongs to its loop goroutine and is flushed at the start of its next tick, before it drains its own inbox. A queued message is discarded only when its destination's loop has exited or faulted. Actions stop at 1,024 queued messages per destination and are dropped past that; forwarded input is refused there and stays in the handoff driver's backlog; spawn transfers and handoffs are never refused, and a handoff retry collapses onto a copy still queued. A retained handoff is never delivered once its source has abandoned it, once its destination has been renamed, or after its source cell has stopped, because the destination's acknowledgement could no longer arm the source's demote. A stopping cell gives its destinations up to 250 ms to take the rest. A message that arrives over a mesh transport (the self link, another host, or a gateway) meets a full inbox on the receiving host's goroutine, which serves every cell on the host and so neither blocks nor drops: the cell keeps it in a backlog (`Cell.deliverFromMesh`), queues every later arrival behind it so order holds, and drains it right after the inbox at the start of its next tick. The backlog holds the same classes on the same terms: a border frame is dropped rather than queued, actions and forwarded input stop at 1,024, everything else is never refused, and nothing is queued for, or kept by, a cell whose loop has exited or faulted. The `mmokit_intercell_retained_messages` gauge, `mmokit_intercell_retained_total` and `mmokit_intercell_retained_dropped_total{reason}` cover both sides, and `mesh:msg` logs each destination's high-water depth.

Cross-process MeshData traffic rides a `mesh.Transport` ([`internal/mesh`](../internal/mesh/transport.go)); `HostNetwork` is that transport plus the routing of inbound frames to the VCM, the gateway, the transfer executor, the service bus and cell inboxes. Each peer has one outbound link with a 256-deep queue drained by one goroutine, so frames reach a peer in the order they were accepted. `SendLossy` drops on a full queue; `SendOrdered` waits up to 250 ms for room, then fails as backpressure; `SendReliable` also waits up to 250 ms for the frame to be written and otherwise reports the outcome as indeterminate. The receiver learns the sender's identity once, when the link opens, never from a frame. A frame that cannot be encoded (invalid UTF-8 in a string field, or over the 16 MiB cap) is encoded before it reaches the link, so it is dropped and logged alone and `SendReliable` reports `ErrUnencodable`; the link and the frames queued around it are untouched. A failed link removes its peer and reconnects with backoff; a PeerList that drops the peer disconnects it for good. Two implementations share these semantics: gRPC over TLS between processes, and an in-memory transport that serializes each frame through protobuf as gRPC does. Every gateway reaches hosts only over its `HostNetwork`: the player assignment, the client's event and cell-routed op frames, and the disconnect go out as MeshFrames, and the frames hosts send its connections come back the same way. In the `all` preset (a gateway, a coordinator and a host in one process) the gateway and the local host each get an in-memory `HostNetwork`, linked to each other at build, and the host gets a `VirtualConnManager` as a remote host has: it registers each assigned gateway connection under a host-local ID, its cells send to clients through it, and the process's op router drains the cell-routed ops it queues, dispatching each under the username of the session it arrived for. A gateway connection ID and the cell ID for the same player differ, so code that maps a cell's connection back to the client goes through the VCM (`player.kick` does). Every cell-bearing host, in the coordinator's process (whose network is in-memory) or a remote one (gRPC), also has a self link (`HostNetwork.openSelfLink`): an in-memory transport on a network of its own, whose only peer is the host, delivering to the same handler. `HostNetwork`'s send methods pick it for the host's own ID and the transport for every other peer, so a PeerList never touches it. In-memory addresses are never published: the host and gateway registries and PeerList carry no MeshData address for them, so remote processes cannot reach the `all` preset's cells or gateway, and its gateway, which cannot dial gRPC, cannot reach a remote host that joins it. The cell-transfer executor and the service bus still reach the process's own cells directly.

The tick period, the timestep systems integrate, and the cluster-clock quantum are one value derived from `Config.TickRate`, and it is a whole number of milliseconds because `ClusterClock` quantizes a millisecond wall clock by it. Rates that do not divide 1000 round to the nearer achievable period, and the loop logs the requested and effective rates separately at startup. The coordinator's cluster clock reads its local wall clock at offset 0, and `CoordTimeSync` carries that reading.

Tests can drive time instead of waiting for it. A Process built with `Config.TickDriver` (an `engine.TickDriver`, nil in production) attaches every cell loop it builds, including the ones split, merge and migrate create, to the driver, and its `ClusterClock` reads the driver's clock. Those loops tick only when the driver steps: each step advances the clock by exactly one tick period and returns once every attached loop has finished that tick, skipping loops that have stopped, faulted, or been retired before they ran. Every Process of a test cluster shares one driver. Mesh RPC deadlines, heartbeats, settle windows and other timers still run on real time. The `pkg/universe` cluster fixtures turn it on with their `Driven` option; `mmotest` gives a hand-built cluster the same through `NewTickDriver`. A test that waits drives ticks when it waits for cell-loop work, polls a condition to a wall-clock deadline when it waits for a real-time timer or delivery, and paces its steps when cells keep moving while deliveries cross processes; the policy and the few remaining real-time sleeps are listed in `pkg/universe/cluster_fixture_test.go`. CI's `go` job fails when `go test ./...` runs past a wall-time budget.

### Entity presence

An entity's network ID can have these local representations:

- **Live:** authoritative and mutable on this cell.
- **Shadow:** destination-side warm state during authority transition.
- **Replica:** read-only border state owned by another cell.
- **Ghost:** non-authoritative transfer residue retained for protocol/lifecycle handling.

The NetID index and authority epoch protect the one-writer invariant. Bundle queries (`mmokit.Query`, the facade's only iteration API) exclude Ghost and Replica by default; a query sees neighbour-owned replicas only when it opts in with `IncludeAll()`, as the space example's NPC perception and station-proximity scans do.

### Spatial ownership and topology

World coordinates are absolute. A cell is a server-internal spatial partition identified by `cell_X_Y` or `cell_dN_X_Y`; clients do not need cell coordinates to render entities.

Hosts can own multiple cells. Dynamic partitioning uses quadtree splits and merges, while migration moves a cell between hosts. Player/entity boundary handoff uses authority epochs and a cluster commit tick so the destination promotion and source demotion share an ordering point.

Each process reads the topology (which cells exist, the host owning each, and each cell's neighbours) from an immutable, versioned `topo.Snapshot` ([`internal/topo`](../internal/topo/snapshot.go)) published through an atomic pointer, so cell loops read ownership, the cell at a world point and neighbour lists without a lock or an allocation. Neighbours are derived from the cell set in each snapshot, as a slice per direction. A process's snapshot merges two ownership writers: `cellToHostMap` (filled by `Build`, by split, merge and migrate commit steps, and on a remote host by each PeerList) and, on a coordinator, `HostRegistry`, which wins a cell both name; a registry-only cell that overlaps a mapped cell or lies inside another registry-only cell is left out, so a snapshot always holds the committed quadtree. Every change republishes under `Control.mu`, the one writer lock, and a commit step publishes its whole change at once. A gateway holds its own snapshot, replaced by each PeerList it receives, and never reads coordinator state.

## Replication and client protocol

Client traffic does not use protobuf. The client-facing protocol consists of:

- Typed reflection-codec messages for client input, server events, broadcasts, and request/response operations
- Quantized full snapshots and deltas for world replication
- Stable type IDs derived from registered Go types
- Generated TypeScript or C# clients produced from the assembled Go protocol schema
- An optional processed-input-sequence trailer on quantized frames, announced by `FrameFlagInputAck` ([`pkg/quantize/wireformat.go`](../pkg/quantize/wireformat.go)), which clients use to retire acknowledged predicted input
- An optional client-to-server `mmokit.ReplicationAck`; connections on a datagram transport advance their replication baselines on that acknowledgement rather than on transport acceptance

Channel `0x00` carries typed input/events and channel `0x01` carries operations. WebSocket and the custom UDP transport share the connection manager; [`pkg/net/README.md`](../pkg/net/README.md) is the authoritative reference for channel bytes and delivery classes.

Only server-internal MeshControl and MeshData traffic uses protobuf, with its schema in [`proto/meshpb/mesh.proto`](../proto/meshpb/mesh.proto).

### Replication path

```mermaid
flowchart LR
    ECS[Authoritative ECS components]
    R[Entity kind bindings<br/>hash and snapshot]
    A[AoI and visibility]
    D[Per-connection baseline<br/>full or delta frame]
    T[Gateway transport]
    SDK[Generated client SDK<br/>decode and interpolate]

    ECS --> R --> A --> D --> T --> SDK
```

Entity kinds are registered from component bundles. Their bindings define initial-only and changing fields, quantization, and optional custom codecs. The replication system queries spatial visibility per viewer, compares hashes, encodes full or delta payloads, and emits absolute-world state to the gateway/client.

## Messaging and operations

Use typed surfaces instead of ad-hoc frames:

| Need | API family |
| --- | --- |
| Client input | `mmokit.HandleClient[T]` |
| Server-to-client event | `mmokit.RegisterEvent[T]`, `SendEvent`, `SendEventToAll` |
| Entity/cell message | `mmokit.Handle`, `HandleAll`, `Entity.Send` |
| Request/response operation | `mmokit.RegisterOp`, `RouteGatewayLocal`, `RoutePlayerCell` |
| Operator mutation | `pkg/cmdsys` command and route |
| Cross-process service behavior | `pkg/service` kind plus MeshData routing |

`HandleClient`, `HandleAll` and `HandleAllInternal` take the owning `*Process`; `Handle` takes a `*Stage`; `RegisterEvent` and `RegisterOp` take a `WireSource` (a `*Process`, or a `*Stage` from a system's `Init()`). The four registries they write to are one `universe.WireRegistry` owned by that `Process` and injected into each of its stages, reachable as `Process.Wire()` / `Stage.Wire()`. Registries are per-process, not per-binary: two processes in one binary have two, and registration stays open for the life of the process because `initSystems` also runs on remote cell assignment and on cell split.

The `All` registration variants replay handlers onto cells created later by splits or migrations. Stage-scoped variants should only be used when a handler is intentionally local to one existing cell.

`Config.Dimension` selects the process's spatial profile at construction. It chooses behavior — the engine-level replication bindings via `system.EngineBindingSet`, the mesh border-frame header layout, whether `Config.Gravity` is accepted (Build refuses non-zero gravity in 2D), and whether spatial queries and area of interest test a sphere — and never chooses types. Both profiles are implemented: `examples/cube3d` runs `Dimension3D` end to end. A 2D process pays no additional wire bytes for any of it, on the client wire or between mesh peers. The narrow phase is three-dimensional in both profiles: sphere, box and capsule shapes (`pkg/component/core.go:69-74`) dispatch through one overlap table (`pkg/spatial/dispatch.go`) to oriented three-axis tests (`pkg/spatial/narrow3d.go`) and contact manifolds (`pkg/spatial/contact.go`), and `HashGrid.Raycast` (`pkg/spatial/ray3d.go:43`) takes a 3D segment, a layer mask and a filter.

## Persistence and world content

The core names no database driver. `pkg/persist` holds the engine persistence interfaces: the `Store` a process runs against (`Config.DBStore`, handed to services as `service.Context.DB`), its `PlayerRepository` and `AdminOperatorRepository`, and the `Opener` seam (`Config.OpenStore`) through which `Build` opens a store from `--postgres-url`. PostgreSQL is the optional `ext/postgres` module, split by ownership:

- `ext/postgres` implements `Store` and owns the engine schema migrations (player identity and admin operators). `postgres.Register` installs `Config.OpenStore`; `Build` then opens the store with every service kind's migrations and `Config.ExtraMigrations` and closes it at shutdown. A game may instead open its store with `postgres.Open` and assign `Config.DBStore`, keeping ownership. A process given `--postgres-url` without an opener (a binary that does not link `ext/postgres`) logs that it ignores the URL and runs without a store.
- `ext/auth` and `ext/chat` own their tables and migrations; a service kind that keeps its own tables reaches the pool with `postgres.PoolOf`.
- An example's own persist package owns its game configuration, player state, and game migrations; the space example's is `examples/space/internal/persist`.

The space example opens one shared pool and constructs typed repositories around it; its player flusher saves engine identity and game state in one transaction through `PlayerRepo.SaveBatchTx`, which `ext/postgres` offers beyond the driver-neutral interface. Its pure standalone gateways skip game persistence, while coordinator and host roles load the game configuration/state they need. In the generic framework, a service requires a store only when its kind declares `RequiresDB`.

The space example's hand-authored world content lives in tracked JSON under `examples/space/world/` and is loaded through its own `internal/world/jsonrepo`. Runtime editor mutations use the world repository and command path so live state and disk remain synchronized.

## Observability and administration

- Gateway HTTP defaults to `:8080` for `/ws`, `/auth` and game routes. It serves no diagnostics.
- Players authenticate over HTTPS only, through the optional `ext/auth` module, which a game links with `auth.Register`. `POST /auth/register`, `/auth/login`, `/auth/logout`, `/auth/refresh`, `/auth/change-password` and `GET /auth/me` ([`ext/auth/http.go`](../ext/auth/http.go)) keep the session in an httpOnly cookie, never in a response body. The gateway binds a WebSocket connection to that cookie at the upgrade through `Config.AuthResolver` (the core's `authn.Resolver` seam, which `auth.Register` fills with the live service, along with `Config.AuthCookieName`), and a UDP session to the key drawn with it; the op channel carries no auth operations. A second live connection for an account already online is closed without a player assignment.
- Client UDP is disabled by default; enable with `--udp-listen=:9000`. Every packet is sealed with ChaCha20-Poly1305 under per-direction keys derived from a session key the client draws over HTTPS from `POST /auth/udp-key`, and the handshake binds the session to that key's user. Source-address binding remains as defence in depth.
- MeshControl defaults to `:9100` on the coordinator. Both mesh channels run over in-memory TLS and authenticate peers with a shared cluster secret (`--cluster-secret` / `MMO_CLUSTER_SECRET`), auto-generated for self-contained role sets and required on every process of a multi-process cluster.
- The admin listener (`--admin-listen`, default port 9101) is each process's one diagnostics plane ([`admin_diagnostics.go`](../pkg/universe/admin_diagnostics.go)). A coordinator binds it by default; a host, gateway or service process binds it only when `--admin-listen` is named (or `Config.AdminListen` is set in code without binding the flags), so the processes of a one-machine cluster do not collide on port 9101. `GET /metrics` sits at its root and answers a bearer token read once at startup from `--metrics-token-file` (whitespace trimmed, at least 16 bytes, compared in constant time through SHA-256; an unreadable or short file is a startup error) or, where the dashboard is mounted, an operator session holding `admin.diagnostics`; with neither it answers 401, and a request that presents an `Authorization` header is decided by the token alone. Refusals are logged under `mesh:cell` at most once a minute. The dashboard is the optional `ext/admin` module: a game links it with `admin.Register`, which installs `Config.Admin.ServerFactory`, and it needs a store for its operators. Without the module or a store, a coordinator turns the dashboard off and logs why (an explicit `--admin-enabled` is a startup error instead) and still serves `/metrics`. On a coordinator with the dashboard enabled, `/admin/` hosts the operator UI and the operator-only diagnostics live under `/admin/api/diag/` (`commands`, `commands/{verb}`, `events`, `conn-stats`, `probe-ws`), behind the session and `admin.diagnostics` (401 without a session, 403 without the grant); `probe-ws` accepts a WebSocket upgrade only from the listener's own origin or from a client that sends no `Origin`. Other roles serve `/metrics` only.
- The same coordinator serves the Go profiler under `/admin/api/debug/pprof/` ([`admin_pprof.go`](../pkg/universe/admin_pprof.go)) to an operator session holding `admin.debug` (401 without a session or with only the scrape token, 403 without the grant; `admin.diagnostics` does not include it). It serves the index, every `runtime/pprof` named profile (`?debug=N` for text, `?gc=1` on `heap`), `profile` (CPU) and `trace`, the last two for `?seconds=` 1 to 120 with the write deadline lifted for the window; each served profile is logged under `mesh:cell` with the client IP. It is written over `runtime/pprof` and `runtime/trace`, not `net/http/pprof`, whose `init` registers an unauthenticated `/debug/pprof/` on `http.DefaultServeMux`. It does not serve `cmdline` (`--cluster-secret` and `--postgres-url` can carry secrets on the command line), `symbol`, or delta profiles (`?seconds=` on a named profile answers 400). `go tool pprof` sends no cookie: an operator signs in with `curl -c jar … /admin/api/auth/login`, downloads with `curl -b jar -o cpu.pprof …/admin/api/debug/pprof/profile?seconds=30`, and opens the file.
- Every process's `/metrics` carries the Go runtime's GC metrics, read from `runtime/metrics` on each scrape into a reused sample slice ([`pkg/metrics/runtime.go`](../pkg/metrics/runtime.go)), with no label but `le`: `mmokit_go_gc_pause_seconds` (histogram of `/sched/pauses/total/gc:seconds`, the runtime's ~160 buckets folded by upper edge onto bounds 5 µs to 100 ms; `_sum` is estimated from bucket midpoints), `mmokit_go_heap_live_bytes` and `mmokit_go_scan_heap_bytes` (gauges), `mmokit_go_heap_allocs_bytes_total` and `mmokit_go_gc_cycles_total` (counters). A name the toolchain does not export drops its family rather than reporting zero.
- An empty admin operator table gets one operator, `admin` with `*.*` grants, whose random one-time password is printed once to stderr or written with mode 0600 to `--admin-bootstrap-file`. Until that operator changes it with `admin.self.password`, its sessions reach only that verb, the session view and logout; everything else answers 403 `password change required`. Every operator may change their own password with `admin.self.password`, which requires the current one.
- Every `/admin/api` route comes from one table ([`ext/admin/access.go`](../ext/admin/access.go)) that declares its access. Login is public; logout and the session view need only a session; each read needs `admin.read.<area>` (`cluster`, `cells`, `hosts`, `gateways`, `players`, `events`, `perf`, `logs`, `audit`) and answers 403 before any work without it; the log-category toggle needs `admin.logs`. The command catalog lists, and describes, only the verbs the operator may invoke, and the panel list only the panels whose topics and initial fetch the operator may read. `/admin/api/stream` subscribes only to known topics (the engine's, plus every topic a registered panel names) the operator holds `admin.stream.<topic>` for; any other answers 403 listing them. The session view and login response carry the operator's readable areas and topics (`reads`, `topics`), which the dashboard uses to hide pages instead of matching grants itself. Grants are `cmdsys` patterns: `*.*`, `admin.*`, `admin.read.*`, and `!` denials, a literal beating a wildcard.
- Admin sessions live in the admin server's memory with a sliding TTL (8 h by default). Deleting an operator, or changing their password with `admin.operator.password` or `admin.self.password`, ends every session that operator holds, the caller's own included after a self change; a sweeper removes expired sessions every minute and stops with the server. A dashboard stream watches its session (`SessionStore.Ended`) and ends with `event: session-ended` once the session is deleted, revoked or swept, logged under `admin`. A player's password change revokes every session of the user and re-issues the caller's cookie with a fresh token; the auth service's hourly reaper deletes player sessions 7 days after they expire.
- Player and admin login run one argon2id verify on every path, an unknown username against a fixed dummy hash with the real parameters, and answer every failure a caller without the password can reach identically. Player login reveals an account's state only after the password check: a disabled account with the right password answers `ACCOUNT_LOCKED`; a locked account answers `INVALID_CREDENTIALS` whatever the password, so the lockout is not a guessing oracle. The per-IP limit runs before any argon2id work, register included.
- Every argon2id hash and verify in the process (player auth, admin login and operator verbs, chat channel passwords) holds one of `--argon2-concurrency` slots (default `GOMAXPROCS/2`, at least 1; [`ext/auth/password.go`](../ext/auth/password.go)); each module that hashes passwords applies the flag from its `Register`. Work that waits 2 s without a slot is refused and logged: HTTP 503 with `Retry-After` on `/auth/*` and admin login.
- One browser-origin allowlist, `--allowed-origins` (exact `scheme://host[:port]` origins, no wildcard; [`internal/httpserve`](../internal/httpserve/origins.go)), decides credentialed CORS on the gateway listener, the `/ws` upgrade's `Origin` check and the cross-origin check below. Empty means same-origin browser access only; a request without an `Origin` header (a native client) is not affected. A non-empty list switches the player session cookie to `SameSite=None; Secure`.
- Cross-origin (CSRF) check ([`Origins.CheckCrossOrigin`](../internal/httpserve/crossorigin.go), net/http's `CrossOriginProtection` with the allowlist as its trusted origins): a `POST`, `PUT`, `PATCH` or `DELETE` is answered 403 before its handler runs unless it carries `Sec-Fetch-Site: same-origin` (or `none`), or, without `Sec-Fetch-Site`, an `Origin` whose host is the request's `Host`, or an allowlisted `Origin`, or neither `Origin` nor `Sec-Fetch-Site` (a non-browser client such as the C# SDK or the Go bots). `same-site` is refused: `SameSite=Strict` does not stop a sibling port or subdomain. It runs on the whole gateway client listener (`/auth/*`, `POST /auth/udp-key`, `Config.HTTPRoutes` game routes), inside the auth service's own `/auth/*` handlers, and on every `/admin/api` route, login included; the admin plane passes no allowlist, since its listener serves no CORS. Refusals are logged with the method, path, `Origin`, `Sec-Fetch-Site` and client IP. The admin session cookie is `SameSite=Strict`; the player cookie is `Strict` unless the allowlist is set.
- `Config.AnonymousAuth` (a player session for every WebSocket upgrade, no login) is refused by `Build` when the gateway's client listener binds beyond loopback, which `:<port>` always does, unless `--dev-anonymous-auth` is set; a process with no client listener (`HTTPPort` < 0, no gateway role, `--dump-schema`) is not refused ([`pkg/universe/anonymous_auth.go`](../pkg/universe/anonymous_auth.go)).
- The client IP used by per-IP rate limits, lockouts, audit rows and logs (`/auth/*`, the WebSocket op-channel, admin login) is the TCP peer unless the peer is in `--trusted-proxies` (CIDR prefixes, empty by default); then it is the rightmost `X-Forwarded-For` hop that is not a trusted proxy ([`internal/httpserve`](../internal/httpserve/clientip.go)).
- Every HTTP listener sets `ReadHeaderTimeout` 10 s, `ReadTimeout` 30 s, `WriteTimeout` 60 s and `IdleTimeout` 120 s ([`internal/httpserve`](../internal/httpserve/httpserve.go)). `/ws`, `/admin/api/diag/probe-ws` and `/admin/api/stream` lift the write deadline for their own response, since a game connection or dashboard stream outlives it. JSON request bodies are capped with `http.MaxBytesReader`: 64 KiB for `/auth/*`, admin login and the log-category toggle, 1 MiB for admin command arguments. A larger body answers 413 and is not read past the cap.
- At startup a process sets the Go soft memory limit to 80% of its cgroup v2 `memory.max` when `GOMEMLIMIT` is unset and the limit is numeric, and logs the effective `GOMEMLIMIT`, `GOGC` and `GOMAXPROCS` under `mesh:cell` ([`runtime_tuning.go`](../pkg/universe/runtime_tuning.go)).
- Per-cell metrics cover tick timing, entity counts, connections, bytes, border traffic, and NetID range use (`mmokit_netid_range_used_ratio{node}`). Each cell allocates NetIDs from a range sized by the process's `NetIDAllocator`; the engine logs a warning under `engine:loop` once half of it is used and an error once an ID leaves it for the next cell's range.
- Per-system tick time is the histogram `mmokit_system_tick_seconds{node,system}` (buckets 50 µs to 100 ms, then `+Inf`; [`pkg/metrics/system_ticks.go`](../pkg/metrics/system_ticks.go)): each completed tick records every system's `Update` plus the `AfterSystem` flush of its commands, the window the console `perf` view shows. The `system` label is the registered system name, so a cell exports one series per system; a live system add or remove re-registers, and a system that stays keeps counting. A faulted tick records nothing. These series come only from the process that runs the cell: a coordinator's aggregated `/metrics` carries no per-system series for remote cells.
- `--system-alloc-sampling` (`Config.SystemAllocSampling`, off by default) adds `mmokit_system_allocs_total{node,system}`: the loop reads the runtime's `/gc/heap/allocs:objects` counter before and after each system's window, with a reused sample buffer, so sampling allocates nothing itself. The numbers are approximate. The counter covers every goroutine in the process, so with more than one cell loop each system is also billed for other cells' allocations; and even with one, the runtime adds a small-object span's allocations to the counter when the span leaves a P's cache, so a single delta can carry objects allocated earlier or by other code and miss some of the system's own. Read it as a rate over many ticks on a process running one cell loop. The exact per-system allocation signal is `mmotest.RunSystem`.
- `--trace-dir` (`Config.TraceDir`, off by default) turns on the flight recorder ([`pkg/engine/trace_recorder.go`](../pkg/engine/trace_recorder.go)): `Process.Start` creates the process's one `runtime/trace.FlightRecorder` (window at least the last 5 s, at most about 16 MiB) and installs it on every cell engine, and `Shutdown` stops it after the cells. A tick whose total time exceeds its period (the comparison behind `mmokit_tick_overbudget_ratio`) asks for a dump; the loop only checks a process-wide rate limit of one dump per minute and hands the request to the recorder's writer goroutine without blocking or allocating. The writer creates the directory 0750 if needed and writes `tick-<cell>-<tick>-<UTC time>.trace` (0640, renamed into place when complete; the cell ID with anything but letters, digits, `_` and `.` replaced by `_`), logged under `engine:loop` (or the standard logger when that category is off); a failed write is logged and nothing else happens. It runs alongside the profiler's `trace` endpoint. Open a dump with `go tool trace <file>`. The verb `debug traces [--limit=<n>]` (capability `debug.traces`) fans out to every host and lists their dumps as a table (host, name, cell, tick, size, modified), newest first, 20 by default; with no host recording it answers an empty table and a notice naming the flag. Dumps stay on the disk of the host that wrote them and are not served over HTTP.
- A console list result that also carries a non-empty `Notice string` field prints it under the table (`commit.log` and `debug traces` use it to say why the table is empty or short).
- Typed `cmdsys` verbs back both the interactive console and admin dashboard.

Use TLS certificate flags or a TLS-terminating proxy in production. Self-signed TLS and insecure auth cookies are development options only for the client-facing listeners. The mesh channels are a separate posture: they always use an in-memory self-signed certificate and dial with `InsecureSkipVerify`, because peer identity comes from the cluster secret rather than from certificate verification.

## Package boundaries

| Area | Responsibility |
| --- | --- |
| `mmokit` (module root) | Public game-facing facade and high-level registration helpers. Imported as `github.com/mmokit/mmokit` |
| `mmotest` | Public test support for game and framework systems; the facade exports no test helpers. `RunSystem` runs one system over a seeded fixture on a headless stage (no Process, network or database) and fails when its `Update` allocates in steady state. `WireSystem` runs a hand-built system through the process's system lifecycle for tests that tick it themselves. The multi-process harness (`WaitForHost`, `DispatchCellAssign`, `BroadcastPeerList`, `SetSettled`, `WaitForCellOnLocalHost`, `WaitForCellToHostMap`, `LocalHostCells`) wraps the `Process.Harness*` hooks in `pkg/universe/harness.go`, the only exported way to seed a cell layout by hand. Its driven-clock helpers (`TickDriver`, `NewTickDriver`, `DriveUntilDone`, `Advance`, `DriveUntil`, `FreeRun`) step a cluster whose processes share one `Config.TickDriver`. Its API speaks facade types, except `TickDriver`, an alias of `engine.TickDriver` because `Config.TickDriver` takes one; it builds the stage from `pkg/engine` and `pkg/universe` because the facade has no stage constructor for game code |
| `internal/tunectl` | The built-in runtime-tunable operator verbs (`tune.*`) over a system's `tune:`-tagged fields. It sits below the facade rather than in it because `mmokit.New` registers its verbs, so living at the root would make the facade depend on its own callees |
| `internal/facadetest` | The facade's black-box test suite |
| `internal/mesh` | The MeshData peer transport: the `Transport` interface, its gRPC and in-memory implementations over one shared peer table, and the cluster-secret and peer-ID stream credentials both mesh services use |
| `internal/archtest`, `internal/httpserve` | Source-level tests of module-wide rules (every `http.Server` sets all four timeouts, `examples/simple` links no optional module, the facade's exported-symbol count stays within its ratchet), and the request policy every HTTP listener shares: timeouts, the client IP behind trusted proxies, and the origin allowlist |
| `pkg/universe` | Process roles, cells/stages, topology, handoff, mesh, services, integrity checks. A cell's `(MeshID, CellID)` identity is immutable behind an atomic swap — read it via `Cell.MeshID()` / `Cell.CellID()`, or `Cell.Identity()` when both halves must agree |
| `pkg/engine` | ECS loop, systems, players, loop jobs, console foundations |
| `pkg/system` | Reusable physics, lifetime, spatial, replication, and debug systems |
| `pkg/net`, `pkg/ops` | Client transports, connection management, and operation routing |
| `pkg/replication`, `pkg/quantize` | Baselines, frame primitives, quantization, delta encoding, and the shared TypeScript client cores in [`pkg/quantize/ts/`](../pkg/quantize/ts/) — delta decoding, interpolation, clock sync, adaptive playback, prediction buffering, quaternion decode and slerp, and reconciliation pairing |
| `csharp/Mmokit.Sdk.Core` | Hand-ported C# counterparts of those cores, copied into generated SDKs by `cmd/sdkgen` |
| `pkg/cmdsys` | Routed operator commands |
| `pkg/service` | Service runtime |
| `pkg/persist`, `pkg/authn`, `pkg/admintopic` | The core's seams to the optional modules: persistence interfaces and the store opener, the player-session resolver, and the admin topic bus games publish to (`mmokit.PublishAdminTopic`; a publish with no dashboard subscribed is dropped) |
| `ext/chat` | The optional chat service: typed ops and events, channels, moderation, console verbs, its Postgres repository and migrations. A game opts in with `chat.Register`; the facade does not import it |
| `ext/auth` | The optional player auth service: HTTPS endpoints, sessions, argon2id, lockout, audit, console verbs, its Postgres repository and migrations. A game opts in with `auth.Register` |
| `ext/postgres` | The optional PostgreSQL `Store`: engine migrations, player and admin-operator repositories, `PoolOf` for services. `postgres.Register` lets a process open it from `--postgres-url` |
| `ext/admin` | The optional admin dashboard backend and the embedded `web-admin` SPA (`ext/admin/static`). A game opts in with `admin.Register` and adds panels with `admin.RegisterPanel` |
| `examples/space/internal/{game,component}` | Space-game systems, entities, rules, and components |
| `examples/space/main.go` | Space-game composition root |

Reusable packages must not import an example. Each example keeps its game code under its own `internal/` directory, so the compiler rejects such an import rather than a convention forbidding it. Game logic uses MMOKIT APIs and keeps direct Ark ECS access in framework/binding glue.

## Known work

Planned and open work is not described here: see the [roadmap](roadmap.md) open-items register and the [modernization plan](programs/modernization/plan.md). Known security limitations are in [`SECURITY.md`](../SECURITY.md).
