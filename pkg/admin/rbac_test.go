package admin

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/persist/persisttest"
)

// countingView is fakeView that counts every call, so a test can tell that a
// refused read did no work.
type countingView struct {
	fakeView
	calls *atomic.Int64
}

func (v countingView) Cluster() ClusterInfo { v.calls.Add(1); return v.fakeView.Cluster() }
func (v countingView) Cells() []CellInfo    { v.calls.Add(1); return v.fakeView.Cells() }
func (v countingView) Cell(id string) (CellInfo, error) {
	v.calls.Add(1)
	return v.fakeView.Cell(id)
}
func (v countingView) Hosts() []HostInfo       { v.calls.Add(1); return v.fakeView.Hosts() }
func (v countingView) Gateways() []GatewayInfo { v.calls.Add(1); return v.fakeView.Gateways() }
func (v countingView) Players(f PlayerFilter) []PlayerInfo {
	v.calls.Add(1)
	return v.fakeView.Players(f)
}
func (v countingView) Player(n string) (PlayerInfo, error) {
	v.calls.Add(1)
	return v.fakeView.Player(n)
}
func (v countingView) CommitLog(q CommitQuery) []CommitEvent {
	v.calls.Add(1)
	return v.fakeView.CommitLog(q)
}
func (v countingView) Perf(id string) (PerfSnapshot, error) {
	v.calls.Add(1)
	return v.fakeView.Perf(id)
}

// rbacFixture is a NewServer-built admin server on a TLS test server, with
// its session store and sweeper tick in reach so a test can open sessions
// with chosen grants without a login.
type rbacFixture struct {
	srv   *Server
	ts    *httptest.Server
	store *MemorySessionStore
	repo  *persisttest.AdminOperatorRepoMock
	views *atomic.Int64
	tick  chan time.Time
	n     atomic.Int64
}

func newRBACFixture(t *testing.T) *rbacFixture {
	t.Helper()
	f := &rbacFixture{
		store: NewMemorySessionStore(),
		repo:  persisttest.NewAdminOperatorRepoMock(),
		views: new(atomic.Int64),
		tick:  make(chan time.Time),
	}
	seedOperator(t, f.repo, "root", "root-password-1", []string{"*.*"})
	reg := cmdsys.NewRegistry()
	disp := cmdsys.NewDispatcher(cmdsys.DispatcherConfig{Registry: reg})
	t.Cleanup(func() { _ = disp.Close() })
	panels := NewPanelRegistry()
	if err := panels.Register(PanelDef{ID: "bots", Label: "Bots", Topics: []string{"bots"}}); err != nil {
		t.Fatal(err)
	}
	f.srv = NewServer(ServerOpts{
		View:         countingView{calls: f.views},
		Registry:     reg,
		Dispatcher:   disp,
		SessionStore: f.store,
		Panels:       panels,
		Logger:       logger.New(),
		OperatorRepo: f.repo,
		Config:       Config{SessionTTL: time.Hour},
		sweepTick:    f.tick,
	})
	t.Cleanup(f.srv.Stop)
	mux := http.NewServeMux()
	f.srv.Mount(mux)
	f.ts = httptest.NewTLSServer(mux)
	t.Cleanup(f.ts.Close)
	return f
}

