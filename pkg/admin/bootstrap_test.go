package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/persist"
	"github.com/mmokit/mmokit/pkg/persist/persisttest"
	"github.com/mmokit/mmokit/pkg/services/auth"
)

// bootstrapTestServer mounts a NewServer-built admin server (so first-run
// seeding fires) on a TLS test server. The session cookie is always Secure,
// and a cookie jar never sends a Secure cookie over plain HTTP.
func bootstrapTestServer(t *testing.T, repo persist.AdminOperatorRepository, bootstrapFile string) *httptest.Server {
	t.Helper()
	return auditedTestServer(t, repo, bootstrapFile, nil)
}

// auditedTestServer is bootstrapTestServer with the dispatcher's cmdsys audit
// sink set to sink (nil keeps the dispatcher's no-op default).
func auditedTestServer(t *testing.T, repo persist.AdminOperatorRepository, bootstrapFile string, sink cmdsys.AuditSink) *httptest.Server {
	t.Helper()
	reg := cmdsys.NewRegistry()
	disp := cmdsys.NewDispatcher(cmdsys.DispatcherConfig{Registry: reg, Audit: sink})
	t.Cleanup(func() { _ = disp.Close() })
	srv := NewServer(ServerOpts{
		Registry:     reg,
		Dispatcher:   disp,
		SessionStore: NewMemorySessionStore(),
		Panels:       NewPanelRegistry(),
		Logger:       logger.New(),
		OperatorRepo: repo,
		Config:       Config{SessionTTL: time.Hour, BootstrapFile: bootstrapFile},
	})
	t.Cleanup(srv.Stop)
	mux := http.NewServeMux()
	srv.Mount(mux)
	ts := httptest.NewTLSServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// jarClient returns a client of ts with its own cookie jar, so each call
// models a separate browser.
func jarClient(t *testing.T, ts *httptest.Server) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := ts.Client()
	return &http.Client{Transport: c.Transport, Jar: jar, Timeout: 10 * time.Second}
}

