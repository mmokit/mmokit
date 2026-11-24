# Architecture decision records

An ADR records one decision that constrains future work: what was decided, why, what it costs, what was rejected, and what measurable event would reopen it. ADRs own *decisions*. They do not own status (program plans and [`roadmap.md`](../roadmap.md) do), current behavior ([`architecture.md`](../architecture.md) does), or rules for agents ([`AGENTS.md`](../../AGENTS.md) does). [ADR-0002](0002-documentation-model.md) defines that split.

## When to write one

Write an ADR when a decision:

- constrains future work beyond the change that introduces it (a language, a wire rule, an ownership boundary, a process model, a documentation rule), or
- reverses or narrows an earlier decision, including a non-goal in [`roadmap.md` §3](../roadmap.md) or a row in its "deliberately not doing" section.

Do not write one for a choice the code and its tests already make self-evident, for a unit of planned work (that belongs in a program plan), or for a status change.

## Numbering and files

- Files are `NNNN-kebab-title.md`, numbered sequentially from `0001`. Numbers are never reused, including for a Proposed ADR that is withdrawn.
- Copy [`0000-template.md`](0000-template.md). It is the template, not a decision.
- Cite an ADR as `ADR-NNNN`, linking the file.

## Statuses

| Status | Meaning | Allowed edits |
| --- | --- | --- |
| Proposed | Under discussion; nothing may rely on it yet. | Anything. |
| Accepted | In force. Code, plans and other docs may cite it. | Links, typos, and the status line only. A changed decision needs a new ADR. |
| Superseded | Replaced by a later ADR. The status line names it: `Superseded by ADR-NNNN (YYYY-MM-DD)`. | The status line only. |

A Proposed ADR that is declined is deleted in the change that declines it; if the declined option is worth remembering, record it under "Alternatives considered" in whichever ADR was accepted, or in the "deliberately not doing" section of `roadmap.md`. The superseding ADR states what it replaces in its Context section, and the superseded ADR stays in place as history.

## Index

| ADR | Title | Status | Date |
| --- | --- | --- | --- |
| [0001](0001-stay-in-go.md) | Stay in Go; re-architect toward a data-oriented endstate | Accepted | 2026-10-30 |
| [0002](0002-documentation-model.md) | Documentation model: one owner per fact, programs, ADRs, archive | Accepted | 2026-10-30 |
| [0003](0003-rational-cluster-clock.md) | The cluster clock is integer nanoseconds and the tick rate is rational | Accepted | 2026-11-25 |

Add a row in the same change that adds an ADR or changes a status.
