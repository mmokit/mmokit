package universe

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mmokit/mmokit/internal/httpserve"
	"github.com/mmokit/mmokit/pkg/cmdsys"
)

// The Go profiler on the admin listener (MOD-0.29; endstate §9, "One admin
// plane"). It is mounted only where the operator diagnostics are, on a
// coordinator with the admin dashboard, under the admin path so the session
// cookie (Path=/admin) reaches it, and only behind an operator session
// holding debugGrant. The scrape token never reads it: the token is a
// read-only metrics credential, and a profile costs CPU and dumps every
// goroutine's stack.
//
// These handlers are written over runtime/pprof and runtime/trace instead of
// importing net/http/pprof, whose init registers /debug/pprof/ on
// http.DefaultServeMux, unauthenticated, in every binary that links it: a
// game that served DefaultServeMux anywhere would publish the profiler.
// TestAdminPprofRequiresGrant pins that nothing registers it there.
//
// Two of net/http/pprof's endpoints are left out. cmdline would serve
// os.Args, and --cluster-secret and --postgres-url can carry secrets on the
// command line. symbol symbolizes profiles that carry no symbol table, and
// the runtime's protobuf profiles carry their own. Delta profiles (?seconds=
// on a named profile) are refused: take two and compare them with
// `go tool pprof -base`.
//
// An operator fetches a profile with the session cookie, since `go tool pprof`
// sends no cookie:
//
//	curl -c jar -H 'Content-Type: application/json' -d @login.json https://host:9101/admin/api/auth/login
//	curl -b jar -o cpu.pprof 'https://host:9101/admin/api/debug/pprof/profile?seconds=30'
//	go tool pprof -http=: cpu.pprof

// debugGrant is the operator grant that reads the profiler.
const debugGrant cmdsys.Capability = "admin.debug"

// pprofPathPrefix is the profiler's mount on the admin listener.
const pprofPathPrefix = "/admin/api/debug/pprof/"

// maxPprofSeconds caps a CPU profile's or trace's duration: one request
// holds the process's single CPU profiler (or adds a tracer) that long.
const maxPprofSeconds = 120

// mountPprof registers the profiler on the admin mux, each route behind
// dash.RequireGrant(debugGrant).
func (c *Process) mountPprof(mux *http.ServeMux, dash AdminServer) {
	route := func(pattern string, h http.HandlerFunc) {
		mux.Handle("GET "+pattern, dash.RequireGrant(debugGrant, h))
	}
	route(pprofPathPrefix+"{$}", pprofIndex)
	route(pprofPathPrefix+"profile", c.pprofCPUProfile)
	route(pprofPathPrefix+"trace", c.pprofTrace)
	route(pprofPathPrefix+"{name}", c.pprofNamed)
	c.Log.Log(CatMeshCell, "admin: Go profiler mounted under %s (grant %s)", pprofPathPrefix, debugGrant)
}

// pprofIndex lists the runtime's named profiles plus the CPU profile and the
// trace, with links relative to the mount.
func pprofIndex(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	profiles := pprof.Profiles()
	slices.SortFunc(profiles, func(a, b *pprof.Profile) int { return strings.Compare(a.Name(), b.Name()) })

	var b strings.Builder
	b.WriteString("<!doctype html>\n<html><head><title>pprof</title></head><body>\n")
	b.WriteString("<p>Named profiles (debug=1 is the legacy text format; without it, the gzipped protobuf for go tool pprof):</p>\n<table>\n")
	for _, p := range profiles {
		link := url.URL{Path: p.Name(), RawQuery: "debug=1"}
		fmt.Fprintf(&b, "<tr><td>%d</td><td><a href='%s'>%s</a></td></tr>\n", p.Count(), link.String(), html.EscapeString(p.Name()))
	}
	b.WriteString("</table>\n")
	fmt.Fprintf(&b, "<p><a href='profile?seconds=30'>profile</a>: CPU profile, ?seconds=1..%d (default 30)<br>\n", maxPprofSeconds)
	fmt.Fprintf(&b, "<a href='trace?seconds=1'>trace</a>: execution trace for go tool trace, ?seconds=1..%d (default 1)<br>\n", maxPprofSeconds)
	b.WriteString("<a href='goroutine?debug=2'>full goroutine stack dump</a></p>\n</body></html>\n")
	_, _ = w.Write([]byte(b.String()))
}

