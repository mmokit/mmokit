# AGENTS.md

The one rules file for every coding agent and human contributor in this repository. [`CLAUDE.md`](CLAUDE.md) points here; a nested `AGENTS.md` may only narrow these rules for its subtree. Every rule below was checked against source on 2026-10-30; when a rule and the code disagree, fix whichever is wrong in the same change, or report it.

## 1. Authority order

1. Current source, tests, `go.mod`, [`justfile`](justfile) and [`.github/workflows/`](.github/workflows/). These decide what is true.
2. This file, for how to work.
3. Accepted ADRs in [`docs/adr/`](docs/adr/README.md), for decisions in force.
4. [`docs/architecture.md`](docs/architecture.md) (current state), [`docs/roadmap.md`](docs/roadmap.md) (direction, non-goals, open items) and the active program's documents under [`docs/programs/`](docs/programs/README.md).
5. Package READMEs and [`docs/mmokit-guide.md`](docs/mmokit-guide.md): orientation only. Confirm every identifier with `rg` before writing code against it.
6. [`docs/archive/`](docs/archive/README.md): history. Never proof of current behavior; several archived documents describe removed APIs. Removed APIs that archived documents still show, and that must not be revived: `mmokit.NewCoordinator`; generic `mmokit.SystemBase[World]`; `GameWorld` structs embedding `*mmokit.Stage`; query `Init` or `All` methods; `SpawnEntity`, `WithCollider`, callback-style `AddSystem(name, factory)`; client-facing `enginepb` messages.

## 2. Active program

The **modernization program** is the active multi-phase effort: stay in Go ([ADR-0001](docs/adr/0001-stay-in-go.md)) and re-architect toward a data-oriented endstate. Start at [`docs/programs/modernization/README.md`](docs/programs/modernization/README.md). Unit-level status lives only in its [`plan.md`](docs/programs/modernization/plan.md); the phase summary and every open item outside the program live in [`docs/roadmap.md`](docs/roadmap.md) §5-§6. Do not start unsequenced subsystem rewrites; propose them as a plan unit or roadmap item first.

## 3. Architecture snapshot

Current state only; [`docs/architecture.md`](docs/architecture.md) owns the detail.

