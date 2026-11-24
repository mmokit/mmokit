package auth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/mmokit/mmokit/internal/httpserve"
)

// TestHTTPClientIP_RightmostUntrustedHop pins endstate §9 "client IP is taken
// from the rightmost trusted-proxy X-Forwarded-For hop" on the path that
// consumes it: the IP an /auth/login attempt is rate-limited and audited
// under. The leftmost X-Forwarded-For hop is whatever the client wrote, so
// trusting it let one client rotate past the per-IP limit and forge the
// audit trail (evidence §7 hole #10).
func TestHTTPClientIP_RightmostUntrustedHop(t *testing.T) {
	trusted, err := httpserve.ParseTrustedProxies("10.0.0.0/8, 2001:db8:ffff::/48, 192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		trusted []netip.Prefix
		peer    string
		xff     []string // one entry per X-Forwarded-For header line
		want    string
	}{
		{"untrusted peer: header ignored", trusted, "203.0.113.5:4000", []string{"198.51.100.7"}, "203.0.113.5"},
		{"no proxies trusted: header ignored", nil, "10.0.0.2:4000", []string{"198.51.100.7"}, "10.0.0.2"},
		{"rightmost hop, not the client-written leftmost", trusted, "10.0.0.2:4000", []string{"6.6.6.6, 198.51.100.7"}, "198.51.100.7"},
		{"trusted hops skipped", trusted, "10.0.0.2:4000", []string{"6.6.6.6, 198.51.100.7, 10.0.0.3"}, "198.51.100.7"},
		{"header lines concatenated in order", trusted, "10.0.0.2:4000", []string{"6.6.6.6", "198.51.100.7 ,10.0.0.3"}, "198.51.100.7"},
		{"every hop trusted: leftmost", trusted, "10.0.0.2:4000", []string{"10.1.1.1, 10.0.0.3"}, "10.1.1.1"},
		{"trusted peer, no header", trusted, "10.0.0.2:4000", nil, "10.0.0.2"},
		{"bare-IP entry trusts that host", trusted, "192.0.2.10:4000", []string{"198.51.100.9"}, "198.51.100.9"},
		{"bare-IP entry trusts only that host", trusted, "192.0.2.11:4000", []string{"198.51.100.9"}, "192.0.2.11"},
		{"IPv6 peer and bracketed hop with port", trusted, "[2001:db8:ffff::1]:443", []string{"6.6.6.6, [2001:db8:1::7]:5555"}, "2001:db8:1::7"},
		{"hop with a zone", trusted, "10.0.0.2:4000", []string{"fe80::1%eth0"}, "fe80::1"},
		{"hop with a port", trusted, "10.0.0.2:4000", []string{"198.51.100.7:5555"}, "198.51.100.7"},
		{"IPv4-mapped peer", trusted, "[::ffff:10.0.0.2]:4000", []string{"198.51.100.7"}, "198.51.100.7"},
		{"unparseable hop: nearest trusted address", trusted, "10.0.0.2:4000", []string{"198.51.100.7, unknown"}, "10.0.0.2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, repo, mux, _ := newHTTPTestService(t, func(o *ServiceOpts) { o.TrustedProxies = tc.trusted })
			body, _ := json.Marshal(loginRequestJSON{Username: "ghost", Password: "hunter22"})
			req := httptest.NewRequest(http.MethodPost, "/auth/login", bytes.NewReader(body))
			req.RemoteAddr = tc.peer
			for _, line := range tc.xff {
				req.Header.Add("X-Forwarded-For", line)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("login status = %d, want 400; body=%s", w.Code, w.Body.String())
			}
			repo.mu.Lock()
			defer repo.mu.Unlock()
			if len(repo.audit) == 0 {
				t.Fatal("login failure wrote no audit row")
			}
			got := repo.audit[len(repo.audit)-1].IPAddr
			if got.String() != tc.want {
				t.Errorf("client IP = %s, want %s (peer %s, X-Forwarded-For %q)", got, tc.want, tc.peer, tc.xff)
			}
		})
	}
}
