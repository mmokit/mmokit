# Modernization working notes

Dated working material for the [modernization program](../README.md): Superpowers and other plugin-generated specs, plans and brainstorms, spikes, and investigation logs. [ADR-0002](../../../adr/0002-documentation-model.md) owns the rules; this file restates only what a note author needs.

- Name each note `YYYY-MM-DD-<topic>.md`, dated the day it is started, for example `2026-11-02-repl-model-test.md`. Plugins that default to `docs/superpowers/` are pointed here instead; nothing new is ever written under `docs/archive/`.
- Notes are never status and never authority. Unit status lives only in [`plan.md`](../plan.md); a note saying a unit is finished does not make it so.
- Cite source as `path:line` checked with `rg`, as everywhere else. A note may be wrong or stale; nothing outside `notes/` may cite a note as proof.
- When a note settles, fold it: a durable decision becomes an ADR in [`docs/adr/`](../../../adr/README.md), executable steps become units in [`plan.md`](../plan.md), design detail becomes an edit to [`endstate.md`](../endstate.md), and measured facts go into a new dated `evidence-YYYY-MM-DD.md` next to [`evidence.md`](../evidence.md), which is never edited. A folded note may then be deleted, or kept until the program is archived.
- Markdown follows `.markdownlint.jsonc`. No emojis.
