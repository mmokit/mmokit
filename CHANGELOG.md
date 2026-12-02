# Changelog

Notable changes per release. This project is pre-1.0: see the Status section
of [`README.md`](README.md#status) for what that means for API and wire compatibility.

## Unreleased

### Added

- **Time dilation.** A cell loop whose step overruns its slot never runs
  catch-up steps: the next step runs in the next free slot, the skipped
  slots are never simulated and `dt` stays fixed, so the cell's simulated
  time runs slower than wall time and clients see it through the stamps.
  New per-cell metrics `mmokit_tick_dilation_factor{node}` (steps run per
  slot over the last second of steps; 1 is undilated),
  `mmokit_tick_slots_skipped_total{node}` and `mmokit_tick_overloaded{node}`
  (1 while the factor is below `Config.DilationFloor`, 0.9 by default) show
  it, and the onset and recovery of overload are logged under
  `engine:loop`, at most one line per 5 s. `LoadSnapshot.Tick` carries
  `DilationFactor`, `SlotsSkipped` and `Overloaded`. `TickDriver.Skip(n)`
  makes driven loops dilate in tests.

- **Typed-op answer when the cell stops.** A `RoutePlayerCell` op queued on
  a cell that stops, merges or migrates away before running it used to get
  no answer, leaving the client's promise pending. It is now answered with
  `OperationError` code `OpErrorCellStopped` (4), as is an op sent to a cell
  that has already stopped (which was `OpErrorHandlerFailed`); a handler
  that panics is answered with `OpErrorHandlerFailed`.

- **Driven tick clock for tests.** `Config.TickDriver` (an
  `engine.TickDriver`, nil by default) puts every cell loop the process
  builds, and its cluster clock, on a test-controlled clock: loops tick only
  when the test calls `Step`, `Advance(n)` or `AdvanceUntil`, each step moves
  the clock by exactly one tick period, and a step returns once every cell
  has finished its tick. Share one driver across every process of a test
  cluster. Network timeouts and heartbeats still run on real time.
  Production code leaves it unset. For a cluster built by hand, `mmotest`
  adds `NewTickDriver`, `DriveUntilDone` (step while a split, merge or loop
  job completes), `Advance` and `DriveUntil` (step at a paced rate while
  handoffs cross processes) and `FreeRun` (step in real time during
  teardown); `examples/4node-basic/mesh_e2e_test.go` shows the pattern.

- **Flight-recorder traces of over-budget ticks.** The new `--trace-dir`
  flag (`Config.TraceDir`, off by default) keeps the last few seconds of Go
  execution trace in memory with the runtime's flight recorder, and when a
  cell tick runs past its period writes that window to
  `<dir>/tick-<cell>-<tick>-<UTC time>.trace`, at most one file per minute
  per process. Open a file with `go tool trace <file>`. The console verb
  `debug traces [--limit=<n>]` (capability `debug.traces`) lists every
  host's files, newest first; the files stay on the host that wrote them.
  The runtime tracer runs for as long as the flag is set, at a small CPU
  cost, so turn it on where ticks overrun rather than everywhere. Console list results now also print
  their `Notice` under the table, so `commit.log` says why it is empty.

- **Go profiler and GC metrics on the admin listener.** A coordinator with
  the admin dashboard now serves the Go profiler under
  `/admin/api/debug/pprof/` (the index, every named profile such as `heap`,
  `allocs` and `goroutine`, `profile?seconds=N` for a CPU profile and
  `trace?seconds=N` for an execution trace, N up to 120) to an operator
  session holding the new grant `admin.debug` (`*.*` includes it;
  `admin.diagnostics` does not). The scrape token does not read it, other
  roles do not serve it, and the command line (`cmdline`) is never served,
  since `--cluster-secret` and `--postgres-url` can carry secrets. Fetch a
  profile with the session cookie, then open the file:
  `curl -c jar -H 'Content-Type: application/json' -d @login.json https://<host>:9101/admin/api/auth/login`,
  `curl -b jar -o cpu.pprof 'https://<host>:9101/admin/api/debug/pprof/profile?seconds=30'`,
  `go tool pprof -http=: cpu.pprof`. Every process's `/metrics` also carries
  the runtime's GC series, label-free: `mmokit_go_gc_pause_seconds`
  (histogram of stop-the-world pauses, 5 µs to 100 ms), `mmokit_go_heap_live_bytes`,
  `mmokit_go_scan_heap_bytes`, `mmokit_go_heap_allocs_bytes_total` and
  `mmokit_go_gc_cycles_total`.

- **Per-system tick time on `/metrics`.** Every cell now exports
  `mmokit_system_tick_seconds{node,system}`, a histogram of each system's
  per-tick time (buckets 50 µs to 100 ms), so an operator can see which
  system is eating the tick budget without attaching a profiler. The
  `system` label is the registered system name; no connection or player
  label is ever added. The new `--system-alloc-sampling` flag
  (`Config.SystemAllocSampling`, off by default) also exports
  `mmokit_system_allocs_total{node,system}`, read from the runtime's
  process-wide heap-object counter around each system. It is approximate:
  read it as a rate on a process running one cell loop, and use
  `mmotest.RunSystem` for an exact per-system allocation check.

- **`GOMEMLIMIT` defaults to 80% of the container's memory limit.** When
  `GOMEMLIMIT` is not set and cgroup v2 `memory.max` holds a number, the
  process sets its Go soft memory limit to 80% of it at startup, so the
  collector works harder near the limit instead of the container being
  OOM-killed. An explicit `GOMEMLIMIT` still wins. Every process now logs the
  effective `GOMEMLIMIT`, `GOGC` and `GOMAXPROCS` once at startup under
  `mesh:cell`.

- **`mmotest.RunSystem`, a per-system allocation gate.** The new
  `github.com/mmokit/mmokit/mmotest` package runs one system over a seeded
  fixture on a headless stage, with no process, network or database, and
  fails the test when the system's `Update` allocates once warm. Write
  `mmotest.RunSystem(t, mmokit.NewSystem(&MySystem{}), mmotest.Movers(256))`
  in a system's tests; `WithBudget(n)` pins a known count until it can reach
  zero. See `docs/mmokit-guide.md`, "Testing systems".

- **Ranging a `mmokit.Query` no longer allocates.** `Query.Iter` called a
  stored closure, which moved every caller's loop body to the heap: 2
  allocations per ranged query per `Update`. It now loops in place, so the
  framework's movement, physics, lifetime and spatial systems run with zero
  steady-state allocations. No API change.

- **NetID range alarm.** Each cell allocates NetIDs from a range the
  coordinator grants, but nothing noticed when a busy cell used its range up
  and started issuing IDs from the next cell's range, where they can collide.
  The engine now knows its range size: it logs a warning under `engine:loop`
  once half the range is used and an error once an ID leaves the range, and
  `/metrics` reports `mmokit_netid_range_used_ratio{node}` per cell. This is
  an alarm, not a fix: leased, never-reused 64-bit NetIDs replace the ranges
  later. `Engine.SetNetIDBase(base)` is now `Engine.SetNetIDRange(base, size)`.

- **The 3D profile reaches the client.** The TypeScript and C# SDKs decode
  quaternion orientation and interpolate it with slerp, `sdkgen` emits the
  `qquat` encoding, and `examples/cube3d` gains a three.js browser client
  with a 6DOF fly camera. All three implementations — Go, TypeScript, C# —
  are pinned to a shared 137-vector corpus on exact float32 bit identity.

  A 2D game is unaffected on the wire. Its generated SDK does pick up the
  quaternion helpers in `_core`, because core files are copied verbatim
  regardless of schema; that is bundle size, not bytes on the wire.

  Not yet covered: no prediction or reconciliation for 3D input, and
  `pkg/spatial` is still 2D, so a 3D game's AoI and collision remain flat.

- **The 3D dimension profile is implemented.** `Config.Dimension:
  Dimension3D` selects a process that replicates three world coordinates,
  three velocity axes, collider depth and full quaternion orientation, and
  integrates and transfers all of it. It was previously declared and
  panicked at construction. See `examples/cube3d` for the smallest working
  3D process, and `docs/archive/roadmap-2026-08.md` §7.5.6 for what it does and does not
  cover.

  A **2D game is unaffected and pays no additional wire bytes**, on the
  client wire or the mesh: the 2D engine binding set and the 2D border
  frame header are byte-identical, which the committed schema goldens
  pin.

  Notable pieces: a 7-byte smallest-three quaternion encoding in
  `pkg/quantize`; `component.Motion` with `MoveFly` / `MoveWalk` /
  `MoveBallistic` plus `Config.Gravity`; and `component.Rotation` gaining
  `RotationFromAxisAngle`, `Mul` and `RotateAxis`, without which no game
  could express pitch or roll.

  Not yet covered: no client can render it — quaternion decode and slerp
  in TypeScript and C# are the next phase — and `pkg/spatial` is still 2D,
  so a 3D game collides as though flattened.

- **`Process.LocalCells()` and `mmokit.ErrCellStopped`.** Game code that
  walks a process's cells, such as a command that fans out to every cell,
  now gets a copy sorted by mesh ID, taken under the process lock. Ranging
  the exported `Process.Cells` map was a data race whenever a split, merge
  or migrate ran at the same time; `examples/4node-basic` and
  `examples/space` did it in their command handlers, and both now use the
  copy. A cell can retire between the copy and the handler's
  `CmdOnLoop`, which then returns `mmokit.ErrCellStopped`; skip that cell
  rather than failing the command, as `bot.list` and `bot.clear` now do.
  `Process.Cells` and `Process.CellOwner` are now unexported (see
  Breaking).

### Fixed

- **Logout and a password change close the revoked sessions' connections.**
  `POST /auth/logout` revoked the session but left the player's live
  WebSocket or UDP connection bound and playing until it disconnected. The
  auth service now publishes `authn.SessionsRevokedEvent` on the services
  bus, naming sessions by their token's SHA-256 (the new
  `authn.ResolvedSession.SessionID`), never the token, and the gateway closes
  every connection bound to a revoked session, with a client disconnect's
  cleanup, and drops the UDP keys drawn with it, so a key cannot reopen a UDP
  session after logout. Logout revokes its own session; a password change
  revokes every other session of the user, the caller's pre-change one
  included, so a client changing its password in game reconnects with the
  re-issued cookie. The event is wire-eligible, but gateways hold no MeshData
  link to one another: with several gateways, a revocation served by one does
  not reach connections on another (see the roadmap register).

