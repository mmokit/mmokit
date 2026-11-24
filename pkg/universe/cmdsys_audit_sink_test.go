package universe

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
)

// auditLineHook keeps every cmdsys:audit line the logger prints.
type auditLineHook struct {
	mu    sync.Mutex
	lines []string
}

func (h *auditLineHook) Emit(cat, msg string, _ time.Time) {
	if cat != CatCmdsysAudit {
		return
	}
	h.mu.Lock()
	h.lines = append(h.lines, msg)
	h.mu.Unlock()
}

func (h *auditLineHook) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.lines...)
}

type secretVerbArgs struct {
	Username string `cmd:"help=account"`
	Password string `cmd:"secret,help=password"`
}

// TestCmdsysAuditSinkRedacts is MOD-0.14's exit test for the cmdsys audit
// sink: a cmd:"secret" argument never reaches the cmdsys:audit line in
// plaintext, whichever form the arguments arrive in — the typed struct the
// console builds after its TTY prompt, positional and --flag text (console
// re-dispatch), and the JSON a mesh peer delivers to InvokeAsPeer — on success
// and on a handler failure. The logger enables only StartupCategories, so the
// test also pins D5: the audit trail is on by default.
func TestCmdsysAuditSinkRedacts(t *testing.T) {
	lg := logger.New()
	lg.RegisterCategories(EventCategories...)
	lg.Enable(StartupCategories...)
	hook := &auditLineHook{}
	lg.AddHook(hook)

	reg := cmdsys.NewRegistry()
	for _, verb := range []string{"test.secret", "test.secret_fails"} {
		fail := verb == "test.secret_fails"
		if err := reg.Register(cmdsys.Command{
			Verb: verb, Capability: cmdsys.Capability(verb), Route: cmdsys.RouteLocal,
			Args: secretVerbArgs{},
			Handler: func(context.Context, *cmdsys.Env, any) (any, error) {
				if fail {
					return nil, errors.New("rejected")
				}
				return nil, nil
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	d := cmdsys.NewDispatcher(cmdsys.DispatcherConfig{Registry: reg, Audit: logAuditSink{log: lg}})
	t.Cleanup(func() { _ = d.Close() })
	caller := cmdsys.Caller{ID: "console", Source: cmdsys.SourceConsole, Grants: []cmdsys.Grant{{Pattern: "*.*", Allow: true}}}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	secrets := []string{"typed-secret", "positional-secret", "flag-secret", "peer-secret", "failing-secret"}
	_, _ = d.Invoke(ctx, caller, "test.secret", secretVerbArgs{Username: "bob", Password: "typed-secret"})
	_, _ = d.Invoke(ctx, caller, "test.secret", "bob positional-secret")
	_, _ = d.Invoke(ctx, caller, "test.secret", "bob --password=flag-secret")
	if _, _, err := d.InvokeAsPeer(ctx, caller, "coordinator", "test.secret", []byte(`{"username":"bob","password":"peer-secret"}`)); err != nil {
		t.Fatalf("InvokeAsPeer: %v", err)
	}
	_, _ = d.Invoke(ctx, caller, "test.secret_fails", secretVerbArgs{Username: "bob", Password: "failing-secret"})

	lines := hook.all()
	if len(lines) != 5 {
		t.Fatalf("got %d cmdsys:audit lines with only StartupCategories enabled, want 5 (one per command): %q", len(lines), lines)
	}
	for _, line := range lines {
		for _, s := range secrets {
			if strings.Contains(line, s) {
				t.Errorf("cmdsys:audit line carries secret %q in plaintext: %s", s, line)
			}
		}
		if !strings.Contains(line, `"Password":"[redacted]"`) || !strings.Contains(line, `"Username":"bob"`) {
			t.Errorf("cmdsys:audit line lacks the redacted argument record: %s", line)
		}
	}
}
