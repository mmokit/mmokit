package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// pgRepo is the Postgres-backed Repository over the auth.* tables.
type pgRepo struct {
	pool *pgxpool.Pool
}

// NewPostgresRepository returns the Postgres-backed Repository over the
// auth.* tables that MigrationsFS creates; the pool must already have those
// migrations applied. Register uses it when ServiceOpts names no repository.
func NewPostgresRepository(pool *pgxpool.Pool) Repository { return &pgRepo{pool: pool} }

var _ Repository = (*pgRepo)(nil)

// ---------------------------------------------------------------------------
// User methods
// ---------------------------------------------------------------------------

func (r *pgRepo) CreateUser(ctx context.Context, u User, password string) (User, error) {
	var out User
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	err = tx.QueryRow(ctx, `
		INSERT INTO auth.users (username, email)
		VALUES ($1, NULLIF($2, ''))
		RETURNING user_id, username, COALESCE(email,''), email_verified, mfa_enabled,
		          status, failed_attempts, COALESCE(locked_until, 'epoch'::timestamptz),
		          COALESCE(last_login_at, 'epoch'::timestamptz), created_at, updated_at
	`, u.Username, u.Email).Scan(
		&out.UserID, &out.Username, &out.Email, &out.EmailVerified, &out.MFAEnabled,
		&out.Status, &out.FailedAttempts, &out.LockedUntil, &out.LastLoginAt,
		&out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return out, ErrUsernameTaken
		}
		return out, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO auth.passwords (user_id, password_hash) VALUES ($1, $2)
	`, out.UserID, password); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func (r *pgRepo) GetUserByUsername(ctx context.Context, username string) (User, error) {
	return r.fetchUser(ctx, `WHERE username = $1`, username)
}

func (r *pgRepo) GetUserByID(ctx context.Context, id uuid.UUID) (User, error) {
	return r.fetchUser(ctx, `WHERE user_id = $1`, id)
}

func (r *pgRepo) fetchUser(ctx context.Context, where string, arg any) (User, error) {
	var u User
	err := r.pool.QueryRow(ctx, `
		SELECT user_id, username, COALESCE(email,''), email_verified, mfa_enabled,
		       status, failed_attempts, COALESCE(locked_until, 'epoch'::timestamptz),
		       COALESCE(last_login_at, 'epoch'::timestamptz), created_at, updated_at
		FROM auth.users `+where, arg,
	).Scan(&u.UserID, &u.Username, &u.Email, &u.EmailVerified, &u.MFAEnabled,
		&u.Status, &u.FailedAttempts, &u.LockedUntil, &u.LastLoginAt,
		&u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrUserNotFound
	}
	return u, err
}

func (r *pgRepo) UpdateUserLogin(ctx context.Context, id uuid.UUID, at time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE auth.users
		SET last_login_at = $2, failed_attempts = 0, locked_until = NULL, updated_at = NOW()
		WHERE user_id = $1
	`, id, at)
	return err
}

func (r *pgRepo) IncrementFailedAttempts(ctx context.Context, id uuid.UUID, threshold int, dur time.Duration) (int, time.Time, error) {
	var count int
	var locked time.Time
	err := r.pool.QueryRow(ctx, `
		UPDATE auth.users
		SET failed_attempts = failed_attempts + 1,
		    locked_until = CASE
		        WHEN failed_attempts + 1 >= $2 THEN NOW() + make_interval(secs => $3)
		        ELSE locked_until
		    END,
		    updated_at = NOW()
		WHERE user_id = $1
		RETURNING failed_attempts, COALESCE(locked_until, 'epoch'::timestamptz)
	`, id, threshold, dur.Seconds()).Scan(&count, &locked)
	return count, locked, err
}

func (r *pgRepo) ResetFailedAttempts(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE auth.users
		SET failed_attempts = 0, locked_until = NULL, updated_at = NOW()
		WHERE user_id = $1
	`, id)
	return err
}

func (r *pgRepo) SetUserStatus(ctx context.Context, id uuid.UUID, status string, locked time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE auth.users
		SET status = $2, locked_until = NULLIF($3, 'epoch'::timestamptz), updated_at = NOW()
		WHERE user_id = $1
	`, id, status, locked)
	return err
}

// ---------------------------------------------------------------------------
// Password methods
// ---------------------------------------------------------------------------

