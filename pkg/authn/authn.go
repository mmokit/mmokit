// Package authn is the core's player-session seam. The gateway resolves the
// session cookie a client presents at the WebSocket upgrade and on
// POST /auth/udp-key through Config.AuthResolver; it knows the Resolver
// interface and the cookie name, nothing else. The optional ext/auth module
// implements Resolver and installs it, so a game without player accounts
// links no password hashing, session store or SQL driver.
package authn

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// DefaultCookieName is the player session cookie's name when
// Config.AuthCookieName is empty.
const DefaultCookieName = "mmokit-session"

// ResolvedSession is the result of a successful Resolve call.
type ResolvedSession struct {
	UserID    uuid.UUID
	Username  string
	ExpiresAt time.Time
}

// Resolver validates a session token. The gateway uses it on WS upgrade
// (Config.AuthResolver) and when issuing a UDP session key (POST /auth/udp-key).
type Resolver interface {
	Resolve(ctx context.Context, token string) (*ResolvedSession, error)
}

// ErrTokenInvalid is returned when the token is unknown / revoked /
// expired. Callers should clear the cookie and treat the connection as
// unauthenticated.
var ErrTokenInvalid = errors.New("auth: token invalid")