- **Failed session checks are rate-limited and audited.** The auth
  service's session check (`Service.Resolve`: the cookie at the `/ws`
  upgrade, `POST /auth/udp-key`, `/auth/me`, `/auth/refresh`) had no per-IP
  limit and recorded no failure. It now counts failed checks per client IP,
  with the login limit's settings (10 per 60 s, then a 5-minute lockout by
  default) in buckets of its own, and audits each failure as
  `session_check_failure` with its reason, never the token. While an address
  is locked out its checks are refused without a database lookup: the
  WebSocket stays unauthenticated, and `/auth/udp-key`, `/auth/me` and
  `/auth/refresh` answer 429 without clearing the cookie. Valid checks are
  never counted and do not reset the count.

- **Space: a POI leash no longer writes onto a neighbour's replica.** A
  roster NPC dragged across a cell seam leaves a border replica behind on
  the POI's cell; when the roster-wide leash fired, `POISystem` added
  `Leashing` to that replica and changed its AI state, on an entity its
  neighbour owns. It now leashes only the members its cell owns; the
  replica's position still counts toward the leash decision, and the member
  stays on the roster, so luring a roster over the seam does not clear the
  POI. The leash also set each member's AI state through a pointer taken
  before adding `Leashing` moved the entity, so the write landed on another
  entity's slot and leashed members kept their old state; it now writes
  before the move.

- **One bad mesh frame no longer costs a peer its queue.** A MeshData frame
  that cannot be encoded (invalid UTF-8 in a string field such as a
  username, or larger than 16 MiB) used to fail its link: up to 256 frames
  queued for that peer were lost and the link reconnected after 100 ms.
  Both mesh transports now encode a frame before it reaches the link, so
  the bad frame alone is dropped and logged under `mesh:msg`, and a
  reliable send of it reports the new `mesh.ErrUnencodable` instead of an
  indeterminate outcome.

- **Space: the Plasma Torpedo hits.** Moving it from hitscan to a
  cursor-pick tracking projectile left it with no projectile speed, so it
  spawned a projectile that never moved and despawned on the next tick. It
  now flies at 30 u/s, the Homing Missile's speed on the same path. Its
  bonus against unshielded targets is still not applied: no projectile
  carries bonus damage yet, which also affects Piercing Round.

- **Tick metrics say what they measure.** `mmokit_tick_duration_seconds`
  labelled `quantile="0.5"` carried the mean; it now carries the median of
  the recent tick ring. `mmokit_tick_rate_hz` was derived from how long each
  tick's work took, so an idle 20 Hz cell reported hundreds of Hz; it now
  comes from the interval between tick starts. Dashboards and alerts on
  either series will see different numbers. `metrics.CellMetrics.RecordTick`
  now takes the tick's start time as its first argument.

- **A cell shut down before it started stays stopped.** A cell stopped in
  the window between its creation and its first tick (an aborted split or
  migrate) used to start a loop anyway when its `Run` arrived, leaving a
  cell ticking that no shutdown would ever stop, and work queued for it
  waited for a tick that never came. `Cell.Shutdown` is now a latch: a later
  `Run` returns at once and queued work fails with `engine.ErrCellStopped`.
  Admin entity commands no longer act on a stopped cell's entities off its
  loop; they report the entity as not found. The no-op `Stage.Shutdown` is
  removed, and `Cell.Shutdown` no longer claims to save state: persistence
  is the game's.

- **A slow cell no longer stalls its neighbours or the login path.**
  Spawn transfers, cross-cell actions, handoffs and forwarded input sent to
  another cell on the same host, and the embedded gateway's player
  assignments, used to block the sender until the destination's 256-deep
  inbox had room, so one overloaded or wedged cell froze every neighbour's
  loop and every login routed to it. The sender now queues what does not fit
  and delivers it in order on its next tick (the gateway, within 5 ms). A
  queued message is discarded only when its destination has stopped or
  faulted; cross-cell actions are also capped at 1,024 queued per
  destination. Operators see:
  - `mmokit_intercell_retained_messages`, the messages currently held for
    full inboxes, and `mmokit_intercell_retained_total`;
  - `mmokit_intercell_retained_dropped_total{reason}`, with reasons
    `dest_stopped`, `dest_renamed`, `abandoned`, `overflow` and
    `sender_stopped`;
  - a `mesh:msg` log line when a destination's queue reaches 16 messages and
    at each doubling after that, and one when it drains.

- **A host that joins late no longer takes live cells.** A host that
  registered with the coordinator after the settle window closed (a late
  start, or a host coming back from a crash) triggered a rendezvous pass
  that moved cells to it by shutting them down on their running owner and
  starting them empty on the new host, outside any commit plan. The
  coordinator's assignment pass, at settle and after any later
  registration, now places only orphaned cells (no owner, or an owner the
  coordinator marked dead) and never releases a cell a live host runs. A
  host that joins a settled cluster therefore receives no cells until
  something is orphaned or the opt-in auto-rebalance
  (`PartitionConfig.AutoRebalance`) migrates load to it through a commit
  plan. The pass after a late registration now waits one settle window
  (`Config.SettleWindow`, default 5 s) so the joining host's re-announced
  cells count as owned. Every keep and place decision is logged under
  `mesh:cell` with its reason.
- **A panicking system no longer kills the host.** A panic in any system's
  `Update` used to unwind the cell loop and take down the process and every
  cell on it. Each `Update` now runs behind a recover barrier. The cell
  whose system panicked stops for good: no later system, flush or
  replication runs for that tick or after it, loop jobs on it fail with
  `engine.ErrCellStopped`, and it discards inbound messages so neighbours
  and the gateway never block on it. The host and its other cells keep
  running. The faulted cell is not restarted or migrated, and its players
  stop receiving updates, so restart the host to recover it. Operators see:
  - a new counter, `mmokit_system_panics_total{system}`, one series per
    registered system name, served by host-role processes;
  - a `fault` event in the commit log (`/events`, `commit.log`, and the
    admin `events` and `alerts` topics) naming the cell and the system;
  - an `engine:loop` log line with the system name and the stack, printed
    even when that category is turned off.

  Games can observe the fault through the new `Hooks.OnSystemPanic`, and
  `Cell.Fault()` reports whether a cell has stopped. A panic in an
  `OnTick*` callback or in a hook is still unrecovered.

