package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/persist/persisttest"
)

// TestRequireGrant pins the guard pkg/universe puts on the routes it mounts
// on the admin listener itself (the diagnostics, MOD-0.7): a real operator
// session whose grants allow the capability reaches the handler; no session
// or an unknown one answers 401; a session without the grant, or with it
// explicitly denied, answers 403. The handler never runs on a refusal.
func TestRequireGrant(t *testing.T) {
	t.Parallel()
	repo := persisttest.NewAdminOperatorRepoMock()
	seedOperator(t, repo, "diag", "diag-password-1", []string{"admin.diagnostics"})
	seedOperator(t, repo, "wild", "wild-password-1", []string{"*.*"})
	seedOperator(t, repo, "viewer", "viewer-password-1", []string{"admin.read.*"})
	seedOperator(t, repo, "denied", "denied-password-1", []string{"*.*", "!admin.diagnostics"})

	reg := cmdsys.NewRegistry()
	disp := cmdsys.NewDispatcher(cmdsys.DispatcherConfig{Registry: reg})
	t.Cleanup(func() { _ = disp.Close() })
	srv := NewServer(ServerOpts{
		Registry:     reg,
		Dispatcher:   disp,
		SessionStore: NewMemorySessionStore(),
		Panels:       NewPanelRegistry(),
		Logger:       logger.New(),
		OperatorRepo: repo,
		Config:       Config{SessionTTL: time.Hour},
	})
	t.Cleanup(srv.Stop)

	ran := 0
	mux := http.NewServeMux()
	srv.Mount(mux)
	mux.Handle("/admin/api/diag/probe", srv.RequireGrant("admin.diagnostics",
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusOK)
		})))
	ts := httptest.NewTLSServer(mux)
	t.Cleanup(ts.Close)
	base := ts.URL + "/admin/api"

	get := func(c *http.Client) int {
		code, _ := doJSON(t, c, http.MethodGet, base+"/diag/probe", nil)
		return code
	}

	for name, want := range map[string]int{"diag": http.StatusOK, "wild": http.StatusOK,
		"viewer": http.StatusForbidden, "denied": http.StatusForbidden} {
		c := loginClient(t, base, jarClient(t, ts), name, name+"-password-1")
		before := ran
		if code := get(c); code != want {
			t.Errorf("%s: GET = %d, want %d", name, code, want)
		}
		if (ran > before) != (want == http.StatusOK) {
			t.Errorf("%s: handler ran=%v with status %d", name, ran > before, want)
		}
	}

	before := ran
	if code := get(jarClient(t, ts)); code != http.StatusUnauthorized {
		t.Errorf("no session: GET = %d, want 401", code)
	}
	forged := jarClient(t, ts)
	req, err := http.NewRequest(http.MethodGet, base+"/diag/probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: cookieName, Value: "not-a-session"})
	resp, err := forged.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unknown session: GET = %d, want 401", resp.StatusCode)
	}
	if ran != before {
		t.Error("the handler ran without a session")
	}
}
