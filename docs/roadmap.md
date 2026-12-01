# mmokit roadmap

**Owns:** vision, non-goals, design principles, the program-level summary, the open-items register, and what is deliberately not being done ([ADR-0002](adr/0002-documentation-model.md)).
**Last verified against source:** 2026-10-30, HEAD `f9e5ebf4`. Every `path:line` was checked that day; line numbers drift, so re-check with `rg` before relying on one.
**Companions:** [`architecture.md`](architecture.md) is what is. [`programs/`](programs/README.md) is how we get there. [`adr/`](adr/README.md) is why. [`archive/`](archive/README.md) is history, including the completed work of the previous roadmap ([`archive/roadmap-2026-08.md`](archive/roadmap-2026-08.md), §1-§9).

## 1. What mmokit is, and who it is for

mmokit is a reusable, server-authoritative, horizontally partitioned multiplayer game framework written in Go. It provides authority, dynamic cell partitioning, entity handoff between cells and hosts, interest-managed delta replication and generated client SDKs as infrastructure, so that a game does not have to build any of it.

It is for developers building persistent multiplayer worlds who want those concerns solved beneath them rather than re-implemented as game features. The project is pre-1.0 with one maintainer and no deployments; [`CONTRIBUTING.md`](../CONTRIBUTING.md) owns how outside work is accepted.

The repository ships four examples:

- [`examples/simple`](../examples/simple/README.md): the smallest runnable game.
- [`examples/cube3d`](../examples/cube3d/README.md): the 3D profile, headless and in a browser.
- [`examples/4node-basic`](../examples/4node-basic/README.md): distributed roles, services and a generated SDK.
- [`examples/space`](../examples/space/README.md): the reference game and the framework's regression bed.

[`mmokit-guide.md`](mmokit-guide.md) shows what building on mmokit feels like today. This section owns the scope statement; other documents link here instead of restating it.

## 2. Vision

### 2.1 Any game type, not one space game