- **Admin entity commands no longer read a cell's netID index from the
  admin goroutine.** `entity.despawn`, `entity.inspect`, `entity.modify` and
  `entity.tp` located the entity's cell by reading every cell's index off
  that cell's loop, so the answer could come from the middle of a tick. The
  lookup now runs on each cell's loop, waits at most one second per cell,
  skips cells whose loop has stopped, and reports a cell that did not
  answer instead of answering "not found".

- **Entity height survived neither a cell boundary nor a reconnect.** The
  mesh transfer frame reserved `PosZ`/`VelZ` and round-tripped them in its
  codec, but nothing ever wrote or read them, so Z was dropped at both
  ends of every split, merge and migrate. `engine.players` likewise had no
  `pos_z`. Both are fixed; migration 002 adds the column with a default of
  0, so a 2D deployment needs no action.

### Breaking

- **Steps are stamped with the slot they started in; the clock no longer
  stamps.** `ClusterClock.ClusterTick` and `ClusterClock.TickTime` are gone:
  a step's tick is `Engine.StepSlot` and its producer stamp
  `Engine.StepTimeMs`, the slot the step started in and that slot's start
  in milliseconds, fixed for the whole step even when it overruns (outside a
  step, the cluster clock's current slot). `Stage.ClusterTimeMs` returns
  the step's time. `ReplicationConfig.ClusterClock` and
  `ReplicationConfig.SlotRate` are replaced by
  `ReplicationConfig.StepTimeMs`, `DefaultReplicationConfig` drops its clock
  argument (`DefaultReplicationConfig(src, eng, grid)`), and
  `mmokit.ClusterClock` is deleted. Wire bytes are unchanged; a step that
  overran its slot used to stamp the slot it ended in.

- **`ErrLoopStopped` is `ErrCellStopped`.** `engine.ErrLoopStopped` and
  `mmokit.ErrLoopStopped` are renamed `engine.ErrCellStopped` and
  `mmokit.ErrCellStopped`; the meaning is unchanged (the cell's loop
  exited, faulted or was retired; never a loop that has not started).
  `Engine.SubmitLoopJob` takes a second argument, an optional `settle`
  callback called exactly once for every job it accepts: with the job's
  error after it ran, or `ErrCellStopped` if the cell stopped first. Pass
  `nil` for fire-and-forget.

- **Cluster clock and tick-rate API.** `Engine.TickIntervalMs` is gone:
  `Engine.SlotRate` returns the tick rate as a `slotclock.Rate`,
  `Engine.TickPeriod` the tick length and `Engine.TicksIn` the whole ticks
  in a duration; `engine.ScheduledRate` gives the rate a configured
  `TickRate` runs at. `ClusterClock.SetNowFn` takes a nanosecond clock
  (`func() int64`), and `ClusterClock.NowNs` reads the clock in
  nanoseconds. `ReplicationConfig.TickIntervalMs` is gone (see the step
  stamps entry below for what replaced the clock stamping).

- **UDP keys carry their login session.** `net.UDPKeyRegistry.Issue` takes
  the session ID (`authn.ResolvedSession.SessionID`) after the username,
  `net.UDPKeyEntry` gains `SessionID`, the new `UDPKeyRegistry.RevokeIf`
  drops keys by predicate, and the `UDPServer.SetOnAuthenticated` callback
  receives the session ID as a fourth argument.

- **`authn.Resolver.Resolve` takes the client's address.** The signature is
  now `Resolve(ctx, token string, clientIP netip.Addr)`; the gateway passes
  the address it derives behind `--trusted-proxies`, and a resolver may
  return the new `authn.ErrRateLimited` without looking the token up. A
  custom `Config.AuthResolver` must add the parameter.

- **Systems can no longer be added, removed or replaced on a running loop.**
  `GameLoop.AddSystemLive`, `RemoveSystemLive` and `ReplaceSystemLive` are
  deleted: their only caller was the WASM stack, removed earlier in this
  release. A loop's systems are fixed when it is built; updating logic is a
  rolling host replacement.

- **One message path whatever the role set; `--gateway-mode` is gone.**
  Every host's cells send one another every message (border frames,
  actions, handoffs and their acceptances, respawns, forwarded input) as
  MeshFrames over the host's in-memory self link, and cells on other hosts
  over the transport to that host; nothing writes into another cell's inbox
  directly. That holds for the `all` preset and for a remote host alike, so
  the `--gateway-mode=always-proxy` flag (`Config.GatewayMode`) and the
  admin dashboard's gateway "mode" field are removed, as are
  `universe.LoopbackBridge`, `LoopbackOpts` and `NewLoopbackBridge`. A
  player's move to another cell of the same host (a boundary handoff or a
  respawn) now reaches the coordinator as a `PlayerMigrated` over the host's
  MeshControl stream in every role set, and the coordinator updates the
  gateway and the host over MeshControl too, so in the `all` preset those
  updates land asynchronously, as they always have between processes. A
  process with the `host` role but not `coordinator` must now run the host
  role alone (`--mode=host --coordinator-addr=...`): `host,gateway` and
  `host,service` without `coordinator` are refused at startup, since their
  host had no MeshControl stream to take its cells from or ack their release
  on.

- **A process's cell maps are unexported.** `Process.Cells`,
  `Process.CellOwner` and `Process.CellsSnapshot()` are gone: read the cells
  a process hosts with `Process.LocalCells()` (a copy sorted by mesh ID) or
  `Process.CellByID(id)`, both taken under the process lock, and ownership
  anywhere in the cluster with `Process.Control.OwnerOf`. `Bridge.CellOwner`,
  which nothing called, is removed from the `Bridge` interface.

- **Topology is a published snapshot.** Every process now reads cell
  ownership, the cell at a world point and neighbour lists from an
  immutable, versioned snapshot swapped in atomically on every ownership
  change, so cell loops read them without a lock or an allocation, and a
  split or merge appears to readers as one change. `universe.Topology` and
  `universe.ComputeTopology` are removed; neighbours are derived from the
  cell set in each snapshot. `Process.HostForCellID` and the ownership
  queries keep their signatures. Operators see one `topology: published vN`
  line per change in the `mesh:cell` log category (and `gateway: topology
  vN` on gateways). A cell ID a PeerList carries that does not parse, or a
  cell with no host, is logged and skipped instead of routed.

- **The in-process gateway reaches its coordinator over MeshControl.** A
  process that runs the coordinator and a gateway (the `all` preset, or
  `coordinator,gateway`) now serves MeshControl on an in-memory listener,
  and its gateway registers there and resolves spawns, duplicate logins and
  reconnects, and announces and tombstones sessions, over the same stream a
  standalone gateway uses over TCP. Such a process always runs the control
  plane (host and gateway registries, assignment engine), with or without
  `--control-listen`, so `gateway.list` and `cluster.overview` show its
  gateway (marked `*`, now with a heartbeat age) and local host. A spawn
  resolver registered with `OnResolveSpawn` now runs on the coordinator's
  MeshControl goroutine rather than the gateway's. `Config.PlayerRouter`,
  the `PlayerRouter` type and `DefaultPlayerRouter`, which nothing read, are
  removed: spawn routing is `OnResolveSpawn` plus the topology.

- **The `all` preset's gateway reaches its cells over the in-memory mesh
  transport.** Player assignments,
  client input and ops, disconnects and the frames back to clients travel
  as the same MeshFrames a standalone gateway exchanges with a remote host,
  and the local host keeps a `VirtualConnManager` that numbers each gateway
  connection with its own host-local ID. Game code that reads a cell
  session's `ConnID` gets that host ID: it addresses the player through the
  cell's engine connection manager as before, but it is no longer the
  gateway's connection ID, so it must not be passed to
  `Process.ConnManager()`. Cell-routed ops (`RoutePlayerCell`) now run under
  the username of the session they arrived for in every mode; they no
  longer depend on the router's connID-to-username map. A test that
  attaches a transport to a cell's `Engine.ConnMgr` as a stand-in client
  needs a role set without a gateway (`coordinator,host`), where the cells
  still send to the process's `ConnManager`.

