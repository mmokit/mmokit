package admin

import (
	"net/http"
	"net/netip"
	"time"

	"github.com/mmokit/mmokit/internal/httpserve"
	"github.com/mmokit/mmokit/pkg/services/auth"
)

// Lockout protects the login endpoint from brute force. Wraps the existing
// IPRateLimiter from pkg/services/auth, parameterized for admin defaults.
type Lockout struct {
	rl *auth.IPRateLimiter
}

// NewLockout creates a Lockout that locks an IP for `window` after
// maxAttempts failures within `window`. Defaults: 5 attempts / 15 minutes.
func NewLockout(maxAttempts int, window time.Duration) *Lockout {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if window <= 0 {
		window = 15 * time.Minute
	}
	return &Lockout{rl: auth.NewIPRateLimiter(auth.IPRateLimitConfig{
		Max:     maxAttempts,
		Window:  window,
		Lockout: window, // lock for the same duration as the window
	})}
}

// Check records a login attempt from the client address addr (Server.clientIP:
// the TCP peer, or the X-Forwarded-For hop behind a trusted proxy). Pass
// success=true on a successful login to reset the address's failure counter.
// Returns (allowed, retryAfter). On allowed=false, the caller must respond 429
// with Retry-After: ceil(retryAfter.Seconds()).
func (l *Lockout) Check(addr netip.Addr, success bool) (bool, time.Duration) {
	locked, retryAfter := l.rl.CheckAndCount(addr, success)
	return !locked, retryAfter
}

// clientIP is the address an admin request is locked out, audited and logged
// under: the TCP peer, unless it is one of Config.TrustedProxies
// (--trusted-proxies), in which case the rightmost X-Forwarded-For hop that is
// not a trusted proxy (httpserve.ClientIP).
func (s *Server) clientIP(r *http.Request) netip.Addr {
	return httpserve.ClientIP(r, s.cfg.TrustedProxies)
}