// session stores a session holding grants and returns its raw token.
func (f *rbacFixture) session(t *testing.T, ttl time.Duration, grants ...string) string {
	t.Helper()
	tok, _, err := f.store.Create(SessionRecord{
		Username:  "op" + string(rune('a'+f.n.Add(1)%26)),
		Grants:    grants,
		ExpiresAt: time.Now().Add(ttl),
	})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// request sends method path (under ts) with token's session cookie.
func (f *rbacFixture) request(t *testing.T, ctx context.Context, method, path, token, body string) *http.Response {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.ts.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
	}
	resp, err := f.ts.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

// status sends one request and returns its status and body.
func (f *rbacFixture) status(t *testing.T, method, path, token, body string) (int, string) {
	t.Helper()
	resp := f.request(t, context.Background(), method, path, token, body)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// waitNoSubscribers waits up to 3s for every stream's handler to unsubscribe.
func (f *rbacFixture) waitNoSubscribers(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); f.subscribers() != 0; {
		if time.Now().After(deadline) {
			t.Fatalf("%d bus subscribers 3s after their streams were cancelled", f.subscribers())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *rbacFixture) subscribers() int {
	f.srv.bus.mu.RLock()
	defer f.srv.bus.mu.RUnlock()
	return len(f.srv.bus.subscribers)
}

// TestAdminReads_RequireGrant is MOD-0.13's exit test for hole #9's reads:
// every read route in apiRoutes (the table Mount registers) answers 403,
// before any work, to an operator without admin.read.<area>, and serves one
// holding it exactly, through a wildcard (admin.read.*, admin.*, *.*). An
// explicit deny beats a wildcard, and another area's grant does not open
// this one. The log-category toggle, the one write outside cmdsys, needs
// log.set's capability the same way.
func TestAdminReads_RequireGrant(t *testing.T) {
	t.Parallel()
	f := newRBACFixture(t)

	reads := 0
	for _, rt := range apiRoutes() {
		if rt.access != accessRead && rt.access != accessGrant {
			continue
		}
		path, method, body := rt.pattern, http.MethodGet, ""
		if strings.HasSuffix(path, "/") {
			path += "0_0"
		}
		grant := rt.grant
		var allowed, denied [][]string
		if rt.access == accessRead {
			reads++
			grant = readGrant(rt.area)
			other := "cluster"
			if rt.area == other {
				other = "cells"
			}
			allowed = [][]string{{string(grant)}, {"admin.read.*"}, {"admin.*"}, {"*.*"}}
			denied = [][]string{nil, {"cell.*"}, {string(readGrant(other))}, {"admin.read.*", "!" + string(grant)}, {"*.*", "!" + string(grant)}}
		} else {
			method, body = http.MethodPost, `{"enabled":true}`
			allowed = [][]string{{string(grant)}, {"admin.*"}, {"*.*"}}
			denied = [][]string{nil, {"admin.read.*"}, {"*.*", "!" + string(grant)}}
		}
		for _, grants := range allowed {
			tok := f.session(t, time.Hour, grants...)
			if code, out := f.status(t, method, path, tok, body); code == http.StatusUnauthorized || code == http.StatusForbidden {
				t.Errorf("%s %s with %v: %d %s, want it served", method, path, grants, code, out)
			}
		}
		for _, grants := range denied {
			tok := f.session(t, time.Hour, grants...)
			before := f.views.Load()
			code, out := f.status(t, method, path, tok, body)
			if code != http.StatusForbidden {
				t.Errorf("%s %s with %v: %d %s, want 403", method, path, grants, code, out)
			} else if !strings.Contains(out, string(grant)) {
				t.Errorf("%s %s with %v: 403 body %s does not name %s", method, path, grants, out, grant)
			}
			if f.views.Load() != before {
				t.Errorf("%s %s with %v: the refused read queried the cluster view", method, path, grants)
			}
		}
	}
	if reads == 0 {
		t.Fatal("apiRoutes has no read route")
	}
}

// TestStream_RejectsUngrantedTopic is MOD-0.13's exit test for hole #9's
// stream: /admin/api/stream subscribes only to topics the operator holds
// admin.stream.<topic> for. A request naming any other topic, or a topic no
// publisher declares, answers 403 naming it, and nothing is subscribed.
func TestStream_RejectsUngrantedTopic(t *testing.T) {
	t.Parallel()
	f := newRBACFixture(t)

	for _, tc := range []struct {
		grants []string
		topics string
		denied string // "" = the stream opens
	}{
		{[]string{"admin.stream.cells"}, "cells", ""},
		{[]string{"admin.stream.cells"}, "cells,hosts", "hosts"},
		{[]string{"admin.read.*"}, "cells", "cells"},
		{[]string{"admin.stream.*", "!admin.stream.logs"}, "logs", "logs"},
		{[]string{"admin.stream.*", "!admin.stream.logs"}, "cells,hosts", ""},
		{[]string{"*.*"}, "bots", ""}, // a registered panel declares it
		{[]string{"*.*"}, "cells,no-such-topic", "no-such-topic"},
	} {
		tok := f.session(t, time.Hour, tc.grants...)
		ctx, cancel := context.WithCancel(context.Background())
		resp := f.request(t, ctx, http.MethodGet, "/admin/api/stream?topics="+tc.topics, tok, "")
		if tc.denied == "" {
			if resp.StatusCode != http.StatusOK {
				raw, _ := io.ReadAll(resp.Body)
				t.Errorf("%v topics=%s: %d %s, want 200", tc.grants, tc.topics, resp.StatusCode, raw)
			}
		} else {
			if resp.StatusCode != http.StatusForbidden {
				// An opened stream never ends on its own: do not read it.
				t.Errorf("%v topics=%s: %d, want 403 for %s", tc.grants, tc.topics, resp.StatusCode, tc.denied)
				cancel()
				_ = resp.Body.Close()
				f.waitNoSubscribers(t)
				continue
			}
			raw, _ := io.ReadAll(resp.Body)
			if !strings.Contains(string(raw), tc.denied) {
				t.Errorf("%v topics=%s: 403 body %s does not name %s", tc.grants, tc.topics, raw, tc.denied)
			}
			if n := f.subscribers(); n != 0 {
				t.Errorf("%v topics=%s: refused stream left %d bus subscribers", tc.grants, tc.topics, n)
			}
		}
		cancel()
		_ = resp.Body.Close()
		f.waitNoSubscribers(t)
	}
}

// TestStream_ClosesOnRevocation is MOD-0.13's exit test for step 4: an open
// stream ends, with an event: session-ended the dashboard acts on, as soon
// as its session leaves the store, whether the operator is deleted, the
// session signs out (from another tab), or it expires and the sweeper
// removes it. Events published afterwards never reach it.
func TestStream_ClosesOnRevocation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// open returns the session token to stream with; end revokes it.
		open func(t *testing.T, f *rbacFixture) string
		end  func(t *testing.T, f *rbacFixture, token string)
	}{
		{
			name: "operator deleted",
			open: func(t *testing.T, f *rbacFixture) string {
				seedOperator(t, f.repo, "alice", "alice-password-1", []string{"admin.stream.*"})
				return loginToken(t, f, "alice", "alice-password-1")
			},
			end: func(t *testing.T, f *rbacFixture, _ string) {
				root := loginToken(t, f, "root", "root-password-1")
				if code, out := f.status(t, http.MethodPost, "/admin/api/commands/admin.operator.delete", root,
					`{"username":"alice"}`); code != http.StatusOK {
					t.Fatalf("delete alice: %d %s", code, out)
				}
			},
		},
		{
			name: "signed out",
			open: func(t *testing.T, f *rbacFixture) string { return f.session(t, time.Hour, "admin.stream.*") },
			end: func(t *testing.T, f *rbacFixture, token string) {
				if code, out := f.status(t, http.MethodPost, "/admin/api/auth/logout", token, ""); code != http.StatusOK {
					t.Fatalf("logout: %d %s", code, out)
				}
			},
		},
		{
			name: "expired",
			open: func(t *testing.T, f *rbacFixture) string {
				return f.session(t, 300*time.Millisecond, "admin.stream.*")
			},
			end: func(t *testing.T, f *rbacFixture, _ string) {
				time.Sleep(400 * time.Millisecond)
				f.tick <- time.Now() // one sweep
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRBACFixture(t)
			tok := tc.open(t, f)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			resp := f.request(t, ctx, http.MethodGet, "/admin/api/stream?topics=cells", tok, "")
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("open stream: %d", resp.StatusCode)
			}
			lines := make(chan string, 64)
			go func() {
				defer close(lines)
				sc := bufio.NewScanner(resp.Body)
				for sc.Scan() {
					lines <- sc.Text()
				}
			}()
			// The stream is live before the revocation. The response headers
			// precede the subscription, so publish until one arrives.
			live := make(chan struct{})
			go func() {
				for {
					select {
					case <-live:
						return
					case <-time.After(10 * time.Millisecond):
						f.srv.bus.Publish("cells", "before")
					}
				}
			}()
			waitLine(t, lines, `data: "before"`)
			close(live)

			tc.end(t, f, tok)
			stop := make(chan struct{})
			defer close(stop)
			go func() { // keep publishing: a live stream would keep receiving
				for {
					select {
					case <-stop:
						return
					case <-time.After(20 * time.Millisecond):
						f.srv.bus.Publish("cells", "after")
					}
				}
			}()

			ended := false
			deadline := time.After(3 * time.Second)
			for {
				select {
				case line, ok := <-lines:
					if !ok {
						if !ended {
							t.Fatal("stream closed without an event: session-ended")
						}
						return
					}
					if line == "event: session-ended" {
						ended = true
					} else if ended && strings.HasPrefix(line, "event: ") {
						t.Fatalf("received %q after session-ended", line)
					}
				case <-deadline:
					t.Fatalf("stream still open 3s after the session ended (session-ended seen: %v)", ended)
				}
			}
		})
	}
}