func (r *pgRepo) GetPassword(ctx context.Context, id uuid.UUID) (PasswordCredential, error) {
	var p PasswordCredential
	err := r.pool.QueryRow(ctx, `
		SELECT user_id, password_hash, hash_algorithm, changed_at
		FROM auth.passwords WHERE user_id = $1
	`, id).Scan(&p.UserID, &p.PasswordHash, &p.HashAlgorithm, &p.ChangedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrUserNotFound
	}
	return p, err
}

func (r *pgRepo) UpdatePassword(ctx context.Context, id uuid.UUID, newHash string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE auth.passwords SET password_hash = $2, changed_at = NOW() WHERE user_id = $1
	`, id, newHash)
	return err
}

// ---------------------------------------------------------------------------
// Session methods
// ---------------------------------------------------------------------------

func (r *pgRepo) CreateSession(ctx context.Context, s Session) error {
	metaJSON, _ := json.Marshal(s.ClientMeta)
	_, err := r.pool.Exec(ctx, `
		INSERT INTO auth.sessions (token_hash, user_id, expires_at, client_meta)
		VALUES ($1, $2, $3, $4)
	`, s.TokenHash, s.UserID, s.ExpiresAt, metaJSON)
	return err
}

func (r *pgRepo) GetSession(ctx context.Context, tokenHash []byte) (Session, error) {
	var s Session
	var meta []byte
	var revokedAt *time.Time
	err := r.pool.QueryRow(ctx, `
		SELECT token_hash, user_id, issued_at, expires_at, last_used_at,
		       revoked_at, COALESCE(client_meta::text, '{}')
		FROM auth.sessions WHERE token_hash = $1
	`, tokenHash).Scan(&s.TokenHash, &s.UserID, &s.IssuedAt, &s.ExpiresAt,
		&s.LastUsedAt, &revokedAt, &meta)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrSessionNotFound
	}
	if err != nil {
		return s, err
	}
	if revokedAt != nil {
		s.RevokedAt = *revokedAt
	}
	_ = json.Unmarshal(meta, &s.ClientMeta)
	return s, nil
}

func (r *pgRepo) SlideSession(ctx context.Context, tokenHash []byte, newExpiry time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE auth.sessions SET expires_at = $2, last_used_at = NOW()
		WHERE token_hash = $1 AND revoked_at IS NULL
	`, tokenHash, newExpiry)
	return err
}

func (r *pgRepo) RevokeSession(ctx context.Context, tokenHash []byte) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE auth.sessions SET revoked_at = NOW()
		WHERE token_hash = $1 AND revoked_at IS NULL
	`, tokenHash)
	return err
}

func (r *pgRepo) RevokeAllSessionsExcept(ctx context.Context, id uuid.UUID, keep []byte) (int, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE auth.sessions SET revoked_at = NOW()
		WHERE user_id = $1 AND token_hash != $2 AND revoked_at IS NULL
	`, id, keep)
	return int(tag.RowsAffected()), err
}

func (r *pgRepo) RevokeAllSessionsForUser(ctx context.Context, id uuid.UUID) (int, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE auth.sessions SET revoked_at = NOW()
		WHERE user_id = $1 AND revoked_at IS NULL
	`, id)
	return int(tag.RowsAffected()), err
}

func (r *pgRepo) ListActiveSessions(ctx context.Context, id uuid.UUID) ([]Session, error) {
	// Filter on revoked_at IS NULL — surviving rows are guaranteed
	// non-revoked, so RevokedAt stays the zero value and IsZero() works.
	rows, err := r.pool.Query(ctx, `
		SELECT token_hash, user_id, issued_at, expires_at, last_used_at,
		       COALESCE(client_meta::text, '{}')
		FROM auth.sessions WHERE user_id = $1 AND revoked_at IS NULL
		ORDER BY issued_at DESC
	`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var s Session
		var meta []byte
		if err := rows.Scan(&s.TokenHash, &s.UserID, &s.IssuedAt, &s.ExpiresAt,
			&s.LastUsedAt, &meta); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(meta, &s.ClientMeta)
		out = append(out, s)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Reaper methods
// ---------------------------------------------------------------------------

func (r *pgRepo) DeleteExpiredSessions(ctx context.Context, retention time.Duration) (int, error) {
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM auth.sessions
		WHERE revoked_at IS NOT NULL OR expires_at < NOW() - make_interval(secs => $1)
	`, retention.Seconds())
	return int(tag.RowsAffected()), err
}

