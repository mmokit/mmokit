package universe

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/mmokit/mmokit/pkg/logger"
	pkgnet "github.com/mmokit/mmokit/pkg/net"
)

// pprofGet sends GET path to base with an optional admin session cookie and
// bearer token, and returns the status, the Content-Type and the body.
func pprofGet(t *testing.T, base, path, session, bearer string) (int, string, []byte) {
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
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET %s: reading the body: %v", path, err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), body
}

// gzipMagic opens every binary pprof profile: the protobuf is gzipped.
var gzipMagic = []byte{0x1f, 0x8b}

// TestAdminPprofRequiresGrant is MOD-0.29's first exit test. The Go
// profiler is served on the coordinator's admin listener only, under the
// admin path (the session cookie is Path=/admin), behind an operator session
// holding admin.debug: 401 without a session or with only the scrape token
// (which reads /metrics and nothing else), 403 with a session lacking the
// grant (admin.diagnostics included: profiling costs CPU and dumps every
// goroutine's stack, which reading metrics does not), and real profiles with
// it. The command line is never served: --cluster-secret and --postgres-url
// can carry secrets on it. The client listener and a non-coordinator's admin
// listener serve no profiler at all, and nothing in the process registers
// one on http.DefaultServeMux, which a game's own server could expose.
func TestAdminPprofRequiresGrant(t *testing.T) {
	client, admin := startAllInOneDiagnostics(t)

	const base = "/admin/api/debug/pprof/"
	guarded := []string{base, base + "heap", base + "goroutine?debug=1", base + "profile?seconds=1", base + "trace?seconds=1"}
	for _, path := range guarded {
		if code, _, _ := pprofGet(t, admin.URL, path, "", ""); code != http.StatusUnauthorized {
			t.Errorf("admin GET %s without a session = %d, want 401", path, code)
		}
		if code, _, _ := pprofGet(t, admin.URL, path, "", testMetricsToken); code != http.StatusUnauthorized {
			t.Errorf("admin GET %s with only the scrape token = %d, want 401 (the token reads /metrics only)", path, code)
		}
		for _, s := range []string{viewerSession, diagSession} {
			if code, _, _ := pprofGet(t, admin.URL, path, s, ""); code != http.StatusForbidden {
				t.Errorf("admin GET %s with session %s (no admin.debug) = %d, want 403", path, s, code)
			}
		}
	}

	// The index lists the runtime's profiles with links relative to the
	// mount, and leaves the command line out.
	code, ctype, body := pprofGet(t, admin.URL, base, debugSession, "")
	if code != http.StatusOK || !strings.HasPrefix(ctype, "text/html") {
		t.Fatalf("admin GET %s with admin.debug = %d %q, want 200 text/html", base, code, ctype)
	}
	for _, link := range []string{"href='heap?debug=1'", "href='goroutine?debug=1'", "href='profile", "href='trace"} {
		if !bytes.Contains(body, []byte(link)) {
			t.Errorf("index has no %s link:\n%s", link, body)
		}
	}
	if bytes.Contains(body, []byte("cmdline")) {
		t.Errorf("index offers cmdline:\n%s", body)
	}

	// A named profile, binary and text; `*.*` covers admin.debug.
	code, _, body = pprofGet(t, admin.URL, base+"heap", wildcardSession, "")
	if code != http.StatusOK || !bytes.HasPrefix(body, gzipMagic) {
		t.Errorf("admin GET %sheap with *.* = %d, %d bytes (prefix % x), want 200 and a gzipped profile", base, code, len(body), body[:min(len(body), 2)])
	}
	code, ctype, body = pprofGet(t, admin.URL, base+"goroutine?debug=1", debugSession, "")
	if code != http.StatusOK || !strings.HasPrefix(ctype, "text/plain") || !bytes.Contains(body, []byte("goroutine profile:")) {
		t.Errorf("admin GET %sgoroutine?debug=1 = %d %q, want 200 and a text goroutine profile:\n%.300s", base, code, ctype, body)
	}

	// The CPU profile and the execution trace, for one second each.
	code, _, body = pprofGet(t, admin.URL, base+"profile?seconds=1", debugSession, "")
	if code != http.StatusOK || !bytes.HasPrefix(body, gzipMagic) {
		t.Errorf("admin GET %sprofile?seconds=1 = %d, %d bytes, want 200 and a gzipped CPU profile", base, code, len(body))
	}
	code, _, body = pprofGet(t, admin.URL, base+"trace?seconds=1", debugSession, "")
	if code != http.StatusOK || !bytes.HasPrefix(body, []byte("go 1.")) {
		t.Errorf("admin GET %strace?seconds=1 = %d, %d bytes (%.8q), want 200 and an execution trace", base, code, len(body), body)
	}

	// Refused, not served: the command line, an unknown profile, a duration
	// past the cap, and a delta profile this handler does not compute.
	for path, want := range map[string]int{
		base + "cmdline":               http.StatusNotFound,
		base + "no-such-profile":       http.StatusNotFound,
		base + "profile?seconds=86400": http.StatusBadRequest,
		base + "trace?seconds=abc":     http.StatusBadRequest,
		base + "heap?seconds=5":        http.StatusBadRequest,
	} {
		if code, _, _ := pprofGet(t, admin.URL, path, debugSession, ""); code != want {
			t.Errorf("admin GET %s with admin.debug = %d, want %d", path, code, want)
		}
	}

	// Not on the client listener, at either path.
	for _, path := range []string{base, base + "heap", "/debug/pprof/", "/debug/pprof/heap"} {
		if code, _, _ := pprofGet(t, client.URL, path, debugSession, testMetricsToken); code != http.StatusNotFound {
			t.Errorf("client listener GET %s = %d, want 404", path, code)
		}
	}

	// Not on a non-coordinator's admin listener: it has no session store.
	gw := New(Config{
		Mode:             "gateway",
		HTTPPort:         -1,
		AdminListen:      fmt.Sprintf("127.0.0.1:%d", freeTCPPort(t)),
		MetricsTokenFile: writeMetricsTokenFile(t),
	})
	roles, err := ParseRoles("gateway")
	if err != nil {
		t.Fatal(err)
	}
	gw.roles = roles
	if err := gw.loadMetricsToken(); err != nil {
		t.Fatal(err)
	}
	gw.startAdminHTTPListener()
	if gw.adminHTTPServer == nil {
		t.Fatal("gateway with an explicit admin listener bound none")
	}
	t.Cleanup(func() { _ = gw.adminHTTPServer.Close() })
	gwAdmin := httptest.NewServer(gw.adminHTTPServer.Handler)
	t.Cleanup(gwAdmin.Close)
	for _, path := range []string{base, base + "heap", "/debug/pprof/"} {
		if code, _, _ := pprofGet(t, gwAdmin.URL, path, debugSession, testMetricsToken); code != http.StatusNotFound {
			t.Errorf("gateway admin listener GET %s = %d, want 404", path, code)
		}
	}

	// Importing net/http/pprof registers /debug/pprof/ on DefaultServeMux,
	// unauthenticated, in every binary that links this package.
	if _, pattern := http.DefaultServeMux.Handler(httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)); pattern != "" {
		t.Errorf("http.DefaultServeMux serves /debug/pprof/ (pattern %q): something imports net/http/pprof", pattern)
	}
}

