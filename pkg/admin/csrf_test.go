package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/mmokit/mmokit/pkg/persist/persisttest"
)

// TestStateChangingRequestRequiresOrigin is MOD-0.16's exit test for the
// admin plane (fix 17, WS-002/4 (a)): no admin route checked where a
// cookie-authenticated request came from, so any page the operator's browser
// opened could drive the admin API with the operator's session. SameSite=Strict
// does not close that: a page on a sibling origin of the same site (another
// port, another subdomain) is same-site, and the browser sends a Strict cookie
// with its requests.
//
// Every state-changing admin request (an unsafe method) must now come from the
// dashboard's own origin. A browser marks that with Sec-Fetch-Site:
// same-origin, or, without Sec-Fetch-Site, an Origin whose host is the
// request's Host. A request carrying neither header is not a browser request
// (curl, a script) and is not a CSRF vector; it is allowed. Anything else
// answers 403 before the handler runs. Safe methods are not checked.
func TestStateChangingRequestRequiresOrigin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := persisttest.NewAdminOperatorRepoMock()
	seedOperator(t, repo, "root", "root-password-1", []string{"*.*"})
	ts := bootstrapTestServer(t, repo, "")
	base := ts.URL + "/admin/api"
	host := mustHost(t, ts.URL)

	// Signed in without browser headers: a non-browser client is allowed.
	root := loginClient(t, base, jarClient(t, ts), "root", "root-password-1")

	refused := []struct {
		name string
		hdr  map[string]string
	}{
		{"cross-site", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}},
		// The case SameSite=Strict lets through: same site, other origin.
		{"same-site sibling", map[string]string{"Origin": "https://game." + host, "Sec-Fetch-Site": "same-site"}},
		// A browser that predates Sec-Fetch-Site still sends Origin.
		{"foreign Origin, no Sec-Fetch-Site", map[string]string{"Origin": "https://evil.example"}},
		{"opaque origin", map[string]string{"Origin": "null", "Sec-Fetch-Site": "cross-site"}},
	}
	allowed := []struct {
		name string
		hdr  map[string]string
	}{
		{"same-origin", map[string]string{"Origin": ts.URL, "Sec-Fetch-Site": "same-origin"}},
		{"own Origin, no Sec-Fetch-Site", map[string]string{"Origin": ts.URL}},
		{"no browser headers", nil},
	}

	// Each state-changing route, with a check that its effect did not happen.
	type route struct {
		name   string
		method string
		path   string
		body   func(i int) any
		jar    bool // send root's session cookie
		// applied reports whether request i took effect.
		applied func(i int) bool
	}
	routes := []route{
		{
			name: "login", method: http.MethodPost, path: "/auth/login",
			body: func(int) any { return map[string]string{"username": "root", "password": "root-password-1"} },
			// A refused login sets no cookie; checked by the status alone.
		},
		{
			name: "command invoke", method: http.MethodPost, path: "/commands/admin.operator.create", jar: true,
			body: func(i int) any {
				return map[string]any{"username": "planted" + string(rune('a'+i)), "password": "planted-password-1"}
			},
			applied: func(i int) bool {
				_, err := repo.GetByUsername(ctx, "planted"+string(rune('a'+i)))
				return err == nil
			},
		},
		{
			name: "log toggle", method: http.MethodPost, path: "/logs/categories/admin", jar: true,
			body: func(int) any { return map[string]bool{"enabled": true} },
		},
	}

	for _, rt := range routes {
		for i, tc := range refused {
			code, body := sendWithHeaders(t, root, rt.method, base+rt.path, rt.body(i), tc.hdr, rt.jar)
			if code != http.StatusForbidden {
				t.Errorf("%s from %s: status %d %v, want 403", rt.name, tc.name, code, body)
			}
			if rt.applied != nil && rt.applied(i) {
				t.Errorf("%s from %s: the refused request took effect", rt.name, tc.name)
			}
		}
		for j, tc := range allowed {
			i := len(refused) + j
			code, body := sendWithHeaders(t, root, rt.method, base+rt.path, rt.body(i), tc.hdr, rt.jar)
			if code == http.StatusForbidden {
				t.Errorf("%s from %s: status 403 %v, want it allowed", rt.name, tc.name, body)
			}
			if rt.applied != nil && !rt.applied(i) {
				t.Errorf("%s from %s: allowed request did not take effect (status %d %v)", rt.name, tc.name, code, body)
			}
		}
	}

	// Logout last: a refused logout leaves the session working.
	for _, tc := range refused {
		if code, _ := sendWithHeaders(t, root, http.MethodPost, base+"/auth/logout", nil, tc.hdr, true); code != http.StatusForbidden {
			t.Errorf("logout from %s: status %d, want 403", tc.name, code)
		}
		if code := sessionStatus(t, base, root); code != http.StatusOK {
			t.Fatalf("logout from %s ended the session: GET /auth/session = %d", tc.name, code)
		}
	}

	// A safe method is never refused: reads carry no CSRF risk.
	cross := refused[0].hdr
	if code, body := sendWithHeaders(t, root, http.MethodGet, base+"/auth/session", nil, cross, true); code != http.StatusOK {
		t.Errorf("GET /auth/session cross-site: status %d %v, want 200", code, body)
	}
}

// sendWithHeaders sends one JSON request with hdr set. Without jar the
// request carries no cookie.
func sendWithHeaders(t *testing.T, c *http.Client, method, url string, body any, hdr map[string]string, jar bool) (int, map[string]any) {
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
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	client := c
	if !jar {
		client = &http.Client{Transport: c.Transport, Timeout: c.Timeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func mustHost(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Hostname()
}
