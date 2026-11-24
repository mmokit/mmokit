package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countingHasher is a PasswordHasher that counts calls instead of running
// argon2id, so a test can tell which login paths paid for a verify without
// measuring time. busy makes every call fail with ErrArgonBusy.
type countingHasher struct {
	hashes   atomic.Int32
	verifies atomic.Int32
	busy     atomic.Bool
}

func (h *countingHasher) Hash(password string) (string, error) {
	h.hashes.Add(1)
	if h.busy.Load() {
		return "", ErrArgonBusy
	}
	return "fake$" + password, nil
}

func (h *countingHasher) Verify(password, encoded string) (bool, error) {
	h.verifies.Add(1)
	if h.busy.Load() {
		return false, ErrArgonBusy
	}
	return encoded == "fake$"+password, nil
}

// DummyHash never matches: Hash always yields a "fake$" prefix.
func (h *countingHasher) DummyHash() (string, error) { return "dummy", nil }

func (h *countingHasher) NeedsRehash(string) bool { return false }

func newCountingService(t *testing.T) (*Service, *inMemRepo, *countingHasher) {
	t.Helper()
	s, repo := newTestService(t)
	h := &countingHasher{}
	s.hasher = h
	return s, repo, h
}

// loginErr runs one login and returns its *authError (nil on success).
func loginErr(t *testing.T, s *Service, ip, user, pass string) *authError {
	t.Helper()
	_, err := s.handleLogin(testOpCtx(ip), &AuthLoginRequest{Username: user, Password: pass})
	if err == nil {
		return nil
	}
	ae, ok := err.(*authError)
	if !ok {
		t.Fatalf("login %s: want *authError, got %T %v", user, err, err)
	}
	return ae
}

// TestLogin_UnknownUserRunsVerify: an unknown username pays exactly the one
// verify a known username with a wrong password pays, and the two answers
// are identical, so neither timing nor the response separates them.
func TestLogin_UnknownUserRunsVerify(t *testing.T) {
	s, repo, h := newCountingService(t)
	if _, err := repo.CreateUser(context.Background(), User{Username: "alice"}, "fake$right-password"); err != nil {
		t.Fatal(err)
	}

	wrong := loginErr(t, s, "10.0.0.1", "alice", "wrong-password")
	if got := h.verifies.Swap(0); got != 1 {
		t.Fatalf("known user, wrong password: %d verifies, want 1", got)
	}
	unknown := loginErr(t, s, "10.0.0.2", "ghost", "wrong-password")
	if got := h.verifies.Swap(0); got != 1 {
		t.Fatalf("unknown user: %d verifies, want 1 (the dummy verify)", got)
	}
	if wrong == nil || unknown == nil {
		t.Fatalf("both logins must fail: wrong=%v unknown=%v", wrong, unknown)
	}
	if wrong.Code != AuthErrorInvalidCredentials || *unknown != *wrong {
		t.Fatalf("answers differ: wrong password %+v, unknown user %+v", *wrong, *unknown)
	}
	if h.hashes.Load() != 0 {
		t.Fatalf("login hashed %d times; only verify belongs on the login path", h.hashes.Load())
	}
}

// TestLogin_StatusAfterPassword: account state is revealed only to a caller
// who knows the password. A wrong password gets the uniform failure whatever
// the state; a disabled account with the right password says so; a locked
// account never says so, because a lockout that answered differently for the
// right password would let guessing continue through it.
func TestLogin_StatusAfterPassword(t *testing.T) {
	s, repo, h := newCountingService(t)
	ctx := context.Background()
	disabled, err := repo.CreateUser(ctx, User{Username: "dora"}, "fake$dora-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetUserStatus(ctx, disabled.UserID, "disabled", time.Time{}); err != nil {
		t.Fatal(err)
	}
	locked, err := repo.CreateUser(ctx, User{Username: "lou"}, "fake$lou-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetUserStatus(ctx, locked.UserID, "active", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateUser(ctx, User{Username: "ann"}, "fake$ann-password"); err != nil {
		t.Fatal(err)
	}
	uniform := loginErr(t, s, "10.0.1.1", "ann", "wrong-password")
	if uniform == nil || uniform.Code != AuthErrorInvalidCredentials {
		t.Fatalf("baseline wrong password: %+v", uniform)
	}
	h.verifies.Store(0)

	cases := []struct {
		name, ip, user, pass string
		wantUniform          bool
		wantMsg              string
	}{
		{"disabled, wrong password", "10.0.1.2", "dora", "wrong-password", true, ""},
		{"locked, wrong password", "10.0.1.3", "lou", "wrong-password", true, ""},
		{"locked, right password", "10.0.1.4", "lou", "lou-password", true, ""},
		{"disabled, right password", "10.0.1.5", "dora", "dora-password", false, "account disabled"},
	}
	for _, tc := range cases {
		got := loginErr(t, s, tc.ip, tc.user, tc.pass)
		if n := h.verifies.Swap(0); n != 1 {
			t.Errorf("%s: %d verifies before answering, want 1", tc.name, n)
		}
		if got == nil {
			t.Errorf("%s: login succeeded", tc.name)
			continue
		}
		if tc.wantUniform {
			if *got != *uniform {
				t.Errorf("%s: answered %+v, want the uniform %+v", tc.name, *got, *uniform)
			}
			continue
		}
		if got.Code != AuthErrorAccountLocked || got.Msg != tc.wantMsg {
			t.Errorf("%s: answered %+v, want ACCOUNT_LOCKED %q", tc.name, *got, tc.wantMsg)
		}
	}

	// A wrong password on a disabled account counts toward the lockout
	// exactly as on an active one.
	u, _ := repo.GetUserByID(ctx, disabled.UserID)
	if u.FailedAttempts != 1 {
		t.Fatalf("disabled account failed_attempts = %d, want 1", u.FailedAttempts)
	}
}

