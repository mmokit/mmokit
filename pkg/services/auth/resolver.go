package auth

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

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
