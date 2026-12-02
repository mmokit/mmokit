// Package authn is the core's player-session seam. The gateway resolves the
// session cookie a client presents at the WebSocket upgrade and on
// POST /auth/udp-key through Config.AuthResolver, and closes the connections
// of a session the resolver's owner revokes (SessionsRevokedEvent); it knows
// the Resolver interface, the cookie name and that event, nothing else. The optional ext/auth module
// implements Resolver and installs it, so a game without player accounts
// links no password hashing, session store or SQL driver.
package authn

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/mmokit/mmokit/pkg/service"
)

// DefaultCookieName is the player session cookie's name when
// Config.AuthCookieName is empty.
const DefaultCookieName = "mmokit-session"

// ResolvedSession is the result of a successful Resolve call.
type ResolvedSession struct {
	UserID    uuid.UUID
	Username  string
	ExpiresAt time.Time
	// SessionID identifies the login session, opaquely: the value a
	// SessionsRevokedEvent names when the session is revoked. ext/auth uses
	// the SHA-256 of the token, its store's key, so the event carries no
	// token. Empty when the resolver does not support
	// revocation; such a connection is never closed by one.
	SessionID []byte
}

// Resolver validates a session token. The gateway uses it on WS upgrade
// (Config.AuthResolver) and when issuing a UDP session key (POST /auth/udp-key).
//
// clientIP is the client's address as the gateway derives it behind its
// trusted proxies (httpserve.ClientIP); the zero Addr when unknown. An
// implementation may throttle an address that fails too many checks: it then
// returns ErrRateLimited without looking the token up.
type Resolver interface {
	Resolve(ctx context.Context, token string, clientIP netip.Addr) (*ResolvedSession, error)
}

// ErrTokenInvalid is returned when the token is unknown / revoked /
// expired. Callers should clear the cookie and treat the connection as
// unauthenticated.
var ErrTokenInvalid = errors.New("auth: token invalid")

// ErrRateLimited is returned, without the token being looked up, while the
// client's address has failed too many session checks. It says nothing about
// the token: callers treat the connection as unauthenticated but must not
// clear the cookie, which may be valid.
var ErrRateLimited = errors.New("auth: too many failed session checks from this address")

func init() { service.RegisterWireEvent[SessionsRevokedEvent]() }

// SessionsRevokedEvent announces that sessions of one user were revoked:
// one session (logout), or every session but one (a password change keeps
// the fresh session it issues). The auth service publishes it on the
// services bus; it is wire-eligible, so it also reaches every gateway in
// another process that this process holds a MeshData link to. Each gateway
// closes the live connections bound to a covered session and drops the UDP
// keys drawn with one. Delivery is best effort: a gateway that misses it
// keeps the connection, but every later check of the revoked cookie (a
// WebSocket upgrade, POST /auth/udp-key) is refused.
//
// It carries session IDs (ResolvedSession.SessionID), never tokens.
type SessionsRevokedEvent struct {
	UserID string
	// SessionID names the one revoked session. When empty, every session
	// of UserID except KeepSessionID was revoked.
	SessionID     []byte
	KeepSessionID []byte
}

// Covers reports whether the event revokes the session sessionID of userID.
// A connection bound with no session ID is never covered.
func (ev SessionsRevokedEvent) Covers(userID string, sessionID []byte) bool {
	if len(sessionID) == 0 || userID != ev.UserID {
		return false
	}
	if len(ev.SessionID) > 0 {
		return bytes.Equal(sessionID, ev.SessionID)
	}
	return !bytes.Equal(sessionID, ev.KeepSessionID)
}
