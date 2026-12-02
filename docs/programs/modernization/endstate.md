# Modernization endstate

Target design, adopted 2026-10-30. Describes the endstate, not current behavior; current behavior is [`docs/architecture.md`](../../architecture.md).

This is the design the [modernization program](README.md) converges on. It owns *what the finished system is*. It does not own sequencing, unit status or effort (the [plan](plan.md) does), measurements (the [evidence](evidence.md) does), or the language decision and its revisit triggers ([ADR-0001](../../adr/0001-stay-in-go.md) does).

How to read it:

- Statements are in the present tense and describe the endstate. "Replaces X" names what exists today, cited as `path:line` against HEAD `f9e5ebf4` (2026-10-30). Line numbers drift; re-check with `rg` before relying on one.
- When this document and a plan unit disagree, the unit is wrong or this document is stale: fix one of them in the same change, never leave both.
- Changing a decision recorded here that another document cites (wire format, identity, position frame, process model) needs an ADR, per [ADR-0002](../../adr/0002-documentation-model.md).

## 1. Summary

mmokit stays a Go framework for server-authoritative, spatially partitioned multiplayer games, with 2D and 3D profiles over one 3D-native type set and horizontal-only partitioning. The data plane, control plane and game-author API are rebuilt around five ideas:

1. **A once-per-entity snapshot arena with per-field change ticks.** A fixed block plus a variable-length page per entity, keyed by stable slots. Per-viewer work reads it; it never recomputes per-entity state per viewer.
2. **A single-writer coordinator actor** that publishes immutable topology snapshots and deltas. In-process mode uses the same meshpb messages as distributed mode over an in-memory transport, so there is one data path.
3. **One schema, derived from the composed `[]Module` plus the dimension profile.** It generates the Go, TypeScript and C# codecs, and every node asserts at boot that its runtime fingerprint equals the generated protocol file.
4. **One declarative `Module`** as the only way game code registers anything.
5. **Performance by construction.** The cell loop allocates nothing in steady state, game code reaches data only through cached typed handles, and every system ships with a zero-allocation test and budget telemetry. This is what makes 60 and 120 Hz simulation and dense cells viable in Go ([ADR-0001](../../adr/0001-stay-in-go.md); [evidence §5](evidence.md)).

## 2. Endstate rules

These hold everywhere in the endstate. Each is enforced by a type, a generator check, an analyzer, an archtest or a gate (§15), not by prose.

| Rule | Enforced by |
| --- | --- |
| Positions are float32 in the **base-cell frame** (§5.4). Split and merge never remap them. | `mmkvet/cellcoord`; seam bit-exactness test |
| The cell loop allocates nothing in steady state. | `AllocsPerRun == 0` gates; `mmotest.RunSystem` per system |
| Long-lived session and player state is pointer-free: indices, flat records, slabs. | archtest on registered session/player types; heap-scannable metric |
| Nothing blocks a cell loop; control traffic is never dropped (§4.4). | forced-overflow test; no blocking send API exists |
| Every ownership change goes through a commit plan. | coordinator actor is the only writer of ownership (§10) |
| The schema is generated from types and asserted at boot; schema and server bytes cannot drift. | `mmokit gen -check`; boot fingerprint assertion (§7.1) |
| Protocol registration is role-independent by construction: every role derives the protocol from the same `Modules`. | archtest comparing fingerprints across presets |
| Game code imports only the facade and its own module. | out-of-prefix module paths; depguard (§16) |
| Game code sees owned entities by default; replicas are read-only value copies (§5.3). | `Query` and `Col.GetOwned` never yield non-owned entities |
| Clients are topology-agnostic and receive absolute world coordinates. | conformance suite (§7.6) |
| The coordinator never relays payload. | `mesh.Transport` routes payload host↔gateway directly |
| Cell IDs are parsed only by `ParseCellID`. | single text syntax; no `fmt.Sscanf` |

## 3. Processes and roles

Four roles remain: `coordinator`, `host`, `gateway`, `service`. Any subset runs in one process; `all` is the default preset. Each role is a component with `Start(ctx)`/`Stop()` that depends on exactly two things: `mesh.Transport` for peer messages and `topo.View` for versioned, read-only topology. `all` runs the four components over an **in-memory `mesh.Transport`** carrying the same meshpb messages as the gRPC transport.

The process object is a thin `Node` that holds role components. Today's `Process` (77 fields, 173 methods, 21 back-pointer types; [evidence §6](evidence.md)) and its dual in-process/distributed paths go away. That removes, by construction, the class of bug where one mode works and the other does not (same-host handoff notify, distributed reconnect). Deleted:

- `cellBridge` and the gRPC and loopback bridges, and the direct `coord.Cells` delivery they performed (deleted by MOD-2.7: every cell's `meshBridge` sends over its host's network, a host's own cells over its in-memory self link);
- `localHostOps`/`remoteHostOps`;
- the `g.coord == nil` / `g.coord != nil` standalone branches in `pkg/universe/gateway.go` (9 lines today, e.g. `:314`, `:337`, `:395`);
- `buildRemoteHost`/`buildStandaloneGateway` (deleted by MOD-2.7: `buildHost` and `buildGateway` build each role whether or not the coordinator shares its process);
- the local-versus-MeshControl notify pair (deleted by MOD-2.7: every host sends `PlayerMigrated` over MeshControl, and the coordinator answers its gateway and host over MeshControl);
- the shipped `--gateway-mode=always-proxy` flag and `--inproc-transport` (deleted by MOD-2.7). The always-proxy tests re-homed onto the self link;
- the cell-transfer executor's in-process path, `localHostExecutor`, through which the dispatcher called a co-located host's executor, readiness called the orchestrator and a payload called the destination's `Receive` (deleted by MOD-2.8: commands, commit notices, aborts and readiness ride each host's MeshControl stream, payloads the mesh).

**Host processes own a small group of cells.** A Go stop-the-world pause waits for every P, so one saturated process couples every cell in it ([evidence §5](evidence.md)). The deployment unit is a host process owning a few cells, sized so its cells' replicate phases fit its cores with headroom; a machine runs several host processes. `GOMEMLIMIT` and `GOGC` are set per process (§4.7).

**Services.** Wire ops route only `RouteGatewayLocal` or `RoutePlayerCell` (`pkg/universe/wire_types.go:47-48`), so client-facing services (auth, chat) are **gateway plugins** and register on the gateway role. The `service` role remains for back-end services reached by server code (the echo service, future matchmaking).

**Cluster topic bus.** The cross-process bus (`pkg/service/bus_remote.go`, `pkg/universe/service_event_dispatch.go`) is kept, slimmed, and becomes the one cluster topic transport.

- It absorbs the three MeshControl fan-out channels: `LogBatch`, `AdminTopicEvent`, `ServiceEvent`.
- The two in-process pub/subs (`service.Bus`, `admin.TopicBus`) merge only where their drop and buffering policies are compatible; redundancy is not proven.
- Chat presence and fan-out ride this bus, so chat works across gateways. Today chat fans out over gateway-local connection maps (`ext/chat/fanout.go:14`) and `SessionEnterEvent` is process-local (`pkg/universe/gateway.go:377`). Moving chat to `ext/chat` alone does not lift the single-gateway limit; adopting the bus does.

## 4. Per-cell runtime

### 4.1 Tick phases

One goroutine per cell runs systems serially. Each tick runs explicit phases:

| Phase | Owner | What runs |
| --- | --- | --- |
| `Input` | framework | Drain the inbox, acks and client inputs. Today's loop already does this first (`pkg/engine/loop.go:265-275`); no latency gain is claimed. |
| `Simulate` | game | Systems in declared order. `.After()`/`.Before()` are validated at startup. Commands flush after each system, as today. |
| `Lifecycle` | framework + game hooks | After the last game system, before the removal flush. Death observers live here. |
| `PostFlush` | framework | Removals, arrivals, retained control-queue retries, outbox drain. |
| `Snapshot` | framework | O(E). Builds the arena and per-field change ticks (§6.2). Rotation-derived values such as `Yaw()` are computed once here. |
| `Replicate` | framework, parallel | Per-viewer selection and frame build on the host worker pool (§4.6). Runs only on replication slots (§4.3). |
| `Send` | framework | Non-blocking hand-off to gateway outboxes. |

Replicate and Send belong to the framework. That ends the "Network stays last" convention (a comment at `examples/space/internal/game/factory.go:75`, with `NetworkSystem` registered at `:115`) and space's forked Network system, which silently dropped the blink detector.

Space's death observer was the one production user of the second tick model; `examples/space/internal/game/verb_death.go:185,269` depend on it running after Network and before the flush. It is now `DeathObserverSystem`, registered with `Process.AddLifecycleSystem` at `examples/space/internal/game/factory.go:80`, which runs at exactly that point (pinned by `TestDeathObserverRunsAfterNetworkBeforeFlush`); it becomes a `Module.Lifecycle` hook when `Module` exists.

### 4.2 Cluster clock and tick timing

