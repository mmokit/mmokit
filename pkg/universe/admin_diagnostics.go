package universe

import (
	"crypto/sha256"
	"crypto/subtle"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mmokit/mmokit/internal/httpserve"
	"github.com/mmokit/mmokit/pkg/cmdsys"
	pkgnet "github.com/mmokit/mmokit/pkg/net"
)

// The admin listener is the process's one diagnostics plane (endstate §9,
// "One admin plane"); the client listener serves none of it.
//
//   - GET /metrics, at the root so Prometheus's default metrics_path works:
//     the scrape token (--metrics-token-file) or, where the dashboard is
//     mounted, an operator session holding diagnosticsGrant. Neither
//     configured answers 401: closed, never open.
//   - The operator diagnostics, under the admin path so the session cookie
//     (Path=/admin) reaches them: the command catalog, the topology commit
//     log, per-connection write stats and the probe heartbeat. An operator
//     session with diagnosticsGrant only; they exist only where the admin
//     dashboard is mounted (a coordinator with Config.Admin enabled).
//
// A process without the coordinator role has no operator session store, so
// its admin listener, when one is bound at all (adminListenAddr), serves
// /metrics and nothing else.

// defaultAdminListen is BindFlags' default for --admin-listen. Only a
// coordinator binds it unasked; see adminListenAddr.
const defaultAdminListen = ":9101"

// diagnosticsGrant is the operator grant that reads the diagnostics.
const diagnosticsGrant cmdsys.Capability = "admin.diagnostics"

// minMetricsTokenBytes is the shortest scrape token accepted. A 16-byte
// floor keeps a guessable word out; `openssl rand -hex 32` gives 64.
const minMetricsTokenBytes = 16

// The operator diagnostics' routes on the admin listener.
const (
	diagPathPrefix    = "/admin/api/diag/"
	diagCommandsPath  = diagPathPrefix + "commands"
	diagEventsPath    = diagPathPrefix + "events"
	diagConnStatsPath = diagPathPrefix + "conn-stats"
	diagProbeWSPath   = diagPathPrefix + "probe-ws"
)

// adminListenAddr returns the address this process's admin listener binds,
// or "" when it binds none.
//
// A coordinator binds Config.AdminListen whatever its source. Any other role
// binds it only when it was chosen, never from BindFlags' default: the
// distributed dev recipes run several processes on one machine, and every one
// of them would otherwise race for :9101. A value counts as chosen when
// --admin-listen was named on the command line, when the program never bound
// the engine flags (a Config built in code), or when a program preset a
// non-default Config.AdminListen before BindFlags (it becomes the flag's
// default). A preset equal to the engine default cannot be told apart from
// it; such a program passes the flag instead.
func (c *Process) adminListenAddr() string {
	addr := c.cfg.AdminListen
	if addr == "" || c.roles.Has(RoleCoordinator) {
		return addr
	}
	if adminListenFromFlagDefault(addr) {
		c.Log.Log(CatMeshCell, "admin-http: not binding the default %s on roles=%s; pass --admin-listen to serve /metrics from this process", addr, c.roles)
		return ""
	}
	return addr
}

// adminListenFromFlagDefault reports whether addr is BindFlags' engine
// default rather than a value someone chose. flag.Visit walks only the flags
// set on the command line; flag.Lookup is nil when BindFlags never ran.
func adminListenFromFlagDefault(addr string) bool {
	f := flag.Lookup("admin-listen")
	if f == nil || f.DefValue != defaultAdminListen || addr != defaultAdminListen {
		return false
	}
	named := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "admin-listen" {
			named = true
		}
	})
	return !named
}

// loadMetricsToken reads Config.MetricsTokenFile once. Build calls it and
// panics on the error, before anything binds; startAdminHTTPListener's
// "listening" line reports whether a token is configured (Build runs this
// before log categories are enabled, so a line here would be dropped). The token is kept only as its
// SHA-256, so the comparison in metricsTokenMatches is constant-time over a
// fixed length and leaks neither the token nor its length.
func (c *Process) loadMetricsToken() error {
	path := c.cfg.MetricsTokenFile
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("--metrics-token-file: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if len(token) < minMetricsTokenBytes {
		return fmt.Errorf("--metrics-token-file %s: the token is %d bytes after trimming whitespace, want at least %d (generate one with `openssl rand -hex 32`)",
			path, len(token), minMetricsTokenBytes)
	}
	sum := sha256.Sum256([]byte(token))
	c.metricsToken = &sum
	return nil
}