- Go module `github.com/mmokit/mmokit`, `go 1.26.0` with `toolchain go1.26.6` pinned in `go.mod`. Read the Go version from `go.mod`; never hard-code it elsewhere.
- Server-authoritative, partitioned world. Each cell runs its own ECS loop (Ark ECS underneath) at a default 20 Hz (`pkg/engine/tick_schedule.go:11`); every integer rate up to 1000 Hz is exact, because ticks are slots of the rational grid of [ADR-0003](docs/adr/0003-rational-cluster-clock.md) and the cluster clock is integer nanoseconds. Clients send typed input and receive absolute world coordinates without knowing the topology.
- **Two spatial profiles, both implemented.** `Config.Dimension` (`pkg/universe/coordinator.go:399`) selects `Dimension2D` (the zero value) or `Dimension3D` at construction. It selects behavior, never types: one component set carries Z and quaternion rotation, and a 2D process pays zero extra wire bytes. The narrow phase (`pkg/spatial/narrow3d.go`, `contact.go`) and `Raycast` (`pkg/spatial/ray3d.go:43`) are three-dimensional; `RaycastXY` is deleted.
- Module root (`package mmokit`): the public game-facing facade. `pkg/engine` (ECS loop, systems, players, loop jobs, console), `pkg/universe` (processes, roles, cells, topology, gateways, mesh, transfers, commit plans, integrity), `pkg/system`, `pkg/replication`, `pkg/quantize`, `pkg/net` (generic systems, replication, codecs, WebSocket and UDP), `pkg/spatial` (broad and narrow phase), `pkg/cmdsys`, `pkg/service` (typed commands, service framework), `pkg/persist` (engine persistence interfaces and the `Store` seam), `pkg/authn` (the session-resolver seam the gateway reads), `pkg/admintopic` (the admin topic bus games publish to). Optional modules live under `ext/`, each wired by its own `Register` from a game's composition root and never imported by the facade or `pkg/`: `ext/chat` (chat service), `ext/auth` (player accounts and sessions over HTTPS), `ext/postgres` (the PostgreSQL `Store`), `ext/admin` plus `web-admin/` (admin dashboard backend and embedded Svelte 5 SPA). `examples/simple` links none of them (`TestSimpleLinksNoPgx`, `internal/archtest`).
- Four examples: `examples/simple` (smallest API example), `examples/cube3d` (the 3D reference process, `Dimension3D` end to end, with a browser client), `examples/4node-basic` (distributed roles, services, runtime tunables, generated TypeScript SDK) and `examples/space` (the reference 2D game and the framework's regression bed: composition root at `main.go`, game layer under `internal/`, PixiJS client under `web/`, world manifest under `world/`).
- `cmd/sdkgen` generates TypeScript and C# client SDKs; `cmd/csharp-golden` regenerates the C# wire golden; `csharp/` holds the shared C# SDK core. `proto/meshpb/` is the only protobuf schema and is server-internal.
- Process roles: `coordinator` (control plane, assignment state), `host` (cells and their loops), `gateway` (client WebSocket and UDP termination), `service` (selected service kinds). The default `all` preset runs all four in one process. Roles reach each other only over the mesh, whether or not they share a process: MeshControl to the coordinator, MeshData (`HostNetwork`) between gateways and hosts, and a host's cells one another over its in-memory self link; there is no in-process shortcut or transport mode to choose. A host without the coordinator role runs alone (`--mode=host --coordinator-addr=...`).

## 4. Working rules

These are owner decisions. They apply to every change.

### Code

- **Game code imports the `mmokit` facade only**, never `pkg/...` subpaths. When a game needs something the facade lacks, add it to the facade, and raise `TestFacadeExportCount`'s limits (`internal/archtest/facade_test.go`) in the same commit, saying why; a removal lowers them. Today 37 non-test example files still import `pkg/...` directly (`rg -l '"github.com/mmokit/mmokit/pkg/' examples --type go -g '!*_test.go'`); do not add new ones. Modernization Phase 8 removes the rest.
- **No backward compatibility.** Never add re-exports, aliases, deprecated wrappers or compatibility shims for a renamed or removed API; update every caller in the same change. Pre-1.0: API and wire breaks are allowed ([`docs/roadmap.md`](docs/roadmap.md) §3).
- **Proper refactors over stopgaps.** Fix the design rather than patching around it; delete superseded code instead of leaving it beside the replacement; move a pattern two games need into the framework.
- **Omit inferable generic type arguments** (gopls `infertypeargs`): write `mmokit.AddComponent(cmds, e, mmokit.Velocity{})`, not `mmokit.AddComponent[mmokit.Velocity](...)`. Keep them only where nothing infers `T`, as in `mmokit.State[T](stage)`.
- **Log new server-side game logic.** Every new system, verb, handler or state transition logs through the process logger with a category, as `examples/space/internal/game/verb_heal.go:53` does with the categories in `examples/space/internal/game/logcat.go`.
- **Never quantize positions.** Positions replicate as float32; quantize velocity, rotation, sizes and normalized values only. Entities always use base-cell coordinates; never derive coordinates from a sub-cell size.
- **Security best practices by default** for authentication, sessions, credentials, tokens and access control: httpOnly Secure SameSite cookies (never `localStorage` tokens), AEAD for sealed transport, lockout, and an audit record. Do not inherit a weaker existing default silently; flag it.

### Commands, admin and console

- Implement every operator action as a typed cmdsys verb first; the console and the admin HTTP surface share it, so routing, RBAC and audit stay on one path. No ad-hoc admin mutation routes.
- **Required command arguments are positional** in field order; only fields tagged `cmd:"optional"` become `--name=value` flags (`pkg/cmdsys/schema.go:93`). Show the positional form in docs and specs.
- **Console list results render as tables:** a flat row type in a slice tagged `cmd:"table"` (`pkg/engine/console_render.go:56`). Never return nested structs for the console to dump.
- **Never use `window.alert`, `window.confirm` or `window.prompt` in `web-admin`;** use the existing dialog and modal components. Stores using Svelte runes outside components use the `.svelte.ts` suffix.

### Protocol and generated files

- **Never `reserve` or skip protobuf field numbers.** When a `proto/meshpb` message changes, renumber its fields from 1.
- **Prefer the proto change.** When a design is cleaner with a `meshpb` change, make it; never tunnel data through an existing field to avoid regeneration or a lockstep cluster redeploy.
- **Never hand-edit generated output** (see §9). If a running process blocks regeneration, stop it or ask the owner to, then regenerate cleanly.

### Tooling and process

- **Use `bun`, never `npm`,** for every JavaScript and TypeScript tree. Run `bun install --frozen-lockfile` when dependencies are absent.
- **Never run `go build ./...`;** it writes binaries into package directories. `go vet ./...` is the DB-free compile check.
- **Benchmarks run one at a time** in the foreground under `timeout`, `nice` and `taskset` (for example `timeout 900 nice -n 19 taskset -c 0-7 go test -run '^$' -bench '<pattern>' -benchmem -count=3 ./pkg/x`, the plan's G-bench form), never in parallel with other benchmarks or test suites. Treat ns/op on this WSL2 box as noisy (about ±30%); allocations are the precise signal.
- **Leave no background processes.** Do not start `just run`, `just dev`, `just distributed`, servers, tmux sessions or watchers on the owner's behalf; if one is genuinely needed, kill it before finishing. Delete any binary you built outside `bin/`.
- **No git worktrees for sequential work.** Work in the main checkout (on `main` unless the owner names a branch); worktrees are only for parallel agents on independent tasks.
- Preserve unrelated worktree changes. No repository-wide reformatting or regeneration as incidental cleanup.
- Commits use Conventional Commit subjects (`fix(universe): ...`). The body explains why; when a measurement motivated the change, put the number in the body.

## 5. Architectural boundaries

- `pkg/` never imports an example. Each example's game code sits under its own `internal/`, so the import is a compile error.
- Generic components live in `pkg/component`; a game's components live in its own `internal/component` (imported as `gamecomp`; framework components come through the facade, e.g. `mmokit.Position`).
- Production files under `examples/space/internal/game/` must not import Ark directly, except the glue allowlist `entity_kinds.go` and `var_tail_bindings.go` (`scripts/no_ark_in_game.sh:36-37`). Tests are exempt. Do not grow the allowlist. Run `just lint-no-ark` after game-layer changes; it takes no arguments, and the script exits 2 when its directory does not exist, so a renamed game layer fails loudly.
- System registration order is semantic. Preserve `examples/space/internal/game/factory.go:86-115`: Ability before Projectile, Lifetime before AoE, Spatial before Collision, Network last.

## 6. ECS and concurrency invariants

- Custom systems embed the non-generic `mmokit.SystemBase` and register with `process.AddSystem(mmokit.NewSystem(&MySystem{}))` (`add_system.go:24`). The pointer supplies type information only; the framework builds a fresh zero value per cell, so initialize in `Init`. Use a `SystemDef` factory when the system needs constructor arguments. A post-simulation observer that must run after every system and before the tick's removal flush (space's `DeathObserverSystem`) registers with `process.AddLifecycleSystem` instead; there are no per-tick callbacks.
- Per-cell state: `mmokit.AddState[T](process, factory)` and `mmokit.State[T](stage)` (`state.go:13,22`), normally fetched once in `Init`. The space example's `GameWorld` does not embed `Stage`.
- Player creation: `process.OnPlayerJoin(...)` and `stage.SpawnPlayer(...)`. `SpawnPlayer` injects `Position` and `PlayerConn`; do not pass either. Space player-state constants start at `mmokit.StateBuiltinEnd` and their order must match the per-cell `RegisterState` order (`examples/space/internal/game/game.go:28,59`). Register join and reconnect behavior with `OnPlayerJoin`/`OnPlayerLeave`; never call `Players.OnState(mmokit.StateActive, ...)` from a game. `OnState` replaces the entry (`pkg/engine/player_manager.go:98`), and the framework's own `StateActive` callbacks (`pkg/universe/coordinator.go:2953`) fire the join hooks.
- `mmokit.Query[Bundle]` fields are discovered and built automatically. Configure a non-default filter with `q.With(...)` in `Init`, then `for e, b := range q.Iter`. Optional fields use `ecs:"optional"`. Queries exclude Ghost and Replica by default; `IncludeAll()` clears that, `Without[T]()` adds exclusions. Code outside a system uses `mmokit.NewQuery[Bundle](stage, opts...)`, which has the same defaults; `Query` is the only iteration API. Use `IncludeAll()` only for a read whose effects go through a cross-cell path (`Entity.Send`), never to mutate or despawn non-owned entities. Bundle pointers are reused: never retain one past the loop body.
- Mutating component fields through query pointers is fine. Structural changes (spawn, despawn, add or remove a component) are illegal while a query holds the world lock; queue them through `s.Commands()` or `stage.Commands()` (`Despawn`, `Defer`, `mmokit.AddComponent`, `mmokit.RemoveComponent`). The engine flushes after each system, so system N's changes are visible to system N+1 in the same tick. Unit tests use `stage.TickOne(system, dt)` (`pkg/universe/stage.go:477`) for that contract.
- `mmokit.Set` adds the component when it is absent (`components.go:61`), which is a structural change: never call it inside a query loop on an entity that may lack the component; queue `mmokit.AddComponent` instead. Prime component types looked up dynamically with `mmokit.Prime[T](s.Stage())` in `Init` (`components.go:50`), as `examples/space/internal/game/system_ability.go:47` does.
- ECS state belongs to the owning cell-loop goroutine. Route admin, service and other off-loop work through `RunOnLoop` (`pkg/engine/run_on_loop.go:181`) or cmdsys loop routing; use synchronized process accessors (`Process.LocalCells`, `Process.CellByID`), never internal cell maps: only `pkg/universe/cell_registry.go` touches a process's cell maps and only `pkg/universe/control_plane.go` touches `cellToHostMap` and the published topology (`TestNoDirectCellsReaders`, `internal/archtest`).
- `Stage.Spawn` (`pkg/universe/spawn.go:46`) is the entity constructor: components by value (pointers panic), exactly one `Position`, no duplicate types; it owns `NetworkID` and `CellCoord` and adds a zero `Velocity` when absent. Kinded spawns supply every required component of the `RegisterKind` bundle.
- Kind component sets are uniform across cells: a `mmokit:"optional"` component an entity lacks is added as a zero value on its first transfer. Flag state with a zero value, never with absence. `mmokit:"local"` fields are not transferred, so any spawn-time config copied into them must be re-applied on transfer receive.
- Split-created stages receive transferred state. Bootstrap hooks honor `Stage.FromSplit()` (`pkg/universe/stage.go:510`) and never duplicate initial entities.
- Do not name a field `Cell` on a type that embeds a stage or world base; it shadows `Cell()`.

## 7. Wire and distributed invariants

- Client channel `0x00` carries typed events and input; channel `0x01` carries typed operations. Both use the reflection codec. No client-facing protobuf.
- Typed messages: `mmokit.HandleClient` and `mmokit.HandleAll` take the `*Process`; `mmokit.RegisterEvent` and `mmokit.RegisterOp` take a `WireSource` (a `*Process`, or a `*Stage` from a system's `Init`). Registries are per process: `Process.Wire()` and `Stage.Wire()`. Use `HandleAllInternal` for server-only messages. Client input registered with `HandleClient` is dispatched by the engine before systems run each tick (`Engine.SetClientInputTick`, `pkg/engine/engine.go:137`); do not write an input system. The framework guarantees only connection ownership and a successful decode; the handler validates field values, player state and rate (`handle_client.go:18-23`). Never add ad-hoc wire frames beside the typed registries.
- Wire type IDs are `fnv32a(reflect.Type.String())`, qualified by package *name*: renaming a registered type or its package breaks the wire; moving the package between directories does not. Exception: `pkg/service.EventTypeName` (`pkg/service/event_codec.go:16`) keys the internal service bus by import path. Enum values and replicated field layouts are protocol contracts too: reordering an enum or a `net:`-tagged field is a wire break.
- Protocol registration is role-independent: every process registers the same client-visible surface whatever its `--mode`, including wire types registered from a `SystemDef`'s `Configure`. The coordinator refuses a host or gateway whose schema fingerprint disagrees (`pkg/universe/mesh_control_server.go:236`), and the gateway refuses a client with HTTP 409 before the upgrade (`pkg/universe/schema_gate.go:91`). Never drive engine bindings from runtime state; the schema dump must match the bytes the server sends.
- Never put a `net:` tag on a core component field (`Position`, `Velocity`, `Rotation`, `Collider`, `CellCoord`). `RegisterKind` rejects them through `IsFrameworkCore` (`kindreg.go:227`). There are two membership maps (`pkg/universe/component_registry.go:73,85`): `skipOnTransfer` (all five; `TransferFrame` carries the whole collider) and `skipOnBorder` (four; the border header carries only the collider radius, so `Collider` rides the border component tail).
- The coordinator is the control plane only; per-tick, per-action and service payloads travel directly between gateways, hosts and services over MeshData.
- Clients stay topology-agnostic and do not predict authority. Preserve absolute world coordinates, cluster-clock timestamps, commit-tick authority handoff and the destination's fresh-snapshot reset. A handoff farewell never includes the viewer's own entity: the source's last frame leaves the viewer's own netID out of `Exited` (`pkg/system/replication.go:1573`).
- Everything a step produces is stamped with the slot the step started in: producer stamps (`producedAtMs`, border headers, `Stage.ClusterTimeMs`) come from `Engine.StepTimeMs` and commit-tick comparisons from `Engine.StepSlot`, never from a cluster-clock reading taken mid-step. An overrunning step is followed by one in the next free slot; skipped slots are never simulated or caught up ([ADR-0003](docs/adr/0003-rational-cluster-clock.md) rule 6).
- One Live or Replica slot per netID per cell; authority moves only through the sanctioned demote and promote paths. Split, merge and migrate go through commit plans; never update ownership maps as a shortcut.
- `CommitContext.DonorIDs` lists only the donor cells this process hosts (`pkg/universe/commit_builders_merge.go:150`) and is empty on a pure coordinator. Work that must reach every donor iterates `req.commands[].SrcCellID`, as the merge session remap does (`pkg/universe/commit_builders_merge.go:222`).
- Cell IDs are `cell_X_Y` / `cell_dN_X_Y` on the wire and `X_Y` / `dN_X_Y` for display. Parse at boundaries with `ParseCellID` (`pkg/universe/cell_id.go:156`).
- A cell's `(MeshID, CellID)` is one immutable record, replaced whole on rename: construct with `universe.NewCell` (`pkg/universe/cell.go:176`) and read both halves with one `Cell.Identity()` call (`pkg/universe/cell.go:84`), never `MeshID()` then `CellID()`.
- Neighbour state is keyed by cell, never by direction: after a split several sub-cells share one direction. `Cell.Neighbors` and the border dispatcher's viewers (`pkg/universe/mesh_bridge.go:209`) key by cell ID; the topology snapshot keeps a slice of cells per direction (`topo.Snapshot.NeighborsIn`).
- Topology reads take no lock: cell ownership, the cell at a point and neighbour lists come from the published snapshot (`ControlPlane.OwnerOf`, `ControlPlane.AllOwnedCells`, `internal/topo`), safe and allocation-free on a cell loop. Every topology write changes `cellToHostMap` or `HostRegistry` ownership and republishes under `Control.mu`, the one writer lock (`pkg/universe/control_plane.go:173`); `HostRegistry`'s `mu` nests inside it. Writers in `pkg/universe` acquire `Process.mu` before `Control.mu` (`pkg/universe/doc.go:30`). The cell-transfer orchestrator's `mu` is a leaf lock, never taken while holding `Process.mu` (`pkg/universe/cell_transfer.go:213`).

## 8. Admin, persistence and security

- `pkg/persist` owns the engine persistence interfaces; `ext/postgres` implements them and owns the engine schema migrations (identity and admin operators), `ext/auth` and `ext/chat` own theirs, and an example's own `internal/persist` owns its game tables (`space.*`). Keep migration ownership and order stable. The core never imports `ext/`: it reaches the store through `Config.DBStore` and `Config.OpenStore`, player sessions through `Config.AuthResolver`, and the dashboard through `Config.Admin.ServerFactory`.
- Space world mutations go through `internal/world/jsonrepo` and the `world.*` verbs so disk and live cells stay in sync; the dashboard hides the World Editor when those verbs are absent.
- Never weaken secure cookies, WebSocket origin checks, CORS allowlists, the cross-origin (CSRF) check on state-changing requests or TLS defaults. `--dev-insecure-cookie`, `--dev-anonymous-auth` and self-signed TLS are local-development only. No credential is ever seeded: an empty admin operator table gets one operator with a random one-time password (stderr or `--admin-bootstrap-file`) whose sessions can only change it. Never put development credentials in production configuration. Known limitations live in [`SECURITY.md`](SECURITY.md).

## 9. Generated files

| Source | Recipe | Output |
| --- | --- | --- |
| `proto/meshpb/*.proto` | `just proto` (Buf remote plugins may need network) | `gen/go/meshpb/` |
| An example's registered protocol | `just client-sdk examples/<name>` | `examples/<name>/web/sdk/` |
| `web-admin/` | `just admin-build` | `ext/admin/static/dist/` |
| C# wire golden source | `just csharp-golden` | tracked golden JSON |
| `ShipDynamicsSystem`/`PhysicsSystem` behavior (space) | `cd examples/space && just shipdyn-golden` | ship-dynamics parity fixture replayed by `examples/space/web/src/__tests__/prediction-golden.test.ts` (checked by `drift-go`) |
| Fuzz seed builders in `pkg/universe/fuzz_test.go`, `pkg/net/udpproto/fuzz_test.go`, `pkg/net/udpcrypto/fuzz_test.go` | `just fuzz-corpus` | per-package `testdata/fuzz/` seed corpora (asserted by `TestFuzzSeedCorpus`; `internal/archtest` requires a builder and a corpus for every fuzz target) |
| Protocol schema goldens | `just schema-golden` | `testdata/schema/{simple,cube3d,4node,space}.json` |

Commit a generated diff only when its source changed.

## 10. Build and run

- `justfile` is the task runner; there is no Makefile. Builds are per example: the root `just build` only builds the admin SPA; `cd examples/<name> && just build` (or `just build-go` for the binary alone) builds an example. There is no root `build-go`. Neither regenerates protobuf.
- To produce a binary outside a recipe use `go build -o bin/<name> <package>`; never write binaries into package directories.
- PostgreSQL: `just db-up` (Docker). The 4node-basic and space builds and schema dumps open the database before `--dump-schema` exits; simple and cube3d are DB-free. `just db-reset` destroys the volume; never run it without explicit intent.
- Long-running recipes are the owner's to run: at the root `just admin-dev`, `just csharp-smoke`, `just csharp-cli` and the prometheus recipes; in example justfiles `just run` (all four), `just dev` (cube3d, 4node-basic, space), `just distributed` (4node-basic, space), `just echo-dev` (4node-basic), `just web-serve` (4node-basic, space) and `just botclient` (space). Local ports: gateway 8080, control 9100, admin 9101 (the coordinator's; other roles bind it only when `--admin-listen` is named), Vite 5173, static web 5174; UDP is off by default (`pkg/universe/bootstrap.go:92-94`) and 9000 is the conventional `--udp-listen=:9000` the example recipes pass.
- CI (`.github/workflows/ci.yml`, every push and pull request) runs jobs `go` (vet, tree-wide gofmt, ark gate, `go test ./... -count=1 -timeout 900s` with packages in parallel under a wall-time budget, every example's build; `just check` runs the same minus the builds and the budget), `race` (a `-race` subset), `frontend`, `csharp`, `schema` (PostgreSQL service: `just schema-check`, `just test-pg`), `drift-go` and `proto` (`buf lint`, then `just proto` must leave `gen/go/` unchanged; `buf breaking` is informational, because the renumber-from-1 rule makes every message change "breaking"). `.github/workflows/nightly.yml` runs the full `-race` suite, an advisory `quarantined` job (the tests that skip unless `MMOKIT_RUN_QUARANTINED=1`), a blocking `fuzz` job (`just fuzz 5m`; a crasher fails the run and is uploaded as the `fuzz-crashers` artifact) and an advisory `bench` job (the MOD-0.1/0.2 benchmarks at `-count=6`, compared by `benchstat` with the previous night's result; never blocking). Keep recipe names and workflow steps in step.

## 11. Validation

Run the smallest relevant check first, then broaden. The tree is gofmt-clean and CI gates it tree-wide: run `gofmt -l $(git ls-files '*.go')` before committing.

| Changed area | Minimum checks |
| --- | --- |
| Go package | `go test ./path -run TestName`, then `go vet ./...` |
| Broad Go or runtime behavior | `just check`: `go vet ./...`, tree-wide gofmt, `just lint-no-ark` and `go test ./... -count=1 -timeout 900s` (needs localhost TCP and UDP listeners). A known timing flake is quarantined: it skips unless `MMOKIT_RUN_QUARANTINED=1`, its skip message names the plan unit that owns the cause, and nightly's `quarantined` job runs it. Never quarantine a real failure |
| Concurrency in universe, engine, system or 4node | the CI `race` subset: `go test -race ./pkg/universe/ ./pkg/engine/ ./pkg/system/ ./examples/4node-basic/ -count=1 -timeout 25m` |
| Space game layer | Go checks plus `just lint-no-ark` |
| `web-admin` | `just admin-typecheck`, `just admin-test`, and `just admin-build` when the embedded bundle must change |
| An example web client | `cd examples/<name>/web && bun run typecheck && bun test && bun run build`; `just web-test` for all |
| Shared TypeScript codec or interpolation | `just ts-core-test` |
| Protobuf | `just proto`, inspect the generated diff, then affected Go checks |
| Entity, event, input or op schema | `just schema-check` first (byte-diffs all four examples' `--dump-schema` against `testdata/schema/`; needs `just db-up`). If intended: `just schema-golden`, regenerate each affected SDK, inspect, run the frontend checks |
| Persistence, migrations, DB services | `just db-up && just test-pg` (root for engine and services, the example's own for game persistence); the `pgtest` packages are invisible to plain `go test`; they run serially (`-p 1`) and TRUNCATE shared tables, so never point `POSTGRES_URL` at a database whose contents matter |
| C# core or generator | `just csharp-test`; generator changes add `just csharp-compile-test`; changes to the generated client, `UdpTransport.Connect` or `MmokitAuth` add `just csharp-smoke-build` and `just csharp-cli-build`. Compile gates cannot catch a wrong request (the generated `ConnectAsync` once omitted the schema fingerprint with every gate green): after changing the handshake or request shape, ask the owner to run `just csharp-smoke` or `just csharp-cli` against a live server. When wire bytes change on purpose, run `just csharp-golden` |
| Markdown | `markdownlint-cli2 <changed files>`, `go test ./internal/doclint -count=1`, and check every command |

Report every check you did not run and the missing prerequisite (PostgreSQL, Docker, Bun, .NET, Buf, network). Never claim a full suite passed on the strength of a targeted test.

## 12. Documentation map and rules

| Document | Owns |
| --- | --- |
| `AGENTS.md` | Rules for working in the repository |
| [`CLAUDE.md`](CLAUDE.md) | Claude Code specifics only |
| [`CONTRIBUTING.md`](CONTRIBUTING.md) | Human contributor workflow and governance |
| [`README.md`](README.md) | Project pitch and quickstart |
| [`docs/README.md`](docs/README.md) | Index of all documentation |
| [`docs/architecture.md`](docs/architecture.md) | Current state only |
| [`docs/mmokit-guide.md`](docs/mmokit-guide.md) | The current game-facing API |
| [`docs/roadmap.md`](docs/roadmap.md) | Vision, non-goals (numbered 1-5, cited by code and issue templates), program summary, open-items register, declined work |
| [`docs/programs/`](docs/programs/README.md) | Each program's endstate, plan (unit status), evidence and notes |
| [`docs/adr/`](docs/adr/README.md) | Decisions in force and their revisit triggers |
| [`docs/archive/`](docs/archive/README.md) | Immutable history |

- Every fact has exactly one owning document; everything else links to it. A change that alters behavior updates the owning document in the same commit.
- Never state direction in `architecture.md`. Status lives only in a program `plan.md` (units) or `roadmap.md` (phases and open items), never in an ADR, a README or a notes file.
- Cite source as `path:line` after checking the line with `rg` or `sed`; line numbers drift. Cite archived documents by full path plus section or item ID (for example `docs/archive/roadmap-2026-08.md` §6.7, CE-002).
- Do not edit archived documents except to fix a link broken by a later move ([ADR-0002](docs/adr/0002-documentation-model.md)); never fix stale facts in them. Archive new files with `git mv`, never a copy, and add a row to `docs/archive/README.md`.
- Markdown follows `.markdownlint.jsonc`. No emojis.
- `TestDoclint` (`internal/doclint`, part of `go test ./...`) fails on a dead relative link or heading fragment in a live document, a `path:line` citation past the end of its file, a dotted Go identifier in `AGENTS.md` or `docs/*.md` that is not in source, and a code, justfile or workflow comment citing a missing `docs/` path or section or an unknown MOD, CE, WS or OSS ID. A dated `evidence*.md` snapshot starts with the line `<!-- doclint: dated-snapshot -->`, which exempts its citations but not its links; no other file may carry it.
- [ADR-0002](docs/adr/0002-documentation-model.md) records this model and where plugin-generated specs and plans go.
