# Contributing

This file is the human workflow: how the project is governed, how to set up, and what a reviewable pull request looks like. The rules themselves (boundaries, invariants, generated files, build and validation commands) live in [`AGENTS.md`](AGENTS.md), which applies to human contributors and coding agents equally. This file deliberately does not restate them; if it ever appears to contradict `AGENTS.md`, `AGENTS.md` wins and this file is the bug.

## How this project is governed

**One maintainer decides.** This is a benevolent-dictator project: Josh Stout has final say on scope, design, and what gets merged. There is no committee, no vote, and no RFC process. That is a deliberate choice for a framework whose load-bearing design (authority epochs, phase-ordered execution, the wire contract) degrades badly under design-by-consensus. Decisions that constrain future work are recorded as ADRs in [`docs/adr/`](docs/adr/README.md).

**Write access is by invitation.** `main` is protected: pull requests require the required CI checks green plus a maintainer approval, history stays linear, and force-pushes and deletions are refused. Collaborators are added when they have already contributed something substantial and shown they understand the invariants in [`AGENTS.md`](AGENTS.md). You do not apply; you get asked.

Admins are exempt from those rules, which in practice means the maintainer sometimes pushes small changes straight to `main`. This is stated rather than hidden because you will see it in the history. The alternative is a sole maintainer opening pull requests only they can approve, which is ceremony rather than review. Every rule above applies in full to everyone else, and CI runs on direct pushes too.

**Everyone else contributes by fork and pull request.** That path is fully open and outside pull requests are genuinely welcome; the access model is about who can merge, not who can propose.

### What this means in practice

- **Open an issue before writing anything substantial.** Work is sequenced: the active program's plan lives under [`docs/programs/`](docs/programs/README.md) and everything else is in the open-items register of [`docs/roadmap.md`](docs/roadmap.md). A pull request that arrives unannounced and rewrites a subsystem will usually be declined regardless of quality, because unsequenced work costs more to integrate than it saves. Small, obvious fixes need no issue.
- **Expect slow responses.** One person, spare time. A week of silence is normal and is not a signal about your work.
- **Expect "no" sometimes, without a long justification.** The most common reason is scope: the project has explicit non-goals in [`docs/roadmap.md`](docs/roadmap.md) §3, and they are not re-litigated.
- **Decisions get recorded, not defended.** If you want to know why something is the way it is, look for an ADR first, then the roadmap's "deliberately not doing" section.

### Pre-1.0 means the maintainer will break things

There is no API or wire compatibility promise. "This would be a breaking change" is not by itself an objection here; see the Status section of [`README.md`](README.md).

## Licensing of contributions

By submitting a pull request you agree that your contribution is licensed under the [MIT License](LICENSE), the same terms as the rest of the project, and that you have the right to license it that way. There is no CLA and no copyright assignment; you keep your copyright. If your employer owns your work, get their sign-off before submitting.

## Setting up

You need Go (the version pinned in [`go.mod`](go.mod)), [Just](https://github.com/casey/just), [Bun](https://bun.sh/), Docker (for PostgreSQL), and `tmux` for the multi-process recipes. The C# SDK needs .NET; protobuf regeneration needs [Buf](https://buf.build/) and network access.

```bash
git clone https://github.com/<you>/mmokit && cd mmokit
git remote add upstream https://github.com/mmokit/mmokit
just db-up            # PostgreSQL, needed by the 4node-basic and space examples
go vet ./...          # DB-free compile check of the whole module
```

Each example builds and runs from its own directory (`cd examples/<name> && just run`). [`AGENTS.md`](AGENTS.md) §10 explains which recipes need PostgreSQL and which are long-running.

## Submitting a change

```bash
git checkout -b fix/short-description     # never work on your fork's main
# make the change, then run the checks proportionate to it
gofmt -l $(git ls-files '*.go')            # must print nothing
git push -u origin fix/short-description  # open a PR against mmokit/mmokit main
```

Which checks to run for a given change is the validation table in [`AGENTS.md`](AGENTS.md) §11. The pull-request template asks you to tick what you ran.

What a reviewable pull request looks like here:

- **One concern per pull request.** A formatting sweep bundled with a behavior change gets asked to split, because the two need different scrutiny.
- **The commit body explains why.** The diff already shows what. Subjects use Conventional Commits (`fix(universe): ...`, `docs: ...`). If a measurement motivated the change, put the number in the body; a commit message is the only place it survives.
- **A behavior change ships with the smallest test that fails before it.** Not full coverage; one test that would have caught the bug.
- **Green CI.** Fix a red before asking for review. What each job runs is summarized in [`AGENTS.md`](AGENTS.md) §10 and defined in [`.github/workflows/ci.yml`](.github/workflows/ci.yml).
- **Say what you did not run.** PostgreSQL, .NET, Docker and Bun are not available to everyone. An honest "did not run `just test-pg`" is fine; a claim that the full suite passed when it did not is not.

Things that get declined quickly, so you do not waste the effort: dependency additions without a stated reason `pkg/` cannot do it itself; re-exports, aliases or compatibility shims; repository-wide reformatting or regeneration as incidental cleanup; anything landing in `pkg/` that only one example needs; and work that contradicts an accepted ADR without proposing a new one.

## Running the test suite

Two things about the full Go suite that surprise newcomers:

- **Packages test in parallel.** CI runs `go test ./... -count=1 -timeout 900s`; `just check` runs the same suite locally after `go vet`, the tree-wide gofmt check and the ark gate. A known timing flake is quarantined: it skips unless `MMOKIT_RUN_QUARANTINED=1`, names the plan unit that owns its cause, and runs in an advisory nightly job. Only a flake whose cause is tracked may be quarantined, never a real failure. `pkg/universe` can still report `executor: serialize timeout` under heavy CPU contention: a `RunOnLoop` deadline starved by many 20 Hz cell loops, not a logic race. MOD-2.2 moved the executor and split/merge race tests onto the tick driver; the fixture split and merge tests that still run real-time loops can hit it. If you see it, it is that, not your change. CI also fails the `go` job when the suite runs past its wall-time budget: drive the slow test rather than raising the budget.
- **Green is not complete.** The PostgreSQL packages sit behind a `//go:build pgtest` tag and report `[no test files]` under plain `go test`; only `just db-up && just test-pg` runs them (CI does, in its `schema` job). Several packages bind localhost TCP and UDP listeners and fail in sandboxes that forbid them, for reasons unrelated to your change.

## Security

Do not report vulnerabilities through issues or pull requests. See [`SECURITY.md`](SECURITY.md), which also lists the known, tracked, unfixed limitations; check it before reporting.
