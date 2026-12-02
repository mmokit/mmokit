# Modernization plan

The executable plan for the [modernization program](README.md): an agent operating procedure, then every phase broken into units with stable IDs (`MOD-<phase>.<n>`). **Unit status lives here and nowhere else** ([ADR-0002](../../adr/0002-documentation-model.md)). The target design is [`endstate.md`](endstate.md); the measurements behind it are [`evidence.md`](evidence.md); the language decision is [ADR-0001](../../adr/0001-stay-in-go.md). Phase-level status is one line per phase in [`docs/roadmap.md`](../../roadmap.md) §5; open items outside the program are in its §6 register.

Written 2026-10-30 against HEAD `f9e5ebf4` plus the uncommitted documentation reorganization. Every `path:line` below was checked that day; line numbers drift, and §0.2 step 2 requires re-checking before use. Archived references (`docs/archive/roadmap-2026-08.md` §x) are history, cited only for traps and item origins.

## 0. Agent operating procedure

### 0.1 Read order

1. [`AGENTS.md`](../../../AGENTS.md) in full. Its rules override anything here that contradicts them; report the contradiction.
2. This section (§0) and §2 (owner decisions with their defaults).
3. The active phase's section: goal, exit criteria, traps, and the unit you will work.
4. The [`endstate.md`](endstate.md) sections the unit cites, and the [`evidence.md`](evidence.md) sections they rest on.
5. The source files in the unit's Scope, at the cited lines.
6. [`docs/architecture.md`](../../architecture.md) for current behavior the unit touches.

Do not read `docs/archive/` except to follow a trap reference.

### 0.2 Unit loop

1. **Select.** The active phase is the first phase in the order 0, 1, 2, 3, 4, 5, 6, 8, 9, 7, 10 (the D2 default; re-order only on a recorded D2 answer) that has a unit not `done`. Never start a unit outside the active phase; if no unit in it is startable, stop and report. Pick the first unit in document order whose Status is `open` and whose Depends-on units are all `done`. `Depends on: Phase N` means every unit of Phase N is `done` and Phase N's Verification gate has been run and passed on `main` (§0.6); the unit that completes a phase runs that gate. Set its Status to `in progress`.
   - **1a. Stale and blocked units.** An `in progress` unit with no uncommitted diff in the working tree and no commit naming it in `git log -20` is stale; reset it to `open` and say so in your report. When you stop under §0.4, set the unit's Status to `blocked <§0.4 item number: one-line reason>` and leave the diff uncommitted; only the owner clears `blocked`.
2. **Re-verify.** Check every `path:line` and every factual claim in the unit against current source with `rg` or `sed -n`. When a citation moved, fix it in this file. When a claim is false (the bug is already fixed, the symbol is gone, the count changed), correct the unit before writing code; when that changes the unit's purpose, stop and ask.
3. **Exit test first.** Where the unit names an exit test, write it first and watch it fail against the current tree for the stated reason. A test that passes before the change is vacuous: tighten it (archived §7.5.8: verify each assertion by reverting the term under test). Never use `git checkout` to undo a probe; edit the file back. Exception: units marked `baseline` (new benchmarks) or `oracle` (characterization tests of existing behavior) on their Estimate line cannot fail first. For these, prove non-vacuity by mutation: temporarily break the term under test (for example, drop the retransmit in the legacy pipeline), watch the test fail, then edit it back.
4. **Implement.** When your harness supports subagents, delegate Go implementation to one on the most capable model available ([`CLAUDE.md`](../../../CLAUDE.md)) and give it the unit ID, the unit text, and the `AGENTS.md` sections the Scope touches; otherwise implement directly. Either way, review the diff against the unit and `AGENTS.md`.
5. **Gate.** Run the unit's Gate commands, then the standard gates in §0.3. Report every gate you could not run and why (PostgreSQL, Docker, Bun, .NET, Buf, network). Never claim a suite passed on the strength of a targeted test.
6. **Commit**, only when the owner's goal prompt for the session authorizes commits. Conventional Commit subject per [`AGENTS.md`](../../../AGENTS.md) §4 (`<type>(<package>): <imperative summary>`), with the trailer line `Unit: MOD-x.y` in the body; body says why, with the measurement when one motivated the change; end with the `Co-Authored-By` line the session provides. Commit to `main` (the owner is the sole maintainer). The [README](README.md) paste-able goal is a standing commit authorization for the local `main`; it never authorizes push. Without commit authorization: stop after the unit with the diff in the working tree and a short summary, and do not start the next unit.
7. **Record.** Set the unit's Status to `done <sha>` with the work commit's short SHA, in a follow-up commit `docs(plan): record MOD-x.y done` made immediately after the work commit, before selecting the next unit. Then, in the same commit as the work where possible:
   - update [`docs/architecture.md`](../../architecture.md) when current behavior changed (it never states direction);
   - write an ADR (from [`0000-template.md`](../../adr/0000-template.md)) when the unit made a decision that constrains later work, and add it to the [ADR index](../../adr/README.md);
   - update [`endstate.md`](endstate.md) when the unit proved part of it wrong (never leave the two disagreeing);
   - update `AGENTS.md` when a rule or a command changed;
   - add a `CHANGELOG.md` entry under Unreleased for any change a game author, operator or client sees;
   - when the unit completes its phase, update the phase's one line in [`docs/roadmap.md`](../../roadmap.md) §5 and set the next phase's line (in the §0.2 step 1 order) to Active;
   - independently, after setting any unit `done`, look it up in §14: for every item (or lettered part) whose mapped units are now **all** `done`, delete that item's name from the roadmap §6 "Absorbed by the modernization program" paragraph in the same commit. Its §14 row stays as the record until the program is archived. An item with any mapped unit not `done` stays listed.
8. A unit that adds a seam is not done until something consumes it (archived §6.9.3: the UDP key UserID had no reader). Status comes from source and tests, never from a checkbox (archived §4 principle 4).

### 0.3 Gate bundles

Units cite these by name. Every unit runs **G-vet** and **G-test**; the rest as listed.