func doJSON(t *testing.T, c *http.Client, method, url string, body any) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// TestFirstRunOperatorRequiresPasswordChange is MOD-0.9's exit test. On an
// empty operator table the server must not seed a known credential: it seeds
// one random credential, hands it to the operator out of band (here the 0600
// bootstrap file), and a session opened with it may do nothing but change
// that password.
func TestFirstRunOperatorRequiresPasswordChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := persisttest.NewAdminOperatorRepoMock()
	credFile := filepath.Join(t.TempDir(), "admin-bootstrap")
	ts := bootstrapTestServer(t, repo, credFile)
	base := ts.URL + "/admin/api"

	// The well-known admin/admin credential must not exist.
	if code, _ := doJSON(t, jarClient(t, ts), http.MethodPost, base+"/auth/login",
		map[string]string{"username": "admin", "password": "admin"}); code != http.StatusUnauthorized {
		t.Errorf("admin/admin login status = %d, want 401: a default credential is seeded", code)
	}

	op, err := repo.GetByUsername(ctx, "admin")
	if err != nil {
		t.Fatalf("first-run operator not created: %v", err)
	}
	if !op.MustChangePassword {
		t.Errorf("first-run operator MustChangePassword = false, want true")
	}
	if len(op.Grants) != 1 || op.Grants[0] != "*.*" {
		t.Errorf("first-run operator grants = %v, want [*.*]", op.Grants)
	}

	info, err := os.Stat(credFile)
	if err != nil {
		t.Fatalf("bootstrap credential file not written: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("bootstrap file mode = %o, want 600", perm)
	}
	raw, err := os.ReadFile(credFile)
	if err != nil {
		t.Fatal(err)
	}
	cred := strings.TrimSpace(string(raw))
	// 128 bits of base64url is 22 characters.
	if len(cred) < 22 {
		t.Fatalf("bootstrap credential %d chars, want >= 22 (128 bits)", len(cred))
	}
	if ok, _ := auth.VerifyPassword(cred, op.PasswordHash); !ok {
		t.Fatalf("stored hash does not verify the credential in the bootstrap file")
	}

	// Sign in with the one-time credential: the session is flagged.
	c := jarClient(t, ts)
	code, body := doJSON(t, c, http.MethodPost, base+"/auth/login",
		map[string]string{"username": "admin", "password": cred})
	if code != http.StatusOK {
		t.Fatalf("login with bootstrap credential: status %d body %v", code, body)
	}
	if body["mustChangePassword"] != true {
		t.Errorf("login response mustChangePassword = %v, want true", body["mustChangePassword"])
	}

	// Nothing but the password change is reachable.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/commands"},
		{http.MethodGet, "/commands/admin.operator.list"},
		{http.MethodPost, "/commands/admin.operator.list"},
		{http.MethodPost, "/commands/admin.operator.password"},
		{http.MethodGet, "/audit"},
		{http.MethodGet, "/logs/recent"},
		{http.MethodGet, "/stream"},
	} {
		code, body := doJSON(t, c, tc.method, base+tc.path, nil)
		if code != http.StatusForbidden || body["error"] != errPasswordChangeRequired {
			t.Errorf("%s %s = %d %v, want 403 {error: %q}", tc.method, tc.path, code, body, errPasswordChangeRequired)
		}
	}
	// The SPA still needs the session view to render the change form.
	code, body = doJSON(t, c, http.MethodGet, base+"/auth/session", nil)
	if code != http.StatusOK || body["mustChangePassword"] != true {
		t.Errorf("GET /auth/session = %d %v, want 200 with mustChangePassword=true", code, body)
	}

	// Change it.
	const newPassword = "correct horse battery staple"
	code, body = doJSON(t, c, http.MethodPost, base+"/commands/"+selfPasswordVerb,
		map[string]string{"current": cred, "new": newPassword})
	if code != http.StatusOK {
		t.Fatalf("self password change: status %d body %v", code, body)
	}
	op, err = repo.GetByUsername(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if op.MustChangePassword {
		t.Errorf("MustChangePassword still set after the password change")
	}

	// The one-time credential is dead; the new password opens a full session.
	if code, _ := doJSON(t, jarClient(t, ts), http.MethodPost, base+"/auth/login",
		map[string]string{"username": "admin", "password": cred}); code != http.StatusUnauthorized {
		t.Errorf("bootstrap credential still accepted after the change: status %d", code)
	}
	c2 := jarClient(t, ts)
	code, body = doJSON(t, c2, http.MethodPost, base+"/auth/login",
		map[string]string{"username": "admin", "password": newPassword})
	if code != http.StatusOK || body["mustChangePassword"] != false {
		t.Fatalf("login with new password = %d %v, want 200 with mustChangePassword=false", code, body)
	}
	if code, body := doJSON(t, c2, http.MethodGet, base+"/commands", nil); code != http.StatusOK {
		t.Errorf("GET /commands after the change = %d %v, want 200", code, body)
	}
}