// TestArgonSemaphoreBoundsConcurrency: with every slot held, a further
// computation is refused with ErrArgonBusy and never runs; queued work runs
// once slots free, and no more than the bound ever run at once. Blocking work
// functions and an atomic high-water mark, no timing.
func TestArgonSemaphoreBoundsConcurrency(t *testing.T) {
	const bound, workers = 2, 8
	l := newArgonLimiter(bound)

	var active, peak atomic.Int32
	entered := make(chan struct{}, workers)
	release := make(chan struct{})
	work := func() {
		n := active.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		entered <- struct{}{}
		<-release
		active.Add(-1)
	}

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- l.do(context.Background(), work)
		}()
	}
	for range bound {
		<-entered
	}

	// Every slot is held by a blocked worker: a caller whose wait is already
	// over is refused and its work does not run.
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false
	if err := l.do(expired, func() { ran = true }); !errors.Is(err, ErrArgonBusy) {
		t.Fatalf("full limiter: err = %v, want ErrArgonBusy", err)
	}
	if ran {
		t.Fatal("work ran past a full limiter")
	}
	if got := active.Load(); got != bound {
		t.Fatalf("%d computations running, want %d", got, bound)
	}

	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("queued worker: %v", err)
		}
	}
	if len(entered) != workers-bound {
		t.Fatalf("%d of %d workers ran", len(entered)+bound, workers)
	}
	if got := peak.Load(); got != bound {
		t.Fatalf("peak concurrency %d, want %d", got, bound)
	}
}

// TestPasswordFunctionsHoldArgonSlot: hashing and verifying both take a slot
// of the limiter, so a saturated limiter refuses them.
func TestPasswordFunctionsHoldArgonSlot(t *testing.T) {
	p := ArgonParams{Memory: 8, Iterations: 1, Parallelism: 1, SaltLen: 16, KeyLen: 32}
	encoded, err := HashPassword("pw", p)
	if err != nil {
		t.Fatal(err)
	}
	l := newArgonLimiter(1)
	l.slots <- struct{}{} // saturate
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hashPassword(expired, l, "pw", p); !errors.Is(err, ErrArgonBusy) {
		t.Fatalf("hash on a full limiter: %v, want ErrArgonBusy", err)
	}
	if _, err := verifyPassword(expired, l, "pw", encoded); !errors.Is(err, ErrArgonBusy) {
		t.Fatalf("verify on a full limiter: %v, want ErrArgonBusy", err)
	}
	<-l.slots
	if ok, err := verifyPassword(expired, l, "pw", encoded); err != nil || !ok {
		t.Fatalf("verify with a free slot: ok=%v err=%v", ok, err)
	}
}

// TestDummyHashMatchesParams: the not-found path verifies against a hash with
// the real parameters, computed once.
func TestDummyHashMatchesParams(t *testing.T) {
	p := ArgonParams{Memory: 16, Iterations: 2, Parallelism: 1, SaltLen: 16, KeyLen: 32}
	h := Argon2idHasher{Params: p}
	d1, err := h.DummyHash()
	if err != nil {
		t.Fatal(err)
	}
	if !hashUsesParams(d1, p) {
		t.Fatalf("dummy hash %q not made with %+v", d1, p)
	}
	d2, _ := h.DummyHash()
	if d1 != d2 {
		t.Fatal("dummy hash recomputed; it must be computed once per parameter set")
	}
}

// TestRegisterHashesOnlyAfterRateLimit: a register over the per-IP limit is
// refused before any argon2id work.
func TestRegisterHashesOnlyAfterRateLimit(t *testing.T) {
	s, _, h := newCountingService(t)
	ip := "10.0.2.1"
	for range s.opts.IPRateLimitMax {
		_, _ = s.handleRegister(testOpCtx(ip), &AuthRegisterRequest{Username: "", Password: "hunter22"})
	}
	_, err := s.handleRegister(testOpCtx(ip), &AuthRegisterRequest{Username: "late", Password: "hunter22"})
	if ae, ok := err.(*authError); !ok || ae.Code != AuthErrorRateLimited {
		t.Fatalf("register over the IP limit: %v, want RATE_LIMITED", err)
	}
	if n := h.hashes.Load(); n != 0 {
		t.Fatalf("rate-limited register hashed %d times", n)
	}
}

// TestHTTPLoginBusyReturns503: a saturated argon2id bound answers 503 with
// Retry-After on the HTTP path, never "invalid credentials".
func TestHTTPLoginBusyReturns503(t *testing.T) {
	s, repo, mux, _ := newHTTPTestService(t)
	h := &countingHasher{}
	s.hasher = h
	if _, err := repo.CreateUser(context.Background(), User{Username: "bea"}, "fake$bea-password"); err != nil {
		t.Fatal(err)
	}
	h.busy.Store(true)
	for _, user := range []string{"bea", "ghost"} {
		body, _ := json.Marshal(loginRequestJSON{Username: user, Password: "bea-password"})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/auth/login", bytes.NewReader(body)))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status %d, want 503; body %s", user, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("%s: Retry-After %q, want \"1\"", user, got)
		}
		var resp authErrorJSON
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Code != AuthErrorUnavailable {
			t.Fatalf("%s: body %s, want code UNAVAILABLE", user, w.Body.String())
		}
	}
	u, _ := repo.GetUserByUsername(context.Background(), "bea")
	if u.FailedAttempts != 0 {
		t.Fatalf("a busy rejection counted as a failed attempt (%d)", u.FailedAttempts)
	}
}
