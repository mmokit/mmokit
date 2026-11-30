# CLAUDE.md

**Read [`AGENTS.md`](AGENTS.md) first and follow it.** It is the only rules file in this repository: authority order, architecture snapshot, working rules, invariants, build and validation commands, and the documentation map. This file adds Claude Code specifics only and never restates a rule from `AGENTS.md`.

## Where to start

- Active work is the modernization program. Begin at [`docs/programs/modernization/README.md`](docs/programs/modernization/README.md); unit status lives only in its `plan.md`.
- Verify every identifier with `rg` before writing code; [`docs/archive/`](docs/archive/README.md) is history, not current behavior.

## Claude Code specifics

- **Personal memory is not a rule source.** When you learn something durable about this repository (an invariant, a trap, an owner preference), propose adding it to `AGENTS.md`, a test, or an ADR rather than relying on `~/.claude` memory, so every agent sees it.
- **Superpowers and other plugin output.** Specs, plans and brainstorm notes go under the owning program, in `docs/programs/<program>/notes/YYYY-MM-DD-<topic>.md`, never in `docs/superpowers/` or `docs/archive/` ([ADR-0002](docs/adr/0002-documentation-model.md)). The repository's `.superpowers/` directory is gitignored scratch.
- **Subagents.** Use the most capable model available for implementer subagents that write Go; cheaper models miss the repository's idioms. Give each subagent the plan unit ID and the `AGENTS.md` sections it touches.
- **Worktrees.** `EnterWorktree` creates a git worktree: the `AGENTS.md` §4 worktree rule applies.
- **Smoke tests.** Give manual smoke-test steps in the chat reply; never commit them as `*_SMOKE.md` or other files.
- **Background shells.** A `run_in_background` shell is a background process under `AGENTS.md` §4; kill it before finishing.
- **Commits.** Commit or push only when asked; [`plan.md`](docs/programs/modernization/plan.md) §0.2 step 6 governs program commits.