Exact 60 and 120 Hz are schedulable. Before MOD-3.1 they were not: the tick period was whole milliseconds because `ClusterClock` quantized a millisecond wall clock by it (archived CE-008), so 60 Hz ran at 58.8 Hz and 120 Hz at 125 Hz.

- **Rational clock.** The cluster clock is integer nanoseconds. The simulation rate is a rational `num/den` Hz. Slot `k` starts at `epoch + floor(k × den × 1e9 / num)` ns, computed from `k`, never accumulated, so there is no drift and every node computes the same grid.
- **Global slot grid.** The slot index is derived from the cluster clock, `k = slotOf(clusterNow − epoch)`, and is the same on every cell. Commit-tick handoff, producer stamps and wire ticks are slot indices on this grid; their wall times are exact functions of `k`.
- **Timer.** Each cell loop runs on a locked OS thread (`runtime.LockOSThread`) and sleeps with `clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME)` to the next slot boundary. `time.Sleep` and `time.NewTicker` wake about 0.6 ms late at p50 ([evidence §5](evidence.md)); the loop used `time.NewTicker` until MOD-3.2 put it on this timer (`pkg/engine/slot_timer.go`).
- **Fixed `dt`.** Every simulation step advances simulated time by the same `dt = den/num` s.
- `ServerConfig.TickRate` and the `tick_rate_hz` metric report the **effective** rate; `tick_rate_hz` is measured from the interval between tick starts (MOD-0.31).

### 4.3 Simulation rate and replication rate are decoupled

The simulation rate (30, 60 or 120 Hz per game) is independent of how often any viewer is sent state. Replication runs on a subset of slots, with per-entity update rates set by the priority budget (§6.6): typically 10–30 Hz near the viewer and 2–5 Hz far. No shipped dense MMO replicates at 60–120 Hz, and the bandwidth limit binds in every language ([evidence §9](evidence.md)). Client inputs are timestamped with the client's estimate of the slot they were issued for (CS2-style), so a high simulation rate improves input fidelity without raising send rate.

### 4.4 Message classes

Never block the loop, and never drop control traffic.

| Class | Messages | Overflow policy |
| --- | --- | --- |
| **Lossy, per tick** | border frames, client deltas | Bounded and latest-wins. A newer frame replaces an unsent older one. |
| **Control** | handoff, action and respawn sends (today `RequestRespawn`, `SendAction`, `SendHandoff`, `SendHandoffAccepted` at `pkg/universe/mesh_bridge.go:310,374,419,456`), `TransferFrame`, acks | Never dropped. A retained per-destination queue is retried each tick in `PostFlush`, epoch-fenced so retries are idempotent. A high-water alarm fires on growth. |

Queue overflow never disconnects a peer; only a health or lease decision can. `SendReliable` is asynchronous and reports completion through the inbox; today it can block up to its 250 ms send deadline (`internal/mesh/transport.go:58`, `internal/mesh/peers.go:301`). UDP sealing and `sendto` run on gateway sender goroutines.

### 4.5 Overrun policy: time dilation, no catch-up

A cell never runs catch-up steps to recover wall time, because a catch-up spiral turns one slow episode into many.

- If a step overruns, the cell runs its next step at the next free slot. Missed slots are not simulated: the cell's simulated time falls behind wall time, as in EVE's time dilation, and `dt` stays fixed. The step is stamped with the slot it started in (`Engine.StepSlot`, `Engine.StepTimeMs`) for its whole run, so the global grid, commit-tick handoff and client playback stay correct; clients interpolate between exact stamps and render the slowdown faithfully.
- The **dilation factor** (steps run ÷ slots elapsed, over a sliding window of the last second of steps) and the skipped-slot count are per-cell metrics, are reported to the placement controller, and the factor is sent to the cell's viewers in the owner section so clients can show it.
- Below a configured dilation floor (`Config.DilationFloor`, 0.9 by default) the cell is marked overloaded and the placement controller treats it as a split or migrate candidate (§10.3). Onset and recovery are logged, rate-limited, never per step.
- **Dilation and handoff.** Commit-tick handoff is specified in slots, and a destination that is itself dilated may never step on the commit slot. The first step at or after the commit slot is authoritative: both ends compare the commit slot with the slot their step started in, so the destination commits on its first step past a skipped commit slot and stamps its first authoritative sample at or after it ([ADR-0003](../../adr/0003-rational-cluster-clock.md) rule 7).
- Outstanding op and `RunOnLoop` jobs fail with a typed `ErrCellStopped` when a started cell stops or merges away, never before a cell starts; a cell-routed op answers its client with `OperationError` code `OpErrorCellStopped`, so no op promise is left pending.

### 4.6 Faults and the host worker pool

**Faults.** A panicking system is recovered. Its cell is marked unhealthy and drained, and the incident is reported. Today one nil dereference in a system kills every cell on the host (`pkg/engine/loop.go:277-285` has no recovery).

**Worker pool.**

- One pool of `GOMAXPROCS` workers per host process, shared by its cells.
- Each cell submits viewer chunks of 16 during `Replicate`. Arena data is read-only during the phase, guarded by a per-tick generation check.
- Each cell is capped at ⌈workers/2⌉ concurrent workers.

### 4.7 Per-tick overhead and runtime hygiene

- Entity counts come from maintained counters (`Query.Count()`), not four Ark filters built every tick (`pkg/engine/loop.go:302-308` → `pkg/universe/coordinator.go:4294`).
- Logging is `slog` with level-gated attributes. Today `logger.Log` takes an `RWMutex` read lock on every call, disabled categories included, and formats before the per-category filter, with no structured attributes (`pkg/logger/logger.go:255-266`).
- `GOMEMLIMIT` defaults to 80% of the cgroup limit, with `GOGC` tuned per deployment; with a zero-allocation loop, GC does not run in steady state.
- `default.pgo` is built from the bot-load smoke test.
- The flight recorder dumps a trace when a tick runs over budget, at most one per minute per process so a struggling host does not drown in dumps (MOD-0.30).
- Runtime, GC and per-system metrics are served on the admin listener only.

### 4.8 Configuration and entry point

- The 54-field `Config` (`pkg/universe/coordinator.go:52`) splits into `GameConfig` (Modules, simulation rate, dimension, budgets) and `DeployConfig` (roles, listeners, TLS, database, peers).
- No library code parses flags. Today `universe.New` calls `flag.Parse` when flags are unparsed (`pkg/universe/coordinator.go:949-951`). Flags are bound only in `cmd` and example `main` via `server.BindFlags(&deploy)`.
- The entry point is `server.New(game GameConfig, deploy DeployConfig, modules ...Module)`.

## 5. ECS, identity and component sets

### 5.1 ECS

Ark stays, behind `internal/ecs`. Its typed path runs at about 1 ns per entity, and it is pre-1.0, so the wrapper keeps it swappable ([evidence §4](evidence.md)).

- `mmokit gen` emits a typed iterator per query field over `ecs.FilterN`, removing the `Query[struct]` reflection overhead.
- `Col[T]` fields hold cached `Map1` handles and replace `mmokit.Get/Has/Set`, which build a map per call (about 50 ns and 2 allocations, at 193 call sites in space).
- Commands are typed data: op, entity, component ID, bytes.

### 5.2 Identity and fencing

Identity is split from fencing. Today `NetworkID.Epoch` "increments on each authority transfer" (`pkg/component/core.go:145-151`), so a reference carrying it would go stale whenever its target crossed a seam.

| Concept | Endstate |
| --- | --- |
| `NetID` | `uint64`, **never reused within a cluster's lifetime**. Issued from coordinator-leased blocks; the block size is stored with the lease, use is metered, and blocks refill at 50% use. Replaces today's per-cell ranges, where a busy cell walks silently into a neighbour's range (CE-011). |
| `Ref` | The NetID alone. Stable across transfer. A `uvarint` on the wire. |
| `Epoch` | A server-internal authority fence used only inside handoff, border, transfer and persistence fencing. Never on the client wire, never in components. |
| Slot | The per-cell dense index for a NetID. Promote (replica→owned) and demote (owned→replica) happen in place and keep the slot. |

**Resolving a Ref.**

- `Col.GetOwned(ref)` resolves through the cell's NetID→slot index and returns false for a replica.
- `Col.View(ref)` reads owned entities and replicas and returns a value copy, with slices deep-copied up to their `max=N`.
- Cross-seam effects are sent as `mmokit.CellMsg[T]{To: ref}`. The framework routes by NetID through the host's presence index and the topology snapshot to the owning cell. If the target has moved on, the message is forwarded once, then dropped with a counter.

### 5.3 Component sets

A Kind declares **every** component an entity may ever carry. Runtime-optional components are declared `opt`.

- The generated layout reserves their fields and adds a **presence bitmask**, which is a tracked field, so presence replicates, transfers and persists like any other field.
- A runtime `Add` of a component the Kind does not declare is rejected with an error and a counter.
- A module extends another module's Kind with `mmokit.Extend(ShipKind, mmokit.Opt[MiningLaser]())`; the generator composes the result.
- This replaces both meanings of `mmokit:"optional"` and closes the "optional is not absent; an entity gains a zero component on its first crossing" bug class.

