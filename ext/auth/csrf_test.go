package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/service"
)

// TestStateChangingRequestRequiresOrigin is MOD-0.16's exit test for the
// player auth endpoints (fix 17, WS-002/4 (a)): nothing checked where a
// cookie-authenticated /auth/* request came from. With --allowed-origins set
// the session cookie is SameSite=None, so any site could log the player out,
// change their password with a guessed current one, or log them into an
// attacker's account (login CSRF); with SameSite=Strict a sibling origin of the
// same site still could.
//
// Every unsafe /auth/* request must come from the page's own origin
// (Sec-Fetch-Site: same-origin, or an Origin whose host is the request's Host),
// from an --allowed-origins origin, or from a non-browser client that sends no
// Origin and no Sec-Fetch-Site (the C# SDK, the Go bots). Anything else
// answers 403 before the handler runs.
func TestStateChangingRequestRequiresOrigin(t *testing.T) {
	const allowedOrigin = "https://play.example.net"
	_, _, mux, opts := newHTTPTestService(t, func(o *ServiceOpts) {
		o.AllowedOrigins = []string{allowedOrigin}
	})

	post := func(path string, body any, c *http.Cookie, hdr map[string]string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		if c != nil {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	get := func(path string, c *http.Cookie, hdr map[string]string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		req.AddCookie(c)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}

	// Registered with no browser headers, as the C# SDK and Go bots do.
	regW := post("/auth/register", registerRequestJSON{Username: "victim", Password: "hunter22"}, nil, nil)
	victim := authCookie(regW, opts)
	if regW.Code != http.StatusOK || victim == nil {
		t.Fatalf("register without browser headers: status %d body %s", regW.Code, regW.Body.String())
	}

	// httptest.NewRequest targets Host example.com.
	refused := []struct {
		name string
		hdr  map[string]string
	}{
		{"cross-site", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}},
		{"same-site sibling", map[string]string{"Origin": "https://evil.example.com", "Sec-Fetch-Site": "same-site"}},
		{"foreign Origin, no Sec-Fetch-Site", map[string]string{"Origin": "https://evil.example"}},
		{"opaque origin", map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}},
	}
	allowed := []struct {
		name string
		hdr  map[string]string
	}{
		{"same-origin", map[string]string{"Origin": "http://example.com", "Sec-Fetch-Site": "same-origin"}},
		{"own Origin, no Sec-Fetch-Site", map[string]string{"Origin": "http://example.com"}},
		{"allowed origin", map[string]string{"Origin": allowedOrigin, "Sec-Fetch-Site": "cross-site"}},
		{"allowed origin, no Sec-Fetch-Site", map[string]string{"Origin": allowedOrigin}},
		{"no browser headers", nil},
	}

	for _, tc := range refused {
		// Login CSRF: a forged login would sign the victim's browser into
		// the attacker's account.
		if w := post("/auth/login", loginRequestJSON{Username: "victim", Password: "hunter22"}, nil, tc.hdr); w.Code != http.StatusForbidden || authCookie(w, opts) != nil {
			t.Errorf("login from %s: status %d cookie %v, want 403 and no cookie", tc.name, w.Code, authCookie(w, opts))
		}
		if w := post("/auth/register", registerRequestJSON{Username: "planted", Password: "hunter22"}, nil, tc.hdr); w.Code != http.StatusForbidden || authCookie(w, opts) != nil {
			t.Errorf("register from %s: status %d cookie %v, want 403 and no cookie", tc.name, w.Code, authCookie(w, opts))
		}
		if w := post("/auth/refresh", struct{}{}, victim, tc.hdr); w.Code != http.StatusForbidden || authCookie(w, opts) != nil {
			t.Errorf("refresh from %s: status %d, want 403 and no cookie", tc.name, w.Code)
		}
		if w := post("/auth/change-password", changePasswordRequestJSON{CurrentPassword: "hunter22", NewPassword: "pwned-password"}, victim, tc.hdr); w.Code != http.StatusForbidden {
			t.Errorf("change-password from %s: status %d, want 403", tc.name, w.Code)
		}
		if w := post("/auth/logout", struct{}{}, victim, tc.hdr); w.Code != http.StatusForbidden {
			t.Errorf("logout from %s: status %d, want 403", tc.name, w.Code)
		}
		// None of it took effect: the session lives and the password is
		// unchanged.
		if code := get("/auth/me", victim, nil); code != http.StatusOK {
			t.Fatalf("after refused requests from %s: GET /auth/me = %d, want 200", tc.name, code)
		}
	}
	if w := post("/auth/login", loginRequestJSON{Username: "planted", Password: "hunter22"}, nil, nil); w.Code == http.StatusOK {
		t.Errorf("a refused register created the account")
	}
	if w := post("/auth/login", loginRequestJSON{Username: "victim", Password: "hunter22"}, nil, nil); w.Code != http.StatusOK {
		t.Errorf("a refused change-password changed the password: login with the old one = %d", w.Code)
	}

	for _, tc := range allowed {
		w := post("/auth/login", loginRequestJSON{Username: "victim", Password: "hunter22"}, nil, tc.hdr)
		c := authCookie(w, opts)
		if w.Code != http.StatusOK || c == nil {
			t.Errorf("login from %s: status %d body %s, want 200 with a cookie", tc.name, w.Code, w.Body.String())
			continue
		}
		if w := post("/auth/refresh", struct{}{}, c, tc.hdr); w.Code != http.StatusOK {
			t.Errorf("refresh from %s: status %d, want 200", tc.name, w.Code)
		}
		if w := post("/auth/logout", struct{}{}, c, tc.hdr); w.Code != http.StatusOK {
			t.Errorf("logout from %s: status %d, want 200", tc.name, w.Code)
		}
	}

	// A safe method is never refused.
	if code := get("/auth/me", victim, refused[0].hdr); code != http.StatusOK {
		t.Errorf("GET /auth/me cross-site: status %d, want 200", code)
	}
}

// TestInitRefusesInvalidAllowedOrigins: an entry that is not an exact origin
// fails Init rather than silently narrowing or widening the check.
func TestInitRefusesInvalidAllowedOrigins(t *testing.T) {
	opts := DefaultServiceOpts()
	opts.Repository = newInMemRepo()
	opts.AllowedOrigins = []string{"https://*.example.com"}
	s := newService(&service.Context{
		KindName: "auth", InstanceID: "test-0",
		Logger: logger.New(), Roles: map[string]struct{}{"service": {}},
	}, opts).(*Service)
	if err := s.Init(s.ctx); err == nil {
		_ = s.Shutdown(context.Background())
		t.Fatal("Init accepted AllowedOrigins entry https://*.example.com")
	}
}
