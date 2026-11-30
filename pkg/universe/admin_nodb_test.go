package universe

import (
	"context"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mmokit/mmokit/pkg/persist"
)

// capturingHook records every log line so a test can assert on what an
// operator would actually see, not merely on resulting state.
type capturingHook struct {
	mu    sync.Mutex
	lines []string
}

func (h *capturingHook) Emit(cat, msg string, _ time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, cat+" "+msg)
}

func (h *capturingHook) contains(sub string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// TestBuild_AdminWithoutDatabaseDegrades pins the behaviour that makes the
// smallest documented MMOKIT program runnable.
//
// Admin is default-ON: BindFlags binds --admin-enabled to true and
// --admin-listen to ":9101". So a program that never mentions admin still
// enters the admin branch of Build, and before this it panicked there with
// "Admin.Enabled requires a database". That is the exact program at the top of
// docs/mmokit-guide.md, and the only reason nobody hit it is that every recipe
// in this repository passes --postgres-url.
//
// Degrading rather than panicking is the whole fix; the assertion that Build
// still completes is the other half, because an early return here would skip
// debug-command registration, service-kind selection and the coordinator
// service registry that follow in the same function.
func TestBuild_AdminWithoutDatabaseDegrades(t *testing.T) {
	p := New(Config{
		Mode:        "all",
		AdminListen: ":0",
		Headless:    true,
	})
	p.cfg.Admin.Enabled = true
	p.cfg.Admin.ServerFactory = stubAdminFactory
	p.cfg.DBStore = nil

	hook := &capturingHook{}
	p.Log.AddHook(hook)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Build panicked with no database configured: %v", r)
		}
	}()
	p.Build()

	if p.cfg.Admin.Enabled {
		t.Error("Admin.Enabled is still true with no DBStore — the dashboard would mount and fail")
	}
	// Non-vacuous: without this, the test passes even if the branch never runs,
	// because Admin.Enabled defaults to false under `go test` (BindFlags is
	// skipped when flags are already parsed, so the flag's true default never
	// lands). Assert the operator is actually told why the dashboard is gone.
	if !hook.contains("dashboard disabled") {
		t.Errorf("no explanation logged; an operator loses the dashboard silently. lines=%v", hook.lines)
	}
	// Build must have run to completion, not returned early at the admin
	// branch: the coordinator service registry is created after it.
	if p.coordServices == nil {
		t.Error("coordServices is nil — Build returned early instead of falling through")
	}
}

// TestBuild_AdminExplicitlyRequestedWithoutDatabaseStillFails keeps the error
// for an operator who asked for something the process cannot provide. Silently
// dropping a dashboard someone typed a flag for would be worse than a panic.
func TestBuild_AdminExplicitlyRequestedWithoutDatabaseStillFails(t *testing.T) {
	p := New(Config{
		Mode:        "all",
		AdminListen: ":0",
		Headless:    true,
	})
	p.cfg.Admin.Enabled = true
	p.cfg.Admin.EnabledExplicit = true
	p.cfg.Admin.ServerFactory = stubAdminFactory
	p.cfg.DBStore = nil

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected a panic when --admin-enabled was explicit and no database is configured")
		}
		if msg := stringify(r); !strings.Contains(msg, "--admin-enabled requires a database") {
			t.Fatalf("panic message does not explain the problem: %v", r)
		}
	}()
	p.Build()
}

// stubAdminFactory stands in for ext/admin's factory, which this package
// cannot import: the branches above are about the database, so the dashboard
// must count as linked. Build only checks it is non-nil.
func stubAdminFactory(*Process) AdminServer { return nil }