| Bundle | Exact commands |
| --- | --- |
| G-vet | `go vet ./...` and `gofmt -l $(git ls-files '*.go')` (must print nothing) |
| G-test | From MOD-0.34: `go test ./... -count=1 -timeout 900s` (the CI form, [`AGENTS.md`](../../../AGENTS.md) §11), packages in parallel. Known timing flakes skip unless `MMOKIT_RUN_QUARANTINED=1` |
| G-race | `go test -race ./pkg/universe/ ./pkg/engine/ ./pkg/system/ ./examples/4node-basic/ -count=1 -timeout 25m`. Required for every unit marked concurrency |
| G-ark | `just lint-no-ark` |
| G-schema | `just db-up`, then `just schema-check`. Byte-identical unless the unit names an intentional re-pin; then `just schema-golden`, `just client-sdk examples/<name>` for each affected example, and G-ts. From MOD-5.4 on it is `go run ./cmd/mmokit gen -check` with no database; MOD-5.4 updates this row |
| G-pg | `just db-up`, then `just test-pg` (and the example's own `just test-pg` for game persistence) |
| G-admin | `just admin-typecheck` and `just admin-test`; add `just admin-build` when the embedded bundle must change |
| G-ts | `just ts-core-test` and `just web-test` |
| G-cs | `just csharp-test`, `just csharp-compile-test`, `just csharp-smoke-build`, `just csharp-cli-build` |
| G-proto | `just proto` (Buf remote plugins need network), inspect the `gen/go/meshpb/` diff |
| G-bench | `timeout 900 nice -n 19 taskset -c 0-7 go test -run '^$' -bench '<pattern>' -benchmem -count=3 <package>`, one invocation at a time (the same form as [`AGENTS.md`](../../../AGENTS.md) §4) |
| G-bench-scale | `timeout 900 nice -n 19 go test -run '^$' -bench '<pattern>' -benchmem -count=3 -cpu 1,20 <package>` (no `taskset`; run only when no other benchmark or suite is running). Scaling = ns/op at `-cpu 1` ÷ ns/op at `-cpu 20` |
| G-md | `markdownlint-cli2 <changed .md files>`; check every link and command in them |
| G-check | `just check` (exists from MOD-0.34; from then on it includes G-vet, G-test and G-ark) |

Every recipe named above exists in the root `justfile` (`check` since MOD-0.34). Re-check with `just --list` before relying on one.

### 0.4 Stop and ask

Stop, leave the diff uncommitted, set the unit `blocked` (§0.2 step 1a), and ask the owner when:

1. The unit reaches an owner gate in §2 that has no recorded answer and no default, or the default does not fit what you found.
2. A wire or schema change is needed that the unit does not name: anything that alters `just schema-check` output, `testdata/schema/*.json`, a client SDK, `proto/meshpb/`, or a cross-language golden.
3. The unit needs changes outside its Scope list, or its diff exceeds about 1500 changed non-generated lines, or it spans more than one session without reaching its exit test. Propose a split as `MOD-x.ya`/`MOD-x.yb`.
4. A gate still fails after three focused attempts.
5. The step is destructive: `just db-reset`, deleting a database volume, force-pushing, rewriting history, deleting untracked files you did not create.
6. The change would weaken the security posture ([`AGENTS.md`](../../../AGENTS.md) §8), even temporarily.
7. The change would contradict a non-goal in [`docs/roadmap.md`](../../roadmap.md) §3.
8. The change adds an external dependency that [`endstate.md`](endstate.md) does not name. Promoting a module already in `go.mod` from indirect to direct is not a new dependency.
9. The unit would write to GitHub (issues, settings, releases) and the goal prompt did not authorize it.
10. Re-verification (§0.2 step 2) shows the unit's premise is false.
11. A Gate command or exit test cannot run (missing PostgreSQL, Docker, .NET, Bun, Buf, network): report the missing prerequisite and do not record `done`.
12. Making an exit test pass would require weakening, skipping, quarantining or deleting an existing test or gate (MOD-0.34's named quarantines excepted).
13. A measurement contradicts evidence or an endstate §17 target by more than the unit's stated tolerance.
14. The unit needs a design decision that neither [`endstate.md`](endstate.md) nor an ADR records, or would change one they record (that needs an ADR).
15. The work is outside the unit's Scope list or no unit sequences it.
16. An advisory timing exceeds 1.5× its target on the median of G-bench's 3 runs: record it in the dated evidence file and stop.

### 0.5 Resource rules

- Benchmarks run sequentially, never alongside another benchmark or test suite: `timeout 900 nice -n 19 taskset -c 0-7 ...` (G-bench). ns/op on the WSL2 box varies about ±30% ([evidence §1.3](evidence.md)); allocation counts are the precise signal, so gates use `AllocsPerRun` and B/op, never ns/op.
- Leave no background process: no `just run`, `just dev`, `just distributed`, servers, watchers or tmux sessions. If a unit needs a process, run it in the foreground or kill it before finishing.
- PostgreSQL only through `just db-up`. Never `just db-reset` without the owner.
- Never `go build ./...`; use `go vet ./...` to compile, `go build -o bin/<name> <pkg>` for a binary.
- `testing.AllocsPerRun` gates skip under `-race` (`//go:build !race`): the race detector allocates.

### 0.6 Definition of done

A unit is `done` when all of these hold:

- its exit test exists, failed before the change for the stated reason (or, for a `baseline` or `oracle` unit, failed under the mutation probe of §0.2 step 3), and passes after it;
- its Gate commands and the standard gates pass, and every one of them actually ran; a unit with an unrunnable gate is not done (§0.4 item 11);
- every seam it adds has a consumer, and every symbol it supersedes is deleted (no aliases or shims, [`AGENTS.md`](../../../AGENTS.md) §4);
- the owning documents are updated (§0.2 step 7) and `markdownlint-cli2` passes on changed Markdown;
- no background process remains and no binary was written outside `bin/`;
- its Status reads `done <sha>`.

A phase is done when every unit is `done`, its exit criteria and verification gate pass on `main`, and roadmap §5 is updated.

## 1. Phase overview

**Calibration warning.** The recommendation's estimates (column "Rec.") are effort-days for a solo developer plus agents, weighted by semantic risk, and are review-bound upper limits: the 2D/3D program priced its phases 2 and 3 at 12 and 11 days and both landed on 2026-08-21 in about 27 commits. The bottleneck is verification of semantic changes, not typing. "Units" sums this plan's unit estimates; it runs higher because each unit is floored at 0.5 days and because Phase 0 and Phase 8 absorbed the two addenda (60/120 Hz, performance by default) and three extra security fixes. Read both as ceilings.

| Phase | Name | Rec. days | Units (days) | Depends on | Exit criteria |
| --- | --- | --- | --- | --- | --- |
| 0 | Quick wins, gates and stopgaps | 8–10 | 39 (35.5) | — | 19 security regression tests; CodecParallel ≥9.5× on 20 threads; no live-cell move outside commit plans; committed benchmark baseline with alloc gates; framework-only cell loop allocates 0; rational-clock ADR accepted; CI without `-p 1`; doclint green |
| 1 | Deletions and relocations | 6–8 | 9 (10) | 0 | Facade under 250 exported symbols; `examples/simple` links no pgx; `verb_death` timing test passes; WASM, op-auth, `ForEach*`, `tick*.go` gone |
| 2 | Single data path | 12–16 | 11 (18) | 1 | One topology code path in `all` and `4node`; zero direct `Cells` readers; injected clock; suite wall-time budget |
| 3 | Durable transport and loop | 10–13 | 14 (22.5) | 2 | No send can block a cell loop; exact 60/120 Hz on the rational clock; time dilation instead of catch-up; chat works across two gateways |
| 4 | Replication core on v2 bytes | 18–22 | 18 (31.5) | 3 | 100×1000 ≤15 ms serial, ≤5 ms on 8 workers (advisory; allocations are the gate), ≤0.5 allocs/pair; simulation rate decoupled from replication rate; default flipped to `repl` |
| 5 | Thin Module, static schema, codegen | 16–20 | 10 (18) | 4 | No schema dump needs PostgreSQL; reflection off the hot paths; runtime fingerprint asserted at boot |
| 6 | Wire v3 and client runtimes | 16–20 | 14 (22) | 5 | 100×1000 ≤10 ms serial, ≤3 ms on 8 workers (advisory; allocations are the gate); steady-state replication allocates 0 per tick; v2 deleted |
| 7 | Transports and scale rig (deferrable) | 14–19 | 8 (15) | 6 | Browser on WebTransport datagrams; Unity WebGL connects; one 10k-client gateway run on the rig |
| 8 | Full game API and ports | 24–30 | 27 (40) | 6 | Zero `pkg/*` imports from examples; zero `mmkvet` findings; every system has a zero-alloc test |
| 9 | Control plane | 16–22 | 16 (30) | 8 | `pkg/universe` gone; the coordinator imports no Ark, PostgreSQL or auth; deploys are control-plane orchestrated |
| 10 | Identity (deferrable) | 8–10 | 6 (9) | 9 | One identity path for players and operators |

Totals: recommendation 148–190 days (core without Phases 7 and 10: 126–161); unit sums 251.5 (core 227.5). Phases 0–4 are the recommendation's **safe stopping point**: client-compatible except the Phase 1 auth-op re-pin, with the main replication win landed on v2 bytes.

**Strangler and landing plan** for the multi-week phases:

| Phase | Old and new coexist via | Duration | Deletion unit |
| --- | --- | --- | --- |
| 2 | `--inproc-transport=mesh` or `direct`; CI runs both | Within the phase | MOD-2.7 deletes `direct` and the bridges |
| 4 | `DeployConfig.Replication` = `legacy` or `repl`; identical v2 bytes; CI matrix runs both | Through Phase 5 | MOD-6.1 deletes `legacy` (v3 exists only on `repl`) |
| 6 | Protocol version constant in the fingerprint; client decoders chosen by version; no wire compatibility (owner rule) | Within the phase | MOD-6.13 deletes the v2 encoders and decoders |
| 8 | The Phase 5 thin `Module` wraps the `Register*` calls; examples ported one at a time | Within the phase | MOD-8.24 deletes the facade `Register*` functions at zero callers |
| 9 | The coordinator actor wraps the existing control state behind a mailbox; units merge alone | Within the phase | MOD-9.5 deletes `partitionMonitor`, `assignmentEngine` and `rebalanceLoop` |

## 2. Owner decisions and gates

Each decision applies its **default** until the owner answers. Record an answer by editing the decision's Answer line (and writing an ADR when the answer constrains later work); never silently switch defaults.

**D1. Remaining 2D/3D work (phase 4b remainder and phase 5 parity).** Scope and estimates: the 2D/3D phase 4b and phase 5 entries in [roadmap §6](../../roadmap.md#6-open-items-register). Default: **an own track after Phase 4 completes**, tracked in the roadmap §6 register, not in this plan. Constraint either way: Phase 4's visibility grid lives inside `internal/repl` and leaves `pkg/spatial.HashGrid` (game queries and collision) untouched, so §7.7 is never rewritten twice (MOD-4.6 states it). If the owner says interleave, 4b may run alongside Phases 1–3 (it needs no SoA grid) and its units are added here as `MOD-3D.<n>`. Answer: none.

**D2. Phase 7 (transports and scale rig) and Phase 10 (identity).** Both are deferrable. Default: **both run after Phase 9**, in the order 7 then 10. Phase 7's cloud cost for the multi-machine rig (MOD-7.7) needs explicit owner approval before any spend. Answer: none.

**D3. Coordinator high availability.** Out of scope ([endstate §10.5, §18](endstate.md)). Default: **not planned**; restart by re-registration (MOD-9.9) is the failure model. Revisit trigger: restart recovery exceeds an agreed time budget at target scale, or a single-coordinator outage causes a player-visible failure in rig runs (endstate §18 trigger 1). Answer: none.

**D4. Security default changes.** Phase 0 changes defaults (admin cookie `Secure`, no seeded credential, admin-only diagnostics, one origin flag, AnonymousAuth refused off loopback, CSRF origin checks, audit on). Default: **apply the secure default and note it in `CHANGELOG.md`** under Unreleased, with the migration an operator needs (renamed flags, first-run credential). Never keep a weaker default behind a flag except the existing local-development escape hatches named in [`AGENTS.md`](../../../AGENTS.md) §8. Answer: none.

**D5. Command audit on by default (archived CE-006 residual).** `cmdsys:audit` is registered (`pkg/universe/commit_log_categories.go:19`) but not in `StartupCategories` (`pkg/universe/stage.go:45`), a recorded noise trade (`pkg/universe/cmdsys_audit_sink.go:20-22`). Default: **turn it on** in MOD-0.14, together with secret redaction, per D4. Answer: none.

**D6. Branch protection.** Required status checks on `main` are `go`, `frontend`, `csharp`, `drift-go` (verified with `gh api` on 2026-10-30); `race` and `schema` can fail without blocking a merge. Every gate below that cites G-race or G-schema assumes they block. This is a GitHub setting only the owner can change. Default: **agents run G-race and G-schema locally on every unit that lists them** and treat a failure as blocking; MOD-0.34 reminds the owner. Answer: none.

**D7. Intentional client-visible re-pins.** Pre-1.0 the owner allows API and wire breaks ([`docs/roadmap.md`](../../roadmap.md) §3; archived §6.1: a break costs regeneration, not an upgrade window). Default: **a unit that names its re-pin may make it** (MOD-1.2 auth ops, MOD-3.7 mesh batching, Phase 6 wire v3); any other re-pin is a stop (§0.4 item 2). Answer: none.

**D8. Docs reorganization and the Superpowers archive.** Done 2026-10-30 with owner authorization ([ADR-0002](../../adr/0002-documentation-model.md)). No decision remains; Phase 0 keeps only the doclint test (MOD-0.37) and the owner-rule migration (MOD-0.38, MOD-0.39).

**D9. Rational clock representation.** The endstate fixes integer nanoseconds and a rational `num/den` rate ([endstate §4.2](endstate.md)). Not an owner gate: MOD-0.32 records it as ADR-0003. Stop and ask only if the prototype (MOD-0.33) shows the design cannot meet the endstate's lateness target.

**D10. Accepted residuals that stay out of the program.** Default: **they stay accepted and owned where they are**: multi-use 5-minute UDP keys (SECURITY.md limitation 1), the shared cluster secret and unbound forwarded-input fields (SECURITY.md limitation 2), the documented decode residuals of archived CE-002. A unit that would change one stops and asks.

## 3. Phase 0: quick wins, gates and stopgaps

**Goal.** Close the 16 verified security holes plus three from archived WS-002/4, remove the stopgaps that make later phases unsafe (blocking inter-cell sends, unlocked topology reads, live-cell moves outside commit plans, unrecovered system panics), and install the measurement and gate machinery every later phase relies on: a committed production-scale benchmark baseline, `AllocsPerRun` gates, `mmotest.RunSystem`, per-system telemetry, runtime observability, the rational-clock decision and prototype, CI hygiene, doclint, and the owner rules moved out of private memory. Recommendation §8 Phase 0 plus addendum 1 items 1 and 3 and addendum 2 items 3–4.

**Exit criteria.** Every security fix has a regression test that failed before it. `BenchmarkCodecParallel` scales at least 9.5× on 20 threads (G-bench-scale; the owner accepted 9.55× on 2026-12-01: the lock is gone and the per-call output allocation, not the registry, holds it under 10×, which reaches 13.1× with GC off). No live cell moves outside a commit plan. The baseline benchmark is committed and its numbers recorded in a new dated evidence file. The framework-only cell loop allocates 0 per tick; every other alloc gate is at or under its recorded ratchet. ADR-0003 is accepted. CI runs without `-p 1`, fuzz blocks, proto drift is gated, doclint passes.

**Verification gate.** G-vet, G-test in its post-MOD-0.34 form, G-race, G-schema byte-identical (MOD-0.27 changes only server-internal meshpb), G-admin, G-pg, G-bench for the suite, doclint green.

**Landing notes.** Land MOD-0.1 first: it is the baseline every later number is compared with, so it must measure the tree before any optimization. Security units are independent and can land in any order after it. Each unit is its own commit.

**Traps.**

- A per-system `recover` must mark the cell unhealthy and stop it, never resume blindly; do not wrap all of `Cell.processMessage` in `recover` (half-registered players, Live plus Replica slots) (archived §6.8.4).
- No per-connection metric labels; cardinality stays bounded (archived §6.8.4). Applies to MOD-0.6, MOD-0.29, MOD-0.31.
- The race job's failure classifier (DATA RACE is a hard failure, a zero-race failure is a flake) must survive removing `-p 1` (archived §6.7 gate 1).
- `TestIngress_SustainedLoadBoundedAndRecovers` (`pkg/universe/ingress_load_test.go`) asserts bounded memory, queues and tick work; it must stay green through MOD-0.22 (archived §6.7 gate 7).
- The whole-millisecond period is a cluster-clock constraint, not rounding: `ClusterTick` and `TickTime` (`pkg/universe/cluster_clock.go:90,113`) and the `producedAtMs` stamp grid must change together (archived CE-008; `pkg/engine/tick_schedule.go:19-30`). MOD-0.33 prototypes only; MOD-3.1 lands.
- "Not started" is not "stopped" for `RunOnLoop`: a loop that has not started must keep accepting jobs (cell-transfer populate, partition rewire) (archived CE-008). Applies to MOD-0.23.
- `buf breaking` contradicts the owner's renumber-from-1 proto rule ([`AGENTS.md`](../../../AGENTS.md) §4): every message change is "breaking" by design, so it can only be informational (MOD-0.36).
- Vacuous tests: verify each assertion by reverting the term and watching it fail (archived §7.5.8).

### Phase 0 units: benchmarks and gates

#### MOD-0.1 — Production-scale replication benchmark baseline

- Status: done 42c7bf15
- Depends on: —
- Estimate: 1.5 · Risk: low · baseline
- Why: The six committed benchmarks under-measure: one viewer, static entities, a hand-written replicator ([evidence §2.1](evidence.md)). The 102 ms/tick figure came from an uncommitted harness ([evidence §1.2, §2.2](evidence.md)); every later gate needs it reproducible from the tree ([endstate §14 item 6, §17](endstate.md)).
- Scope: new `pkg/system/replication_scale_bench_test.go`; production kind built through `RegisterKind`'s `ComponentByID` path (`kindreg.go:299`); `BinaryFrameWriter.WriteFrame` (`pkg/system/frame_writer.go:66`) with AckReliable; the frame sink is a byte-retaining fake connection, not `allocationDiscardFrameWriter`; existing `pkg/system/replication_entry_bench_test.go:40` stays. MOD-4.2 later moves `BenchmarkRepl` to `internal/repl/bench` with a pipeline dimension.
- Steps:
  1. Build a 6-binding production-shaped kind: position, `QVelocity`, `QSize`, `QAngle`, a 7-field reflected component, and a `ComponentByID` initial-string component ([evidence §2.2](evidence.md)).
  2. Add `BenchmarkRepl/{50x500,100x1000}/{moving,static}`: V viewers inside one AoI with E entities; "moving" changes position, velocity and one scalar per entity per tick.
  3. Add `BenchmarkReplFloor/{reflect,typed}/100x1000` reproducing the evidence §2.2 Go-floor rows (each entity snapshotted once per tick, then a delta pass over dense per-viewer baselines with no maps and no per-pair allocations; the rows reproduce on allocations per pair, not on bytes per tick: see `evidence-2026-11-25.md` §2.2); MOD-4.8 compares against it.
  4. Report `allocs/pair` and `B/frame` with `b.ReportMetric`; keep the frame (do not discard the writer output).
  5. Run G-bench for `BenchmarkRepl` and `BenchmarkReplFloor` and write the numbers, machine and command into a new `docs/programs/modernization/evidence-<YYYY-MM-DD>.md` (evidence.md is a frozen snapshot; do not edit it).
- Exit test: `BenchmarkRepl/100x1000/moving` in `pkg/system` reports 20 allocs/pair (±1; allocation counts are deterministic) and `.../static` reports 11 allocs/pair (±1), matching [evidence §2.2](evidence.md). If the harness matches the §2.2 setup and the count still differs, stop (§0.4 item 10).
- Gate: G-bench `'BenchmarkRepl|BenchmarkReplFloor'` `./pkg/system`; G-vet; G-test; G-md.

#### MOD-0.2 — Codec, border, query and component-access microbenchmarks

- Status: done d9ac455e
- Depends on: MOD-0.1
- Estimate: 1 · Risk: low · baseline
- Why: The codec's global `RWMutex` scales 1.07–1.25× on 20 cores ([evidence §3.1](evidence.md)); `Query` iterates 3.9× slower than Ark and `Get/Has/Set` cost about 50 ns and 2 allocations per call ([evidence §4.1–§4.2](evidence.md)). None has a committed benchmark.
- Scope: `pkg/universe/reflect_codec_registry.go:31,46-50`; `pkg/universe/border_replication_perf_test.go:14,44` (`BenchmarkApplyBorderFrame_LargeFrame` reports a constant `14+18` bytes per entity at `:36`; the border header size depends on the profile, `parseBorderHeader(entry.DeltaBuf, b.Dimension())` at `pkg/universe/stage.go:1320`); `pkg/query/query.go:149-181`; `components.go:18,35,76`; envelope path `mmokit.go:1261` → `pkg/universe/typed_event_frame.go:12`.
- Steps:
  1. `BenchmarkCodecParallel` in `pkg/universe`: `RunParallel` marshal of a 6-field struct; report throughput ratio against `-cpu 1`.
  2. Fix the byte accounting at `border_replication_perf_test.go:36` to measure `len(entry.DeltaBuf)` instead of a constant, reported per profile (2D and 3D). Add `BenchmarkBorderEncode/{2d,3d}/{100,500}` next to it.
  3. `BenchmarkQueryIter` (10k entities, 2 fields: `mmokit.Query` vs Ark `Filter2`) and `BenchmarkComponentGet` (`mmokit.Get` vs cached `Map1`) in `internal/facadetest`.
  4. `BenchmarkEnvelope/{512,4096,35840}` for the per-viewer frame envelope, in a new root `envelope_bench_test.go` (`package mmokit`, so it can call the unexported `makeWorldDeltaFrame`).
  5. Append results to today's `evidence-YYYY-MM-DD.md` (create it if MOD-0.1 ran on another date).
- Exit test: the four benchmarks run; `BenchmarkCodecParallel` shows under 2× scaling under G-bench-scale (today's contention, fixed by MOD-0.19).
- Gate: G-bench-scale `BenchmarkCodecParallel` `./pkg/universe`; G-bench `'BenchmarkBorderEncode|BenchmarkApplyBorderFrame'` `./pkg/universe`; G-bench `BenchmarkEnvelope` `.`; G-bench `'BenchmarkQueryIter|BenchmarkComponent'` `./internal/facadetest`; G-vet; G-test.

#### MOD-0.3 — Host-scale and gateway fan-out benchmarks

- Status: done 883c59bf
- Depends on: MOD-0.1
- Estimate: 1 · Risk: med · baseline
- Why: The endstate's tick-staggering and per-cell pool-cap questions are measured with a 32-cell host ([endstate §18](endstate.md)); gateway fan-out is the Phase 3 and Phase 7 gate ([endstate §8](endstate.md)). Neither exists.
- Scope: new `BenchmarkHost32Cells` in `pkg/universe` (in-process host, 32 cells, bot-shaped load, records tick p50/p99 and overruns); new `BenchmarkGatewayFanout` (one gateway, N fake viewers, frames per second and allocs per frame) around the downstream fan-out path: `VirtualConnManager.SendReplication` (`pkg/universe/virtual_conn_manager.go:286-323`), the ClientFrame arm of `HostNetwork.routeInboundFrame` (`pkg/universe/host_network.go:879-972`) and the per-connection pump in `pkg/universe/gateway.go`.
- Steps:
  1. Build both on existing in-process fixtures (`pkg/universe/cluster_fixture_test.go`, `cluster_fixture_distributed_test.go`); no network listeners beyond localhost.
  2. Report per-tick p99 and overrun count with `b.ReportMetric`; cap runtime with `-benchtime`.
  3. Append results to today's `evidence-YYYY-MM-DD.md` (create it if MOD-0.1 ran on another date).
- Exit test: both benchmarks complete under G-bench within the 900 s timeout and report their metrics.
- Gate: G-bench `'BenchmarkHost32Cells|BenchmarkGatewayFanout'` `./pkg/universe` with `-benchtime=10s` (one host op is one 50 ms tick; the default 1 s gives too few ticks for a p99); G-vet; G-test.

#### MOD-0.4 — Allocation gates and the zero-alloc cell-loop gate

- Status: done b5b1428e
- Depends on: MOD-0.1, MOD-0.2, MOD-0.25
- Estimate: 1.5 · Risk: med
- Why: Allocation rate, not pause time, is what costs ticks at 60/120 Hz ([evidence §5.1, §5.8](evidence.md)); addendum 1 item 3 makes zero steady-state allocations in the cell loop a gate. Allocation counts are deterministic, so they can be hard gates; ns/op cannot ([endstate §14 item 6](endstate.md)).
- Scope: `pkg/engine/loop.go:378-452` (tick body, entity counter at `:443-449`); new `pkg/engine/loop_alloc_test.go`; new alloc-budget tests next to the MOD-0.1/0.2 benchmarks; `.github/workflows/nightly.yml` (advisory benchstat job).
- Steps:
  1. `TestGameLoop_SteadyStateZeroAllocs` (`pkg/engine`): a `GameLoop` with only framework work (input drain, flush, metrics, entity counter), warmed up, then `testing.AllocsPerRun(200, tick) == 0`. Fix every framework allocation it finds that is in Phase 0 scope; stop and ask if one needs a design change.
  2. Ratchet tests (`//go:build !race`): `TestReplicationAllocBudget` (`pkg/system`, 10×250 moving; MOD-4.2 moves it to `internal/repl/bench`), `TestBorderEncodeAllocBudget` and `TestReflectMarshalAllocBudget` (`pkg/universe`), each asserting `AllocsPerRun <= budget`, with the budget set from MOD-0.1/0.2 and a comment naming the unit that lowers it (MOD-4.16 to ≤0.5/pair, MOD-6.13 to 0).
  3. Nightly advisory job: run the MOD-0.1/0.2 benchmarks and `benchstat` against the last stored result; never blocking.
- Exit test: `TestGameLoop_SteadyStateZeroAllocs` in `pkg/engine` passes; each ratchet test fails when its budget is lowered by one.
- Gate: `go test ./pkg/engine ./pkg/system ./pkg/universe -run 'AllocBudget|SteadyStateZeroAllocs' -count=1`; G-vet; G-test.

#### MOD-0.5 — `mmotest.RunSystem` zero-allocation scaffold

- Status: done a1d0fb08
- Depends on: MOD-0.4
- Estimate: 1.5 · Risk: med
- Why: Most game code will be written by agents; the framework gates allocation per system instead of relying on review ([endstate §14 items 3, 6](endstate.md); addendum 2 item 3).
- Scope: new root package `mmotest` ([endstate §16](endstate.md) layout); `Stage.TickOne` (`pkg/universe/stage.go:475`) as the driver; framework systems in `pkg/system` (start with `NewPhysicsSystem`, `NewLifetimeSystem`, registered at `examples/space/internal/game/factory.go:99-100`). Extended by the unit to `pkg/query/query.go` (`Query.Iter` loops in place instead of through a stored closure), because the exit test needs Physics at 0 and the wrapper made 2 allocations per ranged query (evidence-2026-11-25.md §7).
- Steps:
  1. `mmotest.RunSystem(t testing.TB, sys mmokit.SystemDef, fx mmotest.Fixture, opts ...Option)`: builds a stage, seeds the fixture world deterministically, runs `Init`, warms N ticks, then asserts `testing.AllocsPerRun(…, Update) == 0`.
  2. `Fixture` spawns entities through `Stage.Spawn` with a seed; no PostgreSQL, no process boot.
  3. Apply it to `PhysicsSystem` and `LifetimeSystem`; list any framework system that allocates today in a table in `mmotest/ratchet_test.go` with its current count and owning unit.
  4. Document it in [`docs/mmokit-guide.md`](../../mmokit-guide.md) under testing.
- Exit test: `TestRunSystem_FailsOnAllocatingSystem` and `TestRunSystem_PassesPhysics` in `mmotest`.
- Gate: `go test ./mmotest -count=1`; G-vet; G-test; G-md.

#### MOD-0.6 — Per-system tick-time and allocation telemetry

- Status: done b62da18e
- Depends on: MOD-0.31
- Estimate: 1 · Risk: low
- Why: Per-system budget telemetry feeds the placement controller and the admin dashboard ([endstate §12, §14 item 4](endstate.md); addendum 2 item 4). The loop already times each system (`pkg/engine/loop.go:440-453`, behind the MOD-0.20 barrier `runSystem` at `:365`, recorded at `:479`) but exports nothing per system.
- Scope: `pkg/engine/loop.go:405-491`; `pkg/metrics/cell_metrics.go`, `pkg/metrics/http.go`.
- Steps:
  1. Export `mmokit_system_tick_seconds{node,system}` as a histogram from `sysTimings`; system names only, never connection IDs.
  2. Add opt-in allocation sampling (`--system-alloc-sampling`): read `runtime/metrics` `/gc/heap/allocs:objects` around each `Update`. The counter is process-wide, and the runtime adds small-object allocations to it a span at a time (when the span leaves the P's cache, `runtime/mcache.go` `refill`/`releaseAll`), so attribution is never exact per tick, even with one cell loop: document it as a rate over many ticks on a one-loop process; the precise per-system signal is `mmotest.RunSystem`.
  3. Leave the dashboard and alert to MOD-8.14.
- Exit test: `TestSystemTickMetricsExported` in `pkg/metrics` (two systems produce two labelled series; no connection label).
- Gate: `go test ./pkg/metrics ./pkg/engine -count=1`; G-vet; G-test.

### Phase 0 units: security

The 16 holes are numbered as in [evidence §7](evidence.md); fixes 17–19 are archived WS-002/4 (a), (b), (c).

#### MOD-0.7 — Diagnostics off the public mux

- Status: done 553f08d4
- Depends on: —
- Estimate: 1 · Risk: med
- Why: Holes #6 and #12: `/metrics`, `/commands`, `/commands/`, `/events`, `/debug/conn-stats` and `/probe-ws` are unauthenticated on the client listener, and `/probe-ws` disables the origin check ([evidence §7](evidence.md); [endstate §9](endstate.md) "one admin plane").
- Scope: `pkg/universe/bootstrap.go:281-296` (public mux), admin mux `:466-482`; `pkg/net/probe.go:49-51`; consumers `examples/space/web/src/ui/dev-overlay.ts`, `examples/space/web/vite.config.ts`, `diagnostics/probe.ts`, `examples/space/justfile`, `pkg/net/README.md`. The owner's option A ([notes/2026-11-25-mod-0.7-diagnostics-auth.md](notes/2026-11-25-mod-0.7-diagnostics-auth.md), decided 2026-11-30) added: the `AdminServer` seam (`pkg/universe/coordinator.go`, `RequireGrant`) and its implementation in `pkg/admin/middleware.go`; flag `--metrics-token-file` and `Config.MetricsTokenFile`; `pkg/universe/admin_diagnostics.go` (new); `pkg/universe/cmdsys_http.go` and `commit_log_http.go` (new paths); `prometheus.yml`; the root `justfile` (`metrics-token`); `examples/cube3d/justfile`; the space and cube3d READMEs; `docs/architecture.md`; `AGENTS.md` §10; endstate §9.
- Steps:
  1. Remove the six routes from the public mux. On the admin listener, `/metrics` stays at the root and answers a bearer token from `--metrics-token-file` (constant-time compare, an unreadable or short file is a startup error) or an operator session with `admin.diagnostics`, else 401; the other five move under `/admin/api/diag/` (the session cookie is `Path=/admin`) behind the session and `admin.diagnostics`. Non-coordinator roles bind the admin listener only when `--admin-listen` is set explicitly and serve `/metrics` only (option A).
  2. Delete `InsecureSkipVerify: true` from `HandleProbeWS`; apply the origin allowlist (the admin plane allows no other origin: coder/websocket's same-host default).
  3. Point the dev overlay, Vite proxy and probe script at the admin listener; update `pkg/net/README.md`.
- Exit test: `TestPublicMux_ServesNoDiagnostics` in `pkg/universe` (each path returns 404 on the client listener; on the admin listener the diagnostics answer 401 without a session, 403 without `admin.diagnostics`, 200 with it; `/metrics` answers 401 without or with a wrong token, 200 with the right one); `TestNonCoordinatorAdminListenerOnlyWhenExplicit` and `TestAdminProbeWS_RefusesCrossOrigin` in `pkg/universe`; `TestRequireGrant` in `pkg/admin`.
- Gate: `go test ./pkg/universe -run 'TestPublicMux|TestNonCoordinatorAdmin|Probe' -count=1`; `go test ./pkg/admin -run TestRequireGrant -count=1`; `cd examples/space/web && bun run typecheck`; G-vet; G-test.

#### MOD-0.8 — Secure cookies by default and one loopback check

- Status: done c232a2bc
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: Holes #2 and #7: the empty host in `":9101"` counts as loopback, so the admin cookie is not `Secure`, even with TLS configured; and two `isLoopbackBind` functions disagree.
- Scope: `pkg/admin/cookie.go:29-44`; `pkg/admin/admin.go:93-94`; `pkg/universe/tls_config.go:69-82`; flag `--dev-insecure-cookie` (`pkg/universe/bootstrap.go:180`); the root wiring `admin.go:158`; `pkg/admin/admin_e2e_test.go` (moves to a TLS test server, since a cookie jar never sends a `Secure` cookie over HTTP).
- Steps:
  1. One loopback predicate: the admin cookie stops consulting the bind address, so `pkg/admin`'s copy is deleted and `pkg/universe`'s `isLoopbackBind` (an empty host is not loopback; it binds every interface) is the only one. No shared helper is needed for a single caller package.
  2. Admin and player cookies are `Secure`, `HttpOnly`, `SameSite` always; only `--dev-insecure-cookie` drops `Secure` (browsers accept `Secure` cookies on `http://localhost`).
  3. CHANGELOG entry (D4).
- Exit test: `TestCookieOpts_SecureByDefault` in `pkg/admin` (table over `":9101"`, `"127.0.0.1:9101"`, `"[::1]:9101"`, TLS on and off, dev flag on).
- Gate: `go test ./pkg/admin ./pkg/universe -run 'Cookie|Loopback' -count=1`; G-vet; G-test.

#### MOD-0.9 — No default credentials

- Status: done 8eecd598
- Depends on: —
- Estimate: 1 · Risk: med
- Why: Hole #3 and WS-002/4 (e): an `admin`/`admin` operator with `*.*` is seeded into an empty table ([endstate §9](endstate.md): first run generates a one-time credential).
- Scope: `pkg/admin/admin.go:145-152` (call), `:229-262` (`seedDefaultOperator`); `pkg/persist` admin operator repository and migrations.
- Steps:
  1. On an empty operator table, generate a random credential, store its argon2id hash with a `must_change_password` flag, and print it once to stderr (or write it 0600 to `--admin-bootstrap-file`); never log it through the process logger.
  2. A session for an operator with `must_change_password` may only call the change-password endpoint.
  3. Migration for the flag in `pkg/persist`; CHANGELOG entry with the operator steps (D4).
- Exit test: `TestFirstRunOperatorRequiresPasswordChange` in `pkg/admin` plus a `pgtest` repository test.
- Gate: `go test ./pkg/admin -count=1`; G-pg; G-admin; G-vet; G-test.

#### MOD-0.10 — HTTP server timeouts and request body limits

- Status: done 09f96bf4
- Depends on: —
- Estimate: 1 · Risk: med
- Why: Hole #4: no `ReadHeaderTimeout`/`ReadTimeout`/`WriteTimeout`/`IdleTimeout` on any server and no `MaxBytesReader` on JSON bodies.
- Scope: `pkg/universe/bootstrap.go:305-309,479` and `pkg/net/server.go:378` (`ConnManager.ListenAndServe`); JSON decoders at `pkg/services/auth/http.go:161,190,310`, `pkg/admin/api_auth.go:34`, `pkg/admin/api_commands.go:93`, `pkg/admin/api_logs.go:72`; long-lived handlers `/ws` (`pkg/net/server.go:286`), `/probe-ws` (`pkg/net/probe.go:44`) and `/admin/api/stream` (`pkg/admin/api_stream.go`).
- Steps:
  1. Set all four timeouts on every `http.Server`; long-lived handlers (WebSocket upgrade, SSE) clear their write deadline with `http.NewResponseController(w).SetWriteDeadline(time.Time{})`.
  2. Wrap every JSON body in `http.MaxBytesReader` (64 KiB for auth, 1 MiB for admin commands).
  3. New `internal/archtest` package with a go/ast test that every non-test `http.Server` composite literal sets `ReadHeaderTimeout`.
- Exit test: `TestEveryHTTPServerHasTimeouts` in `internal/archtest`; `TestAuthRejectsOversizedBody` in `pkg/services/auth`; `TestAdminStreamSurvivesWriteTimeout` in `pkg/admin`.
- Gate: `go test ./internal/archtest ./pkg/services/auth ./pkg/admin -count=1`; G-vet; G-test.

#### MOD-0.11 — Login timing, status disclosure and argon2 concurrency

- Status: done ba1745dc
- Depends on: —
- Estimate: 1 · Risk: med
- Why: Holes #5, #14, #11: an unknown user returns before the 64 MiB argon2id hash (a timing oracle), disabled or locked status is revealed before the password check, and hashing has no concurrency cap.
- Scope: `pkg/services/auth/handlers.go:101-118`; `pkg/admin/api_auth.go:53-64`; `pkg/services/auth/password.go:23-24`; per-IP limit `pkg/services/auth/kind.go:59`.
- Steps:
  1. Not-found path runs a dummy argon2id verify with the same parameters (both services).
  2. Verify the password before reporting disabled or locked; failures stay uniform.
  3. A semaphore (default `GOMAXPROCS/2`, configurable) bounds concurrent argon2id; a full queue returns 503 after a short wait. Register hashes only after rate limiting.
- Exit test: `TestLogin_UnknownUserRunsVerify` (injected hasher counts calls; no wall-clock timing), `TestLogin_StatusAfterPassword`, `TestArgonSemaphoreBoundsConcurrency` in `pkg/services/auth`; `TestAdminLogin_UnknownUserRunsVerify` in `pkg/admin`.
- Gate: `go test ./pkg/services/auth ./pkg/admin -count=1`; G-pg; G-vet; G-test.

#### MOD-0.12 — Session revocation, expiry sweep and token rotation

- Status: done cccb3e6c
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: Hole #8 (admin sessions survive operator deletion or password change; `DeleteExpired` has no caller) and fix 18 (WS-002/4 (b): player password change revokes other sessions but keeps the current token).
- Scope: `pkg/admin/middleware.go:50-85`; `pkg/admin/session_memory.go:78`; admin operator delete and password verbs (`pkg/admin/operator_commands.go`); `pkg/services/auth/handlers.go:298`; `pkg/services/auth/http.go:335`.
- Steps:
  1. Operator delete and password change revoke all of that operator's sessions.
  2. A process-lifetime sweeper calls `DeleteExpired`; it stops on shutdown.
  3. Player password change issues a new current token and revokes the old one; the HTTP handler resets the cookie.
- Exit test: `TestOperatorDeleteRevokesSessions` and `TestSessionSweeperDeletesExpired` in `pkg/admin`; `TestPasswordChangeRotatesCurrentToken` in `pkg/services/auth`.
- Gate: `go test ./pkg/admin ./pkg/services/auth -count=1`; G-pg; G-vet; G-test.

#### MOD-0.13 — RBAC on admin reads and stream topics

- Status: done 45b977ab
- Depends on: MOD-0.7
- Estimate: 1.5 · Risk: med
- Why: Hole #9: only `handleAudit` checks a grant, and `/admin/api/stream` subscribes to any topic the client names ([endstate §9](endstate.md) "RBAC everywhere").
- Scope: `pkg/admin/api_read.go:98` and every read handler in that file; `pkg/admin/api_stream.go:18-23`; grant checks `pkg/admin/middleware.go:120` (`requireGrant`) and `:132` (`parseGrants`); route registration `pkg/admin/admin.go` (`Mount`); the command catalog and log toggle (`pkg/admin/api_commands.go`, `api_logs.go`); for step 4, `pkg/admin/session.go`, `session_memory.go` and `sse.go`; SPA under `web-admin/src/` and its bundle `pkg/admin/static/dist`.
- Steps:
  1. Assign each read endpoint and each SSE topic a grant (`admin.read.<area>`, `admin.stream.<topic>`); deny unknown topics.
  2. Check grants in the handler before any work; 403 on failure.
  3. The SPA hides panels the operator cannot read and handles 403 without a browser dialog.
  4. An open stream re-checks its session and closes when the session is revoked or expires: today `/admin/api/stream` authenticates only at connect, so a session MOD-0.12 revokes (operator deleted, password changed) keeps receiving topics until it disconnects (found by MOD-0.12).
- Exit test: `TestAdminReads_RequireGrant` (table over every read route), `TestStream_RejectsUngrantedTopic` and `TestStream_ClosesOnRevocation` in `pkg/admin`.
- Gate: `go test ./pkg/admin -count=1`; G-admin (with `just admin-build`); G-vet; G-test.

#### MOD-0.14 — Redact secret arguments before audit; audit on by default

- Status: done 4624fa7e
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: Hole #1: `cmd:"secret"` arguments (operator passwords) reach the admin audit ring in plaintext (`pkg/admin/api_commands.go:117-118`); D5 turns the command audit category on.
- Scope: `pkg/admin/api_commands.go:117-118`; `pkg/cmdsys/schema.go:34` (secret tag); `pkg/admin/operator_commands.go:21,44,67-68`; `pkg/universe/cmdsys_audit_sink.go`; `pkg/universe/stage.go:45`; the single redaction choke point in `pkg/cmdsys` (new `redact.go`, plus `dispatcher.go`, `coerce.go` and `audit.go`, so every audit record is redacted where it is made).
- Steps:
  1. Redact secret fields structurally from the parsed schema before any audit sink (admin ring, cmdsys sink, console) sees the arguments.
  2. Add `CatCmdsysAudit` to `StartupCategories`; update the residual comment at `cmdsys_audit_sink.go:20-22`.
  3. CHANGELOG entry (D4, D5).
- Exit test: `TestAuditRedactsSecretArgs` in `pkg/admin` and `TestCmdsysAuditSinkRedacts` in `pkg/universe`.
- Gate: `go test ./pkg/admin ./pkg/universe ./pkg/cmdsys -run 'Audit|Secret' -count=1`; G-vet; G-test.

#### MOD-0.15 — Trusted-proxy client IP and one origin allowlist

- Status: done 1d81c074
- Depends on: —
- Estimate: 1 · Risk: med
- Why: Hole #10 and WS-002/4 (d): client IP comes from the leftmost `X-Forwarded-For` hop, which the client controls; hole #13: two origin allowlists ([endstate §9](endstate.md) "one origin allowlist serves CORS, WebSocket and WebTransport").
- Scope: `pkg/services/auth/http.go:93-114` and its boolean `ServiceOpts.TrustedProxyHeader` (`pkg/services/auth/kind.go:39`, set by no flag); the other client-IP consumers, the admin login lockout and audit (`pkg/admin/lockout.go:44-51`) and the WebSocket op-channel address (`pkg/net/server.go:325`); `pkg/universe/cors.go:19-40`; flags `ws-allowed-origins` (`pkg/universe/bootstrap.go:118`) and `cors-origins` (`:155`); every justfile and README that passes either flag.
- Steps:
  1. Replace the boolean proxy trust with `--trusted-proxies` (CIDR list); take the rightmost hop not in the list.
  2. Replace both origin flags with one `--allowed-origins` used by CORS and the WebSocket origin check; update every caller in the same change (no alias, [`AGENTS.md`](../../../AGENTS.md) §4).
  3. CHANGELOG entry naming the renamed flags (D4).
- Exit test: `TestHTTPClientIP_RightmostUntrustedHop` in `pkg/services/auth`; `TestAllowedOriginsGovernsCORSAndWebSocket` in `pkg/universe`.
- Gate: `go test ./pkg/services/auth ./pkg/universe -run 'ClientIP|Origin|CORS' -count=1`; `rg -n 'cors-origins|ws-allowed-origins'` returns only CHANGELOG and archive hits; G-vet; G-test.

#### MOD-0.16 — CSRF origin checks and the AnonymousAuth guard

- Status: done fd48c44f
- Depends on: MOD-0.15
- Estimate: 0.5 · Risk: low
- Why: Fixes 17 and 19 (WS-002/4 (a), (c)): no CSRF protection exists anywhere in `pkg/`, and `AnonymousAuth` has no production guard (`pkg/universe/gateway.go:263`).
- Scope: admin API state-changing handlers in `pkg/admin`; cookie-authenticated auth endpoints in `pkg/services/auth/http.go`; `pkg/universe/gateway.go:262-265`.
- Steps:
  1. Every cookie-authenticated state-changing request passes `net/http.CrossOriginProtection` (same origin by `Sec-Fetch-Site` or Origin-equals-Host, or a non-browser request carrying neither header) or carries an `Origin` that `--allowed-origins` allows; otherwise 403. The admin plane allows no other origin. The admin cookie is already `SameSite=Strict` (MOD-0.8 pins it). Read literally, "an Origin that matches `--allowed-origins`" would refuse same-origin requests under the default empty list, and the C# SDK and Go bots, which send no Origin; the implemented rule is the corrected reading.
  2. `AnonymousAuth` is refused at startup unless the gateway binds loopback or `--dev-anonymous-auth` is set.
- Exit test: `TestStateChangingRequestRequiresOrigin` in `pkg/admin` and `pkg/services/auth`; `TestAnonymousAuthRefusedOffLoopback` in `pkg/universe`.
- Gate: `go test ./pkg/admin ./pkg/services/auth ./pkg/universe -run 'Origin|Anonymous' -count=1`; G-admin; G-vet; G-test.

#### MOD-0.17 — Off-loop ECS reads and a locked cell snapshot accessor

- Status: done 054e0780
- Depends on: —
- Estimate: 0.5 · Risk: med · concurrency
- Why: Hole #15: `findCellOwningNetID` calls `Stage.LookupNetID` from the admin goroutine; hole #16: `Process.Cells`/`CellOwner` are exported maps that examples range without the lock ([endstate §9](endstate.md) "loop ownership").
- Scope: `pkg/universe/builtins_entity.go:229-248` (call at `:243`); `pkg/universe/coordinator.go:555-556`; `examples/4node-basic/command_bots.go:210-213`; every non-`pkg/universe` reader of `.Cells` or `.CellOwner` (find with `rg`).
- Steps:
  1. Route the NetID lookup through `RunOnLoop` (`pkg/engine/run_on_loop.go:130`) per cell.
  2. Add `Process.CellsSnapshot()` returning a sorted copy under `c.mu`; migrate every reader outside `pkg/universe`. Phase 2 (MOD-2.6b) unexports the maps.
- Exit test: `TestFindCellOwningNetID_RunsOnLoop` in `pkg/universe` and `TestBotsCommandDuringSplit` in `examples/4node-basic`, both under `-race`.
- Gate: `go test -race ./pkg/universe -run TestFindCellOwningNetID -count=1`; G-race; G-vet; G-test.

#### MOD-0.18 — Lock the internal `Cells`/`CellOwner` readers

- Status: done e956e026
- Depends on: MOD-0.17
- Estimate: 1 · Risk: high · concurrency
- Why: Genuine data races on the topology maps ([evidence §6.8](evidence.md)); also archived CE-008 teardown gap (d), `Process.Shutdown` ranging `c.Cells` without the lock.
- Scope: `pkg/universe/cell_bridge_impl.go:271,317` (and every other `b.coord.Cells` read in the file); `pkg/universe/partition_monitor.go:52-53,129`; `pkg/universe/integrity.go:81,95,125,130,250` and the false atomicity claim at `:213-219`; `pkg/universe/cell.go:283-296`; `pkg/universe/coordinator.go:3618-3620` (`Process.Shutdown`, `:3534`).
- Steps:
  1. Read under `c.mu.RLock` or take a snapshot; respect `Process.mu` before `Control.mu` and the orchestrator leaf lock (`pkg/universe/cell_transfer.go:213`).
  2. `Process.Shutdown` takes the lock, snapshots, and clears the maps.
  3. Correct the integrity comment to what the code does.
  4. `Process.EntityHostForNetID` (`pkg/universe/coordinator.go:1560`), the `RouteEntityOwner` resolver, calls `Stage.LookupNetID` off-loop while holding `c.mu.RLock`: hole #15's flaw on an internal path. Take a `CellsSnapshot` first, release the lock, then look up each cell on its loop as `findCellOwningNetID` does (found by MOD-0.17).
- Exit test: `TestCoordCellsReadersRaceFreeDuringSplitMerge` in `pkg/universe` under `-race`.
- Gate: G-race; G-vet; G-test.

### Phase 0 units: robustness stopgaps

#### MOD-0.19 — Lock-free reflection codec registry

- Status: done 284a8ed6
- Depends on: MOD-0.2
- Estimate: 0.5 · Risk: low · concurrency
- Why: 75.7% of parallel marshal CPU is reader-count contention on `codecsMu` ([evidence §3.1](evidence.md)); every cell on a host shares it.
- Scope: `pkg/universe/reflect_codec_registry.go:31-50`; callers in `pkg/universe/reflect_marshal.go`.
- Steps:
  1. Store the registry as `atomic.Pointer[map[reflect.Type]*ReflectCodec]`; registration copies the map under a mutex and swaps the pointer.
  2. `LookupReflectCodec` loads without locking.
- Exit test: `BenchmarkCodecParallel` (MOD-0.2) shows ≥9.5× scaling under G-bench-scale (the owner accepted 9.55× on 2026-12-01; the 10× in the original text is allocation-bound, 13.1× with GC off, evidence-2026-11-25.md §5); `TestReflectCodecRegistryConcurrentRegisterLookup` passes under `-race`.
- Gate: G-bench-scale `BenchmarkCodecParallel` `./pkg/universe`; G-race; G-vet; G-test.

#### MOD-0.20 — Per-system panic recovery

- Status: done 4b03e0d7
- Depends on: —
- Estimate: 1 · Risk: med · concurrency
- Why: One nil dereference in any system kills every cell on the host; other barriers (loop jobs, mesh messages, decode, client input) already recover ([evidence §4.3](evidence.md); [endstate §4.6](endstate.md)).
- Scope: `pkg/engine/loop.go:270-277`; cell health reporting in `pkg/universe/cell.go`; metrics in `pkg/metrics`.
- Steps:
  1. Recover around each `sys.Update`; log the system name and stack through the process logger; increment `mmokit_system_panics_total{system}`.
  2. Mark the cell unhealthy: stop running systems and replication for that cell, keep the host and its other cells running, and publish an admin event. Do not resume the faulted cell.
  3. Do not add a recover around `Cell.processMessage` (trap).
- Exit test: `TestGameLoop_SystemPanicStopsCell` in `pkg/engine`; `TestHostSurvivesOneCellPanic` in `pkg/universe` (two cells, one panics, the other keeps ticking).
- Gate: `go test ./pkg/engine ./pkg/universe -run 'Panic' -count=1`; G-race; G-vet; G-test.

#### MOD-0.21a — Gate off the post-settle rendezvous rebalance

- Status: done 3452e74a
- Depends on: —
- Estimate: 1 · Risk: high · concurrency
- Why: A post-settle host registration ran `go e.rebalance()`, which moved live cells by raw release and assign outside any commit plan ([evidence §6.8](evidence.md); [endstate §10.2](endstate.md)). Also WS-009 (first half). Split from MOD-0.21 on 2026-11-25 when its step 2 stopped; on 2026-12-01 the owner moved that step to Phase 3 as MOD-3.14.
- Scope: `pkg/universe/coord_assignment.go:247-254` (call), `:305-375` (`rebalance`); the commit-plan rebalancer in `pkg/universe/rebalance.go`.
- Steps:
  1. Post-settle registration assigns only orphaned cells (no live owner); it never releases a live cell. Load-driven moves stay with `rebalance.go` through `BeginMigrate`.
  2. Log every assignment decision with its reason.
- Exit test: `TestPostSettleReRegistrationMovesNoLiveCell` in `pkg/universe`.
- Gate: `go test ./pkg/universe -run 'PostSettle|Rebalance' -count=1`; G-race; G-vet; G-test.

#### MOD-0.22 — Non-blocking inter-cell sends

- Status: done 07df3579
- Depends on: MOD-0.18
- Estimate: 2 · Risk: high · concurrency
- Why: Spawn-transfer, action, respawn and gateway sends block on another cell's 256-deep inbox, so one slow cell stalls its neighbours' loops ([evidence §3.5](evidence.md); archived CE-008 teardown gap (a)). Minimal stopgap ahead of MOD-3.4's message classes.
- Scope: blocking sends at `pkg/universe/cell_bridge_impl.go:303,318,361,409` and `pkg/universe/gateway.go:560,641` (only `cell_bridge_impl.go:345,389` use `select` today).
- Steps:
  1. Replace each blocking send with a `select`; on a full inbox, append to a per-destination retained queue owned by the sender (cell loop: drained at the start of its next tick; gateway: drained by its pump). Never drop.
  2. Export queue depth and a high-water log line per destination.
  3. Keep message order per (sender, destination).
- Exit test: `TestInterCellSend_FullInboxDoesNotBlock` in `pkg/universe` (the median send returns within 1 ms against a full inbox, and no send blocks; every message arrives in order after the destination drains); `TestIngress_SustainedLoadBoundedAndRecovers` still passes.
- Gate: `go test ./pkg/universe -run 'InterCellSend|Ingress' -count=1`; G-race; G-vet; G-test.

#### MOD-0.23 — Cell stopped latch and the empty `Stage.Shutdown`

- Status: done 24dfa811
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: Archived CE-008 teardown gaps (b) and (c): `Cell.Shutdown` before `Run` returns immediately, so a later `Run` starts a zombie loop; `Stage.Shutdown` is empty while `Cell.Shutdown`'s doc claims it saves state.
- Scope: `pkg/universe/cell.go:169-216` (`Run`, `Shutdown`); `pkg/universe/stage.go:761`; `pkg/universe/builtins_entity.go:288` (`runOnCell`); the loop-job queue gate `pkg/engine/run_on_loop.go:56-86` and its reopen in `GameLoop.Run` (`pkg/engine/loop.go:243`).
- Steps:
  1. Add a stopped latch: `Shutdown` sets it, and `Run` returns at once when it is set. `RunOnLoop` on a not-yet-started cell keeps accepting jobs unless `Shutdown` was called (trap).
  2. Delete the empty `Stage.Shutdown` and its call; correct the `Cell.Shutdown` doc to what it does.
  3. Make the latch observable so callers can tell "stopped" from "not started": `runOnCell` (`pkg/universe/builtins_entity.go:288`) runs a job inline whenever the loop is not running, so on a stopped cell an admin entity command still reads and mutates ECS state off-loop (found by MOD-0.17).
- Exit test: `TestCellShutdownBeforeRunPreventsRun` and `TestRunOnLoopBeforeStartStillAccepts` in `pkg/universe`.
- Gate: `go test ./pkg/universe -run 'Shutdown|RunOnLoop' -count=1`; G-race; G-vet; G-test.

#### MOD-0.24 — NetID range exhaustion alarm

- Status: done c6ce0f72
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: Archived CE-011 (NetID half): the coordinator grants a range but the engine never stores its size, so a busy cell walks silently into a neighbour's range. Stopgap until MOD-6.6's leased `uint64` NetIDs.
- Scope: `pkg/engine/engine.go:210-213` (`NextNetID`); each cell's range comes from `NetIDAllocator.Allocate` at cell creation (`pkg/universe/coordinator.go:2649`), sized by the allocator, whose base a remote host advances from the coordinator's grant (`pkg/universe/coord_assignment.go:483-512`, applied at `pkg/universe/mesh_control_client.go:735-744`).
- Steps:
  1. Store the grant count with the base; `NextNetID` tracks use.
  2. Metric `mmokit_netid_range_used_ratio{node}` (the cell ID, as every per-cell series is labelled); a log line at 50% and an error log at 100%.
- Exit test: `TestNetIDRangeExhaustionAlarms` in `pkg/engine`.
- Gate: `go test ./pkg/engine -run NetID -count=1`; G-vet; G-test.

#### MOD-0.25 — Entity counts without per-tick filters

- Status: done b2e3d534
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: `makeEntityCounter` builds four Ark filters and walks every entity each tick ([evidence §6.8](evidence.md); [endstate §4.7](endstate.md)); it blocks the zero-alloc loop gate (MOD-0.4).
- Scope: `pkg/universe/coordinator.go:2937` (wiring), `:4191-4227` (`makeEntityCounter`); `pkg/engine/loop.go:445-448`.
- Steps:
  1. Cache the filters once, or maintain counters on spawn and despawn; use Ark's `Count()` where it exists.
  2. Keep the four reported numbers identical.
- Exit test: `TestEntityCounter_NoAllocsAndSameCounts` in `pkg/universe`.
- Gate: `go test ./pkg/universe -run EntityCounter -count=1`; G-vet; G-test.

### Phase 0 units: deletions

#### MOD-0.26 — Delete dead code in the control plane and facade

- Status: done 3b3aed49
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: Verified dead or nil-dereferencing code ([evidence §6.2, §6.6](evidence.md)); 2D/3D deferred residual (d) (`UnmarshalCollider` still decodes the pre-Depth 14-byte layout).
- Scope: the `else` fallback that dereferences a nil `e.coord.Control` in `enumerateCells` at `pkg/universe/coord_assignment.go:459-466` (its twin in `rebalance` went with that function in MOD-0.21a); the empty `if cfg.CellSize > 0 {}` at `pkg/universe/coordinator.go:948-949`; write-only `userIDByConn` (`coordinator.go:684-687` and its writers); `pkg/engine/registry.go` with `EntityDef`/`EntityRegistry`/`NewEntityRegistry` (`mmokit.go:158-163,886-887`); `CountRealEntities` (`mmokit.go:1396`); `UnmarshalCollider` (`pkg/universe/replication.go:106`, `mmokit.go:921-922`) and the stale `Collider: 14 bytes` comments at `pkg/universe/transfer.go:171,276`. Also `ConnManager.ListenAndServe`, `ConnManager.Handle` and `extraRoutes` (`pkg/net/server.go:46,366,397`): `ListenAndServe` has no caller, so the four `cfg.ConnManager.Handle` registrations at `pkg/universe/coordinator.go:2175-2180` feed routes nothing serves; delete them with it (found by MOD-0.10).
- Steps:
  1. Delete each symbol and every caller; fix the transfer comments to the real 18 bytes.
  2. Update `docs/mmokit-guide.md` if it mentions a deleted symbol.
- Exit test: none new; `rg -n 'EntityRegistry|CountRealEntities|UnmarshalCollider|userIDByConn|extraRoutes' --type go` returns nothing, and the suite passes.
- Gate: G-vet; G-test.

#### MOD-0.27 — Delete the stubbed mesh messages

- Status: done e75d3d91
- Depends on: MOD-0.36
- Estimate: 0.5 · Risk: low
- Why: `SplitComplete`, `MergeComplete`, `PersistBatch`, `PlayerHandoff` and `PersistResult` were stubbed for an old milestone and have no producer or consumer ([evidence §6.6](evidence.md)).
- Scope: `proto/meshpb/mesh.proto:22-25,52` (oneof entries), `:68` (stub comment), bodies from `:151`; generated `gen/go/meshpb/`.
- Steps:
  1. Delete the messages and oneof entries; renumber the affected oneof and messages from 1 ([`AGENTS.md`](../../../AGENTS.md) §4: never `reserve`). This is a server-internal wire change named by this unit (D7); clusters redeploy in lockstep.
  2. Regenerate with `just proto`; fix Go callers.
- Exit test: none new; the proto drift job (MOD-0.36) and the suite pass; `rg -n 'SplitComplete|MergeComplete|PersistBatch|PlayerHandoff|PersistResult'` returns only archive hits.
- Gate: G-proto; G-vet; G-test; G-race.

### Phase 0 units: runtime hygiene and observability

#### MOD-0.28 — Default `GOMEMLIMIT` from the cgroup

- Status: done f448b332
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: The repository sets no GC tuning at all ([evidence §1.1](evidence.md)); the endstate defaults `GOMEMLIMIT` to 80% of the cgroup limit with `GOGC` tunable ([endstate §4.7](endstate.md); addendum 1 item 4).
- Scope: process startup in `Process.Start` (`pkg/universe/coordinator.go`), the one place every role passes through; new `pkg/universe/runtime_tuning.go`.
- Steps:
  1. When the `GOMEMLIMIT` environment variable is unset and cgroup v2 `memory.max` is numeric, call `debug.SetMemoryLimit(0.8 × limit)`.
  2. Log the effective `GOMEMLIMIT`, `GOGC` and `GOMAXPROCS` at startup.
- Exit test: `TestDefaultMemoryLimitFromCgroup` in `pkg/universe` (fake cgroup file; env override wins).
- Gate: `go test ./pkg/universe -run MemoryLimit -count=1`; G-vet; G-test.

#### MOD-0.29 — Admin-only pprof and runtime metrics

- Status: done 10bc0a2e
- Depends on: MOD-0.7, MOD-0.13
- Estimate: 0.5 · Risk: low
- Why: No `runtime/metrics` export or pprof exists, so GC pauses and allocation spikes are unobservable in production ([evidence §7](evidence.md) related gap); they belong on the admin listener only ([endstate §4.7, §9](endstate.md)).
- Scope: admin mux in `pkg/universe/bootstrap.go` (`startAdminHTTPListener`, `:476-485`) and new `pkg/universe/admin_pprof.go`; `processMetrics` (`pkg/universe/coordinator.go:4183`); `pkg/metrics/http.go` and new `pkg/metrics/runtime.go`.
- Steps:
  1. Mount pprof handlers on the admin listener behind grant `admin.debug`. As built: written over `runtime/pprof` and `runtime/trace`, because importing `net/http/pprof` registers an unauthenticated `/debug/pprof/` on `http.DefaultServeMux` in every binary that links the package (endstate §9: pprof only on the admin listener); no `cmdline` (`--cluster-secret`, `--postgres-url` can carry secrets).
  2. Export `runtime/metrics` series to Prometheus, each as its kind: `/sched/pauses/total/gc:seconds` (histogram), `/gc/heap/live:bytes`, `/gc/scan/heap:bytes` (gauges), `/gc/heap/allocs:bytes`, `/gc/cycles/total:gc-cycles` (counters).
- Exit test: `TestAdminPprofRequiresGrant` and `TestRuntimeMetricsExported` in `pkg/universe`.
- Gate: `go test ./pkg/universe ./pkg/metrics -run 'Pprof|RuntimeMetrics' -count=1`; G-vet; G-test.

#### MOD-0.30 — Flight recorder on over-budget ticks

- Status: done 174f12b0
- Depends on: MOD-0.29
- Estimate: 1 · Risk: low
- Why: The endstate dumps a trace on any tick over budget ([endstate §4.7](endstate.md)); the Go 1.25+ flight recorder makes it cheap ([evidence §9.6](evidence.md)).
- Scope: `pkg/engine/loop.go` (tick total at `:478`, injectable clock `now` at `:106`); admin verb in `pkg/universe` builtins.
- Steps:
  1. One `runtime/trace` flight recorder per process when `--trace-dir` is set.
  2. When a tick exceeds its period, write a snapshot (rate-limited to one per minute per process) with the cell and tick in the file name.
  3. Verb `debug traces` lists files as a table (`cmd:"table"`).
- Exit test: `TestOverBudgetTickDumpsTrace` in `pkg/engine` (injected clock forces an overrun).
- Gate: `go test ./pkg/engine -run OverBudget -count=1`; G-vet; G-test.

#### MOD-0.31 — Honest tick metrics

- Status: done 6bc5bd54
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: The tick-duration series labelled `quantile="0.5"` was the mean (`pkg/metrics/http.go:41`); `tick_rate_hz` was derived from work time, not from when ticks start (`pkg/metrics/cell_metrics.go:199-202`) ([endstate §12](endstate.md); archived CE-008 effective-rate residual, first half).
- Scope: `pkg/metrics/http.go:38-50`; `pkg/metrics/cell_metrics.go:92-113,199-202` (`RecordTick` gains the tick start; its caller `pkg/engine/loop.go:449`); `pkg/metrics/snapshot.go:23`.
- Steps:
  1. Compute a real median from the tick ring, or rename the series to an average; never label a mean as a quantile.
  2. Derive `EffectiveHz` from intervals between tick starts.
  3. Add a test that no metric carries a connection label.
- Exit test: `TestTickMetrics_MedianAndStartIntervalRate` and `TestNoConnectionLabels` in `pkg/metrics`.
- Gate: `go test ./pkg/metrics -count=1`; G-vet; G-test.

### Phase 0 units: 60 and 120 Hz

#### MOD-0.32 — ADR-0003: rational cluster clock

- Status: done 596f571d
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: Exact 60 and 120 Hz are unschedulable today: 60 Hz runs at 58.8 and 120 Hz at 125 (`pkg/engine/tick_schedule.go:19-30`). Addendum 1 item 1 calls the whole-millisecond constraint a real blocker independent of language; the endstate's design ([endstate §4.2](endstate.md)) needs a decision record before code depends on it.
- Scope: new `docs/adr/0003-rational-cluster-clock.md`; `docs/adr/README.md` index.
- Steps:
  1. Record: integer-nanosecond cluster clock; rational `num/den` simulation rate; slot `k` starts at `epoch + floor(k × den × 1e9 / num)` ns, computed, never accumulated; the wire tick is the slot index; `ClusterTick`, `TickTime` and the producer stamp move together (trap); Linux `clock_nanosleep` on a locked thread with a portable fallback; overrun is time dilation (MOD-3.3).
  2. Record the open interaction with dilation and commit-tick handoff ([endstate §18](endstate.md)) and how MOD-3.1 resolves it.
  3. Revisit trigger: scheduled-wake p99 lateness above 5% of the period on the target host.
- Exit test: doclint (MOD-0.37, once landed) passes on the ADR; the ADR index lists it.
- Gate: G-md.

#### MOD-0.33 — Slot clock and locked-thread timer prototype

- Status: done 798a5ab6
- Depends on: MOD-0.32
- Estimate: 1.5 · Risk: med
- Why: Proves the ADR-0003 math and the timer before MOD-3.1/3.2 wire them in. `time.Sleep` wakes about 0.6 ms late at p50; a locked thread with `clock_nanosleep` measured 0.145 ms p50 and 0.446 ms p99 ([evidence §5.3](evidence.md)).
- Scope: new `pkg/engine/slotclock` package (not wired into `GameLoop`); `golang.org/x/sys/unix` (was in `go.mod:28` as indirect; promoted to a direct requirement, `go.sum` unchanged).
- Steps:
  1. `Rate{Num, Den}`, `SlotStart(epoch, k)`, `SlotOf(epoch, t)` in integer nanoseconds with overflow-safe arithmetic.
  2. `timer_linux.go`: `runtime.LockOSThread` plus `unix.ClockNanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME, …)`; `timer_other.go`: `time.Sleep` fallback.
  3. `BenchmarkSlotTimerLateness/{60,120}Hz` reports p50, p99 and p99.9 wake lateness.
  4. Append the lateness results to today's `evidence-YYYY-MM-DD.md` (create it if MOD-0.1 ran on another date).
- Exit test: `TestSlotGridNoDrift` (slot `1e9` at 60 Hz equals the exact rational time), `TestSlotOfInvertsSlotStart` (property test) in `pkg/engine/slotclock`.
- Gate: `go test ./pkg/engine/slotclock -count=1`; G-bench `BenchmarkSlotTimerLateness` `./pkg/engine/slotclock`; G-vet; G-test.

### Phase 0 units: CI hygiene

#### MOD-0.34 — Parallel CI, flake quarantine and `just check`

- Status: done fa855d66
- Depends on: MOD-0.18, MOD-0.22
- Estimate: 1 · Risk: med
- Why: `-p 1` is "RETAINED INSURANCE, not a proven requirement" in the workflow's own words and serializes the suite from about 69 s to about 145 s ([evidence §6.1](evidence.md); [endstate §15.3](endstate.md)); archived §6.7 race-inventory residuals.
- Scope: `.github/workflows/ci.yml:118-148` (go job), `:190-198` (race job); `.github/workflows/nightly.yml:61-73`; known flakes `internal/facadetest/wasm_tint_smoke_test.go:73` (`TestTintSystem_PhaseFollowsClusterTimeNotCell`) and the cell-transfer executor serialize timeout (`pkg/universe/cell_transfer_executor.go`); root `justfile`; `AGENTS.md` §10–§11.
- Steps:
  1. Remove `-p 1` and its comment blocks from both workflows; keep the race failure classifier (trap).
  2. Quarantine each known flake: skip unless `MMOKIT_RUN_QUARANTINED=1`, with a message naming its tracking item; add a non-blocking nightly job that runs them. Track each item in the roadmap §6 register, or as a GitHub issue only if the goal prompt authorizes GitHub writes (§0.4 item 9).
  3. Add `just check`: G-vet, G-ark and G-test in one recipe.
  4. Update `AGENTS.md` §10–§11 and this file's §0.3 to the new commands; remind the owner of D6.
- Exit test: locally, `go test ./... -count=1 -timeout 900s` passes 3 consecutive times without `-p 1`, and G-race passes without `-p 1`; `just check` exits 0. Record `done <sha>` after the local proof. The CI confirmation happens when the owner pushes; if CI then fails, the owner reopens the unit.
- Gate: G-check; G-race (without `-p 1`); G-md.

#### MOD-0.35 — Blocking fuzz with corpus retention

- Status: done 8ae70083
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: Nightly fuzz is `continue-on-error: true` (`.github/workflows/nightly.yml:125`), crashers live only as 14-day artifacts, the udpcrypto targets have no committed corpus, and the comment at `:128` counts 6 targets against 8 (archived §6.7 gate 2; [endstate §15.3](endstate.md)).
- Scope: `.github/workflows/nightly.yml:116-174`; `justfile:178-212` (`fuzz`, `fuzz-corpus`); `pkg/net/udpcrypto` fuzz targets; `pkg/universe/testdata/fuzz/`, `pkg/net/udpproto/testdata/fuzz/` and the new `pkg/net/udpcrypto/testdata/fuzz/`; new `internal/archtest/fuzz_corpus_test.go`, which requires every fuzz target in the module to have a seed builder, a committed corpus and a line in both fuzz recipes.
- Steps:
  1. Make the fuzz job blocking; on failure, upload the minimized crasher and fail the run.
  2. Commit seed corpora for `FuzzSessionOpen` and `FuzzReplayWindow`; extend `TestFuzzSeedCorpus` to cover them.
  3. Document committing a crasher as a seed in the `fuzz-corpus` recipe comment; fix the target-count comment.
- Exit test: `TestFuzzSeedCorpus` covers all 8 targets.
- Gate: `just fuzz 5s`; `go test ./pkg/universe ./pkg/net/udpproto ./pkg/net/udpcrypto -run TestFuzzSeedCorpus -count=1`; G-vet; G-test.

#### MOD-0.36 — Proto drift job

- Status: done 11958a0e
- Depends on: —
- Estimate: 0.5 · Risk: low
- Why: `meshpb` is an unpinned third codec family (2D/3D deferred residual (b)); generated code drift is not gated ([endstate §15.3](endstate.md)).
- Scope: `.gitignore:21` (`gen/`); `.github/workflows/ci.yml` (new job); `justfile:12` (`proto`); `buf.yaml` (six STANDARD naming rules excepted, since satisfying them means renaming meshpb's package, services, RPC types and enum values, a wire change this unit does not name).
- Steps:
  1. Change the ignore rule so tracked `gen/go/` is not under an ignored directory (`/gen/*` plus `!/gen/go/`).
  2. New CI job: `buf lint`, then `just proto && git diff --exit-code gen/`. Run `buf breaking` informational only (`continue-on-error`), with a comment explaining the renumber-from-1 rule (trap).
- Exit test: the job fails on a deliberately stale generated file and passes on the clean tree (verify locally, then revert the probe by editing it back).
- Gate: G-proto; `git diff --exit-code gen/`; G-vet.

### Phase 0 units: documentation and owner rules

#### MOD-0.37 — doclint test

- Status: done ffcb178c
- Depends on: —
- Estimate: 2 · Risk: med
- Why: [ADR-0002](../../adr/0002-documentation-model.md) "Lint intent" and [endstate §15.2](endstate.md): stale documentation drifted for months because nothing failed on it ([evidence §6.1](evidence.md)).
- Scope: new `internal/doclint` test package. Live docs: `AGENTS.md`, `CLAUDE.md`, `CONTRIBUTING.md`, `README.md`, `SECURITY.md`, `CHANGELOG.md` (links only), `docs/*.md`, `docs/adr/*.md`, `docs/programs/**/*.md`, package READMEs. Excluded: `docs/archive/`.
- Steps:
  1. Relative links resolve to an existing file, and a `#fragment` to an existing heading.
  2. `path:line` and `path:a-b` citations name an existing file with at least that many lines. Dated snapshots (`evidence*.md`) opt out of this check with one marker line at the top; units with Status `done` in this file are skipped. No directory-wide exemption (ADR-0002 revisit trigger).
  3. Backticked Go identifiers in `AGENTS.md` and `docs/*.md` (`mmokit.X`, `pkg.Symbol`, `Type.Method`) exist in non-test source (symbol table from `go/parser`).
  4. Code comments citing a `docs/` path, a `MOD-` ID or a `CE-`/`WS-`/`OSS-` ID resolve: MOD IDs exist in this file; CE/WS/OSS IDs exist in roadmap §6 or the archived roadmap.
  5. Fix every finding in live docs in the same change; findings in code comments get the comment fixed.
- Exit test: `TestDoclint` in `internal/doclint` passes on the tree and fails on a planted dead link and a planted missing identifier (table-driven fixtures under `internal/doclint/testdata`).
- Gate: `go test ./internal/doclint -count=1`; G-vet; G-test; G-md.

#### MOD-0.38 — Owner rules into tests: framework invariants

- Status: done 9f9cf6e7
- Depends on: MOD-0.37
- Estimate: 1 · Risk: low
- Why: Rules that exist only in an agent's private memory are not authoritative and drift ([ADR-0002](../../adr/0002-documentation-model.md); [endstate §15.3](endstate.md)). This tranche covers engine and universe invariants.
- Scope: the table below. "AGENTS" means the rule is already in [`AGENTS.md`](../../../AGENTS.md): verify the line and move on.
- Steps:
  1. For each row, confirm the rule against source; when false, drop it and record why in the commit body.
  2. Add the named regression test, or the `AGENTS.md` line where a test is impractical.

  | Rule | Target |
  | --- | --- |
  | A handoff farewell never includes the viewer's own netID | test `TestFarewellExcludesViewerSelf` (`pkg/system`); AGENTS §7 |
  | `TransferFrame` serializes `NetworkID.Epoch` (split then merge keeps border replicas) | explicit assertion in `pkg/universe/transfer_test.go` |
  | `RunOnLoop` closures that call `SerializeEntity` or a game scan `defer` the query close | test that a panicking closure does not leak the world lock (`pkg/universe`); analyzer later (MOD-8.11) |
  | `populateCell` keys players by the ConnID returned from `SpawnFromTransferCore` | test in `pkg/universe` (cross-host transfer fixture) |
  | `ctx.DonorIDs` is local-only; the cluster-wide donor list is `req.commands[].SrcCellID` | AGENTS line plus assertion in `pkg/universe/s7_merge_test.go` |
  | Same-host boundary handoffs notify the coordinator over MeshControl in multi-process mode | test in `pkg/universe` (obsolete after MOD-2.7; delete then) |
  | Transfer session wiring (entity, debug flags, user ID) happens in `SpawnFromTransferCore`, not an optional hook | test in `pkg/universe` |
  | Distributed reconnect goes through `ResolveSpawn(user_id)` and `SessionAnnounce`; a disconnect tombstone downgrades to grace | test in `pkg/universe` or `examples/4node-basic` |
  | A cross-cell handoff keeps the user in `activeUsers` (`RemoveTransferred` plus `touchActiveUser`) | extend `pkg/universe/cell_transfer_executor_test.go` |
  | Promotion de-stales every component from the fresh replica, including rotation | `pkg/universe/drain_pending_promotes_test.go` rotation assertion (2D/3D residual (c)) |
  | After a split several sub-cells share a direction: neighbour state is keyed by cell, never by direction (the "slice-per-direction" maps this rule was written against no longer exist) | AGENTS §7 line plus a test in `pkg/universe` |
  | A cell's `(MeshID, CellID)` is one immutable record: construct with `universe.NewCell` (`pkg/universe/cell.go:170`); read both halves with `Cell.Identity()` (`cell.go:84`), never two separate reads | AGENTS §7 line |

- Exit test: each new test fails when its guarded line is reverted (record the probe in the commit body).
- Gate: `go test ./pkg/universe ./pkg/system -count=1`; G-race; G-vet; G-test; G-md.

#### MOD-0.39 — Owner rules into tests: game, client and admin

- Status: done cb2db347
- Depends on: MOD-0.38
- Estimate: 1 · Risk: low
- Why: Second tranche of the memory-only rules: the space game, its web client and the admin SPA.
- Scope: the table below; `examples/space/internal/game/`, `examples/space/web/src/`, `web-admin/src/`.
- Steps:
  1. Confirm each rule against source; add the test or the `AGENTS.md` line.
  2. Rules already in `AGENTS.md` (positions never quantized, base-cell coordinates, no `Cell` field shadow, uniform kind component sets, the two skip sets, schema equals runtime, benchmarks capped, bun, facade only, no compatibility shims, positional command args, console tables, no browser dialogs, never hand-edit generated files, security defaults, proto renumbering, prefer the proto change, logging, no worktrees, no leftover processes): verify the line exists and move on.

  | Rule | Target |
  | --- | --- |
  | The ability pre-dispatch lock gate applies only to `TargetingLockOn`; self and skillshot modes bypass it | test in `examples/space/internal/game` |
  | Every projectile-firing ability has `ProjectileSpeed > 0` | new `TestEveryProjectileAbilityHasSpeed` in `system_ability_test.go` casting every registered ability (no assertion existed; the plan's "existing assertion" was a comment) |
  | A new `TargetingMode` must be added to `isSkillshot` in `examples/space/web/src/input.ts` | `TargetingMode` is not a wire type, so no generated enum exists: the client hand-mirrors it in `src/ui/ability-bar.ts`. A Go test parses both enums for parity, and a bun test enumerates the client enum against `isSkillshotMode` |
  | Web interpolation's previous anchor is the previous server snapshot, never the rendered position | bun test in `examples/space/web` |
  | Spawn-time config copied into components is re-applied on transfer receive (the `config set` half is obsolete: the runtime-config command was removed in b67fbb7d) | test in `examples/space/internal/game`; AGENTS §6 already covers `mmokit:"local"` |
  | Admin SPA: `apiPost` throws on non-2xx; all-host routes return `targets[]` with capitalized keys | `web-admin` unit test |
  | Smoke-test instructions go in chat, never in committed `*_SMOKE.md` files | `CLAUDE.md` line |
  | Space `GameWorld` has no `Init` lifecycle: wire stage callbacks (`SetOnTransferReceived` etc.) from `NewGameWorld` (`examples/space/internal/game/game.go:36`), never from a separate `Init()` with no caller | test in `examples/space/internal/game` that a constructed world has its transfer callback installed |

- Exit test: each new test fails when its guarded line is reverted.
- Gate: `go test ./examples/space/... -count=1`; `cd examples/space/web && bun test`; G-admin; G-ark; G-vet; G-test; G-md.

## 4. Phase 1: deletions and relocations

**Goal.** Remove what the endstate does not contain and move optional or game-specific code out of the core, so later phases rewrite less: the WASM stack, op-channel auth and op-code routing, `GrantStore`, the second tick model, unfiltered iteration helpers, test harness and internals in the facade; orderbook and pathfinding into space; chat, auth, postgres and admin HTTP to `ext/` behind seams. Recommendation §8 Phase 1; [endstate §13.2, §16](endstate.md).

**Exit criteria.** Facade under 250 exported symbols (archtest). `examples/simple`'s binary links no pgx (archtest). The `verb_death` timing test passes on the Lifecycle hook. `rg` finds no `ForEach1/2/3`, `OnTick*`, `wasm` package or op-auth `RegisterOp` in non-archive code.

**Verification gate.** G-vet, G-test, G-race, G-schema with exactly one intentional re-pin (MOD-1.2's auth ops), G-ts, G-cs, G-admin, G-pg.

**Landing notes.** Each deletion is one commit with every caller updated (no aliases). MOD-1.3 lands before MOD-1.4 so the death observer never runs on an unfiltered iteration path.

**Traps.**

- `--dump-schema` pins layout, not emission: cube3d once shipped with no Network or Spatial system and an unchanged fingerprint (archived §7.5.7). After a relocation, assert a built cell's system list, not only the schema.
- `AddSystem` registers wire types through `SystemDef.Configure` (for example `NewClickToMoveSystem` installs `HandleClient[MoveTargetMsg]`); moving a system changes the protocol only if registration moves with it (archived §6.10.6).
- Some `ForEach*` sites may rely on seeing replicas or ghosts; audit each site and use `IncludeAll()` deliberately where that is the intent (archived CE-010).
- The death observer depends on running after Network and before the removal flush (`examples/space/internal/game/verb_death.go:185,269`); a different point changes respawn and loot timing.

### Phase 1 units

#### MOD-1.1 — Delete the WASM stack

- Status: done d37251b3
- Depends on: Phase 0
- Estimate: 1.5 · Risk: med
- Why: About 1.44k production lines with one production caller, 7.4–9.2× native cost, about 1 s per load, 3 MB per instance, and an adapter that writes into replicas and ghosts it does not own ([evidence §6.7](evidence.md); archived CE-010 WASM half; WS-004 superseded; [endstate §16](endstate.md)).
- Scope: `pkg/wasmabi`, `pkg/wasmhost`, `pkg/wasmsys`, `internal/wasmctl`, `internal/wasmfixtures`, root `wasm.go`; WASM verbs registered at `mmokit.go:872-873`; caller `examples/4node-basic/main.go:93`; `component.Tint` (`pkg/component/core.go:149`); `justfile:2` (`wasm-build`) and CI steps that call it; `internal/facadetest/wasm_*` tests.
- Steps:
  1. Delete the packages, the facade wrapper, the verbs and the fixtures.
  2. Move `Tint` and its behaviour into `examples/4node-basic` as a native system, or delete it with its system if nothing reads it.
  3. Remove `wasm-build` from the justfile, CI, and G-schema's prerequisite; update `AGENTS.md` §3, §9 and `docs/architecture.md`.
  4. Re-pin `testdata/schema/4node.json` only if `Tint` leaves the wire (named re-pin).
- Exit test: `TestFourNodeBasicSystemsList` in `examples/4node-basic` (the built cell has the expected native systems); `rg -n 'wasm' --type go` returns no production hits.
- Gate: G-vet; G-test; G-race; G-schema; G-ts.

#### MOD-1.2 — Delete op-channel auth, op-code routing and `GrantStore`

- Status: done fc9ce191
- Depends on: Phase 0
- Estimate: 1 · Risk: med
- Why: Auth moved to HTTPS; the op-channel wiring, op-code service routing and the unpopulated grant store have zero non-test callers ([evidence §6.5](evidence.md); [endstate §16](endstate.md)).
- Scope: five `RegisterOp` calls in `RegisterAuthService` (`auth.go`); `handleValidateToken` and gateway subscribers; the `OpCodes` field and helper (`pkg/service/kind.go`); the op-code index in `pkg/service/router.go`; `op_codes` in `proto/meshpb/`; `pkg/cmdsys/grants.go`. Keep the HTTP handlers and request types (`pkg/services/auth/http.go:191,218,244,329`).
- Steps:
  1. Delete the op wiring and op-code routing; keep `NewOperatorIdentity` if it still has callers.
  2. Proto: delete `op_codes`, renumber from 1; `just proto`.
  3. Intentional schema re-pin (D7): `just schema-golden`, regenerate every affected SDK, G-ts, G-cs.
- Exit test: `TestAuthOverHTTPOnly` in `pkg/services/auth` (login, register, logout, change-password over HTTP still pass); schema goldens show only the removed auth ops.
- Gate: G-proto; G-schema (re-pin); G-ts; G-cs; G-pg; G-vet; G-test.

#### MOD-1.3 — Lifecycle hook for the death observer; delete the second tick model

- Status: done b4b9e8aa
- Depends on: Phase 0
- Estimate: 1.5 · Risk: med
- Why: `OnTick*` callbacks run in PreFlush after Network, so their mutations replicate a tick late; the one production user is space's death observer ([evidence §4.5, §6.2](evidence.md); [endstate §4.1](endstate.md)).
- Scope: `tick.go`, `tick_all.go` (root); `Stage.RegisterTickCallback` and its replay code (deleted by this unit); PreFlush wiring `pkg/universe/coordinator.go:2920-2933`; registration `examples/space/internal/game/factory.go:80`; `examples/space/internal/game/verb_death.go:185,269`; `doc.go:12-25`.
- Steps:
  1. Write the timing test first: the observer runs after the last game system (and after Network) and before the removal flush.
  2. Add a framework Lifecycle registration at exactly that point; move `deathObserver` to it.
  3. Delete `OnWorldTick`, `OnTick`, `OnTickEach` and the `*All` variants, `RegisterTickCallback` and its replay path.
  4. Rewrite `doc.go` to teach systems with `Query` fields; update `docs/mmokit-guide.md`.
- Exit test: `TestDeathObserverRunsAfterNetworkBeforeFlush` in `examples/space/internal/game`.
- Gate: `go test ./examples/space/... -count=1`; G-ark; G-vet; G-test; G-schema; G-md.

#### MOD-1.4 — Delete `ForEach1/2/3`, `Any` and `FindOne`

- Status: done 75124761
- Depends on: MOD-1.1, MOD-1.3
- Estimate: 1 · Risk: med
- Why: Archived CE-010 iteration half: `ForEach*` build raw filters with no Ghost or Replica exclusion, unlike `Query` ([evidence §4.5](evidence.md)).
- Scope: `pkg/universe/queries.go` and root `queries.go` (deleted by this unit); the 12 space sites: `op_bank.go:81`, `system_npc_ai.go:815,876,956`, `economy_actions.go:118`, `system_ability.go:719`, `system_docking.go:48`, `commands/poi.go:83`, `commands/world.go:629`, `entity_poi.go:107`, `entity_station.go:72`, `gameworld.go:166` (all under `examples/space/internal/game/`).
- Steps:
  1. Migrate each site to a default-filtered `Query` (or `IncludeAll()` where the audit shows replicas are intended, with a comment saying why).
  2. Delete the helpers and the facade forwarders.
- Exit test: `rg -n 'ForEach[123]|FindOne|\bAny\[' --type go` returns nothing; `go test ./examples/space/... -count=1` passes.
- Gate: G-ark; G-vet; G-test; G-race.

#### MOD-1.5 — Move orderbook and pathfinding into space

- Status: done 6197e560
- Depends on: Phase 0
- Estimate: 0.5 · Risk: low
- Why: Game code in the framework with one consumer; `OrderCount`/`GetBook` take no lock despite the facade's "thread-safe" doc ([evidence §6.7](evidence.md); [endstate §16](endstate.md)).
- Scope: `pkg/orderbook`, `pkg/pathfinding`; the facade's order-book aliases (deleted by this unit); space importers.
- Steps:
  1. Move both packages under `examples/space/internal/`; delete the facade aliases.
  2. Fix the locking doc or add the lock.
  3. Record that `NavProvider` stays in the roadmap register (§14).
- Exit test: `rg -n 'pkg/orderbook|pkg/pathfinding' --type go` returns nothing; space tests pass.
- Gate: `go test ./examples/space/... -count=1`; G-ark; G-vet; G-test.

#### MOD-1.6 — Chat to `ext/chat`

- Status: done 0e06f041
- Depends on: Phase 0
- Estimate: 1 · Risk: med
- Why: 5,367 lines in the framework used by one example, plus a production file importing `testing` ([evidence §6.5](evidence.md); [endstate §16](endstate.md)).
- Scope: `pkg/services/chat` (including `testing.go`), moved to `ext/chat` by this unit; the facade's chat wiring, root `chat.go` (deleted by this unit); `examples/4node-basic/main.go:39`.
- Steps:
  1. Move to `ext/chat`; the facade loses chat; `examples/4node-basic` imports `ext/chat` (allowed: `ext/` is an optional module of the framework, not `pkg/`).
  2. Move `testing.go` helpers into a `_test` package or `mmotest`.
  3. Console chat moderation stays broken by design until MOD-10.5 (archived CE-006 residual).
- Exit test: chat tests pass from `ext/chat`; `TestChatRoundTrip` in `examples/4node-basic`.
- Gate: `go test ./ext/chat/... ./examples/4node-basic -count=1`; G-pg; G-schema; G-vet; G-test.

#### MOD-1.7 — Auth, postgres persistence and admin HTTP to `ext/`

- Status: done 7bb001ac
- Depends on: MOD-1.6
- Estimate: 1.5 · Risk: med
- Why: Minimal games must link nothing optional ([endstate §16](endstate.md) "Minimal games link nothing optional"); the seams exist (`auth.Resolver`, persistence interfaces).
- Scope: `pkg/services/auth` → `ext/auth`; postgres implementations in `pkg/persist` → `ext/postgres` (interfaces stay in core); `pkg/admin` HTTP plus `web-admin` embedding → `ext/admin`; facade `PostgresStore` → a wiring subpackage, not unexported ([evidence §6.2](evidence.md)).
- Steps:
  1. Move packages, keep the interfaces in core, update imports in every example.
  2. Archtest `TestSimpleLinksNoPgx` in `internal/archtest` (`go list -deps ./examples/simple` contains no `github.com/jackc/pgx`).
  3. Update `AGENTS.md` §3, §8, §9 paths and the justfile recipes that name moved directories.
- Exit test: `TestSimpleLinksNoPgx` in `internal/archtest`.
- Gate: G-pg; G-admin (with `just admin-build`); G-schema; G-vet; G-test; G-md.

#### MOD-1.8 — Harness to `mmotest`; delete escape hatches

- Status: done b6c382ca
- Depends on: MOD-0.5
- Estimate: 1 · Risk: low
- Why: Test harness lives in the facade (36 test uses), and zero-use escape hatches remain ([evidence §6.2](evidence.md)).
- Scope: `Harness*` and `WireSystem` (`mmokit.go`, deleted by this unit); the `Process.Harness*` block in `pkg/universe/coordinator.go` (moved to `pkg/universe/harness.go` by this unit); `raw.go`; `WorldBase` (`mmokit.go`); `Player.GetComponent`/`HasComponent` (`player.go`).
- Steps:
  1. Move `Harness*` and `WireSystem` into `mmotest`; update the 36 test call sites.
  2. Delete `raw.go`, `WorldBase`, the player component accessors. `NewQuery` stays: since MOD-1.4 it is how cold paths outside systems run a filtered query, and MOD-8.24 deletes it once those sites have `ColOf[T]` or system `Query` fields.
- Exit test: `rg -n 'mmokit\.Harness|mmokit\.WireSystem|RawWorld|WorldBase' --type go` returns nothing.
- Gate: G-vet; G-test.

#### MOD-1.9 — Trim re-exported internals; facade symbol archtest

- Status: done 99fec2bc
- Depends on: MOD-1.1, MOD-1.2, MOD-1.5, MOD-1.6, MOD-1.7, MOD-1.8
- Estimate: 1 · Risk: low
- Why: The facade exports about 390 identifiers including framework internals ([evidence §4.5](evidence.md); [endstate §13.2](endstate.md)).
- Scope: facade re-exports `Bridge`, `NoopBridge`, `TransferFrame`, `Marshal/UnmarshalTransferFrame`, `BoundarySystem`, `GameLoop`, `Console`, `ComponentSlice`, metrics snapshot types (`mmokit.go`).
- Steps:
  1. Remove each re-export with no game-facing caller; move composition-root needs into the wiring subpackage.
  2. `TestFacadeExportCount` in `internal/archtest`: fewer than 250 exported symbols (`go doc -short .` count); MOD-8.24 lowers it to 130.
- Exit test: `TestFacadeExportCount` in `internal/archtest`.
- Gate: G-vet; G-test; G-schema.

## 5. Phase 2: single data path

**Goal.** One topology and message path: the `all` preset runs its roles over an in-memory `mesh.Transport` carrying the same meshpb messages as distributed mode, so the in-process bridges, standalone branches and dual notify paths are deleted. Topology becomes an immutable snapshot published through `atomic.Pointer`. Tests drive time through an injected clock. Recommendation §8 Phase 2; [endstate §3, §10.3, §15.3](endstate.md).

**Exit criteria.** One topology code path in `all` and `4node`; zero direct `Cells` readers (archtest); sleep-driven distributed tests converted; a suite wall-time budget gates CI.

**Verification gate.** s7 split/merge/migrate tests, `examples/4node-basic` e2e, G-race, G-schema byte-identical, the suite wall-time budget, CI matrix over `--inproc-transport=mesh` and `direct` until MOD-2.7.

**Landing notes.** `--inproc-transport=mesh` or `direct` exists only inside this phase; MOD-2.7 deletes `direct` and the bridges in one commit.

**Traps.**

- Under `--inproc-transport=direct` the `all` preset assigns no `Host.Network`, so its MeshData paths are untested there; under `mesh` (MOD-2.4) it gets an in-memory self link. For gRPC MeshData use `newDistributedFixture` or raw `NewHostNetwork` pairs (archived §6.8.4).
- The peer ID and the cluster secret are separate; attach the ID even with no secret, or the service bus goes silent. Do not stamp per-frame identity in the send path (archived §6.8.4).
- Convergence tests need deadlines with measured margin, not fixed poll counts (archived §6.7 item 2: a 480 ms budget against 397–698 ms convergence); the injected clock replaces them.
- Same-host handoff notify and distributed reconnect bugs came from the dual paths (MOD-0.38 rows); their tests must pass on the in-memory transport before the bridges go.

### Phase 2 units

#### MOD-2.1 — Injected cluster clock and tick driver

- Status: done 3c2e4cfe
- Depends on: Phase 1
- Estimate: 1.5 · Risk: med
- Why: 60 `time.Sleep` calls in tests and 18 "flak" commits; `TestE2EMeshSplitMergeWithBotTraffic` takes 31 s ([evidence §6.1](evidence.md); [endstate §15.3](endstate.md)).
- Scope: `ClusterClock.SetNowFn` (`pkg/universe/cluster_clock.go:50`); `GameLoop` seams `newTickSource` and `now` (`pkg/engine/loop.go:148-149`); `pkg/universe/cluster_fixture_test.go`.
- Steps:
  1. A test clock and tick driver that advance every cell loop and the cluster clock deterministically.
  2. Wire it into the cluster fixtures behind an option.
- Exit test: `TestDrivenClockAdvancesAllCells` in `pkg/universe`.
- Gate: G-race; G-vet; G-test.

#### MOD-2.2 — Convert sleep-driven tests; suite wall-time budget

- Status: done 96e648ee
- Depends on: MOD-2.1
- Estimate: 2 · Risk: med
- Why: Same as MOD-2.1; archived §6.7 race-inventory residual (executor serialize timeout under parallel package runs).
- Scope: every `time.Sleep` in `pkg/universe` and `examples/4node-basic` tests (`rg -n 'time.Sleep' -g '*_test.go'`).
- Steps:
  1. Convert each to the driven clock; keep real-time e2e coverage only where it tests real time.
  2. Un-quarantine the executor serialize test when it passes driven.
  3. CI: fail the `go` job when the suite exceeds a wall-time budget set at 1.5× the measured post-conversion time.
- Exit test: `rg -c 'time.Sleep' -g '*_test.go' pkg/universe` falls to the documented real-time remainder; the budget step exists in `ci.yml`.
- Gate: G-race; G-vet; G-test.

#### MOD-2.3 — `mesh.Transport` with an in-memory implementation

- Status: done 539748c4
- Depends on: MOD-2.1
- Estimate: 2 · Risk: med
- Why: The dual in-process and distributed paths caused a class of mode-specific bugs ([endstate §3](endstate.md)).
- Scope: new `internal/mesh` (interface, in-memory transport); existing gRPC MeshData in `pkg/universe/host_network.go`.
- Steps:
  1. Define `mesh.Transport` over meshpb messages; adapt the gRPC path to it.
  2. Implement the in-memory transport with the same ordering and backpressure semantics.
  3. Add `--inproc-transport=mesh|direct` (default `direct`) and a CI matrix leg for `mesh`.
- Exit test: `TestInMemoryTransportMatchesGRPCSemantics` in `internal/mesh`.
- Gate: G-race; G-vet; G-test.

#### MOD-2.4 — Cell-to-cell traffic over the transport in `all`

- Status: done 42c55f02
- Depends on: MOD-2.3
- Estimate: 2 · Risk: high · concurrency
- Why: `cellBridge` delivers directly into `coord.Cells` (`pkg/universe/cell_bridge_impl.go:397,412,448,470`) instead of the mesh path distributed mode uses.
- Scope: `pkg/universe/cell_bridge_impl.go` (spawn transfer, action, respawn, handoff, handoff accepted); `pkg/universe/loopback_bridge.go`; `ensureBorderDispatcher`.
- Steps:
  1. Under `mesh`, every cell-to-cell send goes through `mesh.Transport`.
  2. Run s7 split/merge/migrate and the handoff regressions on both modes.
- Exit test: s7 tests and `TestFarewellExcludesViewerSelf` pass with `--inproc-transport=mesh`.
- Gate: G-race; G-vet; G-test.

#### MOD-2.5a — Gateway-to-host data over the transport in every mode

- Status: done 88de47be
- Depends on: MOD-2.4
- Estimate: 1.5 · Risk: high · concurrency
- Why: The embedded gateway writes assignments and disconnects straight into cell inboxes and drains WebSockets through a different pump from the standalone gateway ([endstate §3](endstate.md)). MOD-2.5 was split on 2026-12-01 ([note](notes/2026-12-01-mod-2.5-control-carrier.md)).
- Scope: `pkg/universe/gateway.go` data paths (`dispatchPlayerAssignment`, `isLocalShortcut`, `sendToCell` and the gateway's retained queue, the `hostNetwork == nil` pump fork, disconnect delivery); `routeInboundFrame`'s `ClientDisconnect` delivery (`pkg/universe/host_network.go`); the gateway's topology reads.
- Steps:
  1. In `all`, the gateway gets its own in-memory transport endpoint under its own peer ID, and the local host a `VirtualConnManager`; assignments, client frames and disconnects travel as `MeshFrame`s whatever `--inproc-transport` says. Disconnects deliver through `deliverFromMesh`.
  2. Add the `hostView` interface (`HostForCell`, `CellAtPosition`) the gateway reads instead of `Control` or the PeerList snapshot; MOD-2.6a's `topo.Snapshot` implements it.
  3. Keep in-process peers out of `reconcileRemotePeers` and `applyPeerList`; audit connID keying in `notifyPlayerMigrated`, `setPlayerNode` and `removePlayerNode` under a VCM; make `DispatchCellRoutedOp` find usernames by VCM connID.
- Exit test: `TestChatRoundTrip` and `all` variants (both `--inproc-transport` values) of the reconnect, duplicate-login and MOD-0.38 rows pass.
- Gate: G-race; G-schema; G-vet; G-test.

#### MOD-2.5b — Gateway control traffic over MeshControl in every mode; delete the gateway's standalone branches

- Status: done 4324a7c4
- Depends on: MOD-2.5a
- Estimate: 1 · Risk: high · concurrency
- Why: The remaining `g.coord == nil`/`!= nil` branches in the gateway (the duplicate-login check, reconnect override, `PlayerRouter`, session announce and route cleanup) encode the two modes for control traffic. The owner chose MeshControl over an in-memory gRPC connection for in-process roles ([note](notes/2026-12-01-mod-2.5-control-carrier.md)). The host half moved to MOD-2.5c on 2026-12-02.
- Scope: `pkg/universe/gateway.go` control paths (spawn resolution, duplicate-login check, `SessionAnnounce` and the tombstone, `PlayerRouter`, `registerAuthenticatedSession`); `pkg/universe/spawn_resolver.go`; MeshControl server and gateway client setup for `all` and `coordinator,gateway`.
- Steps:
  1. A process with the coordinator and gateway roles serves MeshControl on a `bufconn` listener beside any TCP one, from one `grpc.Server` with the same credentials and secret interceptor; its gateway runs `meshGatewayClient` against it under its own ID, which only that listener admits.
  2. Delete the remaining `g.coord` branches, `Gateway.coord` and `PlayerRouter`; the gateway reads topology only through `peerListHostView`.
- Exit test: `rg -n 'g\.coord' pkg/universe/gateway.go` finds nothing; `TestAllPresetGatewayRunsMeshControl` and the reconnect and `all`-preset tests pass under both `--inproc-transport` values.
- Gate: G-race; G-schema; G-vet; G-test.

#### MOD-2.6a — Topology snapshots and one writer lock

- Status: done afd0a38d
- Depends on: MOD-2.5b
- Estimate: 2 · Risk: high · concurrency
- Why: Loops read topology lock-free and allocation-free from an `atomic.Pointer` snapshot ([endstate §10.3](endstate.md)); finishes archived CE-008 teardown gap (d). MOD-0.18 found that `Control.Topology` had two writer locks: `rebuildTopologyForCell` wrote it under `Control.mu`, which `ControlPlane` documents as its guard, but the split and merge commit steps wrote it under `Process.mu` only, and `computeRewireDirectivesLocked` read it under `Process.mu` only. MOD-2.6 was split into 2.6a and 2.6b on 2026-12-02 at the diff-size limit.
- Scope: new `internal/topo` (`CellID`, `Snapshot`, `View`); `ControlPlane`'s topology writers and readers; `cellBridge.CellOwnerAtPos`; the gateway's `peerListHostView`.
- Steps:
  1. Publish `topo.Snapshot` (version, cells keyed by packed `uint64`, owner, one neighbor slice per direction) through `atomic.Pointer` on every topology change, built complete before the swap.
  2. Make `Control.mu` the one topology writer lock: split, merge and migrate commits take it inside `Process.mu` (the `AGENTS.md` §7 order), and every write goes through one publish path under it.
  3. Move the topology readers (`OwnerOf`, `HostForCellID`, `AllOwnedCells`, `computeRewireDirectivesLocked`, neighbor wiring, `CellOwnerAtPos`) and the gateway's `hostView` onto snapshots; update `AGENTS.md` §7 where topology reads no longer lock.
- Exit test: `TestTopologySnapshotReadsAllocateNothing` in `internal/topo`; `TestTopologySnapshotConsistentDuringSplitMerge` in `pkg/universe`.
- Gate: G-race; G-vet; G-test; G-md.

#### MOD-2.6b — Local cell registry; unexport the maps

- Status: done 9d9ec3a5
- Depends on: MOD-2.6a
- Estimate: 1.5 · Risk: med · concurrency
- Why: Finishes MOD-0.17/0.18: 100 direct reads of `Process.Cells`/`CellOwner` in 21 non-test `pkg/universe` files (and more in tests) still reach the maps rather than a registry ([endstate §10.3](endstate.md)).
- Scope: `Process.Cells`/`CellOwner` (`pkg/universe/coordinator.go`); `Process.CellsSnapshot()` from MOD-0.17; the dead `Bridge.CellOwner`; every direct reader.
- Steps:
  1. A local `*Cell` registry (`pkg/universe/cell_registry.go`) owns the unexported `cells`/`cellOwner` maps; migrate every reader; delete `CellsSnapshot` and `Bridge.CellOwner`.
  2. Archtest `TestNoDirectCellsReaders` in `internal/archtest`: outside `cell_registry.go` no non-test Go file touches `.cells`/`.cellOwner`, and outside `control_plane.go` nothing touches `.cellToHostMap` or `.topo`.
- Exit test: `TestNoDirectCellsReaders` in `internal/archtest`.
- Gate: G-race; G-vet; G-test; G-md.

#### MOD-2.5c — In-process host control over MeshControl; delete the host-ops pair

- Status: done a0ab4374
- Depends on: MOD-2.6b
- Estimate: 1.5 · Risk: high · concurrency
- Why: `localHostOps`/`remoteHostOps` (`pkg/universe/host_ops.go`) are the last mode pair for coordinator-to-host control. Running an in-process host on MeshControl collides with the coordinator's shared state today, so MOD-2.5b left it here: a host's `applyPeerList` overwrites `Control.cellToHostMap` and disconnects in-memory links; `CoordTimeSync` would make the coordinator's clock observe itself; `NetidRange` resets the shared allocator; setting `Process.controlClient` flips about ten branches into remote-host mode. And `releaseCellOnNode` differs from `localHostOps.ReleaseCell`: it looks the cell up in the local cell registry (`Process.hosted`, MOD-2.6b), which a split commit has already cleared (the parent's loop would never stop, yet the release acks success) and which an in-process migrate has already pointed at the destination's cell.
- Scope: `pkg/universe/host_ops.go`; `releaseCellOnNode` and `renameCellOnNode`; `meshControlClient` and its `applyPeerList`, `CoordTimeSync` and `NetidRange` handling; the coordinator's sends to a host that shares its Process.
- Steps:
  1. Bind host control to a `*Host` rather than `Process.controlClient`, and have a host's PeerList write its own `topo` view (MOD-2.6a) instead of the coordinator's map.
  2. The coordinator sends no `CoordTimeSync` or `NetidRange` to a host whose clock and allocator are its own.
  3. `releaseCellOnNode` resolves the cell through its host and removes it from the registry only while the entry still points at that cell (a compare-and-remove in `cell_registry.go`, the only file `TestNoDirectCellsReaders` lets touch the maps); then `CellRelease`/`CellRename` with `HostOpAck` serve every mode and the host-ops pair is deleted.
- Exit test: a split and an in-process migrate in `all` under both `--inproc-transport` values stop exactly the released cell's loop (none left running, none stopped wrongly); `rg -n 'localHostOps|remoteHostOps' --type go` finds nothing.
- Gate: G-race; G-schema; G-vet; G-test.

#### MOD-2.7 — Delete the bridges, `direct` mode and `always-proxy`

- Status: done c58dbd9a
- Depends on: MOD-2.5c
- Estimate: 1.5 · Risk: med
- Why: Strangler deletion commit for Phase 2 ([endstate §3](endstate.md) deleted list); archived §6.7 `ensureBorderDispatcher` race becomes obsolete.
- Scope: `cellBridge`, `grpc_bridge.go`, `loopback_bridge.go`; `buildRemoteHost`/`buildStandaloneGateway` (`pkg/universe/coordinator.go`); `notifyPlayerMigrated` local-versus-MeshControl pair (`pkg/universe/coordinator.go`); `--gateway-mode=always-proxy` (`pkg/universe/bootstrap.go`, `grpc_bridge.go`, `ext/admin/view.go`); `--inproc-transport`.
- Steps:
  1. Delete all of it; re-home the always-proxy tests on the in-memory transport.
  2. Delete the same-host-notify test from MOD-0.38 (its path is gone).
  3. Update `docs/architecture.md` and `AGENTS.md` §3.
  4. Refuse at startup a process with the host role but no coordinator that also has the gateway role (`host,gateway`): since MOD-2.5c its commits' releases need a control stream it does not have.
- Exit test: `rg -n 'cellBridge|loopbackBridge|always-proxy|buildStandaloneGateway' --type go` returns nothing; s7 and 4node e2e pass.
- Gate: G-race; G-schema; G-admin; G-vet; G-test; G-md.

#### MOD-2.8 — Cell transfers over MeshControl and the mesh in every mode

- Status: done 55d063d0
- Depends on: MOD-2.7
- Estimate: 1.5 · Risk: high · concurrency
- Why: After MOD-2.7 the cell-transfer executor is the last in-process shortcut: in an `all` process the dispatcher calls local executors directly for dispatch, commit and abort (`cellTransferDispatcherImpl`, `pkg/universe/cell_transfer_executor.go:1235`), `reportReady` (`:1186`) calls the orchestrator directly, and `shipToDestination` (`:376`) hands the payload to the destination executor's `Receive`. Distributed mode sends the same steps as `CellTransfer` messages over MeshControl and payloads over the mesh, so split, merge and migrate in `all` do not exercise the distributed path ([endstate §3](endstate.md)). Local service-bus delivery is the other in-process path. Added by the owner on 2026-12-02 so that Phase 2 closes with one message path.
- Scope: `cellTransferDispatcherImpl`; `cellTransferExecutor.reportReady` and `shipToDestination`; `Process.localHostExecutor` and its callers; local service-bus delivery.
- Steps:
  1. Dispatch, commit and abort reach every host's executor over its MeshControl stream, in-process hosts included; readiness returns as `CellTransferReady` over the same stream.
  2. Transfer payloads travel over the mesh transport, through the host's self link when the destination is the same host.
  3. Service-bus events to the process's own roles use the same delivery path as to remote ones, or the unit records why the endstate allows local delivery.
- Exit test: `rg -n 'localHostExecutor' --type go` finds nothing; s7 split, merge and migrate, the executor tests and the 4node e2e pass in `all` and distributed fixtures.
- Gate: G-race; G-schema; G-vet; G-test.

## 6. Phase 3: durable transport and loop

**Goal.** Nothing blocks a cell loop and control traffic is never dropped; the loop runs on the rational clock with a locked-thread timer and time dilation; the gateway is event-driven; one cluster topic bus carries fan-out so chat works across gateways; configuration splits into game and deploy halves with no flag parsing in library code; logging moves to `slog`. Recommendation §8 Phase 3; addendum 1 items 1 and 4; [endstate §4.2, §4.4, §4.5, §4.8, §6.11, §8](endstate.md).

**Exit criteria.** No send API can block a cell loop (forced-overflow test shows zero control loss). Exact 30, 60 and 120 Hz schedule on the rational clock and `tick_rate_hz` reports the effective rate. Overrun produces dilation, never catch-up. Chat works across two gateways.

**Verification gate.** Byte-identical wire goldens (G-schema) except MOD-3.7's named meshpb change, `pkg/system/lossy_link_test.go`, 4node e2e, G-race, the forced-overflow test, `TestIngress_SustainedLoadBoundedAndRecovers`.

**Landing notes.** MOD-3.1 changed the cluster tick, tick time and producer stamps in one commit; since MOD-3.3 they all come from `Engine.StepSlot` and `StepTimeMs`. MOD-3.4 replaces MOD-0.22's stopgap queues in the same commit that introduces the classes.

**Traps.**

- The step slot (`Engine.StepSlot`), its time (`StepTimeMs`) and `producedAtMs` are one grid; change them together or the client interpolator sees jitter across a handoff (archived CE-008; [ADR-0003](../../adr/0003-rational-cluster-clock.md) rule 4).
- "Not started" is not "stopped" for `RunOnLoop` (archived CE-008); `ErrCellStopped` applies only after a stop.
- Flag defaults never reach tests because of `universe.New`'s `!flag.Parsed()` guard; defaults must be zero-value fallbacks in `New()` (archived §6.8.4).
- Do not panic in encoder guards on the tick goroutine (archived §6.8.4).
- `TestIngress_SustainedLoadBoundedAndRecovers` must stay green through the queue rewrite (archived §6.7 gate 7).
- Moving sealing off the loop: nonce uniqueness must be structural with a single owner; never reuse the reliable sequence number as a nonce (archived §6.9.4).

### Phase 3 units

#### MOD-3.1 — Rational cluster clock in the engine

- Status: done 33e66d3b
- Depends on: Phase 2, MOD-0.33
- Estimate: 2 · Risk: high
- Why: Archived CE-008 residuals (whole-millisecond period, effective rate, space `TickRate` literal); ADR-0003; [endstate §4.2](endstate.md).
- Scope: `pkg/engine/tick_schedule.go`; `pkg/universe/cluster_clock.go:81-189` (`ClusterTick` at `:115`, `TickTime` at `:141`); producer stamp sites `pkg/system/replication.go:845-858`, `pkg/universe/border_replication.go:192-203`; `ServerConfig.TickRate`; `examples/space/internal/game/game.go:290,292,303`.
- Steps:
  1. Cluster clock in integer nanoseconds; `tickSchedule` holds the rational rate; the slot index is computed from the clock with `pkg/engine/slotclock`.
  2. `ClusterTick`, `TickTime` and the producer stamp derive from the slot grid in one change; v2 `producedAtMs` stays milliseconds, computed exactly from slot time.
  3. `ServerConfig.TickRate` and `tick_rate_hz` report the effective rate.
  4. Space respawn grace and persist flush use the effective period, not `TickRate` as ticks per second.
- Exit test: `TestTickSchedule_Exact60And120Hz` in `pkg/engine`; `TestStampGridMatchesSlotGrid` in `pkg/universe`; goldens byte-identical at 20 Hz.
- Gate: G-race; G-schema; G-ts; G-vet; G-test.

#### MOD-3.2 — Locked-thread nanosleep timer in the cell loop

- Status: done 36c5dcb4
- Depends on: MOD-3.1
- Estimate: 1.5 · Risk: med
- Why: `time.NewTicker` (the loop's `newTickSource` in `pkg/engine/loop.go` before this unit) wakes about 0.6 ms late at p50, 7–8% of a 120 Hz budget ([evidence §5.3](evidence.md); addendum 1 item 4).
- Scope: `pkg/engine/loop.go:148` (`newTickSource`); `pkg/engine/slotclock` timer.
- Steps:
  1. Each cell loop locks its OS thread and sleeps to the next slot boundary with the MOD-0.33 timer; fixed `dt = den/num`.
  2. Keep the injected tick source for tests.
- Exit test: `TestGameLoopUsesSlotTimer` in `pkg/engine`; G-bench `BenchmarkSlotTimerLateness` p99 under 5% of the period at 120 Hz (advisory on WSL2).
- Gate: G-bench `BenchmarkSlotTimerLateness` `./pkg/engine/slotclock`; G-race; G-vet; G-test.

#### MOD-3.3 — Overrun as time dilation; `ErrCellStopped`

- Status: done 35560e8e
- Depends on: MOD-3.2
- Estimate: 2 · Risk: high · concurrency
- Why: Archived CE-008 residuals (no overrun policy; `DispatchCellRoutedOp` leaves a promise unsettled when the cell stops); [endstate §4.5](endstate.md).
- Scope: `pkg/engine/loop.go` tick scheduling; `pkg/engine/run_on_loop.go:181`; `DispatchCellRoutedOp` and `SubmitLoopJob` in `pkg/universe`.
- Steps:
  1. An overrunning step runs its next step at the next free slot; missed slots are not simulated; each step is stamped with the slot it started in.
  2. Dilation factor (steps run ÷ slots elapsed, sliding window) as a per-cell metric; a configured floor marks the cell overloaded.
  3. Outstanding op and `RunOnLoop` jobs fail with typed `ErrCellStopped` when a started cell stops or merges away.
  4. Resolve the dilation/commit-slot question ([endstate §18](endstate.md)): the first step at or after the commit slot is authoritative; amend the endstate and ADR-0003.
- Exit test: `TestOverrunDilatesWithoutCatchUp` in `pkg/engine`; `TestCellRoutedOpFailsWithErrCellStopped` in `pkg/universe`.
- Gate: G-race; G-vet; G-test; G-md.

#### MOD-3.4 — Two message classes with retained control queues

- Status: open
- Depends on: Phase 2
- Estimate: 2 · Risk: high · concurrency
- Why: [endstate §4.4](endstate.md): lossy per-tick traffic is latest-wins; control traffic is never dropped and is retried idempotently. Replaces MOD-0.22's stopgap; archived CE-008 teardown gap (a).
- Scope: MOD-0.22's retained queues; `mesh.Transport` send paths; handoff and transfer senders (`pkg/universe/handoff_driver.go:567,683`).
- Steps:
  1. Classify every inter-cell and host-gateway message as lossy or control.
  2. Lossy: bounded, a newer frame replaces an unsent older one. Control: per-destination retained queue retried each tick in PostFlush, epoch-fenced, with a high-water alarm.
  3. Queue overflow never disconnects a peer.
- Exit test: `TestForcedOverflowLosesNoControlMessage` in `pkg/universe`.
- Gate: `go test ./pkg/universe -run 'ForcedOverflow|Ingress' -count=1`; G-race; G-vet; G-test.

#### MOD-3.5 — Asynchronous `SendReliable`; receipts off the receiver goroutine

- Status: open
- Depends on: MOD-3.4
- Estimate: 1.5 · Risk: high · concurrency
- Why: `SendReliable` blocks a cell loop up to 250 ms (`internal/mesh/transport.go:58`, `internal/mesh/peers.go:301`); a receipt's ordered send runs on the gateway's peer receiver goroutine, stalling all inbound frames from that host ([evidence §3.5](evidence.md)).
- Scope: `internal/mesh/peers.go:301-333` (`SendReliable`); `pkg/universe/host_network.go:406-421`.
- Steps:
  1. `SendReliable` enqueues and reports completion through the cell inbox.
  2. Receipts go to a sender goroutine, never the receiver.
- Exit test: `TestSendReliableNeverBlocksLoop` and `TestFullHostQueueDoesNotStallInbound` in `pkg/universe`.
- Gate: G-race; G-vet; G-test.

#### MOD-3.6 — Single-copy frame envelope

- Status: open
- Depends on: Phase 2
- Estimate: 1 · Risk: low
- Why: Each per-viewer frame body is copied three times with four allocations: the writer's `wireData` copy, then three inside the envelope (the boxed `*WorldDelta`, the `ReflectMarshal` buffer and the typed-event frame). That is about 1.7 ms and 8.2 MB per tick at 100 viewers ([evidence §3.2](evidence.md); allocation breakdown corrected in [`evidence-2026-11-25.md`](evidence-2026-11-25.md) §3).
- Scope: `pkg/system/frame_writer.go:126-127`; `pkg/universe/reflect_marshal.go:186`; `pkg/universe/typed_event_frame.go:12-18`; `mmokit.go:1158`.
- Steps:
  1. Write the body once into a buffer with header headroom; drop the intermediate copies.
  2. Lower the MOD-0.4 ratchets to the new counts.
- Exit test: `BenchmarkEnvelope` shows 1 alloc per frame; `BenchmarkRepl` allocs/tick drop by at least V (the `wireData` copy, which `BenchmarkEnvelope` does not cover); wire bytes unchanged (G-schema, `pkg/system` frame goldens).
- Gate: G-bench `BenchmarkEnvelope` `.`; G-bench `BenchmarkRepl` `./pkg/system`; G-schema; G-vet; G-test.

#### MOD-3.7 — `GatewayBatch`, batched receipts, interned peer IDs

- Status: open
- Depends on: MOD-3.5
- Estimate: 2 · Risk: med
- Why: One gRPC message plus a receipt per viewer per tick, with repeated string IDs and a timer per send ([evidence §3.5](evidence.md); [endstate §6.11](endstate.md)).
- Scope: `pkg/universe/virtual_conn_manager.go:287-324`; `pkg/universe/host_network.go:420`; `proto/meshpb/` (new `GatewayBatch`, batched receipt; named meshpb change, D7).
- Steps:
  1. One `GatewayBatch{tick, [(connID, frame)]}` per gateway per tick and one batched receipt back; peers interned as `uint16`.
  2. Lossy batches are latest-wins (MOD-3.4).
- Exit test: `TestGatewayBatchOnePerGatewayPerTick` in `pkg/universe`; `BenchmarkGatewayFanout` allocs per frame fall.
- Gate: G-proto; G-bench `BenchmarkGatewayFanout` `./pkg/universe`; G-race; G-vet; G-test.

#### MOD-3.8 — Event-driven gateway and ops router

- Status: open
- Depends on: MOD-3.7
- Estimate: 1.5 · Risk: med · concurrency
- Why: A 1 ms ticker per connection (`pkg/universe/gateway.go:699`), a 5 ms ops poll (`pkg/ops/router.go:126`), and `ActiveConnIDs` allocating on every poll (`pkg/net/server.go:186-193`) ([evidence §3.5](evidence.md); [endstate §8](endstate.md)).
- Scope: those three sites.
- Steps:
  1. Read pumps push into per-CPU MPSC queues; sessions in an immutable snapshot map.
  2. Delete both tickers and the per-poll allocation.
  3. Add an idle-CPU metric to `BenchmarkGatewayFanout` (process CPU time over a window with connected viewers and no frames; the MOD-0.3 version reports none) and record it before and after.
- Exit test: `TestGatewayHasNoPerConnTicker` (no ticker goroutines per connection) in `pkg/universe`; `BenchmarkGatewayFanout` idle CPU drops, and its allocs/frame loses the wall-time term from the per-millisecond `lookupSession` snapshot (`evidence-2026-11-25.md` §4.2).
- Gate: G-race; G-vet; G-test.

#### MOD-3.9 — Cluster topic bus; chat across gateways

- Status: open
- Depends on: MOD-1.6, Phase 2
- Estimate: 2 · Risk: med
- Why: Chat fans out over gateway-local connection maps (`ext/chat/fanout.go:14`) and `SessionEnterEvent` is process-local (`pkg/universe/gateway.go:377`); the unused cross-process bus is the natural transport ([endstate §3](endstate.md) "Cluster topic bus").
- Scope: `pkg/service/bus_remote.go`, `pkg/universe/service_event_dispatch.go`; the three MeshControl fan-out channels `LogBatch`, `AdminTopicEvent`, `ServiceEvent`; `ext/chat`.
- Steps:
  1. Slim the bus into the one cluster topic transport; fold the three fan-out channels into it.
  2. Merge `service.Bus` and `admin.TopicBus` only where drop and buffering policies match; document what stays separate.
  3. Chat presence and fan-out ride the bus; register auth and chat as gateway plugins.
- Exit test: `TestChatAcrossTwoGateways` in `examples/4node-basic` (or `ext/chat` with two gateways on the in-memory transport).
- Gate: G-race; G-pg; G-vet; G-test.

#### MOD-3.10 — `GameConfig` and `DeployConfig`; no `flag.Parse` in libraries

- Status: open
- Depends on: Phase 2
- Estimate: 2 · Risk: med
- Why: The 54-field `Config` (`pkg/universe/coordinator.go:48`) mixes game and deployment; `universe.New` calls `flag.Parse` (`:860-863`) ([endstate §4.8](endstate.md)).
- Scope: `pkg/universe/coordinator.go:48-424`, `:855-869`; `pkg/universe/bootstrap.go` flag registration; every example `main.go`. `Config.TickDriver` (MOD-2.1) is a test seam, not game or deploy configuration: move it to a non-config setter or `mmotest`.
- Steps:
  1. Split into `GameConfig` and `DeployConfig`; bind flags only in `main` through `server.BindFlags(&deploy)`.
  2. Defaults are zero-value fallbacks in the constructor (trap).
  3. Update every example and `docs/mmokit-guide.md`.
- Exit test: `TestNewDoesNotParseFlags` and `TestZeroConfigDefaults` in `pkg/universe`.
- Gate: G-schema; G-vet; G-test; G-md.

#### MOD-3.11 — `slog` in the framework

- Status: open
- Depends on: MOD-3.10
- Estimate: 1.5 · Risk: low
- Why: `logger.Log` takes an `RWMutex` read lock and reads the enabled and filter maps and the hook slice on every call, disabled categories included, then formats with `fmt.Sprintf` before applying the per-category regex filter and writes unstructured `log.Printf` lines (`pkg/logger/logger.go:255-266`) ([endstate §4.7, §12](endstate.md)).
- Scope: `pkg/logger`; framework call sites under `pkg/` (the 632 call-site count includes examples).
- Steps:
  1. Categories become `slog` attributes with level gating before formatting; JSON handler by default, text in development.
  2. Migrate framework call sites; keep console category filtering.
- Exit test: `TestDisabledLevelDoesNotFormat` (zero allocs for a disabled call) in `pkg/logger`.
- Gate: G-vet; G-test.

#### MOD-3.12 — `slog` in the examples

- Status: open
- Depends on: MOD-3.11
- Estimate: 1 · Risk: low
- Why: Finish the migration; examples keep their categories (`examples/space/internal/game/logcat.go`).
- Scope: example call sites.
- Steps:
  1. Migrate; delete the old logger API at zero callers.
- Exit test: `rg -n 'Log\.Log\(' --type go` returns nothing.
- Gate: G-ark; G-vet; G-test.

#### MOD-3.13 — Host sizing guidance and the staggering measurement

- Status: open
- Depends on: MOD-3.3, MOD-0.3
- Estimate: 1 · Risk: low
- Why: Stop-the-world couples every cell in a process under saturation, so hosts own a small group of cells with headroom (addendum 1 item 4; [evidence §5.11](evidence.md); [endstate §3, §18](endstate.md) tick staggering).
- Scope: `BenchmarkHost32Cells` (MOD-0.3); `docs/architecture.md` deployment section.
- Steps:
  1. Measure no-stagger against staggered tick phases with per-cell pool caps; record in a dated evidence file.
  2. Document cells-per-process sizing, `GOMEMLIMIT`/`GOGC` and headroom as current behavior; record the staggering answer in the endstate.
- Exit test: the measurement exists in the evidence file; endstate §18 staggering question answered.
- Gate: G-bench `BenchmarkHost32Cells` `./pkg/universe`; G-md.

#### MOD-3.14 — Reversible source quiesce before a migrate's ownership flip

- Status: open
- Depends on: MOD-3.4
- Estimate: 1.5 · Risk: high · concurrency
- Why: Moved from Phase 0 (it was MOD-0.21b, step 2 of the split MOD-0.21) on 2026-12-01; the owner chose option B of [`notes/2026-11-25-mod-0.21b-migrate-release.md`](notes/2026-11-25-mod-0.21b-migrate-release.md). Today `ExecuteCommitPlan` has no rollback and `orchestrator.commit` ignores the plan error, so a migrate whose source release fails still flips ownership and reports success, leaving a possible zombie source cell. Moving the release before the flip is unsafe: a release that times out is ambiguous, and aborting after it can delete the only live copy of the cell's entities.
- Scope: a new reversible MeshControl host op (quiesce: stop ticking and replicating, keep state; resume on abort) in `proto/meshpb/` — a server-internal wire change this unit names (plan D7; renumber from 1, never reserve); the migrate step order (`pkg/universe/commit_builders_migrate.go`, `stepMigrateReleaseSrcHost` and its neighbours) and `ExecuteCommitPlan` (`pkg/universe/commit_plan.go`); `cellTransferOrchestrator.commit` (`pkg/universe/cell_transfer.go`); MOD-3.4's control-message class for the quiesce and resume ops.
- Steps:
  1. Add the quiesce and resume host ops as control-class messages (MOD-3.4: retained, retried, epoch-fenced).
  2. Migrate order becomes: quiesce the source (acknowledged), populate and ready the destination, flip ownership, then release the source. Any failure before the flip resumes the source and aborts the plan, so no entity is lost.
  3. `orchestrator.commit` stops ignoring the plan error: a failure after the flip is logged, counted and retried until the source is released, and the destination's higher epoch fences the source meanwhile.
- Exit test: `TestMigrateReleaseFailureAbortsPlan` (a source that fails before the flip is resumed and keeps every entity; ownership does not move) and `TestMigrateQuiesceTimeoutResumesSource` in `pkg/universe`.
- Gate: `go test ./pkg/universe -run 'Migrate' -count=1`; G-proto; G-race; G-vet; G-test.

## 7. Phase 4: replication core on v2 bytes

**Goal.** Replace the replication pipeline with `internal/repl` (stable slots, a once-per-entity snapshot arena with per-field change ticks, bitset visibility, per-datagram acks, a priority and enter budget, pool fan-out, a separate full-precision border layout, a viewer-lifecycle state machine) built from registration-time layout tables, emitting identical v2 bytes behind `DeployConfig.Replication`. Simulation rate decouples from replication rate. Recommendation §8 Phase 4 and its unit list; addendum 1 item 2; [endstate §6](endstate.md).

**Exit criteria.** 100×1000 at ≤15 ms serial and ≤5 ms on 8 workers (advisory; allocations are the gate), ≤0.5 allocs/pair (`BenchmarkRepl/repl`); replication runs on a configurable subset of slots; default flipped to `repl`.

**Verification gate.** The model test, written first (MOD-4.1a, MOD-4.1b), on both pipelines and both profiles; the ported oracle tests; `pkg/system/lossy_link_test.go` on both; the seam bit-exactness test; phase 4a's spherical-AoI acceptance (`examples/cube3d/aoi_test.go`); conformance over WebSocket and UDP (`TestConformance/{ws,udp}`, MOD-4.15b); G-race; G-schema byte-identical.

**Landing notes.** Both pipelines run in the CI matrix until MOD-6.1. Every unit lands behind `repl` without changing `legacy`.

**Traps.**

- Build the model test on `pkg/system/lossy_link_test.go`, not `pkg/universe/loopback_bridge.go` (wrong domain, import cycle, constant latency) (archived §6.7 gate 3).
- 2D "Z is always zero" is empirical (the walk ground clamp writes `Pos.Z` ungated); no dimension branches; the bucket key stays 2D columns; keep `examples/cube3d/aoi_test.go` (archived §7.5.8).
- A corrupt component blob skips that component, not the entity (archived §6.8.4).
- Codec collapse is struck: value-dependent widths cannot drive a type-level offset table; build fixed layouts plus a var page (archived §7.5.1).
- `--dump-schema` pins layout, not emission; the default flip must assert a built cell's systems (archived §7.5.7).
- The farewell excludes self, the dual-viewer race, VCM never-downgrade and fresh destination snapshot are oracles, ported not rewritten ([endstate §6.10](endstate.md); [`AGENTS.md`](../../../AGENTS.md) §7).
- Neighbour state is keyed by cell, never by direction (several sub-cells share a direction after a split); promotion de-stales every component; `Collider` rides the border tail ([`AGENTS.md`](../../../AGENTS.md) §7).

### Phase 4 units

#### MOD-4.1a — Replication model test on one cell

- Status: open
- Depends on: Phase 3
- Estimate: 2 · Risk: high · oracle
- Why: About 600 lines of transaction semantics are replaced; the model test with today's tests as its oracle is the mitigation (recommendation §10 risks; [endstate §6.10](endstate.md)). Archived CE-003 residual (loss behavior unmeasured beyond loopback) and 2D/3D phase 5 overlap (both profiles).
- Scope: new non-test package `internal/repl/modeltest`; `pkg/system/lossy_link_test.go` (today `lossyLink`, `refClient`, `linkAction` and `newLossyHarness` are unexported test-file identifiers in `package system`, and `refClient` reads `h.sys.connections`, so nothing outside the file can use them); oracles `pkg/system/replication_*_test.go`.
- Steps:
  1. Move `lossyLink`, `refClient` and `linkAction` from `pkg/system/lossy_link_test.go` into `internal/repl/modeltest` with exported constructors over the `FrameWriter` interface, so `refClient` no longer reaches into `ReplicationSystem` internals. Keep `lossy_link_test.go` as a thin caller.
  2. Scenarios over a fake clock: loss, reorder, duplicate, reorder across exit, exit then re-enter, one lost datagram of a multi-datagram tick.
  3. Assert each client's reconstructed state equals server state at every acked tick; run against `legacy` under both `Dimension2D` and `Dimension3D`.
- Exit test: `TestReplicationModel_Legacy2D` and `TestReplicationModel_Legacy3D` in `internal/repl/modeltest`; non-vacuity by mutation (§0.2 step 3 exception).
- Gate: `go test ./pkg/system -run 'TestReplication_' -count=1` (the `replication_lossy_test.go` callers of the moved harness); G-race; G-vet; G-test.

#### MOD-4.1b — Model test across cells and reconnect

- Status: open
- Depends on: MOD-4.1a
- Estimate: 2 · Risk: high · oracle
- Why: Viewer cell crossing and reconnect are where the handoff oracles live; a single-`ReplicationSystem` harness cannot reach them.
- Scope: `internal/repl/modeltest` over `pkg/universe/cluster_fixture_test.go`-style multi-cell fixtures. Oracles ported by name: `pkg/universe/handoff_accept_test.go`, `handoff_driver_test.go`, `drain_pending_promotes_test.go`, `s7_migrate_epoch_test.go`, `virtual_conn_manager_test.go`.
- Steps:
  1. Viewer cell crossing (same host and cross host) and reconnect on `legacy`, under both profiles.
  2. Port each named oracle's assertion into the model test; keep the originals until MOD-9.13.
- Exit test: `TestReplicationModel_LegacyCross2D` and `TestReplicationModel_LegacyCross3D`; non-vacuity by mutation (§0.2 step 3 exception).
- Gate: G-race; G-vet; G-test.

#### MOD-4.2 — `DeployConfig.Replication` switch and layout tables

- Status: open
- Depends on: MOD-4.1b
- Estimate: 1 · Risk: low
- Why: Strangler seam for Phase 4.
- Scope: `DeployConfig` (MOD-3.10); new `internal/repl` with registration-time layout tables from `RegisterKind` bindings.
- Steps:
  1. `Replication: legacy | repl` (default `legacy`); CI matrix leg for `repl`.
  2. Layout tables: per kind, fixed-field offsets and widths, var fields, owner block.
  3. Move `BenchmarkRepl`, `BenchmarkReplFloor` and `TestReplicationAllocBudget` into an external test package in `internal/repl/bench` with a pipeline dimension: `BenchmarkRepl/{legacy,repl}/{50x500,100x1000}/{moving,static}` (an in-package `pkg/system` test cannot import `internal/repl`, which imports `pkg/system`). Update the MOD-0.1 and MOD-0.4 references in this file.
- Exit test: `TestLayoutTableMatchesBindings` in `internal/repl`; `BenchmarkRepl/legacy/100x1000/moving` still reports the MOD-0.1 allocation count.
- Gate: G-vet; G-test.

#### MOD-4.3 — Stable slots; promote and demote in place

- Status: open
- Depends on: MOD-4.2
- Estimate: 1.5 · Risk: med
- Why: Authority change must not reset acks; slots survive promote and demote ([endstate §5.2, §6.4](endstate.md)).
- Scope: `internal/repl` slots (NetID→slot, freelist, `slotGen`).
- Steps:
  1. Allocate slots on ingress; promote and demote keep the slot.
  2. Slot reuse bumps `slotGen` and resets per-viewer state.
- Exit test: `TestPromoteDemoteKeepsSlot` in `internal/repl`.
- Gate: G-vet; G-test.

#### MOD-4.4 — Fixed arena and per-field change ticks

- Status: open
- Depends on: MOD-4.3
- Estimate: 2 · Risk: high
- Why: Hash, snapshot and initial-hash are viewer-invariant and recomputed per viewer: 49.6% of the tick ([evidence §2.4](evidence.md); [endstate §6.2](endstate.md)).
- Scope: `internal/repl` arena (double-buffered fixed slab, `fct[slot][F]`); replaces the per-pair hash at `pkg/system/replication.go:1391-1414` on `repl`.
- Steps:
  1. Snapshot once per entity per tick into quantized fixed layout; word-wise XOR against the previous arena finds changed fields; record `fct`.
  2. Rotation-derived values (`Yaw()`) computed once here.
- Exit test: `TestArenaChangeTicksOnlyOnQuantizedChange` in `internal/repl`.
- Gate: G-vet; G-test.

#### MOD-4.5 — Var page; var-tail bindings migrate

- Status: open
- Depends on: MOD-4.4
- Estimate: 2 · Risk: med
- Why: Var-tail bindings and the public `Hasher` exist only to change-detect variable fields ([endstate §6.2](endstate.md)).
- Scope: `pkg/system/var_tail_binding.go`; `examples/space/internal/game/var_tail_bindings.go:35,89`; `mmokit.go:716-717` (`Hasher`).
- Steps:
  1. Var page per entity: `(offset, len)` per var field, bytes in a spill slab; changed if length or bytes differ.
  2. Express space's status effects and inventory as layout var fields with a `max`; delete the var-tail hooks and `Hasher` once `legacy` no longer needs them (or in MOD-6.1 if `legacy` still does; note which).
- Exit test: `TestVarFieldResentWholeOnChange` in `internal/repl`; space status-effect replication passes on `repl`.
- Gate: G-ark; G-schema; G-vet; G-test.

#### MOD-4.6 — SoA visibility grid with spherical AoI and interest mask

- Status: open
- Depends on: MOD-4.3
- Estimate: 2 · Risk: med
- Why: `map[BucketKey]` and 56-byte `Entry` copies cost 24.9% (maps) and 4.6% (spatial) of the tick ([evidence §2.4](evidence.md); [endstate §6.3](endstate.md)).
- Scope: `internal/repl` visibility grid; `pkg/spatial/grid.go:221` (`QueryRadius`, used by `legacy`); `RelevancyProvider` (`pkg/system/replication.go:127`).
- Steps:
  1. Dense SoA grid inside `internal/repl`; candidates once per occupied grid cell, refined per viewer by radius; spherical acceptance kept.
  2. `Interest` channel mask ANDed into the visibility bitset; optional per-kind predicate with a documented per-pair cost.
  3. `pkg/spatial.HashGrid` (game queries, collision) is not touched, so the 2D/3D §7.7 query fix is never rewritten twice (D1). If sharing the grid with game queries looks better, stop and ask: §7.7 must land first.
- Exit test: `examples/cube3d/aoi_test.go` passes on `repl`; `TestInterestMaskFiltersPairs` in `internal/repl`.
- Gate: `go test ./examples/cube3d -count=1`; G-vet; G-test.

#### MOD-4.7 — Visibility bitsets, exits and pending exits

- Status: open
- Depends on: MOD-4.6
- Estimate: 1.5 · Risk: med
- Why: Per-viewer `currentVisible` maps (`pkg/system/replication.go:1261`) and three `BaselineStore` maps (`pkg/replication/baseline.go:155-157`) ([endstate §6.3](endstate.md)).
- Scope: `internal/repl` `vis[v]`, `pexit[v]`.
- Steps:
  1. `entered = cur &^ last`, `exited = last &^ cur`; exits retained in `pexit` until acked.
- Exit test: `TestExitRetainedUntilAcked` in `internal/repl`; model test exit/re-enter cases on `repl`.
- Gate: G-vet; G-test.

#### MOD-4.8 — Delta rule and memo, prototyped against the floor

- Status: open
- Depends on: MOD-4.4, MOD-4.7
- Estimate: 2 · Risk: high
- Why: `mask = {f : fct[slot][f] > acked[v][slot]}` replaces per-pair baselines and copies (`pkg/system/replication.go:1469,1525,1540`); the floor shows 15–17× headroom ([evidence §2.6](evidence.md); [endstate §6.4, §6.7](endstate.md)).
- Scope: `internal/repl` delta and memo (per-slot `(mask, offset, len)` array).
- Steps:
  1. Prototype the rule in a benchmark against the floor numbers before integrating.
  2. Integrate; encode into v2 entry bytes.
- Exit test: `BenchmarkRepl/repl/100x1000/moving` meets ≤0.5 allocs/pair; v2 bytes match `legacy` for identical ack state.
- Gate: G-bench `BenchmarkRepl/repl` `./internal/repl/...`; G-vet; G-test.

#### MOD-4.9 — Per-datagram acks and the datagram ring

- Status: open
- Depends on: MOD-4.8
- Estimate: 2 · Risk: high
- Why: WS-013 (server side) and archived CE-003 residual: one attempt in flight stalls emission and a rejected frame forces an unbounded fresh snapshot (`pkg/system/replication.go:276-297`) ([endstate §6.5](endstate.md)).
- Scope: `internal/repl` `acked[v]` (paged), `ring[v]` sized by time (at least 1 s); replaces `AckReliable`/`AckExplicit`/tracked receipts (`pkg/system/replication.go:1623-1707`) on `repl`.
- Steps:
  1. An ack for datagram S raises `acked[slot]` only for slots carried in S; a lost datagram leaves larger masks next time.
  2. No `forceFresh` on `repl`.
- Exit test: model test "one lost datagram of a multi-datagram tick" on `repl`; `TestNoFreshSnapshotOnLoss` in `internal/repl`.
- Gate: G-race; G-vet; G-test.

#### MOD-4.10 — Priority budget and enter budget

- Status: open
- Depends on: MOD-4.9
- Estimate: 2 · Risk: med
- Why: Archived CE-007: no per-viewer byte budget exists and the priority accumulator is written but never read (`pkg/replication/priority.go:13,26` have no production callers) ([evidence §2.7](evidence.md); [endstate §6.6](endstate.md)).
- Scope: `internal/repl` `prio[v]`; inert `TierProvider`/`PriorityProvider` and the write-only accumulator (`pkg/system/replication.go:131-149,1423-1454`); `DormancyThreshold`.
- Steps:
  1. Accumulator `kindWeight × distanceFalloff × (tick − lastSent)`; order: owner block and exits, enters from a separate nearest-first enter budget, then top-k updates to the byte budget (default 48 KB/s, per game).
  2. Optimize the ungated 4-byte input-ack trailer with the budget (archived WS-001 note).
  3. Delete the inert providers on `repl`; delete them outright at MOD-6.1.
- Exit test: `TestBudgetNeverStarves` and `TestEnterBudgetSpreadsArrival` in `internal/repl`.
- Gate: G-vet; G-test.

#### MOD-4.11 — Simulation rate decoupled from replication rate

- Status: open
- Depends on: MOD-4.10, MOD-3.1
- Estimate: 1.5 · Risk: med
- Why: Addendum 1 item 2: simulate at 30/60/120 Hz and replicate at 10–30 Hz near and 2–5 Hz far; no shipped dense MMO replicates at 60–120 Hz ([evidence §9.1, §9.4](evidence.md); [endstate §4.3](endstate.md)).
- Scope: replication slot divisor in `GameConfig`; tier schedules `(tick + phase(slot)) % p == 0` in `internal/repl`.
- Steps:
  1. Replication runs on every Nth simulation slot; per-entity tiers set by the budget.
  2. Client input slot stamps land with the v3 header (MOD-6.3); record that here.
- Exit test: `TestReplicationOnSubsetOfSlots` (60 Hz sim, 20 Hz replication, identical client state at acked ticks) in `internal/repl/modeltest`.
- Gate: G-vet; G-test.

#### MOD-4.12 — Viewer-lifecycle state machine

- Status: open
- Depends on: MOD-4.9
- Estimate: 2 · Risk: high
- Why: The farewell, dual-viewer and VCM rules are proven only by scattered tests ([endstate §6.10](endstate.md)).
- Scope: `internal/repl` viewer lifecycle; oracles in `pkg/system/replication_stream_generation_test.go` and the `pkg/universe` handoff regressions.
- Steps:
  1. Join, cross, reconnect and slot reuse as explicit states with stream generations.
  2. On v2 bytes, keep today's farewell semantics (farewell excludes self, never-downgrade, fresh destination snapshot); the no-farewell single-writer rule needs the v3 `complete` flag (MOD-6.3).
- Exit test: the ported oracle tests pass on `repl`; model test cross and reconnect cases on `repl`.
- Gate: G-race; G-vet; G-test.

#### MOD-4.13 — Full-precision border layout and the seam test

- Status: open
- Depends on: MOD-4.4
- Estimate: 2 · Risk: high
- Why: The border path scans per neighbour with a closure per candidate and serializes plus `bytes.Equal` (`pkg/universe/border_replication.go:120,182,229`); receive allocates a map per frame (`pkg/universe/stage.go:1317`) ([endstate §6.9](endstate.md)). 2D/3D deferred residual (c).
- Scope: `internal/repl` border layout; `skipOnTransfer`/`skipOnBorder` (`pkg/universe/component_registry.go:73,85`).
- Steps:
  1. One spatial pass near the edges assigns entities to their neighbour directions (slice-per-direction).
  2. Receive into two reused swap maps with zero-copy subslices; a corrupt blob skips the component.
  3. Promotion de-stales all components.
- Exit test: `TestSeamPromoteBitExact` (promote a replica across a seam; every component bit-identical) in `internal/repl`.
- Gate: G-race; G-vet; G-test.

#### MOD-4.14 — Host worker pool fan-out

- Status: open
- Depends on: MOD-4.8
- Estimate: 1.5 · Risk: high · concurrency
- Why: WS-006: frame construction is serial on the cell goroutine ([evidence §2.8](evidence.md); [endstate §4.6](endstate.md)).
- Scope: new host-level pool; `Replicate` phase in `internal/repl`.
- Steps:
  1. One pool of `GOMAXPROCS` workers per host process; viewer chunks of 16; each cell capped at ⌈workers/2⌉.
  2. Arena read-only during the phase, guarded by a per-tick generation check.
- Exit test: `BenchmarkRepl/repl/100x1000/moving` ≤5 ms with 8 workers (advisory; §0.4 item 16); `TestReplicateParallelRaceFree` under `-race`.
- Gate: G-bench `BenchmarkRepl/repl` `./internal/repl/...`; G-race; G-vet; G-test.

#### MOD-4.15 — Space Network adapter

- Status: open
- Depends on: MOD-4.12
- Estimate: 1.5 · Risk: med
- Why: Space forks the Network system and never calls the blink detector, so the no-blink invariant is off in the regression bed ([evidence §6.7](evidence.md)).
- Scope: `examples/space/internal/game/system_network.go:31-83,110-283`; `mmokit.go:1056-1093`.
- Steps:
  1. Move space's hooks onto an adapter over `internal/repl`; the blink detector is framework-owned and always on.
  2. Owner-state re-encode stays until MOD-8.22 (owner-scoped fields).
- Exit test: `TestSpaceNoBlinkOnRepl` in `examples/space/internal/game`.
- Gate: `go test ./examples/space/... -count=1`; G-ark; G-schema; G-vet; G-test.

#### MOD-4.15b — v2 conformance suite

- Status: open
- Depends on: MOD-4.2
- Estimate: 2 · Risk: med
- Why: Phase 4's verification gate, MOD-4.16 and MOD-5.10 run conformance over WebSocket and UDP, and no conformance suite exists today (`rg -i conformance --type go` finds nothing).
- Scope: new `TestConformance` in `internal/facadetest`; existing Go-side clients (`pkg/net/udpclient` and the bot decoder); `all` and `examples/4node-basic` fixtures.
- Steps:
  1. Cover join, move, split, merge, migrate and reconnect over WebSocket and UDP.
  2. Run on both `legacy` and `repl` (`DeployConfig.Replication`).
- Exit test: `TestConformance/{ws,udp}` in `internal/facadetest` passes on `legacy`; non-vacuity by mutation (§0.2 step 3 exception).
- Gate: G-race; G-vet; G-test.

#### MOD-4.16 — Flip the default to `repl`

- Status: open
- Depends on: MOD-4.5, MOD-4.10, MOD-4.11, MOD-4.13, MOD-4.14, MOD-4.15, MOD-4.15b
- Estimate: 1 · Risk: med
- Why: Phase exit.
- Scope: `DeployConfig.Replication` default; MOD-0.4 ratchets.
- Steps:
  1. Verify the exit numbers with G-bench; record them in a dated evidence file.
  2. Flip the default; assert each example's built cell system list (trap).
  3. Lower `TestReplicationAllocBudget` to ≤0.5 allocs/pair.
- Exit test: `BenchmarkRepl/repl/100x1000/moving` ≤15 ms serial (advisory; §0.4 item 16) and ≤0.5 allocs/pair (gate); model test on both profiles; `TestConformance/{ws,udp}` on `repl`.
- Gate: G-bench `BenchmarkRepl/repl` `./internal/repl/...`; G-race; G-schema; G-ts; G-cs; G-vet; G-test; G-md.

## 8. Phase 5: thin Module, static schema and codegen

**Goal.** A wire-neutral additive `Module` and a generator: `mmokit gen` reads Go types statically and composes Modules into `protocol.<dimension>.json`; codecs and layouts are generated; every node asserts its runtime fingerprint at boot; `mmokit sdk` emits the TS, C# and Go client SDKs from the protocol files. Recommendation §8 Phase 5; [endstate §7.1–§7.3, §7.6](endstate.md).

**Exit criteria.** No schema dump needs PostgreSQL; reflection is off the hot paths; the runtime fingerprint is asserted at boot; generated codecs produce the same bytes as reflection.

**Verification gate.** Differential fuzz (generated against reflect, same bytes); bun and dotnet golden runs; byte-identical goldens; the 2D-client-to-3D-server refusal test; G-ts, G-cs.

**Landing notes.** Type IDs stay `fnv32a(reflect.Type.String())` until MOD-6.5. Every generator step is guarded by `mmokit gen -check` in CI from MOD-5.2 on.

**Traps.**

- Never hoist protocol assembly above `Build`'s control-plane goroutines; it hashes too early (archived §7.5.6).
- `SystemDef.Configure` registers wire types; the Module must capture them (archived §6.10.6).
- Freezing registries at `Build` is unavailable; registration from `System.Init` is supported (archived §6.10.3).
- Generate fixed layouts plus a var page, not a unified reflect walker (archived §7.5.1).
- A generate-and-decode gate that needs bun runs in the `frontend` job; in the `go` job it skips silently (archived §6.10.2, §7.5.4).
- Run `just csharp-compile-test` after any change to `csharp/Mmokit.Sdk.Core` or `cmd/sdkgen`, and `just csharp-smoke-build` for consumers; `just csharp-test` alone compiles no generated SDK (archived §6.9.3).

### Phase 5 units

#### MOD-5.1 — Thin additive `Module`

- Status: open
- Depends on: Phase 4
- Estimate: 2 · Risk: med
- Why: A thin Module lands before the wire flip so codegen has one composition root ([endstate §13.1](endstate.md); recommendation review notes "Sequencing").
- Scope: new facade `Module` type; `process.AddSystem`, `RegisterKind`, `HandleClient`, `RegisterEvent`, `RegisterOp`, `HandleAll`, `SystemDef.Configure`.
- Steps:
  1. `Module{Name, Systems, …}` that calls the existing `Register*` functions, including `Configure` registrations.
  2. Port `examples/simple` composition to it as the first consumer.
- Exit test: `TestModuleFingerprintEqualsRegisterCalls` in `internal/facadetest`.
- Gate: G-schema; G-vet; G-test.

#### MOD-5.2 — `cmd/mmokit gen` skeleton

- Status: open
- Depends on: MOD-5.1
- Estimate: 2 · Risk: med
- Why: [endstate §7.1](endstate.md): Go types plus tags are the only schema, read statically.
- Scope: new `cmd/mmokit`; `golang.org/x/tools/go/packages` (named in the endstate).
- Steps:
  1. Per-package `go generate` emits codecs and type IDs for registered types.
  2. `mmokit gen -check` fails on stale output; add to CI.
- Exit test: `TestGenCheckDetectsStale` in `cmd/mmokit`.
- Gate: G-vet; G-test.

#### MOD-5.3 — Encoding table

- Status: open
- Depends on: MOD-5.2
- Estimate: 2 · Risk: med
- Why: Every encoding is a separate switch per sdkgen backend and message family (`qvel` at 5 sites) plus the server's own encoders ([evidence §8.6](evidence.md); [endstate §7.3](endstate.md)).
- Scope: new `cmd/mmokit/encodings.go`; `cmd/sdkgen/generate.go`, `backend_csharp*.go`, `broadcasts.go`, `inputs.go`; `pkg/system/field_meta.go`, `field_writers.go`.
- Steps:
  1. One row per encoding `{name, size, goRW, tsRW, csRW, tsType, csType}`; drive every backend from it.
  2. Tag errors suggest the nearest valid encoding; emit `docs/tags.md`.
- Exit test: SDK output byte-identical for all four examples; `TestEveryEncodingHasAllBackends` in `cmd/mmokit`.
- Gate: G-schema; G-ts; G-cs; G-vet; G-test.

#### MOD-5.4 — Protocol files and boot-time fingerprint assertion

- Status: open
- Depends on: MOD-5.3
- Estimate: 2 · Risk: high
- Why: The schema dump boots the game against PostgreSQL for space and 4node-basic ([evidence §8.4](evidence.md)); the fingerprint must be asserted, not hoped for ([endstate §7.1](endstate.md)). Archived CE-009 latent item becomes a test-time guarantee.
- Scope: `testdata/schema/*.json`, `--dump-schema`, `just schema-check`/`schema-golden`; `fingerprint.go`, `protocol.go:24-28`; `pkg/universe/schema_gate.go`, `pkg/universe/mesh_control_server.go:236`.
- Steps:
  1. `mmokit gen -game ./examples/<name>` emits `protocol.<dimension>.json` per supported profile; checked in.
  2. At boot, with no database, assert the runtime fingerprint equals the embedded file's; never hoist assembly (trap).
  3. Replace `schema-check` with `mmokit gen -check`; archtest `TestFingerprintsEqualAcrossPresets` (role independence).
  4. Update `AGENTS.md` §9, §11 and the justfile.
- Exit test: `TestBootAssertsFingerprint` in `pkg/universe`; `TestFingerprintsEqualAcrossPresets` in `internal/archtest`.
- Gate: `go run ./cmd/mmokit gen -check`; G-ts; G-cs; G-vet; G-test; G-md.

#### MOD-5.5 — Generated layouts; 3D bindings; differential fuzz

- Status: open
- Depends on: MOD-5.4
- Estimate: 2 · Risk: high
- Why: Generated layouts replace the registration-time tables in `internal/repl`; 2D/3D deferred residual (a) (binding-walker golden not mirrored, var-tail path absent from the fixture).
- Scope: `internal/repl` layout tables; `pkg/system/auto_replicator_golden_test.go`; `qquat` and 3D bindings.
- Steps:
  1. Generate per-kind layouts and `AppendSnapshot`; delete the registration-time tables.
  2. Differential fuzz: generated codec against the reflect codec, same bytes, both profiles.
- Exit test: `FuzzGeneratedMatchesReflect` (blocking in the nightly fuzz job) in `internal/repl`. Since MOD-0.35, `internal/archtest` fails until the new target has a seed builder, a `TestFuzzSeedCorpus` naming it, a committed corpus from `just fuzz-corpus`, and a line in the `fuzz` and `fuzz-corpus` recipes.
- Gate: `go test ./internal/repl -run '^$' -fuzz FuzzGeneratedMatchesReflect -fuzztime 30s`; G-vet; G-test.

#### MOD-5.6 — Reflection off the remaining hot paths

- Status: open
- Depends on: MOD-5.5
- Estimate: 2 · Risk: med
- Why: Border and transfer blobs, message dispatch (`reflect.Value.Call`, `pkg/universe/message_dispatcher.go:82`), client input decode (`pkg/universe/client_input_dispatch.go:205-206`) and broadcast anchors still reflect ([evidence §3.4](evidence.md)).
- Scope: those sites; `pkg/universe/component_registry.go:120,204,248,317,368`.
- Steps:
  1. Generated codecs on every per-tick path; keep strict-length and allocation-budget decode semantics.
  2. Lower the MOD-0.4 ratchets.
- Exit test: `TestNoReflectOnTickPath` (CPU profile of `BenchmarkHost32Cells` shows no `reflect.` frames above 1%) in `pkg/universe`.
- Gate: G-bench `BenchmarkHost32Cells` `./pkg/universe`; G-vet; G-test.

#### MOD-5.7 — Go client SDK takes the interop oracle role

- Status: open
- Depends on: MOD-5.4
- Estimate: 2 · Risk: med
- Why: The bot hand-codes the snapshot layout and `pkg/net/udpclient` is the Go-side UDP oracle ([evidence §8.7](evidence.md)); archived CE-002 residual (unchecked `pkg/quantize` decoders, used only by the bot).
- Scope: `examples/space/internal/bot/world.go`; `pkg/net/udpclient`; `pkg/quantize` `FrameDecoder` (`wireformat.go:196`), `SnapshotReader` (`snapshot.go:106`), `DeltaEncoder.Decode` (`delta.go:115`).
- Steps:
  1. `mmokit sdk` emits a Go client SDK; port `pkg/universe/udp_listener_test.go` and the space bot onto it.
  2. Delete `udpclient`, the bot's hand decoder and the unchecked quantize decoders.
- Exit test: `TestUDPInteropWithGoSDK` in `pkg/universe`; space bot-load smoke on the Go SDK.
- Gate: G-vet; G-test; G-race.

#### MOD-5.8 — One TS core package, a UPM package, a committed C# SDK

- Status: open
- Depends on: MOD-5.3
- Estimate: 2 · Risk: med
- Why: The TS `_core` is copied byte-identically three times (5,130 lines); the generated C# SDK is never committed or golden-checked ([evidence §8.1, §8.3](evidence.md)). WS-005 packaging.
- Scope: `cmd/sdkgen/backend_ts.go:18-28`; `pkg/quantize/ts/`; `examples/*/web/sdk/_core/`; `justfile:196-309` (C# recipes: `csharp-test`, `csharp-golden`, `csharp-compile-test`, `csharp-sdk`, `csharp-smoke-build`, `csharp-cli-build`, `csharp-cli`, `csharp-smoke`); `csharp/`.
- Steps:
  1. Publish `@mmokit/client` from `pkg/quantize/ts`; generated SDKs import it; delete the three copies.
  2. `com.mmokit.client` UPM package around `csharp/Mmokit.Sdk.Core`.
  3. Commit the generated C# SDK for each example and golden-check it in CI.
- Exit test: `bun test` in each example; `just csharp-compile-test` against committed output.
- Gate: G-ts; G-cs; G-vet; G-test.

#### MOD-5.9 — Generated admin DTO types

- Status: open
- Depends on: MOD-5.3
- Estimate: 1 · Risk: low
- Why: `web-admin/src/lib/types.ts` hand-mirrors `pkg/admin/view.go` ([evidence §6.5](evidence.md); [endstate §12](endstate.md)).
- Scope: `web-admin/src/lib/types.ts`; admin view types (now under `ext/admin`).
- Steps:
  1. `mmokit sdk` emits the admin DTO and verb-schema TS types; delete the hand-written file.
- Exit test: `just admin-typecheck` against generated types.
- Gate: G-admin; G-vet; G-test.

#### MOD-5.10 — Cross-profile parity harness and refusal test

- Status: open
- Depends on: MOD-5.4, MOD-4.15b
- Estimate: 1 · Risk: low
- Why: 2D/3D phase 5 overlap: no harness covers both profiles in one test binary; a 2D client must be refused by a 3D server ([endstate §7.1](endstate.md)).
- Scope: new `internal/facadetest/profile_parity_test.go`; schema gate.
- Steps:
  1. One table-driven harness runs the MOD-4.15b conformance subset under both profiles.
  2. Refusal test over WebSocket (409 before upgrade, no fingerprint echo).
- Exit test: `TestProfileParity` and `Test2DClientRefusedBy3DServer` in `internal/facadetest`.
- Gate: G-race; G-vet; G-test.

## 9. Phase 6: wire v3 and client runtimes

**Goal.** Flip to the v3 tick frame (little-endian with varints, stream generations with a `complete` flag, session epoch and rational rate, slot-index ticks, producer-stamp override, module-qualified type IDs, leased `uint64` NetIDs and epoch-free `Ref`s) with rewritten TS, C# and Go runtimes, then delete `legacy` and v2. Recommendation §8 Phase 6 and its unit list; [endstate §5.2, §6.10, §7.2, §7.4–§7.6](endstate.md).

**Exit criteria.** 100×1000 at ≤10 ms serial and ≤3 ms on 8 workers (advisory; allocations are the gate); steady-state replication allocates 0 per tick; v2 code deleted.

**Verification gate.** Regenerated cross-language goldens and wire vectors; the replica-stamp golden; the model test; conformance over WebSocket and UDP; `bun test` and builds for every example web client; G-ts, G-cs, G-race.

**Landing notes.** MOD-6.1 deletes `legacy` first. A protocol version constant in the fingerprint selects decoders during the phase; no compatibility after it. From MOD-6.2 to MOD-6.13 the server encodes v2 or v3 per session, selected by the protocol version in the handshake. Clients stay on v2 until MOD-6.9 (space web), MOD-6.9b (cube3d and 4node-basic web) and MOD-6.11 (C#), so every intermediate commit passes G-ts and G-cs against v2. Each server-side v3 unit also extends the `internal/repl/modeltest` client's v3 decoder. A client moves to v3 in one commit with whatever server change it needs (trap).

**Traps.**

- sdkgen's `u64` decode is `Number(dv.getBigUint64())` (`cmd/sdkgen/broadcasts.go:211`) and truncates past 2^53; fix the TS `u64` path before `uint64` NetIDs ship (archived §6.10.6).
- Do not land a wire format one file at a time: a partially migrated tree cannot handshake with itself (archived §6.9.5).
- AES-GCM was superseded by ChaCha20-Poly1305 because Mono stubs `AesGcm`; do not re-reverse (archived §8).

### Phase 6 units

#### MOD-6.1 — Delete the legacy pipeline

- Status: open
- Depends on: Phase 5
- Estimate: 1 · Risk: med
- Why: Strangler deletion commit for Phase 4.
- Scope: `pkg/system/replication.go` and its bindings, `pkg/replication/`, `pkg/system/hasher.go`, `field_writers.go:121-271`, var-tail leftovers, `DeployConfig.Replication`.
- Steps:
  1. Delete everything `repl` replaced; port remaining tests onto `repl`; drop the `legacy` leg of `BenchmarkRepl` and of `TestConformance`.
- Exit test: `rg -nw 'ReplicationSystem|NewReplicationSystem|Hasher|ReplicatorRegistry' --type go -g '!cmd/sdkgen/**' -g '!internal/repl/**'` matches only comments, and `go vet ./...` passes. Fix those comments in the same commit. The client-side `BaselineStore` that `cmd/sdkgen` emits is v2 client code, deleted by MOD-6.13.
- Gate: G-race; G-schema; G-vet; G-test.

#### MOD-6.2 — v3 encoding table and wire vectors

- Status: open
- Depends on: MOD-6.1
- Estimate: 1.5 · Risk: med
- Why: [endstate §7.3, §7.6](endstate.md); 2D/3D deferred residual (a) completes here.
- Scope: `cmd/mmokit/encodings.go`; new `testdata/wire/v3/*.bin` plus manifest.
- Steps:
  1. LE and varint encodings, `ref` as uvarint.
  2. Go writes vectors; bun, dotnet and the Go SDK assert them.
- Exit test: `TestWireVectorsV3` in `cmd/mmokit`, plus bun and dotnet vector tests.
- Gate: G-ts; G-cs; G-vet; G-test.

#### MOD-6.3 — Frame header, session epoch, stream generations, input slot stamps

- Status: open
- Depends on: MOD-6.2
- Estimate: 2 · Risk: high
- Why: The header carries the slot index and stream generation; the viewer crossing becomes single-writer with no farewell ([endstate §6.10, §7.4](endstate.md)); client inputs carry their slot estimate ([endstate §4.3](endstate.md)).
- Scope: `internal/repl` frame build; session message at join; client input header.
- Steps:
  1. Session at join: `epochUs`, `rateNum`, `rateDen`, replication divisor, `streamGen`.
  2. Header `kind | streamGen | seq | tick | inputAck`; the last enter section carries `complete`; the source sends no farewell; the viewer's own NetID is never dropped.
  3. Inputs carry the client's slot estimate.
- Exit test: model test cross and reconnect cases on v3; `TestNoFarewellOnCross` in `internal/repl`.
- Gate: G-race; G-ts; G-cs; G-vet; G-test.

#### MOD-6.4 — Producer-stamp override and its golden

- Status: open
- Depends on: MOD-6.3, MOD-6.8, MOD-6.10
- Estimate: 1 · Risk: med
- Why: Every entry carries 8 bytes of `producedAtMs` today; v3 keeps the invariant at about one byte on replica entries only ([evidence §8.9](evidence.md); [endstate §7.4](endstate.md)).
- Scope: entry encoding in `internal/repl`; client playback in the runtimes.
- Steps:
  1. Mask bit 0 means `stampDelta` follows; set for border replicas and other non-local producers.
- Exit test: `TestReplicaStampGolden` (a replica entry whose stamp differs from its frame's) across Go, TS and C#.
- Gate: G-ts; G-cs; G-vet; G-test.

#### MOD-6.5 — Module-qualified type IDs

- Status: open
- Depends on: MOD-6.2
- Estimate: 1.5 · Risk: med
- Why: `fnv32a(reflect.Type.String())` qualifies by Go package name, so a package rename breaks the wire ([evidence §8.5](evidence.md); [endstate §7.2](endstate.md)).
- Scope: `pkg/universe/wire_types.go` (`TypeIDOf`); `pkg/service/event_codec.go:16`; cluster topic bus; `AGENTS.md` §7.
- Steps:
  1. IDs become `fnv32a("<Module.Name>.<WireName>")`; collisions rejected at generate time.
  2. Update `AGENTS.md` §7 and write an ADR if the scheme differs from the endstate.
- Exit test: `TestTypeIDsSurvivePackageRename` in `cmd/mmokit`.
- Gate: G-ts; G-cs; G-vet; G-test; G-md.

#### MOD-6.6 — Leased `uint64` NetIDs and epoch-free `Ref`

- Status: open
- Depends on: MOD-6.3
- Estimate: 2 · Risk: high
- Why: Archived CE-011 NetID half and WS-008: per-cell ranges collide silently; `NetworkID` is `{ID, Epoch uint32}` (`pkg/component/core.go:147-150`) ([endstate §5.2](endstate.md)).
- Scope: `pkg/engine/engine.go:220-223`; `pkg/universe/coord_assignment.go:409-428`; `pkg/component/core.go:145-151`; `cmd/sdkgen/broadcasts.go:211`.
- Steps:
  1. Fix the TS `u64` decode first (trap).
  2. Coordinator-leased blocks; block size stored with the lease; refill at 50% use; never reused in a cluster's lifetime.
  3. `Ref` is the NetID alone on the wire; `Epoch` becomes a server-internal fence only.
  4. Delete MOD-0.24's stopgap alarm.
- Exit test: `TestNetIDsNeverReused` in `pkg/universe`; `TestRefStableAcrossTransfer` in `internal/repl`; TS `u64` round-trip above 2^53.
- Gate: G-race; G-ts; G-cs; G-vet; G-test.

#### MOD-6.7 — TS runtime core

- Status: open
- Depends on: MOD-6.3, MOD-5.8
- Estimate: 2 · Risk: med
- Why: Playback, interpolation, clock sync and prediction buffer over v3 in `@mmokit/client` ([endstate §7.5](endstate.md)); WS-001 runtime infrastructure.
- Scope: `pkg/quantize/ts/` (the package source); generated per-game code.
- Steps:
  1. Port playback, interpolation, clock sync and reconciliation to v3 slot times (`epoch + slotTime(tick)`).
  2. Decoders patch baselines in place (no fresh object per entity, [evidence §8.8](evidence.md)).
- Exit test: `just ts-core-test` with v3 vectors.
- Gate: G-ts; G-vet; G-test.

#### MOD-6.8 — TS tombstones, generations and per-datagram acks

- Status: open
- Depends on: MOD-6.7
- Estimate: 1.5 · Risk: med
- Why: WS-013 client side; [endstate §6.5](endstate.md) client apply rules.
- Scope: `@mmokit/client` apply path.
- Steps:
  1. Apply only if `frameTick > lastAppliedTick[netID]`; tombstones for the ring horizon; drop older stream generations; ack per datagram sequence.
- Exit test: client-logic vectors (reorder across exit, exit then re-enter) pass under bun.
- Gate: G-ts; G-vet; G-test.

#### MOD-6.9 — Space web client on v3

- Status: open
- Depends on: MOD-6.8
- Estimate: 2 · Risk: med
- Why: The space web client is the reference browser consumer.
- Scope: `examples/space/web/src/` (delta decoder use, playback, interpolation, prediction).
- Steps:
  1. Move to `@mmokit/client` v3; keep prediction behavior.
- Exit test: `cd examples/space/web && bun run typecheck && bun test && bun run build`; `TestConformance/{ws,udp}` still passes.
- Gate: G-ts; G-vet; G-test.

#### MOD-6.9b — cube3d and 4node-basic web clients on v3

- Status: open
- Depends on: MOD-6.8
- Estimate: 1.5 · Risk: med
- Why: `examples/cube3d/web` and `examples/4node-basic/web` also decode v2; deleting the v2 decoders in MOD-6.13 would break them and `just web-test`.
- Scope: `examples/cube3d/web/src/`, `examples/4node-basic/web/src/`.
- Steps:
  1. Move both clients to `@mmokit/client` v3.
- Exit test: `cd examples/cube3d/web && bun run typecheck && bun test && bun run build`, the same for `examples/4node-basic/web`, and `just web-test`.
- Gate: G-ts; G-vet; G-test.

#### MOD-6.10 — C# runtime on v3

- Status: open
- Depends on: MOD-6.3, MOD-5.8
- Estimate: 2 · Risk: med
- Why: WS-005 C# runtime; archived §6.9.3 unit 5 (the AEAD parity review) is subsumed by regenerated goldens.
- Scope: `csharp/Mmokit.Sdk.Core`; `cmd/csharp-golden`.
- Steps:
  1. Port playback, clock sync, tombstones, generations and per-datagram acks; vectors from bun replace `cmd/csharp-golden/playback_ref.go` (delete it).
  2. `ChaCha20Poly1305` gains a `Span` API with no per-packet allocation.
- Exit test: `just csharp-test` with v3 vectors and client-logic vectors.
- Gate: G-cs; G-vet; G-test.

#### MOD-6.11 — CliGame and SmokeBot on v3

- Status: open
- Depends on: MOD-6.10
- Estimate: 1.5 · Risk: low
- Why: Consumers of the C# runtime must build and run.
- Scope: `csharp/Mmokit.Sdk.CliGame`, `csharp/Mmokit.Sdk.SmokeBot`.
- Steps:
  1. Port; run against `examples/space` over UDP.
- Exit test: `just csharp-smoke-build` and `just csharp-cli-build`.
- Gate: G-cs; G-vet; G-test.

#### MOD-6.12 — Go SDK on v3 and conformance

- Status: open
- Depends on: MOD-6.3, MOD-5.7
- Estimate: 1.5 · Risk: med
- Why: The Go SDK is the model-test and conformance client ([endstate §7.6](endstate.md)).
- Scope: Go client SDK; port the existing conformance suite (MOD-4.15b) to the Go SDK on v3 and add bot-load, against `all` and `4node`.
- Steps:
  1. Port; run conformance over WebSocket and UDP.
- Exit test: `TestConformance/{ws,udp}` in `internal/facadetest`.
- Gate: G-race; G-vet; G-test.

#### MOD-6.13 — Delete v2

- Status: open
- Depends on: MOD-6.4, MOD-6.5, MOD-6.6, MOD-6.9, MOD-6.9b, MOD-6.11, MOD-6.12
- Estimate: 1 · Risk: med
- Why: Strangler deletion commit for Phase 6.
- Scope: v2 encoders and decoders in Go, TS and C#; the protocol version switch.
- Steps:
  1. Delete, including the client-side `BaselineStore` that `cmd/sdkgen` emits; lower `TestReplicationAllocBudget` to 0 per tick in steady state.
  2. Record the exit numbers in a dated evidence file.
- Exit test: `TestReplicationAllocBudget` (100×1000 moving, after warm-up) asserts `AllocsPerRun == 0` per tick (gate). `BenchmarkRepl/repl/100x1000/moving` ≤10 ms serial and ≤3 ms with 8 workers, recorded in the dated evidence file (advisory; >1.5× either target is a §0.4 item 16 stop).
- Gate: G-bench `BenchmarkRepl/repl` `./internal/repl/...`; G-schema (intentional Phase 6 re-pin per D7); G-race; G-ts; G-cs; G-vet; G-test; G-md.

## 10. Phase 7: transports and scale rig (deferrable)

**Goal.** One `Session` with reliable and datagram channels over WebTransport, native UDP v2 and WebSocket; WebTransport at security parity; hardened UDP sending; zstd on the reliable stream; a C# WebSocket transport for Unity WebGL; and the multi-machine bot rig that validates every cluster-scale estimate. Recommendation §8 Phase 7; [endstate §8](endstate.md). Deferred to after Phase 9 by default (D2).

**Exit criteria.** A browser runs on WebTransport datagrams; Unity WebGL connects over WebSocket; one 10k-client gateway run on the rig, recorded in a dated evidence file.

**Verification gate.** Conformance on all three transports; WebTransport security tests (ticket replay, origin, schema gate); `BenchmarkGatewayFanout` gate; G-ts, G-cs.

**Landing notes.** WebSocket stays first-class; WebTransport ships only at security parity.

**Traps.**

- The schema 409 never echoes the server fingerprint and rejects before the upgrade; WebTransport CONNECT must keep both (archived §6.10.6).
- A target framework that declares an API is not a runtime that implements it (Mono stubs `AesGcm`); verify ZstdSharp under IL2CPP on device (archived §6.9.4).
- Nonce uniqueness is structural with a single owner; never reuse the reliable sequence number (archived §6.9.4).

### Phase 7 units

#### MOD-7.1 — Session abstraction; UDP address rebinding

- Status: open
- Depends on: Phase 6 (and D2)
- Estimate: 2 · Risk: med
- Why: The TS SDK is WebSocket-only and the C# SDK UDP-only ([evidence §8.3](evidence.md)); archived CE-005b residual (roaming rebinding).
- Scope: gateway session layer (`internal/gateway`); `pkg/net/udp_transport.go`.
- Steps:
  1. `Session{Reliable, Datagram}` over each transport; WebSocket emulates datagrams latest-wins.
  2. UDP re-handshake under the same key rebinds a roaming address.
- Exit test: `TestSessionSemanticsAcrossTransports` and `TestUDPRebindUnderSameKey`.
- Gate: G-race; G-vet; G-test.

#### MOD-7.2 — WebTransport server with ticket auth

- Status: open
- Depends on: MOD-7.1
- Estimate: 2 · Risk: high
- Why: [endstate §8](endstate.md) WebTransport security parity; Baseline since Safari 26.4 ([evidence §9.7](evidence.md)).
- Scope: `quic-go/webtransport-go` (named in the endstate); `/auth/wt-ticket` following `pkg/universe/udp_key_http.go:73`; origin allowlist; schema gate; `mmokit dev-cert`.
- Steps:
  1. Short-lived single-use ticket over HTTPS; replay rejected; CONNECT checks origin, schema and session binding.
  2. Development certificates valid at most 14 days via `serverCertificateHashes`.
- Exit test: `TestWTTicketReplayRejected`, `TestWTOriginChecked`, `TestWTSchemaGateNoEcho`.
- Gate: G-race; G-vet; G-test.

#### MOD-7.3 — TS WebTransport client with fallback

- Status: open
- Depends on: MOD-7.2
- Estimate: 1.5 · Risk: med
- Why: Browsers get datagrams for state ([endstate §8](endstate.md) transport table).
- Scope: `@mmokit/client` transports; space web client.
- Steps:
  1. State on datagrams, events and ops on one bidirectional stream; fall back to WebSocket.
- Exit test: `bun test` for the transport selection and WebSocket fallback logic; conformance `TestConformance/wt`.
- Gate: G-ts; G-vet; G-test.

#### MOD-7.4 — UDP sending: `sendmmsg`, GSO, sealing on sender goroutines

- Status: open
- Depends on: MOD-7.1
- Estimate: 2 · Risk: med
- Why: UDP sealing and `sendto` run on the cell loop today ([evidence §2.8](evidence.md); [endstate §4.4, §8](endstate.md)); the reliable sub-channel (`pkg/net/udp_transport.go:173`) is experimental.
- Scope: gateway UDP sender; `x/net/ipv4.WriteBatch`; the endstate §18 open question on UDP events.
- Steps:
  1. Seal in place on gateway sender goroutines with a single nonce owner (trap); batch with `sendmmsg` and GSO.
  2. Answer the UDP-events question (hardened sub-channel or ack-driven resend) by ADR.
- Exit test: `BenchmarkGatewayFanout` UDP leg; `TestNonceSingleOwner`.
- Gate: G-bench `BenchmarkGatewayFanout` `./pkg/universe`; G-race; G-vet; G-test.

#### MOD-7.5 — zstd on the reliable stream

- Status: open
- Depends on: MOD-7.1
- Estimate: 1.5 · Risk: med
- Why: No client-path compression exists ([evidence §8.3](evidence.md); [endstate §8](endstate.md)).
- Scope: `klauspost/compress` (Go), fzstd (JS), ZstdSharp (C#), all named in the endstate; `mmokit dict`.
- Steps:
  1. Messages of at least 256 B use zstd with a per-game dictionary; datagrams are never compressed.
  2. Verify ZstdSharp under IL2CPP (trap); stop and ask if it fails.
- Exit test: cross-language compression vectors.
- Gate: G-ts; G-cs; G-vet; G-test.

#### MOD-7.6 — C# WebSocket transport and Unity WebGL bridge

- Status: open
- Depends on: MOD-7.1
- Estimate: 2 · Risk: med
- Why: WS-005: no C# WebSocket transport, so no Unity WebGL.
- Scope: `csharp/Mmokit.Sdk.Core` transports; jslib bridge.
- Steps:
  1. WebSocket transport in the core; WebGL jslib bridge.
- Exit test: `just csharp-test` WebSocket transport tests; a WebGL build connects (owner-run if a Unity licence is needed; stop and ask).
- Gate: G-cs; G-vet; G-test.

#### MOD-7.7 — Multi-machine bot-fleet rig

- Status: open
- Depends on: MOD-6.12 (and owner approval of cloud cost, D2)
- Estimate: 2 · Risk: med
- Why: One WSL2 machine cannot validate any cluster figure ([endstate §17](endstate.md) sizing estimates are unvalidated).
- Scope: rig scripts and Go SDK bots; no committed credentials.
- Steps:
  1. Provision scripts, bot fleet driver, metric collection; teardown is part of every run.
- Exit test: a 1k-client dry run completes and tears down.
- Gate: G-vet; G-test.

#### MOD-7.8 — Rig measurements

- Status: open
- Depends on: MOD-7.7, MOD-7.3, MOD-7.4
- Estimate: 2 · Risk: low
- Why: Archived CE-003 residual (real-network loss behavior) and the endstate §17 sizing estimates.
- Scope: rig; dated evidence file.
- Steps:
  1. One 10k-client gateway run; per-cell CPU at target density; real-network loss and RTT behavior of per-datagram acks.
  2. Record in a dated evidence file; amend endstate §17 with measured figures.
- Exit test: the evidence file exists with the 10k-client run.
- Gate: G-md.

## 11. Phase 8: full game API and ports

**Goal.** The endstate game-author API (cached typed handles, `Res[T]` with codecs and n-way split and merge, `Emit[T]`, `CellMsg[T]`, explicit phases with generated access sets, one despawn, Kinds with `opt` and `Extend`, `Derive`, the `WorldPos` boundary type, input contracts, prediction kernels), the `mmkvet` analyzer suite with performance rules, generated zero-alloc scaffolds, persistence tooling, examples as out-of-prefix modules, and every example ported; then the facade's `Register*` functions are deleted. Recommendation §8 Phase 8; addendum 2 items 1–5; [endstate §5, §11, §13–§16](endstate.md).

**Exit criteria.** Zero `pkg/*` imports from examples; zero `mmkvet` findings; every system and handler has a `mmotest.RunSystem` zero-alloc test; facade at most 130 exported symbols.

**Verification gate.** Space's tests (246 at the last count), cube3d 3D fixtures, 4node e2e, protocol diff review, bot-load, the replay test, the workspace-matrix archtest, G-pg, G-ts, G-admin.

**Landing notes.** Port examples one at a time in the order simple, cube3d, 4node-basic, space. MOD-8.24 deletes the old functions only at zero callers.

**Traps.**

- `--dump-schema` (now `mmokit gen`) pins layout, not emission; assert each ported example's built systems (archived §7.5.7).
- Never put a `net:` tag on a core component field (archived §7.5.5); `nocoretag` enforces it.
- `QueryCollisions` ranges a Go map (`pkg/spatial/grid.go:271`); contacts must not depend on iteration order (archived §7.4); `maprange` warns.
- Spawn-time config copies and `mmokit:"local"` fields lose state on transfer today; `Derive` must cover every such copy before the tag is deleted ([`AGENTS.md`](../../../AGENTS.md) §6).
- Positions stay in the base-cell frame; never remap on split ([endstate §5.4](endstate.md)).
- If D1 deferred the 2D/3D 4b remainder behind this phase, the projectile double integration is fixed once, in MOD-8.21, not patched separately.

### Phase 8 units

#### MOD-8.1 — `Col[T]` cached handles

- Status: open
- Depends on: Phase 6
- Estimate: 1.5 · Risk: med
- Why: `mmokit.Get/Has/Set` build a `Map1` per call, about 29× a cached handle, at 193 space call sites ([evidence §4.2](evidence.md); [endstate §5.1](endstate.md)).
- Scope: `components.go:18,35,76`; `commands.go:33,56`.
- Steps:
  1. `Col[T]` System fields hold cached handles: `GetOwned`, `View` (deep value copy), symmetric deferred `Add`/`Remove`; `ColOf[T](stage)` for cold paths.
- Exit test: `BenchmarkComponentGet` `Col` path ≤2 ns and 0 allocs; `TestColGetOwnedRejectsReplica`.
- Gate: G-bench `BenchmarkComponentGet` `./internal/facadetest`; G-vet; G-test.

#### MOD-8.2 — `Res[T]` with codec and n-way split and merge

- Status: open
- Depends on: MOD-8.1
- Estimate: 2 · Risk: high
- Why: Side tables are lost on split (POI rosters, dungeon chambers, docking states) ([evidence §6.8](evidence.md); [endstate §13.3](endstate.md)).
- Scope: `AddState`/`State[T]` (`state.go:13,22`); split, merge and migrate payloads; `persist:"cell"` checkpoints.
- Steps:
  1. `Res[T]` with a generated codec carried by split, merge and migrate; `Split(children, childOf)` and `Merge(donors)` required unless the type embeds `ProcessGlobal`.
- Exit test: `TestResSurvivesSplitMergeMigrate` in `internal/facadetest`.
- Gate: G-race; G-vet; G-test.

#### MOD-8.3 — `Emit[T]` and `CellMsg[T]`

- Status: open
- Depends on: MOD-8.1, MOD-6.6
- Estimate: 2 · Risk: med
- Why: Cross-seam effects need a NetID-routed message, not writes into replicas ([endstate §5.2, §13.3](endstate.md)).
- Scope: event emission and the typed cross-cell message codec (today keyed by Go type-name strings, [evidence §3.5](evidence.md)).
- Steps:
  1. `CellMsg[T]{To: ref}` routes by NetID through the presence index and topology snapshot; forwarded once, then dropped with a counter.
  2. `Emit[T]` with an anchor sends to viewers whose AoI contains it.
- Exit test: `TestCellMsgFollowsMovedTarget` in `internal/facadetest`.
- Gate: G-race; G-vet; G-test.

#### MOD-8.4 — Explicit tick phases and generated access sets

- Status: open
- Depends on: MOD-8.1
- Estimate: 2 · Risk: med
- Why: Registration order is semantic today ([`AGENTS.md`](../../../AGENTS.md) §5); the endstate validates order and conflicting writes at startup ([endstate §4.1, §14 item 2](endstate.md)).
- Scope: `pkg/engine/loop.go` phases; generator emits read and write sets per system.
- Steps:
  1. Phases `Input`, `Simulate`, `Lifecycle`, `PostFlush`, `Snapshot`, `Replicate`, `Send`; `.After()`/`.Before()` validated.
  2. Startup rejects conflicting writes without an order.
- Exit test: `TestPhaseOrderValidatedAtStartup` and `TestConflictingWritesRejected`.
- Gate: G-vet; G-test.

#### MOD-8.5 — One idempotent despawn

- Status: open
- Depends on: MOD-8.1
- Estimate: 1 · Risk: med
- Why: Three despawn paths with different timing ([evidence §4.5](evidence.md)).
- Scope: `mmokit.Despawn`, `Stage.MarkForRemoval` (`pkg/universe/stage.go:761`), `RemoveEntityNow` (`pkg/engine/engine.go:258-383`), `Commands().Despawn` (`pkg/universe/commands.go:27-39`).
- Steps:
  1. Keep `Commands().Despawn`, idempotent, true only the first time per tick; despawning a non-owned entity returns false and counts.
  2. Delete the other two paths and migrate callers.
- Exit test: `TestDespawnIdempotentAndOwnedOnly`.
- Gate: G-ark; G-vet; G-test.

#### MOD-8.6 — Kinds with `opt`, presence bitmask and `Extend`; generated spawn

- Status: open
- Depends on: MOD-8.1
- Estimate: 2 · Risk: high
- Why: `mmokit:"optional"` has two meanings and an entity gains a zero component on its first crossing ([endstate §5.3](endstate.md); [`AGENTS.md`](../../../AGENTS.md) §6).
- Scope: `kindreg.go`; `Stage.Spawn` (`pkg/universe/spawn.go:46`).
- Steps:
  1. Kinds declare every component; `opt` reserves fields plus a presence bitmask field that replicates, transfers and persists.
  2. Runtime `Add` of an undeclared component is rejected with an error and a counter; `Extend` composes across modules.
  3. Generated `Kind.Spawn(cmds, …) Ref`; `Stage.Spawn` allowed only in genesis hooks.
- Exit test: `TestOptPresenceSurvivesTransfer` and `TestUndeclaredAddRejected`.
- Gate: G-schema (named layout change; D7 applies only to this unit's declared presence field); G-race; G-vet; G-test.

#### MOD-8.7 — `Derive` and `xfer:"derive"`

- Status: open
- Depends on: MOD-8.6
- Estimate: 1.5 · Risk: med
- Why: Partition awareness leaks into games (`FinishTransferSpawn`, derived-stat caching) ([endstate §13.3](endstate.md)).
- Scope: `mmokit:"local"` fields; space `FinishTransferSpawn` and `ApplyEquipmentStats`.
- Steps:
  1. Fields tagged `xfer:"derive"` are recomputed by the generated `Derive(*Bundle, cfg)` on spawn, arrival and `config set` of any referenced tunable.
- Exit test: `TestDerivedFieldsRecomputedOnArrivalAndConfigSet`.
- Gate: G-vet; G-test.

#### MOD-8.8 — `WorldPos` boundary type; fold `pkg/coords`

- Status: open
- Depends on: MOD-8.2
- Estimate: 1.5 · Risk: med
- Why: Positions are base-cell-relative float32; anything leaving the cell's frame needs absolute coordinates ([endstate §5.4](endstate.md)).
- Scope: `pkg/coords/coords.go:13,22`; `Res`, persistence, `CellMsg` and op response types.
- Steps:
  1. `mmokit.WorldPos` (float64 absolute) with `s.ToWorld`/`s.FromWorld`; replace `coords.WorldPos`; fold the rest of `pkg/coords` into `internal/spatial`.
- Exit test: `TestWorldPosRoundTripAcrossBaseCells`.
- Gate: G-vet; G-test.

#### MOD-8.9 — Input contracts

- Status: open
- Depends on: MOD-8.6
- Estimate: 1.5 · Risk: med
- Why: [endstate §8](endstate.md): the generated decoder checks range and NaN and enforces declared rate and delivery before the handler runs.
- Scope: input tags (`net:"input,rate=…,delivery=…"`); gateway token buckets.
- Steps:
  1. Generated checks; gateway token bucket per declared rate; rejections counted, logged and rate-limited.
- Exit test: `TestInputRateEnforcedAtGateway` and `TestInputNaNRejected`.
- Gate: G-race; G-vet; G-test.

#### MOD-8.10 — Prediction kernels as Module elements

- Status: open
- Depends on: MOD-8.4
- Estimate: 1.5 · Risk: med
- Why: Space's `web/src/prediction.ts` mirrors `system_ship_dynamics.go`, held by one golden; a Unity client would need a third copy ([evidence §8.2](evidence.md); [endstate §7.5](endstate.md)).
- Scope: `examples/space/internal/game/system_ship_dynamics.go`; `examples/space/web/src/prediction.ts`; `shipdyn_golden_test.go`.
- Steps:
  1. `mmokit.Kernel` names a pure Go function; the generator emits golden vectors and TS and C# stub signatures; CI asserts the hand ports match.
- Exit test: kernel vectors asserted under bun and dotnet.
- Gate: G-ts; G-cs; G-vet; G-test.

#### MOD-8.11 — `mmkvet` correctness analyzers

- Status: open
- Depends on: MOD-8.6
- Estimate: 2 · Risk: med
- Why: Prose invariants become checks ([endstate §15.1](endstate.md)).
- Scope: new `tools/mmkvet`: `protofields` (`add_system.go:8-11`), `noescape`, `nostructural`, `nocoretag`, `rawentity` (replaces `scripts/no_ark_in_game.sh`), `simclock`; `just check` runs them.
- Steps:
  1. Implement with `analysistest` fixtures; replace `just lint-no-ark` with `rawentity` and update `AGENTS.md` §5, §11.
- Exit test: `analysistest` suites per analyzer in `tools/mmkvet`.
- Gate: G-check; G-vet; G-test; G-md.

#### MOD-8.12 — `mmkvet` partition and performance analyzers

- Status: open
- Depends on: MOD-8.11
- Estimate: 2 · Risk: med
- Why: Addendum 2 item 5: the slow patterns actually found in game code are API-shape problems no compiler catches ([endstate §14 item 5](endstate.md)).
- Scope: `sidetable`, `cellcoord`, `hotalloc` (`make`, unannotated `append`, map literals, closures, boxing, `fmt`, `time.Now`, nested `Iter` without a spatial query), `maprange` (warn); `//mmk:scratch` annotation.
- Steps:
  1. Implement; run on all examples; fix or annotate every finding.
- Exit test: `analysistest` suites; zero findings on the tree.
- Gate: G-check; G-vet; G-test.

#### MOD-8.13 — Generated per-system zero-alloc scaffold

- Status: open
- Depends on: MOD-8.4, MOD-0.5
- Estimate: 1 · Risk: low
- Why: Addendum 2 item 3: every new system's generated test calls `mmotest.RunSystem` ([endstate §13.1, §14 item 3](endstate.md)).
- Scope: `mmokit gen` output; `mmotest`.
- Steps:
  1. `go generate` writes a `_test.go` scaffold per new system; inputs, ops and `CellMsg` handlers get the same gate.
  2. Empty the MOD-0.5 ratchet table.
- Exit test: a fixture system that allocates fails its generated test.
- Gate: G-vet; G-test.

#### MOD-8.14 — Per-system budget dashboard and alert

- Status: open
- Depends on: MOD-0.6, MOD-5.9
- Estimate: 1 · Risk: low
- Why: [endstate §12](endstate.md): per-system time and allocations appear in the admin dashboard with an alert at a configured share of the tick.
- Scope: `web-admin`; admin metrics read path.
- Steps:
  1. Dashboard panel; alert threshold per game.
- Exit test: `web-admin` component test for the panel.
- Gate: G-admin (with `just admin-build`); G-vet; G-test.

#### MOD-8.15 — One migration runner with module tracks

- Status: open
- Depends on: MOD-1.7
- Estimate: 1.5 · Risk: med
- Why: WS-010: migrations run embedded at startup with no rolling story ([endstate §11](endstate.md)).
- Scope: `ext/postgres` migrations; example `internal/persist` migrations.
- Steps:
  1. One runner, a track per module, expand and contract phases documented.
- Exit test: a `pgtest` that applies expand, runs old and new code, then contract.
- Gate: G-pg; G-vet; G-test.

#### MOD-8.16 — Generated persistence DTOs and epoch-fenced saves

- Status: open
- Depends on: MOD-8.15, MOD-6.6
- Estimate: 2 · Risk: high
- Why: Space has four equipment representations and four `BankContents` builders ([evidence §6.7](evidence.md)); the player flusher has no epoch fence, the clone-and-loot class ([endstate §11](endstate.md)).
- Scope: `persist:"player"` tags; `examples/space/internal/persist/repository.go`.
- Steps:
  1. Generate DTOs and converters; every save carries `(epoch, saveTick)` with a fenced `UPDATE`.
  2. At handoff commit the source flushes or abandons its pending write.
- Exit test: `TestDelayedSourceFlushCannotRollBack` (`pgtest`).
- Gate: G-pg; G-vet; G-test.

#### MOD-8.17 — Examples as out-of-prefix modules; workspace archtests

- Status: open
- Depends on: MOD-8.11
- Estimate: 1.5 · Risk: med
- Why: Only out-of-prefix module paths make the compiler forbid root-`internal/` imports ([endstate §16](endstate.md)).
- Scope: `examples/*/go.mod` (`github.com/mmokit/<name>`), `go.work`; CI matrix; `just check`; package-limit and pointer-free archtests.
- Steps:
  1. Split modules; `just check` and CI iterate `go list -m -json`.
  2. Archtests: every `go.work` module in the CI matrix; depguard facade-only; at most 800 lines per non-generated file and 6k per package with dated exceptions; session and player record types pointer-free.
- Exit test: `TestEveryWorkspaceModuleInCI`, `TestPackageLimits`, `TestSessionRecordsPointerFree` in `internal/archtest`.
- Gate: G-check; G-race; G-vet; G-test.

#### MOD-8.18 — Port `examples/simple`

- Status: open
- Depends on: MOD-8.1 to MOD-8.9
- Estimate: 0.5 · Risk: low
- Why: Smallest consumer first.
- Scope: `examples/simple`.
- Steps:
  1. Port to `Module`, `Col`, `Res`; no `pkg/*` imports.
- Exit test: simple's tests; protocol diff reviewed.
- Gate: G-check; G-vet; G-test.

#### MOD-8.19 — Port `examples/cube3d`

- Status: open
- Depends on: MOD-8.18
- Estimate: 1 · Risk: low
- Why: The 3D reference process.
- Scope: `examples/cube3d`.
- Steps:
  1. Port; keep the 3D fixtures and `aoi_test.go`.
- Exit test: cube3d tests, including split and AoI.
- Gate: G-check; G-ts; G-vet; G-test.

#### MOD-8.20 — Port `examples/4node-basic`

- Status: open
- Depends on: MOD-8.19
- Estimate: 1.5 · Risk: med
- Why: Distributed roles, chat, echo and bots; no `coord.Cells`.
- Scope: `examples/4node-basic`.
- Steps:
  1. Port; bots use the Go SDK and topology views only.
- Exit test: 4node e2e.
- Gate: G-check; G-race; G-pg; G-ts; G-vet; G-test.

#### MOD-8.21 — Port space part 1: per-cell state into `Res`

- Status: open
- Depends on: MOD-8.20
- Estimate: 2 · Risk: high
- Why: POI rosters, dungeon chambers and docking states duplicate or stop on split and merge; `time.Now()` drives POI and dungeon timers ([evidence §6.8](evidence.md)).
- Scope: `examples/space/internal/game/game.go:47`, `system_poi.go:93-212`, dungeon chamber system, `GameWorld`.
- Steps:
  1. Move `GameWorld` side tables into `Res[T]` with split and merge; timers on `s.Clock()`.
  2. If D1 left the projectile double integration unfixed, fix it here once (trap).
- Exit test: `TestPOISurvivesSplitWithoutDuplicateRoster` and `TestDungeonChamberTicksAfterMerge`.
- Gate: G-check; G-race; G-pg; G-vet; G-test.

#### MOD-8.22 — Port space part 2: handles, owner fields, DTOs

- Status: open
- Depends on: MOD-8.21, MOD-8.16
- Estimate: 2 · Risk: med
- Why: 193 `Get` and 28 `Has` sites; per-viewer owner-state re-encode (`examples/space/internal/game/system_network.go:110-283`); WS-001 (3), the mirrored but unread `PlayerInput.Sequence`.
- Scope: space game layer; `examples/space/internal/component/components.go:240`; `input_handlers.go`.
- Steps:
  1. Migrate to `Col`; owner-scoped `net:"…,owner"` fields replace the re-encode; collapse equipment and bank representations; durations in `mmokit.Time`.
  2. Make `PlayerInput.Sequence` authoritative or delete it.
- Exit test: space's full test suite; bot-load smoke.
- Gate: G-check; G-race; G-pg; G-ts; G-vet; G-test.

#### MOD-8.23 — Space web app imports

- Status: open
- Depends on: MOD-8.22
- Estimate: 1 · Risk: low
- Why: The web app should import only `@mmokit/client` and its generated SDK; `@bufbuild/protobuf` is unused ([evidence §6.7](evidence.md)).
- Scope: `examples/space/web/package.json`, `examples/4node-basic/web/package.json`, source imports.
- Steps:
  1. Re-point imports; remove unused dependencies with bun.
- Exit test: `bun run typecheck && bun test && bun run build` in each web app.
- Gate: G-ts; G-vet; G-test.

#### MOD-8.24 — Delete `Register*`, shrink `Stage`, retire old tags

- Status: open
- Depends on: MOD-8.18 to MOD-8.23
- Estimate: 1.5 · Risk: med
- Why: Strangler deletion commit for Phase 8 ([endstate §13.2](endstate.md)).
- Scope: `RegisterKind`, `HandleClient`, `RegisterEvent`, `RegisterOp`, `HandleAll`, `process.AddSystem`, `process.OnPlayerJoin`, `AddState`/`State[T]`; `Stage` exported methods (83 today); `SetOnTransferReceived`-style callbacks, the facade's `TransferFrame` alias they need (kept by MOD-1.9), and `Stage.FromSplit` (`pkg/universe/stage.go:510`); tags `mmokit:"local"`, `mmokit:"optional"`, `net:"…,initial"`; `NewQuery` (`query.go:36-39`), whose cold-path callers move to `ColOf[T]` or system `Query` fields in the ports.
- Steps:
  1. Delete at zero callers; `TestFacadeExportCount`'s `maxFacadeDocEntries` lowered to 130 and `maxFacadeIdentifiers` with it.
  2. Rewrite `docs/mmokit-guide.md` and `AGENTS.md` §6 for the endstate API.
- Exit test: `TestFacadeExportCount` in `internal/archtest`, `maxFacadeDocEntries` (the `go doc -short .` entry count) ≤130.
- Gate: G-check; G-schema; G-vet; G-test; G-md.

#### MOD-8.25 — Runnable `Example` documentation

- Status: open
- Depends on: MOD-8.24
- Estimate: 1 · Risk: low
- Why: WS-014: zero `func Example` tests; examples written against the deleted API would be throwaway.
- Scope: facade packages; `docs/mmokit-guide.md`.
- Steps:
  1. `Example` tests for Module, `Col`, `Res`, `CellMsg`, `Kind.Spawn`; doclint checks the guide's identifiers.
- Exit test: `go test -run Example ./...` passes.
- Gate: G-vet; G-test.

#### MOD-8.26 — Deterministic replay

- Status: open
- Depends on: MOD-8.3, MOD-8.4
- Estimate: 1.5 · Risk: med
- Why: [endstate §13.3](endstate.md): `mmotest.Replay(snapshot, log)` is deterministic because the log records the full cell inbox.
- Scope: `mmotest`; cell inbox recording.
- Steps:
  1. Record client inputs, border frames, handoffs, `CellMsg`, op requests and acks; replay reproduces state bit-exactly.
- Exit test: `TestReplayReproducesSpaceCell` in `mmotest`.
- Gate: G-vet; G-test.

#### MOD-8.27 — `default.pgo` from bot-load

- Status: open
- Depends on: MOD-8.22
- Estimate: 0.5 · Risk: low
- Why: [endstate §4.7](endstate.md); PGO is worth roughly 2–14% CPU ([evidence §9.6](evidence.md)).
- Scope: `default.pgo` per example `main` package; a justfile recipe to refresh it.
- Steps:
  1. Capture a CPU profile from the bot-load smoke; commit as `default.pgo`.
- Exit test: G-bench `BenchmarkHost32Cells` with and without PGO recorded in a dated evidence file.
- Gate: G-bench `BenchmarkHost32Cells` `./pkg/universe`; G-vet; G-test.

## 12. Phase 9: control plane

**Goal.** A single-writer coordinator actor with async commit-plan continuations and clock sync off the mailbox; topology deltas; one placement controller with leases; three-phase handoff; a defined failure model (restart by re-registration, orphan genesis, gateway resume tickets); admin verbs in `ext/admin`; and `pkg/universe` dissolved into `internal/*`. Recommendation §8 Phase 9 units (b)–(h); [endstate §10, §12](endstate.md).

**Exit criteria.** `pkg/universe` is gone; the coordinator imports no Ark, PostgreSQL or auth (today `pkg/universe/coordinator.go:249,406,478`); a software deploy is a control-plane operation that halts and aborts safely (MOD-9.16).

**Verification gate.** `-race` concurrent-commit test, kill-host-mid-commit chaos test, coordinator-restart test, lost-handoff-ack test, kill-host-mid-deploy chaos test, G-admin, bot-load, G-race.

**Landing notes.** The actor first wraps existing control state behind a mailbox (MOD-9.2); each later unit merges alone. MOD-9.5 deletes the three placement loops.

**Traps.**

- Never roll back the handoff epoch on an accept timeout: border frames with the bumped epoch already shipped (archived CE-004).
- Never restore `HostRegistry` owned cells blindly on reconnect; `CellReady` ownership arbitration is the safety-critical slice (archived CE-004).
- An admitted re-registration performs the full field refresh (a restarted host advertises a new port); same-ID rejection needs the kill channel, `Local` and `State != Dead` with heartbeat age (archived CE-006 criterion 9).
- A wire-sourced `Caller` fails closed (grants deleted from the wire; `InvokeAsPeer`) (archived CE-006 criterion 10).
- `ctx.DonorIDs` is local-only; `populateCell` uses the returned ConnID; `activeUsers` survives handoff (MOD-0.38 rows).

### Phase 9 units

#### MOD-9.1 — Topology deltas

- Status: open
- Depends on: Phase 8, MOD-2.6a
- Estimate: 2 · Risk: med
- Why: Full peer-list broadcast caps the cluster at tens of peers ([endstate §10.3](endstate.md)); archived CE-004 desired-state reconciliation (first half).
- Scope: `internal/topo`; coordinator broadcast paths.
- Steps:
  1. `TopologyDelta{from, to, ops}`; full snapshot only on (re)register; versioned apply on hosts.
  2. Delete the full peer-list broadcast.
- Exit test: `TestTopologyDeltaConvergesFromAnyVersion` in `internal/topo`.
- Gate: G-race; G-vet; G-test.

#### MOD-9.2 — Coordinator actor with a typed mailbox

- Status: open
- Depends on: MOD-9.1
- Estimate: 2 · Risk: high · concurrency
- Why: [endstate §10.1](endstate.md) single-writer coordinator.
- Scope: new `internal/coord`; existing control state in `pkg/universe` (`ControlPlane`, registries, commit orchestrator).
- Steps:
  1. Wrap control state behind a single-goroutine actor; every mutation is a mailbox message.
- Exit test: `TestConcurrentCommitsSerializeThroughActor` under `-race`.
- Gate: G-race; G-vet; G-test.

#### MOD-9.3 — Async plan continuations; clock sync off the mailbox

- Status: open
- Depends on: MOD-9.2
- Estimate: 2 · Risk: high · concurrency
- Why: No step may block the actor; queued clock replies would skew offsets ([endstate §10.1](endstate.md)).
- Scope: commit-plan steps that fan out `RunOnLoop` scans or host RPCs; clock sync handler.
- Steps:
  1. Steps post results back as continuations.
  2. Serve clock sync from lock-free atomics outside the mailbox.
- Exit test: `TestActorNeverBlocksOnPlanStep`; `TestClockSyncLatencyIndependentOfCommits`.
- Gate: G-race; G-vet; G-test.

#### MOD-9.4 — Generic `peerRegistry[T]`

- Status: open
- Depends on: MOD-9.2
- Estimate: 1.5 · Risk: med
- Why: Parallel host and gateway registries and copied control handlers ([evidence §6.6](evidence.md)); archived CE-004 residual (`CoordRegistry.Register` rejects a duplicate InstanceID, so a re-announce to a coordinator that still holds the entry is logged as a rejection, and there is no `Upsert`; `pkg/service/registry_coord.go:39`).
- Scope: `pkg/universe/host_registry.go:85-355`, `gateway_registry.go:75-231`; `pkg/universe/mesh_control_server.go:623-677,959-1039`; `pkg/service/registry_coord.go`.
- Steps:
  1. One generic registry with per-kind extras; full field refresh on admitted re-registration (trap); `Upsert` for service re-announce.
- Exit test: `TestReRegistrationRefreshesAllFields` and `TestServiceReannounceNoDuplicateRejection`.
- Gate: G-race; G-vet; G-test.

#### MOD-9.5 — One placement controller with leases

- Status: open
- Depends on: MOD-9.3, MOD-3.3, MOD-0.6
- Estimate: 2 · Risk: high
- Why: WS-009: three placement loops coexist (`partitionMonitor`, `rebalanceLoop`, `assignmentEngine`) ([endstate §10.1–§10.2](endstate.md)).
- Scope: `pkg/universe/partition_monitor.go`, `rebalance.go`, `coord_assignment.go`; per-cell leases.
- Steps:
  1. One controller emits Split, Merge and Migrate intents from load, dilation factor and per-system budget telemetry.
  2. Per-cell leases exclude overlapping plans (never a substitute for epoch fencing).
  3. Delete the three loops.
- Exit test: `TestPlacementControllerSplitsDilatedCell`; `TestLeaseExcludesOverlappingPlans`.
- Gate: G-race; G-vet; G-test.

#### MOD-9.6 — Generic commit-step constructors

- Status: open
- Depends on: MOD-9.3
- Estimate: 1 · Risk: low
- Why: Commit-step duplication across split, migrate and merge builders ([evidence §6.6](evidence.md)).
- Scope: `pkg/universe/commit_builders_{split,migrate,merge}.go`, `cell_transfer_commit.go`.
- Steps:
  1. `ApplyRegistryDelta`, `BroadcastPeerList`, `ReleaseHost` as generic constructors keeping distinct commit-log names.
- Exit test: commit-log names unchanged in existing s7 tests.
- Gate: G-race; G-vet; G-test.

#### MOD-9.7 — Three-phase handoff

- Status: open
- Depends on: MOD-9.3
- Estimate: 2 · Risk: high · concurrency
- Why: WS-012: the destination promotes at the commit tick even if its acceptance is lost; dedup state can be evicted (`pkg/universe/stage.go:151-161`); closes archived CE-004's bounded double-authority residual ([endstate §10.5](endstate.md)).
- Scope: handoff driver and stage handoff state.
- Steps:
  1. The destination gates promotion on a source-sent Commit; never roll back the epoch (trap).
- Exit test: `TestLostHandoffAckNeverDoubleAuthority`.
- Gate: G-race; G-vet; G-test.

#### MOD-9.8 — Incremental NetID presence index; invariants on by default

- Status: open
- Depends on: MOD-9.2
- Estimate: 1.5 · Risk: med
- Why: Sequential `RunOnLoop` scans per commit make invariants expensive, so they default off (`pkg/universe/integrity.go:20`) ([endstate §10.4](endstate.md)).
- Scope: `pkg/universe/integrity.go`; per-cell presence index.
- Steps:
  1. Maintain the index incrementally; `InvariantLog` default.
- Exit test: `TestInvariantsOnByDefaultCheap` (commit latency budget).
- Gate: G-race; G-vet; G-test.

#### MOD-9.9 — Coordinator restart by re-registration

- Status: open
- Depends on: MOD-9.4, MOD-9.5
- Estimate: 2 · Risk: high
- Why: [endstate §10.5](endstate.md) failure model; archived CE-004 desired-state reconciliation (second half). D3: no HA.
- Scope: `internal/coord` persistence (NetID lease high-water marks, placement epoch only).
- Steps:
  1. Rebuild assignment from host re-registration through `CellReady` arbitration (trap); rebuild sessions from gateways; hosts keep ticking; in-flight plans abort and retry.
- Exit test: `TestCoordinatorRestartRebuildsFromReRegistration`.
- Gate: G-race; G-vet; G-test.

#### MOD-9.10 — Host death, genesis and rolling logic swap

- Status: open
- Depends on: MOD-9.9, MOD-8.2
- Estimate: 1.5 · Risk: high
- Why: [endstate §10.5](endstate.md): orphaned cells run genesis; `Res` restores from checkpoints; logic hot-swap is a rolling migrate.
- Scope: orphan reassignment; genesis hooks; `persist:"cell"` restore.
- Steps:
  1. Genesis runs only on orphan reassignment, never on split or merge results.
  2. Test a manual rolling host replacement (`host.drain` per old host) requiring an equal fingerprint; MOD-9.16 turns it into an orchestrated deploy.
- Exit test: `TestKillHostMidCommit` (chaos) and `TestOrphanGenesisNotOnSplit`.
- Gate: G-race; G-pg; G-vet; G-test.

#### MOD-9.11 — Gateway resume tickets

- Status: open
- Depends on: MOD-9.9
- Estimate: 1.5 · Risk: med
- Why: WS-007: a gateway crash drops sessions ([endstate §10.5](endstate.md)).
- Scope: gateway session layer; HTTPS ticket issuance.
- Steps:
  1. HTTPS-issued resume ticket valid on any gateway; the host keeps the entity in disconnect grace.
- Exit test: `TestResumeOnAnotherGatewayAfterCrash`.
- Gate: G-race; G-vet; G-test.

#### MOD-9.12 — Admin verbs to `ext/admin`, typed and table-only

- Status: open
- Depends on: MOD-1.7
- Estimate: 2 · Risk: med
- Why: 42 builtins in 3,748 lines, 8 returning text and 55 `fmt.Fprintf` calls, violate the console-table rule ([evidence §6.6](evidence.md); [endstate §12](endstate.md)).
- Scope: `pkg/universe/builtins_*.go`; new typed `cmdsys.Register[Args, Result]` ([endstate §12](endstate.md)) replacing `(*cmdsys.Registry).Register(cmd Command)` (`pkg/cmdsys/registry.go:22`).
- Steps:
  1. Move verbs; every result is table rows; wire-sourced `Caller` fails closed (trap).
- Exit test: `TestEveryVerbReturnsTable` in `ext/admin`.
- Gate: G-admin; G-race; G-vet; G-test.

#### MOD-9.13 — Re-target universe tests: cell and replication

- Status: open
- Depends on: MOD-9.7, MOD-9.8
- Estimate: 2 · Risk: med
- Why: About 31.6k lines of `pkg/universe` tests must follow the code into `internal/*` (recommendation §8 Phase 9 (h)).
- Scope: cell, stage, transfer, border tests → `internal/cell`, `internal/repl`.
- Steps:
  1. Move code and tests; no behavior change.
- Exit test: moved tests pass at their new paths; coverage not lower.
- Gate: G-race; G-vet; G-test.

#### MOD-9.14 — Re-target universe tests: coordinator, agent, topology

- Status: open
- Depends on: MOD-9.13
- Estimate: 2 · Risk: med
- Why: As MOD-9.13.
- Scope: coordinator, commit plans, registries → `internal/coord`, `internal/agent`, `internal/topo`.
- Steps:
  1. Move code and tests.
- Exit test: moved tests pass.
- Gate: G-race; G-vet; G-test.

#### MOD-9.15 — Re-target gateway and mesh; delete `pkg/universe`

- Status: open
- Depends on: MOD-9.14, MOD-9.11, MOD-9.12
- Estimate: 2 · Risk: med
- Why: Phase exit.
- Scope: gateway and mesh → `internal/gateway`, `internal/mesh`; `pkg/universe`.
- Steps:
  1. Move; delete `pkg/universe`; archtest `TestCoordImportsNoArkPgAuth`. The `Process.Harness*` test hooks (`pkg/universe/harness.go`, kept exported by MOD-1.8 because `mmotest` wraps them) leave the game-facing `Process` type.
  2. Rewrite `docs/architecture.md` and `AGENTS.md` §3, §7 for the new layout.
- Exit test: `TestCoordImportsNoArkPgAuth` in `internal/archtest`; `ls pkg/universe` fails.
- Gate: G-check; G-race; G-admin; G-pg; G-vet; G-test; G-md.

#### MOD-9.16 — Control-plane orchestrated zero-downtime deploys

- Status: open
- Depends on: MOD-9.15, MOD-9.10, MOD-3.14
- Estimate: 3 · Risk: high · concurrency
- Why: Logic hot-swap is a rolling host replacement ([endstate §10.5](endstate.md)), and MOD-1.1 deletes WASM, the only in-process swap. Today a roll is manual, one `host.drain` per host (`pkg/universe/builtins_host.go:140`), with nothing to gate it on health or to stop it safely. The owner decided on 2026-12-01 that deploys are driven by the control plane, and that the best zero-downtime strategy is designed before it is built.
- Scope: `internal/coord` (a deploy controller beside MOD-9.5's placement controller); host registration (build version, schema fingerprint); deploy verbs in `ext/admin`.
- Steps:
  1. Design first. Brainstorm the best zero-downtime software migration strategy with the owner before writing code: rolling host replacement (the endstate default) against blue-green host pools, canaries by region or cell, protocol-changing deploys (mixed-version gateways and clients), and how data migrations interleave (WS-010's expand/contract, MOD-8.15). Record the choice in an ADR and amend endstate §10.5 if it changes. Stop and ask the owner before step 2.
  2. Hosts register their build version and schema fingerprint; placement never moves a cell onto a host whose fingerprint the deploy does not allow.
  3. A deploy is a persisted control-plane object with its own epoch: the old hosts drain (no new placements) and cells migrate in batches. A coordinator restart resumes or aborts it (MOD-9.9).
  4. Health gates between batches: cell faults, tick p99 against the old hosts, handoff and ack failures, and player disconnects. A failed gate halts the deploy.
  5. Verbs `deploy.start`, `deploy.status`, `deploy.pause`, `deploy.resume` and `deploy.abort`. Abort migrates cells back to the old hosts, which stay up until the deploy commits. A failed migrate resumes its source (MOD-3.14); a host that dies mid-deploy falls to orphan reassignment (MOD-9.10).
- Exit test: `TestDeployHaltsAndAbortsOnHostDeath` (chaos): kill a new-version host mid-deploy; the deploy halts, every cell has exactly one owner, no player is lost, and abort returns every cell to the old version. `TestPlacementRefusesFingerprintMismatch`.
- Gate: G-race; G-admin; G-vet; G-test; G-md.

## 13. Phase 10: identity (deferrable)

**Goal.** OIDC for players and operators, and one identity path: two identity stores, two session stores and three audit sinks unified. Recommendation §8 Phase 10. Deferred to after Phase 9 by default (D2).

**Exit criteria.** One identity path; the admin RBAC matrix passes.

**Verification gate.** G-pg, the admin RBAC matrix test, G-admin.

**Landing notes.** Apply [`AGENTS.md`](../../../AGENTS.md) §4 security defaults throughout; never weaken an existing default (D4).

**Traps.**

- Console chat moderation is broken by design because `executeCommandRequest` forces `SourceMeshControl` (`pkg/universe/cmdsys_transport.go:351`); fixing it by preserving `Source` reopens a trust bypass (archived CE-006). It needs a real operator identity.

### Phase 10 units

#### MOD-10.1 — OIDC for players

- Status: open
- Depends on: Phase 9 (and D2)
- Estimate: 2 · Risk: med
- Why: WS-003: `auth.identities` exists (`ext/auth/migrations/001_init.up.sql:27`) with no Go reader or writer.
- Scope: `ext/auth`.
- Steps:
  1. Authorization-code flow with PKCE; link identities to users.
- Exit test: OIDC flow test against a fake provider (`pgtest`).
- Gate: G-pg; G-vet; G-test.

#### MOD-10.2 — OIDC for operators

- Status: open
- Depends on: MOD-10.1
- Estimate: 1.5 · Risk: med
- Why: Operators use the same identity path.
- Scope: `ext/admin` login.
- Steps:
  1. Operator OIDC login mapped to grants.
- Exit test: operator OIDC test.
- Gate: G-pg; G-admin; G-vet; G-test.

#### MOD-10.3 — One identity store

- Status: open
- Depends on: MOD-10.2
- Estimate: 2 · Risk: high
- Why: Players and operators live in two stores.
- Scope: `ext/auth`, `ext/admin` persistence.
- Steps:
  1. Merge with an expand and contract migration (MOD-8.15).
- Exit test: migration `pgtest`; RBAC matrix.
- Gate: G-pg; G-vet; G-test.

#### MOD-10.4 — One session store

- Status: open
- Depends on: MOD-10.3
- Estimate: 1.5 · Risk: med
- Why: Two session stores with different revocation behavior.
- Scope: player and admin session stores.
- Steps:
  1. One store; revocation and sweeping as in MOD-0.12.
- Exit test: `TestRevocationUniformAcrossRoles`.
- Gate: G-pg; G-vet; G-test.

#### MOD-10.5 — One audit sink; operator identity on the console

- Status: open
- Depends on: MOD-10.4
- Estimate: 1.5 · Risk: med
- Why: Three audit sinks; archived CE-006 residual (console chat moderation over the wire).
- Scope: admin ring, cmdsys sink, auth audit; `ext/chat` console operator context (`operatorOpContext`, today `ext/chat/console.go:447`).
- Steps:
  1. One sink with structural redaction; console callers carry a real operator identity, so chat moderation works without trusting a forwarded `Source`.
- Exit test: `TestConsoleChatModerationWithOperatorIdentity`; RBAC matrix.
- Gate: G-pg; G-admin; G-vet; G-test.

#### MOD-10.6 — Remove the unimplemented MFA surface

- Status: open
- Depends on: MOD-10.3
- Estimate: 0.5 · Risk: low
- Why: MFA fields and errors exist with no implementation ([evidence §6.5](evidence.md)); an OIDC provider supplies MFA.
- Scope: `ext/auth`: `http.go:111-112,156,168`, `messages.go:24-25,48`, `repo.go:26` (`MFAEnabled`), `postgres_repo.go:47,80`.
- Steps:
  1. Delete; document that MFA comes from the identity provider.
- Exit test: `rg -n 'MFA' --type go` returns nothing in production code.
- Gate: G-vet; G-test.

## 14. Open-items mapping

Every open item migrated from the archived roadmap (verified against source on 2026-10-30) maps to plan units or stays in the [`docs/roadmap.md`](../../roadmap.md) §6 register. Unit Status is the item's status. When the last unit mapped to an item (or its mapped part) is `done`, remove that item's name from the roadmap §6 "Absorbed" paragraph (§0.2 step 7); its row here stays as the record.

| Item | Owner | Reason |
| --- | --- | --- |
| CE-007 | MOD-4.10, MOD-4.11 | Priority accumulator, byte and enter budget; close at MOD-4.10 |
| CE-010 | MOD-1.4, MOD-1.1 | 12 space `ForEach*` sites migrated; the two WASM sites die with WASM |
| CE-011 (NetID half) | MOD-0.24, MOD-6.6 | Stopgap alarm now; leased never-reused `uint64` NetIDs in v3 |
| CE-011 (allocation half) | MOD-0.1, MOD-0.4 | Benchmark suite and hard alloc gates; ratchets lowered by MOD-4.16 and MOD-6.13 |
| CE-008 residual: tick accumulator / overrun policy | MOD-3.3 | Time dilation, no catch-up |
| CE-008 residual: effective tick rate | MOD-0.31, MOD-3.1 | Honest metric now; effective rate on the rational clock |
| CE-008 residual: space TickRate literal | MOD-3.1, MOD-8.22 | Effective period now; `mmokit.Time` durations in the port |
| CE-008 residual: DispatchCellRoutedOp unsettled promise | MOD-3.3 | Typed `ErrCellStopped` |
| CE-008 residual: teardown gaps | MOD-0.22, MOD-3.4 (a); MOD-0.23 (b, c); MOD-0.18, MOD-2.6a (d) | Each gap has a unit |
| CE-008 residual: whole-millisecond tick period | MOD-0.32, MOD-0.33, MOD-3.1, MOD-3.2 | ADR and prototype in Phase 0, landed in Phase 3 |
| CE-003 residual | MOD-4.1a, MOD-4.1b, MOD-4.9, MOD-7.8 | Model test with loss; per-datagram acks; real-network measurement on the rig |
| WS-013 | MOD-4.9, MOD-6.8, MOD-6.10 | Server side on v2; client runtimes ack per sequence |
| WS-012 | MOD-9.7 | Three-phase handoff |
| CE-004 residual: CoordRegistry.Upsert | MOD-9.4 | Generic registry with `Upsert` |
| CE-004 residual: desired-state reconciliation | MOD-9.1, MOD-9.9 | Topology deltas; restart through `CellReady` arbitration |
| CE-005b residual | MOD-7.1 (rebinding); roadmap register (multi-use keys) | Multi-use keys are an accepted limitation owned by SECURITY.md limitation 1 (D10) |
| CE-006 residual: audit off by default | MOD-0.14 | Audit on by default (D5) |
| CE-006 residual: console chat moderation over the wire | MOD-10.5 | Needs a real operator identity |
| CE-006 residual: accepted trust limits | roadmap register | Accepted; owned by SECURITY.md limitation 2 (D10) |
| CE-002 residuals | MOD-5.7 (unchecked quantize decoders); roadmap register (accepted decode residuals) | Decoders deleted with the bot decoder; the accepted residuals stay documented decisions (D10) |
| WS-001 | MOD-6.7, MOD-6.9, MOD-6.10 (runtime), MOD-8.22 (part 3); roadmap register (parts 1, 2, 4) | Prediction quality criteria, scope beyond ship movement, and 3D prediction are product decisions |
| WS-002/4 | MOD-0.16 (a, c), MOD-0.12 (b), MOD-0.15 (d), MOD-0.9 (e) | Security fixes 17–19 plus #10 and #3 |
| WS-003 | MOD-10.1, MOD-10.2 | OIDC |
| WS-004 | MOD-1.1 | Superseded by deleting WASM; roadmap not-doing list keeps the record (endstate revisit: untrusted modding) |
| WS-005 | MOD-5.8, MOD-6.10, MOD-6.11, MOD-7.6; roadmap register (row 9) | Row 6 is external; row 8 is obsolete (ops generated from Modules); row 9, the WorldState accumulator, stays a deferred option |
| WS-006 | MOD-4.14 | Pool fan-out replaces "async serialization" |
| WS-007 | MOD-9.11 | Resume tickets |
| WS-008 | MOD-6.6 | Never-reused NetID; epoch becomes a server-internal fence |
| WS-009 | MOD-0.21a, MOD-9.5 | Stopgap now; one placement controller |
| WS-010 | MOD-8.15 | Migration runner with module tracks |
| WS-011 | roadmap register | Deliberately unscheduled; best started after Phase 8 so it validates the endstate API |
| WS-014 | MOD-8.25 | `Example` tests against the final API |
| §6.7 gate 2 | MOD-0.35 | Blocking fuzz with corpus retention |
| §6.7 branch protection | MOD-0.34 plus owner action (D6) | Only the owner can change GitHub settings |
| §6.7 race inventory residuals | MOD-0.34, MOD-1.1 (Tint), MOD-2.2 (serialize timeout), MOD-2.7 (`ensureBorderDispatcher`) | Each residual has a unit |
| 2D/3D phase 4b | roadmap register | Own track after Phase 4 by default (D1) |
| 2D/3D phase 5 | MOD-4.1a, MOD-4.1b, MOD-5.10; roadmap register (residual parity fixtures) | Both profiles in the model test and parity harness; the rest follows 4b |
| §7.7 | roadmap register | Ships with 4b; MOD-4.6 leaves `pkg/spatial.HashGrid` untouched so the query is not rewritten twice |
| 4b finding: projectile double integration | roadmap register; MOD-8.21 only if D1 defers 4b past Phase 8 | Fixed once, by 4b's swept-sphere migration |
| 2D/3D deferred residuals | MOD-5.5, MOD-6.2 (a); MOD-0.36 (b); MOD-0.38, MOD-4.13 (c); MOD-0.26 (d); roadmap register (e, f) | `Collider.Radius` contract and the empirical 2D Z clamp stay documented hazards; MOD-8.12 analyzers are the natural guard |
| §7.4 NavProvider | MOD-1.5 (pathfinding move); roadmap register (NavProvider) | A deferred framework seam; non-goal 5 keeps navmesh generation out of core |
| CE-009 latent: RouteGatewayLocal role gating | MOD-5.4 | `TestFingerprintsEqualAcrossPresets` makes role independence a test-time guarantee |
| §6.9.3 unit 5 | MOD-6.10 | The C# runtime is rewritten against regenerated goldens |
| Archived §8 rows | roadmap register (not-doing list) | Kept to prevent resurrection; pure history stays in the archive |
| MOD-0.18 finding: `Topology.Neighbors` has two guarding locks | MOD-2.6a | `Control.mu` becomes the one writer lock when the snapshot lands |
