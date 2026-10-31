# Programs

A **program** is a multi-phase effort large enough to need its own target design, an executable plan, and recorded evidence: weeks to months of work, several phases, and units that more than one agent session will pick up. Work that fits in one change or one open item is not a program; track it in the open-items register of [`docs/roadmap.md`](../roadmap.md) §6 instead.

## Current programs

| Program | Decision |
| --- | --- |
| [modernization](modernization/README.md) | [ADR-0001](../adr/0001-stay-in-go.md) |

Program and phase status live in [`docs/roadmap.md`](../roadmap.md) §5; unit status lives in each program's `plan.md`.

The 2D/3D program that ran through 2026-08 predates this structure. Its record is `docs/archive/roadmap-2026-08.md` §7; its remaining work is tracked in [`docs/roadmap.md`](../roadmap.md) §6.

## What a program directory contains

Each program lives in `docs/programs/<name>/`, and each file owns one kind of fact:

| File | Owns | Changes when |
| --- | --- | --- |
| `README.md` | Overview, scope, and the agent quickstart: read order, where status lives, how to pick the next unit | The program's shape or procedure changes |
| `endstate.md` | The target design: what the system looks like when the program is done, with current source citations | A design decision changes (record the reason in an ADR when it constrains other work) |
| `plan.md` | The executable plan: an agent operating procedure in §0, then every phase broken into units with stable IDs (`<PREFIX>-<phase>.<n>`), each with dependencies, exit test and a **Status** field. **Unit status lives here and nowhere else.** | Every time a unit starts, lands or is blocked |
| `evidence.md` plus `evidence-YYYY-MM-DD.md` | Dated measurements and verified findings that justify the plan, with methodology and `path:line` citations, so the plan and endstate can cite "evidence §x" | New measurements go in a new dated `evidence-YYYY-MM-DD.md` (same-date runs append to it); existing evidence files are never edited |
| `notes/` | Optional dated working notes: plugin-generated specs and plans, spikes, brainstorms (`notes/YYYY-MM-DD-<topic>.md`) | Freely while work is in flight; notes are never status and never authority |

Status rules:

- A unit's Status is one of `open`, `in progress`, `done <sha>`, or `blocked <reason>`, and is updated in the same change that does the work (or the one immediately after, for the `done` SHA).
- [`docs/roadmap.md`](../roadmap.md) §5 carries one line per phase, pointing at the plan. It never repeats unit status.
- Decisions that outlive the program, or constrain work outside it, become ADRs in [`docs/adr/`](../adr/README.md). The endstate links them.

## Adding a program

1. Record the decision that starts it. If it constrains future work beyond the program (a language, a wire rule, an ownership boundary), write an ADR first.
2. Create `docs/programs/<name>/` with `README.md`, `endstate.md`, `plan.md` and `evidence.md` in the shape above. Choose a unit-ID prefix that no other program uses.
3. Write `plan.md` §0 (the agent operating procedure) before any unit, including the stop-and-ask rules.
4. Move each open item the program absorbs out of the roadmap register into the plan's open-items mapping, so every item has exactly one owner.
5. Add the program to the table above, to [`docs/roadmap.md`](../roadmap.md) §5, and to [`docs/README.md`](../README.md).

## Finishing a program

When the last unit is `done` (or the program is abandoned), update [`docs/architecture.md`](../architecture.md) to describe the result as current state. Then, in one commit, `git mv` the program directory to `docs/archive/programs/<name>/`, re-point any live links into it, add its row to [`docs/archive/README.md`](../archive/README.md), remove its row from the table above, and remove its roadmap §5 section (or move it to roadmap §7 if abandoned), as [ADR-0002](../adr/0002-documentation-model.md) prescribes.
