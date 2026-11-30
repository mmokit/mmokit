# ADR-0001: Stay in Go; re-architect toward a data-oriented endstate

- **Status:** Accepted
- **Date:** 2026-10-30
- **Deciders:** project owner
- **Supersedes:** none

## Context

The owner set six goals for mmokit's endstate and asked whether reaching them requires leaving Go. The goals that bear on language are performance and scale (goal 1), game code that AI agents and humans can maintain long-term (goal 5), and tight integration with the TypeScript browser client and a Unity client (goal 6). Three further concerns were raised and measured before deciding:

- **60/120 Hz ticks.** Today's tick period is whole milliseconds by construction, so 60 Hz runs at 58.8 Hz and 120 Hz at 125 Hz (`pkg/engine/tick_schedule.go:19-30`), and the loop is driven by `time.NewTicker` (`pkg/engine/loop.go:126`).
- **WoW-scale density.** Whether a garbage-collected runtime caps entities per host or adds unacceptable tick tails.
- **AI-written game code.** Whether a stricter compiler would keep agent-written systems fast by default.

Four options were steelmanned and judged on three axes (performance/scale, authoring/clients, cost/longevity). Average scores: Go re-architecture **7.7**, Rust rewrite **4.8**, C#/.NET unified with Unity **4.8**, Rust or Go host with WASM game modules **4.2**. The decisive measured facts, each owned by the evidence document:

- The production replication path is the bottleneck, and it is a design problem. The same work rebuilt in plain Go is roughly an order of magnitude faster on one thread ([evidence §2](../programs/modernization/evidence.md)).
- Go-runtime-intrinsic cost is about 5–10% of today's tick. A language change buys an estimated 1.2–2x on the residual kernel after a Go redesign, about 2–3 ms; a 1:1 port of today's design buys less than the Go redesign does ([evidence §5](../programs/modernization/evidence.md)).
- At 120 Hz, GC cost tracks allocation rate, not entity count: pointer-free columns are noscan, and zero steady-state allocation means zero GC cycles. Go is 1.24–1.26x slower than C on compute-bound work and within 2–3% on memory-bound work; the density ceiling is DRAM bandwidth in both ([evidence §5.4-§5.10](../programs/modernization/evidence.md)).
- No verifier across nine subsystems found a hot path whose bottleneck is Go the language ([evidence](../programs/modernization/evidence.md)).

## Decision

We will keep mmokit in Go and rebuild its data plane, control plane and game-author API around data-oriented structures, as specified in the modernization [endstate](../programs/modernization/endstate.md) and executed by its [plan](../programs/modernization/plan.md). Rules that follow:

1. No server-side rewrite in another language, in whole or by subsystem, without a new ADR that cites a tripped revisit trigger below.
2. No cgo on the per-tick path. A narrow native or SIMD kernel, if ever justified, starts as Go `archsimd` or avo assembly, and next as a separate process behind the meshpb seam.
3. The cell loop allocates nothing in steady state, and long-lived session and player state is pointer-free (indices and flat records). These are gates, not guidelines.
4. Game code stays Go and reaches data only through framework-provided typed handles; the framework, not the compiler, owns performance-by-default.

## Consequences

**Where Go still loses, even with good design** ([evidence §5.11](../programs/modernization/evidence.md)):

- About 20–26% less compute on compute-bound kernels (bounds checks, no auto-vectorization).
- Any steady allocation brings GC mark windows; ticks overlapping them are 1.5–2.5x slower at p99.9.
- Stop-the-world pauses wait for every P, so on a saturated box one descheduled vCPU stalls every cell in the process.
- Memory is 2–5x a no-GC build (heap goal 2x live at GOGC=100, 5x at GOGC=400).
- `time.Sleep` wakes about 0.6 ms late at p50.

**Design rules that compensate**, each owned by the plan:

- Zero-allocation cell loop, enforced by `AllocsPerRun == 0` gates; GC then never runs in steady state.
- `GOMEMLIMIT` with tuned `GOGC`, one process per small group of cells, and CPU headroom so STW coupling stays in the quiet-box regime.
- Cell loops on a locked OS thread with `clock_nanosleep`, a rational or microsecond cluster clock so 60 and 120 Hz are exact, and an overrun policy using time dilation rather than catch-up spirals.
- Simulation rate decoupled from replication rate, with a per-viewer priority and byte budget. No shipped dense MMO replicates at 60–120 Hz; the bandwidth limit binds in every language.

