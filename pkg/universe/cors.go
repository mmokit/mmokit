package universe

import (
	"encoding/json"
	"net/http"

	"github.com/mmokit/mmokit/internal/httpserve"
)

// corsMiddleware wraps next with credentialed-CORS handling for the
// gateway HTTP listener. allowed is the process's one origin allowlist
// (--allowed-origins); the WebSocket origin check reads the same list.
//
// For an allowlisted Origin the middleware echoes it in
// Access-Control-Allow-Origin (echo, not "*", is required alongside
// Access-Control-Allow-Credentials: true) and answers OPTIONS preflight
// with 204. Requests from non-allowlisted origins are passed through
// untouched (the browser blocks the response, but server logic still runs
// for same-origin/non-browser callers). When the allowlist is empty the
// inner handler is returned verbatim — zero overhead on the dev path.
func corsMiddleware(allowed httpserve.Origins, next http.Handler) http.Handler {
	if allowed.Empty() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if allowed.Allows(origin) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Add("Vary", "Origin")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Content-Type")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// crossOriginGuard is the CSRF check for the gateway's client listener. It
// refuses, with 403 and before any handler runs, a state-changing request a
// browser sent from a page that is neither this origin nor in
// --allowed-origins (httpserve.Origins.CheckCrossOrigin). It covers every
// cookie-authenticated route the listener serves: POST /auth/udp-key, which
// mints a UDP key from the session cookie, the auth service's /auth/* routes
// (which apply the same check themselves, for any mux they are mounted on),
// and game routes from Config.HTTPRoutes. Non-browser clients, which send
// neither Origin nor Sec-Fetch-Site, are unaffected, and safe methods (the
// WebSocket upgrade, CORS preflight) are never checked.
func (c *Process) crossOriginGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := c.allowedOrigins.CheckCrossOrigin(r); err != nil {
			c.Log.Log(CatNetConn, "http: %s %s: cross-origin request refused (origin=%q sec-fetch-site=%q ip=%s)",
				r.Method, r.URL.Path, r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site"),
				httpserve.ClientIP(r, c.cfg.TrustedProxies))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		next.ServeHTTP(w, r)
	})
}