**Runtime spawn.** There is exactly one runtime spawn path: the generated `AsteroidKind.Spawn(s.Commands(), Asteroid{...}) mmokit.Ref`. The NetID is allocated immediately from the cell's leased block, so the returned Ref is usable in the same tick. `CellCoord` and the zero `Velocity` are assigned at flush, as `Stage.Spawn` does today. `Stage.Spawn` is allowed only in genesis hooks.

### 5.4 Positions: the base-cell frame

Position storage is float32 (`X, Y, Z`) **relative to the origin of the entity's base cell**: the depth-0 cell named by its `CellCoord`, sized by the process's base cell size (`pkg/coords/coords.go:13`, default 8192, about 0.001 units worst-case precision). This is the frame used today, kept deliberately:

- **Split and merge never remap positions.** Sub-cells route topology only. A previous attempt to remap positions into sub-cell-local frames on split broke every consumer of the base cell size; it is not revisited.
- **One frame per cell world.** Every owned entity of a cell shares its root cell's frame. Replicas from another base cell are rebased into the receiving root cell's frame on ingest, as the border receive path does today (`pkg/universe/stage.go:1308-1315`), so their coordinates may fall slightly outside `[0, CellSize)` with no precision loss near the seam. Game systems do relative math on `Position` with no partition awareness.
- **Rebasing happens once, at a base-cell crossing.** An owned entity that moves into another base cell is rebased exactly once, at transfer, with its `CellCoord` updated.
- **Boundary type.** Anywhere state leaves the cell's frame — `Res[T]` state, persistence, `CellMsg`, op responses, Split predicates — game code uses `mmokit.WorldPos`: absolute world coordinates in float64, the same coordinates clients see. It replaces `pkg/coords.WorldPos` (cell index plus local offset, `pkg/coords/coords.go:22`). Conversion goes only through `s.ToWorld(p)` and `s.FromWorld(w)`.
- `mmkvet/cellcoord` flags storing a raw `Position` in any `Res`, persisted or message type, and flags `CellCoord` arithmetic.
- Clients keep receiving absolute world coordinates (`docs/architecture.md:104`). Partitioning stays horizontal-only; `Z` is never partitioned.

## 6. Replication pipeline (`internal/repl`)

### 6.1 Per-cell data layout

```text
slots      : NetID→slot map (ingress only), freelist, slotGen[] (internal reuse guard)
arena[cur] : fixed slab + off[slot] uint32; per-kind layout = public | owner blocks
             (+ presence bitmask field when the kind has opt components)
var[cur]   : var page: per var field an (offset,len) entry in the fixed block, bytes in a spill slab
arena[prev], var[prev] : previous snapshot (double-buffered)
fct[slot]  : [F]uint32 per-field last-changed tick (F ≤ 32 inline, else spill page; presence = 1 field)
vis[v]     : []uint64 visibility bitset by slot
pexit[v]   : []uint64 pending-exit bitset (retained until the exit is acked)
acked[v]   : paged []uint32 ackedTick by slot (256-slot pages on first visibility)
prio[v]    : paged []float32 priority accumulator
ring[v]    : time-sized datagram ring (≥ 1 s) {seq, tick, slots []uint32}
memo       : per tick, per slot, a small array of (mask, offset, len) — no map
```

All of it is preallocated and reused: steady-state replication allocates nothing. The paged `acked` and `prio` arrays cost about 800 KB per dense cell (8 B × 100 viewers × 1000 slots); a sparse world with 1000 viewers × 20k slots relies on paging to stay bounded.

### 6.2 Snapshot, once per entity

The generated `AppendSnapshot(dst, var, row)` writes the quantized fixed layout plus the var page once per entity per snapshot. Positions stay raw float32; velocity, rotation and sizes are quantized.

- **Fixed fields:** a word-wise `uint64` XOR against `arena[prev]` finds changed fields.
- **Var fields:** changed if the length differs or `memcmp` differs. A changed var field is re-sent whole, bounded by its `max=N`.
- **Recording:** `fct[slot][f] = tick` for each changed field.
- Comparing quantized bytes removes today's spurious changes from hashing unquantized floats (the "identical after quantization despite hash change" path at `pkg/system/replication.go:1520`).
- Var-tail bindings become generated `slice max=N` fields. That deletes `pkg/system/var_tail_binding.go`, space's `HashStatusEffects`/`HashInventoryItems` (`examples/space/internal/game/var_tail_bindings.go:35,89`), and the public `mmokit.Hasher` (`mmokit.go:716-717`).

Also deleted: `hash()`/`initialHash()` on every binding, the `toFloat32(any)` converters (`pkg/system/field_writers.go:121-271`), and the reflection boxing that accounts for most per-pair allocations today ([evidence §2](evidence.md)). The `initial` tag goes: under the per-field-tick rule every field is sent on enter, and a field that never changes is never re-sent.

### 6.3 Visibility

Visibility is computed in parallel per viewer.

- A dense SoA grid replaces `map[BucketKey]` and the 56-byte `Entry` copies of `HashGrid.QueryRadius` (`pkg/spatial/grid.go:221`).
- The grid keeps the spherical AoI and its acceptance test: a viewer above the world does not see everything under it.
- Candidates are computed once per occupied grid cell, then refined per viewer by radius.
- **Relevance hook**, replacing the inert `RelevancyProvider` (`pkg/system/replication.go:125-129`, consulted at `:1329`):
  - an `Interest` channel mask (team, instance, phase) ANDed into the bitset, at one AND per pair;
  - an optional generated per-kind predicate for stealth and fog-of-war, with a documented per-pair cost.
- `entered = cur &^ last`, `exited = last &^ cur`. Exits go into `pexit`.
- This deletes the per-viewer `currentVisible` map (`pkg/system/replication.go:1261`) and the three `BaselineStore` maps (`pkg/replication/baseline.go:155-157`).

### 6.4 Delta rule

For a visible slot, `mask = {f : fct[slot][f] > acked[v][slot]}`. The entry carries the *current* value of every field in `mask` and is never truncated.

- **Cost:** O(F) compares per pair, independent of lag. No baseline bytes are stored, which deletes the per-pair `make`+`copy` (`pkg/system/replication.go:1469,1525,1540`).
- **Enter:** a never-acked slot (`acked = 0`) gets every field; enter is the zero case.
- **Authority change does not reset acks.** Slot and `acked` survive promote and demote, so a crowd crossing a seam costs only the fields that changed. Replica freshness comes from the full-precision border tail (§6.9).
- **Exit:** retained in `pexit` until a datagram carrying it is acked. When the exit is acked, `acked[slot] = 0` and `vis` is cleared, so a later re-enter sends a full entry.
- **Owner change:** the new owner's owner block starts at `acked = 0`, so owner fields are re-sent.
- **Viewer moves cells:** the viewer gets a new **stream generation** with all acks zero. That is the fresh-destination-snapshot invariant, scoped to the viewer's own cell change.

### 6.5 Acks are per datagram

A tick can span several datagrams. An ack for datagram `S` sets `acked[slot] = max(acked[slot], ring[S].tick)` only for slots carried in `S`. A lost datagram simply leaves its slots' masks larger next time. This replaces the `AckReliable`/`AckExplicit`/tracked-receipt branches (`pkg/system/replication.go:1623-1707`), the one-attempt-in-flight stall left as CE-003's residual, `forceFresh`, and any dependence on IP fragmentation (WS-013). The ring is sized by time (at least 1 s), so far clients' acks do not fall off it.

**Client apply rules:**

