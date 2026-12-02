package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/mmokit/mmokit/ext/postgres"
	"github.com/mmokit/mmokit/internal/httpserve"
	"github.com/mmokit/mmokit/pkg/authn"
	"github.com/mmokit/mmokit/pkg/service"
)

const logCat = "services:auth"

// Service is the running auth service instance.
type Service struct {
	ctx    *service.Context
	opts   ServiceOpts
	repo   Repository
	rl     *IPRateLimiter
	reapCh chan struct{}
	reapWG sync.WaitGroup

	// resolveRL counts failed session checks (Resolve) per client address,
	// with the login limiter's configuration but its own buckets: a burst of
	// stale cookies must not lock an address out of logging in, and a login
	// success must not reset the session-check count.
	resolveRL *IPRateLimiter

	// origins is opts.AllowedOrigins, parsed by Init: the other origins
	// whose state-changing /auth/* requests are accepted.
	origins httpserve.Origins

	// hasher hashes and verifies every account password: argon2id with
	// opts.Argon2id, behind the process-wide argon2id bound. Handler tests
	// replace it with a counting fake.
	hasher PasswordHasher
}

func newService(ctx *service.Context, opts ServiceOpts) service.Service {
	return &Service{ctx: ctx, opts: opts, hasher: Argon2idHasher{Params: opts.Argon2id}}
}

// Repository returns the live Repository. Used by the mmokit facade
// to wire the console-command repo provider after Init.
func (s *Service) Repository() Repository { return s.repo }

func (s *Service) Init(ctx *service.Context) error {
	origins, err := httpserve.ParseOrigins(s.opts.AllowedOrigins)
	if err != nil {
		return fmt.Errorf("auth.Init: AllowedOrigins: %w", err)
	}
	s.origins = origins
	if s.opts.Repository != nil {
		s.repo = s.opts.Repository
	} else {
		if ctx.DB == nil {
			return errors.New("auth.Init: DB required (RequiresDB=true should have caught this)")
		}
		if s.opts.RepositoryFactory == nil {
			return errors.New("auth.Init: RepositoryFactory must be set when no Repository is injected")
		}
		s.repo = s.opts.RepositoryFactory(postgres.PoolOf(ctx.DB))
	}
	rlCfg := IPRateLimitConfig{
		Max: s.opts.IPRateLimitMax, Window: s.opts.IPRateLimitWindow, Lockout: s.opts.IPLockoutDuration,
	}
	s.rl = NewIPRateLimiter(rlCfg)
	s.resolveRL = NewIPRateLimiter(rlCfg)
	s.reapCh = make(chan struct{})
	s.reapWG.Add(1)
	go s.reapLoop()
	if s.opts.OnReady != nil {
		s.opts.OnReady(s)
	}
	ctx.Logger.Log(logCat, "auth service initialized: instance=%s argon2id_concurrency=%d", ctx.InstanceID, ArgonConcurrency())
	return nil
}

func (s *Service) Shutdown(ctx context.Context) error {
	if s.reapCh != nil {
		close(s.reapCh)
	}
	done := make(chan struct{})
	go func() { s.reapWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	s.ctx.Logger.Log(logCat, "auth service shutdown: instance=%s", s.ctx.InstanceID)
	return nil
}

func (s *Service) reapLoop() {
	defer s.reapWG.Done()
	t := time.NewTicker(s.opts.ReapInterval)
	defer t.Stop()
	for {
		select {
		case <-s.reapCh:
			return
		case <-t.C:
			s.reapOnce()
		}
	}
}

func (s *Service) reapOnce() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if n, err := s.repo.DeleteExpiredSessions(ctx, 7*24*time.Hour); err == nil && n > 0 {
		s.ctx.Logger.Log(logCat, "reaper: removed %d expired sessions", n)
	}
	if n, err := s.repo.DeleteOldAuditRows(ctx, s.opts.AuditRetention); err == nil && n > 0 {
		s.ctx.Logger.Log(logCat, "reaper: removed %d old audit rows", n)
	}
	if n := s.rl.Sweep(time.Hour) + s.resolveRL.Sweep(time.Hour); n > 0 {
		s.ctx.Logger.Log(logCat, "reaper: evicted %d idle ip buckets", n)
	}
}

