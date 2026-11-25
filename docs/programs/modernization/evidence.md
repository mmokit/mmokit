<!-- doclint: dated-snapshot -->
# Modernization evidence (snapshot, 2026-10-30)

This is the measured evidence and the verified findings behind the modernization program. [`endstate.md`](endstate.md) and [`plan.md`](plan.md) cite it as "evidence §N.M". [ADR 0001](../../adr/0001-stay-in-go.md) records the language decision these numbers support.

**This is a dated snapshot and is not maintained.** Every number was measured on 2026-10-30. Source citations (`path:line`) were re-checked against `main` at `f9e5ebf4` on the same day, and line numbers drift after that. When the code changes, re-measure with the committed benchmark suite (MOD Phase 0) and write a new dated evidence file. Do not edit numbers in this one. Unit status lives in [`plan.md`](plan.md), never here.

## 1. Method and environment

### 1.1 Environment

- **Hardware:** Intel i9-14900KF, 20 hardware threads (P-cores, E-cores and hyperthreads, scheduled by Windows).
- **OS:** WSL2, Linux 6.18.54.1-microsoft-standard-WSL2.
- **Toolchain:** go1.26.6 linux/amd64. `go.mod:3-5` declares `go 1.26.0`, toolchain go1.26.6. Dependencies: Ark v0.8.3, wazero v1.12.0, grpc v1.83.0, protobuf v1.36.12 (`go.mod:13-17`).
- **GC:** Go 1.26's default Green Tea collector was active. `runtime.tryDeferToSpanScan`, a Green Tea span-scan function, appears in the CPU profile. The i9-14900KF has no AVX-512, so Green Tea's extra GFNI gain does not apply.
- **GC tuning in the repo:** none. There are zero hits for `SetGCPercent`, `SetMemoryLimit`, `GOGC`, `GOMEMLIMIT`, `GOMAXPROCS`, automaxprocs or `LockOSThread` across `.go`, justfile, Dockerfile and YAML files. Defaults apply: GOGC=100 and no memory limit.

### 1.2 Harnesses (not committed)

None of the harnesses behind §2 to §5 are in the repository.

- **Replication and codec benchmarks** (§2, §3): two temporary files, `pkg/system/zz_modeval_bench_test.go` (`BenchmarkModEval_ReplicationTick`) and `./zz_modeval_bench_test.go`. Both were deleted and `git status --porcelain` came back clean. CPU and memory profiles were kept outside the repo.
- **ECS wrapper benchmark** (§4): a scratch `b_test.go` comparing `mmokit.Query` with Ark's typed `Filter2`, plus a raw `ecs.NewMap1` microbenchmark.
- **High-tick GC simulator** (§5): a standalone Go program (`gc/main.go`, built with `-ldflags=-checklinkname=0`) and a C baseline (`cbase/hitick.c`, `gcc -O3 -march=native`). Both live outside the repo.
- **Verifier reruns:** per-subsystem verifiers used `go test` overlays and scratch modules, and wrote nothing to the repo.

MOD Phase 0 commits a production-scale benchmark suite (see [`plan.md`](plan.md)), so later snapshots can be reproduced from the tree.

### 1.3 Noise caveats

- **WSL2 noise.** Run-to-run variation is about ±30%. One related bench measured 67 ms in one run and 107.7 ms in another. The headline 100v×1000e figure was 102 ms (range 101–118) in one session and 94.9 ms in a verifier's rerun. Treat absolute milliseconds as approximate and ratios as robust.
- **Contended box in §5.** A sibling agent's 8-worker benchmark overlapped most of the GC matrix and the first A/B run. A compact clean A/B was re-run afterwards, and the sibling reappeared during its first rep. §5 reports the median and the best rep. Noise only ever adds latency, so the best rep is the noise-robust estimate of what the code itself does.
- **Saturation at K=16.** The C baseline itself has 9% of ticks over budget at K=16 with no allocation. K=8 is the clean regime and K=16 is a stress test.
- **Worst-case scenario.** §2 measures one cell with dense AoI, where every viewer sees every entity. That is the worst case, not a typical load.
- **Models, not drop-ins.** The "Go floor" (§2.6) and the GC simulator (§5) model the target design. They are not implementations of it.
- **Excluded rows.** The 1v×256e moving rows were too noisy because of per-iteration `StopTimer`, so they are left out.

### 1.4 Corpus

This file is the committed digest of a working corpus produced in the 2026-10-30 evaluation session. The corpus itself is not in the repository. Section tags below name the corpus file each number comes from.