- Apply an entry only if `frameTick > lastAppliedTick[netID]`.
- On Exit, keep a tombstone `(netID, exitTick)` for the ring horizon and drop any entry with `frameTick ≤ exitTick`. This handles an Update reordered after an Exit, and exit-then-re-enter.
- Drop any datagram whose stream generation is older than the current one (never-downgrade, matching today's VCM rule).

### 6.6 Selection and budget

- The priority accumulator adds `kindWeight × distanceFalloff × (tick − lastSent)` each replication slot.
- Tier schedules are globally aligned per slot: `(tick + phase(slot)) % p == 0`. This is how near entities replicate at 10–30 Hz and far ones at 2–5 Hz while simulation runs at 30–120 Hz (§4.3).
- Order:
  1. The owner block and exits first.
  2. Enters draw from a separate **enter budget**, nearest first, spread over several ticks, so a cell arrival does not burst about 20 KB.
  3. Updates by top-k priority until the per-viewer byte budget is spent (default 48 KB/s, configurable per game).
  4. Deferred entries keep accumulating priority.
- Entry sizes are known from mask × layout, which makes bandwidth scheduling real (CE-007).
- This deletes the inert `TierProvider`/`PriorityProvider` and the write-only accumulator (`pkg/system/replication.go:131-149`, `:1442-1473`).

### 6.7 Memo

Encoded entries are cached per tick in a per-slot array of `(mask, offset, len)`, with a linear probe over a handful of entries and no hash map. Movers produce the same mask (position plus velocity) for almost every viewer whatever their ack lag, so the hit rate survives budgeting and loss.

### 6.8 Frame build

- Entries are written straight into a per-viewer buffer with headroom reserved for the transport header and AEAD tag.
- Datagrams carry at most 1,200 B of payload, and each decodes on its own.
- Within each datagram section the builder sorts selected slots by NetID (k ≤ about 60: insertion or radix sort) so NetID deltas stay small.
- Owner-scoped fields (`net:"…,owner"`) ride the viewer's own frame. That deletes space's per-viewer owner-state re-encode (`examples/space/internal/game/system_network.go:110-283`).
- Blink detection is owned by the framework and always on.

### 6.9 Border and transfer: a separate full-precision layout

The client arena is quantized and covers only `net:` fields. The border and transfer tail is a **different, server-internal layout** that carries every transferable field, tagged and untagged, at full precision. It uses the generator-owned `skipOnTransfer` set (all five core types) and `skipOnBorder` set (four: `Collider` rides the border tail; the header carries only its radius). Only the snapshot pass and change detection are shared with the client arena, not the bytes.

- **Send side:** one spatial pass near the edges assigns each entity to its one to three neighbour directions, using slice-per-direction maps (several sub-cells can share a direction). This replaces the per-neighbour `ecs.NewFilter4` scan, the closure per candidate and serialize-plus-`bytes.Equal` (`pkg/universe/border_replication.go:120,182,229`).
- **Receive side:** zero-copy subslices decoded into two reused swap maps, replacing the per-frame map at `pkg/universe/stage.go:1317`.
- **Promote:** all components are de-staled from the fresh replica, not only motion.
- **Gate:** a test promotes a replica across a seam and asserts bit-exact component equality.
- `TransferFrame` keeps carrying the epoch as the fence.

### 6.10 Viewer lifecycle

| Event | Behavior |
| --- | --- |
| Join | Stream generation `g = 1`, all acks zero. The viewer's own entity is entered first. |
| Viewer crosses A→B | B opens stream `g+1` and sends a full snapshot, with enters spread by the enter budget; the last enter section carries a `complete` flag. A deactivates the viewer at handoff commit and **sends no farewell at all**, so there is exactly one writer per generation. The client keeps generation-`g` entities until `g+1` signals `complete`, then drops those `g+1` did not enter. The viewer's own NetID is never dropped. This removes the dual-viewer race and the farewell blackout by construction. |
| Reconnect | The coordinator resolves the owning cell (`ResolveSpawn(user_id)`); that cell opens a new generation with a fresh snapshot. |
| Slot reuse | `slotGen` increments and `acked`/`vis` reset. NetIDs are never reused, so this is a server-internal guard only. |

The properties pinned today by `pkg/system/replication_*_test.go`, `pkg/system/lossy_link_test.go` and the `pkg/universe` handoff regressions (farewell excludes self, dual-viewer race, VCM never-downgrade, split/merge) are the oracle for the replication model test. They are ported, not rewritten.

### 6.11 Mesh data plane

- Each host sends one `GatewayBatch{tick, [(connID, frame)]}` per gateway per replication tick and gets one batched receipt back. This replaces a gRPC message plus a receipt per viewer per tick (`pkg/universe/virtual_conn_manager.go:287-324`, `pkg/universe/host_network.go:420`).
- Peer IDs are interned as `uint16`.
- Lossy batches are latest-wins; control messages use the retained class (§4.4).
- Everything rides the existing mTLS gRPC stream.

## 7. Wire v3 and codegen

### 7.1 One schema source

Go types plus tags are the only schema. `mmokit gen` reads them statically through `golang.org/x/tools/go/packages` and composes them through `[]Module`.

- A per-package `go generate` emits that package's codecs, type IDs, Kinds, iterators, `Derive` stubs, access sets (§14) and `moduleGen`.
- `mmokit gen -game ./examples/space` composes the game's `Modules` with each supported dimension profile and emits `protocol.<dimension>.json`, checked in and reviewed as a diff. These replace `testdata/schema/*.json` and today's boot-plus-PostgreSQL `--dump-schema`.
- **The fingerprint is computed at runtime** from the composed Modules plus `GameConfig.Dimension`, keeping CE-009's purpose: a 2D client is refused by a 3D server (`fingerprint.go`, `protocol.go:24-28`, `pkg/universe/schema_gate.go`).
- At boot, with no database, the node asserts its runtime fingerprint equals `sha256(JCS(protocol.<dimension>.json))` of the embedded file. CI runs `mmokit gen -check`. A stale `go generate` is a compile error because Kinds and `moduleGen` are generated identifiers.
- Role independence needs no explanation any more: every role derives the protocol from the same `Modules`. That deletes the rationale at `examples/space/internal/game/factory.go:35-54` and `examples/space/internal/game/protocol_role_independence_test.go`; one archtest compares fingerprints across presets.

`mmokit sdk` reads only the protocol files and emits the TS SDK, the C# SDK (committed and golden-checked, which it is not today), the **Go client SDK**, and the admin DTO and verb-schema TS types. The Go client SDK replaces the hand-written bot decoder and takes over `pkg/net/udpclient`'s role as the Go-side UDP interop oracle before that package is deleted; it is also the model-test client.

### 7.2 Type IDs

Wire type IDs are `fnv32a("<Module.Name>.<WireName>")`. `WireName` defaults to the Go type name and is overridable with `net:"msg,name=…"`. Collisions are rejected at generate time. The same scheme covers the cluster topic bus and `CellMsg`. This replaces `fnv32a(reflect.Type.String())`, which qualifies by Go package name (`pkg/universe/wire_types.go`, `TypeIDOf`), so renaming a Go package no longer breaks the wire.

### 7.3 Encoding table

One row per encoding in `cmd/mmokit/encodings.go`, `{name, size, goRW, tsRW, csRW, tsType, csType}`, replaces the per-language encoding switches.

| Encoding | Wire | Go | TS | C# | Notes |
| --- | --- | --- | --- | --- | --- |
| `bool`, `u8/u16/u32/u64`, `i32/i64` | 1 / 1–8 B LE | native | `boolean`/`number`/`bigint` | native | |
| `uvarint`/`varint` | 1–10 B (zigzag) | `uint64`/`int64` | `number` | `ulong`/`long` | IDs, lengths, counts, enums |
| `f32` | 4 B LE | `float32` | `number` | `float` | Positions, never quantized |
| `q8`/`q16 range=a:b` | 1/2 B | `float32` | `number` | `float` | |
| `qvel scale=N` | 2 B per axis | `Vec3` | `{x,y,z}` | `Vector3` | Profile picks 2 or 3 axes |
| `qangle` / `qquat` / `qnorm` | 1–2 / 7 / 2 B | | | | 2D yaw / 3D rotation |
| `ref` | uvarint NetID | `mmokit.Ref` | `Ref` | `Ref` | Stable across transfer; no epoch on the client wire |
| `string max=N`, `bytes max=N` | uvarint len + data | | | | Var page in the arena |
| `slice max=N`, `struct`, `enum` | uvarint count + elems / concat / uvarint | | | | Var page in the arena |

Strict-length and allocation-budget decode semantics (today in `pkg/universe/reflect_marshal.go`) are kept and emitted by the generator. `mmokit gen` also emits a tag reference (`docs/tags.md`, generated), and tag errors suggest the nearest valid encoding.

### 7.4 Tick frame

```text
session = at join: epochUs u64 (cluster clock), rateNum uvarint, rateDen uvarint,
          replication slot divisor, streamGen
hdr     = kind u8 | streamGen uvarint | seq uvarint | tick uvarint | inputAck uvarint
section = tag u8 | len uvarint | body   (Enter | Update | Exit | Owner | Events); Enter may carry `complete`
entry   = netID-delta uvarint | mask uvarint | [stampDelta svarint] | fields
          (mask bit 0 = producer-stamp override: producer tick − frame tick, for border
           replicas and other non-local producers; kind only on enters)
```

Little-endian with varints throughout. Because the rational cluster clock (§4.2) makes every slot's time an exact function of its index, the header carries the slot index and no separate time field: the client computes `epoch + slotTime(tick)` exactly. The owner section carries the cell's dilation factor (§4.5).

Today every entry carries an 8-byte `producedAtMs`, because replicas relay their producer's cluster-clock stamp verbatim (`pkg/system/replication.go:837-839`, `pkg/universe/border_replication.go:193-202`), and client playback reads that per-entity stamp. v3 keeps the invariant at about one byte, on replica entries only. A golden pins a replica entry whose stamp differs from its frame's.

Entry cost falls from 35 B (19 B of header) to about 18–21 B for an all-moving entry ([evidence §8](evidence.md)). The byte budget (§6.6) is the real control: 48 KB/s at a 20 Hz replication rate is about 2.4 KB per tick.

### 7.5 Client cores and prediction kernels

- One npm package `@mmokit/client` and one UPM package `com.mmokit.client`. Each is a thin hand-written runtime (playback, interpolation, clock sync, reconciliation, prediction buffer, transports, tombstones, stream generations, per-datagram acks) plus generated per-game code. There is no single compiled cross-language core.
- The three generated copies of the TS `_core` collapse into one published package (`pkg/quantize/ts` today), by changing the generator.
- Decoders patch baselines in place. The C# ChaCha20 has a `Span` API.
- **Prediction kernels are a Module element.** `mmokit.Kernel` names a pure Go function (for example ship dynamics). The generator emits golden vectors and TS and C# stub signatures; CI asserts that the hand-ported TS and C# kernels match the vectors.

### 7.6 Parity and conformance testing

1. **Wire vectors** (`testdata/wire/v3/*.bin` plus manifest), written by Go and asserted by bun, dotnet and the Go SDK.
2. **Client-logic vectors**, emitted by the TS reference under bun and asserted by dotnet. This deletes `cmd/csharp-golden/playback_ref.go`.
3. **Kernel vectors** (§7.5).
4. **Differential fuzzing**: generated codecs against each other in all three languages. The fuzz job is blocking.
5. **Black-box conformance**: join, move, split, merge, migrate, reconnect and bot-load against `all` and `4node`, over every transport.

## 8. Gateway and transports

The gateway is event-driven. Read pumps push into per-CPU MPSC queues, and sessions live in an immutable snapshot map. This deletes the 1 ms ticker per connection (`pkg/universe/gateway.go:699`) and the 5 ms ops-router poll (`pkg/ops/router.go:126`).

Before routing an input, the generated decoder checks range and NaN and enforces the input's declared rate (token bucket) and delivery class. One `Session` exposes `Reliable` and `Datagram` channels over three transports:

| Client | Primary | Fallback |
| --- | --- | --- |
| TS (browser) | WebTransport (ticket auth) | WebSocket |
| C# Unity native | UDP v2 | WebSocket |
| C# Unity WebGL | WebSocket through a jslib bridge | WebTransport through jslib later |
| Go SDK (bots, tests) | all three | |

**WebTransport** (quic-go/webtransport-go) carries state in datagrams and events/ops on one bidirectional stream. It ships only at security parity:

- **Auth.** Cookies are not assumed to reach the WT handshake. `/auth/wt-ticket` issues a short-lived, single-use ticket over HTTPS, following the `/auth/udp-key` pattern that refuses plaintext listeners (`pkg/universe/udp_key_http.go:73`). The ticket is presented on the CONNECT path; replay is rejected.
- **CONNECT checks.** `Origin` against the single origin allowlist (§9), the schema gate, and session binding. Datagrams are accepted only on the authenticated session.
- **Certificates.** Real certificates in production; in development, `serverCertificateHashes` with certificates valid at most 14 days, rotated by `mmokit dev-cert`.
- **Deployment.** WT needs UDP reachability. Behind L4 load balancers that cannot carry UDP, gateways are addressed directly and the HTTPS ticket response names the gateway; otherwise clients use WebSocket.

**Native UDP v2** keeps the existing protocol: ChaCha20-Poly1305 envelope, HKDF directional keys and counter nonces, a replay window that advances only after authentication, a stateless cookie, and the key issued over HTTPS. A small reliable-ordered sub-channel carries events and ops; today's experimental layer (`pkg/net/udp_transport.go:173`) is hardened. Senders use `sendmmsg` (`x/net/ipv4.WriteBatch`) and GSO and seal in place.

**WebSocket** is reliable only. The datagram class is emulated as latest-wins with stale-frame drop. One write deadline per connection and one message per viewer per replication tick.

**Compression.** Datagrams are not compressed. The reliable stream uses zstd with a per-game dictionary (`mmokit dict`) for messages of at least 256 B. Large one-shot payloads carry a `compress` schema flag. Decoders: `klauspost/compress` (Go), fzstd (JS), ZstdSharp (C#).

## 9. Security posture

The holes found in the 2026-10-30 review are listed with file:line in [evidence §7](evidence.md) and closed by the plan. The endstate properties they establish:

- **One admin plane.** `/metrics`, `/commands`, `/events`, `/debug/*`, pprof and runtime metrics are served only on the authenticated admin listener, never the public gateway mux. No diagnostic endpoint skips TLS verification. `/metrics` answers a bearer scrape token (`--metrics-token-file`) or an operator session holding `admin.diagnostics`; the other diagnostics are operator-only, under the admin path (`/admin/api/diag/`) on the coordinator. Non-coordinator roles serve `/metrics` only, on an admin listener bound only when `--admin-listen` is set explicitly (MOD-0.7, owner decision 2026-11-30).
- **RBAC everywhere.** Every admin read, verb and SSE topic is authorized; a stream subscribes only to topics the operator may read.
- **No default credentials.** First run generates a one-time operator credential; nothing is seeded with full privileges.
- **Cookies.** Admin and player cookies are `Secure`, `HttpOnly` and `SameSite` by default, including when TLS is configured; `--dev-insecure-cookie` remains a local-HTTP-only escape hatch. Loopback detection has one implementation.
- **Sessions.** Revoked when the operator is deleted or changes password; expired sessions are swept.
- **HTTP hardening.** Every `http.Server` sets `ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout` and `IdleTimeout`; every JSON body is read through `MaxBytesReader`.
- **Login.** Uniform failure responses and timing (a dummy argon2id verify on the not-found path; account state revealed only after the password check). argon2id runs behind a semaphore.
- **Client IP.** Taken from the rightmost trusted-proxy `X-Forwarded-For` hop.
- **Origins.** One origin allowlist serves CORS, WebSocket and WebTransport.
- **Audit.** `cmd:"…,secret"` arguments are redacted structurally before any audit sink sees them.
- **Loop ownership.** Off-loop reads of ECS or topology state (such as NetID lookups from admin builtins) go through `RunOnLoop` or the topology snapshot; no exported mutable topology map exists.
- **Kept as is:** mesh mTLS with identity binding (CE-006), default-deny inbound wire events, strict-length and allocation-budget decoding, the UDP envelope (§8).

## 10. Control plane and failure model (`internal/coord`, `internal/agent`, `internal/topo`)

### 10.1 Coordinator actor

The coordinator is a single-goroutine actor with a typed mailbox. No step blocks the actor: commit-plan steps that fan out `RunOnLoop` scans or host RPCs are asynchronous continuations that post results back to the mailbox. The actor owns:

- a generic `peerRegistry[T]` with per-kind extras (host cell ownership, gateway sessions);
- the session directory, the service registry and the NetID lease table;
- **one placement controller** that emits Split, Merge and Migrate intents, replacing `partitionMonitor`, `rebalanceLoop` and `assignmentEngine`.

**Clock sync is served outside the mailbox**, from lock-free atomics. Replies queued behind commit steps would add asymmetric delay and skew the offsets that producer stamps and commit-tick handoff depend on.

The coordinator imports no Ark, no postgres and no auth (today `pkg/universe/coordinator.go:249,396,468` pull in postgres and auth).

### 10.2 Commit plans and leases

- Every ownership change goes through a commit plan. Nothing moves a live cell outside one. The post-settle `go e.rebalance()` that did so with a cold release-and-assign was removed in MOD-0.21a; a migrate whose source release fails still flips ownership today; MOD-3.14 adds a reversible source quiesce before the flip.
- Shared steps (`ApplyRegistryDelta`, `BroadcastPeerList`, `ReleaseHost`) are generic step constructors that keep distinct commit-log names; `PrimeCooldowns` stays per plan.
- A per-cell **lease** is coordinator-internal plan exclusion; today only cooldowns prevent overlap (`pkg/universe/cell_transfer.go:304` onward). A lease never substitutes for epoch fencing on hosts.

### 10.3 Topology

- `topo.Snapshot{version, cells map[CellID]CellInfo, owner, neighbors[dir][]CellID}`, keyed by a packed `uint64` CellID, with neighbours as slices per direction.
- The coordinator sends `TopologyDelta{from, to, ops}`, and a full snapshot only on (re)register. That lifts the full-PeerList broadcast ceiling from tens of peers to hundreds.
- The host agent publishes through `atomic.Pointer`, so cell loops read topology lock-free and allocation-free. This replaces the unlocked `Cells`/`CellOwner` reads (`pkg/universe/mesh_bridge.go:385,429,465,484`, `pkg/universe/partition_monitor.go:52`, `pkg/universe/integrity.go:82,214`) and retires the `Process.mu`→`Control.mu` lock-order rule.
- `ParseCellID` stays the only text syntax.
- The placement controller consumes per-cell load, dilation factor (§4.5) and per-system budget telemetry (§12).

### 10.4 Invariants

An incremental per-cell NetID presence index replaces the sequential `RunOnLoop` scans per commit, which makes always-on invariants affordable. `InvariantLog` is the default; today `InvariantOff` is (`pkg/universe/integrity.go:20`).

### 10.5 Failure semantics

| Failure | Endstate behavior |
| --- | --- |
| **Coordinator restart** | No HA (see §18). The coordinator persists only NetID lease high-water marks and a placement epoch. On restart it rebuilds assignment from host re-registration (owned cells plus epochs) and the session directory from gateway re-registration. Hosts keep ticking meanwhile; in-flight plans abort and are retried. |
| **Gateway crash** | Clients resume with an HTTPS-issued resume ticket on any gateway (WS-007). The host keeps the entity in the existing disconnect grace; the tombstone downgrades to grace, not removal. |
| **Host death** | Orphaned cells are reassigned. Each new cell runs **genesis** for world content from deterministic seeds. Players reload from their last epoch-fenced save (§11). `Res[T]` restores from its last `persist:"cell"` checkpoint if declared, otherwise from genesis. Genesis never runs on split or merge results. |
| **Lost handoff ack** | The three-phase handoff (WS-012) closes CE-004's bounded double-authority residual. Leases do not close it. |
| **Overloaded cell** | Time dilation (§4.5); below the dilation floor the placement controller splits or migrates it. |

**Logic hot-swap** is a rolling host replacement: start hosts on the new binary, migrate cells to them through commit plans, drain the old hosts. It requires an equal schema fingerprint, so logic can change this way and protocol cannot. The control plane orchestrates it as a deploy that gates on health, halts on failure and can abort back to the old hosts (MOD-9.16); MOD-9.16 first settles the best zero-downtime strategy in an ADR, which may revise this paragraph.

## 11. Persistence

- **Migrations:** one runner with a track per module and an expand/contract discipline for rolling deploys (WS-010).
- **Generated DTOs:** `persist:"player"` tags are opt-in, and the generator produces the DTO and converters. That collapses space's four `Equipment` representations and four `BankContents` builders.
- **Non-player state:** `persist:"cell"` on a `Res[T]` opts into periodic checkpoints.
- **Write-behind, epoch-fenced saves.** Every player save carries `(epoch, saveTick)` and executes `UPDATE … WHERE epoch < $epoch OR (epoch = $epoch AND save_tick < $tick)`. At handoff commit the source flushes or abandons its pending write for that entity, and the destination owns the next save. A test delays a source flush past a destination save and asserts no rollback. This closes the clone-and-loot class; today's space `PlayerFlusher` (`examples/space/internal/persist/repository.go`) has no such column.
- Interfaces that only pretend to be generic go away (for example `pgx.Tx` leaking through `SaveBatchTx`).
- Engine persistence interfaces stay in the core; the postgres implementation lives in `ext/postgres`.

## 12. Ops, admin and observability

- **cmdsys stays the single verb path**, typed as `cmdsys.Register[Args, Result]` with an on-loop variant. Console and HTTP admin share the same command, RBAC and audit path.
- Every verb returns table rows; none hand-formats text.
- Builtins move from `pkg/universe` to `ext/admin/verbs`.
- `web-admin/src/lib/types.ts`, today hand-maintained to mirror `ext/admin/view.go`, is generated by `mmokit sdk`.
- **Logging:** `slog` JSON.
- **Metrics:** Prometheus/OTel histograms. `tick_rate_hz` is the effective rate, from the interval between tick starts, and `quantile="0.5"` is a real median (both since MOD-0.31).
- **Per-system budget telemetry:** every system's tick time is a metric and appears in the admin dashboard, with an alert when a system exceeds a configured share of the tick budget. Allocations per system are sampled from the runtime's heap counter, which the Go runtime advances a whole span at a time, so they are a rate over many ticks, never a per-tick value; the exact per-system allocation signal is `mmotest.RunSystem` (MOD-0.6 measured this; [evidence-2026-11-25](evidence-2026-11-25.md) §8).
- **Per-cell:** dilation factor, retained control-queue depth, enter-budget backlog and bytes per viewer.

## 13. Game-author API

### 13.1 Sample module

```go
// examples/space/features/mining/mining.go   (module github.com/mmokit/space)
package mining

//go:generate go run github.com/mmokit/mmokit/cmd/mmokit gen

import (
	"time"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/space/features/ships"
)

// Component on an asteroid. Tagged fields replicate. Untagged fields are
// server-only: they transfer at full precision but are never sent and never
// persisted (persistence is opt-in: persist:"player" / persist:"cell").
type Ore struct {
	Amount float32 `net:"q16,range=0:10000"`
	Grade  uint8   `net:"u8"` // never changes after spawn, so it is sent once, on enter
}

// Runtime-optional component on a ship (declared via Extend below).
type MiningLaser struct {
	Target mmokit.Ref `net:"ref"`
	Power  float32    `net:"q8,range=0:1"`
	Heat   float32    `net:"q8,range=0:1,owner"` // only the controlling player's client
}

// Kind: every component an asteroid may carry. Core components are
// framework-owned; a net: tag on them fails at generate time.
type Asteroid struct {
	Pos   *mmokit.Position
	Shape *mmokit.Collider
	Ore   *Ore
}

// Input (client -> server). Rate, delivery, range and NaN checks run in the
// generated decoder and the gateway before the handler is called.
type StartMining struct {
	_      struct{}   `net:"input,rate=10/s,delivery=reliable"`
	Target mmokit.Ref `net:"ref"`
	Power  float32    `net:"f32,range=0:1"`
}

// Event (server -> clients whose AoI contains the anchor).
type OreDepleted struct {
	Rock mmokit.Ref `net:"ref,anchor"`
}

// Op (request/response on channel 0x01).
type SurveyRequest struct {
	Radius float32 `net:"f32,range=0:2000"`
}
type SurveyResult struct {
	Rocks []RockInfo `net:"slice,max=64"`
}
type RockInfo struct {
	Rock   mmokit.Ref `net:"ref"`
	Amount float32    `net:"f32"`
}

// Cross-seam message, routed by NetID to whichever cell owns the target.
type DrainOre struct {
	Rock   mmokit.Ref
	Amount float32
	Miner  mmokit.Ref
}

// Per-cell state. The generator emits its codec (carried by split, merge and
// migrate payloads, and by persist:"cell" checkpoints) and rejects a Res type
// without Split/Merge unless it embeds mmokit.ProcessGlobal (read-only).
type Field struct{ Respawns []Respawn }
type Respawn struct {
	At  mmokit.WorldPos // absolute world coordinates, never a raw Position
	Due mmokit.Time     // cluster-clock time, not ticks
}

// Split: the parent is replaced by its children (up to 4).
func (f *Field) Split(children []*Field, childOf func(mmokit.WorldPos) int) {
	for _, r := range f.Respawns {
		c := children[childOf(r.At)]
		c.Respawns = append(c.Respawns, r)
	}
}

// Merge: a fresh parent absorbs up to 4 donors.
func (f *Field) Merge(donors []*Field) {
	for _, d := range donors {
		f.Respawns = append(f.Respawns, d.Respawns...)
	}
}

type System struct {
	mmokit.SystemBase
	regen float32 `tune:"mining.regen,min=0,max=10"` // tunables live on systems, read live

	lasers mmokit.Query[struct {
		Pos   *mmokit.Position
		Laser *MiningLaser
	}]
	ore      mmokit.Col[Ore]
	pos      mmokit.Col[mmokit.Position]
	laser    mmokit.Col[MiningLaser] // Add/Remove are symmetric and deferred
	field    mmokit.Res[Field]
	depleted mmokit.Emit[OreDepleted]
	drain    mmokit.CellMsg[DrainOre]
}

func (s *System) Update(dt float32) {
	now := s.Clock().Now() // no time.Now in sim code (analyzer)
	for e, b := range s.lasers.Iter {
		amount := b.Laser.Power * dt
		ore, ok := s.ore.GetOwned(b.Laser.Target)
		if !ok {
			if _, visible := s.ore.View(b.Laser.Target); visible {
				// Rock is a replica just across a seam: forward to its owner.
				s.drain.Send(DrainOre{Rock: b.Laser.Target, Amount: amount, Miner: s.Ref(e)})
				continue
			}
			s.laser.Remove(e) // target gone
			continue
		}
		s.mine(b.Laser.Target, ore, amount, s.Ref(e), now)
	}
}

// Handler for the cross-seam message, run on the owning cell's loop.
func (s *System) OnDrainOre(m mmokit.Msg[DrainOre]) {
	if ore, ok := s.ore.GetOwned(m.Body.Rock); ok {
		s.mine(m.Body.Rock, ore, m.Body.Amount, m.Body.Miner, s.Clock().Now())
	}
}

func (s *System) mine(rock mmokit.Ref, ore *Ore, amount float32, miner mmokit.Ref, now mmokit.Time) {
	ore.Amount -= amount
	// Despawn is idempotent and returns true only the first time this tick.
	if ore.Amount <= 0 && s.Commands().Despawn(rock) {
		at, _ := s.pos.GetOwned(rock)
		s.depleted.Send(OreDepleted{Rock: rock})
		f := s.field.Get()
		//mmk:scratch Respawns is Res state, grown amortized and carried by Split/Merge
		f.Respawns = append(f.Respawns, Respawn{At: s.ToWorld(*at), Due: now.Add(30 * time.Second)})
		s.Log().Info("ore depleted", "rock", rock, "miner", miner)
	}
}

// Input handler: same method-on-System shape as ops, same access to Col/Res.
func (s *System) StartMining(in mmokit.Input[StartMining]) {
	if !in.Player.WithinReach(in.Msg.Target, 300) {
		in.Reject("out of range") // counted, logged, rate-limited
		return
	}
	s.laser.Add(in.Player.Entity(), MiningLaser{Target: in.Msg.Target, Power: in.Msg.Power})
}

// Op handler, dispatched on the cell loop to this cell's System instance.
// If the cell stops before replying, the op fails with ErrCellStopped.
func (s *System) Survey(op mmokit.Op[SurveyRequest]) (*SurveyResult, error) {
	res := &SurveyResult{}
	for ref := range s.Near(op.Player.Pos(), op.Msg.Radius, AsteroidKind) {
		if o, ok := s.ore.View(ref); ok { // value copy; slice fields deep-copied
			res.Rocks = append(res.Rocks, RockInfo{Rock: ref, Amount: o.Amount})
		}
	}
	return res, nil
}

// Hand-written part of the module: name, systems and order, kind extensions.
// Everything discoverable (kinds, inputs, ops, events, messages, resources,
// per-system access sets) is derived by the generator into moduleGen and
// validated at startup against the registered System types.
var Module = mmokit.Module{
	Name:    "mining", // wire names "mining.StartMining", independent of Go package names
	Systems: mmokit.Systems(mmokit.NewSystem(&System{}).In(mmokit.Simulate).After(ships.MovementID)),
	Extends: mmokit.Extends(mmokit.Extend(ships.ShipKind, mmokit.Opt[MiningLaser]())),
	Gen:     moduleGen,
}
```

Composition:

- `main.go` is `server.New(game, deploy, space.Modules...)`. The protocol is derived from `Modules` plus `game.Dimension`, identically on every role.
- `Module.Join` replaces `OnPlayerJoin`. `Module.Lifecycle` hosts post-simulation observers. Genesis hooks are the only place `Stage.Spawn` is allowed.
- `go generate` also writes a `_test.go` scaffold per new system that calls `mmotest.RunSystem` and asserts zero allocations per `Update` in steady state (§14).
- The agent loop is: edit the struct, `go generate ./...`, `just check`. No PostgreSQL and no process boot.

### 13.2 Removed from today's facade

- **Iteration:** `ForEach1/2/3`, `Any`, `FindOne`.
- **The second tick model:** `OnWorldTick`, `OnTick`, `OnTickEach` and the `*All` variants (`tick.go`, `tick_all.go`). `doc.go` is rewritten, since it teaches this model.
- **Raw access:** `RawWorld`, the `ECSWorld()` exposure, the `WorldBase` alias, the `NewQuery` facade.
- **Despawn and component access:** the free `mmokit.Despawn` / `Stage.MarkForRemoval` path; `mmokit.Get/Has/Set` (cold paths use `mmokit.ColOf[T](stage)`); `Player.GetComponent/HasComponent`; `Prime[T]`.
- **State and registration:** `AddState`/`State[T]`; `RegisterKind`, `HandleClient`, `RegisterEvent`, `RegisterOp`, `HandleAll`, `process.AddSystem`, `process.OnPlayerJoin`. These become Module fields or generated contents.
- **Dead or test-only:** `EntityRegistry`/`EntityDef`/`NewEntityRegistry`, `CountRealEntities`, `WireSystem`, the `Harness*` re-exports (moved to `mmotest`), the public `Hasher`, `VarTailComponent`.
- **Re-exported internals:** `Bridge`, `NoopBridge`, `TransferFrame`, `Marshal/UnmarshalTransferFrame`, `BoundarySystem`, `GameLoop`, `Console`, `ComponentSlice`, `OrderBook*`, `PostgresStore`, the metrics snapshot types.
- **Stage:** shrinks from about 75 exported methods to about 15. The `SetOnTransferReceived`-style callbacks and `Stage.FromSplit()` are deleted; genesis versus split/merge is a framework distinction (§10.5).
- **Tags:** `mmokit:"local"`, both meanings of `mmokit:"optional"`, `net:"…,initial"`.

### 13.3 Structural footgun removals

| Footgun | Endstate mechanism |
| --- | --- |
| Ghost/Replica writes (`ForEach` sites, the WASM adapter) | `Query` and `Col.GetOwned` never yield non-owned entities. `Col.View` returns a deep value copy. Despawning a non-owned entity returns false and bumps a counter. Cross-seam effects use `CellMsg[T]`. |
| Three despawn timings | One: `Commands().Despawn`, idempotent, effective after the current system. |
| Escaping bundle pointers | `mmkvet/noescape`. |
| `NewSystem(&T{Speed: 5})` silently drops fields (`add_system.go:8-11`) | `mmkvet/protofields`. |
| Missing `SystemBase` embed | Compile error through an unexported constraint method. |
| Partition awareness (`FinishTransferSpawn`, derived-stat caching, cell-local math) | Fields transfer by default. Fields tagged `xfer:"derive"` are recomputed by the Kind's generated `Derive(*Bundle, cfg)` on spawn, on arrival and on `config set` of any referenced tunable. Positions follow the base-cell frame rule (§5.4). |
| Side tables lost on split (`dungeonChambers`, `poiRosters`, `dockingStates`) | `Res[T]` with a codec plus n-way Split/Merge is the only cell-scoped mutable state. `mmkvet/sidetable` flags map or slice fields on System structs, except scratch buffers annotated `//mmk:scratch`. |
| `time.Now()` / `math/rand` in simulation | `mmkvet/simclock`; only `s.Clock()` and `s.Rand()`. `mmotest.Replay(snapshot, log)` is deterministic because the log records the full cell inbox: client inputs, border frames, handoffs, `CellMsg`, op requests and acks. |
| Slow access paths reachable by default | There are none: only cached typed handles and framework spatial queries exist (§14). |
| Stringly-typed `net:` tags | Generated tag reference; errors suggest the nearest valid encoding. |

## 14. Performance by default

Most game code will be written by AI agents. No compiler keeps such code fast: the slow patterns actually found in mmokit game code (a map built per `Get[T]` call, O(N_npc × N) scans, owner state re-encoded every tick, side tables, `time.Now()` in simulation) are API-shape and missing-feature problems ([ADR-0001](../../adr/0001-stay-in-go.md)). The framework therefore makes the fast path the only path and gates the rest.

1. **Data access only through cached typed handles:** `Col[T]`, generated `Query` iterators, `Res[T]`, `Emit[T]`, `CellMsg[T]`. Spatial questions are framework calls (`s.Near`, today's `mmokit.Nearby` at `spatial.go:15`), so systems never write N² loops over a query.
2. **Access declared in the System struct.** The generator derives each system's read and write sets from its handle fields and emits them into `moduleGen`. Startup validates declared order against conflicting writes, analyzers check handlers against the set, and a future declared-access parallel scheduler can use it unchanged.
3. **Zero-allocation gate per system.** `mmotest.RunSystem(sys, fixture)` runs a system over a seeded fixture world and asserts `AllocsPerRun == 0` per `Update` in steady state. The generated scaffold for every new system includes it, so an allocating system fails CI. Inputs, ops and `CellMsg` handlers get the same gate.
4. **Per-system budget telemetry** (§12): time per system per tick, with an alert at a configured share of the tick, and sampled allocation rates per system.
5. **`mmkvet` performance rules** inside `Update` and handlers: `make`, `append` without a `//mmk:scratch` annotation, map literals, closures, interface boxing, `fmt`/`Sprintf`, `time.Now`, map or slice fields on Systems (`sidetable`), and nested `Iter` loops without a spatial query.
6. **Benchmark gates.** `AllocsPerRun` and bytes/op budgets are hard gates because they are deterministic. ns/op is advisory (benchstat nightly), because shared runners and WSL2 vary by 10–30%.

The framework holds itself to the same rule: the whole cell loop, from `Input` through `Send`, allocates nothing in steady state, and session and player records are pointer-free so the scannable heap stays small regardless of entity count ([evidence §5](evidence.md)).

## 15. Invariants as checks

### 15.1 Analyzers (`tools/mmkvet`, run by `just check`)

| Analyzer | Replaces prose rule |
| --- | --- |
| `protofields` | "prototype fields are ignored" (`add_system.go:8-11`) |
| `noescape` | "bundle pointers must not escape the loop" |
| `nostructural` | "no structural change under a query lock"; the runtime path is the generated `Kind.Spawn(cmds, …)`, and `Stage.Spawn` is allowed only in genesis hooks |
| `simclock` | no `time.Now`/`math/rand` in simulation code |
| `nocoretag` | no `net:` tag on `Position`/`Velocity`/`Rotation`/`Collider`/`CellCoord` |
| `rawentity` | no Ark types in game packages; replaces `scripts/no_ark_in_game.sh` |
| `sidetable` | per-cell mutable state must be a `Res[T]` (`//mmk:scratch` allowlist) |
| `cellcoord` | no `CellCoord` arithmetic; no raw `Position` in Res, persisted or message types |
| `hotalloc` | the §14 allocation, boxing, `fmt` and nested-`Iter` rules |
| `maprange` (warn) | map iteration order as a replay determinism hazard |

### 15.2 Compiler and archtest

- Facade-only imports, via out-of-prefix module paths plus depguard (§16).
- Every `go.work` module present in the CI matrix.
- `examples/simple`'s binary links no pgx.
- Package limits: at most 800 lines per non-generated file and 6k per package, with dated exceptions; the facade capped at 130 exported symbols.
- Role-independent fingerprints across presets.
- System order and access-set conflicts validated at startup.
- Session and player record types are pointer-free.
- `doclint`: every identifier cited in `AGENTS.md` or `docs/*.md` exists in code, and every code comment citing a doc anchor or CE/WS/MOD id resolves.

### 15.3 Test-suite health

- No `-p 1` in CI; the race-enabled, unshortened suite gates merges.
- An injected cluster clock and tick driver for the cell and control-plane packages; no `time.Sleep`-driven distributed tests.
- The fuzz job is blocking; known flakes are quarantined behind tracked issues.
- A proto drift job: `buf lint`, `buf breaking`, and `just proto && git diff --exit-code`.
- A suite wall-time budget.

Rules that today exist only in agents' private memory are each an in-repo regression test, analyzer, archtest or ADR.

## 16. Target repository layout

```text
mmokit/                       module github.com/mmokit/mmokit
  *.go                        facade (~130 exported symbols)
  server/  mmotest/  client/  wiring + BindFlags; harness + RunSystem + replay; Go client SDK runtime
  ext/{chat,auth,postgres,admin}/   optional: chat, auth, pg persistence, admin HTTP + SPA + verbs
  internal/
    ecs/      Ark binding, Col/Query/Commands runtime
    cell/     Stage, phases, timer, replica store, transfer, handoff, frame rebasing
    repl/     slots, arena + var page, fct, visibility, select, frames, acks, border layout
    wire/     codec runtime, type IDs, frame kinds, schema model
    mesh/     Transport interface, in-memory + gRPC, batching, two classes, mTLS
    coord/    actor, registries, placement, commit plans, leases, NetID leases
    agent/ topo/  host control client; Snapshot/Delta
    gateway/{ws,wt,udp}/      sessions, rate limits, sealing, sendmmsg
    bus/ spatial/ persist/(interfaces) cmdsys/ tunable/ metrics/ archtest/ doclint/
  cmd/mmokit/                 gen | sdk | golden | dict | dev-cert
  tools/mmkvet/               analyzer suite
  clients/ts/  clients/csharp/{Core,Tests,SmokeBot}/
  testdata/{wire,vectors}/   proto/meshpb/   web-admin/
  examples/{simple,4node-basic,cube3d,space}/   each its own go.mod: module github.com/mmokit/<name>
  go.work
  docs/   per ADR-0002, plus docs/tags.md (generated)
```

**Examples are separate modules, under three conditions:**

1. **Module paths sit outside the `github.com/mmokit/mmokit/` prefix**, for example `github.com/mmokit/space`. Go applies the `internal/` rule by import path, not module boundary, so only out-of-prefix paths make the compiler forbid root-`internal/` imports. A depguard/archtest check stays as the backstop.
2. **Every workspace module stays in every gate.** `go test ./...` and `go vet ./...` stop at module roots, so `just check`, `just test` and CI iterate the `go.work` modules (`go list -m -json`) for vet, test, `-race` and the unshortened suite. An archtest fails if any `go.work` module is missing from the CI matrix. `examples/space` stays the regression bed.
3. The documented validation entry point is `just check`.

**Minimal games link nothing optional.** Auth, postgres persistence and the admin HTTP SPA live in `ext/`, behind the session-resolver seam (`authn.Resolver`, the former `auth.Resolver`), the persistence interfaces (`persist.Store` and its opener) and the admin server factory; `TestSimpleLinksNoPgx` (`internal/archtest`) pins it (MOD-1.7).

**Not in the endstate** (sizes in [evidence §6](evidence.md)):

- the dual in-process/distributed paths and bridges (§3);
- the WASM stack (`wasmabi`, `wasmhost`, `wasmsys`, `internal/wasmctl`, fixtures, `just wasm-build`); `component.Tint` moves into 4node-basic or goes with its system; `tunectl` stays;
- the reflection codec and its registries on any hot path (`pkg/universe/reflect_codec_registry.go:30-51` is a global `RWMutex` map consulted per field);
- var-tail bindings, the FNV `Hasher`, `toFloat32(any)` converters, baseline stores, the inert providers (§6);
- the op-channel auth wiring, op-code routing and `GrantStore` (zero non-test callers); the HTTP auth handlers stay;
- the three generated TS `_core` copies, `cmd/csharp-golden/playback_ref.go`, the hand-written bot decoder and `pkg/net/udpclient` (after the Go SDK holds the oracle role);
- `pkg/orderbook` and `pkg/pathfinding` as framework packages (moved into `examples/space`); `pkg/coords` (folded into `internal/spatial`);
- `pkg/universe` as a package: its contents land in `internal/{cell,repl,coord,agent,topo,mesh,gateway}` and `ext/admin`.

## 17. Performance targets

Targets, not a schedule: the [plan](plan.md) maps milestones to phases and units. All replication figures are single-cell microbenchmarks with dense, all-visible AoI, read against about ±30% run-to-run noise on WSL2; the allocation figures are exact. Baselines and method are in [evidence §1–§2](evidence.md).

| Milestone | 50×500 ms/tick | 100×1000 ms/tick (serial / 8 workers) | Allocations | B/entry (all moving) | Codec scaling (20 threads) |
| --- | --- | --- | --- | --- | --- |
| Baseline (2026-10-30) | 24–29 | 102 / n.a. | 20 per pair | 35 | 1.07–1.25× |
| Codec registry lock-free | same | same | 20 per pair | 35 | ≥ 9.5× (13× with GC off) |
| Durable transport and loop | same ±10% | same, minus envelope copies | ~17 per pair | 35 | ≥ 9.5× |
| Replication core on v2 bytes | ≤ 4 | ≤ 15 / ≤ 5 | ≤ 0.5 per pair | 35 (identical bytes) | n/a |
| Wire v3 (endstate) | ≤ 3 (floor 1.61) | ≤ 10 / ≤ 3 (floor 5.9–6.6) | **0 per tick in steady state** | ~18–21 unbudgeted | n/a |

Endstate operating targets beyond the microbenchmarks:

- **Simulation rate:** exact 30, 60 and 120 Hz on the rational clock; scheduled-wake lateness at p99 well under 5% of the period on a locked thread.
- **GC:** zero steady-state GC cycles in a host process running only cell loops; GC-attributed overruns below 0.5% of ticks at target density (this is also ADR-0001's revisit threshold).
- **Heap shape:** the scannable heap stays a small, entity-count-independent fraction of live heap (pointer-free columns are noscan; at 4M entities the measured scannable heap was 2 MB of 935 MB, [evidence §5](evidence.md)).
- **Per-viewer bandwidth:** default 48 KB/s budget, near entities updating every replication tick and far ones at 2–5 Hz; about 120 entries encoded per viewer per tick in a dense cell, an estimated 2–4 ms per dense cell.
- **Sizing estimates** (unvalidated until the multi-machine bot rig measures them; one WSL2 machine cannot): 30–50 dense 100×1000 cells per 20-thread host unbudgeted, 60–100 budgeted; about 38 Mbit/s NIC egress per dense cell at 48 KB/s per viewer; about 10k clients per gateway on 4–8 cores; 100k CCU at about 10 gateways plus 20–40 hosts, contingent on chat and services using the cluster topic bus. A 500×2000 hotspot is about 60–100 ms serial or 6–12 ms on 8–16 workers, which is the case for splitting rather than speeding up.
- **Density ceiling:** DRAM bandwidth, in any language. 4M fully active entities at 120 Hz does not fit an 8.33 ms budget in Go or C ([evidence §5](evidence.md)); dense worlds rely on activity tiers, AoI and split, not raw throughput.

## 18. Open design questions and design revisit triggers

Open questions (resolve by ADR or by amending this document when a plan unit forces the answer):

- **Tick staggering.** Can staggering cells' tick phases within a host coexist with commit-tick handoff aligned to the global slot grid? The default is no stagger plus per-cell pool caps; measure with a 32-cell host benchmark.
- **UDP events.** Hardened reliable sub-channel, or ack-driven resend inside tick frames?
- **3D tier weights.** How should priority tier weights be tuned under the 3D profile's spherical AoI?
- **Client tombstone lifetime** on high-RTT links. Default: the 1 s ring horizon.

Design revisit triggers (language and kernel triggers are owned by [ADR-0001](../../adr/0001-stay-in-go.md)):

1. **Coordinator HA.** If restart recovery exceeds an agreed time budget at target scale, or a single-coordinator outage causes player-visible failure in rig runs: active-passive coordinator with replicated lease and session state.
2. **Mesh framing.** If protobuf framing exceeds 5% of host CPU: a hand-rolled frame for the lossy class only.
3. **Process grouping.** If GC or STW coupling shows up in overrun attribution despite zero steady-state allocation: fewer cells per host process.
