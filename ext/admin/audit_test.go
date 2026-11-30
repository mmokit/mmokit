package admin

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/persist/persisttest"
)

func TestAuditLog_AppendRecent(t *testing.T) {
	t.Parallel()
	a := NewAuditLog(4)
	now := time.Now()
	for i := 0; i < 6; i++ {
		a.Append(AuditEntry{Verb: "v", Username: "u", StartedAt: now.Add(time.Duration(i) * time.Millisecond)})
	}
	got := a.Recent(10)
	if len(got) != 4 {
		t.Fatalf("expected 4 (capacity), got %d", len(got))
	}
	if !got[0].StartedAt.After(got[3].StartedAt) {
		t.Fatalf("expected newest-first ordering")
	}
}

// recordingSink keeps every cmdsys audit record the dispatcher emits.
type recordingSink struct {
	mu   sync.Mutex
	recs []cmdsys.AuditRecord
}

func (s *recordingSink) Emit(r cmdsys.AuditRecord) {
	s.mu.Lock()
	s.recs = append(s.recs, r)
	s.mu.Unlock()
}

func (s *recordingSink) all() []cmdsys.AuditRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]cmdsys.AuditRecord(nil), s.recs...)
}

// TestAuditRedactsSecretArgs is MOD-0.14's exit test for hole #1: a
// cmd:"secret" argument (an operator password) must not reach any audit
// record in plaintext. It drives every verb that carries one, through the
// admin HTTP path, on success and on failure, then reads both sinks that see
// the arguments: the admin audit ring as GET /admin/api/audit serves it, and
// the cmdsys dispatcher's audit sink. Non-secret arguments stay readable.
func TestAuditRedactsSecretArgs(t *testing.T) {
	t.Parallel()
	repo := persisttest.NewAdminOperatorRepoMock()
	seedOperator(t, repo, "root", "root-password-1", []string{"*.*"})
	seedOperator(t, repo, "alice", "alice-password-1", []string{"cell.*"})
	sink := &recordingSink{}
	ts := auditedTestServer(t, repo, "", sink)
	base := ts.URL + "/admin/api"

	root := loginClient(t, base, jarClient(t, ts), "root", "root-password-1")
	alice := loginClient(t, base, jarClient(t, ts), "alice", "alice-password-1")

	calls := []struct {
		c      *http.Client
		verb   string
		args   map[string]any
		wantOK bool
	}{
		{root, "admin.operator.create", map[string]any{"username": "bob", "password": "bob-create-secret"}, true},
		// A duplicate fails in the handler: the failure entry must be redacted too.
		{root, "admin.operator.create", map[string]any{"username": "bob", "password": "bob-duplicate-secret"}, false},
		{root, "admin.operator.password", map[string]any{"username": "bob", "password": "bob-rotate-secret"}, true},
		{alice, selfPasswordVerb, map[string]any{"current": "alice-password-1", "new": "alice-new-secret"}, true},
	}
	secrets := []string{"bob-create-secret", "bob-duplicate-secret", "bob-rotate-secret", "alice-password-1", "alice-new-secret"}
	for _, call := range calls {
		code, body := doJSON(t, call.c, http.MethodPost, base+"/commands/"+call.verb, call.args)
		if (code == http.StatusOK) != call.wantOK {
			t.Fatalf("%s = %d %v, want ok=%v", call.verb, code, body, call.wantOK)
		}
	}

	resp, err := root.Get(base + "/audit")
	if err != nil {
		t.Fatalf("GET /audit: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /audit = %d %s", resp.StatusCode, raw)
	}
	served := string(raw)
	for _, s := range secrets {
		if strings.Contains(served, s) {
			t.Errorf("GET /admin/api/audit serves secret %q in plaintext: %s", s, served)
		}
	}
	if got := strings.Count(served, cmdsys.RedactedMarker); got != 5 {
		t.Errorf("GET /admin/api/audit shows %d %q markers, want one per secret argument (5): %s", got, cmdsys.RedactedMarker, served)
	}
	if !strings.Contains(served, `\"Username\":\"bob\"`) {
		t.Errorf("non-secret argument Username=bob is missing from the audit ring: %s", served)
	}

	recs := sink.all()
	if len(recs) == 0 {
		t.Fatal("cmdsys audit sink received no records")
	}
	for _, r := range recs {
		for _, s := range secrets {
			if strings.Contains(string(r.ArgsJSON), s) {
				t.Errorf("cmdsys audit record %s/%s carries secret %q in plaintext: %s", r.Verb, r.Phase, s, r.ArgsJSON)
			}
		}
	}
}