| Corpus file | Content |
| --- | --- |
| `measure.md` | Replication, codec and envelope benchmarks, CPU and allocation profiles, gctrace, attribution |
| `hitick_gc.md` | Go GC at 60/120 Hz with 100k–4M entities, against a no-GC C baseline |
| `hitick_research.md` | Sourced tick rates, bandwidth and GC practice in shipped games |
| `research.md` | Sourced language and runtime landscape (Go, Rust, C#/Unity, transports, comparable systems) |
| `areas.json` | Nine subsystem analyses (`findings[]`), each independently checked by a verifier (`verifications[]`, verdicts confirmed, partially-true or refuted, with corrections) |
| `mmokit-endstate-recommendation.md` | The adversarially reviewed endstate, revision 2, with reviewer caveats and two addenda. [`endstate.md`](endstate.md) is its maintained form |
| `proposal_*.md` | Four steelmanned options: re-architect in Go (adopted), Rust rewrite, unified C#, Rust host with WASM modules |

The pre-modernization roadmap cited below is now [`docs/archive/roadmap-2026-08.md`](../../archive/roadmap-2026-08.md).

## 2. Replication hot path

Source: `measure.md` §1–§3, §5, and the replication-subsystem verifications in `areas.json`.

### 2.1 Committed benchmarks and why they under-measure

The repository has six `func Benchmark` functions in total (re-counted at `f9e5ebf4`). Each row is `-benchmem -count=3`.

| Benchmark (file:line) | ns/op (3 runs) | B/op | allocs/op |
| --- | --- | --- | --- |
| `ReplicationSystem_Update/1_entity` (`pkg/system/replication_entry_bench_test.go:40`) | 5828 / 5850 / 5787 | 288 | 3 |
| `…/64_entities` | 14874 / 13785 / 13945 | 1400 | 5 |
| `…/256_entities` | 40755 / 40767 / 39392 | 5112 | 5 |
| `AutoReplicator_HashSnapshot` (`:79`) | 480 / 503 / 497 | 92 | 17 |
| `ApplyBorderFrame_LargeFrame`, 500 entries (`pkg/universe/border_replication_perf_test.go:14`) | 47500 / 50250 / 45696 | 9576 | 4 |
| `BorderFrame_EncodeDecodeRoundTrip`, 100 entries (`:44`) | 5108 / 5229 / 10564 | 12160 | 102 |
| `HandshakeCookieMint` (`pkg/net/udp_cookie_test.go:175`) | 339 / 799 / 762 | 80 | 2 |
| `Shield/native/{100,1k,10k}` (`internal/facadetest/wasm_system_bench_test.go:50`) | ~1.3–2.6k / ~4.4k / ~39k | 185 | 3 |
| `Shield/wasm/{100,1k,10k}` | ~5.4k / ~33k / ~304k | 2.6k / 21k / 207k | 12 |

`ReplicationSystem_Update` is structurally unrepresentative:

- It has **one viewer** and a hand-written 2-field replicator (`pkg/system/replication_test.go:20-34`).
- Its entities **never move** (`pkg/system/replication_allocation_test.go:61-105`), so it never produces a delta, and its writer discards the frame (`:64`).
- With a realistic reflected kind, the same 1v×256e static case costs 127 µs, not 40 µs. Its 5 allocs/op hides the ~20 allocs per pair seen under motion.
- The border benchmark reports bytes per entity using `14+18` (`border_replication_perf_test.go:36`), but the real DeltaBuf is 28 bytes (26-byte header plus a 2-byte count).

The engine, query, component and facade packages have **zero** benchmarks, which is why the overheads in §4 went unnoticed.

### 2.2 Production-scale frame construction

**Setup** (temporary harness, §1.2):

- V viewers, a subset of the E entities, all inside one AoI.
- A production-shaped kind with 6 bindings: `EntryPosition`, `QVelocity`, `QSize`, `QAngle`, a 7-field reflected `ComponentByID` component, and a `ComponentByID` initial-string component. `ComponentByID` is what `RegisterKind` uses (`kindreg.go:297-299`).
- The production `BinaryFrameWriter` (`pkg/system/frame_writer.go:66`) with AckReliable.
- "Moving" means every entity changes position, velocity and one scalar each tick, so every pair emits a delta. "Typed" swaps the reflected component for a hand-written binding with identical encodings.

Median of 3 runs:

| Scenario | ns/tick | ns/pair | B/tick | allocs/tick | allocs/pair | B/frame |
| --- | --- | --- | --- | --- | --- | --- |
| moving, reflect, 10v×250e | 2.50 ms | 1000 | 601 KB | 50,073 | 20 | 8,779 |
| moving, reflect, 50v×500e | 28.9 ms (23.8–40.0) | 1156 | 5.93 MB | 500,353 | 20 | 17,529 |
| **moving, reflect, 100v×1000e** | **102 ms** (101–118) | **1021** | **24.5 MB** | **2,000,903** | **20** | 35,029 |
| moving, typed, 50v×500e | 17.6 ms | 702 | 4.78 MB | 150,353 | 6 | 17,529 |
| moving, typed, 100v×1000e | 70.6 ms | 706 | 19.9 MB | 600,903 | 6 | 35,029 |
| static (nothing sent), reflect, 100v×1000e | 52.5 ms | 524 | 7.5 MB | 1,100,903 | 11 | 29 |
| static, typed, 100v×1000e | 38.5 ms | 385 | 5.3 MB | 400,903 | 4 | 29 |
| Go floor, reflect snapshot, 100v×1000e | 6.6 ms | 66 | 196 KB | 19,011 | 0.19 | n/a |
| Go floor, typed, 100v×1000e | 5.9 ms | 59 | 143 KB | 5,010 | 0.05 | n/a |
| Go floor, reflect, 50v×500e | 1.61 ms | 64 | 60 KB | 9,501 | n/a | n/a |

What the table shows:

- **The archived WS-006 figure is real.** The archived roadmap says Network costs 15–25 ms of a 50 ms tick (`docs/archive/roadmap-2026-08.md:369`). 50v×500e lands at 24–29 ms. At 100v×1000e one cell needs about **2× the whole 50 ms budget** for replication alone.
- **A static world still costs 52.5 ms with nothing to send.** Every visible pair runs Hash and InitialHash every tick, before the hash-equality skip (`pkg/system/replication.go:1408-1431`), and those calls box values through reflection.
- **Typed bindings save 31%** (102 → 70.6 ms, 1.45×) and cut allocations from 20 to 6 per pair.

### 2.3 Independent reruns

Verifiers re-ran related benchmarks (source: `areas.json`, repository-structure and replication verifications):

- `BenchmarkModEval_ReplicationTick` with `-benchtime 20x`: 50v×500e moving, reflective = 23.8 ms/tick, 5.9 MB/op, 500,353 allocs/op, 951 ns/pair. 100v×1000e = 94.9 ms, 2.0M allocs. Typed: 17.9 ms and 73.9 ms. Static: 13.0 ms and 56.7 ms.
- Typed bindings cut per-pair cost from ~950 to ~717 ns (~25%) and allocations from ~20 to ~6 per pair.
- A separate AutoReplicator benchmark: 100 viewers × 200 moving entities = 15.3–21.1 ms/tick at GOMAXPROCS=20 and 26.3 ms at GOMAXPROCS=1, with 770–1,313 ns, 18 allocs and 226 B per pair. 200×400 measured 67 ms in one run and 107.7 ms (1,346 ns/pair) in the rerun. Either is over the 50 ms budget.
- **Per-pair cost grows with scale** (905 → 1,346 ns/pair as V and E grow). That superlinear growth points at map and cache pressure, a data-structure cost.
- 16 of the 18 allocations per pair come from `reflect.Value.Interface()` boxing in `reflectBinding` (8 hash, 2 initialHash, 6 snapshot). A static world costs 10 allocs and 434–1,059 ns per pair.
- GOGC=off gave 24.2 ms against 26.3 ms with GC, so GC is about 8% of this tick.

### 2.4 CPU profile

Moving, reflect, 100v×1000e, 4.54 s of samples. Top 15 by flat time:

| Function | flat | cum |
| --- | --- | --- |
| `internal/runtime/maps.ctrlGroup.matchH2` | 8.6% | 8.6% |
| `runtime.memmove` | 4.0% | |
| `quantize.(*DeltaEncoder).Encode` | 3.7% | 6.0% |
| `system.(*Hasher).Float32` | 3.5% | |
| `(*ReplicationSystem).Update` | 3.5% | 95.6% |
| `(*reflectBinding).snapshot` | 2.9% | 12.6% |
| `math.xatan` | 2.9% | |
| `runtime.mapaccess1_fast32` | 2.9% | 9.5% |
| `math.sin` | 2.0% | |
| `memeqbody` | 2.0% | |
| `runtime.mallocgcTiny` | 2.0% | |
| `spatial.(*HashGrid).QueryRadius` | 1.8% | 4.6% |
| `maps.groupReference.key` | 1.8% | |
| `reflect.Value.Field` | 1.5% | |
| `reflect.packEfaceData` | 1.5% | 13.2% |

Inclusive share by category. These are overlapping pprof categories and do not sum to 100%.

| Category | Share | Where it comes from |
| --- | --- | --- |
| Map access | **24.9%** | `BaselineStore` keeps 3 maps keyed by netID (`pkg/replication/baseline.go:155-157`); `currentVisible`, `lastVisible`, `pendingRemoved` are per-viewer maps |
| `reflect.*` | **18.9%** | `v.Field(i).Interface()` per field per pair (`pkg/system/auto_replicator.go:735-763`), then `toFloat32(any)` type switches (`pkg/system/field_writers.go:130-157`) |
| `runtime.mallocgc` | **10.8%** | Per-pair allocation (§2.5) |
| Trig (`atan2`/`sin`) | 7.7% | `qAngleBinding` recomputes `Rotation.Yaw()` per viewer (`auto_replicator.go:333-345`) |
| Delta encode | 6.0% | `pkg/quantize/delta.go:70-89` |
| memmove/memclr | 5.5% | Copies (§2.5, §3.2) |
| FNV `Hasher` | 4.9% | Byte-at-a-time, 4 dependent multiplies per float32 (`pkg/system/hasher.go:27-37`) |
| Spatial query | 4.6% | `QueryRadius` copies a 56-byte `Entry` per result, and `pkg/system/replication.go:1281` ranges the results by value, a second copy |
| GC background mark | **3.3%** | Runtime |
| Runtime map hashing | 2.9% | |
| Locks | **0.9%** | |

**Viewer-invariant work recomputed per viewer.** Hash (20.7%) + Snapshot (21.8%) + InitialHash (7.1%) = **49.6%** of the tick, and their output is identical for every viewer. No built-in binding reads the `viewer` argument: every one takes `_ *ViewerInfo`, including `viewerRelativePosBinding`, which despite its name computes absolute world position (`auto_replicator.go:243-253`). The work is O(V×E) where O(E) would do, about 100× redundant at V=100.

The hash also runs on unquantized floats, so it reports changes that disappear after quantization (`pkg/system/replication.go:1537-1539`, "Identical after quantization despite hash change").

### 2.5 Allocation profile

Same run, 1.26 GB allocated in total:

| Site | Bytes | Share |
| --- | --- | --- |
| `reflect.unsafe_New` (boxing) | 346 MB | 27% |
| `snap := make` (`pkg/system/replication.go:1557`) | 202 MB | 16% |
| `wireData` copy (`pkg/system/frame_writer.go:126`) | 176 MB | 14% |
| Transaction entity staging (`replicationStateTxn.entity`, `pkg/system/replication.go:489`) | 129 MB | 10% |
| `currentVisible` map per viewer per tick (`pkg/system/replication.go:1278`) | 93 MB | 7% |
| `deltaData` copy (`pkg/system/replication.go:1542`) | 63 MB | 5% |

By object count, `reflect.unsafe_New` is **70.5%**, and `pkg/system/replication.go:1557` and `:1542` are 13.7% and 12.8%. The profile also showed 170 MB at the harness's own envelope stand-in, which is not production; §3.2 measures the production envelope.

**Smallest zero-allocation fix** (verifier): replace `v.Field(i).Interface()` plus `toXxx(any)` with `reflect.Value.Float()/Uint()/Int()/String()/Bool()`, which return primitives without boxing. That removes all 16 boxing allocations per pair (`auto_replicator.go:737-813`) with no `unsafe` or codegen, and the `field_writers.go:130-271` converters go with it. Those converters also handle named scalar types such as `type Meters float32` (`field_writers.go:23-27`), which the `Value` accessors handle by Kind.

### 2.6 The Go floor and the speedup budget

The floor is a rebuild of the same work in plain Go: each entity snapshotted once per tick, dense per-viewer baselines, no maps, no per-pair allocations. It runs in **5.9–6.6 ms** at 100v×1000e, **15–17×** faster on one thread.

What the floor leaves out: the per-viewer AoI query, the visible and exited sets, ack and transaction bookkeeping, and the frame header. A realistic optimized-Go figure is therefore **8–12×**, still single-threaded. A verifier's separate prototype (1.12 ms serial, 0.29 ms parallel, "14–70×") skipped even more of that work and does not compare like with like.

Inside the floor (`cpu_floor.prof`), `DeltaEncoder.Encode` takes **92%**, and 38% of that is `bytes.Equal`/`memeqbody`. The cause is one `bytes.Equal` call per 1–4-byte field, 14 calls per pair for this kind (`pkg/quantize/delta.go:70-89`). This is the one kernel where SIMD and no bounds checks (Rust, or C# `Vector128`) would help. A word-wise XOR mask over a fixed layout in plain Go captures most of the same gain, and per-field change ticks remove the per-viewer compare entirely.

Attribution of the 102 ms tick. The shares overlap (trig and boxing sit inside Hash and Snapshot), so do not read them as a partition of what each fix buys.

| Bucket | Share | Cause |
| --- | --- | --- |
| Go-runtime intrinsic, which would remain in idiomatic optimized Go | **~5–10%** | GC background mark 3.3%; bounds checks and no SIMD in delta compare, memeq and FNV (~6–8% here, ~90% of the much smaller floor) |
| Viewer-invariant work recomputed per viewer | ~50% | Design (Hash + Snapshot + InitialHash, including 7.7% trig) |
| Map-based per-viewer and per-entity state | ~25% | Design |
| Reflection boxing | ~19% CPU, 70% of allocated objects | Implementation |
| Allocation and copies | ~11% malloc + ~5.5% memmove | Implementation: `pkg/system/replication.go:1278,1486,1542,1557`; 3× envelope copies (§3.2) |
| Global `RWMutex` in the codec | ~1% single-threaded, **76% under multi-core load** | Implementation (§3.1) |

Speedup estimates (`measure.md` §5):

| Change | Gain | Basis |
| --- | --- | --- |
| Typed or generated bindings | 1.45× | Measured, 102 → 70.6 ms |
| Shared per-tick snapshots, dense arrays, no per-pair allocations | ~15–17× on the floor, ~8–12× with bookkeeping | Measured floor, estimated bookkeeping |
| Fan out the per-viewer stage across cores | ×(cores per cell) on the remainder | Estimate |
| Shared deltas for viewers with the same acked baseline tick | Reliable path becomes O(E + V×frame_copy) | Design argument |
| `atomic.Pointer` codec registry, word-wise delta mask, single-copy envelope | Restores multi-core scaling (§3.1) | Measured contention |
| **Combined** | **10–30× lower replication CPU per cell on one core**, 100v×1000e at about 3–10 ms | Estimate |
| 1:1 port of today's design to Rust or C# | ~1.5–2.5× | Estimate; keeps the O(V×E) redundancy |
| Rewrite of the optimized design in Rust | ~1.2–2× over optimized Go, about 2–3 ms saved per tick at 100k pairs | Estimate on the residual kernel |
| C#/.NET | About Go parity, slightly better with `Vector128`/`Span`; keeps a GC | Estimate |

### 2.7 Inert extension points on the hot path

Verified as confirmed in `areas.json`:

- `DormancyThreshold` is never set by any production config: only `pkg/system/replication.go:249` (field) and `:1426` (read) reference it, and `DefaultReplicationConfig` (`mmokit.go:843-875`) omits it. The per-pair `tx.priority` staging (`UnchangedTicks`, `Accumulator`, `LastSentTick`, `pkg/system/replication.go:1424-1471`) is inert in every shipped example.
- `RelevancyProvider`, `PriorityProvider` and `TierProvider` (`pkg/system/replication.go:144-166`) have zero production implementers. `s.tierConfigs` therefore always holds the default (UpdateDivisor 1, Radius 0), and the update-divisor gate with its sqrt and priority math never runs. The priority accumulator is written but never read (archived CE-007). These still cost a type assertion and a priority-map write on every pair.

### 2.8 Threading and the send path

- Systems run serially per cell (`pkg/engine/loop.go:269-271`), and replication's per-viewer loop is serial (`pkg/system/replication.go:1188`). Once snapshots are shared per entity, the per-viewer delta and frame stage is embarrassingly parallel over a read-only snapshot buffer.
- For UDP viewers the AEAD seal and `sendto` run synchronously on the cell loop. For WebSocket viewers, `Conn.Send` only enqueues to the per-connection writePump goroutine (`pkg/net/conn.go:139-153`), so the write syscall, the `context.WithTimeout` and the timer are off-loop. There are 2–3 messages per viewer per tick, and no permessage-deflate.
- The frame body is copied 4–5 times on its way out (§3.2 covers the envelope part).
- **Bytes.** An all-moving, all-visible entry is 35 B (35,029 B per 1000 entities), and 19 B of that is header. 100 moving entities produce a 2,529 B frame. Neither transport compresses. UDP sends have no MTU ceiling (`maxUDPPacket=1400` applies to receive only).

## 3. Reflection codec and envelope

Source: `measure.md` §3 and the data-plane verifications in `areas.json`.

### 3.1 Global RWMutex: the codec does not scale across cores

- The lock is `codecsMu sync.RWMutex` (`pkg/universe/reflect_codec_registry.go:31`). `LookupReflectCodec` takes `RLock` on every call (`:46-50`).
- It is called **per struct field** on every encode and decode (`pkg/universe/reflect_marshal.go:383,475,684,934`, plus a top-level check at `:103`).
- The same codec carries border and transfer component blobs for every entity, every component, every tick (`pkg/universe/component_registry.go:120,204,248,317,368`), and service-bus payloads (`chat.go:452`, `bootstrap_wire.go:40,46`, `pkg/universe/service_event_dispatch.go:47`). Every cell on a host shares the one lock.

Measured: with 20 goroutines (`RunParallel`), marshal ran at 6.8–8.0 µs per op of wall time, **1.07–1.25× the throughput of a single core while using 20 cores**. The parallel profile has **75.7% of CPU in `LookupReflectCodec`**, most of it `sync/atomic.(*Int32).Add` (62.7% flat): reader-count cache-line contention on the global `RWMutex`.

Single-threaded, the lock is about 1% of the replication tick and about 32% of a standalone `ReflectMarshal`. An immutable `atomic.Pointer` snapshot of the map, or per-type compiled codecs, removes it.

### 3.2 The envelope copies every frame three times

The production per-viewer path is `makeWorldDeltaFrame` (`mmokit.go:1322-1326`) → `BuildTypedEventFrameRaw` (`pkg/universe/stage.go:846-857`). Each frame is copied three times, with three allocations, per viewer per tick:

1. Encoder buffer → `wireData` (`pkg/system/frame_writer.go:125-126`). This copy is redundant outright, because `ReflectMarshal` copies the body again immediately.
2. `ReflectMarshal`'s output buffer (`pkg/universe/reflect_marshal.go:186`).
3. `EncodeTypedEventFrame` (`pkg/universe/typed_event_frame.go:12-18`).

| Body size | Reflect envelope | Hand-written |
| --- | --- | --- |
| 512 B | 614–1923 ns, 1184 B, 3 allocs | 184–192 ns, 576 B, 1 alloc |
| 4 KB | 2.6 µs, 9.8 KB, 3 allocs | 0.94–1.03 µs, 4.9 KB, 1 alloc |
| 35 KB | 16.8 µs, 82 KB, 3 allocs | 7.1–8.2 µs, 41 KB, 1 alloc |

At 100 viewers that adds about **1.7 ms and 8.2 MB per tick** on top of §2.2.

### 3.3 Codec costs for typical messages

| Message | Operation | Cost |
| --- | --- | --- |
| `ReplicationAck`, 8 B (client→server, once per frame) | marshal | 155–162 ns, 1 alloc |
| | `ReflectUnmarshalStrict` | 104–109 ns, 0 allocs |
| | hand-written | under 1 ns |
| `DebugInfo`, 16 cells, 576 B | marshal | 8.5 µs (~15 ns/byte), 1 alloc |
| | unmarshal | 5.9–6.0 µs, 19 allocs |
| 6-field, 22-byte struct | `ReflectMarshal` | 414 ns, 1 alloc (verifier; the analyst's 722 ns was ~40% high) |
| | `ReflectUnmarshal` | 248 ns (analyst: 304 ns) |
| any registered type | `TypeIDOf` | 9 ns, 0 allocs (the analyst's allocation claim was wrong) |

`reflect` use per file: `reflect_marshal.go` 104, `fieldpath.go` 56, `wire_registry.go` 31, `component_registry.go` 27 (verifier counts). Component registration already has a non-reflective escape hatch, `Marshal` and `PreMarshal func(unsafe.Pointer)` (`pkg/universe/component_registry.go:24-26`), so a generated fast path can plug into an existing seam.

### 3.4 Per-call reflection outside the codec

- Typed message dispatch: `reflect.Value.Call` with a `[]reflect.Value` (`pkg/universe/message_dispatcher.go:82`), behind an `RWMutex`.
- Client input: `reflect.New` plus a strict reflection decode (`pkg/universe/client_input_dispatch.go:205-206`), keyed by a type-name-string map. This is per client input message, not per entity, so its absolute cost is modest.
- `RouteTypedMessage` runs `maybeBroadcast` after every local invoke (`pkg/universe/stage.go:1991,2026`): another `reflect.TypeOf`, and for broadcast-eligible types `ExtractAnchors` (reflection, allocating a map and a slice), `ReflectMarshal`, and an allocated anchors slice.
- `Stage.Spawn` boxes every component through `...any` and allocates a type map (`pkg/universe/spawn.go:57-99`). See §4.4.

### 3.5 Wire-format sprawl and the mesh path

- About **11 distinct wire formats** exist: the reflection codec, typed event frame, batched event frame, typed op frame, string-keyed typed message, `replication.Frame`, border header, border tail, `TransferFrame`, and others. The cross-cell typed message codec keys by Go type-name strings while every other path uses fnv32 type IDs. The `[u16 id][u16 len][data]` component list is coded separately for border tails and `TransferFrame`, but only about 35–45 lines are truly duplicated, and the two decoders differ (border skips truncated data, transfer returns an error).
- Host→gateway replication sends one protobuf `MeshFrame` per viewer per tick, each its own `stream.Send` on one goroutine per peer, with repeated string IDs and a `time.NewTimer` per send. The gateway returns one `ReplicationReceipt` per tracked frame.
- A full 256-deep peer queue blocks the cell loop for up to 250 ms. The receipt's `SendOrdered` runs on the gateway's peer **receiver** goroutine (`pkg/universe/host_network.go:963-966`), so a full host queue also stalls all inbound client frames from that host: head-of-line blocking for every client on the gateway.
- `SendReliable` blocks the calling cell-loop goroutine until `stream.Send` completes. One timer covers both phases (`host_network.go:606`), so the bound is 250 ms per call in total, but serial handoffs in one tick (`handoff_driver.go:567,683`) add up.
- `cellBridge.SendHandoff`, `SendAction`, `SendForwardInput` and `RequestRespawn` (`cell_bridge_impl.go:302`) are blocking sends into another cell's 256-deep inbox, while `SendHandoffAccepted` is non-blocking.
- Input polling differs by topology: a 1 ms per-connection pump exists only when `hostNetwork != nil` (`gateway.go:170-172`), while embedded `all` processes poll ops on a 5 ms ticker (`pkg/ops/router.go:129`). `ConnManager.ActiveConnIDs` allocates a `[]uint32` under `RLock` on every poll (`pkg/net/server.go:186-193`), about 200 allocations per second regardless of traffic.

## 4. ECS wrapper and facade

Source: the ECS/engine/facade and game-layer analyses and verifications in `areas.json`. Counts marked "re-counted" were repeated at `f9e5ebf4`.

### 4.1 Query wrapper: 3.9× slower than Ark

The `Query[struct]` wrapper iterates **about 3.9× slower** than Ark's own typed filter: 41.2 µs against 10.5 µs for 10k entities with 2 fields (4.1 against 1.05 ns/entity), plus **2 allocations per `Iter` call**. A verifier measured Ark's `Filter2` at 10,027 ns per 10k (1.0 ns/entity) and the wrapper at about 4.2×. The cause is the indirect yield call and the per-field `UnsafeQuery.Get` in `pkg/query/query.go:149-180`. Ark's typed path is already near native ECS speed.

The common idiom `for e, b := range q.Iter { self := mmokit.EntityFromECS(stage, e) … }` (for example `examples/space/internal/game/system_npc_ai.go:71-73`) adds a `World.Alive` check plus a `NetworkID` `HasAll`/`Get` per entity per tick (`pkg/universe/entity.go:31-40`).

### 4.2 Get/Has/Set: 29× slower than a cached map

`mmokit.Get`, `Has` and `Set` build a new `ecs.Map1[T]` on every call (`components.go:18,35,76`): about **50 ns, 2 allocations and 113 B per call**, against **1.7 ns** for a cached `Map1`, so **about 29×**. A second analyst measured about 52 ns against 2.5 ns.

- 50 ns is a lower bound. The benchmark measured raw `ecs.NewMap1`. The real `Get` adds `e.Stage()`, `resolveHandle`'s `World.Alive` check, and a `LookupNetID` map lookup when the entity came from `EntityByNetID` (`pkg/universe/entity.go:60-72`). `resolveHandle` has a value receiver, so its cache never fills.
- The same per-call construction is in `commands.go:33,56` (`AddComponent`/`RemoveComponent`) and `player.go:90,105`, and `AddComponent` re-runs `NewMap1` at flush.
- Call sites: **193 `mmokit.Get[` and 28 `mmokit.Has[`** in non-test `examples/space` code (re-counted), some inside per-tick query loops.

### 4.3 Message dispatch and lifecycle

- A panic in any system `Update` is unrecovered and kills the process (`pkg/engine/loop.go:269-275`). Recover barriers exist for loop jobs (`loop.go:334-338`), mesh messages (`pkg/universe/cell.go:255`, with an integrity-reassert policy), decode (`cell.go:306`) and client input (`client_input_dispatch.go:160`), so the gap is an inconsistent policy rather than a general absence.
- The system lifecycle (SetDeps, InitStage, BindQueries, Init, BuildQueries) is written twice with locally declared anonymous duck-typed interfaces (`pkg/universe/coordinator.go:2394-2405,2688-2720` and `pkg/universe/wire_system.go:10-37`), and `BoundarySystem` gets a third hand-wired copy. The copies diverge: the coordinator defers Init/BuildQueries until after kind registration, while `WireSystem` runs all five back to back, so tests that use `WireSystem` do not exercise production ordering.

### 4.4 Spawn

`Stage.Spawn` boxes every component, allocates a type map, and performs N+2 or N+3 archetype moves: after the user components it adds `NetworkID`, `CellCoord` and a default `Velocity` (`pkg/universe/spawn.go:102-110`). The code's own note (`pkg/universe/spawn.go:31-37`) estimates about 100 spawns/s × 24 µs ≈ 0.002% CPU, so this is an API-shape cost more than a hot path.

### 4.5 API surface

| Measure | Value |
| --- | --- |
| `go doc -short .` entries (re-counted) | 174 type, 93 func, 20 var, 11 const lines; about 390 exported identifiers including grouped entries |
| Standalone exported funcs | 62 (the 93 includes constructors listed under types) |
| Exported `*Stage` methods (re-counted) | 83, many framework-internal (`ApplyBorderFrame`, `SpawnFromTransferCore`, `DemoteLiveToReplica`, `SetDrainingForMerge`) |
| Root facade (re-counted) | 39 non-test `.go` files, 4,895 lines; `mmokit.go` is 1,406 lines; 38% comments |
| Ways to iterate entities | 6+, with different Ghost/Replica defaults: `ForEach1/2/3` and `Any` do **not** exclude Ghost/Replica, `Query` does (`pkg/query/query.go:233-241`); 12 game `ForEach` sites |
| Despawn paths | 3 with different timing: `mmokit.Despawn` (end of tick, 7 game uses), `Commands().Despawn` (after the current system, 8 uses), `RemoveEntityNow` |
| Entity handle types | 2 |
| Meanings of `optional` in struct tags | 2 |
| Per-tick execution models | 2: Systems, and `OnTick*` callbacks (`tick.go`, `tick_all.go`) that run in PreFlush **after** Network (`coordinator.go:2756-2765`), so their mutations replicate a tick late |
| Facade bypass in examples | 49 non-test `pkg/*` imports across 39 files (a second verifier counted 41 files in `examples/space` alone: spatial 14, cmdsys 11, pathfinding 4, coords 4, universe 3) |
| Ark leakage | 4 example files import Ark directly (including `var_tail_bindings.go:6`), plus 11 `ECSWorld()` and 12 `ecs.NewMap`/`NewFilter` uses in non-test example code |

Stale teaching surfaces: `doc.go:12-25`, the package godoc, still says per-tick logic "uses OnTickEach[Bundle] … rather than custom system structs with Query fields" and promotes `RawWorld`. `mmokit.go:321-323` keeps `WorldBase` as an explicitly deprecated compatibility alias.

## 5. GC at 20/60/120 Hz and Go vs C

Source: `measure.md` §4 for the production replication run at 20 Hz; `hitick_gc.md` for the 60/120 Hz simulator and the C baseline.

### 5.1 Production replication at 20 Hz

`GODEBUG=gctrace=1`, 100v×1000e moving + reflect, 60 ticks:

- 53 GCs in about 9.7 s; live heap 54 MB, goal about 109 MB, so **one GC every ~2.2 ticks**.
- Steady state (cycle 10 onward): STW (sweep-term + mark-term) **median 0.16 ms, p95 1.0 ms, max 3.9 ms**. The max is likely WSL2 scheduling noise.
- Concurrent mark is about 2 ms median wall time. The trace reports GC CPU as 0%; the profile puts GC background work at 3.3%.
- The median pause is 0.3% of a 50 ms tick and the tail 2–8%. **GC pauses are not what makes a tick miss budget.**
- The risk is the **allocation rate**: 24.5 MB/tick × 20 Hz ≈ **490 MB/s and ~40M objects/s per cell**, multiplied by cells per host. The Go floor allocates 143–196 KB/tick, 100–1000× less.

### 5.2 High-tick simulator method

**Go simulator:** one host with K cell goroutines, each running a fixed-rate loop. Each tick does movement integration over its active entities; a spatial-hash rebuild with a counting sort, gathering positions and snapshot records into bucket order; a 24-byte snapshot record per entity written once into a reused buffer; and per-viewer AoI selection (5×5 buckets, radius 64, capped at 256 records) into reused per-viewer buffers.

- **Components:** Pos, Vel, Rot, Health, Stats; 88 B per entity, pointer-free. Storage is plain SoA slices or Ark v0.8.3. An optional pointer-carrying `Meta{*Player, string}` component can be added.
- **Resident versus active:** resident entities set heap size; active entities are simulated and replicated each tick.
- **Core load:** 250k active entities and 20k viewers per host, 15.6k active and 1,250 viewers per cell at K=16.
- **Player heap:** 20k players with strings, maps, slices, item chains, a session with a send queue, and friend pointers. About 165 MB live and 77 MB scannable.
- **Garbage:** allocated inside the viewer loop so mark assists land where they would in real code. A ring keeps about two ticks of it alive, and every 16th buffer goes into a player's `SendQ` to exercise old-to-new pointer writes.
- **Pool mode:** writes the same bytes into a recycled slab. This is the no-GC control with identical memory traffic.

**Instrumentation:** gctrace captured through an fd-2 pipe and aligned through `runtime.runtimeInitTime`; `runtime.gcphase` read at the start and end of each tick; a tick counts as in-GC if it overlaps a cycle window padded ±1 ms or the phase is non-zero; `runtime/metrics` deltas for GC CPU, assists, `/sched/pauses/total/gc`, heap live/goal/scannable and allocation rate; RSS from `/proc`.

**Scheduling:** the matrix used `time.Sleep` with catch-up, so one slow episode cascades and its "missed %" figures are inflated. The A/B runs used a locked OS thread with `clock_nanosleep TIMER_ABSTIME` (as in C) and dropped the backlog when more than two ticks behind.

**C baseline:** the same kernel, data layout, RNG, scheduling and resync, using pthreads and malloc/free plus memset for garbage.

### 5.3 Timer noise control

Wake-up lateness with no work, ms:

| Loop | p50 | p99 | p99.9 | max |
| --- | --- | --- | --- | --- |
| Go `time.Sleep`, K=16 | 0.57–0.70 | 1.09–1.17 | 1.14–1.68 | 2.9–4.3 |
| Go locked thread + `clock_nanosleep` | 0.145 | 0.446 | 0.517 | 1.48 |
| Go sleep, then spin the last 1.2 ms | 0.000 | 0.150 | 0.255 | 0.39 |
| C `clock_nanosleep`, K=16 | 0.098 | 0.167 | 7.67 | 29.3 (hypervisor stalls) |

At 120 Hz, `time.Sleep` arrives about 0.6 ms late at p50 (it rounds timeouts to the millisecond), 7–8% of the budget. A nanosleep timer fixes it.

### 5.4 Pointer-free columns are not scanned

4M entities, forced GC on an idle world:

| Storage | Players | Live MB | Scannable MB | Mark CPU ms | Mark wall ms | GC wall ms |
| --- | --- | --- | --- | --- | --- | --- |
| Ark, pointer-free | 0 | 935 | **2** | **0.68** | 0.17 | 0.79 |
| SoA, pointer-free | 0 | 799 | 1 | 0.42 | 0.13 | 0.70 |
| Ark + `Meta` (pointers) | 0 | 1032 | 99 | 48 | 3.2 | 3.97 |
| SoA + `Meta` | 0 | 895 | 97 | 44 | 3.7 | 4.29 |
| Ark, pointer-free | 20k | 1100 | 78 | 57 | 3.9 | 7.56 |
| Ark + `Meta` | 20k | 1196 | 175 | 132 | 7.6 | 11.5 |

Ark columns of pointer-free types (including its `reflect.MakeSlice` columns) are noscan, so mark cost comes from pointer-carrying data only. The 4M-entity runs saw no more GC impact than the 1M runs, and in several runs less. 200k players (about 800 MB scannable) take 330–380 ms of mark wall time per cycle, with 4.1% of CPU in assists and 14% GC CPU at 2 MB/tick.

### 5.5 Primary A/B at K=8, 120 Hz

8.33 ms budget. Load: 125k active entities, 10k viewers, 20k players. Five interleaved reps of 12 s each; ms, as median / best rep. The last column is the clean re-run.

| Config | Work p50 | Work p99.9 | Work > 8.33 ms % | Clean re-run p99.9 |
| --- | --- | --- | --- | --- |
| Go, no allocation (E=1M) | 2.61 / 2.44 | 3.58 / 3.56 | 0.000 | 20.25 / 3.26 |
| Go, pool 2 MB/tick (same bytes, no GC) | 3.12 / 2.98 | 16.39 / 4.16 | 3.41 / 0 | 22.78 / 3.96 |
| Go, heap 0.2 MB, GOGC=100 | 3.15 / 2.55 | 18.27 / 4.19 | 6.90 / 0 | 21.11 / 14.27 |
| Go, heap 0.2 MB, GOGC=off | 3.31 / 2.63 | 27.30 / 4.23 | 7.65 / 0.05 | n/a |
| Go, heap 2 MB, GOGC=100 | 3.47 / 3.35 | 32.91 / **9.74** | 7.79 / 0.23 | 27.58 / 18.88 |
| Go, heap 2 MB, GOGC=400 + GOMEMLIMIT | 3.55 / 3.17 | 26.40 / 6.69 | 6.57 / 0.08 | 17.47 / 16.27 |
| Go, **E=4M**, heap 0.2 MB | 2.89 / 2.50 | 11.20 / 4.09 | 0.50 / 0 | 8.27 / 7.16 |
| C, no allocation | **2.15** / 2.11 | 8.81 / **3.00** | 0.16 / 0 | 4.65 / 4.04 |
| C, malloc 2 MB/tick | 3.20 / 3.03 | 7.97 / 4.31 | 0.07 / 0 | 15.25 / 6.58 |

### 5.6 GC attribution within the same run

First A/B, clean re-run in parentheses:

| Config | Ticks in GC % | Extra misses from GC, % of all ticks | Best-rep p99.9 in-GC / out-of-GC | GC/s | GC CPU % | Assist % |
| --- | --- | --- | --- | --- | --- | --- |
| K8, 0.2 MB | 2.1 | **0.57** (0.68) | 6.07 / 3.73 | 0.67 | 0.57 | 0.003 |
| K8, E=4M, 0.2 MB | 0.6 | **0.09** (0.21) | 5.38 / 3.79 | 0.42 | 0.25 | 0.002 |
| K8, 2 MB, GOGC=100 | 13.2 | 4.75 (5.93) | 12.67 / 4.85 | 5.17 | 5.43 | 0.020 |
| K8, 2 MB, GOGC=400 + ML | 3.8 | 1.23 (1.43) | 11.90 / 4.48 | 1.17 | 0.88 | 0.002 |
| K16, 0.2 MB | 5.0 | 1.51 (1.32) | 18.25 / 8.62 | 0.92 | 1.23 | 0.001 |
| K16, E=4M, 0.2 MB | 2.1 | 0.98 (0.66) | 18.72 / 8.42 | 0.58 | 0.66 | 0.004 |
| K16, 2 MB | 31.4 | 9.55 (8.36) | 26.67 / 14.47 | 5.58 | 7.65 | 0.048 |

Ticks that overlap a mark phase are about **1.5–2.5× slower at p99.9**: during mark the GC takes 5 of 20 Ps as dedicated workers and competes for memory bandwidth. The quiet configurations (K=1 and K=8 in the matrix) had 0–0.28% extra misses. 60 Hz at 0.2 MB/tick had zero extra misses. Zero steady-state allocation (pool mode) had no GC cycles at all.

### 5.7 K=16 stress, 120 Hz

Box near saturation; median / best rep, ms:

| Config | p50 | p99.9 | Work > budget % |
| --- | --- | --- | --- |
| Go, no allocation | 3.64 | 20.43 / 7.23 | 5.3 |
| Go, heap 0.2 MB | 3.80 | 31.19 / 12.44 | 11.8 |
| Go, heap 2 MB | 6.50 | 60.41 / 23.91 | 35.9 |
| C, no allocation | 2.96 | 31.26 / 5.53 | 9.3 |
| C, malloc 2 MB | 5.06 | 21.30 / 9.77 | 15.3 |

Per-tick dumps show over-budget ticks spread evenly across time and across all 16 cells, and windows with and without GC look the same: the box is simply saturated.

### 5.8 Allocation threshold

Matrix: K=16, E=1M, 120 Hz. Extra misses from GC:

| MB/tick/cell | 0.2 | 0.5 | 1 | 2 | 4 | 8 | 16 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| GOGC=100 | 0.84% | 2.2% | 6.6% | 9.0% | budget blown | budget blown | budget blown |
| GOGC=400 + ML | 0.38% | 0.57% | 2.4% | 2.7% | budget blown | budget blown | budget blown |

- From 4 MB/tick/cell up, p50 is 9–30 ms even outside GC: allocation and memory traffic alone blow the budget. The C build allocating 2 MB/tick/cell with malloc is also about 2 ms slower at p50 than without.
- GOGC=off + GOMEMLIMIT at 2–4 MB missed every tick, with tails worse than GOGC=100. GOGC=off is not a valid "Rust-like" control: faulting in fresh pages on WSL2 made it slower than GOGC=100 (K16 median p99.9 44.9 against 31.2 ms). Pool mode is the right control.
- **Today's rate, about 24 MB/tick/cell, on one cell at 120 Hz:** GOGC=100 gives p50 7.09 ms and 12.8 GC cycles/s; GOGC=400 gives p50 6.06 ms and 5.3% of ticks missed; with 64-byte objects p50 is 15.7 ms. Across 16 cells at 120 Hz that rate is 46 GB/s, infeasible whatever the GC setting.

### 5.9 Memory

- K=16, E=1M, no allocation: RSS 406 MB.
- 0.2 MB/tick: live 447–455 MB, goal 894–910 MB, RSS 974–992 MB (about 2.4× the no-allocation baseline).
- 2 MB/tick: RSS 1.4–1.9 GB.
- GOGC=400 + ML: goal 5× live, 2.1–4.5 GB. The heap goal is 2.0× live at GOGC=100.
- E=4M at 0.2 MB/tick: live 702 MB, goal 1405 MB, RSS 1.55 GB.
- GOGC=off at 0.2 MB/tick: RSS reached 6.9 GB in 12 s.

### 5.10 Raw throughput, Go vs C

| Workload | Go p50 | C p50 | Ratio |
| --- | --- | --- | --- |
| Single thread, compute-bound: 62.5k active, 1,250 viewers | 2.52 ms | 1.99 ms | 1.26× |
| Single thread, compute-bound: 250k active, 5,000 viewers | 11.1 ms | 9.0 ms | 1.24× |
| Multi-cell, K=8 / K=16 | | | 1.21× / 1.23× |
| All active, memory-bound: 1M entities | 7.91 ms | 7.76 ms | ~1.02× |
| All active, memory-bound: 4M entities | 27.6 ms | 26.9 ms | ~1.03× |

Both languages hit the same DRAM-bandwidth limit. **4M fully active entities at 120 Hz is impossible in either** (8.33 ms budget).

### 5.11 Where Go loses

1. **Compute throughput is 20–26% lower** (bounds checks, no auto-vectorization). At 120 Hz that is roughly 20% fewer active entities per cell.
2. **Any steady allocation brings GC mark windows**, and overlapping ticks are 1.5–2.5× slower at p99.9. Rust has no such failure mode. Go reaches parity only with discipline: the pool control's best-rep p99.9 (4.16 ms) matches the C malloc build (4.31 ms).
3. **STW pauses couple all cells under saturation.** On a quiet box STW p99 is 0.12–0.56 ms. On a saturated or contended box it is 5–20 ms, worst case 52–292 ms: stop-the-world waits for every P, so one descheduled vCPU stalls every cell. C threads stall independently.
4. **Timer precision:** `time.Sleep` is about 0.6 ms late at p50 (§5.3). Fixable.
5. **Pointer-rich heaps:** the 200k-player case (330–380 ms mark per cycle, 4% of CPU in assists). Session and player state need indices and flat data, not pointer graphs.
6. **Memory is 2–5× higher.**

Rust's real advantages are therefore about 25% more compute, GC-free tails without allocation discipline, and 2–5× less memory. None moves the 120 Hz density ceiling, which is DRAM bandwidth. [ADR 0001](../../adr/0001-stay-in-go.md) turns these numbers into revisit triggers.

## 6. Structure and bloat ledger

Source: `areas.json`, `findings[].redundancy_bloat` and `structure_issues`, with each item's verifier verdict. Only items verified **confirmed** or **partially-true** are listed. Refuted items are left out: the sdkgen `structName` "drift" is intentional (the fingerprint depends on sdkgen not consuming it), and "replication cost is unclear" is contradicted by §2. Line estimates are the analyst's unless the verifier corrected them. This is the snapshot verdict only; what the program does about each item is in [`plan.md`](plan.md).

### 6.1 Documentation and repository

| Item | Location | Est. lines | Verdict and correction |
| --- | --- | --- | --- |
| Superpowers plan/spec history | `docs/superpowers/` (now `docs/archive/superpowers/`): 129 plan files, 94 spec files | 210,488 lines, 7,826,916 B (more than all tracked Go, 6,498,853 B) | Partially true. Figures count matching lines: 1,413 lines cite the removed `pkg/mmokit` (1,550 occurrences), 535 `enginepb` (630), 99 `NewCoordinator` (102), 97 `SpawnEntity` (105), 123 `SystemBase[` (128). Not dead weight: 11 tracked `.go` files and several docs cited its paths |
| Roadmap history | old `docs/roadmap.md` (now [archived](../../archive/roadmap-2026-08.md)) | 1,114 lines, 180,498 B; ~550 removable | Confirmed. Done/history share is about 64%, not 44%. Go code carried 99 CE-/WS-/OSS- ids and 54 § references |
| Duplicated agent rules | `CLAUDE.md` 138, `AGENTS.md` 137, `CONTRIBUTING.md` 350 lines | at least 16 rules duplicated | Confirmed. The copies diverged (`f9e5ebf4:AGENTS.md:71` cited a nonexistent `transferCoreTypes`). The one-owner rule was at `f9e5ebf4:AGENTS.md:10` (pre-reorganization line numbers) |
| Docs contradicting code | `f9e5ebf4:CLAUDE.md:14`, `AGENTS.md`, `f9e5ebf4:README.md:118` (pre-reorganization line numbers) said 3D was not built; old roadmap `:43`, `:740` described the deleted `RaycastXY` | n/a | Confirmed |
| Stale CI prose | `.github/workflows/ci.yml` 493 lines (238 comment), `nightly.yml` 153 | ~300 | Confirmed (line numbers at `f9e5ebf4`). `ci.yml:55-58` named the wrong go versions, `ci.yml:57` named `setup-go@v5` while `:61` pins v7, `nightly.yml:11-13` said ci runs `-short` |
| Serialized CI | `ci.yml:118` `-p 1` | n/a | Confirmed. The file itself calls it "RETAINED INSURANCE, not a proven requirement". `go test ./...` was 69 s wall (`pkg/universe` 56.7 s, 4node-basic 31.0 s); `-p 1` serializes to ~145 s; 18 "flak" commits; 60 `time.Sleep` calls in tests |
| Root clutter | excalidraw files, empty `world/`, untracked `bin/` (210 MB) | 0 | Partially true. Only `ecs-hierarchy.excalidraw` dated from the facade move; root had 57 `.go` files, 39 non-test |
| Comment archaeology | `pkg/**`: 18,051 of 73,188 production lines are comments (25%); facade 38%; data-plane files 31% | ~5,000 (low confidence) | Confirmed counts; removable estimate unverifiable. Some comments are wrong: `border_components.go:11-24` describes a 28-byte header, the real sizes are 26 B (2D) and 37 B (3D) |

### 6.2 Facade and ECS

| Item | Location | Est. lines | Verdict and correction |
| --- | --- | --- | --- |
| Second per-tick execution model | `tick.go` (50), `tick_all.go` (33) | ~90 | Confirmed. Only `OnTickEachAll` is used. Removal needs a migration for `deathObserver` (`verb_death.go:185,249`), a `doc.go` rewrite, and `Stage.RegisterTickCallback` plus replay code |
| Duplicate iteration helpers | `queries.go` (32), `pkg/universe/queries.go` (~70): `Any`, `FindOne`, `ForEach1/2/3` | ~100 | Confirmed. The `pkg/universe` copies may still serve `internal/wasmctl` |
| Zero-use escape hatches | `raw.go` (27), `player.go:76-107`, `mmokit.go:323` `WorldBase`, `query.go:36-39` | ~70 | Confirmed |
| Dead entity registry | `pkg/engine/registry.go` (71), `mmokit.go:165-170,929-930` | ~85 | Confirmed |
| Test harness in the facade | `mmokit.go:1340-1406` (Harness*, `CountRealEntities`, `WireSystem`); `coordinator.go:4101-4222` | ~60 facade, ~180 universe | Partially true. 36 test uses (Harness* 9, `WireSystem` 27), not 15. `CountRealEntities` has zero callers and should be deleted; the rest must move to a test package, not be deleted |
| Internals re-exported | Bridge, TransferFrame, BoundarySystem, GameLoop, Console, OrderBook*, PostgresStore | n/a | Confirmed. `PostgresStore` and OrderBook are composition-root surface: move to a wiring subpackage, do not unexport |
| Lifecycle written twice | `coordinator.go:2394-2405,2688-2720`, `wire_system.go:10-37` | ~40 | Confirmed, with behavioral divergence (§4.3) |
| Three despawn paths | `spawn.go`, `pkg/universe/commands.go:27-39`, `pkg/engine/engine.go:248-294` | ~25 | Confirmed |
| Console in the ECS package | `pkg/engine/console.go` 662, `console_cmdsys.go` 417, `builtins_log.go` 342, `console_render.go` 126, `console_help.go` 103, `table.go` 90 | 0 (move ~1,740) | Confirmed. Wrong layer, not bloat |

### 6.3 Replication and data plane

| Item | Location | Est. lines | Verdict and correction |
| --- | --- | --- | --- |
| FNV change detection | `pkg/system/hasher.go` (98), `field_writers.go:21-50`, ~16 hash methods | ~300 | Partially true. Redundant only after the snapshot-once redesign; today the hash gates snapshot building. `Hasher` is public (`mmokit.go:825-826`) and space implements hash hooks (`var_tail_bindings.go:35,89`) |
| `any` converters | `pkg/system/field_writers.go:121-271` | ~150 | Confirmed. Replacements must handle named scalar types by Kind |
| Dead `pkg/replication` helpers | `priority.go` (31), `pkg/replication/tier.go:3-24`, `baseline.go:78-110` | ~85 | Confirmed |
| Zero-implementer extension points | `pkg/system/replication.go:144-166,789-809,1326-1339,1449-1471` | ~90 | Partially true. `pkg/replication.ReplicationTier` is a parallel type used live by the border pipeline (`border_viewer.go:20,95,176`), not a duplicate; only its `PromoteRadius`/`PromoteLookahead` fields are dead |
| Duplicate entry struct families | `frame_writer.go:72-109`, `pkg/system/replication.go:58-75` vs `quantize/wireformat.go:66-83` | ~70 | Confirmed. Copies move slice headers only, so the win is code size |
| Two replication pipelines | client `replication.go` (1,732) vs border | ~600 (low) | Partially true. Production border code is ~843 lines (`border_replication.go` 303 plus viewer and dispatcher); the rest of the cited 1,915 is tests |
| Two component registration builders | `pkg/universe/component_registry.go:154-260` vs `262-376` | ~110 | Partially true. `RegisterComponent` is facade API (`mmokit.go:1131`) with 17 test references; net saving ~60–80 |
| Duplicated component-list codec | `pkg/universe/border_components.go:41-160` vs `pkg/universe/transfer.go:100-338` | ~150 | Partially true. ~35–45 lines truly duplicated; semantics differ on truncation |
| Double-layered bridge | `grpc_bridge.go` (338), `cell_bridge_impl.go` (415) | ~150 | Partially true. "always-proxy" is a shipped runtime flag (`bootstrap.go:145`, `gateway.go:726`, `pkg/admin/view.go:94`), not test-only; saving optimistic |
| Thin forwarders | `reflect_marshal.go:222-231`, `typed_message_codec.go:66-68`, `mesh_frame_codec.go:386-395` | ~30 | Partially true. `encodeAnyToBytes` enforces a contract until `SessionTransfer.Data` is retyped to `[]byte`; `ReflectUnmarshal` has 9 callers |
| Reflect codec and registries | `reflect_marshal.go` 968, `wire_registry.go` 438, `mesh_frame_codec.go` 395 | ~2.4k | Confirmed composition (replaced by generated codecs) |

### 6.4 Client SDKs

Detail in §8.

| Item | Location | Est. lines | Verdict and correction |
| --- | --- | --- | --- |
| TS core copied three times | `examples/{space,4node-basic,cube3d}/web/sdk/_core/*` | 5,130 | Confirmed. Generated output: the fix is publishing `pkg/quantize/ts` as one package and changing sdkgen, plus re-pointing about 7 app source files. Self-contained SDK output is the trade-off |
| Go golden reference implementation | `cmd/csharp-golden/playback_ref.go` (535) plus `clockSyncRef` | ~550 | Partially true. Partly replaced by a bun emitter; net under 550, and goldens would then need bun |
| Public Go UDP client | `pkg/net/udpclient/client.go` (557) | 0 (move) | Confirmed. Only consumer is `udp_listener_test.go`, but it is the Go-side UDP interop oracle: move it, do not delete it |
| Per-encoding switch duplication | `cmd/sdkgen/generate.go`, `backend_csharp*.go`, `broadcasts.go`, `inputs.go` | ~300 (unmeasured) | Confirmed. `qvel` alone appears in 5 switch sites; server-side switches in `pkg/system` are a second table |
| Two codec strategies | TS inlines DataView code, C# calls `ReflectCodec.cs` (88) | ~100 (low) | Analyst finding, not separately verified |

### 6.5 Services and operations

| Item | Location | Est. lines | Verdict and correction |
| --- | --- | --- | --- |
| Op-channel auth | facade `auth.go:115-268` (5 `RegisterOp`), `handleValidateToken`, gateway subscribers | ~250–300 | Partially true. Only the op wiring is dead; the HTTP path reuses `handleLogin`/`handleRegister`/`handleLogout`/`handleChangePassword` and the request types (`pkg/services/auth/http.go:167,196,226,317`) |
| Cross-process service bus | `pkg/service/bus_remote.go` (204), `service_event_dispatch.go` (197), `service_event_router.go` (70), `builtins_service_bus.go` (141) | ~650 | Confirmed unused (`RegisterWireEvent` is test-only). It is also the natural transport for cross-gateway chat, so delete-or-adopt is a decision |
| Op-code service routing | `pkg/service/kind.go:38-58`, `pkg/service/router.go:78-132`, proto `op_codes` | ~180 | Confirmed |
| Dead route registration | `coordinator.go:2089-2094`, `pkg/net/server.go:41-42,329-333,361-390` | ~50 | Confirmed |
| Unpopulated grant store | `pkg/cmdsys/grants.go` (79) | ~60 | Confirmed. Two grant syntaxes (`-` vs `!`); `NewOperatorIdentity` still used |
| Chat op closures | facade `chat.go:211-391` | ~140–150 | Partially true. 23 closures, not 27 |
| Production file importing `testing` | `pkg/services/chat/testing.go` (272) | 0 (move) | Confirmed |
| Unimplemented auth surface | OIDC `auth.identities` table, MFA fields and errors (`auth/http.go:111-112,145`), `MFAEnabled` | ~30 | Confirmed |
| Two pub/subs, three fan-out channels | `pkg/admin/topicbus.go` (263), `pkg/service/bus.go` (165), `log_forwarder.go`, `admin_topic_forward.go` | ~300 | Partially true. Consolidation is a design opinion; policies not shown interchangeable |
| Chat in the framework | `pkg/services/chat` (5,367 + ~3k test) | 5,367 (move) | Confirmed. One example uses it (`examples/4node-basic/main.go:38`) |
| Hand-mirrored admin DTOs | `web-admin/src/lib/types.ts` (223) | ~200 | Confirmed. Codegen moves maintenance rather than removing it |

### 6.6 Control plane

| Item | Location | Est. lines | Verdict and correction |
| --- | --- | --- | --- |
| `Process` god object | `coordinator.go:525-821` (77 fields), 171 production methods across 27 files, 21 struct types holding `*Process`; `Build()` ~460 lines (`coordinator.go:1711-2170`) | n/a | Confirmed |
| ControlPlane mirrored fields | `control_plane.go:39-49`, `coordinator.go:665-673` | ~40 | Confirmed. ControlPlane itself owns `cellToHostMap`, `Topology` and others and must stay |
| Nil-dereferencing dead branches | `coord_assignment.go:331-345,386-398` | ~20 | Confirmed |
| Commit-step duplication | `commit_builders_{split,migrate,merge}.go`, `cell_transfer_commit.go` | ~30–50 | Partially true; analyst said ~110 |
| Host/gateway control handler copy | `mesh_control_server.go:578-633` vs `914-995` | ~50–60 | Confirmed; analyst said ~90 |
| Parallel registries | `host_registry.go:84-330`, `gateway_registry.go:76-251` | ~80–120 | Confirmed; analyst said ~150 |
| Dead mesh messages | `SplitComplete`, `MergeComplete`, `PersistBatch`, `PlayerHandoff`, `PersistResult` | ~45 | Partially true. The "stubbed for S4" comment is at `mesh.proto:9,68` |
| Text-rendering console verbs | `builtins_*.go`: 42 verbs in 3,748 lines, 8 return `Output string`, 55 `fmt.Fprintf(&sb)` | ~350 | Confirmed (estimate unmeasured). Violates the `cmd:"table"` rule that 13 verbs follow |
| Copied cell-snapshot pattern | 8+ sites; `builtins_entity.go:195-260` | ~80 | Confirmed. `findCellOwningPos` loops every cell to call a process-global function |
| Write-only state | `userIDByConn`; empty `if cfg.CellSize > 0 {}` (`coordinator.go:900-901`) | ~20 | Confirmed |
| Dual in-process and distributed paths | `host_ops.go`, `cell_bridge_impl.go`/`grpc_bridge.go`/`loopback_bridge.go`, 14 `g.coord==nil` branches in `gateway.go`, `coordinator.go:2209-2363,3614-3750` | ~1.8k (low) | Analyst estimate. Project memory records several bugs from the split |

### 6.7 Game layer and remaining packages

| Item | Location | Est. lines | Verdict and correction |
| --- | --- | --- | --- |
| Four `BankContents` builders | `examples/space/main.go:215-251`, `economy_actions.go:219-247`, `op_bank.go:99-128`, `commands/currency.go:84-106` | ~90 | Confirmed. The admin copy drops cargo fields |
| Zero-caller reflection config accessors | `examples/space/internal/game/config.go:482-543` | ~62 | Confirmed. Stale `config set` comments also at `gameworld.go:316,340` |
| Producerless `LockedBy` | `examples/space/internal/component/components.go:99-102`, `examples/space/internal/game/system_network.go:103-115` | ~25 | Confirmed. Also `PlayerOwnState.BeingLockedBy*` (`examples/space/internal/game/event_messages.go:158-159`): 8 dead bytes per player per tick |
| Repeated raw-Ark `QAngle` closure | `entity_kinds.go:34,56,92,105` | ~30 | Confirmed. `initEntityKinds` registers replicators whose skip flags make them a functional no-op |
| Forked network system | `system_network.go:32-94` vs `mmokit.go:1220-1246` | ~70 (optimistic) | Partially true. The fork carries real hooks; it never calls the unexported `wireBlinkDetector` (`mmokit.go:1257`), so the no-blink invariant is off in the regression bed |
| Hand-coded bot decoder | `bot/world.go` (444) | ~500 | Partially true. `typed_decoder.go` (296) uses `ReflectUnmarshal`, so only the `world.go` layout is hand-coded; its `lockedBy` layout comments are stale |
| Four equipment representations | `examples/space/internal/component/components.go:277`, `examples/space/internal/game/playerdata.go:12`, `examples/space/internal/persist/repository.go:54`, `examples/space/internal/game/system_network.go:262-268` | ~150 | Confirmed. The two DTOs spell JSON keys differently (`weapon1` vs `weapon_1`) |
| Hand-rolled 2D contact | `system_collision.go:135-266` | ~130 | Confirmed. The framework's `contact()` (`pkg/spatial/dispatch.go:127`) is unexported and test-only |
| Duplicated ship prediction | `web/src/prediction.ts:131-352` vs `system_ship_dynamics.go` | ~220 (low) | Analyst finding; held together by one golden |
| Admin command ceremony | `commands/*.go` (2,222 lines) | ~300 | Partially true. 10 files import `pkg/cmdsys`, not 11 |
| Unused protobuf runtime | `web/package.json` `@bufbuild/protobuf` | ~2 | Confirmed (4node-basic also declares it) |
| Game code in the framework | `pkg/orderbook` (611 + 552 test), `pkg/pathfinding` (245, 2D only) | move | Confirmed. `TaxPct` read at 4 sites in `settlement.go`. `OrderCount`/`GetBook` take no lock despite the facade's "thread-safe" doc (`mmokit.go:635-636`) |
| WASM stack | `pkg/wasmabi` 227, `pkg/wasmhost` 306, `pkg/wasmsys` 393, `internal/wasmctl` 564, `internal/wasmfixtures` 127, `wasm.go` 43 | ~1.44k production (~1.6k with fixtures) | Confirmed. One production caller (`examples/4node-basic/main.go:93`); removal strands `component.Tint` (`pkg/component/core.go:149`). 7.4–9.2× native on re-measure; ~0.85–1.06 s per load from bytes against 1.8–3.2 ms precompiled; 3,211,264 B per instance; the adapter's `ForEach1` does not exclude Ghost/Replica; WASM verbs register on every `mmokit.New` (`mmokit.go:912-913`) |
| Unreachable narrow phase | `pkg/spatial/narrow3d.go` (433), `contact.go` (240), `dispatch.go` (171) | ~844 | Confirmed. `QueryCollisions` (`grid.go:268`) has no production caller. Under active development, so half-built rather than dead |
| `pkg/coords` | `coords.go` (67) | ~25 | Partially true. `coords.Location` and `DefaultCellSize` are used across core; only `coords.CellCoord` is dead |
| Duplicate WASM fixture homes | `pkg/wasmhost/internal/*` vs `internal/wasmfixtures/*` | ~90 | Partially true. Same build mechanism duplicated in two helpers |

### 6.8 Correctness findings surfaced by the same pass

These are not bloat, but the verifiers confirmed them and the plan cites them:

- **Unlocked `Cells`/`CellOwner` reads:** `cell_bridge_impl.go:271,317`, `partition_monitor.go:52-53,128`, `integrity.go:81,250`, `cell.go:283-296` (`requestIntegrityReassert`), `examples/4node-basic/command_bots.go:211-212`. Genuine data races. `integrity.go:213-219` wrongly claims invariants run atomically under the coord lock.
- **Ownership changes outside commit plans:** post-settle host registration triggers the rendezvous rebalance (`coord_assignment.go:302-374`), which moves cells by raw `CellRelease`/`CellAssign`. It is neighbor-sticky but not self-sticky. A second, load-based rebalancer (`rebalance.go`) does go through `BeginMigrate` and commit plans.
- `stepMigrateReleaseSrcHost` (`commit_builders_migrate.go:174-184`) logs a release failure and leaves the cell on the source host.
- **Split/merge game-state loss:** a POI crossing into a split- or merge-created stage arrives `Active` with empty `gw.poiRosters` (`game.go:47`), is reported cleared, spawns a bounty crate while its NPCs live, and later spawns a second roster (`system_poi.go:93-212`). Dungeon chambers stop ticking on the new stage. The code path is direct; runtime behavior was not exercised.
- **Wall-clock simulation timers:** `time.Now()` drives POI cooldown (`system_poi.go:192,199-203`) and DungeonChamber, and those timestamps transfer across hosts.
- `InvariantMode` defaults to off (`integrity.go:20`).
- `makeEntityCounter` builds 4 filters and walks every entity per tick; Ark v0.8.3 has `Query1.Count()`. Microseconds, immaterial.

## 7. Security findings

Source: the operational-surface verification in `areas.json` (8 holes originally listed plus 8 found in verification), as summarized in the recommendation's §3.6. All 16 citations were re-checked at `f9e5ebf4`.

| # | Hole | Location |
| --- | --- | --- |
| 1 | Plaintext `cmd:"secret"` args (operator passwords) reach the admin audit log and are served by `GET /admin/api/audit`. Scope: an in-memory ring capped at 4096 (`pkg/admin/audit.go:32-45`), readable with the `admin.audit` grant | `pkg/admin/api_commands.go:116-117` |
| 2 | Admin cookie `Secure` is off by default: the empty host in `":9101"` counts as loopback. It stays off even when `--tls-cert`/`--tls-key` are set; the plaintext warning at `bootstrap.go:477` does not change the cookie | `pkg/admin/cookie.go:30-35,43`; `pkg/admin/admin.go:93-94` |
| 3 | A default `admin`/`admin` operator with `*.*` grants is seeded when the table is empty | `pkg/admin/admin.go:222-252` (grants at `:247`, called at `:141`) |
| 4 | No `ReadHeaderTimeout`/`ReadTimeout`/`WriteTimeout`/`IdleTimeout` on the HTTP servers, and no `MaxBytesReader` on JSON bodies | `pkg/universe/bootstrap.go:302-306,476`; `pkg/services/auth/http.go:161,190,310`; `pkg/admin/api_auth.go:30` |
| 5 | Username-enumeration timing oracle: an unknown user returns before argon2id, a known user pays the 64 MiB, t=3 hash | `pkg/services/auth/handlers.go:101-106`; `pkg/admin/api_auth.go:48-58` |
| 6 | `/metrics`, `/commands`, `/commands/`, `/events` (topology commit log), `/debug/conn-stats` and `/probe-ws` are mounted unauthenticated on the public client mux; only `/ws` and `/auth/udp-key` are gated | `pkg/universe/bootstrap.go:278-294` |
| 7 | Two `isLoopbackBind` functions disagree on an empty host (admin says loopback, universe says not) | `pkg/admin/cookie.go:37-44` vs `pkg/universe/tls_config.go:69-82` |
| 8 | Sessions survive operator deletion or password change; `DeleteExpired` has no caller | `pkg/admin/middleware.go:33-41`; `pkg/admin/session_memory.go:78` |
| 9 | No RBAC on admin reads or SSE topics: only `handleAudit` checks a grant, and `/admin/api/stream` subscribes to any topic the client names | `pkg/admin/api_read.go:98`; `pkg/admin/api_stream.go:22-26` |
| 10 | Client IP is taken from the leftmost `X-Forwarded-For` hop, which the client controls, instead of the rightmost trusted-proxy hop | `pkg/services/auth/http.go:61-66` |
| 11 | argon2id uses 64 MiB per hash with no concurrency cap, and register always hashes. The player per-IP limit is 10 (`pkg/services/auth/kind.go:59`) | `pkg/services/auth/password.go:23-24` |
| 12 | `/probe-ws` accepts with `InsecureSkipVerify: true` (origin check off) on the public mux | `pkg/net/probe.go:45-47` |
| 13 | Two origin allowlists, `--cors-origins` and `--ws-allowed-origins` | `pkg/universe/cors.go:19-40`; `pkg/universe/bootstrap.go:117-129` |
| 14 | Login reveals disabled or locked status before the password check | `pkg/services/auth/handlers.go:110-118` |
| 15 | `findCellOwningNetID` calls `Stage.LookupNetID` from the admin goroutine instead of through `RunOnLoop` | `pkg/universe/builtins_entity.go:229-248` (call at `:243`) |
| 16 | `Process.Cells`/`CellOwner` are exported fields that examples range without the lock | `examples/4node-basic/command_bots.go:211` |

Verified as sound and kept: mesh mTLS with identity binding (archived CE-006), default-deny inbound wire events, and the strict-length and allocation-budget decode semantics of `reflect_marshal.go`.

Related gap: there is no `runtime/metrics` export or pprof anywhere, so GC pauses from argon2 or allocation spikes are unobservable in production.

## 8. Client SDK and wire

Source: the client-SDK analysis and verifications in `areas.json`. Line counts re-counted at `f9e5ebf4`.

### 8.1 Duplicated TS runtime

- Seven TS runtime files (clock-sync, delta-decoder-core, interpolation-buffer, interpolation-core, playback-controller, prediction-buffer, reconciliation-gate; 1,710 lines per set) are copied byte-identically into `examples/{space,4node-basic,cube3d}/web/sdk/_core/` by `cmd/sdkgen/backend_ts.go:18-28`. That is **5,130 committed lines** (re-counted), 42% of the 12,297 committed generated-SDK lines.
- The source is `pkg/quantize/ts/` (2,995 lines including tests, re-counted).
- C#, by contrast, ships its runtime once as a library, `csharp/Mmokit.Sdk.Core`.

### 8.2 Client logic in three languages

- Playback, prediction and clock sync exist in TS (335/212/120 lines), C# (390/310/134) and a Go reference used only for goldens, `cmd/csharp-golden/playback_ref.go` (535 lines), which calls itself "a real drift risk" (`:8-9`).
- `InterpolationCore`, `InterpolationBuffer` and `ReconciliationGate` have no cross-language golden.
- Space's `web/src/prediction.ts` (352 lines) mirrors `system_ship_dynamics.go` (233 lines), held together by one JSON golden (`shipdyn_golden_test.go`). A Unity client would need a third copy.

### 8.3 Transport and packaging asymmetry

- The TS SDK is WebSocket-only and the C# SDK is UDP-only. The web client never uses datagrams, and Unity WebGL cannot use the C# SDK.
- No client-path compression exists beyond quantization and bitmask deltas.
- The generated C# SDK is **never committed** and is outside `schema-check`. It is emitted only to an external `UNITY_SDK_DIR` (`justfile:223-240`), and `Mmokit.Sdk.CliGame` fails without it (`csharp/Mmokit.Sdk.CliGame/Mmokit.Sdk.CliGame.csproj:32-44`). The only CI guard is the opt-in `-tags=csharptest` compile test (`justfile:220-221`). The TS output is committed three times.
- `csharp/Mmokit.Sdk.Core` targets netstandard2.1 with `LangVersion` 9.0 (`Mmokit.Sdk.Core.csproj:7-8`), which supports `Span` and `stackalloc`.

### 8.4 Schema dump needs PostgreSQL

Producing the schema, and therefore regenerating any SDK for **space and 4node-basic**, requires booting the game process against PostgreSQL. `simple` and `cube3d` dump without a database. The C# recipe says so directly ("Requires Postgres (just db-up)", `justfile:231-232`). The DB-free `sdk_typeid_parity_test.go` exists to work around this.

### 8.5 Type IDs and the fingerprint

- Wire type IDs are `fnv32a(reflect.Type.String())`, so a non-Go server would have to emulate Go type strings.
- The schema fingerprint is a 32-bit truncation of SHA-256 over Go `json.Marshal` of the projected schema, with a versioned domain prefix (`fingerprint.go:20`, truncation at `:70-75`), at the module root. A port must reproduce Go `encoding/json` field order and `omitempty` byte for byte, or bump the domain string as a planned break.
- The schema JSON is otherwise a language-neutral IDL, and sdkgen depends only on it.

### 8.6 Encoding logic duplication

Every encoding (`qvel`, `qangle`, `qnorm`, `qquat`, `f32`, string, slice) is a separate switch in each sdkgen backend and message family; `qvel` alone appears in 5 switch sites. A single encoding table would save about 300 lines (unmeasured). The server's encoders in `pkg/system` (`field_meta.go`, `field_writers.go`) plus `delta-decoder-core.ts` and `DeltaDecoderCore.cs` are further copies of the same table.

### 8.7 Go-side clients

- The space bot's `bot/world.go` (444 lines) hand-codes the snapshot layout, with stale comments claiming every kind carries `lockedBy` (only `ShipBundle` does). `typed_decoder.go` (296) decodes events with `ReflectUnmarshal` into the server's own types, so it is not a hand decoder. The bot is 1,573 non-test lines.
- `pkg/net/udpclient` (557 lines) is a public Go UDP client whose only consumer is `pkg/universe/udp_listener_test.go`. It is also the Go-side interop oracle for UDP framing. The C# UDP files total 1,110 lines (UdpCrypto 123, UdpProto 262, UdpSession 137, UdpTransport 438, UdpTransport.Socket 150).

### 8.8 Client-side allocation

- TS: `decodeEntity` builds a fresh entity object for every updated entity (`examples/space/web/sdk/delta-decoder.ts:376`). That churn matters more than the baseline copy in `applyDelta`, and in-place baseline patching is safe because the baseline is simply replaced (`:377`).
- C#: the managed ChaCha20-Poly1305 allocates about 11–13 objects per packet (`csharp/Mmokit.Sdk.Core/ChaCha20Poly1305.cs`, plus `UdpCrypto.cs:95`).

### 8.9 Per-entry timestamps

Every replicated entry carries `producedAtMs u64`, because replicas relay their producer's `ClusterClock.TickTime` verbatim (`pkg/system/replication.go:843-856`, `pkg/universe/border_replication.go:192-203`). Client playback reads that per-entity stamp (`delta-decoder.ts`, `_core/playback-controller.ts`, cube3d `interpolation-buffer.ts`). This is part of the 19-byte entry header in §2.8.

## 9. Industry practice

Source: `hitick_research.md` (tick rates, bandwidth, GC in shipped games) and `research.md` (language and runtime landscape). Rows marked "secondary" come from press, wikis or vendor blogs; "[bg]" marks the researcher's background knowledge, not re-verified.

### 9.1 Tick and update rates

| Game | Sim or tick rate | Update rate to clients | Scale | Source |
| --- | --- | --- | --- | --- |
| WoW Classic | Spell batch window 400 ms in 1.13.6, cut to 10 ms in 1.13.7 | not published | A layer reportedly holds about one realm (community estimate 2,500–3,000) | [Warcraft Tavern tracker](https://warcrafttavern.com/wow-classic/tools/blue-tracker/t/us/838945), [Blizzard forum](https://us.forums.blizzard.com/en/wow/t/wow-classic-version-1137-ptr-is-now-available/838945/137), [Wccftech](https://wccftech.com/wow-classic-layering-changes-detailed/amp/) |
| EVE Online | 1 Hz, chosen "to keep bandwidth requirements low enough for massive space battles"; Stackless Python, GIL-bound | 1 Hz | 6,739 pilots in one system, time dilation at ~10% | [CCP deep dive](https://www.eveonline.com/news/view/paint-your-ship-red-and-make-it-faster), [CCP TiDi](https://eveonline.com/article/introducing-time-dilation-tidi), [CCP M2-XFE](https://www.eveonline.com/news/view/the-second-timer-in-m2-xfe) |
| FFXIV | Position checked every 0.3 s in ARR (secondary) | ~3 Hz | n/a | [SE forum](https://forum.square-enix.com/ffxiv/threads/112171-.3-Second-Positional-Update-Delay-(Requesting-Dev-Response)?p=1591119) |
| OSRS | 600 ms tick | 1.67 Hz | n/a | [OSRS wiki](https://oldschool.runescape.wiki/w/RuneScape_clock) |
| New World | User state processed "30 times a second" vs "around five" in a traditional MMO | n/a | 2,500 players, 7,000+ AI per world | [AWS blog](https://aws.amazon.com/blogs/gametech/the-unique-architecture-behind-amazon-games-seamless-mmo-new-world/) |
| Star Citizen | not published | n/a | 350 players across 2 servers (2024); ~500 per shard in 4.0 | [CIG letter](https://starcitizen.tools/Comm-Link:Letter_from_the_Chairman_-_2024-03-14), [4.0 wiki](https://starcitizen.tools/Update%3AStar_Citizen_Alpha_4.0.0) |
| Veloren (Rust) | 30 TPS (2020) | n/a | n/a | [devblog 93](https://veloren.net/devblog-93) |
| Fortnite | 30 Hz, up from 20 (secondary) | n/a | 100 players, ~50,000 replicated actors | [Epic RepGraph](https://dev.epicgames.com/documentation/en-us/unreal-engine/replication-graph-in-unreal-engine), [Overclock3d](https://overclock3d.net/news/software/fortnites-update-4-2-promises-increased-performance-and-higher-tick-rates/) |
| Overwatch | 16 ms command frames (~62.5 Hz), 7 ms in tournament mode | 63 Hz in high-bandwidth mode (was ~21) | 12 players | [Ford GDC 2017](https://youtu.be/8QHHVpBiG-I), [Edgegap](https://edgegap.com/blog/game-backend-deep-dive-overwatch-2016-netcode-architecture-rollback) |
| Valorant | 128 Hz (7.8125 ms); target 2.34 ms per server frame, ~3 games per core | 128 Hz | 10 players | [Riot tech blog](https://technology.riotgames.com/node/112), [Riot perf post](https://playvalorant.com/en-us/news/dev/how-we-got-to-the-best-performing-valorant-servers-since-launch/) |
| CS2 | 64 Hz plus sub-tick action timestamps (secondary) | 64 Hz | 10 players | [Edgegap](https://edgegap.com/blog/game-server-tick-rate-explained-gameplay-precision-vs-infrastructure-cost) |

No shipped dense MMO replicates to crowds at 60–120 Hz. They run at 1–30 Hz. Rates of 64–128 Hz exist only in games with 10–100 players per server, and there the documented limits were CPU per frame and replication volume. Valorant's worst regression was replication (one line in the UE 4.26 upgrade made it "unplayable" at 22 clients), not memory. No public case was found where GC was the limit.

### 9.2 Bandwidth and pair-count math

- **Per client:** 1,000 visible players × 20 B × 60 Hz = 1.2 MB/s, about **9.6 Mbit/s down**; 19.2 Mbit/s at 120 Hz; 3.2 Mbit/s at 20 Hz.
- **Server egress:** 1,000 such viewers in one crowd = about **9.6 Gbit/s at 60 Hz**, 19 Gbit/s at 120 Hz, before headers, acks and loss recovery.
- **Reference:** Halo: Reach needed about 250 kbit/s of host upstream for a 16-player game ([UCL summary](https://ng.cs.ucl.ac.uk/?p=115)).
- **Relevancy pairs:** 1,000 viewers × 10,000 entities = 10M pairs per send tick, 600M/s at 60 Hz and 1.2G/s at 120 Hz. At ~1 ns per pair that is 0.6–1.2 CPU-seconds per second just to decide what to send, in any language.

For comparison, mmokit's archived 48 KB/s per-client budget at 20 Hz is about 2.4 KB per tick, against today's 35 B per moving entity (§2.8).

### 9.3 How shipped games cap replication

- **Priority accumulator** ([Gaffer on Games](https://gafferongames.com/post/state_synchronization/)): priority accrues per object per frame; the highest totals fill a byte budget; sent objects reset, skipped ones keep their total, so nothing starves.
- **Halo: Reach:** unreliable, prioritized replication; 80%+ bandwidth cut from Halo 3, mostly by design ([Edgegap](https://edgegap.com/blog/game-backend-deep-dive-halo-reach-netcode-host-migration), secondary).
- **Unreal Replication Graph:** a per-actor, per-connection relevancy check "will bottleneck the server's CPU"; fixes are spatial grid nodes, always/never-relevant lists, and dormancy ([Epic](https://dev.epicgames.com/documentation/en-us/unreal-engine/replication-graph-in-unreal-engine)). [Iris](https://dev.epicgames.com/documentation/en-us/unreal-engine/introduction-to-iris-in-unreal-engine) adds shared work across connections, and is still opt-in and Experimental.
- **Unreal update-rate LOD** ([docs](https://docs.unrealengine.com/4.27/InteractiveExperiences/Networking/Actors/Properties)): `NetUpdateFrequency` 10 Hz for player characters, 5 Hz for AI, 2 Hz for background actors; adaptive frequency drops idle actors after 2–7 s.
- **EVE time dilation:** "a large majority of the load in large engagements is tied to the clock" ([CCP](https://eveonline.com/article/introducing-time-dilation-tidi)).
- **Destiny:** each world area gets its own mesh of the players in it ([GDC Vault](https://gdcvault.com/play/1022246/Shared-World-Shooter-Destiny-s)).
- **Star Citizen:** the replication layer became a standalone service in 3.21 ([starcitizen.tools](https://starcitizen.tools/Replication_layer)).

### 9.4 Simulation rate vs replication rate

- Unity Netcode for Entities simulates at 60 Hz by default; a lower `NetworkTickRate` "will save CPU time and bandwidth" ([Unity docs](https://docs.unity3d.com/Packages/com.unity.netcode@1.5/manual/client-server-worlds.html)).
- Unreal replicates each actor at its own `NetUpdateFrequency`, typically 2–10 Hz.
- CS2 keeps 64 Hz and timestamps actions inside a tick.
- Overwatch warned of a server "death spiral" when late frames force catch-up ticks.
- **Typical pattern:** simulate at 30–60 Hz; replicate at 10–30 Hz near the viewer and 1–5 Hz far away; timestamp input and hit detection rather than raising the rate.

### 9.5 GC'd servers vs Rust servers

- **Discord (Go → Rust, not a game):** latency spikes every ~2 minutes from Go's forced GC scanning an LRU cache of tens of millions of entries; GOGC changes did nothing because the service allocated little ([Discord](https://discord.com/blog/why-discord-is-switching-from-go-to-rust)). The cause was a large pointer-rich live heap, the most relevant warning for mmokit.
- **Twitch (Go chat):** ~1.5M goroutines per process; pauses fell from seconds (Go 1.2) to ~1 ms (1.7) as the runtime team fixed causes upstream ([Twitch](https://blog.twitch.tv/en/2016/07/05/gos-march-to-low-latency-gc-a6fa96f06eb7/)).
- **Minecraft/Paper (Java, 20 TPS):** recommended G1 flags target 200 ms pauses, "aiming for at most loss of 4 ticks", against "an extremely high memory allocation rate" ([PaperMC](https://docs.papermc.io/paper/aikars-flags)). ZGC pauses are "typically shorter than one millisecond" ([JEP 439](https://openjdk.org/jeps/439)).
- **Nakama (Go):** authoritative match tick capped at 1–60 Hz, no stated reason ([Heroic Labs](https://heroiclabs.com/docs/nakama/server-framework/go-runtime/function-reference/match-handler)).
- **Veloren (Rust):** documented tick problems were terrain and chunk serialization (~15% of CPU) and clock handling, not memory ([devblog 172](https://veloren.net/devblog-172)).
- **BitCraft/SpacetimeDB (Rust):** scales with single-threaded per-region databases; no statement that avoiding GC decided the language. Its May 2026 benchmark had TS modules beating Rust (304k vs 266k TPS), so host architecture dominates ([SpacetimeDB](https://spacetimedb.com/blog/benchmarking)).
- No Go game-server postmortem reports a GC wall at high tick rates, and no Rust game server says avoiding GC was decisive.

### 9.6 Go runtime facts

- **Noscan:** "Pointer-free values are segregated from other values… using indices into a slice… instead of pointers, can aid in reducing GC costs" ([GC guide](https://go.dev/doc/gc-guide)); confirmed in local runtime source `runtime/mheap.go:576-599` (go1.26.6).
- **Cost model:** GC CPU per cycle = fixed cost + per-byte cost × live heap, driven by pointers; doubling GOGC "will double heap memory overheads and roughly halve GC CPU cost".
- **Forced GC every 2 minutes:** `runtime/proc.go:6476`, `var forcegcperiod int64 = 2 * 60 * 1e9` (go1.26.6). With a pointer-free bulk heap those cycles only mark pointer-carrying roots.
- **STW:** pause length does not grow with heap size; it is "more strongly proportional to GOMAXPROCS". The 2018 target was 500 µs per cycle ([ISMM keynote](https://go.dev/blog/ismmkeynote)). Go 1.22+ exposes `/sched/pauses/total/gc:seconds` ([golang/go#63340](https://golang.org/issue/63340)).
- **Latency sources:** STW, 25% of CPU during mark, mark assists (over 5% in `gcAssistAlloc` means "out-pacing the GC"), write barriers, stack scans.
- **GOMEMLIMIT** is soft; GC CPU is capped at about 50%, so a limit set too low slows the program "at most by 2x".
- **Green Tea** is the Go 1.26 default: 10–40% less GC overhead, no pause-time claim ([Go 1.26 notes](https://go.dev/doc/go1.26), [Green Tea blog](https://go.dev/blog/greenteagc)). Real-world results are mixed ([heise](https://heise.de/-11173027), [dev.to](https://dev.to/zmey56/no-go-126-did-not-make-your-service-40-faster-3a41)).
- **Go 1.27** (20 Aug 2026): generic methods (cannot implement interface methods), size-specialized malloc for objects up to 80 B, no GC algorithm change ([Go 1.27 notes](https://go.dev/doc/go1.27)). SIMD: experimental `simd/archsimd` in 1.26 (amd64, `GOEXPERIMENT=simd`); 1.27 adds arm64, wasm and a portable `simd` package, still experimental ([simd blog](https://go.dev/blog/simd-experiment)). Arenas remain ungraduated.
- **PGO:** roughly 2–14% CPU [bg] ([go.dev/doc/pgo](https://go.dev/doc/pgo)). Container-aware GOMAXPROCS and the flight recorder landed in 1.25 ([blog](https://go.dev/blog/container-aware-gomaxprocs)).

### 9.7 Language landscape

- **Rust:** bevy_ecs (0.18 March 2026), Lightyear 0.28/0.29 on bevy_replicon, and wtransport 0.7 ("not considered completely production-ready") are all 0.x ([docs.rs/bevy](https://docs.rs/bevy/latest/), [lightyear](https://github.com/cBournhonesque/lightyear/releases), [wtransport](https://docs.rs/crate/wtransport/latest)). The 2026 fast-builds work is roadmap, not shipped ([goals.rust-lang.org](https://goals.rust-lang.org/2026/roadmap-fast-builds.html)). Hot reload (Dioxus `subsecond`) is experimental ([docs.rs/subsecond](https://docs.rs/subsecond/)).
- **C#/Unity:** Unity 6.7 LTS is the final Mono release; Unity 7.0 brings a supported CoreCLR editor and desktop player on .NET 10 / C# 14 with no date; performance work is deferred to the LTS after 7.0, in 2027; mobile and console stay on IL2CPP ([Unity forum, June 2026](https://discussions.unity.com/t/coreclr-scripting-and-serialization-update-june-2026/1723299)). Shared code is pinned to netstandard2.1/C# 9 until then. .NET 10 uses DATAS GC by default ([devblogs](https://devblogs.microsoft.com/dotnet/preparing-for-dotnet-10-gc/)).
- **Transport:** WebTransport became Baseline in March 2026 when Safari 26.4 shipped it ([webrtc.ventures](https://webrtc.ventures/2026/04/webtransport-is-now-baseline-what-it-means-for-real-time-media/)).
- **Vendor risk:** Hathora hosting shut down 5 May 2026 ([supercraft](https://crux.supercraft.host/blog/hathora-shut-down-where-to-go-after-may-2026/)); SpatialOS games died on cost and lock-in, not language ([PCGamesInsider](https://www.pcgamesinsider.biz/news/69519/ambitious-visionary-products-always-contain-some-risk-says-improbable-after-third-spatialos-project-bites-the-dust/)).
- **Comparable systems:** Nakama is Go ([docs](https://heroiclabs.com/docs/)); EVE runs ~2.4M lines of Python, moving to Python 3 in 2026 ([CCP](https://eveonline.com/news/view/the-move-to-python-3-begins)); Roblox runs Luau over a C++ core ([docs](https://create.roblox.com/docs/luau/native-code-gen)); Metaplay sells shared C# server/Unity logic ([FAQ](https://www.metaplay.io/faq)). None won or lost on the language.
- **AI agents by language:** no rigorous Go vs Rust vs C# agent success-rate table exists. Multi-SWE-bench finds systems languages (Go, Rust) resolve worse than Python/Java ([arXiv 2504.02605](https://arxiv.org/abs/2504.02605)); Rust-SWE-bench exists because Rust issue resolution is hard for agents ([arXiv 2602.22764](https://www.alphaxiv.org/abs/2602.22764)); SafeTrans found models reach "compiles" (89–93% repair) while losing the program's intent ([arXiv 2505.10708](https://arxiv.org/pdf/2505.10708)); RustAssistant fixed ~74% of real compile errors ([arXiv 2308.05177](https://arxiv.org/pdf/2308.05177)).
