# ADR-NNNN: Title as a decision, not a topic

- **Status:** Proposed
- **Date:** YYYY-MM-DD
- **Deciders:** who made the call
- **Supersedes:** ADR-NNNN, or none

## Context

The forces at play: the goal, the constraint or failure that forced a decision, and the facts it rests on. Cite current source as `path:line` (verify with `rg` before citing) and measured evidence by document section, for example `docs/programs/<program>/evidence.md` §N. State what this replaces, if anything.

## Decision

One paragraph, in the active voice: "We will ...". Then the rules that follow from it, as a short list. Be decisive; a decision with unresolved options is still Proposed.

## Consequences

What becomes easier, what becomes harder, and what it costs. Include the negative consequences and the rules or mechanisms that compensate for them. Name the documents, gates or code that now carry the decision.

## Alternatives considered

Each serious alternative, with the specific reason it lost. One short paragraph or a few bullets each.

## Revisit triggers

Measurable conditions that would reopen this decision: a metric and a threshold, or an observable event. "If it stops working" is not a trigger. Write "none" only for decisions that are definitional.

## References

- Evidence, plans, ADRs, and external sources this decision rests on.
- Archived material, cited as `docs/archive/...` and never as current behavior.