**Performance-by-default for AI-written code.** Rust's compiler enforces memory safety and freedom from data races, not speed: a `.clone()` in a hot loop, `Arc<Mutex<_>>`, `Box<dyn Trait>`, per-tick collections and O(N^2) scans all compile, and agents fighting the borrow checker reach for exactly these. The slow patterns actually found in mmokit game code (a map built per `Get[T]` call at 193 sites, O(N_npc x N) scans, full owner state re-encoded every tick, side tables invisible to partitioning, `time.Now()` in simulation) are API-shape and missing-feature problems no compiler catches. Rust's real advantages are compile-time-checked component access, which enables safe automatic parallelism, and allocation cost that stays local instead of becoming shared GC pressure. The plan targets the actual failure modes instead:

- Data access only through cached typed handles (`Col[T]`, generated `Query`, `Res[T]`) and framework spatial queries (`Near`), so there is no slow path to reach for.
- Access declared in the System struct; codegen derives each system's read/write set, which gives the Bevy-style property to a future parallel scheduler and to analyzers.
- A per-system zero-allocation test in every generated system scaffold (`mmotest.RunSystem`), so an allocating system fails CI.
- Per-system tick-time and allocation telemetry with an alert at a configured share of the tick.
- `mmkvet` performance rules: allocation, closures, interface boxing, `fmt`, `time.Now`, map or slice fields on Systems, and nested `Iter` without a spatial query, inside `Update` and handlers.
- `AllocsPerRun` is a hard gate; ns/op stays advisory.

**What is kept.** The `pkg/universe` test corpus, which encodes years of handoff and replication bug fixes, carries forward as the oracle for the new pipelines. Go's fast build and `go vet` loop stays the authoring loop for agents and humans.

**What is accepted.** Client prediction code remains written per client language (Go server, TypeScript, C#), pinned by generated golden vectors, until a Unity revisit trigger fires.

## Alternatives considered

- **Rust rewrite (4.8).** Gains 1.2–2x on a residual kernel worth about 2–3 ms after the Go redesign. Costs a larger rewrite estimate, discards the universe test corpus, raises authoring cost for agents (borrow and lifetime failures are a documented model weakness), and depends on 0.x crates (bevy_ecs, lightyear, wtransport). A shared Rust client core across wasm and Unity native builds makes a worse TS API and multiplies Unity platform builds.
- **C#/.NET unified with Unity (4.8).** About Go parity on performance and keeps a GC. Unity CoreCLR has no production date and mobile and console stay on IL2CPP, so shared code is pinned to netstandard2.1 and C# 9 (`csharp/Mmokit.Sdk.Core/Mmokit.Sdk.Core.csproj:7-8`). The browser, which is the reference client, gains nothing. Its one real advantage, shared prediction kernels for Unity, is reachable without a server port through the kernel contract in the endstate.
- **Rust or Go host with WASM game modules (4.2).** Fixes none of the measured bottlenecks. Today's wazero path is 7.4–9.2x native on re-measure, takes about 0.85–1.06 s per cell load from bytes and costs about 3.2 MB per instance ([evidence §6.7](../programs/modernization/evidence.md)); it replaces a proven ECS with a home-grown store over movable linear memory. Hot reload, polyglot authoring and sandboxing are not among the owner's goals.
- **Zig, C++, Odin.** Not credible for a framework whose users write game code.

## Revisit triggers

Each is measured at target density on the scale rig, with the redesign in place: allocation-free cell loop and noscan heap.

1. **Compute-bound ticks.** Ticks exceed 80% of budget on compute-bound work that the measured 1.25x would rescue: reopen language choice for the kernel, starting with rule 2.
2. **GC tails.** GC-attributed overruns exceed 0.5% of ticks.
3. **Narrow kernel.** After the wire-v3 phase at production load, select/encode exceeds 30% of the tick *and* the fleet is cost-bound (over about 50 hosts with NIC headroom): try `archsimd` or avo, then a separate replication process.
4. **Intra-cell parallelism.** A hot cell cannot split further and simulation exceeds 50% of the tick: try a declared-access parallel scheduler in Go first; reopen language only if that fails.
5. **Unity-first.** Unity becomes the flagship client and two or more mirrored prediction kernels drift: ship a netstandard2.1 C# kernel library checked against the generated vectors.
6. **Browser prediction sharing.** A game's kernels exceed about 1k lines: evaluate TinyGo-to-wasm.
7. **WASM modules.** Only if untrusted modding becomes a goal.

## References

- [Modernization program](../programs/modernization/README.md): [endstate](../programs/modernization/endstate.md), [plan](../programs/modernization/plan.md), [evidence](../programs/modernization/evidence.md).
- [`roadmap.md`](../roadmap.md): the active-program summary and the "deliberately not doing" entry for other-language rewrites, which links here for triggers.
- [ADR-0002](0002-documentation-model.md): where this decision's status and evidence live.
