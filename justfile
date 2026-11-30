# build all hot-swappable wasm system modules into dist/wasmmods/
wasm-build:
    mkdir -p dist/wasmmods
    GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o dist/wasmmods/tint.wasm ./examples/4node-basic/wasmmods/tint/

# Framework-wide build. This used to be `space-sdk build-web admin-build
# build-go` — three-quarters of it belonged to the reference game, and
# space-sdk needed a live PostgreSQL because the game opens its database
# before --dump-schema exits. Each example builds itself now:
#
#   cd examples/simple      && just run
#   cd examples/4node-basic && just run
#   cd examples/space       && just run
build: admin-build

# regenerate protobuf (buf generate)
proto:
    buf generate

# generate typed TS client SDK (e.g. just client-sdk examples/4node-basic)
# Passes POSTGRES_URL through so service-kind-bearing example games (auth, echo,
# anything with RequiresDB) can build their schema without panicking.
client-sdk GAME:
    go run ./{{ GAME }} --dump-schema --control-listen= --admin-listen= "--postgres-url={{ env('POSTGRES_URL', 'postgres://mmo:mmo@localhost:5432/mmo?sslmode=disable') }}" | go run ./cmd/sdkgen \
        --out {{ GAME }}/web/sdk \
        --core pkg/quantize/ts/delta-decoder-core.ts

# ─── protocol schema goldens ──────────────────────────────────────────────────
#
# `--dump-schema` is the single source both SDK generators read, so its JSON is
# the client-visible protocol contract. Nothing pinned it: `just client-sdk`
# piped the dump straight into sdkgen, so a registration that silently appeared
# or vanished only showed up as a diff in generated SDK files nobody reads.
#
# These two recipes are that gate. `schema-golden` rewrites the pins;
# `schema-check` fails on any drift. The dump is deterministic — every registry
# it reads sorts by reflect.Type.String() before emitting.
#
# Both need PostgreSQL for space and 4node-basic (`just db-up`); those two open
# their database before --dump-schema exits. simple and cube3d are DB-free.

schema_pg := env('POSTGRES_URL', 'postgres://mmo:mmo@localhost:5432/mmo?sslmode=disable')

# dump every example's protocol schema into DIR as <short-name>.json
[private]
schema-dump DIR:
    #!/usr/bin/env bash
    set -euo pipefail
    mkdir -p "{{ DIR }}"
    dump() {
        go run "./examples/$1" --dump-schema --control-listen= --admin-listen= \
            "--postgres-url={{ schema_pg }}" > "{{ DIR }}/$2.json"
    }
    dump simple      simple
    dump cube3d      cube3d
    dump 4node-basic 4node
    dump space       space

# rewrite the pinned protocol-schema goldens in testdata/schema/
schema-golden: (schema-dump "testdata/schema")
    @echo "wrote testdata/schema/{simple,cube3d,4node,space}.json"

# fail if any example's --dump-schema output has drifted from its golden
schema-check:
    #!/usr/bin/env bash
    set -euo pipefail
    out="$(mktemp -d)"
    trap 'rm -rf "$out"' EXIT
    just schema-dump "$out"
    rc=0
    for n in simple cube3d 4node space; do
        if ! diff -u "testdata/schema/$n.json" "$out/$n.json"; then
            echo "schema-check: $n drifted from testdata/schema/$n.json" >&2
            rc=1
        fi
    done
    if [ "$rc" -ne 0 ]; then
        echo "schema-check: the client-visible protocol changed. If intended, run 'just schema-golden' and regenerate the SDKs." >&2
        exit 1
    fi
    echo "schema-check: all four schemas match their goldens"

# remove bin/
clean:
    rm -rf bin/

