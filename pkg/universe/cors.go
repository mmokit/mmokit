package universe

import (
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