// TestBootstrapCredentialGoesToStderrNotLogger checks the no-file path: the
// credential is printed once to the given writer (stderr in production) and
// never reaches the process logger, which feeds the admin log ring and remote
// log forwarding.
func TestBootstrapCredentialGoesToStderrNotLogger(t *testing.T) {
	t.Parallel()
	repo := persisttest.NewAdminOperatorRepoMock()
	log := logger.New("admin")
	hook := &captureHook{}
	log.AddHook(hook)
	var stderr bytes.Buffer
	if err := seedBootstrapOperator(context.Background(), repo, log, "", &stderr); err != nil {
		t.Fatalf("seedBootstrapOperator: %v", err)
	}
	op, err := repo.GetByUsername(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	var cred string
	for line := range strings.Lines(stderr.String()) {
		if after, ok := strings.CutPrefix(strings.TrimSpace(line), "password:"); ok {
			cred = strings.TrimSpace(after)
		}
	}
	if cred == "" {
		t.Fatalf("no password line in stderr output:\n%s", stderr.String())
	}
	if ok, _ := auth.VerifyPassword(cred, op.PasswordHash); !ok {
		t.Fatalf("printed credential does not verify against the stored hash")
	}
	if len(hook.lines) == 0 {
		t.Errorf("bootstrap event not logged through the process logger")
	}
	for _, l := range hook.lines {
		if strings.Contains(l, cred) {
			t.Errorf("credential reached the process logger: %q", l)
		}
	}

	// A second run on a non-empty table prints and creates nothing.
	stderr.Reset()
	if err := seedBootstrapOperator(context.Background(), repo, log, "", &stderr); err != nil {
		t.Fatalf("second seed: %v", err)
	}
	if stderr.Len() != 0 {
		t.Errorf("second run printed %q, want nothing", stderr.String())
	}
}

// TestBootstrapFileExistsFailsClosed: an existing --admin-bootstrap-file is
// never overwritten, and no operator is created whose credential nobody
// received.
func TestBootstrapFileExistsFailsClosed(t *testing.T) {
	t.Parallel()
	repo := persisttest.NewAdminOperatorRepoMock()
	path := filepath.Join(t.TempDir(), "admin-bootstrap")
	if err := os.WriteFile(path, []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if err := seedBootstrapOperator(context.Background(), repo, logger.New(), path, &stderr); err == nil {
		t.Fatalf("seed over an existing bootstrap file succeeded, want error")
	}
	if n, _ := repo.Count(context.Background()); n != 0 {
		t.Errorf("operator count = %d after a refused bootstrap, want 0", n)
	}
	if got, _ := os.ReadFile(path); string(got) != "stale\n" {
		t.Errorf("existing bootstrap file overwritten: %q", got)
	}
	if strings.Contains(stderr.String(), "password:") {
		t.Errorf("credential printed although the bootstrap was refused: %q", stderr.String())
	}
}

// TestSelfPasswordChangeNeedsNoOperatorGrant: any operator can change their
// own password, whatever their grants, and the self-service grant does not
// open the admin.operator.* verbs that act on other operators.
func TestSelfPasswordChangeNeedsNoOperatorGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := persisttest.NewAdminOperatorRepoMock()
	seedOperator(t, repo, "root", "root-password-1", []string{"*.*"})
	seedOperator(t, repo, "viewer", "viewer-password-1", []string{"cell.*"})
	ts := bootstrapTestServer(t, repo, "")
	base := ts.URL + "/admin/api"

	c := jarClient(t, ts)
	if code, body := doJSON(t, c, http.MethodPost, base+"/auth/login",
		map[string]string{"username": "viewer", "password": "viewer-password-1"}); code != http.StatusOK {
		t.Fatalf("viewer login: %d %v", code, body)
	}
	if code, _ := doJSON(t, c, http.MethodPost, base+"/commands/admin.operator.password",
		map[string]string{"username": "root", "password": "pwned-password-1"}); code != http.StatusForbidden {
		t.Errorf("viewer admin.operator.password on root = %d, want 403", code)
	}
	for _, tc := range []struct {
		name    string
		current string
		next    string
	}{
		{"wrong current", "not-my-password", "viewer-password-2"},
		{"too short", "viewer-password-1", "short"},
		{"unchanged", "viewer-password-1", "viewer-password-1"},
	} {
		if code, _ := doJSON(t, c, http.MethodPost, base+"/commands/"+selfPasswordVerb,
			map[string]string{"current": tc.current, "new": tc.next}); code == http.StatusOK {
			t.Errorf("%s: self password change accepted", tc.name)
		}
	}
	if code, body := doJSON(t, c, http.MethodPost, base+"/commands/"+selfPasswordVerb,
		map[string]string{"current": "viewer-password-1", "new": "viewer-password-2"}); code != http.StatusOK {
		t.Fatalf("viewer self password change = %d %v, want 200", code, body)
	}
	for user, pw := range map[string]string{"viewer": "viewer-password-2", "root": "root-password-1"} {
		op, err := repo.GetByUsername(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		if ok, _ := auth.VerifyPassword(pw, op.PasswordHash); !ok {
			t.Errorf("%s password is not %q after viewer's self-service change", user, pw)
		}
	}
}

// TestSelfPasswordRefusesConsole: the console caller is not an operator, so
// "self" has no meaning there; operators are rotated from the console with
// admin.operator.password.
func TestSelfPasswordRefusesConsole(t *testing.T) {
	t.Parallel()
	repo := persisttest.NewAdminOperatorRepoMock()
	seedOperator(t, repo, "console", "console-password-1", []string{"*.*"})
	h := makeAdminSelfPassword(testOperatorDeps(repo))
	env := &cmdsys.Env{Caller: cmdsys.Caller{ID: "console", Source: cmdsys.SourceConsole}}
	if _, err := h(context.Background(), env, adminSelfPasswordArgs{
		Current: "console-password-1", New: "console-password-2",
	}); err == nil {
		t.Fatalf("console caller changed the password of operator %q", "console")
	}
}

type captureHook struct{ lines []string }

func (h *captureHook) Emit(_, msg string, _ time.Time) { h.lines = append(h.lines, msg) }