// loginToken signs user in and returns the session cookie's token.
func loginToken(t *testing.T, f *rbacFixture, user, password string) string {
	t.Helper()
	resp := f.request(t, context.Background(), http.MethodPost, "/admin/api/auth/login", "",
		`{"username":"`+user+`","password":"`+password+`"}`)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s login: %d", user, resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == cookieName {
			return c.Value
		}
	}
	t.Fatalf("%s login set no session cookie", user)
	return ""
}

// waitLine reads lines until want arrives, failing after 3s.
func waitLine(t *testing.T, lines <-chan string, want string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("stream ended before %q", want)
			}
			if line == want {
				return
			}
		case <-deadline:
			t.Fatalf("no %q within 3s", want)
		}
	}
}

// TestAPIRoutes_EveryRouteDeclaresAccess keeps a new route from skipping
// RBAC: every /admin/api route Mount registers comes from apiRoutes with a
// declared access, a read names its area, a grant route its grant, and only
// login, logout and the session view go without a grant or a per-item check.
func TestAPIRoutes_EveryRouteDeclaresAccess(t *testing.T) {
	t.Parallel()
	byPattern := map[string]apiRoute{}
	for _, rt := range apiRoutes() {
		if _, dup := byPattern[rt.pattern]; dup {
			t.Errorf("%s: listed twice", rt.pattern)
		}
		byPattern[rt.pattern] = rt
	}
	ungranted := map[string]routeAccess{
		"/admin/api/auth/login":   accessPublic,
		"/admin/api/auth/logout":  accessSession,
		"/admin/api/auth/session": accessSession,
	}
	s := &Server{}
	mounted := 0
	s.mount(func(pattern string, _ http.Handler) {
		if !strings.HasPrefix(pattern, "/admin/api/") {
			return
		}
		mounted++
		rt, ok := byPattern[pattern]
		switch {
		case !ok:
			t.Errorf("%s: mounted but not in apiRoutes", pattern)
		case rt.access == accessRead && rt.area == "":
			t.Errorf("%s: a read without an area", pattern)
		case rt.access == accessGrant && rt.grant == "":
			t.Errorf("%s: a grant route without a grant", pattern)
		case rt.access == accessPublic || rt.access == accessSession:
			if want, ok := ungranted[pattern]; !ok || want != rt.access {
				t.Errorf("%s: access %d needs no grant; only login, logout and session may", pattern, rt.access)
			}
		}
	})
	if mounted != len(byPattern) {
		t.Errorf("mounted %d /admin/api routes, apiRoutes lists %d", mounted, len(byPattern))
	}
	defer func() {
		if recover() == nil {
			t.Error("guard accepted a route with no access")
		}
	}()
	s.guard(apiRoute{pattern: "/admin/api/new"})
}

