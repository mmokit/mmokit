# Archive

Historical documentation, moved here on 2026-10-30 when the documentation was reorganized around programs and ADRs ([ADR-0002](../adr/0002-documentation-model.md)). Everything in this directory is **immutable history**: it records what was believed, planned or decided at a point in time. It is **not proof of current behavior**, and several documents here describe APIs that have since been removed or renamed. Verify any claim against current source before relying on it.

## Contents

| Path | What it is | Span |
| --- | --- | --- |
| [`roadmap-2026-08.md`](roadmap-2026-08.md) | The previous single-source roadmap: §1-§4 vision, non-goals and principles; §5 state at the time; §6 the CE-, WS- and OSS- item tracker with criteria and closure records; §7 the 2D/3D and multi-genre program; §8 superseded and declined work; §9 document map. Last verified against source 2026-08-23. | to 2026-08 |
| [`superpowers/specs/`](superpowers/specs/) | 94 dated design specs written with the Superpowers plugin workflow. | 2026-03-18 to 2026-07-28 |
| [`superpowers/plans/`](superpowers/plans/) | 129 dated implementation plans from the same workflow, most paired with a spec. | 2026-03-18 to 2026-07-28 |
| [`superpowers/audits/`](superpowers/audits/) | One audit: the 2026-04-22 overlap-handoff parallel-path audit. | 2026-04-22 |
| `ecs-hierarchy.excalidraw` | A retired Excalidraw diagram of the ECS hierarchy. The maintained diagram is [`architecture.excalidraw`](../../architecture.excalidraw) at the repository root. | undated |

## Where the live content went

- Vision, non-goals (same numbering, 1-5), design principles, every still-open roadmap item (same IDs) and declined work: [`docs/roadmap.md`](../roadmap.md).
- Active planned work and its status: [`docs/programs/`](../programs/README.md).
- Decisions: [`docs/adr/`](../adr/README.md).
- Current behavior: [`docs/architecture.md`](../architecture.md) and the source.

## Rules

- **Do not edit archived files** except to fix a link broken by a later move ([ADR-0002](../adr/0002-documentation-model.md)); never fix stale facts. Links already broken by the 2026-10-30 move (they resolve against `docs/roadmap.md` and `docs/superpowers/...`) may stay broken; that is expected.
- **Add to the archive only with `git mv`**, so `git log --follow` keeps each file's history, and add a row to the table above in the same change.
- **Do not write new material here.** New plugin specs and plans go under the owning program's `notes/` directory ([`docs/programs/README.md`](../programs/README.md)).

## How to cite

Cite by full path plus a section or item ID, never by a bare filename or a line number:

- `docs/archive/roadmap-2026-08.md` §6.7, or an item ID such as CE-002. Item IDs are stable: an item still open keeps its ID in the [`roadmap.md`](../roadmap.md) open-items register, so cite the register for current status and the archive for the original criteria and history.
- `docs/archive/superpowers/specs/2026-07-28-mesh-authentication-design.md` for a design record.

A citation to the archive explains where something came from. It never justifies current behavior on its own; pair it with a source citation (`path:line`) when the claim is about what the code does now.