mmokit should host any genre. The claim is **currently untested**: three of the four examples are top-down 2D, and `examples/cube3d` is a dimension proof with no gameplay, persistence or real auth, not a second genre. The only structurally different game ever built on the framework predated `SystemBase`, `Stage` and the reflection codec and was never ported. Validating the claim means building a second reference game against the endstate API (WS-011, [§6](#6-open-items-register)).

### 2.2 2D and 3D both first-class

A 3D game must not feel like a 2D framework with a Z axis bolted on, and a 2D game must not pay for 3D in wire bytes, CPU or API awkwardness. The design is one 3D-native component set, with a process-scoped profile (`Config.Dimension`) that selects bindings, systems, narrow phase and validators at construction but never selects types.

The 3D profile is implemented; [`architecture.md`](architecture.md) describes both profiles as they exist. A 2D process pays no extra wire byte for it. The remaining 2D/3D work (phase 4b remainder and phase 5 parity) is tracked, with estimates, in the [§6](#6-open-items-register) register.

### 2.3 The reference game stays 2D

Making 3D first-class does not mean converting the space game. `examples/space` remains the 2D proof and `examples/cube3d` the 3D one.

### 2.4 Fast by construction, in Go

mmokit stays in Go ([ADR-0001](adr/0001-stay-in-go.md)). Dense cells and exact 60 and 120 Hz simulation are reached by data-oriented structure, an allocation-free cell loop and game code that can only reach data through fast typed handles, not by a language change. The target design is the modernization [endstate](programs/modernization/endstate.md); its numeric targets are endstate §17.

## 3. Non-goals

Permanent boundaries, recorded so they stop being re-litigated. Code cites them by number (`pkg/universe/coordinator.go:4081` non-goal 3; `internal/facadetest/typeid_path_test.go:34` non-goal 4), and [`AGENTS.md`](../AGENTS.md), [`SECURITY.md`](../SECURITY.md) and `.github/ISSUE_TEMPLATE/proposal.yml` refer to this section; keep the numbering. Reversing one needs an ADR ([`adr/README.md`](adr/README.md)).

1. **Cell partitioning stays horizontal-only.** Cells partition the ground plane and are effectively infinite vertical columns. Verticality is simulated, never partitioned. `CellID` stays `{X, Y, Depth}` (`pkg/universe/cell_id.go:32-35`) with four children and eight neighbours. Volumetric partitioning was costed at about 55 additional engineer-days and declined; revisit only with a measured load case that horizontal splitting cannot serve.
2. **Clients stay topology-agnostic** and receive absolute world coordinates. Cells are a server-internal concern; server-side positions live in the base-cell frame ([endstate §5.4](programs/modernization/endstate.md)) and are converted at the boundary.
3. **The coordinator is a control plane**, never a per-tick payload relay. Gameplay and replication traffic flow directly between gateways, hosts and services (cited at `pkg/universe/coordinator.go:4081`).
4. **No wire or API backward compatibility.** Pre-1.0 there are no deployments, so a break costs SDK regeneration, moved goldens and a lockstep redeploy, not an upgrade window; "this would break deployed clients" is not an argument here. Wire identity rules (type IDs derive from Go type names, so a rename is a protocol break) are in [`AGENTS.md`](../AGENTS.md) §7; MOD-6.5 replaces them with module-qualified IDs ([endstate §7.2](programs/modernization/endstate.md)); the non-goal holds either way.
5. **Not core's job:** client rendering, art pipeline, navmesh generation, dynamic rigid-body physics solving, and character controllers (slopes, step-up, crouch, air control). The framework provides broad phase, queries and static push-out; games bring their own solver and navigation. The structural reason rigid-body response is excluded is in [§7](#7-deliberately-not-doing-and-superseded).

## 4. Design principles

1. **Preserve the shape that works.** Phase-ordered ECS execution, explicit authority epochs, spatial interest management and delta replication are the load-bearing design. The modernization program rebuilds the data structures under them, not the model ([endstate §1](programs/modernization/endstate.md)).
2. **One authoritative pipeline per concern.** Every path that destroys an entity performs identical bookkeeping; every path that commits a baseline observes the same delivery guarantee; every ownership change goes through a commit plan. Archived CE-001 is the worked example.
3. **Every fact has exactly one owning document.** Others link ([ADR-0002](adr/0002-documentation-model.md)). `architecture.md` says what is, this file says where we are going, programs say how, ADRs say why. Never state direction in `architecture.md`.
4. **Status is derived from source, never from checkboxes.** All nine C# SDK plans once recorded zero completed tasks while all nine shipped; the world-editor plan read 0 of 106 while the feature was live. Unit status lives in one `Status` field per plan unit and is set from the commit that satisfies the unit's exit test.
5. **Retiring a tracker requires migrating its open items first.** The July 2026 retirement of an earlier roadmap silently dropped five items. The 2026-10-30 archive move migrated all 44 open items of the previous roadmap, each verified against source, into the plan's [open-items mapping](programs/modernization/plan.md#14-open-items-mapping) or the [§6](#6-open-items-register) register.
6. **Allocation is a gate, time is advice.** The cell loop allocates nothing in steady state, enforced by `AllocsPerRun` tests; ns/op on the development box varies about ±30% and stays advisory ([ADR-0001](adr/0001-stay-in-go.md) rule 3; [evidence §1.3](programs/modernization/evidence.md)).
7. **Correctness at lifecycle and delivery boundaries comes before throughput.** A faster path that loses an entity at a seam is a regression. The `pkg/universe` test corpus is the oracle every rebuilt pipeline must pass ([ADR-0001](adr/0001-stay-in-go.md), "What is kept").

## 5. Active program: modernization

Adopted 2026-10-30 ([ADR-0001](adr/0001-stay-in-go.md)). mmokit stays in Go and rebuilds its data plane, control plane and game-author API around a once-per-entity snapshot arena feeding per-viewer replication, a single-writer coordinator actor over one in-process and distributed data path, one schema generated from composed modules for Go, TypeScript and C#, and one declarative `Module` as the only registration surface. The measured case is that today's bottleneck is design, not language ([evidence](programs/modernization/evidence.md)). Start at the [program README](programs/modernization/README.md); unit status lives only in [`plan.md`](programs/modernization/plan.md). Phases 0-4 are the safe stopping point: client-compatible except one auth-op re-pin, with the main replication win landed on v2 bytes.

One line per phase, updated when a phase completes and the next phase becomes active ([plan §0.2](programs/modernization/plan.md#02-unit-loop) step 7). Unit counts and estimates are [plan §1](programs/modernization/plan.md#1-phase-overview).

| Phase | Name | Status |
| --- | --- | --- |
| 0 | [Quick wins, gates and stopgaps](programs/modernization/plan.md#3-phase-0-quick-wins-gates-and-stopgaps) | Done 2026-12-01; gate results in [evidence-2026-12-01](programs/modernization/evidence-2026-12-01.md) §2 |
| 1 | [Deletions and relocations](programs/modernization/plan.md#4-phase-1-deletions-and-relocations) | Done 2026-12-01; gate results in [evidence-2026-12-01](programs/modernization/evidence-2026-12-01.md) §3 |
| 2 | [Single data path](programs/modernization/plan.md#5-phase-2-single-data-path) | Active |
| 3 | [Durable transport and loop](programs/modernization/plan.md#6-phase-3-durable-transport-and-loop) | Not started; depends on 2 |
| 4 | [Replication core on v2 bytes](programs/modernization/plan.md#7-phase-4-replication-core-on-v2-bytes) | Not started; depends on 3 |
| 5 | [Thin Module, static schema and codegen](programs/modernization/plan.md#8-phase-5-thin-module-static-schema-and-codegen) | Not started; depends on 4 |
| 6 | [Wire v3 and client runtimes](programs/modernization/plan.md#9-phase-6-wire-v3-and-client-runtimes) | Not started; depends on 5 |
| 7 | [Transports and scale rig](programs/modernization/plan.md#10-phase-7-transports-and-scale-rig-deferrable) | Deferrable; after 9 by default (D2) |
| 8 | [Full game API and ports](programs/modernization/plan.md#11-phase-8-full-game-api-and-ports) | Not started; depends on 6 |
| 9 | [Control plane](programs/modernization/plan.md#12-phase-9-control-plane) | Not started; depends on 8 |
| 10 | [Identity](programs/modernization/plan.md#13-phase-10-identity-deferrable) | Deferrable; after 7 by default (D2) |

**Owner decisions.** Each applies its default until the owner records an answer. Defaults and answers: [plan §2](programs/modernization/plan.md#2-owner-decisions-and-gates), which owns the full text.

| ID | Decision |
| --- | --- |
| D1 | Remaining 2D/3D work (4b remainder, phase 5) |
| D2 | Deferrable Phases 7 and 10 |
| D3 | Coordinator high availability |
| D4 | Security default changes in Phase 0 |
| D5 | Command audit on by default |
| D6 | Branch protection (`race`, `schema` not required on `main`) |
| D7 | Client-visible re-pins |
| D8 | Docs reorganization |
| D9 | Rational clock representation |
| D10 | Accepted residuals outside the program |

## 6. Open-items register

Every open item outside the program, under its original ID from [`archive/roadmap-2026-08.md`](archive/roadmap-2026-08.md). Status is one of: **open** (real work, not sequenced by the program), **deferred** (deliberately unscheduled; the entry says what would schedule it), **accepted** (a known residual kept on purpose; the entry names its owner). An item that grows past one unit becomes a program first ([`programs/README.md`](programs/README.md)). When a plan unit absorbs part of a register entry, the commit that absorbs it deletes that part here and adds the item to [plan §14](programs/modernization/plan.md#14-open-items-mapping).

### 2D/3D phase 4b — Collision narrow phase remainder · open

Landed: units 4 (`4dccbcb7`), 5 (`9ef48ca1`), 6 (`4697b65a`), orientation primitives (`0cb53eca`), 8 three-axis narrow phase (`11ab0a0e`), 10 exact capsule-versus-box (`d67977a8`), 9 contact manifolds for every pair except box-box, which stays boolean because boxes are static-only (`5173ceed`), and 11 filtered 3D `Raycast` with `RaycastXY` deleted (`bfb96c3c`). Still open: (1) a static push-out games can call, since `contact()` is unexported (`pkg/spatial/dispatch.go:127`), no push-out system exists in `pkg/system`, only the `Contact` type is on the facade (`mmokit.go:482`), `QueryCollisions` (`pkg/spatial/grid.go:268`) has no production caller and space still hand-rolls `circleContact`/`obbContact` (`examples/space/internal/game/system_collision.go:135-262`); (2) trigger enter/stay/exit; (3) swept spheres; (4) migrating space projectiles to sweeps, which also fixes the double integration below; (5) the archived §7.7 query fix and playtest below; (6) acceptance: capsule characters against static boxes, non-tunnelling projectiles, a cube3d end-to-end test. About 14.5 days, band 12-18, low confidence: query fix and playtest 4.0, triggers 2.5, projectile sweeps 1.0, push-out and public contact query about 3, swept-sphere primitive about 3, close-out about 1. The 4b unit table for units 2, 3, 7 and 12 was never committed, so units are derived by scope. Sequencing is owner decision D1: by default an own track after Phase 4; if interleaved, the units enter the plan as `MOD-3D.<n>`. Either way MOD-4.6 builds the visibility grid inside `internal/repl` and leaves `pkg/spatial.HashGrid` untouched. Origin: archived §7.4, §7.5, §7.5.9.

### Archived §7.7 — Centre-only spatial query under-expansion · open

`HashGrid.QueryRadius` (`pkg/spatial/grid.go:221-256`) derives its bucket sweep and sphere test from the query radius alone and ignores each entry's own `Radius`. The space game compensates with a hand-tuned `terrainMargin` (`examples/space/internal/game/system_collision.go:47-52`). Fixing it, which capsules require, makes currently missed walls start being hit, so it ships with deliberate playtest re-tuning: the one place where "the 2D game keeps working" needs human judgement rather than a green suite. Owned by 4b; never rewritten twice (see the MOD-4.6 constraint above). Origin: archived §7.7, §7.5.8.

### 4b finding — Space projectiles travel at double their configured speed · open

`ProjectileSystem` integrates `pos += vel*dt` (`examples/space/internal/game/system_projectile.go:58-59`) and `PhysicsSystem` integrates again; both are registered (`examples/space/internal/game/factory.go:91,99`). Deleting the first integration leaves collision on last tick's position, and reordering moves it past seven unaudited systems. The fix is 4b's swept-sphere query from the previous position, which dissolves the ordering question. If D1 defers 4b past Phase 8, it moves to MOD-8.21; do not patch twice. Origin: archived §7.5.9.

### 2D/3D phase 5 — Residual parity fixtures and hardening · open

Exit: both profiles covered in one test binary at the race baseline. `Dimension3D` is tested piecemeal in `pkg/system`, `pkg/universe`, the root package and `examples/cube3d`; no cross-profile harness exists. MOD-4.1a and MOD-4.1b (model test on both profiles) and MOD-5.10 (parity harness and the 2D-client-to-3D-server refusal test) absorb most of it; what they leave is scheduled after 4b. About 11 days before that absorption. Origin: archived §7.5.

### 2D/3D deferred residuals (e, f) — Documented 3D hazards · open

(e) `Collider.Radius` is a contract, not derived: for boxes it is the bounding radius games must set (`pkg/component/core.go:126-133`), verified only in cube3d. (f) "2D Z is always zero" is empirical: the `MoveWalk` ground clamp writes `Pos.Z` regardless of profile (`pkg/system/physics.go:74-80`). Both stay documented hazards; MOD-8.12's analyzers or a debug-build assertion are the natural guard. Residuals (a) to (d) are absorbed ([plan §14](programs/modernization/plan.md#14-open-items-mapping)). Origin: archived §7.5.4, §7.5.6-§7.5.8.

### WS-001 — Prediction quality, scope and 3D (parts 1, 2, 4) · open

Ship-movement prediction with cumulative input acks and adaptive playback is shipped and pinned by Go-to-TS and Go-to-C# goldens. Open: (1) no acceptance criteria for prediction quality (divergence budget, correction-magnitude distribution, rubber-banding metric); (2) prediction covers ship movement only, and abilities, docking and supercruise channelling wait for authority (`examples/space/internal/game/system_network.go:139-151`) with no plan to extend it; (4) the 3D profile has no prediction, and `FlyInput` carries no sequence (`examples/cube3d/viewer.go:44`). These are product decisions, not migration units. The runtime and part 3 are absorbed ([plan §14](programs/modernization/plan.md#14-open-items-mapping)). Origin: archived §6.6 WS-001.

### WS-011 — Second reference game, structurally unlike space · deferred

Build, not port, a second reference game against the current API to test the multi-genre claim in [§2.1](#21-any-game-type-not-one-space-game). `examples/cube3d` does not close it. It is also the first place the 3D path would run at reference-game scale; `examples/cube3d` spawns 64 entities (archived §7.5.7). Deliberately unscheduled; best started after Phase 8 so it validates the endstate API rather than the facade being deleted. Origin: archived §6.6, §7.6.

### Archived §7.4 — `NavProvider` seam and generic path-following · deferred

Non-goal 5 keeps navmesh generation out of core; the recommended seam is a `NavProvider` interface plus a generic path-following system so games plug in their own navigation. None exists (`rg NavProvider` finds nothing). MOD-1.5 moved `pkg/pathfinding`, which had no `pkg/` importer, into the space example (`examples/space/internal/pathfinding`). Revisit with WS-011, when a second game needs navigation. Origin: archived §7.4.

### WS-005 row 9 — Opt-in engine-agnostic `WorldState` accumulator · deferred

A client-side module that accumulates replicated state for engine-agnostic consumers, deferred in the C# SDK design and never in the core client (`docs/archive/superpowers/specs/2026-06-06-csharp-sdk-unity-design.md`, scope row 9). Revisit if a second client consumer needs it after the Phase 6 runtimes. The other WS-005 rows are absorbed ([plan §14](programs/modernization/plan.md#14-open-items-mapping)), external or obsolete ([§7](#7-deliberately-not-doing-and-superseded)). Origin: archived §6.6 WS-005.

### CE-005b residual — Multi-use five-minute UDP keys · accepted

Keys are multi-use for their TTL so a lost handshake costs a retry, not an HTTPS round trip; anyone holding a key can open a session as that user until it expires, which makes the TLS posture of `POST /auth/udp-key` load-bearing. Owned by [`SECURITY.md`](../SECURITY.md) known limitation 1. Address rebinding for roaming clients is absorbed by MOD-7.1. Origin: archived §6.3 CE-005b.

### CE-006 residual — Accepted mesh trust limits · accepted

The cluster secret is shared, not per-peer, so one authenticated member can claim another's ID; every dial uses `InsecureSkipVerify`, so an active on-path attacker is answered by network isolation; `ForwardInput`, `FromCellId` and `SourceCellId` are unbound (the first legitimately names a third party, the others would need a stale-by-construction cell-to-host lookup). Owned by [`SECURITY.md`](../SECURITY.md) known limitation 2; per-peer credentials are out of scope. Audit-on-by-default and console chat moderation are absorbed ([plan §14](programs/modernization/plan.md#14-open-items-mapping)). Origin: archived §6.3 CE-006.

### CE-002 residuals — Accepted decode residuals · accepted

Mesh and transfer decode tolerate trailing bytes because those blobs are appended to (`UnmarshalTransferFrame`, `pkg/universe/transfer.go:209`); strict decoding is client-facing only. Consumed-byte counts stay internal behind `ReflectUnmarshalStrict` (`pkg/universe/reflect_marshal.go:253`). `ReflectCodec.Decode` failures are counted as `truncated`. The mesh limit profile widens `MaxTotalAllocBytes` to match the 16 MiB gRPC message cap (`pkg/universe/wire_limits.go:60`, `internal/mesh/transport.go:55`). The endstate replaces these with generated strict-length decoders; until then they stay documented decisions. The unchecked `pkg/quantize` decoders are absorbed by MOD-5.7. Origin: archived §6.3 CE-002.

### MOD-1.2 finding — HTTP logout leaves live connections open · open

`POST /auth/logout` revokes the session (`handleLogout`, `ext/auth/handlers.go:279`), but the player's live WebSocket or UDP connection stays bound and keeps playing until it disconnects. The deleted op-channel logout closed it through a bus event the gateway subscribed to. No shipped client depends on it (the space web client reloads after logout), but a revoked session should end its connections, and the gateway may run in another process from the auth service. Fix: a revocation notice the gateways act on, over the services event bus or MeshControl. No plan unit owns it. Found 2026-12-01.

### MOD-1.2 finding — Upgrade-time session checks are not rate-limited or audited · open

`Service.Resolve` (`ext/auth/service.go:121`), which checks the cookie at the WebSocket upgrade (`pkg/universe/gateway.go:314`) and UDP bind, has no per-IP limit and records no failed check. The deleted `handleValidateToken` had both, through `IPRateLimiter`. Session tokens are 256-bit random values, so guessing is not the risk; the gap is detection, and an unthrottled database lookup per upgrade. No plan unit owns it. Found 2026-12-01.

### MOD-1.4 finding — POI leash can write onto a neighbour's replica · open

`POISystem.tickActive` and `applyLeash` (`examples/space/internal/game/system_poi.go:93,151`) find roster members with `mmokit.EntityByNetID`, which resolves through `Stage.LookupNetID` and so also returns border replicas. A roster NPC that crossed into a neighbour's cell and left a replica behind can be leashed in place on the source cell: `applyLeash` sets `Leashing` and changes `NPCAI` on an entity this cell does not own (AGENTS.md §6). Fix: resolve roster members to owned (Live) entities only, the rule MOD-1.4 applied to the roster's collection. No plan unit owns it; the space ports (MOD-8.21, MOD-8.22) touch this code. Found 2026-12-01.

### MOD-2.3 finding — Rare bot loss in the 4node split/merge e2e · open

`TestE2EMeshSplitMergeWithBotTraffic` (`examples/4node-basic/mesh_e2e_test.go`) lost 2 of 60 bots after a split once, in a full-suite run on the MOD-2.3 tree (`539748c4`), and took 41 s instead of about 1.4 s. Run counts on 2026-12-01: 1 failure in about 47 runs on that tree (13 full-suite, 33 solo, 2 under `-race`), against 6 of 6 passing on its parent. MOD-2.3 moved the gRPC MeshData transport the test's cross-host handoffs ride on, but changed no behaviour found on that path; MOD-2.2's 2 ms-per-step pacing is the other suspect, since it leaves a handoff a 4 ms real-time floor under full-suite CPU load. MOD-2.4 moves handoffs onto the transport, so check this test's failure rate there before and after. No plan unit owns it. Found 2026-12-01. MOD-2.4 counts, same day: 20 of 20 passed before its change, and 20 of 20 after it under each `--inproc-transport` value. The test's processes are a coordinator and two remote hosts on gRPC, so the transport setting does not reach its path; the MOD-2.4 change that does is the receiving host now backlogging, rather than dropping, control frames for a cell whose inbox is full (`Cell.deliverFromMesh`).

### MOD-2.4 finding — One unencodable frame drops a mesh link and its queue · open

The mesh transports (`internal/mesh`, gRPC and in-memory alike) treat a frame that fails to marshal as a link failure: the link closes, up to 256 queued frames are lost, and it reconnects after 100 ms. Under `--inproc-transport=mesh` the `all` preset routes every cell-to-cell message over one self link, so a single message with invalid UTF-8 in a string field (for example a spawn transfer's username) would drop every queued inter-cell frame on the host. Fix: validate when encoding, or fail the one frame instead of the link. Candidates: MOD-2.5, or MOD-3.4's retained control queues. Found 2026-12-01.

### Absorbed by the modernization program

These items are owned by modernization plan units; [plan §14](programs/modernization/plan.md#14-open-items-mapping) maps each to its units and reasons, and unit Status there is their status: CE-007, CE-011, CE-008 residuals, CE-003 residual, CE-004 residuals, CE-005b address rebinding, CE-006 console chat moderation, CE-002 unchecked `pkg/quantize` decoders, CE-009 latent, WS-001 runtime and part 3, WS-003, WS-005 row 7 with the C# WebSocket transport and Unity WebGL, WS-006 to WS-010, WS-012 to WS-014, branch protection and race-inventory residuals, archived §6.9.3 unit 5, 2D/3D phase 5 model test and parity harness, 2D/3D deferred residuals (a, c), and the MOD-0.18 finding on `Topology.Neighbors`'s two guarding locks. An item's name leaves this paragraph in the commit that marks its last mapped unit `done` ([plan §0.2](programs/modernization/plan.md#02-unit-loop) step 7).

## 7. Deliberately not doing, and superseded

Recorded so the next reader does not resurrect dead work. Reversing a row needs an ADR. Pure history (CE-001 closed, border-frame delta compression landed, world editor delivered, audio-asset provenance closed) is in [`archive/roadmap-2026-08.md`](archive/roadmap-2026-08.md) §8.

| Item | Disposition |
| --- | --- |
| Rewrite in Rust, C# or a WASM-module host | **Declined 2026-10-30.** Go re-architecture scored 7.7 against 4.8, 4.8 and 4.2; no hot path's bottleneck is the language. Reopened only by a tripped [ADR-0001](adr/0001-stay-in-go.md) revisit trigger. |
| WASM systems Phases 1-3 (WS-004) | **Superseded by deletion** (MOD-1.1). Hot reload, polyglot authoring and sandboxing are not goals; revisit only if untrusted modding becomes one (ADR-0001 trigger 7). |
| Volumetric cell partitioning | **Declined**, non-goal 1. |
| Dynamic rigid-body response and triangle-mesh colliders | **Not shipping**, non-goal 5. Near a seam, entities exist on the neighbour as dead-reckoned, quantized, up-to-one-tick-stale replicas, so a solver on each side resolves against a different lossy neighbour set and the hosts disagree continuously. |
| Co-simulation / overlap handoff | **Deleted**, not deferred; the implementing files no longer exist. Dated notes that call it "unwired" are wrong. The successor is commit-tick handoff, made three-phase by MOD-9.7. |
| Cluster-CA mTLS for the mesh (CE-006 mechanism) | **Superseded** by shared secret plus ephemeral in-memory TLS. The residual risk is accepted in [§6](#6-open-items-register). |
| Certificate pinning for mesh TLS | **Declined.** The residual is an active on-path attacker on an untrusted network, answered by network isolation. |
| AES-GCM for UDP AEAD | **Superseded** by ChaCha20-Poly1305 (`f33cf71e`). Do not re-reverse: `netstandard2.1` declares `AesGcm`, but Mono, which Unity ships, stubs it to throw. |
| Auth over the op channel (C# client) | **Superseded** by HTTPS-then-UDP; MOD-1.2 deleted the remaining op-channel auth (`fc9ce191`). |
| Client prediction removal | **Reversed** by WS-001, which shipped. |
| Codec collapse (fixed-offset codecs rebuilt on the reflect walker) | **Struck.** `structSize`/`valueSize` are value-driven while the delta path needs a type-level offset table. The endstate generates fixed layouts plus a variable page instead (archived §7.5.1). |
| 4b unit 1: replication chain to `*spatial.Entry` | **Dropped on measurement**: by-value and by-pointer were within noise at 40 and 56 bytes (archived §7.5.9). |
| `Bind()`-style RPC ergonomics layer (WS-005 row 8) | **Obsolete**: ops are generated from `Module` definitions (Phase 5). |
| Unity demo and load-test project (WS-005 row 6) | **External**, built in Unity against the SDK; not tracked here. |
| Coordinator high availability | **Not planned** (D3). Reopened by [endstate §18](programs/modernization/endstate.md) trigger 1. |
| Converting `examples/space` to 3D | **Not doing**; see [§2.3](#23-the-reference-game-stays-2d). |
| Conditional SDK core files (dropping 3D helpers from 2D SDKs) | **Not doing.** Core files are copied verbatim so an SDK's contents never depend on its schema; the cost is bundle bytes, not wire bytes (archived §7.5.7). |

## 8. Document map

The index of all documentation, with what each document owns, is [`docs/README.md`](README.md); [ADR-0002](adr/0002-documentation-model.md) defines the ownership model.

**Maintenance rule:** when a fact appears in two documents, delete one and link. When a tracker is retired, migrate its open items first (principle 5).