# The dev scrape token for /metrics on the admin listener (:9101). data/ is
# gitignored. The example `dev` and `run` recipes pass it with
# --metrics-token-file and prometheus.yml reads it as credentials_file; a
# server started without it answers 401 to the scrape. Never reuse this file
# outside local development.
#
# create the dev /metrics scrape token at data/metrics-token (mode 0600) if absent
metrics-token:
    #!/usr/bin/env bash
    set -euo pipefail
    f="{{ justfile_directory() }}/data/metrics-token"
    [ -s "$f" ] && exit 0
    mkdir -p "$(dirname "$f")"
    (umask 077 && head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$f")
    echo "metrics-token: wrote $f"

# start prometheus
prometheus: metrics-token
    #!/usr/bin/env bash
    set -euo pipefail
    which prometheus >/dev/null 2>&1 || { echo "Install: sudo apt install prometheus  OR  brew install prometheus"; exit 1; }
    prometheus --config.file={{ justfile_directory() }}/prometheus.yml \
        --storage.tsdb.path={{ justfile_directory() }}/data/prometheus \
        --web.listen-address=:9090 &
    echo "Prometheus UI: http://localhost:9090"

# stop prometheus
prometheus-stop:
    pkill -f 'prometheus.*config.file' 2>/dev/null && echo "Prometheus stopped" || echo "Prometheus not running"

# reload prometheus config
prometheus-reload:
    pkill -HUP -f 'prometheus.*config.file' 2>/dev/null && echo "Prometheus config reloaded" || echo "Prometheus not running"

# restart prometheus
prometheus-restart: prometheus-stop
    sleep 1
    just prometheus

# start postgres via docker compose
db-up:
    docker compose up -d postgres

# stop postgres
db-down:
    docker compose down

# drop into psql shell
db-psql:
    docker compose exec postgres psql -U mmo -d mmo

# wipe the postgres volume and restart
db-reset:
    docker compose down -v
    docker compose up -d postgres

# run Postgres integration tests (requires `just db-up` first)
# -p 1 serializes test packages: every pgtest suite shares one Postgres
# database and TRUNCATEs the same tables in setup, so parallel package
# execution would race.
# Engine and service persistence only. A game's own persistence tests live in
# its example (`cd examples/space && just test-pg`), against that example's own
# database — this recipe TRUNCATEs shared tables in the bare `mmo` database.
test-pg:
    POSTGRES_URL=postgres://mmo:mmo@localhost:5432/mmo?sslmode=disable \
        go test -p 1 -count=1 -tags=pgtest \
            ./pkg/persist/... ./pkg/services/...

# build the admin SPA into pkg/admin/static/dist (consumed by //go:embed)
admin-build:
    cd web-admin && bun install --frozen-lockfile && bun run build

# vite dev server with proxy to a running coordinator's --admin-listen=:9101
admin-dev:
    cd web-admin && bun install && bun run dev

# vitest unit tests for lib/*
admin-test:
    cd web-admin && bun run test

# svelte-check (typecheck + vite-plugin-svelte warnings as errors)
admin-typecheck:
    cd web-admin && bun install --frozen-lockfile && bun run typecheck

# Enforces the no-ark-in-game architectural invariant for every example that
# has a game layer — fails if a non-exempted file imports
# github.com/mlange-42/ark/ecs directly. The script exits 2 if the directory
# it is given does not exist, so a renamed game layer fails loudly here rather
# than passing while checking nothing.
lint-no-ark:
    ./scripts/no_ark_in_game.sh examples/space/internal/game

# What CI's `go` job checks, in its order, minus the example builds. gofmt
# comes from `go env GOROOT`, as in CI, because its output depends on the
# toolchain and go.mod pins one. Packages test in parallel; known timing flakes
# skip unless MMOKIT_RUN_QUARANTINED=1 (nightly.yml runs them).
#
# local merge gate: go vet, tree-wide gofmt, the ark gate, then the full test suite
check:
    #!/usr/bin/env bash
    set -euo pipefail
    go vet ./...
    mapfile -t files < <(git ls-files '*.go')
    unformatted="$("$(go env GOROOT)/bin/gofmt" -l "${files[@]}")"
    if [ -n "$unformatted" ]; then
        echo "check: gofmt found unformatted files (fix with: gofmt -w \$(git ls-files '*.go')):" >&2
        echo "$unformatted" >&2
        exit 1
    fi
    just lint-no-ark
    go test ./... -count=1 -timeout 900s

# mutate-fuzz all 8 targets: every decoder family docs/archive/roadmap-2026-08.md
# §6.7 names (CE-002 criterion 6), the UDP packet decoders and the udpcrypto
# receive path. A smoke run, not a campaign; nightly.yml's blocking fuzz job
# runs this recipe with a 5-minute budget per target.
#
# Seeds alone run under a plain `go test`; this recipe is the only thing that
# MUTATES them. Go writes every crasher it finds into that target's
# testdata/fuzz/<Target>/ directory and stops; just then stops the recipe, so
# the targets after it lose their budget. A crasher committed without its fix
# reddens `go test ./...` for everyone (§6.8.4): keep it out of a commit until
# the fix lands, then turn it into a seed as the `fuzz-corpus` comment says.
# internal/archtest's TestEveryFuzzTargetHasASeedCorpus fails for a target
# missing from this list.
#
# Args are POSITIONAL.
#
#   just fuzz      # 20s per target
#   just fuzz 5m   # a longer local pass
fuzz seconds="20s":
    go test ./pkg/net/udpproto -run '^$' -fuzz FuzzUDPProtoDecode -fuzztime {{seconds}}
    go test ./pkg/net/udpcrypto -run '^$' -fuzz FuzzSessionOpen -fuzztime {{seconds}}
    go test ./pkg/net/udpcrypto -run '^$' -fuzz FuzzReplayWindow -fuzztime {{seconds}}
    go test ./pkg/universe -run '^$' -fuzz FuzzUnmarshalTransferFrame -fuzztime {{seconds}}
    go test ./pkg/universe -run '^$' -fuzz FuzzDecodeTypedOpFrame -fuzztime {{seconds}}
    go test ./pkg/universe -run '^$' -fuzz FuzzDispatchInboundEventFrame -fuzztime {{seconds}}
    go test ./pkg/universe -run '^$' -fuzz FuzzDecodeMeshFrame -fuzztime {{seconds}}
    go test ./pkg/universe -run '^$' -fuzz FuzzReflectUnmarshal -fuzztime {{seconds}}

# regenerate the committed testdata/fuzz seed corpora from the builders in
# pkg/universe/fuzz_test.go, pkg/net/udpproto/fuzz_test.go and
# pkg/net/udpcrypto/fuzz_test.go. Each package's TestFuzzSeedCorpus asserts the
# committed files still match byte-for-byte, so run this after changing a seed.
#
# Committing a crasher as a seed. A crasher is an input file Go named by its
# hash; the nightly fuzz job uploads each one as the `fuzz-crashers` artifact
# at its repository path.
#
#   1. Unzip the artifact at the repository root; it restores
#      <pkg>/testdata/fuzz/<Target>/<hash>. Reproduce with
#      `go test ./<pkg> -run '<Target>/<hash>'`.
#   2. Fix the decoder.
#   3. Add the input to <Target>'s seed builder in <pkg>/fuzz_test.go as a
#      named seed (`crash-<what it exercises>`). Each line after the version
#      line holds one argument, and its `[]byte("...")` or `uint64(N)` text is
#      already Go source.
#   4. Delete the <hash> file (never commit a hand-placed corpus file: no
#      builder asserts it), run `just fuzz-corpus`, and commit the fix, the
#      builder change and the regenerated crash-<...> seed together.
fuzz-corpus:
    go test ./pkg/universe ./pkg/net/udpproto ./pkg/net/udpcrypto -run TestFuzzSeedCorpus -count=1 -update-fuzz-corpus

# run the C# SDK core unit + golden tests
csharp-test:
    cd csharp && dotnet test

# regenerate the C# golden manifest from Go (authoritative wire bytes)
csharp-golden:
    go run ./cmd/csharp-golden

# run the shared TS core unit/golden tests (bun)
ts-core-test:
    bun test pkg/quantize/ts/

# every example's web-client TS suite (bun). These are the client-prediction,
# reconciliation and interpolation tests, which ts-core-test does not cover.
web-test:
    bun test examples/space/web/src/__tests__/ examples/4node-basic/web/src/__tests__/ examples/cube3d/web/src/__tests__/

# every TypeScript suite in the repo
client-test: ts-core-test web-test

# compile-gate the generated C# SDK (emits a sample SDK + dotnet build)
csharp-compile-test:
    go test -tags=csharptest ./cmd/sdkgen/ -run TestCsharpSdk_Compiles -v

# Target Unity Assets tree for the generated C# SDK. Deliberately has no
# default: the two recipes below fail with an explanation when it is unset.
unity_sdk_dir := env('UNITY_SDK_DIR', '')

# generate + deploy the C# client SDK for 4node-basic into the Unity Assets
# tree. UNITY_SDK_DIR is REQUIRED and has no default — it used to default to one
# developer's absolute /mnt/c path, which silently wrote the SDK somewhere
# meaningless (or nowhere) for everyone else.
# Control/admin listeners are disabled so the schema dump works even while a
# dev server is running. Requires Postgres (just db-up).
csharp-sdk:
    @test -n "{{ unity_sdk_dir }}" || { echo "error: UNITY_SDK_DIR is required. Set it to your Unity SDK target, e.g. UNITY_SDK_DIR=/path/to/UnityProject/Assets/Mmokit/Sdk just csharp-sdk" >&2; exit 1; }
    go run ./examples/4node-basic --dump-schema --control-listen= --admin-listen= \
        "--postgres-url={{ env('POSTGRES_URL', 'postgres://mmo:mmo@localhost:5432/mmo_4node?sslmode=disable') }}" \
      | go run ./cmd/sdkgen --lang=csharp \
          --csharp-core csharp/Mmokit.Sdk.Core \
          --out "{{ unity_sdk_dir }}"

# compile-gate the C# smoke-bot against a freshly generated 4node-basic SDK.
#
# Neither of the other two C# gates covers it: `csharp-test` builds the
# hand-written core only, and `csharp-compile-test` compiles a generated SDK but
# no consumer of one. The bot sat uncompilable for three commits after the unit-4
# Connect signature change because nothing built it — this recipe is that gap
# closed. Generates into a temp dir, so unlike `csharp-sdk` it needs no
# UNITY_SDK_DIR. Requires Postgres for the schema dump (just db-up).
csharp-smoke-build:
    #!/usr/bin/env bash
    set -euo pipefail
    out="$(mktemp -d)"
    trap 'rm -rf "$out"' EXIT
    go run ./examples/4node-basic --dump-schema --control-listen= --admin-listen= \
        "--postgres-url={{ env('POSTGRES_URL', 'postgres://mmo:mmo@localhost:5432/mmo_4node?sslmode=disable') }}" \
      | go run ./cmd/sdkgen --lang=csharp --csharp-core csharp/Mmokit.Sdk.Core --out "$out"
    dotnet build csharp/Mmokit.Sdk.SmokeBot -p:UnitySdkDir="$out" -nologo -v quiet

# compile-gate the terminal client against a freshly generated 4node-basic SDK.
#
# Same shape and the same reason as csharp-smoke-build: nothing else compiles a
# CONSUMER of the generated SDK against the current schema, and a consumer is
# what catches a generated API changing shape. Generates into a temp dir, so it
# needs no UNITY_SDK_DIR. Requires Postgres for the schema dump (just db-up).
csharp-cli-build:
    #!/usr/bin/env bash
    set -euo pipefail
    out="$(mktemp -d)"
    trap 'rm -rf "$out"' EXIT
    go run ./examples/4node-basic --dump-schema --control-listen= --admin-listen= \
        "--postgres-url={{ env('POSTGRES_URL', 'postgres://mmo:mmo@localhost:5432/mmo_4node?sslmode=disable') }}" \
      | go run ./cmd/sdkgen --lang=csharp --csharp-core csharp/Mmokit.Sdk.Core --out "$out"
    dotnet build csharp/Mmokit.Sdk.CliGame -p:UnitySdkDir="$out" -nologo -v quiet

# play examples/4node-basic in the terminal, over UDP, against a RUNNING server.
#
# Start one first, in another pane:
#   cd examples/4node-basic && just dev        (or: just distributed)
# Both pass --udp-listen=:9000 and --dev-insecure-cookie; a hand-launched
# binary does neither, and the server's UDP default is OFF.
#
# Generates its own SDK into a temp dir, so unlike csharp-smoke it needs no
# UNITY_SDK_DIR. Requires Postgres for that dump (just db-up).
#
# Args: just csharp-cli [host] [username] [password] [baseUrl]
# WSL2→Windows: pass the WSL IP (`hostname -I`) rather than 127.0.0.1.
csharp-cli *ARGS:
    #!/usr/bin/env bash
    set -euo pipefail
    out="$(mktemp -d)"
    trap 'rm -rf "$out"' EXIT
    go run ./examples/4node-basic --dump-schema --control-listen= --admin-listen= \
        "--postgres-url={{ env('POSTGRES_URL', 'postgres://mmo:mmo@localhost:5432/mmo_4node?sslmode=disable') }}" \
      | go run ./cmd/sdkgen --lang=csharp --csharp-core csharp/Mmokit.Sdk.Core --out "$out"
    dotnet run --project csharp/Mmokit.Sdk.CliGame -p:UnitySdkDir="$out" -- {{ARGS}}

# headless C# smoke-bot: live round-trip (HTTPS auth → UDP key → authenticated
# handshake → OnWorldDelta) against a RUNNING 4node server. Compiles the
# generated SDK from UNITY_SDK_DIR.
# Args: just csharp-smoke [host] [username] [password] [seconds] [baseUrl]
# (defaults: 127.0.0.1 smoke-<random> 4node-demo-password 12 http://<host>:8080).
# For WSL2→Windows use the WSL IP.
# The SERVER default for UDP is off, but the dev recipes enable it: `just dev` /
# `just distributed` in examples/4node-basic both pass --udp-listen=:9000 AND
# --dev-insecure-cookie, the latter being what lets /auth/udp-key issue a key
# over plain HTTP. Launching the binary by hand does neither.
# In distributed mode only the GATEWAY binds UDP and runs auth.
# UNITY_SDK_DIR is REQUIRED and has no default (see csharp-sdk).
csharp-smoke *ARGS:
    @test -n "{{ unity_sdk_dir }}" || { echo "error: UNITY_SDK_DIR is required. Set it to the Unity SDK tree that 'just csharp-sdk' wrote, e.g. UNITY_SDK_DIR=/path/to/UnityProject/Assets/Mmokit/Sdk just csharp-smoke" >&2; exit 1; }
    dotnet run --project csharp/Mmokit.Sdk.SmokeBot \
        -p:UnitySdkDir="{{ unity_sdk_dir }}" \
        -- {{ARGS}}
