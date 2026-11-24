package universe

import (
	"context"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestAllowedOriginsGovernsCORSAndWebSocket pins endstate §9 "one origin
// allowlist serves CORS, WebSocket and WebTransport": one operator flag,
// --allowed-origins, decides both whether the gateway answers a credentialed
// CORS request and whether it accepts a browser WebSocket upgrade, and the two
// decisions agree for every Origin.
//
// It drives the operator surface (BindFlags + the command line) and the real
// client HTTP handler startHTTPListener builds, so a second list or a second
// matcher anywhere on that path fails it.
func TestAllowedOriginsGovernsCORSAndWebSocket(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	origCmd := flag.CommandLine
	flag.CommandLine = fs
	defer func() { flag.CommandLine = origCmd }()

	cfg := Config{Mode: "gateway", HTTPPort: freeTCPPort(t), AllowUnfingerprintedClients: true}
	cfg.BindFlags()

	// One allowlist: no flag other than --allowed-origins may configure
	// origins (the CORS and WebSocket flags it replaced, or any new one).
	fs.VisitAll(func(f *flag.Flag) {
		if strings.Contains(f.Name, "origin") && f.Name != "allowed-origins" {
			t.Errorf("--%s is registered beside --allowed-origins: CORS and WebSocket origins are separate allowlists", f.Name)
		}
	})
	if fs.Lookup("allowed-origins") == nil {
		t.Fatal("--allowed-origins is not registered")
	}

	// A wildcard or a scheme-less host is not an origin: CORS cannot echo it
	// and WebSocket would match it as a glob. Both are refused at startup.
	for _, bad := range []string{"*", "localhost:5174", "https://*.example.com", "https://play.example.com/path"} {
		probe := flag.NewFlagSet("probe", flag.ContinueOnError)
		probe.SetOutput(io.Discard)
		flag.CommandLine = probe
		var c Config
		c.BindFlags()
		if err := probe.Parse([]string{"--allowed-origins=" + bad}); err == nil {
			t.Errorf("--allowed-origins=%q parsed; want a startup error", bad)
		}
		flag.CommandLine = fs
	}

	if err := fs.Parse([]string{"--allowed-origins=http://localhost:5174, HTTPS://Play.Example.com:443, http://[::1]:5174"}); err != nil {
		t.Fatalf("parse: %v", err)
	}

	p := New(cfg)
	// Build would also stand up cells and the mesh; the listener needs only
	// the gateway role.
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

	cases := []struct {
		origin string
		want   bool
	}{
		{"http://localhost:5174", true},
		{"https://play.example.com", true}, // listed as HTTPS://Play.Example.com:443
		{"http://[::1]:5174", true},        // brackets are not a glob character class
		{"http://[::2]:5174", false},
		{"http://localhost:5173", false},   // another port
		{"https://localhost:5174", false},  // another scheme
		{"http://play.example.com", false}, // another scheme
		{"https://evil.example.com", false},
		{"null", false},
	}
	for _, tc := range cases {
		cors := corsAllows(t, srv.URL, tc.origin)
		ws := wsAllows(t, srv.URL, tc.origin)
		if cors != ws {
			t.Errorf("Origin %q: CORS allows=%v but WebSocket allows=%v; one allowlist must govern both", tc.origin, cors, ws)
		}
		if cors != tc.want {
			t.Errorf("Origin %q: CORS allows=%v, want %v", tc.origin, cors, tc.want)
		}
		if ws != tc.want {
			t.Errorf("Origin %q: WebSocket allows=%v, want %v", tc.origin, ws, tc.want)
		}
	}
}

// corsAllows reports whether a credentialed CORS preflight from origin is
// granted.
func corsAllows(t *testing.T, base, origin string) bool {
	t.Helper()
	req, err := http.NewRequest(http.MethodOptions, base+"/auth/login", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", origin)
	req.Header.Set("Access-Control-Request-Method", "POST")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("preflight %q: %v", origin, err)
	}
	_ = resp.Body.Close()
	return resp.Header.Get("Access-Control-Allow-Origin") == origin &&
		resp.Header.Get("Access-Control-Allow-Credentials") == "true"
}

// wsAllows reports whether a browser WebSocket upgrade from origin is accepted.
func wsAllows(t *testing.T, base, origin string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{origin}},
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusForbidden {
			return false
		}
		t.Fatalf("WebSocket dial with Origin %q: %v", origin, err)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
	return true
}

// freeTCPPort returns a loopback port that was free a moment ago, for a
// listener the test never dials (startHTTPListener binds HTTPPort itself).
func freeTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
