package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

// Behind a trusted proxy the admin login lockout and audit key on the client
// the proxy forwarded for, so one client's failures lock out that client, not
// every operator behind the proxy, and a client cannot dodge the lockout by
// writing its own X-Forwarded-For hop.
func TestLoginLockoutKeysOnClientBehindTrustedProxy(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}

	login := func(xff string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(loginRequest{Username: "josh", Password: "wrong"})
		r := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", bytes.NewReader(body))
		r.RemoteAddr = "10.0.0.2:4000"
		r.Header.Set("X-Forwarded-For", xff)
		w := httptest.NewRecorder()
		s.handleLogin(w, r)
		return w
	}
	// Five failures lock the client; each forges a different leftmost hop.
	for i, spoof := range []string{"1.1.1.1", "2.2.2.2", "3.3.3.3", "4.4.4.4", "5.5.5.5"} {
		if w := login(spoof + ", 198.51.100.7"); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status %d, want 401", i+1, w.Code)
		}
	}
	if w := login("9.9.9.9, 198.51.100.7"); w.Code != http.StatusTooManyRequests {
		t.Errorf("sixth attempt from the locked client: status %d, want 429", w.Code)
	}
	if w := login("198.51.100.8"); w.Code != http.StatusUnauthorized {
		t.Errorf("another client behind the same proxy: status %d, want 401 (not locked)", w.Code)
	}
	if got := s.audit.Recent(1); len(got) != 1 || got[0].IP != "198.51.100.8" {
		t.Errorf("audit IP = %+v, want 198.51.100.8", got)
	}
}
