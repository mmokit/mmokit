# Modernization program

**Adopted:** 2026-10-30 ([ADR-0001](../../adr/0001-stay-in-go.md)). Phase status is one line per phase in [`docs/roadmap.md`](../../roadmap.md) §5; unit status lives only in [`plan.md`](plan.md).

mmokit stays in Go ([ADR-0001](../../adr/0001-stay-in-go.md)) and rebuilds its data plane, control plane and game-author API around data-oriented structures: a once-per-entity snapshot arena feeding per-viewer replication, a single-writer coordinator actor over one in-process and distributed data path, one schema generated from the composed modules for Go, TypeScript and C#, and one declarative `Module` as the only way game code registers anything. The measured case is that today's bottleneck is design, not the language, so the program spends its effort on structure and keeps the cell loop allocation-free in steady state. [`endstate.md`](endstate.md) §1 is the summary of the target; this README only says how to work on it.

## Program files

| File | Owns | Do not look here for |
| --- | --- | --- |
| `README.md` (this file) | Purpose, file map, agent quickstart, the paste-able session goal | Status, design, sequencing |
| [`endstate.md`](endstate.md) | The target design: what the finished system is, with "replaces X" citations against current source; open design questions in §18 | Order of work, effort, status, measurements |
| [`plan.md`](plan.md) | §0 agent operating procedure and stop-and-ask rules; §1 phases; every unit (`MOD-<phase>.<n>`) with Depends-on, exit test and **Status** (`open`, `in progress`, `done <sha>`, `blocked <reason>`) | Design rationale (endstate) or numbers (evidence) |
| [`evidence.md`](evidence.md) plus `evidence-YYYY-MM-DD.md` | Dated measurements and verified findings with method and `path:line` citations. `evidence.md` is the frozen 2026-10-30 snapshot; each later measurement session writes a new `evidence-YYYY-MM-DD.md` (one per date; same-date runs append to it) | Targets (endstate §17) or decisions (ADRs) |
| [`notes/`](notes/README.md) | Dated working notes, including Superpowers and other plugin output | Anything authoritative; notes are never status |

Rules for every program file are in [`docs/programs/README.md`](../README.md) and [ADR-0002](../../adr/0002-documentation-model.md). The language decision and its revisit triggers belong to ADR-0001; open items the program has not absorbed stay in the [`docs/roadmap.md`](../../roadmap.md) §6 register under their original archived IDs (`CE-*`, `WS-*`, archived section numbers); absorbed ones are mapped to units in [`plan.md`](plan.md) §14.

## Agent quickstart

### Read order

1. [`AGENTS.md`](../../../AGENTS.md): authority order, working rules, invariants, validation table. It wins over every program document on how to work.
2. This README.
3. [`plan.md`](plan.md) §0, the agent operating procedure, in full.
4. The active phase (computed by `plan.md` §0.2 step 1) in `plan.md` §1, then that phase's units, starting with the one you will take.
5. Only the [`endstate.md`](endstate.md) and [`evidence.md`](evidence.md) sections the unit cites. Both are long; read by section, not front to back.
6. Current source at every cited `path:line`. Line numbers drift: re-locate each one with `rg` before relying on it, and treat source as right when it disagrees with a document (then fix the document in the same change).

### Picking the next unit

- Work only inside the active phase as `plan.md` §0.2 step 1 defines it.
- Take the lowest-numbered unit whose Status is `open` and whose Depends-on units are all `done <sha>`. A unit that is `in progress` belongs to another session; do not take it unless `plan.md` §0.2 step 1a marks it stale. A `blocked` unit waits for the owner.
- If no unit qualifies, stop and report the blocking units; do not open the next phase yourself.
- Status lives only in `plan.md`. Set `in progress` when you start, and `done <sha>` with the commit that satisfies the exit test, as §0 prescribes. Never record status in this README, the endstate, evidence, a notes file, an ADR or a commit-only trail.

### Stop and ask

[`plan.md`](plan.md) §0.4 is the complete stop-and-ask list; read it before starting a unit. AGENTS.md also reserves pushing, `just db-reset`, long-running recipes and background processes for the owner.

## Paste-able goal

Paste this into a fresh agent session at the repository root to run the program autonomously.

```text
Goal: advance the mmokit modernization program, one plan unit at a time, until a
stop condition.

Setup: read AGENTS.md, then docs/programs/modernization/README.md, then
docs/programs/modernization/plan.md §0 (agent operating procedure) and follow
§0 exactly. Work in the main checkout on `main`; no git worktrees, no feature
branches. You are authorized to commit to the local `main`; never push.

Loop:
1. In the active phase (plan.md §0.2 step 1), pick the lowest-numbered unit
   with Status `open` whose Depends-on units are all `done <sha>`. If none
   qualifies, stop and report what blocks.
2. Set its Status to `in progress` in plan.md.
3. Read only the endstate.md and evidence.md sections the unit cites, then the
   cited source. Verify every identifier and path:line with rg before use.
4. Write the unit's exit test first when the unit says to, then implement.
   Follow AGENTS.md §4-§8. Run the AGENTS.md §11 checks for every changed area;
   benchmarks one at a time under timeout, nice and taskset.
5. Commit the unit (Conventional Commit with a `Unit: MOD-x.y` trailer; the
   body says why and carries any measurement), then record Status
   `done <sha>` in an immediate follow-up commit as plan.md §0.2 step 7
   prescribes. Update the owning document of any fact the unit changed in the
   same commit; write new measurements to
   docs/programs/modernization/evidence-YYYY-MM-DD.md (never edit
   evidence.md).
6. Repeat from 1.

Stop and ask me on any plan.md §0.4 condition, setting the unit `blocked` as
§0.2 step 1a says. Do not push. Do not
run long-running recipes or leave background processes. Put specs, plans and
brainstorms in docs/programs/modernization/notes/YYYY-MM-DD-<topic>.md, never
docs/superpowers/ or docs/archive/.

When you stop, report: units completed with SHAs, the unit in progress if any,
checks run and checks not run with the missing prerequisite, and open questions.
```
