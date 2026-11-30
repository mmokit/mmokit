package admin

import "time"

// SessionRecord describes a single admin session. Stored opaquely keyed by
// HashToken(token) — the raw token only ever exists in transit (cookie body).
type SessionRecord struct {
	Username string
	Grants   []string // cmdsys grant patterns
	// MustChangePassword restricts the session to changing the operator's
	// own password (see requireSession). Copied from the operator at login;
	// the change takes effect for sessions opened afterwards.
	MustChangePassword bool
	IP                 string
	UserAgent          string
	CreatedAt          time.Time
	ExpiresAt          time.Time
	LastSeenAt         time.Time
}

// SessionStore persists admin sessions. Implementations key by HashToken(rawToken).
type SessionStore interface {
	// Create generates a fresh opaque token via auth.NewToken, stores the
	// SessionRecord under HashToken(token), and returns both the raw token
	// (for the cookie body) and the stored hash (for caller bookkeeping).
	Create(rec SessionRecord) (token string, hash []byte, err error)
	// Lookup returns the record if the hash is valid and not expired.
	Lookup(hash []byte) (SessionRecord, bool)
	// Touch updates LastSeenAt and optionally extends ExpiresAt by slidingTTL.
	Touch(hash []byte, slidingTTL time.Duration) error
	// Delete removes a single record.
	Delete(hash []byte) error
	// DeleteByUsername removes every record of the operator username,
	// compared case-insensitively as operator names are, and returns how
	// many it removed. Operator deletion and every password change call it
	// (see revokeOperatorSessions).
	DeleteByUsername(username string) (int, error)
	// DeleteExpired removes all records past their ExpiresAt and returns how
	// many it removed. The server's session sweeper calls it.
	DeleteExpired() (int, error)
	// Ended returns a channel that is closed when the record under hash
	// leaves the store by any of the Delete methods, or at once when no
	// such record exists. An open stream watches it to end when its session
	// is revoked, signed out or swept after expiry.
	Ended(hash []byte) <-chan struct{}
}