// Resolve validates a session token and slides its expiry; called by the
// gateway at WS-upgrade time and on POST /auth/udp-key, and by /auth/me and
// /auth/refresh. Returns authn.ErrTokenInvalid for any recoverable failure
// (unknown / revoked / expired session, disabled or locked account); any
// other error is an infra failure that should bubble.
//
// Failed checks are counted per clientIP in resolveRL (IPRateLimitMax per
// IPRateLimitWindow, then IPLockoutDuration) and each is audited as
// session_check_failure. While clientIP is locked out every check is refused
// with authn.ErrRateLimited before the repository is asked, so a flood of
// bad cookies costs no database work; those refusals are not audited, since
// an audit row is a database write. Valid checks are neither counted nor
// throttled below the limit, and do not reset the count. A zero clientIP
// (unknown address) is not rate-limited.
func (s *Service) Resolve(ctx context.Context, token string, clientIP netip.Addr) (*authn.ResolvedSession, error) {
	if token == "" {
		return nil, authn.ErrTokenInvalid
	}
	if clientIP.IsValid() {
		if locked, _ := s.resolveRL.Locked(clientIP); locked {
			return nil, authn.ErrRateLimited
		}
	}
	h := HashToken(token)
	sess, err := s.repo.GetSession(ctx, h)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			return nil, s.resolveFailed(clientIP, uuid.Nil, "unknown")
		}
		return nil, err
	}
	if !sess.RevokedAt.IsZero() {
		return nil, s.resolveFailed(clientIP, sess.UserID, "revoked")
	}
	if time.Now().After(sess.ExpiresAt) {
		return nil, s.resolveFailed(clientIP, sess.UserID, "expired")
	}
	user, err := s.repo.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return nil, err
	}
	if user.Status == "disabled" {
		return nil, s.resolveFailed(clientIP, user.UserID, "account_disabled")
	}
	if !user.LockedUntil.IsZero() && user.LockedUntil.After(time.Now()) {
		return nil, s.resolveFailed(clientIP, user.UserID, "account_locked")
	}
	newExp := time.Now().Add(s.opts.SessionTTL)
	if err := s.repo.SlideSession(ctx, h, newExp); err != nil {
		return nil, err
	}
	return &authn.ResolvedSession{
		UserID:    user.UserID,
		Username:  user.Username,
		ExpiresAt: newExp,
		SessionID: h,
	}, nil
}

// resolveFailed counts one failed session check against clientIP, audits it
// as session_check_failure (address, reason and, when the session was found,
// its user; never the token), and returns authn.ErrTokenInvalid. The failure
// that locks the address out is marked ip_locked and logged.
func (s *Service) resolveFailed(clientIP netip.Addr, userID uuid.UUID, reason string) error {
	meta := map[string]any{"reason": reason}
	if clientIP.IsValid() {
		if locked, lockout := s.resolveRL.CheckAndCount(clientIP, false); locked {
			meta["ip_locked"] = true
			s.ctx.Logger.Log(logCat, "session check: ip=%s locked out for %s after %d failed checks",
				clientIP, lockout, s.opts.IPRateLimitMax+1)
		}
	}
	if err := s.repo.Audit(context.Background(), AuditEvent{
		Event: "session_check_failure", UserID: userID, IPAddr: clientIP, Metadata: meta,
	}); err != nil {
		s.ctx.Logger.Log(logCat, "audit write failed: %v", err)
	}
	return authn.ErrTokenInvalid
}

var _ service.Service = (*Service)(nil)
var _ authn.Resolver = (*Service)(nil)
