package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/mmokit/mmokit/pkg/authn"
)

// countingSessionRepo counts the session lookups Resolve makes, so a test can
// tell a refused check that never reached the database from one that did.
type countingSessionRepo struct {
	*inMemRepo
	lookups atomic.Int64
}

func (r *countingSessionRepo) GetSession(ctx context.Context, h []byte) (Session, error) {
	r.lookups.Add(1)
	return r.inMemRepo.GetSession(ctx, h)
}

func newResolveLimitService(t *testing.T) (*Service, *countingSessionRepo) {
	t.Helper()
	s, mem := newTestService(t)
	repo := &countingSessionRepo{inMemRepo: mem}
	s.repo = repo
	return s, repo
}

// registerSession registers username and returns its session token.
func registerSession(t *testing.T, s *Service, username string) string {
	t.Helper()
	reg, err := s.handleRegister(testOpCtx("192.0.2.200"), &AuthRegisterRequest{Username: username, Password: "hunter22"})
	if err != nil {
		t.Fatal(err)
	}
	return reg.SessionToken
}

// TestResolveFailuresOverLimitSkipRepository: once an address has failed more
// session checks than IPRateLimitMax within the window, its checks are
// refused before the database is asked, whatever token they carry. Another
// address is unaffected.
func TestResolveFailuresOverLimitSkipRepository(t *testing.T) {
	s, repo := newResolveLimitService(t)
	valid := registerSession(t, s, "ivy")
	attacker := netip.MustParseAddr("198.51.100.7")
	ctx := context.Background()

	for i := range s.opts.IPRateLimitMax + 1 {
		if _, err := s.Resolve(ctx, fmt.Sprintf("guess-%d", i), attacker); !errors.Is(err, authn.ErrTokenInvalid) {
			t.Fatalf("guess %d: want ErrTokenInvalid, got %v", i, err)
		}
	}
	before := repo.lookups.Load()
	if before != int64(s.opts.IPRateLimitMax+1) {
		t.Fatalf("%d lookups for %d failed checks, want one each", before, s.opts.IPRateLimitMax+1)
	}

	if _, err := s.Resolve(ctx, "guess-more", attacker); !errors.Is(err, authn.ErrRateLimited) {
		t.Errorf("check over the limit: want ErrRateLimited, got %v", err)
	}
	if _, err := s.Resolve(ctx, valid, attacker); !errors.Is(err, authn.ErrRateLimited) {
		t.Errorf("valid token from a locked address: want ErrRateLimited, got %v", err)
	}
	if n := repo.lookups.Load(); n != before {
		t.Errorf("refused checks made %d repository lookups, want 0", n-before)
	}

	if _, err := s.Resolve(ctx, valid, netip.MustParseAddr("203.0.113.9")); err != nil {
		t.Errorf("another address's valid check: %v", err)
	}
}

// TestResolveValidChecksNeitherThrottledNorCounted: valid checks pass after
// failures from the same address, and they neither count toward the limit nor
// reset it, so interleaving a valid session cannot buy more guesses.
func TestResolveValidChecksNeitherThrottledNorCounted(t *testing.T) {
	s, _ := newResolveLimitService(t)
	valid := registerSession(t, s, "jay")
	ip := netip.MustParseAddr("198.51.100.8")
	ctx := context.Background()

	for i := range s.opts.IPRateLimitMax {
		_, _ = s.Resolve(ctx, fmt.Sprintf("stale-%d", i), ip)
	}
	for i := range 3 * s.opts.IPRateLimitMax {
		if _, err := s.Resolve(ctx, valid, ip); err != nil {
			t.Fatalf("valid check %d after %d failures: %v", i, s.opts.IPRateLimitMax, err)
		}
	}
	// The valid checks reset nothing: the next failure is one over the limit.
	_, _ = s.Resolve(ctx, "stale-last", ip)
	if _, err := s.Resolve(ctx, valid, ip); !errors.Is(err, authn.ErrRateLimited) {
		t.Errorf("after %d failures: want ErrRateLimited, got %v", s.opts.IPRateLimitMax+1, err)
	}
}

// TestResolveFailureAudited: every failed check writes an audit row with the
// address and the reason, never the token; the one that locks the address
// says so.
func TestResolveFailureAudited(t *testing.T) {
	s, repo := newResolveLimitService(t)
	ip := netip.MustParseAddr("198.51.100.9")
	ctx := context.Background()

	revoked := registerSession(t, s, "kim")
	if err := repo.RevokeSession(ctx, HashToken(revoked)); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Resolve(ctx, revoked, ip)
	_, _ = s.Resolve(ctx, "unknown-token", ip)

	var got []AuditEvent
	for _, ev := range repo.audit {
		if ev.Event == "session_check_failure" {
			got = append(got, ev)
		}
	}
	if len(got) != 2 {
		t.Fatalf("got %d session_check_failure rows, want 2: %+v", len(got), repo.audit)
	}
	for i, want := range []string{"revoked", "unknown"} {
		if got[i].IPAddr != ip {
			t.Errorf("row %d IP = %v, want %v", i, got[i].IPAddr, ip)
		}
		if got[i].Metadata["reason"] != want {
			t.Errorf("row %d reason = %v, want %q", i, got[i].Metadata["reason"], want)
		}
		for k, v := range got[i].Metadata {
			if v == revoked || v == "unknown-token" {
				t.Errorf("row %d metadata %q carries the token", i, k)
			}
		}
	}
	if got[0].UserID == uuid.Nil {
		t.Error("revoked-session row has no user ID")
	}

	for i := range s.opts.IPRateLimitMax - 1 {
		_, _ = s.Resolve(ctx, fmt.Sprintf("more-%d", i), ip)
	}
	last := repo.audit[len(repo.audit)-1]
	if last.Event != "session_check_failure" || last.Metadata["ip_locked"] != true {
		t.Errorf("the failure that locks the address: got %+v, want ip_locked=true", last)
	}
	rows := len(repo.audit)
	_, _ = s.Resolve(ctx, "while-locked", ip)
	if len(repo.audit) != rows {
		t.Error("a refused check wrote an audit row; refusals must not reach the database")
	}
}

// TestHTTPMeRateLimitedKeepsCookie: /auth/me from a locked address answers
// 429 and leaves the cookie alone. Clearing it would let anyone sharing the
// address sign its other users out.
func TestHTTPMeRateLimitedKeepsCookie(t *testing.T) {
	s, _, mux, opts := newHTTPTestService(t)
	tok := registerSession(t, s, "lee")
	ip := netip.MustParseAddr("192.0.2.1") // httptest.NewRequest's RemoteAddr
	for i := range s.opts.IPRateLimitMax + 1 {
		_, _ = s.Resolve(context.Background(), fmt.Sprintf("bad-%d", i), ip)
	}

	req := httptest.NewRequest("GET", "/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: opts.CookieName, Value: tok})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429; body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == opts.CookieName {
			t.Errorf("rate-limited /auth/me touched the session cookie: %+v", c)
		}
	}
}