- **`universe.HostNetwork` is a `mesh.Transport` plus inbound routing.**
  Its peer methods follow the transport interface: `ConnectPeer`,
  `DisconnectPeer` and `Shutdown` are `Connect`, `Disconnect` and `Close`;
  `Peers` lists the open links; the `Send*ToGateway` variants are gone
  (hosts and gateways share one peer-ID namespace, so `SendLossy`,
  `SendOrdered` and `SendReliable` reach either); `WaitPeersReady` and
  `ErrHostNetworkClosed` are deleted (`mesh.ErrClosed` replaces the latter
  inside the module). A service event to a peer whose queue is full now
  waits one send deadline, not two.

- **Framework internals left the facade, and `OnConsoleReady` no longer
  passes the console.** The facade re-exports `Bridge`, `NoopBridge`,
  `BoundarySystem`, `GameLoop`, `Console`, `NewConsole`, `ComponentSlice`,
  `MarshalTransferFrame`, `UnmarshalTransferFrame` and the metrics types
  (`CellMetrics`, `NewCellMetrics`, `MetricsHandler`, `LoadSnapshot`,
  `TickHealthSnapshot`, `EntitySnapshot`, `NetworkSnapshot`,
  `MetricsTimingStats`, `MetricsTickStats`) are deleted; no game used them.
  `Process.OnConsoleReady` takes `func(*mmokit.Process)`: register console
  commands on `p.CmdRegistry()`, the registry the console shares, where a
  hook used `console.Registry()`. `mmokit.TransferFrame` stays while
  `Stage.SetOnTransferReceived` passes it. The facade's size is now pinned
  by `TestFacadeExportCount` (`internal/archtest`).

- **Test helpers left the facade, and its escape hatches are gone.**
  `mmokit.WireSystem` is `mmotest.WireSystem`, with the same arguments. The
  multi-process harness moved to `mmotest` without its `Harness` prefix and
  takes the context first: `mmokit.HarnessWaitForHost(coord, ctx, id)` is
  `mmotest.WaitForHost(ctx, coord, id)`, and likewise
  `WaitForCellOnLocalHost` and `WaitForCellToHostMap`; `DispatchCellAssign`,
  `BroadcastPeerList`, `SetSettled` and `LocalHostCells` keep their
  arguments. `mmokit.RawWorld(stage)` is deleted (`stage.ECSWorld()` remains
  until the facade stops exposing Ark), as are the `mmokit.WorldBase` alias
  (use `mmokit.Stage`) and `mmokit.GetComponent[T](player)` /
  `HasComponent[T](player)`, which had no callers (read the player's entity
  with `mmokit.Get[T](mmokit.EntityByNetID(p.Stage(), p.NetID()))`).

- **Auth, PostgreSQL persistence and the admin dashboard moved to `ext/`;
  the facade links none of them.** A game now opts in to each from its
  composition root, between `mmokit.New` and `Build`/`Start`, as
  `examples/4node-basic/main.go` does. `examples/simple` links no pgx, no
  migration runner and no `ext/` package (`TestSimpleLinksNoPgx`).
  - Auth: `pkg/services/auth` is `github.com/mmokit/mmokit/ext/auth`.
    `mmokit.RegisterAuthService` is `auth.Register`, `AuthOpts`/`DefaultAuthOpts`
    are `auth.ServiceOpts`/`auth.DefaultServiceOpts`, and `AuthRepository`
    is `auth.Repository`. `RegisterAuthServiceWithMock(p, repo)` is deleted:
    pass `auth.ServiceOpts{Repository: repo}`. The Postgres repository
    (`auth/postgres.New`) is `auth.NewPostgresRepository`; its migrations
    moved with it, unchanged. `Resolver`, `ResolvedSession` and
    `ErrTokenInvalid` moved to the core seam `pkg/authn`, and
    `Config.AuthHTTPOpts` is replaced by `Config.AuthCookieName`, the only
    part the gateway read.
  - PostgreSQL: `pkg/persist/postgres` is `ext/postgres`. `mmokit.PostgresStore`,
    `OpenPostgres`, `WithExtraMigrations` and `PostgresOption` are gone: use
    `postgres.Store` and `postgres.Open(ctx, url, sources...)`, each source a
    `mmokit.MigrationSource{FS, Root, Label}`. `Config.DBStore` and
    `service.Context.DB` are now the interface `persist.Store`; a service
    that keeps its own tables gets the pool with `postgres.PoolOf(ctx.DB)`.
    `PlayerRepository.SaveBatchTx` (which leaked `pgx.Tx`) left the core
    interface and lives on `postgres.PlayerRepo` (`postgres.NewPlayerRepo`).
    A process opens its store from `--postgres-url` only after
    `postgres.Register(process)`; without it the URL is ignored with a log
    line. Tables and migrations are unchanged.
  - Admin: `pkg/admin` is `ext/admin` (the SPA bundle is embedded from
    `ext/admin/static`). `mmokit.New` no longer installs the dashboard: call
    `admin.Register(process)` before `Build`. `RegisterAdminPanel` and
    `AdminPanelDef` are `admin.RegisterPanel` and `admin.PanelDef`;
    `DefaultAdminServerFactory` and the `AdminConfig` alias are gone.
    `mmokit.PublishAdminTopic` stays; the topic bus moved to
    `pkg/admintopic` (`admin.BusFor`/`PublishTopic` are
    `admintopic.BusFor`/`Publish`). A coordinator without the dashboard
    linked logs that it is off and still serves `/metrics`; an explicit
    `--admin-enabled` is then a startup error.
  - `--argon2-concurrency` is applied by `auth.Register`, `admin.Register`
    and `chat.Register`, the modules that hash passwords, instead of by
    `universe.New`.
  - Flags and their defaults are unchanged. `examples/simple` no longer
    serves the dashboard or opens a database, and its `just run` no longer
    needs PostgreSQL.

- **Chat moved out of the facade into `ext/chat`.** `pkg/services/chat` is
  now `github.com/mmokit/mmokit/ext/chat`, an optional package of the root
  module, and the facade's chat API is gone: `RegisterChatService` is
  `chat.Register`, `ChatOpts` and `DefaultChatOpts` are `chat.ServiceOpts`
  and `chat.DefaultServiceOpts`, and `DefaultChannelDef`, `ChannelKind` and
  the `ChannelKind*` constants come from `chat`. `RegisterChatServiceWithMock`
  and `RegisterChatServerEvents` are deleted: set `ServiceOpts.Repository`
  (for example to `chattest.NewMock()`) to run without Postgres, and
  `chat.Register` registers the server events. The Postgres repository
  (`chat/postgres.New`) is now `chat.NewPostgresRepository`, and the test
  helpers that `testing.go` compiled into every build are test-only. Wire
  type names, the `chat.*` tables and the migrations are unchanged, so the
  schema and existing databases are unaffected. An `OnReady` passed with a
  zero `UserRateMax` is no longer dropped by the defaulting.

- **The order book and pathfinding moved into the space example.**
  `pkg/orderbook` and `pkg/pathfinding` are now
  `examples/space/internal/orderbook` and
  `examples/space/internal/pathfinding`, and the facade's order-book
  aliases (`OrderBookService`, `OrderBookConfig`, `Order`, `Trade`,
  `PlaceResult`, `OrderBookView`, `OrderSide`, `NewOrderBookService`,
  `DefaultOrderBookConfig`, `SideBuy`, `SideSell`) are gone. A game that
  used them copies the package. The order book's `GetBook` and `OrderCount`
  became unexported helpers, since they read its maps without the lock that
  every other method takes.

