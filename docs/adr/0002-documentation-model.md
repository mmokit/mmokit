# ADR-0002: Documentation model: one owner per fact, programs, ADRs, archive

- **Status:** Accepted
- **Date:** 2026-10-30
- **Deciders:** project owner
- **Supersedes:** none (replaces the pre-2026-10-30 layout described below)

## Context

Before 2026-10-30 the documentation had three structural problems:

- **Status lived in prose that drifted.** One roadmap carried vision, every tracked item, unit tables and completed history (`docs/archive/roadmap-2026-08.md`). A sole open item could hide inside a section headed Done, and estimates went stale in place.
- **Design history was treated as a design record.** About 7.8 MB of dated Superpowers specs, plans and audits under `docs/superpowers/` were cited from code comments and agent rules, although many describe removed APIs.
- **Rules were duplicated.** `AGENTS.md`, `CLAUDE.md`, `CONTRIBUTING.md` and per-user agent memory each restated invariants, and they disagreed (for example, 2D-only versus implemented 3D).

The modernization program ([ADR-0001](0001-stay-in-go.md)) needs a home for an endstate, an executable plan with unit-level status, and the evidence behind it, without repeating those problems. The owner authorized treating every existing doc as archivable.

## Decision

Every fact has exactly one owning document. Other documents link to the owner instead of restating it. Ownership is by kind of fact:

| Kind of fact | Owner |
| --- | --- |
| Rules for coding agents: authority order, invariants, build and validation commands, doc rules | [`AGENTS.md`](../../AGENTS.md) (the one rules file) |
| Claude-Code-specific notes only | [`CLAUDE.md`](../../CLAUDE.md), which otherwise points at `AGENTS.md` |
| Human contributor workflow | [`CONTRIBUTING.md`](../../CONTRIBUTING.md), linking `AGENTS.md` for rules |
| Current behavior | Source and tests first; then [`architecture.md`](../architecture.md) (never states direction), [`mmokit-guide.md`](../mmokit-guide.md) for the game-facing API, and package READMEs |
| Vision, non-goals, design principles, program-level status, the open-items register, deliberately-not-doing | [`roadmap.md`](../roadmap.md) |
| A program's target design, plan with unit-level status, and evidence | `docs/programs/<program>/` ([how programs work](../programs/README.md)) |
| Decisions that constrain future work, and their revisit triggers | `docs/adr/` ([index](README.md)) |
| History: completed work, superseded plans and specs | [`docs/archive/`](../archive/README.md) |
| Index of all of the above | [`docs/README.md`](../README.md) |

### Status ownership

- **Unit status** lives only in the owning program's `plan.md`, one `Status` field per unit: `open`, `in progress`, `done <sha>`, or `blocked <reason>`. A unit is `done` only with the commit that satisfies its exit test.
- **Program-level status** (one line per phase) and the **open-items register** live only in `roadmap.md`. Open items keep their original IDs (`CE-*`, `WS-*`, `OSS-*`) across the archive move; new program work uses `MOD-<phase>.<n>` and its successors.
- Nothing else carries status: not ADRs, not `architecture.md`, not READMEs.
- Completed history is not kept in live documents. When an item or program completes, its row leaves the roadmap and the archive keeps the record.

### Programs

A program is a multi-phase effort with an endstate, a plan and evidence, under `docs/programs/<name>/` with `README.md`, `endstate.md`, `plan.md` and `evidence.md`. When a program completes or is abandoned, its directory moves to `docs/archive/programs/<name>/` in one commit, and the roadmap row is removed or moved to "deliberately not doing".

### Agent working notes, including Superpowers output

- New Superpowers (or other agent workflow) specs, plans and brainstorms for program work are written to `docs/programs/<program>/notes/YYYY-MM-DD-<topic>.md`. They are working material, not status and not a design record.
- Work that is not part of a program and fits in one unit gets no committed plan: its tracking is its roadmap register entry and its rationale is the commit message. Work that needs several phases becomes a program first.
- When a note settles, fold it: durable decisions become ADRs, executable steps become plan units, and measured facts go into the program's evidence files: a new dated `evidence-YYYY-MM-DD.md`, never an edit to an existing one. A folded note may be deleted, or kept as history until the program is archived.
- Agents never write new material under `docs/archive/`, and plugin defaults that point at `docs/superpowers/` are overridden to the paths above.
- A rule learned in per-user agent memory that constrains the codebase is not authoritative until it lands in `AGENTS.md`, a test or analyzer, or an ADR.

### Archive policy

- `docs/archive/` holds the pre-2026-10-30 roadmap (`docs/archive/roadmap-2026-08.md`, sections §1–§9), the former `docs/superpowers/` tree (`docs/archive/superpowers/`), retired diagrams, and archived programs.
- Archived documents are immutable historical records. The only permitted edits are fixing links broken by later moves.
- Cite them by full path, with a section where useful (`docs/archive/roadmap-2026-08.md` §6.8). Never cite them as evidence of current behavior; verify against source and cite that instead.

### Lint intent

Rules about documents are enforced by tests where practical. Modernization Phase 0 adds a doclint test (a unit in the [plan](../programs/modernization/plan.md)) that fails on dead relative links and on code identifiers cited in live docs that no longer exist in source, scoped to live docs and excluding `docs/archive/`. Markdown style is governed by `.markdownlint.jsonc`.

## Consequences

- An agent finds rules in one file, current behavior in source plus `architecture.md`, the next unit of work in one plan, and why in one ADR. Contradictions between docs become a lint failure or a single edit, not a reconciliation.
- Status updates are mechanical: finishing a unit edits one `Status` field; finishing a phase also edits one roadmap row.
- Code comments and docs that cited `docs/superpowers/` were rewritten to the archive paths or to current source in the archive move; new citations of archived paths in code are discouraged.
- Cost: linking instead of restating means a reader sometimes follows one more link. Accepted.

## Alternatives considered

- **Keep one roadmap with all status.** Rejected: it is the layout that drifted, and unit tables for a 150-day program would dominate it.
- **Move stale docs to an archive branch.** Proposed in the endstate review; rejected because history must stay greppable and citable at a stable in-repo path.
- **Keep `docs/superpowers/` live as plugin-owned history.** Rejected: plugin output mixed in-flight working notes with the design record, and code cited it as authority.
- **Per-package design docs instead of programs.** Rejected for cross-cutting work; package READMEs remain for current-state orientation.

## Revisit triggers

- The doclint test cannot be made to pass on live docs without exemptions for a whole directory.
- A second concurrent program makes `roadmap.md` §5 unable to summarize program status in one line per phase.

## References

- [`docs/README.md`](../README.md), [`docs/programs/README.md`](../programs/README.md), [`docs/archive/README.md`](../archive/README.md).
- [`docs/archive/roadmap-2026-08.md`](../archive/roadmap-2026-08.md): the layout this replaces.
- [ADR-0001](0001-stay-in-go.md): the decision that created the first program.