// pprofNamed serves one runtime/pprof profile (heap, allocs, goroutine,
// block, mutex, threadcreate, ...). ?debug=N selects the text format; ?gc=1
// on heap collects first.
func (c *Process) pprofNamed(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	p := pprof.Lookup(name)
	if p == nil {
		http.Error(w, "unknown profile "+strconv.Quote(name), http.StatusNotFound)
		return
	}
	if r.FormValue("seconds") != "" {
		http.Error(w, "delta profiles are not served: fetch the profile twice and compare with go tool pprof -base", http.StatusBadRequest)
		return
	}
	debug, _ := strconv.Atoi(r.FormValue("debug"))
	if gc, _ := strconv.Atoi(r.FormValue("gc")); gc > 0 && name == "heap" {
		runtime.GC()
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if debug != 0 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, name))
	}
	c.logPprof(r, name, 0)
	if err := p.WriteTo(w, debug); err != nil {
		c.Log.Log(CatMeshCell, "admin: pprof %s: %v", name, err)
	}
}

// pprofCPUProfile serves a CPU profile of ?seconds (default 30).
func (c *Process) pprofCPUProfile(w http.ResponseWriter, r *http.Request) {
	sec, ok := pprofSeconds(w, r, 30)
	if !ok {
		return
	}
	c.servePprofWindow(w, r, "profile", sec, pprof.StartCPUProfile, pprof.StopCPUProfile)
}

// pprofTrace serves an execution trace of ?seconds (default 1).
func (c *Process) pprofTrace(w http.ResponseWriter, r *http.Request) {
	sec, ok := pprofSeconds(w, r, 1)
	if !ok {
		return
	}
	c.servePprofWindow(w, r, "trace", sec, trace.Start, trace.Stop)
}

// servePprofWindow streams a recording started with start into w for sec
// seconds, or until the client goes away. The write deadline is lifted past
// the window: the listener's WriteTimeout would otherwise cut a long one off.
func (c *Process) servePprofWindow(w http.ResponseWriter, r *http.Request, name string, sec int,
	start func(io.Writer) error, stop func()) {
	window := time.Duration(sec) * time.Second
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(window + httpserve.WriteTimeout))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, name))
	if err := start(w); err != nil {
		// Nothing was written: another profile or trace holds the runtime.
		w.Header().Del("Content-Disposition")
		c.Log.Log(CatMeshCell, "admin: pprof %s refused: %v", name, err)
		http.Error(w, "could not start "+name+": "+err.Error(), http.StatusInternalServerError)
		return
	}
	c.logPprof(r, name, sec)
	timer := time.NewTimer(window)
	select {
	case <-timer.C:
	case <-r.Context().Done():
		timer.Stop()
	}
	stop()
}

// pprofSeconds parses ?seconds: def when absent, else 1..maxPprofSeconds.
// Anything else answers 400.
func pprofSeconds(w http.ResponseWriter, r *http.Request, def int) (int, bool) {
	v := r.FormValue("seconds")
	if v == "" {
		return def, true
	}
	sec, err := strconv.Atoi(v)
	if err != nil || sec < 1 || sec > maxPprofSeconds {
		http.Error(w, fmt.Sprintf("seconds must be an integer from 1 to %d", maxPprofSeconds), http.StatusBadRequest)
		return 0, false
	}
	return sec, true
}

// logPprof records a served profile: rare, operator-initiated, and a CPU
// profile or trace costs the process while it runs.
func (c *Process) logPprof(r *http.Request, name string, sec int) {
	ip := httpserve.ClientIP(r, c.cfg.TrustedProxies)
	if sec > 0 {
		c.Log.Log(CatMeshCell, "admin: pprof %s for %ds requested ip=%s", name, sec, ip)
		return
	}
	c.Log.Log(CatMeshCell, "admin: pprof %s served ip=%s", name, ip)
}
