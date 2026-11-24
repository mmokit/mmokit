package universe

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mmokit/mmokit/pkg/services/auth"
)

// TestGatewayStateChangingRequestRequiresOrigin is MOD-0.16's check for the
// cookie-authenticated routes the gateway itself serves: POST /auth/udp-key
// mints a UDP transport key from the session cookie, and game routes mounted
// through Config.HTTPRoutes may act on it too. The whole client listener
// applies one cross-origin rule to unsafe methods: the page's own origin, an
// --allowed-origins origin, or a non-browser client that sends neither Origin
// nor Sec-Fetch-Site. Anything else answers 403 before the handler runs.
func TestGatewayStateChangingRequestRequiresOrigin(t *testing.T) {
	const allowedOrigin = "https://play.example.net"
	gameCalls := 0
	cfg := Config{
		Mode: "gateway", HTTPPort: freeTCPPort(t), AllowUnfingerprintedClients: true,
		AuthResolver: goodResolver(), AuthHTTPOpts: auth.DefaultHTTPOpts(),
		DevInsecureCookie: true, // plaintext test listener
		AllowedOrigins:    []string{allowedOrigin},
		HTTPRoutes: func(mux *http.ServeMux) {
			mux.HandleFunc("POST /game/action", func(w http.ResponseWriter, _ *http.Request) {
				gameCalls++
				w.WriteHeader(http.StatusNoContent)
			})
		},
	}
	p := New(cfg)
	roles, err := ParseRoles(cfg.Mode)
	if err != nil {
		t.Fatal(err)
	}
	p.roles = roles
	p.startHTTPListener()
	if p.httpServer == nil {
		t.Fatal("startHTTPListener built no server")
	}
	t.Cleanup(func() { _ = p.httpServer.Close() })
	srv := httptest.NewServer(p.httpServer.Handler)
	t.Cleanup(srv.Close)

	post := func(path string, hdr map[string]string) int {
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: auth.DefaultHTTPOpts().CookieName, Value: "valid-session-token"})
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	refused := map[string]map[string]string{
		"cross-site":                        {"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"},
		"same-site sibling":                 {"Origin": "http://evil.localhost", "Sec-Fetch-Site": "same-site"},
		"foreign Origin, no Sec-Fetch-Site": {"Origin": "https://evil.example"},
	}
	allowed := map[string]map[string]string{
		"same-origin":        {"Origin": srv.URL, "Sec-Fetch-Site": "same-origin"},
		"own Origin":         {"Origin": srv.URL},
		"allowed origin":     {"Origin": allowedOrigin, "Sec-Fetch-Site": "cross-site"},
		"no browser headers": nil,
	}
	for name, hdr := range refused {
		if code := post("/auth/udp-key", hdr); code != http.StatusForbidden {
			t.Errorf("udp-key from %s: status %d, want 403", name, code)
		}
		before := gameCalls
		if code := post("/game/action", hdr); code != http.StatusForbidden || gameCalls != before {
			t.Errorf("game route from %s: status %d, handler ran=%v, want 403 and not run", name, code, gameCalls != before)
		}
	}
	for name, hdr := range allowed {
		if code := post("/auth/udp-key", hdr); code != http.StatusOK {
			t.Errorf("udp-key from %s: status %d, want 200", name, code)
		}
		if code := post("/game/action", hdr); code != http.StatusNoContent {
			t.Errorf("game route from %s: status %d, want 204", name, code)
		}
	}
}