// TestBuild_AdminNotLinkedDegrades: a binary that does not link ext/admin (no
// ServerFactory, the smallest program) degrades exactly like one without a
// database: Build completes, the dashboard is off, and the log says why.
func TestBuild_AdminNotLinkedDegrades(t *testing.T) {
	p := New(Config{
		Mode:        "all",
		AdminListen: ":0",
		Headless:    true,
	})
	p.cfg.Admin.Enabled = true

	hook := &capturingHook{}
	p.Log.AddHook(hook)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Build panicked with no admin module linked: %v", r)
		}
	}()
	p.Build()

	if p.cfg.Admin.Enabled {
		t.Error("Admin.Enabled is still true with no ServerFactory")
	}
	if !hook.contains("dashboard not linked") {
		t.Errorf("no explanation logged; an operator loses the dashboard silently. lines=%v", hook.lines)
	}
	if p.coordServices == nil {
		t.Error("coordServices is nil — Build returned early instead of falling through")
	}
}

// TestBuild_AdminExplicitlyRequestedNotLinkedFails: an operator who typed
// --admin-enabled against a binary without the dashboard gets an error naming
// the missing module, not a silently absent UI.
func TestBuild_AdminExplicitlyRequestedNotLinkedFails(t *testing.T) {
	p := New(Config{
		Mode:        "all",
		AdminListen: ":0",
		Headless:    true,
	})
	p.cfg.Admin.Enabled = true
	p.cfg.Admin.EnabledExplicit = true

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected a panic when --admin-enabled was explicit and ext/admin is not linked")
		}
		if msg := stringify(r); !strings.Contains(msg, "does not link") {
			t.Fatalf("panic message does not explain the problem: %v", r)
		}
	}()
	p.Build()
}

// TestBuild_PostgresURLWithoutOpenerRunsWithoutStore: a binary that links no
// store opener (no ext/postgres) and is still handed --postgres-url, as the
// schema-dump recipes do for every example, builds without a Store and logs
// that it ignored the URL.
func TestBuild_PostgresURLWithoutOpenerRunsWithoutStore(t *testing.T) {
	p := New(Config{
		Mode:        "all",
		Headless:    true,
		PostgresURL: "postgres://unused.invalid/db",
	})

	hook := &capturingHook{}
	p.Log.AddHook(hook)
	p.Build()

	if p.cfg.DBStore != nil {
		t.Errorf("DBStore = %v, want nil with no OpenStore", p.cfg.DBStore)
	}
	if !hook.contains("links no store opener") {
		t.Errorf("no explanation logged for the ignored --postgres-url. lines=%v", hook.lines)
	}
}

func stringify(v any) string {
	type errish interface{ Error() string }
	if e, ok := v.(errish); ok {
		return e.Error()
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// openerStore is a persist.Store that only records Close.
type openerStore struct{ closed bool }

func (*openerStore) Players() persist.PlayerRepository               { return nil }
func (*openerStore) AdminOperators() persist.AdminOperatorRepository { return nil }
func (s *openerStore) Close()                                        { s.closed = true }

// TestBuild_OpensStoreThroughOpener: with --postgres-url and no pre-opened
// DBStore, Build opens the Store through Config.OpenStore (ext/postgres
// installs it), passing every ExtraMigrations source under its stable
// extra_<i> label, and owns the result.
func TestBuild_OpensStoreThroughOpener(t *testing.T) {
	p := New(Config{
		Mode:            "all",
		Headless:        true,
		PostgresURL:     "postgres://opener.invalid/db",
		ExtraMigrations: []fs.FS{fstest.MapFS{}},
	})
	store := &openerStore{}
	var gotURL string
	var gotSources []persist.MigrationSource
	p.cfg.OpenStore = func(_ context.Context, url string, sources []persist.MigrationSource) (persist.Store, error) {
		gotURL, gotSources = url, sources
		return store, nil
	}
	p.Build()

	if gotURL != "postgres://opener.invalid/db" {
		t.Errorf("OpenStore url = %q", gotURL)
	}
	if len(gotSources) != 1 || gotSources[0].Label != "extra_0" || gotSources[0].Root != "." {
		t.Errorf("OpenStore sources = %+v, want one extra_0 source rooted at .", gotSources)
	}
	if p.cfg.DBStore != store || !p.ownsDBStore {
		t.Errorf("DBStore = %v (owned %v), want the opened store, owned by the process", p.cfg.DBStore, p.ownsDBStore)
	}
}
