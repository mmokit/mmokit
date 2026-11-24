package universe

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/net"
)

// TestAnonymousAuthRefusedOffLoopback is MOD-0.16's exit test for fix 19
// (WS-002/4 (c)): Config.AnonymousAuth gives every WebSocket upgrade a fresh
// player session with no login, and nothing stopped a production process
// from serving it on a public address. Build now refuses AnonymousAuth when
// the gateway's client listener would bind a non-loopback address, unless the
// operator passes --dev-anonymous-auth. A process that serves no clients
// (no listener, or --dump-schema, which exits before serving) is not refused.
func TestAnonymousAuthRefusedOffLoopback(t *testing.T) {
	base := func() Config {
		return Config{
			Headless: true, Mode: "all", CellsX: 1, CellsY: 1,
			ControlListen: "127.0.0.1:0",
			AnonymousAuth: true,
			Logger:        logger.New(),
			ConnManager:   net.NewConnManager(),
		}
	}

	t.Run("default bind refused", func(t *testing.T) {
		// HTTPPort 0 is the default :8080, every interface.
		msg := buildRecovering(t, base())
		if msg == "" {
			t.Fatal("Build accepted AnonymousAuth with the client listener on :8080 (every interface)")
		}
		for _, want := range []string{"AnonymousAuth", "--dev-anonymous-auth", ":8080"} {
			if !strings.Contains(msg, want) {
				t.Errorf("refusal %q does not name %q", msg, want)
			}
		}
	})

	t.Run("--dev-anonymous-auth allows it", func(t *testing.T) {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		orig := flag.CommandLine
		flag.CommandLine = fs
		defer func() { flag.CommandLine = orig }()
		cfg := base()
		cfg.BindFlags()
		if err := fs.Parse([]string{"--dev-anonymous-auth"}); err != nil {
			t.Fatalf("parse --dev-anonymous-auth: %v", err)
		}
		if msg := buildRecovering(t, cfg); msg != "" {
			t.Fatalf("Build refused AnonymousAuth under --dev-anonymous-auth: %s", msg)
		}
	})

	t.Run("no client listener", func(t *testing.T) {
		cfg := base()
		cfg.HTTPPort = -1
		if msg := buildRecovering(t, cfg); msg != "" {
			t.Fatalf("Build refused AnonymousAuth with no client listener: %s", msg)
		}
	})

	t.Run("--dump-schema", func(t *testing.T) {
		cfg := base()
		cfg.DumpSchema = true
		if msg := buildRecovering(t, cfg); msg != "" {
			t.Fatalf("Build refused AnonymousAuth under --dump-schema, which never serves: %s", msg)
		}
	})

	// The client listener binds every interface today, so the loopback
	// half of the rule is reached only through the address predicate.
	t.Run("loopback bind", func(t *testing.T) {
		for addr, loopback := range map[string]bool{
			"127.0.0.1:8080": true, "[::1]:8080": true, "localhost:8080": true,
			":8080": false, "0.0.0.0:8080": false, "[::]:8080": false, "192.0.2.7:8080": false,
		} {
			if err := anonymousAuthBindError(addr); (err == nil) != loopback {
				t.Errorf("anonymousAuthBindError(%q) = %v, want allowed=%v", addr, err, loopback)
			}
		}
	})

	t.Run("not set", func(t *testing.T) {
		cfg := base()
		cfg.AnonymousAuth = false
		if msg := buildRecovering(t, cfg); msg != "" {
			t.Fatalf("Build refused a process without AnonymousAuth: %s", msg)
		}
	})
}

// buildRecovering builds a Process from cfg and returns the panic Build
// raised, or "" when it built (the process is then shut down at cleanup).
func buildRecovering(t *testing.T, cfg Config) (panicMsg string) {
	t.Helper()
	p := New(cfg)
	defer func() {
		if r := recover(); r != nil {
			panicMsg = fmt.Sprint(r)
		}
	}()
	p.Build()
	t.Cleanup(p.Shutdown)
	return ""
}