// metricsTokenMatches reports whether presented is the configured scrape
// token. False when none is configured.
func (c *Process) metricsTokenMatches(presented string) bool {
	if c.metricsToken == nil || presented == "" {
		return false
	}
	sum := sha256.Sum256([]byte(presented))
	return subtle.ConstantTimeCompare(sum[:], c.metricsToken[:]) == 1
}

// bearerToken returns the credentials of an "Authorization: Bearer" header.
// ok is false when the request carries no Authorization header; a header in
// another scheme returns ok with an empty token, which matches nothing. The
// scheme is case-insensitive (RFC 9110 §11.1).
func bearerToken(r *http.Request) (token string, ok bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false
	}
	scheme, cred, _ := strings.Cut(h, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", true
	}
	return strings.TrimSpace(cred), true
}

// metricsAuth guards /metrics. A request that presents an Authorization
// header is decided by the scrape token alone. Without one, it needs an
// operator session holding diagnosticsGrant, which only a mounted dashboard
// (dash non-nil) can check. Everything else answers 401.
func (c *Process) metricsAuth(dash AdminServer, next http.Handler) http.Handler {
	var session http.Handler
	if dash != nil {
		session = dash.RequireGrant(diagnosticsGrant, next)
	}
	refusals := &refusalLog{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token, ok := bearerToken(r); ok {
			if c.metricsTokenMatches(token) {
				next.ServeHTTP(w, r)
				return
			}
			c.refuseMetrics(w, r, refusals, "bad bearer token")
			return
		}
		if session != nil {
			session.ServeHTTP(w, r)
			return
		}
		c.refuseMetrics(w, r, refusals, "no credential")
	})
}

// refuseMetrics answers 401 with a Bearer challenge and logs the refusal,
// at most once a minute with the count since the last line: a scraper with
// a stale token, or a scanner, refuses every few seconds.
func (c *Process) refuseMetrics(w http.ResponseWriter, r *http.Request, l *refusalLog, reason string) {
	if n, ok := l.note(time.Now()); ok {
		c.Log.Log(CatMeshCell, "admin-http: /metrics refused ip=%s reason=%s (%d refusal(s) in the last minute)",
			httpserve.ClientIP(r, c.cfg.TrustedProxies), reason, n)
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// refusalLog rate-limits a refusal log line to one a minute.
type refusalLog struct {
	mu     sync.Mutex
	last   time.Time
	counts int
}

// note counts one refusal and reports whether to log now, with the number
// of refusals the line covers.
func (l *refusalLog) note(now time.Time) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counts++
	if !l.last.IsZero() && now.Sub(l.last) < time.Minute {
		return 0, false
	}
	n := l.counts
	l.last, l.counts = now, 0
	return n, true
}

// mountDiagnostics registers the operator diagnostics on the admin mux,
// each behind dash.RequireGrant(diagnosticsGrant). conn-stats reads this
// process's ConnManager, which only a gateway-bearing process fills.
func (c *Process) mountDiagnostics(mux *http.ServeMux, dash AdminServer) {
	diag := func(pattern string, h http.Handler) { mux.Handle(pattern, dash.RequireGrant(diagnosticsGrant, h)) }
	diag(diagCommandsPath, handleCommandList(c.registry))
	diag(diagCommandsPath+"/", handleCommandDescribe(c.registry, diagCommandsPath+"/"))
	diag(diagEventsPath, handleCommitLogEvents(c.commitLog))
	if c.ConnMgr != nil {
		diag(diagConnStatsPath, http.HandlerFunc(c.ConnMgr.HandleConnStats))
	}
	diag(diagProbeWSPath, http.HandlerFunc(pkgnet.HandleProbeWS))
	c.Log.Log(CatMeshCell, "admin: diagnostics mounted under %s (grant %s)", diagPathPrefix, diagnosticsGrant)
}