- **WASM systems are gone.** `mmokit.AddWasmSystem`, `AddWasmSystemNamed`,
  `NewWasmSystem` and `SwappableSystem`, the `wasm.list`, `wasm.load`,
  `wasm.unload` and `wasm.swap` operator verbs, the `pkg/wasmabi`,
  `pkg/wasmhost` and `pkg/wasmsys` packages and the root `just wasm-build`
  recipe are deleted, and the module no longer depends on wazero. Write
  systems in Go; change logic by rolling hosts. `mmokit.Tint` is deleted
  too: `examples/4node-basic` declares its own `Tint` and animates it with a
  native `TintSystem` (tunable `tune set Tint rate <rad/s>`, default 4, the
  old module's speed), which runs before `Network` and so reaches clients a
  tick sooner. The 4node-basic wire schema is unchanged.

- **Auth is HTTPS only: the op-channel auth operations are gone.**
  `mmokit.RegisterAuthService` no longer registers the `AuthLogin`,
  `AuthRegister`, `AuthValidateToken`, `AuthLogout` and `AuthChangePassword`
  typed ops, so the generated SDKs lose `authLogin`, `authRegister`,
  `authValidateToken`, `authLogout` and `authChangePassword` and the 4node-basic
  and space schema fingerprints change: regenerate SDKs with
  `just client-sdk examples/<name>`. No shipped client called them. Sign in
  with `POST /auth/login` or `/auth/register`, which set the session cookie the
  WebSocket upgrade reads; the C# SDK's `ConnectAsync` already does this. Also
  deleted: `auth.Service.HandleLogin`, `HandleRegister`, `HandleValidateToken`,
  `HandleLogout`, `HandleChangePassword` and `Bus`; the
  `AuthValidateTokenRequest`/`Response`, `AuthLogoutResponse` and
  `AuthChangePasswordResponse` types; the `service.AuthLoginSucceededEvent`,
  `AuthLogoutEvent` and `AuthRegisteredEvent` bus events, which only those ops
  published; and `Process.IsUserSessionActive`.
- **Service op codes and the grant store are gone.** `ServiceKind.OpCodes`,
  `mmokit.OpCodes`, `mmokit.OpEventCode` and the op-code lookups on the service
  registries are deleted (service ops are typed ops, routed by request type),
  and the server-internal `ServiceRecord` and `ServiceAnnounce` mesh messages
  lose `op_codes`: redeploy every process together. `cmdsys.GrantStore`,
  `NewInMemoryGrantStore`, `DispatcherConfig.Grants`, `cmdsys.Parse` and
  `ErrRefuseGlobalWildcard` are deleted; a command's caller carries its own
  grants (`Caller.Grants`), as every caller already did.
- **The tick-callback API is gone; post-simulation observers are lifecycle
  systems.** `mmokit.OnWorldTick`, `OnTick`, `OnTickEach`, `OnWorldTickAll`,
  `OnTickAll` and `OnTickEachAll`, and `Stage.RegisterTickCallback` and
  `Stage.TickCallbacks`, are deleted. Write per-tick logic as a system with
  `Query` fields (`process.AddSystem(mmokit.NewSystem(&MySystem{}))`). Logic
  that must run after every system and before the tick's removal flush, as
  the old callbacks did, registers with the new
  `process.AddLifecycleSystem(def)`: an ordinary system, built per cell
  (cells from splits, merges and migrations included) and run in that
  Lifecycle phase in registration order. Space's death observer is now
  `DeathObserverSystem`, a lifecycle system, at the same point in the tick,
  so respawn, loot and kill timing are unchanged.
- **`ForEach1`, `ForEach2`, `ForEach3`, `Any` and `FindOne` are gone.** They
  iterated raw filters, so unlike `mmokit.Query` they also visited
  neighbour-owned replicas and Ghost entities. Iterate with `Query` fields in
  a system, or with `q := mmokit.NewQuery[Bundle](stage)` outside one; both
  see only the entities the cell owns unless the query opts in with
  `mmokit.IncludeAll()`. In the space example, world editing (`world.*`
  verbs and `world.reload`) no longer despawns a neighbour's border
  replicas, `poi.list` and the map's station markers no longer repeat a
  neighbour's POI or station, a cell next to the station cell no longer
  respawns dead players itself, and POI rosters and beam channels ignore
  replicas. NPC targeting, Support healing and the selling, banking and
  docking range checks still see entities just across a cell seam.

- **Every admin read and stream topic needs a grant.** Any signed-in
  operator could read every dashboard area and stream any topic, whatever
  their grants; only the audit log checked one. Now:
  - Each read needs `admin.read.<area>`: `admin.read.cluster`
    (`/admin/api/cluster`), `admin.read.cells` (`/cells`, `/cells/{id}`),
    `admin.read.hosts`, `admin.read.gateways`, `admin.read.players`
    (`/players`, `/players/{name}`), `admin.read.events`, `admin.read.perf`
    (`/perf/{cell}`), `admin.read.logs` (`/logs/recent`, `/logs/categories`)
    and `admin.read.audit`, which replaces `admin.audit`. Without it the
    route answers 403 naming the grant, before any work.
  - `/admin/api/stream` subscribes to a topic only with
    `admin.stream.<topic>` (`admin.stream.cells`, `.hosts`, `.gateways`,
    `.players`, `.events`, `.topology`, `.alerts`, `.logs`, `.tunables`,
    `.world.changed`, and one per topic a game panel names in
    `AdminPanelDef.Topics`, such as `admin.stream.bots`). A request naming a
    topic the operator lacks, or one no publisher declares, answers 403
    listing them and subscribes to nothing. A game topic no registered panel
    names is no longer streamed.
  - An open stream ends with an `event: session-ended` as soon as its
    session does: the operator is deleted or changes password, the session
    signs out, or the sweeper removes it after it expires (within a minute).
    The dashboard then returns to sign-in.
  - The log-category toggle (`POST /admin/api/logs/categories/{cat}`) needs
    `admin.logs`, the grant `log.set` already needed.
  - The command catalog (`GET /admin/api/commands`) lists only the verbs the
    operator may invoke, and `GET /admin/api/commands/{verb}` answers 403 for
    any other; `GET /admin/api/panels` lists only the panels whose topics and
    initial fetch the operator may read.
  - The session view and login response carry `reads` and `topics`, the
    areas and topics the session may read; the dashboard hides every page
    the operator cannot open and names the missing grant on a deep link.
  - `admin.SessionStore` gains `Ended(hash)`, a channel closed when the
    session leaves the store; a custom store must implement it.

  Operators with `*.*`, `admin.*` or `admin.read.*` plus `admin.stream.*`
  keep what they had. Give narrower operators the read and stream grants
  for the areas they use, and rename `admin.audit` to `admin.read.audit`.

- **Diagnostics moved off the public port and behind authentication.** The
  gateway's client listener (`:8080`) served `/metrics`, the command catalog
  (`/commands`, `/commands/{verb}`), the topology commit log (`/events`),
  per-connection write stats (`/debug/conn-stats`) and a heartbeat WebSocket
  (`/probe-ws`, with its origin check off) to anyone who could reach it. It
  now serves none of them; they answer 404 there. The admin listener
  (`--admin-listen`) is the one diagnostics plane:
  - `GET /metrics` stays at the admin listener's root and answers a bearer
    token read once at startup from the new `--metrics-token-file`
    (`Config.MetricsTokenFile`; whitespace trimmed, at least 16 bytes; an
    unreadable or short file stops startup), or an operator session holding
    the new grant `admin.diagnostics`. With neither it answers 401.
  - The rest are operator-only, under the admin path so the session cookie
    reaches them: `/admin/api/diag/commands`, `/admin/api/diag/commands/{verb}`,
    `/admin/api/diag/events`, `/admin/api/diag/conn-stats` and
    `/admin/api/diag/probe-ws`. They need an operator session with
    `admin.diagnostics` (401 without a session, 403 without the grant), and
    exist only on a coordinator with the admin dashboard enabled. The probe
    WebSocket accepts only the admin listener's own origin, or a client that
    sends no `Origin`.
  - A host, gateway or service process now binds the admin listener when
    `--admin-listen` is named on its command line, and serves `/metrics`
    there (to the scrape token only). The default `:9101` still binds only on
    a coordinator, so a one-machine distributed cluster does not collide.
  - `universe.AdminServer` gains `RequireGrant(grant, handler)`, which
    `admin.Server` implements; a custom `Config.Admin.ServerFactory` must
    implement it too.

  Operator steps: generate a token (`openssl rand -hex 32 > metrics-token`,
  mode 0600), pass `--metrics-token-file=<path>` to each process you scrape,
  and point Prometheus at the admin listener with
  `authorization: { type: Bearer, credentials_file: <path> }` instead of the
  gateway port; to scrape a host or gateway process, also give it an explicit
  `--admin-listen`. Grant `admin.diagnostics` to operators who use the
  diagnostics (`*.*` already includes it). In this repository,
  `just metrics-token` writes `data/metrics-token`, which `prometheus.yml`
  and the space and cube3d `dev`/`run` recipes use; the space dev overlay and
  the Vite proxy read the diagnostics from `:9101` with the browser's admin
  session (sign in at `/admin/` first); `diagnostics/probe.ts` (`just probe`)
  targets `:9101` and signs in with `MMOKIT_ADMIN_USER` and
  `MMOKIT_ADMIN_PASSWORD`.

- **Mesh wire: redeploy every process together.** The server-internal
  MeshControl messages lost five stubs that nothing produced or consumed
  (`SplitComplete`, `MergeComplete`, `PersistBatch`, `PlayerHandoff`,
  `PersistResult`), and `HostMessage` and `CoordMessage` were renumbered from
  1. A host, gateway or service process from before this change cannot talk
  to a coordinator from after it; upgrade a multi-process cluster in
  lockstep. Clients are unaffected: no client-facing message changed.

- **Dead facade and `pkg/net` symbols removed.** Nothing in the framework
  or the examples used them, and one was wrong:
  - `mmokit.EntityDef`, `mmokit.EntityRegistry` and
    `mmokit.NewEntityRegistry` (and `pkg/engine/registry.go`): the console's
    `entity.spawn` and `mmokit.RegisterKind` replaced them.
  - `mmokit.CountRealEntities`: count with an ECS filter on `NetworkID`
    without `Replica` and `Ghost`.
  - `mmokit.UnmarshalCollider`: it decoded the 14-byte collider layout that
    predates `Collider.Depth`, so it would misread the 18-byte collider the
    current encoder writes. Nothing called it; the transfer frame decodes
    colliders itself.
  - `net.ConnManager.ListenAndServe` and `net.ConnManager.Handle`: no
    process ran that server, so routes registered through `Handle` were
    never served. Mount `HandleWebSocket`, `HandleProbeWS` and
    `HandleConnStats` on your own mux; `pkg/universe` already does.

- **Cross-origin state-changing requests are refused (CSRF).** Nothing
  checked where a cookie-authenticated request came from, so any page the
  user's browser opened could log a player out, log them into another
  account, change a password, mint a UDP key or drive the admin API with
  their session. Every `POST`, `PUT`, `PATCH` and `DELETE` to `/auth/*`,
  `POST /auth/udp-key`, a game route mounted through `Config.HTTPRoutes`,
  and every `/admin/api` route (admin login included) now answers 403 unless
  the browser marks it same-origin (`Sec-Fetch-Site: same-origin`, or an
  `Origin` whose host is the request's `Host`), or its `Origin` is in
  `--allowed-origins` (player listener only; the admin API accepts its own
  origin only). `Sec-Fetch-Site: same-site` is refused: `SameSite=Strict`
  cookies still reach a sibling port or subdomain. Requests with neither
  `Origin` nor `Sec-Fetch-Site`, as the C# SDK, the Go bots and `curl` send
  them, are unaffected, and so are `GET`, `HEAD` and `OPTIONS`. The rule is
  net/http's `CrossOriginProtection`. `auth.ServiceOpts.AllowedOrigins` is
  new; `RegisterAuthService` fills it from `--allowed-origins`. The admin
  session cookie was already `SameSite=Strict` and is unchanged.

  Operator steps: a browser client served from another origin than the
  gateway must be listed in `--allowed-origins` (it already had to be, for
  CORS and the WebSocket upgrade). Serve the admin dashboard from the admin
  listener itself or through a proxy that keeps the browser on one origin;
  a reverse proxy that rewrites `Host` still works with every current
  browser, which sends `Sec-Fetch-Site`.

- **`AnonymousAuth` needs loopback or `--dev-anonymous-auth`.**
  `Config.AnonymousAuth` gives every WebSocket connection a player session
  without login, and nothing stopped a production process from serving it.
  `Build` now panics with an error naming the flag when `AnonymousAuth` is
  set and the gateway's client listener binds beyond loopback, which the
  default `:8080` always does. The new local-development flag
  `--dev-anonymous-auth` (`Config.DevAnonymousAuth`) allows it. A process
  with no client listener (`HTTPPort` < 0, no gateway role) or running
  `--dump-schema` is not refused.

  Operator steps: a game that relies on `AnonymousAuth` passes
  `--dev-anonymous-auth` in its development recipes (the `simple` and
  `cube3d` recipes do) and registers the auth service
  (`mmokit.RegisterAuthService`) for any deployment. Do not set
  `Config.DevAnonymousAuth` in code.

- **One origin allowlist: `--allowed-origins` replaces `--cors-origins`
  and `--ws-allowed-origins`.** The gateway had two browser-origin lists:
  `--cors-origins` for credentialed CORS and `--ws-allowed-origins` for the
  WebSocket upgrade, which fell back to the CORS list when unset and also
  accepted scheme-less hosts and glob patterns that CORS never matched. One
  flag now governs both, matched the same way. Entries must be exact origins,
  `scheme://host[:port]`; host case and a default port are normalized, and a
  wildcard (`*`), a scheme-less host, a path or a query fails startup with an
  error naming the entry. Empty (the default) still means same-origin browser
  access only, and native clients that send no `Origin` header are
  unaffected. A non-empty list still switches the player session cookie to
  `SameSite=None; Secure`. `Config.CORSOrigins` and `Config.AllowedWSOrigins`
  are replaced by `Config.AllowedOrigins []string`.

  Operator steps: rename `--cors-origins=<list>` to
  `--allowed-origins=<list>`. Move every `--ws-allowed-origins` entry into
  the same list, written as a full origin (`app.example.com` becomes
  `https://app.example.com`); a pattern such as `*.example.com` must be
  expanded to the origins it was meant to cover.

- **Client IP behind a proxy: `--trusted-proxies` replaces
  `AuthOpts.TrustedProxyHeader`.** With `TrustedProxyHeader` set, the auth
  service took a request's client IP from the leftmost `X-Forwarded-For`
  hop, which is whatever the client wrote, so one client could rotate past
  the per-IP login limit and forge the audit trail. The new
  `--trusted-proxies` flag (`Config.TrustedProxies`) takes a
  comma-separated list of CIDR prefixes (a bare IP is one host); an invalid
  entry fails startup. `X-Forwarded-For` is read only when the TCP peer is in
  the list, and then from the right: the client is the first hop that is not
  a trusted proxy. The same rule now applies to `/auth/*`, the WebSocket
  op-channel and the admin login lockout and audit, which previously ignored
  the header and saw the proxy's address. Empty (the default) trusts no
  proxy.

  Operator steps: behind a reverse proxy or load balancer, pass its
  addresses, for example `--trusted-proxies=10.0.0.0/8`, on every gateway
  and coordinator process. Code that set `AuthOpts.TrustedProxyHeader`
  passes the flag instead; `RegisterAuthService` fills
  `AuthOpts.TrustedProxies` from it.

- **The admin session cookie is always `Secure`.** It used to drop `Secure`
  whenever `--admin-listen` looked like loopback, and the default `:9101`
  counted as loopback even though an empty host binds every interface. So
  the cookie went out without `Secure` on a public bind, even with TLS
  configured. The bind address and TLS settings no longer affect it; only
  `--dev-insecure-cookie` drops `Secure`, the same flag that already governs
  the player cookie. Browsers accept `Secure` cookies on `http://localhost`,
  so local development over plain HTTP keeps working. An operator who
  reaches the admin dashboard over plain HTTP on any other host must either
  serve it over TLS or pass `--dev-insecure-cookie` on a trusted network.
  `admin.Config.BindAddr` is removed, and `admin.Config.DevInsecureCookie`
  replaces it.

- **No default admin credential.** An empty admin operator table used to get
  an `admin` / `admin` operator with `*.*` grants. It now gets the operator
  `admin` with a random one-time password, printed once to stderr in a
  banner, or written with mode 0600 to the new `--admin-bootstrap-file=<path>`
  (an existing file is never overwritten: the first run then creates no
  operator and says so on stderr). The password never goes through the
  process logger. Until that operator sets a password of their own, their
  session can only call the new `admin.self.password` verb, `GET
  /admin/api/auth/session` and logout; every other admin route answers 403
  `{"error":"password change required"}`, and the dashboard shows only the
  change form. `admin.self.password` takes the current and the new password
  (at least 12 characters) and is open to every operator for their own
  account, whatever their grants. Migration 003 adds
  `engine.admin_operators.must_change_password`, defaulting to false. The
  login and session responses gain `mustChangePassword`, and
  `persist.AdminOperatorRepository.UpdatePasswordHash` takes a `mustChange`
  argument.

  Operator steps: on a fresh database, read the password from the
  coordinator's stderr (or the bootstrap file), sign in as `admin`, set a new
  password, and delete the bootstrap file. Existing operators are untouched,
  so a database seeded by an earlier version may still hold `admin` /
  `admin`: rotate it with `admin operator password admin` on the console or
  from the dashboard's Users page. Scripts that logged in as `admin` / `admin`
  must use the generated password.

- **Login no longer tells who exists, or what state an account is in, to a
  caller without the password.** Player login (`/auth/login` and the typed
  op) and admin login now run one argon2id verify on every path: an unknown
  username verifies against a fixed dummy hash with the real parameters, so
  it costs what a wrong password costs and gets the same answer. Player
  login checks the password before the account's state:

  - a wrong password answers `INVALID_CREDENTIALS` (HTTP 400) whether the
    account is active, disabled or locked. It used to answer
    `ACCOUNT_LOCKED` "account disabled" or "account locked" before looking
    at the password;
  - a disabled account with the right password still answers
    `ACCOUNT_LOCKED` "account disabled" (HTTP 429);
  - a locked account answers `INVALID_CREDENTIALS` even with the right
    password, and no longer carries `retry_after_ms`: an answer that
    differed for the right password would let guessing continue through
    the lockout. The lockout itself is unchanged (5 failures, 15 minutes).

  A client that showed "account locked, retry in N" now shows its
  invalid-credentials message for the lockout's duration.

- **Sessions end when the account or its password changes.** Deleting an
  admin operator, or changing an operator's password with
  `admin.operator.password` or `admin.self.password`, now ends every
  dashboard session that operator holds at once; they used to stay valid
  until they expired. A self change ends the caller's own session too, and
  the dashboard signs back in with the new password as before. Each
  revocation is logged under the `admin` category with the count. Expired
  admin sessions are now swept from memory every minute, and the sweeper
  stops with the admin server.

  A player's password change (`POST /auth/change-password`) now revokes
  every session of the user, including the one that made the change, and
  re-issues the caller's session cookie with a fresh token (same
  attributes as login). It used to keep the current token, so a stolen copy
  of it survived the change. A browser client needs no change; a client
  that stored the old cookie value elsewhere must take the new one from the
  response's `Set-Cookie`. The typed op `auth.AuthChangePasswordRequest`,
  whose response cannot carry a token, now leaves the user with no session:
  sign in again with the new password.

  API: `admin.SessionStore` gains `DeleteByUsername`, and its
  `DeleteExpired` returns the number removed; `admin.RegisterOperatorCommands`
  takes the session store and a logger.

- **argon2id work is bounded per process, and a saturated server answers
  503.** Every password hash and verify (player register, login and
  change-password, admin login and operator verbs, chat channel passwords)
  takes one of `--argon2-concurrency` slots (`Config.Argon2Concurrency`;
  default `GOMAXPROCS/2`, at least 1). Each holds 64 MiB, so a burst of
  logins could previously exhaust memory. Work that finds no free slot
  within 2 s is refused and logged: player auth answers the new code
  `UNAVAILABLE` (13) with HTTP 503 and `Retry-After: 1`, admin login answers
  503 with `Retry-After: 1`, the operator verbs return an error saying to
  retry, and chat answers `RATE_LIMITED` with `retry_after_ms`. Player auth
  responses with `retry_after_ms` (429 and 503) now also set `Retry-After`.
  `auth.HashUsesParams` is unexported; `auth.PasswordHasher` and
  `auth.Argon2idHasher` are new, and `auth.HashPassword` /
  `auth.VerifyPassword` can return `auth.ErrArgonBusy`.

- **Secret command arguments are redacted from every audit record, and the
  command audit trail is on by default.** `cmd:"secret"` arguments, the
  operator passwords of `admin.operator.create`, `admin.operator.password`
  and `admin.self.password`, used to reach the admin audit ring in
  plaintext, where `GET /admin/api/audit` served them to any operator with
  the `admin.audit` grant, and the cmdsys audit records. Every audit record
  now carries `"[redacted]"` in their place: the dashboard's audit view, the
  `cmdsys:audit` log lines and any `cmdsys.AuditSink`. The redaction follows
  the verb's argument schema, whether the arguments arrive as JSON, as
  console text or as a mesh-delivered command. Arguments of a verb with a
  secret field that do not parse are recorded as `"[redacted]"` whole, and a
  command for an unknown verb records no arguments.

  `cmdsys:audit` is now an always-on startup category, so every process logs
  one line per command it runs: the verb, the caller, the delivering peer on
  a mesh path, the arguments (secrets redacted) and the outcome. Turn it off
  on a running process with `log off cmdsys:audit` on the console or from
  the dashboard's log page.

  API: `cmdsys.AuditArgs` and `cmdsys.RedactedMarker` are new.
  `cmdsys.AuditRecord.ArgsJSON` is set on both phases and only ever holds
  the redacted form. Registering a verb whose Args put `cmd:"secret"` on
  anything but a plain string field (no enum) now fails.

- **Three engine API signatures changed with CE-008** (tick timing and
  loop-job lifecycle). No wire format moves and no client is affected; these
  are compile errors for a game embedding the framework.

  - `mmokit.Hooks.PreFlush` is now `func(dt float32)` rather than `func()`.
    It receives the loop's own timestep, which is what stops a system and an
    `mmokit.OnWorldTick` callback from integrating different values of `dt`
    inside the same tick.
  - `Engine.SubmitLoopJob` returns `error` rather than `bool`: `nil`,
    `ErrLoopQueueFull`, or `ErrCellStopped`. The old `true` on a stopped loop
    was indistinguishable from `true` on a live one, so a caller owing a
    client a response left it pending forever.
  - `mmokit.NewCellMetrics` takes the tick budget as a `time.Duration` rather
    than a tick rate as an `int`. Note that an untyped constant call site
    (`NewCellMetrics("x", 20, ...)`) still compiles and now means 20
    nanoseconds — check yours.

  Behaviour worth knowing even though it is not a signature change: a tick
  rate that does not divide 1000 now rounds to the nearer whole-millisecond
  period instead of truncating, so a configured 60 Hz runs at 58.8 Hz rather
  than 62.5 Hz. `RunOnLoop` on a loop that has already exited returns
  `ErrCellStopped` immediately instead of blocking, and a job whose caller's
  context expires while it is still queued is now discarded rather than
  applied on a later tick.

- **The UDP wire format is now version 2, and UDP clients must authenticate
  over HTTPS before they connect.** Every UDP packet changes shape, so a v1
  client cannot talk to a v2 server or the reverse: **redeploy both halves
  together.** WebSocket clients are entirely unaffected.

  What changed on the wire:

  - Data packets carry an explicit AEAD counter and a ChaCha20-Poly1305 sealed
    body. Cleartext headers are authenticated as additional data. ACKs and
    disconnects are sealed too — in v1 anyone who learned a token could retire
    a frame the peer never received, or tear the session down.
  - A version byte follows the type byte on **every** packet, not just the
    handshake (CE-009, `docs/archive/roadmap-2026-08.md` §6). It versions the packet envelope: a
    peer running a different packet layout is rejected at the first datagram.
    It does **not** version the sealed payload's shape — that needs CE-009's
    schema fingerprint, which is not in this release.
  - A new `ConnConfirm` (`0x06`) step carries the key ID and echoes a stateless
    HMAC cookie. The server now retains nothing for a peer that has not proven
    return routability, which removes the pending-handshake table and the
    spoofed-address denial window it exposed.
  - The 32-bit token stops being a credential and becomes a session index. The
    AEAD tag is the credential.

  What changed for clients:

  - Clients authenticate over HTTPS and draw a short-lived session key from the
    new `POST /auth/udp-key` before opening a socket. `UdpTransport.Connect` and
    `udpclient.Dial` therefore take a key ID and key; there is no
    unauthenticated connect path.
  - **Op-channel authentication is retired in the C# client.** The generated
    client gained `ConnectAsync(baseUrl, host, port, username, password)`, which
    performs the HTTPS auth, draws the key, and completes the handshake. The
    server binds the player from that key, so a connected session is already an
    authenticated one and the old post-connect `AuthLogin`/`AuthRegister` round
    trip is gone. Browser clients already authenticated over HTTPS and are
    unchanged.

  **Client wire type IDs are unchanged.** UDP framing is not the reflection
  codec; verified by byte-diffing the `--dump-schema` output of all three
  examples across the change.

- **The facade moved to the module root.** Games now import
  `github.com/mmokit/mmokit` instead of `github.com/mmokit/mmokit/pkg/mmokit`.
  Update the import path; no other change is required, because the package is
  still named `mmokit` and every exported symbol kept its name.

  **The wire format is unchanged.** Client wire IDs hash
  `reflect.Type.String()`, which qualifies by package *name*, not import path —
  so moving the package between directories is not a protocol change. Verified
  by byte-diffing the `--dump-schema` output of all three examples before and
  after: identical. A client built against v0.1.0 still talks to a server built
  from this commit, subject to the same-commit rule in
  [`README.md`](README.md#status).

- **`mmokit.SyncCellTunables` was removed.** It had no callers and was only
  ever reached through the `universe.OnCellSystemsReady` hook — internal wiring
  that had leaked into the exported surface. It now lives at
  `tunectl.SyncCellTunables`, inside `internal/`.

### Changed

- **Cell loops wake on the slot grid, one OS thread each.** Every running
  cell loop now locks its goroutine to an OS thread and sleeps to the start
  of the next tick of the cluster clock's grid with `clock_nanosleep` on an
  absolute deadline (`time.Sleep` off Linux), instead of a `time.Ticker` at
  an arbitrary phase. Ticks wake about 0.1 ms after the boundary rather
  than about 0.6 ms late, and each tick reads a cluster tick of its own; at
  120 Hz the ticker could read one tick twice and skip the next. A host
  running N cells holds N threads for their loops; size hosts accordingly.
  A tick that overruns its period is followed at once by one in the tick it
  ran into, and ticks that pass entirely are not run. Stopping a cell wakes
  its sleeping loop at once. `Engine.SetClusterClock` sets the clock an
  engine used outside a `Process` schedules against (the wall clock by
  default).

- **Exact 30, 60 and 120 Hz ticks.** The cluster clock is integer
  nanoseconds and the tick rate is rational (ADR-0003): tick `k` starts
  `floor(k × 1e9 / rate)` ns after the Unix epoch, and the cluster tick,
  the commit-tick handoff and every replication `producedAtMs` stamp derive
  from that one grid. Every integer `TickRate` from 1 to 1000 now runs
  exactly (60 Hz ran at 58.8 Hz and 120 Hz at 125 Hz), systems get
  `dt = 1/rate`, and a stamp is the whole millisecond of its tick's start,
  so at 60 Hz consecutive stamps are 16 or 17 ms apart and a second of ticks
  spans exactly 1000 ms. At 20 Hz every tick and stamp is unchanged.
  `ServerConfig.TickRate`, the perf snapshot's `TickHz` and the console perf
  block report the rate the loop runs at (20 when unset, 1000 when above
  1000). Space's respawn grace, persist flush and full-refresh intervals
  count ticks of the actual rate.

- **Split, merge and migrate cross the mesh in every mode.** In a process
  that runs the coordinator and a host (the `all` preset, or
  `coordinator,host`) the coordinator now sends its own host each transfer
  command, commit notice and abort over MeshControl, the host ships each
  cell's entities and sessions as a `CellTransfer` frame over its
  in-memory self link (or to another in-process host over the in-memory
  transport), and reports ready over MeshControl, exactly as between
  processes. Transfers there are therefore asynchronous, and a slow or
  failed step rolls back on the orchestrator's timeout as it does in a
  distributed cluster. A `CellTransferReady` sent as a MeshData frame is
  now refused; it only ever travels over MeshControl.

- **The coordinator's own host takes its cell operations over
  MeshControl.** A process that runs the coordinator and a host (the `all`
  preset, or `coordinator,host`) now serves MeshControl on its in-memory
  listener, and its host registers there under its own ID, as a remote host
  does over TCP. Split, merge and migrate release and rename that host's
  cells with the same `CellRelease`/`CellRename` messages and acks a remote
  host gets, so a `coordinator,host` process always runs the control plane
  too, with or without `--control-listen`. The host's ID is reserved like
  the in-process gateway's: no peer from another process can register under
  it. A release now reports failure when the host runs no such cell (it used
  to ack success), and a remote host's release stops the cell it runs under
  that ID. An orphaned cell the assignment pass places on the coordinator's
  own host now starts there, where the assignment used to fail; that host
  gets no NetID range grant, because its cells already draw from the
  coordinator's allocator.

- **A full cell inbox no longer drops mesh frames from other hosts.**
  Handoffs, spawn transfers, player assignments and other control messages
  that arrive over MeshData while the destination cell's inbox is full now
  wait in a per-cell backlog drained at the cell's next tick, in arrival
  order, as a same-process sender's retained queue already did; cross-cell
  actions and forwarded input stop at 1,024 per cell, and border frames are
  still dropped. Nothing is kept for a cell whose loop has stopped or
  faulted.

- **HTTP listeners time out idle and slow connections, and cap request
  bodies.** The gateway and admin listeners had no timeouts, so a client
  could hold a connection open indefinitely by trickling a request or never
  reading the response. Both now set `ReadHeaderTimeout` 10 s, `ReadTimeout`
  30 s, `WriteTimeout` 60 s and `IdleTimeout` 120 s: a kept-alive connection
  idle for two minutes is closed, and a response still being written a minute
  after its request is cut off. Game WebSockets, `/probe-ws` and the
  dashboard's `/admin/api/stream` lift the write deadline for themselves and
  are not affected. JSON request bodies are capped: 64 KiB for `/auth/*`,
  admin login and the log-category toggle, 1 MiB for admin command arguments.
  A larger body answers `413 Request Entity Too Large` instead of being read
  in full, and the rejection is logged. No legitimate request comes near
  either cap, and nothing needs configuring.
- `SystemBase`, `WireSystem` and `Any` / `FindOne` / `ForEach{1,2,3}` are now
  implemented in `pkg/universe` and re-exported from the facade — `SystemBase`
  as a type alias, the rest as forwarders. Game code sees no difference.
- The admin topic bus moved to `pkg/admin` (`admin.BusFor`,
  `admin.PublishTopic`). `mmokit.PublishAdminTopic` is unchanged for callers.
  The new `admin.ForgetBus` releases a process's cached bus, which previously
  pinned every `*universe.Process` for the life of the program.
- New `universe.Process.CellsMatching(node, cell)` implements the `--node` /
  `--cell` operator filters that the built-in `wasm.*` and `tune.*` verbs share.

## v0.1.0 — first public release

The first tagged, published version. Everything below already existed; this
entry describes what the release contains rather than what changed inside it.

### Framework

- Server-authoritative simulation with an Ark-based ECS and a fixed-timestep
  loop per cell, 20 Hz by default.
- Dynamic spatial partitioning: cells split under load, merge when quiet, and
  migrate between hosts. Entity handoff is epoch-gated, so exactly one host has
  authority at any tick.
- Interest-managed delta replication with quantised snapshots, per-connection
  baselines, and border replicas for cross-cell visibility.
- Four composable process roles — coordinator, host, gateway, service — running
  in one process or many. The coordinator is a control plane; payloads travel
  directly between gateways, hosts, and services.
- Typed binary client events, input, and request/response operations over
  WebSocket, with an experimental UDP transport that is off by default.
- TypeScript and C# client SDKs generated from registered Go types.
- Hot-swappable Go/WASM game systems.
- PostgreSQL-backed engine and game persistence, pluggable auth and chat
  services, and typed operator commands shared by the console and the Svelte
  admin dashboard.

### Examples

- `examples/simple` — the smallest runnable game.
- `examples/4node-basic` — distributed roles, services, WASM systems, generated
  SDK.
- `examples/space` — the reference space game: combat, mining, NPCs, an
  economy, a world editor, and a PixiJS client. The framework's regression bed.

### Known limitations

Documented rather than discovered: see the Known limitations section of
[`SECURITY.md`](SECURITY.md) for the UDP transport's lack of authentication,
the shared-secret mesh model, and the development defaults. `docs/roadmap.md`
tracks everything else, including the 2D/3D program this release predates.