func (r *pgRepo) DeleteOldAuditRows(ctx context.Context, olderThan time.Duration) (int, error) {
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM auth.audit_log
		WHERE occurred_at < NOW() - make_interval(secs => $1)
	`, olderThan.Seconds())
	return int(tag.RowsAffected()), err
}

// ---------------------------------------------------------------------------
// Audit methods
// ---------------------------------------------------------------------------

func (r *pgRepo) Audit(ctx context.Context, ev AuditEvent) error {
	metaJSON, _ := json.Marshal(ev.Metadata)
	var ipStr *string
	if ev.IPAddr.IsValid() {
		s := ev.IPAddr.String()
		ipStr = &s
	}
	var uid *uuid.UUID
	if ev.UserID != uuid.Nil {
		u := ev.UserID
		uid = &u
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO auth.audit_log
		    (event, user_id, username_attempted, ip_addr, user_agent, gateway_id, metadata)
		VALUES ($1, $2, NULLIF($3,''), $4::INET, NULLIF($5,''), NULLIF($6,''), $7)
	`, ev.Event, uid, ev.UsernameAttempted, ipStr, ev.UserAgent, ev.GatewayID, metaJSON)
	return err
}

func (r *pgRepo) RecentAudit(ctx context.Context, id uuid.UUID, limit int) ([]AuditEvent, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT event,
		       COALESCE(user_id, '00000000-0000-0000-0000-000000000000'::uuid),
		       COALESCE(username_attempted,''),
		       COALESCE(host(ip_addr),''),
		       COALESCE(user_agent,''),
		       COALESCE(gateway_id,''),
		       COALESCE(metadata::text, '{}')
		FROM auth.audit_log WHERE user_id = $1
		ORDER BY occurred_at DESC LIMIT $2
	`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEvent
	for rows.Next() {
		var ev AuditEvent
		var ipStr, metaStr string
		if err := rows.Scan(&ev.Event, &ev.UserID, &ev.UsernameAttempted, &ipStr,
			&ev.UserAgent, &ev.GatewayID, &metaStr); err != nil {
			return nil, err
		}
		if ipStr != "" {
			ev.IPAddr, _ = netip.ParseAddr(ipStr)
		}
		_ = json.Unmarshal([]byte(metaStr), &ev.Metadata)
		out = append(out, ev)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Capability methods
// ---------------------------------------------------------------------------

func (r *pgRepo) HasCapability(ctx context.Context, userID uuid.UUID, capability string) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS(
		  SELECT 1 FROM auth.capabilities
		   WHERE user_id = $1 AND capability = $2
		     AND (expires_at IS NULL OR expires_at > NOW())
		)`, userID, capability).Scan(&exists)
	return exists, err
}

func (r *pgRepo) GrantCapability(ctx context.Context, c Capability) error {
	var expires any
	if !c.ExpiresAt.IsZero() {
		expires = c.ExpiresAt
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO auth.capabilities (user_id, capability, granted_by, expires_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, capability) DO UPDATE
		  SET granted_at = NOW(), granted_by = EXCLUDED.granted_by, expires_at = EXCLUDED.expires_at`,
		c.UserID, c.Capability, c.GrantedBy, expires)
	return err
}

func (r *pgRepo) RevokeCapability(ctx context.Context, userID uuid.UUID, capability string) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM auth.capabilities WHERE user_id=$1 AND capability=$2`, userID, capability)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrCapabilityNotFound
	}
	return nil
}

func (r *pgRepo) ListCapabilities(ctx context.Context, userID uuid.UUID) ([]Capability, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT user_id, capability, granted_at, granted_by, expires_at
		  FROM auth.capabilities
		 WHERE user_id=$1
		   AND (expires_at IS NULL OR expires_at > NOW())
		 ORDER BY capability`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Capability
	for rows.Next() {
		var c Capability
		var exp *time.Time
		if err := rows.Scan(&c.UserID, &c.Capability, &c.GrantedAt, &c.GrantedBy, &exp); err != nil {
			return nil, err
		}
		if exp != nil {
			c.ExpiresAt = *exp
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// isUniqueViolation returns true for Postgres error code 23505
// (unique_violation).
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
