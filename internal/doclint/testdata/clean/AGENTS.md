# Agents

See [the guide](docs/guide.md#getting-started), [this file](#agents) and [a reference][ref].
Call `mmokit.NewThing[T](x)` and `Thing.Run()`; the field `Thing.Name`, the promoted `Thing.Reset`, the chain `Thing.Inner.Close`, the field-typed `Inner.Close` the local bundle field `Pos.Name` and the anonymous-struct field `Slot.Run` exist.
Allowlisted: `Legacy.Removed`. Variables, config keys, file names and stdlib are not checked: `stage.Whatever`, `mmokit.config.key`, `README.md`, `go.mod`, `http.Server`.
Cited: `thing.go:3`, `pkg/sub/sub.go:1-5,7`, a continuation `:6`, and a bare name `sub.go:2`.
A port with no path before it on the line is not a citation: `:8080`.

```go
x := mmokit.NotChecked // fenced code is not prose
```

[ref]: docs/guide.md