// TestRuntimeMetricsExported is MOD-0.29's second exit test. Every role's
// /metrics carries the Go runtime's GC series, read from runtime/metrics on
// each scrape: the stop-the-world pause histogram, the live and scannable
// heap, cumulative allocated bytes and completed GC cycles. They are
// process-wide and carry no label but the histogram's le.
func TestRuntimeMetricsExported(t *testing.T) {
	scrape := func(p *Process) string {
		rec := httptest.NewRecorder()
		p.MetricsHandler()(rec, httptest.NewRequest("GET", "/metrics", nil))
		return rec.Body.String()
	}
	value := func(t *testing.T, body, series string) float64 {
		t.Helper()
		for _, line := range sampleLines(body) {
			if v, ok := strings.CutPrefix(line, series+" "); ok {
				f, err := strconv.ParseFloat(v, 64)
				if err != nil {
					t.Fatalf("%s: %v", line, err)
				}
				return f
			}
		}
		t.Fatalf("scrape has no %s sample:\n%s", series, grepSamples(body, "mmokit_go_"))
		return 0
	}

	for _, mode := range []Role{RoleGateway, RoleHost, RoleCoordinator, RoleService} {
		t.Run(string(mode), func(t *testing.T) {
			p := &Process{ConnMgr: pkgnet.NewConnManager(), Log: logger.New(), roles: Roles{mode: {}}}
			runtime.GC()
			body := scrape(p)

			for family, kind := range map[string]string{
				"mmokit_go_gc_pause_seconds":        "histogram",
				"mmokit_go_heap_live_bytes":         "gauge",
				"mmokit_go_scan_heap_bytes":         "gauge",
				"mmokit_go_heap_allocs_bytes_total": "counter",
				"mmokit_go_gc_cycles_total":         "counter",
			} {
				if !strings.Contains(body, "# TYPE "+family+" "+kind+"\n") {
					t.Errorf("scrape has no %q %s family", family, kind)
				}
			}

			cycles := value(t, body, "mmokit_go_gc_cycles_total")
			if cycles < 1 {
				t.Errorf("mmokit_go_gc_cycles_total = %g after runtime.GC(), want >= 1", cycles)
			}
			for _, series := range []string{"mmokit_go_heap_live_bytes", "mmokit_go_scan_heap_bytes", "mmokit_go_heap_allocs_bytes_total"} {
				if v := value(t, body, series); v <= 0 {
					t.Errorf("%s = %g, want > 0", series, v)
				}
			}

			// The pause histogram: cumulative buckets, +Inf equal to _count,
			// at least one pause per completed cycle, a positive sum.
			count := value(t, body, "mmokit_go_gc_pause_seconds_count")
			if inf := value(t, body, `mmokit_go_gc_pause_seconds_bucket{le="+Inf"}`); inf != count {
				t.Errorf("pause +Inf bucket = %g, _count = %g, want equal", inf, count)
			}
			if count < cycles {
				t.Errorf("pause _count = %g with %g GC cycles, want at least one pause per cycle", count, cycles)
			}
			if sum := value(t, body, "mmokit_go_gc_pause_seconds_sum"); sum <= 0 {
				t.Errorf("pause _sum = %g, want > 0", sum)
			}
			prev, buckets := 0.0, 0
			for _, line := range sampleLines(body) {
				rest, ok := strings.CutPrefix(line, "mmokit_go_gc_pause_seconds_bucket{")
				if !ok {
					continue
				}
				buckets++
				_, v, _ := strings.Cut(rest, "} ")
				f, err := strconv.ParseFloat(v, 64)
				if err != nil {
					t.Fatalf("%s: %v", line, err)
				}
				if f < prev {
					t.Errorf("pause buckets are not cumulative at %s (previous %g)", line, prev)
				}
				prev = f
			}
			if buckets < 2 {
				t.Errorf("pause histogram has %d bucket(s), want bounds plus +Inf", buckets)
			}

			// Process-wide: no label but le, on any of them.
			for _, line := range grepSamples(body, "mmokit_go_") {
				if open := strings.IndexByte(line, '{'); open >= 0 && !strings.HasPrefix(line[open:], `{le="`) {
					t.Errorf("runtime series carries a label other than le: %s", line)
				}
			}

			// Counters move: another cycle raises the cycle count.
			runtime.GC()
			if after := value(t, scrape(p), "mmokit_go_gc_cycles_total"); after <= cycles {
				t.Errorf("mmokit_go_gc_cycles_total went %g -> %g across runtime.GC(), want an increase", cycles, after)
			}
		})
	}
}

// grepSamples returns the sample lines of body that start with prefix.
func grepSamples(body, prefix string) []string {
	var out []string
	for _, line := range sampleLines(body) {
		if strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return out
}
