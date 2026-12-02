# ADR-0003: The cluster clock is integer nanoseconds and the tick rate is rational

- **Status:** Accepted
- **Date:** 2026-11-25
- **Deciders:** project owner, through the modernization endstate ([endstate §4.2](../programs/modernization/endstate.md)) and plan decision D9, which makes recording it here a plan unit rather than an owner gate; recorded by MOD-0.32
- **Supersedes:** none
- **Amended:** 2026-12-02 by MOD-3.3, which settled rules 6 and 7 (step stamps, the dilation metrics, and dilation at a handoff's commit slot)

## Context

Exact 60 and 120 Hz ticks are unschedulable today. The tick period is a whole number of milliseconds by construction: `ClusterClock.ClusterTick` quantizes a millisecond wall clock by the period, and `TickTime` multiplies it back (`pkg/universe/cluster_clock.go:90`, `:113`). The tick stream and the producer-stamp grid (`producedAtMs`, `pkg/system/replication.go:843-856`) must be the same grid, so a fractional period cannot be scheduled. As a result 60 Hz runs at 58.8 Hz and 120 Hz at 125 Hz (`pkg/engine/tick_schedule.go:19-30`). The archived CE-008 work established that the whole-millisecond period is a cluster-clock constraint, not a rounding choice (`docs/archive/roadmap-2026-08.md`, CE-008). [ADR-0001](0001-stay-in-go.md) names this a real blocker that is independent of language.

The loop also wakes late. It is driven by `time.NewTicker` (`pkg/engine/loop.go:188`), and `time.Sleep`-class timers wake about 0.6 ms late at p50. A locked OS thread sleeping with `clock_nanosleep` measured 0.145 ms at p50 and 0.446 ms at p99 ([evidence §5.3](../programs/modernization/evidence.md)). At 120 Hz the period is 8.33 ms, so 0.6 ms of lateness is 7% of the budget before any work runs.

## Decision

We will run the cluster on an integer-nanosecond clock with a rational simulation rate, and derive every tick from a slot grid that is computed, never accumulated. The rules:

1. **Clock.** The cluster clock is integer nanoseconds since a cluster epoch. Millisecond values (the v2 wire's `producedAtMs`) are exact functions of it, never a second source of truth.
2. **Rate.** The simulation rate is a rational `num/den` Hz with positive integers, so 60, 120, 30 and 20 Hz, and rates such as 59.94, are all exact. `dt = den/num` seconds, fixed for every step.
3. **Slots.** Slot `k` starts at `epoch + floor(k × den × 1e9 / num)` ns, computed from `k` with overflow-safe integer arithmetic, never by adding a period. There is therefore no drift, and every node computes the identical grid. `slotOf(t)` is the inverse: the largest `k` whose start is at or before `t`.
4. **The slot index is the tick.** The wire tick, commit-tick handoff, producer stamps and border frames all carry slot indices on this one grid. `ClusterTick`, `TickTime` and the producer stamp change together in one unit, since they are the same grid (the plan's Phase 0 trap). Changing one alone splits the stamp grid from the tick stream, and clients see that as jitter across an authority handoff. Since MOD-3.3 one per-step value carries both: a step's tick is the slot it started in (`Engine.StepSlot`) and its stamp is that slot's start (`Engine.StepTimeMs`), never a clock reading taken mid-step.
5. **Timer.** Each cell loop runs on a locked OS thread (`runtime.LockOSThread`). On Linux it sleeps to the next slot boundary with `clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME)`; other platforms use a portable `time.Sleep` fallback. The absolute deadline is the slot start, so lateness never accumulates.
6. **Overrun is time dilation.** A loop that misses slots does not run catch-up steps. It runs its next step at the next slot it can reach, and the skipped slots are counted (MOD-3.3). The effective rate (`tick_rate_hz`, `ServerConfig.TickRate` as reported) is measured from the interval between step starts. `dt` stays fixed, so simulated time falls behind wall time, and every step is stamped with the slot it started in, however long it ran; clients see the slowdown as stamps further apart. The loop exports the skipped slots and the dilation factor (steps run ÷ slots elapsed over the last second of steps) per cell, and below a configured floor marks the cell overloaded, the signal a placement controller acts on (endstate §10.5).
7. **Dilation and handoff.** A dilated destination may never step on the exact commit slot of a handoff. The authoritative step is the first step at or after the commit slot: both ends compare the commit slot with the slot their step started in, by `<=`, so a destination that skipped the commit slot commits on its next step, and its first authoritative sample is stamped with a slot at or after the commit slot. MOD-3.1 landed the slot grid with that rule, and MOD-3.3 settled it ([endstate §4.5](../programs/modernization/endstate.md)) and tests it with a dilated destination (`TestDilatedDestinationCommitsOnFirstStepAtOrAfterCommitSlot`).

## Consequences

- **Easier:** exact 30, 60 and 120 Hz, and any rational rate; no drift between nodes; a tick index that means the same wall time everywhere; replication stamps that are an exact function of the tick, so interpolation sees no grid mismatch at handoffs.
- **Harder:**
  - The clock, the stamp and the wire tick must move in one change (MOD-3.1), across `pkg/engine`, `pkg/universe` and `pkg/system`.
  - Locked threads cost one OS thread per cell loop, which matters for host sizing (MOD-3.13).
  - `clock_nanosleep` is Linux-only, so other platforms schedule less precisely through the fallback. Production targets Linux.
- **Wire:** the v2 wire keeps `producedAtMs` in milliseconds, computed exactly from slot time; Phase 6's wire v3 carries slot indices.
- **Where it lives:** MOD-0.33 prototypes the slot math and the timer in `pkg/engine/slotclock`, not wired into the loop. MOD-3.1 wires the clock, MOD-3.2 the timer and MOD-3.3 the dilation. [endstate §4.2](../programs/modernization/endstate.md) is the design these units implement.

## Alternatives considered

- **Keep whole-millisecond periods and pick the nearest rate.** This is today's behaviour. It rules out exact 60 and 120 Hz, which the endstate targets, and the error is fixed: 2% at 60 Hz, 4% at 120 Hz.
- **Floating-point seconds with an accumulated period.** This drifts: rounding error accumulates per tick, and nodes that started at different times disagree on tick boundaries. Computing slot starts from `k` in integers removes both.
- **Microsecond fixed point.** Exact for 20 Hz, but not for 60 Hz (16,666.67 µs) or 120 Hz (8,333.33 µs). Rational slot math is exact for every rate, and its cost is the same.
- **Catch-up steps on overrun.** Running the missed steps back to back makes an overloaded cell fall further behind (a spiral of death) and bursts replication. Dilation keeps each step's cost bounded and makes the overload visible as a lower effective rate.

## Revisit triggers

- On the target host class, scheduled-wake lateness at p99 exceeds 5% of the period on a locked thread with `clock_nanosleep`. That would mean the timer, not the design, limits the rate; measure it with `BenchmarkSlotTimerLateness` (MOD-0.33).
- A single cluster has to run cells at different simulation rates. The single global slot grid in rule 4 assumes one rate per cluster.

## References

- [Endstate §4.2](../programs/modernization/endstate.md) (cluster clock and tick timing) and §4.5 (overrun policy; dilation and handoff, an open question in §18 until MOD-3.3).
- [Evidence §5.3](../programs/modernization/evidence.md) (timer noise control) and §5.5 (120 Hz A/B).
- [ADR-0001](0001-stay-in-go.md), which names 60/120 Hz as a concern measured before staying in Go.
- `docs/archive/roadmap-2026-08.md`, CE-008 (tick timing and loop-job lifecycle; the whole-millisecond constraint).
- Plan units MOD-0.33, MOD-3.1, MOD-3.2, MOD-3.3 and MOD-3.13 ([plan](../programs/modernization/plan.md)).
