# Simple MMOKIT example

This is the smallest runnable MMOKIT game in the repository. It demonstrates current process composition without persistence or generated client code:

- Anonymous player authentication
- A custom Go system that animates and broadcasts a field of entities
- A small static browser client

It links nothing optional: no database driver, no player accounts and no admin dashboard (those live in `ext/` and a game opts in to each; see `examples/4node-basic/main.go`). `TestSimpleLinksNoPgx` in [`internal/archtest`](../../internal/archtest/) fails if the binary ever links one.

Start with [`main.go`](main.go), then read [`system_field.go`](system_field.go).

## Run

Prerequisites are Go (the version in the root `go.mod`), Just, Bun, and tmux.

```sh
cd examples/simple
just run
```

The recipe builds the Go binary, serves this directory, and runs the server.

Open:

- Browser client: <http://localhost:5174>
- Gateway: <http://localhost:8080>

Press Ctrl-C in the recipe terminal to stop the server and static-file tmux session.

## Composition

The server setup is intentionally short:

```go
process := mmokit.New(mmokit.Config{
    Name:          "simple",
    AnonymousAuth: true,
})

process.AddSystem(mmokit.NewSystem(&FieldSystem{}))
process.Start()
```

`Process.Start` builds the default all-role development process, creates its cell runtime, starts the gateway and admin listeners, and blocks until shutdown. The admin listener serves only `/metrics` here, because the dashboard is not linked.

`AnonymousAuth` skips login: every connection gets a player session. The server refuses it on a listener reachable beyond loopback, so `just run` passes `--dev-anonymous-auth`; pass it yourself with `go run ./examples/simple --dev-anonymous-auth`. It is a local-development flag only.

`FieldSystem` shows the current custom-system pattern: embed the non-generic `mmokit.SystemBase`, declare a typed `mmokit.Query` field, and register a zero-value prototype. MMOKIT constructs a fresh system instance for every cell. Its tune-tagged fields control the sine wave at runtime; for example, `tune set Field amplitude 420` changes its height.

## Useful recipes

| Recipe | Result |
| --- | --- |
| `just build-go` | Build `bin/simple` |
| `just build` | Same as `build-go` |
| `just run` | Build and run the complete example |
| `just clean` | Remove `bin/simple` |
