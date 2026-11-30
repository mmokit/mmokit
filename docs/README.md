# Documentation

Index of the repository's documentation. Every fact has exactly one owning document and the others link to it; [ADR-0002](adr/0002-documentation-model.md) records that model. For behavior and API details, current source, tests and `justfile` recipes stay authoritative over any document here.

## Rules and workflow

| Document | Owns |
| --- | --- |
| [`AGENTS.md`](../AGENTS.md) | The one rules file for coding agents and humans: authority order, architecture snapshot, working rules, invariants, build and validation commands |
| [`CLAUDE.md`](../CLAUDE.md) | Claude Code specifics only; points to `AGENTS.md` |
| [`CONTRIBUTING.md`](../CONTRIBUTING.md) | Human contributor workflow and governance |
| [`SECURITY.md`](../SECURITY.md) | Vulnerability reporting and known security limitations |

## Current state

- [Architecture](architecture.md): process roles, cell runtime, spatial profiles, networking, replication and persistence as they exist today. It never states direction.
- [mmokit guide](mmokit-guide.md): the game-facing API and composition model.
- [Editable architecture diagram](../architecture.excalidraw): runtime roles, per-cell execution and SDK generation.
- Examples: [simple](../examples/simple/README.md) (smallest runnable game), [cube3d](../examples/cube3d/README.md) (3D reference process), [4node-basic](../examples/4node-basic/README.md) (distributed roles, services, runtime tunables, generated SDK), [space](../examples/space/README.md) (the reference game and regression bed).
- Package references: [engine](../pkg/engine/README.md), [networking](../pkg/net/README.md), [spatial index](../pkg/spatial/README.md), [logging](../pkg/logger/README.md), [space game internals](../examples/space/internal/game/README.md), [space components](../examples/space/internal/component/README.md).

## Direction

- [Roadmap](roadmap.md): what mmokit is, vision, non-goals, design principles, the active program's phase summary, the open-items register for everything outside the program, and what is deliberately not being done.
- [Programs](programs/README.md): multi-phase efforts, each with an endstate, an executable plan and its evidence.
  - [Modernization](programs/modernization/README.md): the active program. Its [plan](programs/modernization/plan.md) holds unit-level status; [endstate](programs/modernization/endstate.md) is the target design; [evidence](programs/modernization/evidence.md) holds the measurements that justify it.
- [Architecture decision records](adr/README.md): decisions in force and what would reopen them, for example [ADR-0001](adr/0001-stay-in-go.md) (stay in Go).

## History

- [Archive](archive/README.md): the pre-2026-10-30 roadmap, the Superpowers specs, plans and audits, and retired diagrams. Immutable, and not proof of current behavior.