// TestSessionReportsReadSet: the session view (and login) carry the areas
// and topics the operator may read, so the dashboard need not match grants.
func TestSessionReportsReadSet(t *testing.T) {
	t.Parallel()
	f := newRBACFixture(t)
	for _, tc := range []struct {
		grants        []string
		reads, topics string
	}{
		{[]string{"admin.read.players", "admin.stream.players"}, "players", "players"},
		{[]string{"admin.read.*", "!admin.read.audit", "admin.stream.bots"}, "cells,cluster,events,gateways,hosts,logs,perf,players", "bots"},
		{[]string{"cell.*"}, "", ""},
	} {
		tok := f.session(t, time.Hour, tc.grants...)
		code, out := f.status(t, http.MethodGet, "/admin/api/auth/session", tok, "")
		if code != http.StatusOK {
			t.Fatalf("%v: session %d %s", tc.grants, code, out)
		}
		var got sessionAccess
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if r, tp := strings.Join(got.Reads, ","), strings.Join(got.Topics, ","); r != tc.reads || tp != tc.topics {
			t.Errorf("%v: reads=%q topics=%q, want %q %q", tc.grants, r, tp, tc.reads, tc.topics)
		}
	}
	f2 := newRBACFixture(t)
	resp := f2.request(t, context.Background(), http.MethodPost, "/admin/api/auth/login", "",
		`{"username":"root","password":"root-password-1"}`)
	defer resp.Body.Close()
	var login sessionAccess
	if err := json.NewDecoder(resp.Body).Decode(&login); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(login.Reads, "audit") || !slices.Contains(login.Topics, "bots") {
		t.Errorf("*.* login: reads=%v topics=%v, want every area and topic", login.Reads, login.Topics)
	}
}

// TestPanelsListOnlyReadable: /admin/api/panels lists a panel only when the
// operator may stream every topic it names and read its InitialFetch route.
func TestPanelsListOnlyReadable(t *testing.T) {
	t.Parallel()
	f := newRBACFixture(t) // builtin panels plus "bots"
	for _, tc := range []struct {
		grants []string
		want   string
	}{
		{[]string{"admin.stream.hosts", "admin.read.hosts"}, "hosts,logs,settings"},
		{[]string{"admin.stream.hosts"}, "logs,settings"}, // InitialFetch /admin/api/hosts refused
		{[]string{"admin.stream.bots"}, "bots,logs,settings"},
	} {
		tok := f.session(t, time.Hour, tc.grants...)
		code, out := f.status(t, http.MethodGet, "/admin/api/panels", tok, "")
		if code != http.StatusOK {
			t.Fatalf("%v: %d %s", tc.grants, code, out)
		}
		var defs []PanelDef
		if err := json.Unmarshal([]byte(out), &defs); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(defs))
		for _, d := range defs {
			ids = append(ids, d.ID)
		}
		if got := strings.Join(ids, ","); got != tc.want {
			t.Errorf("%v: panels %q, want %q", tc.grants, got, tc.want)
		}
	}
}
