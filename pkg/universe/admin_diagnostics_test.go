package universe

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mmokit/mmokit/pkg/cmdsys"
)

// testMetricsToken is the scrape token the admin-listener tests write to a
// --metrics-token-file. The file gets surrounding whitespace, which the
// loader must trim.
const testMetricsToken = "test-metrics-token-0123456789abcdef"

// Session cookies the fake admin server knows: one operator holding the
// diagnostics grant, one holding only an unrelated read grant, one holding
// the profiling grant (admin.debug, MOD-0.29) and one holding everything.
const (
	diagSession     = "session-with-diagnostics"
	viewerSession   = "session-without-diagnostics"
	debugSession    = "session-with-debug"
	wildcardSession = "session-with-all-grants"
)

// fakeAdminServer stands in for ext/admin.Server, which pkg/universe cannot
// import. Its RequireGrant keeps the real contract (401 without a known
// session, 403 without the grant, the handler otherwise) over a fixed cookie
// table; ext/admin's TestRequireGrant pins the real implementation.
type fakeAdminServer struct{}

func (fakeAdminServer) Mount(*http.ServeMux) {}
func (fakeAdminServer) Stop()                {}
func (fakeAdminServer) RequireGrant(grant cmdsys.Capability, h http.Handler) http.Handler {
	sessions := map[string][]cmdsys.Grant{
		diagSession:     {{Pattern: "admin.diagnostics", Allow: true}},
		viewerSession:   {{Pattern: "admin.read.*", Allow: true}},
		debugSession:    {{Pattern: "admin.debug", Allow: true}},
		wildcardSession: {{Pattern: "*.*", Allow: true}},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("admin_session")
		if err != nil {
			http.Error(w, "missing session", http.StatusUnauthorized)
			return
		}
		grants, ok := sessions[c.Value]
		if !ok {
			http.Error(w, "invalid session", http.StatusUnauthorized)
			return
		}
		if !cmdsys.Check(cmdsys.Caller{ID: c.Value, Grants: grants}, grant) {
			http.Error(w, "missing grant", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// writeMetricsTokenFile writes testMetricsToken, padded with whitespace, to
// a fresh file and returns its path.
func writeMetricsTokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "metrics-token")
	if err := os.WriteFile(path, []byte("  "+testMetricsToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// diagGet sends GET path to base with an optional admin session cookie and
// bearer token, and returns the status.
func diagGet(t *testing.T, base, path, session, bearer string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "admin_session", Value: session})
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// startAllInOneDiagnostics builds an `all` process (coordinator + gateway)
// with the admin dashboard enabled through fakeAdminServer and a scrape
// token configured, starts both listeners, and returns test servers over
// the client and admin handlers.
func startAllInOneDiagnostics(t *testing.T) (client, admin *httptest.Server) {
	t.Helper()
	cfg := Config{
		Mode:                        "all",
		HTTPPort:                    freeTCPPort(t),
		AdminListen:                 fmt.Sprintf("127.0.0.1:%d", freeTCPPort(t)),
		MetricsTokenFile:            writeMetricsTokenFile(t),
		AllowUnfingerprintedClients: true,
		Headless:                    true,
		Admin: AdminConfig{
			Enabled:       true,
			ServerFactory: func(*Process) AdminServer { return fakeAdminServer{} },
		},
	}
	p := New(cfg)
	roles, err := ParseRoles(cfg.Mode)
	if err != nil {
		t.Fatal(err)
	}
	p.roles = roles
	if err := p.loadMetricsToken(); err != nil {
		t.Fatalf("loadMetricsToken: %v", err)
	}
	p.startHTTPListener()
	if p.httpServer == nil {
		t.Fatal("startHTTPListener built no server")
	}
	t.Cleanup(func() { _ = p.httpServer.Close() })
	p.startAdminHTTPListener()
	if p.adminHTTPServer == nil {
		t.Fatal("startAdminHTTPListener built no server on a coordinator")
	}
	t.Cleanup(func() { _ = p.adminHTTPServer.Close() })

	client = httptest.NewServer(p.httpServer.Handler)
	t.Cleanup(client.Close)
	admin = httptest.NewServer(p.adminHTTPServer.Handler)
	t.Cleanup(admin.Close)
	return client, admin
}

// TestPublicMux_ServesNoDiagnostics is MOD-0.7's exit test for holes #6 and
// #12. The client listener serves none of the six diagnostics it used to
// expose unauthenticated. The admin listener serves the operator-only
// diagnostics under /admin/api/diag/ behind an operator session with
// admin.diagnostics (401 without a session, 403 without the grant), and
// /metrics to the scrape token (401 without it or with a wrong one) or to
// such a session.
func TestPublicMux_ServesNoDiagnostics(t *testing.T) {
	client, admin := startAllInOneDiagnostics(t)

	oldPaths := []string{"/metrics", "/commands", "/commands/cell.split", "/events", "/debug/conn-stats", "/probe-ws"}
	for _, path := range oldPaths {
		if code := diagGet(t, client.URL, path, diagSession, testMetricsToken); code != http.StatusNotFound {
			t.Errorf("client listener GET %s = %d, want 404", path, code)
		}
	}
	// The operator diagnostics moved under the admin path (the session
	// cookie is Path=/admin); the old root paths are gone from the admin
	// listener too. /metrics stays at the root for Prometheus.
	for _, path := range oldPaths[1:] {
		if code := diagGet(t, admin.URL, path, diagSession, ""); code != http.StatusNotFound {
			t.Errorf("admin listener GET %s = %d, want 404 (moved under /admin/api/diag/)", path, code)
		}
	}

	diag := []string{
		"/admin/api/diag/commands",
		"/admin/api/diag/commands/cell.split",
		"/admin/api/diag/events",
		"/admin/api/diag/conn-stats",
		"/admin/api/diag/probe-ws",
	}
	for _, path := range diag {
		if code := diagGet(t, admin.URL, path, "", ""); code != http.StatusUnauthorized {
			t.Errorf("admin GET %s without a session = %d, want 401", path, code)
		}
		if code := diagGet(t, admin.URL, path, "", testMetricsToken); code != http.StatusUnauthorized {
			t.Errorf("admin GET %s with only the scrape token = %d, want 401 (the token reads /metrics only)", path, code)
		}
		if code := diagGet(t, admin.URL, path, viewerSession, ""); code != http.StatusForbidden {
			t.Errorf("admin GET %s with a session lacking admin.diagnostics = %d, want 403", path, code)
		}
	}
	// probe-ws is a WebSocket; TestAdminProbeWS_RefusesCrossOrigin upgrades it.
	for _, path := range diag[:4] {
		if code := diagGet(t, admin.URL, path, diagSession, ""); code != http.StatusOK {
			t.Errorf("admin GET %s with admin.diagnostics = %d, want 200", path, code)
		}
	}

	if code := diagGet(t, admin.URL, "/metrics", "", ""); code != http.StatusUnauthorized {
		t.Errorf("admin GET /metrics without a token = %d, want 401", code)
	}
	if code := diagGet(t, admin.URL, "/metrics", "", "wrong-token-0123456789abcdef"); code != http.StatusUnauthorized {
		t.Errorf("admin GET /metrics with a wrong token = %d, want 401", code)
	}
	if code := diagGet(t, admin.URL, "/metrics", diagSession, "wrong-token-0123456789abcdef"); code != http.StatusUnauthorized {
		t.Errorf("admin GET /metrics with a wrong token and a good session = %d, want 401 (a presented token decides)", code)
	}
	if code := diagGet(t, admin.URL, "/metrics", "", testMetricsToken); code != http.StatusOK {
		t.Errorf("admin GET /metrics with the scrape token = %d, want 200", code)
	}
	if code := diagGet(t, admin.URL, "/metrics", viewerSession, ""); code != http.StatusForbidden {
		t.Errorf("admin GET /metrics with a session lacking admin.diagnostics = %d, want 403", code)
	}
	if code := diagGet(t, admin.URL, "/metrics", diagSession, ""); code != http.StatusOK {
		t.Errorf("admin GET /metrics with admin.diagnostics = %d, want 200", code)
	}
}

// TestAdminProbeWS_RefusesCrossOrigin is hole #12: /probe-ws accepted any
// Origin (InsecureSkipVerify). On the admin plane it accepts the listener's
// own origin and non-browser clients only, like every other admin route.
func TestAdminProbeWS_RefusesCrossOrigin(t *testing.T) {
	_, admin := startAllInOneDiagnostics(t)
	url := "ws" + strings.TrimPrefix(admin.URL, "http") + "/admin/api/diag/probe-ws"
	dial := func(origin string) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		hdr := http.Header{}
		hdr.Set("Cookie", "admin_session="+diagSession)
		if origin != "" {
			hdr.Set("Origin", origin)
		}
		return websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: hdr})
	}

	for _, origin := range []string{"https://evil.example", "http://localhost:5173"} {
		conn, resp, err := dial(origin)
		if err == nil {
			conn.CloseNow()
			t.Errorf("probe-ws upgrade from Origin %s succeeded, want refused", origin)
			continue
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("probe-ws upgrade from Origin %s: resp=%v err=%v, want 403", origin, resp, err)
		}
	}

	// Non-vacuous: the same session upgrades from the listener's own origin
	// and from a client that sends no Origin, and a frame arrives.
	for _, origin := range []string{admin.URL, ""} {
		conn, _, err := dial(origin)
		if err != nil {
			t.Fatalf("probe-ws upgrade from Origin %q: %v", origin, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, frame, err := conn.Read(ctx)
		cancel()
		conn.CloseNow()
		if err != nil || len(frame) == 0 {
			t.Errorf("probe-ws from Origin %q: read %d bytes, err=%v", origin, len(frame), err)
		}
	}
}

// TestNonCoordinatorAdminListenerOnlyWhenExplicit: a host or gateway process
// binds the admin listener only when --admin-listen is named, never from the
// default, so the processes of a one-machine distributed cluster do not
// collide on :9101. When named, it serves token-authenticated /metrics and
// nothing else: there is no operator session store off the coordinator, so
// neither the dashboard nor the operator diagnostics exist there.
func TestNonCoordinatorAdminListenerOnlyWhenExplicit(t *testing.T) {
	parse := func(t *testing.T, args ...string) *Process {
		t.Helper()
		fs := flag.NewFlagSet("mmokit-test", flag.ContinueOnError)
		orig := flag.CommandLine
		flag.CommandLine = fs
		t.Cleanup(func() { flag.CommandLine = orig })
		var cfg Config
		cfg.BindFlags()
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		// mmokit.New installs the dashboard factory whenever AdminListen is
		// set; a non-coordinator must never build it.
		cfg.Admin.ServerFactory = func(*Process) AdminServer {
			t.Error("admin dashboard built on a non-coordinator process")
			return fakeAdminServer{}
		}
		p := New(cfg)
		roles, err := ParseRoles(cfg.Mode)
		if err != nil {
			t.Fatal(err)
		}
		p.roles = roles
		if err := p.loadMetricsToken(); err != nil {
			t.Fatalf("loadMetricsToken: %v", err)
		}
		return p
	}

	for _, mode := range []string{"gateway", "host", "service"} {
		t.Run(mode+"/default", func(t *testing.T) {
			p := parse(t, "--mode="+mode, "--port=-1")
			if p.cfg.AdminListen != defaultAdminListen {
				t.Fatalf("AdminListen = %q, want the flag default %q", p.cfg.AdminListen, defaultAdminListen)
			}
			p.startAdminHTTPListener()
			if p.adminHTTPServer != nil {
				_ = p.adminHTTPServer.Close()
				t.Fatalf("%s process bound the admin listener from the default %s", mode, defaultAdminListen)
			}
		})
	}

	t.Run("gateway/explicit", func(t *testing.T) {
		addr := fmt.Sprintf("127.0.0.1:%d", freeTCPPort(t))
		p := parse(t, "--mode=gateway", "--port=-1", "--admin-listen="+addr,
			"--metrics-token-file="+writeMetricsTokenFile(t))
		p.startAdminHTTPListener()
		if p.adminHTTPServer == nil {
			t.Fatalf("gateway with --admin-listen=%s bound no admin listener", addr)
		}
		t.Cleanup(func() { _ = p.adminHTTPServer.Close() })
		srv := httptest.NewServer(p.adminHTTPServer.Handler)
		t.Cleanup(srv.Close)

		if code := diagGet(t, srv.URL, "/metrics", "", ""); code != http.StatusUnauthorized {
			t.Errorf("GET /metrics without a token = %d, want 401", code)
		}
		if code := diagGet(t, srv.URL, "/metrics", "", "wrong-token-0123456789abcdef"); code != http.StatusUnauthorized {
			t.Errorf("GET /metrics with a wrong token = %d, want 401", code)
		}
		if code := diagGet(t, srv.URL, "/metrics", "", testMetricsToken); code != http.StatusOK {
			t.Errorf("GET /metrics with the scrape token = %d, want 200", code)
		}
		for _, path := range []string{"/admin/", "/admin/api/auth/login", "/admin/api/diag/commands",
			"/admin/api/diag/events", "/admin/api/diag/conn-stats", "/admin/api/diag/probe-ws",
			"/commands", "/events", "/debug/conn-stats", "/probe-ws"} {
			if code := diagGet(t, srv.URL, path, diagSession, testMetricsToken); code != http.StatusNotFound {
				t.Errorf("GET %s on a gateway's admin listener = %d, want 404", path, code)
			}
		}
	})

	t.Run("gateway/explicit without a token", func(t *testing.T) {
		addr := fmt.Sprintf("127.0.0.1:%d", freeTCPPort(t))
		p := parse(t, "--mode=gateway", "--port=-1", "--admin-listen="+addr)
		p.startAdminHTTPListener()
		if p.adminHTTPServer == nil {
			t.Fatalf("gateway with --admin-listen=%s bound no admin listener", addr)
		}
		t.Cleanup(func() { _ = p.adminHTTPServer.Close() })
		srv := httptest.NewServer(p.adminHTTPServer.Handler)
		t.Cleanup(srv.Close)
		// Fail closed: no credential configured means nobody reads it.
		for _, bearer := range []string{"", testMetricsToken} {
			if code := diagGet(t, srv.URL, "/metrics", "", bearer); code != http.StatusUnauthorized {
				t.Errorf("GET /metrics (bearer %q) with no token configured = %d, want 401", bearer, code)
			}
		}
	})
}

// TestLoadMetricsToken_RejectsBadFiles: a configured token file that cannot
// be read, is empty, or holds a token too short to resist guessing is a
// startup error, never a silently open or silently closed /metrics.
func TestLoadMetricsToken_RejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cases := map[string]string{
		"missing":    filepath.Join(dir, "does-not-exist"),
		"empty":      write("empty", ""),
		"whitespace": write("whitespace", " \n\t\n"),
		"short":      write("short", "abc123\n"),
	}
	for name, path := range cases {
		p := New(Config{MetricsTokenFile: path})
		if err := p.loadMetricsToken(); err == nil {
			t.Errorf("%s token file: loadMetricsToken = nil, want a startup error", name)
		} else if errors.Is(err, os.ErrNotExist) != (name == "missing") {
			t.Errorf("%s token file: error %v", name, err)
		}
	}
	p := New(Config{MetricsTokenFile: write("good", "\n"+testMetricsToken+"  \n")})
	if err := p.loadMetricsToken(); err != nil {
		t.Fatalf("good token file: %v", err)
	}
	if !p.metricsTokenMatches(testMetricsToken) || p.metricsTokenMatches(testMetricsToken+"x") || p.metricsTokenMatches("") {
		t.Error("loaded token does not match exactly the trimmed file contents")
	}
}
