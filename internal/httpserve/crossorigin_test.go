package httpserve

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestCheckCrossOrigin pins the CSRF rule every cookie-authenticated
// listener shares (see CheckCrossOrigin).
func TestCheckCrossOrigin(t *testing.T) {
	allowed, err := ParseOrigins([]string{"https://play.example.net"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		method         string
		origin, site   string
		zero, withList bool // want allowed with the zero Origins, with allowed
	}{
		{"safe method cross-site", http.MethodGet, "https://evil.example", "cross-site", true, true},
		{"OPTIONS cross-site", http.MethodOptions, "https://evil.example", "cross-site", true, true},
		{"same-origin", http.MethodPost, "https://api.example.com", "same-origin", true, true},
		{"user navigation", http.MethodPost, "", "none", true, true},
		{"no browser headers", http.MethodPost, "", "", true, true},
		{"own host, no Sec-Fetch-Site", http.MethodPost, "https://api.example.com", "", true, true},
		{"own host, other scheme, no Sec-Fetch-Site", http.MethodPost, "http://api.example.com", "", true, true},
		{"cross-site", http.MethodPost, "https://evil.example", "cross-site", false, false},
		{"same-site sibling", http.MethodPut, "https://game.example.com", "same-site", false, false},
		{"other port, no Sec-Fetch-Site", http.MethodDelete, "https://api.example.com:8443", "", false, false},
		{"opaque origin", http.MethodPost, "null", "cross-site", false, false},
		{"opaque origin, no Sec-Fetch-Site", http.MethodPatch, "null", "", false, false},
		{"Sec-Fetch-Site without Origin", http.MethodPost, "", "cross-site", false, false},
		{"allowlisted", http.MethodPost, "https://play.example.net", "cross-site", false, true},
		{"allowlisted, default port spelled out", http.MethodPost, "https://play.example.net:443", "same-site", false, true},
		{"allowlisted, no Sec-Fetch-Site", http.MethodPost, "https://play.example.net", "", false, true},
		{"allowlist scheme mismatch", http.MethodPost, "http://play.example.net", "cross-site", false, false},
	} {
		r := httptest.NewRequest(tc.method, "https://api.example.com/auth/login", nil)
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.site != "" {
			r.Header.Set("Sec-Fetch-Site", tc.site)
		}
		if got := (Origins{}).CheckCrossOrigin(r) == nil; got != tc.zero {
			t.Errorf("%s: zero Origins allowed=%v, want %v", tc.name, got, tc.zero)
		}
		if got := allowed.CheckCrossOrigin(r) == nil; got != tc.withList {
			t.Errorf("%s: allowlist allowed=%v, want %v", tc.name, got, tc.withList)
		}
	}
}
