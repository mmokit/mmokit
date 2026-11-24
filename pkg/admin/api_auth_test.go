package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/persist"
	"github.com/mmokit/mmokit/pkg/persist/persisttest"
	"github.com/mmokit/mmokit/pkg/services/auth"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	hash, err := auth.HashPassword("p@ssw0rd!", auth.DefaultArgonParams())
	if err != nil {
		t.Fatal(err)
	}
	repo := persisttest.NewAdminOperatorRepoMock()
	if err := repo.Create(context.Background(), &persist.AdminOperator{
		Username:     "josh",
		PasswordHash: hash,
		Grants:       []string{"*.*"},
	}); err != nil {
		t.Fatal(err)
	}
	return &Server{
		sessions:     NewMemorySessionStore(),
		audit:        NewAuditLog(256),
		lockout:      NewLockout(5, 15*time.Minute),
		operatorRepo: repo,
		logger:       logger.New(),
		hasher:       auth.Argon2idHasher{Params: auth.DefaultArgonParams()},
		cfg: Config{
			SessionTTL: time.Hour,
			CookieOpts: defaultCookieOpts(),
		},
	}
}

func TestLogin_Success(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	body, _ := json.Marshal(loginRequest{Username: "josh", Password: "p@ssw0rd!"})
	r := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Set-Cookie"), "admin_session=") {
		t.Fatalf("missing session cookie: %s", w.Header().Get("Set-Cookie"))
	}
}

func TestLogin_BadPassword(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	body, _ := json.Marshal(loginRequest{Username: "josh", Password: "wrong"})
	r := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	if w.Code != 401 {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

func TestLogin_UnknownUser(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	body, _ := json.Marshal(loginRequest{Username: "nobody", Password: "x"})
	r := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	if w.Code != 401 {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

func TestNewServer_SeedsBootstrapOperator(t *testing.T) {
	t.Parallel()
	repo := persisttest.NewAdminOperatorRepoMock()
	credFile := filepath.Join(t.TempDir(), "admin-bootstrap")

	// Build a minimal Server via NewServer so the seeding path fires.
	srv := NewServer(ServerOpts{
		SessionStore: NewMemorySessionStore(),
		Panels:       NewPanelRegistry(),
		Logger:       logger.New(),
		OperatorRepo: repo,
		Config:       Config{SessionTTL: time.Hour, BootstrapFile: credFile},
	})
	t.Cleanup(srv.Stop)

	got, err := repo.GetByUsername(context.Background(), "admin")
	if err != nil {
		t.Fatalf("first-run admin operator not seeded: %v", err)
	}
	if len(got.Grants) != 1 || got.Grants[0] != "*.*" {
		t.Errorf("first-run admin grants = %v, want [*.*]", got.Grants)
	}
	if !got.MustChangePassword {
		t.Errorf("first-run admin MustChangePassword = false, want true")
	}
	if ok, _ := auth.VerifyPassword("admin", got.PasswordHash); ok {
		t.Errorf("first-run admin password is the well-known 'admin'")
	}
	raw, err := os.ReadFile(credFile)
	if err != nil {
		t.Fatalf("bootstrap file: %v", err)
	}
	if ok, _ := auth.VerifyPassword(strings.TrimSpace(string(raw)), got.PasswordHash); !ok {
		t.Errorf("stored hash does not verify the bootstrap file's credential")
	}
}

func TestNewServer_DoesNotReseedWhenOperatorsExist(t *testing.T) {
	t.Parallel()
	repo := persisttest.NewAdminOperatorRepoMock()
	if err := repo.Create(context.Background(), &persist.AdminOperator{
		Username:     "alice",
		PasswordHash: "preexisting",
		Grants:       []string{"cell.*"},
	}); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(ServerOpts{
		SessionStore: NewMemorySessionStore(),
		Panels:       NewPanelRegistry(),
		Logger:       logger.New(),
		OperatorRepo: repo,
		Config:       Config{SessionTTL: time.Hour},
	})
	t.Cleanup(srv.Stop)

	// "admin" should NOT have been seeded — non-empty table short-circuits.
	if _, err := repo.GetByUsername(context.Background(), "admin"); err == nil {
		t.Fatalf("seed fired even though table was non-empty")
	}
	// "alice" should still be there.
	if _, err := repo.GetByUsername(context.Background(), "alice"); err != nil {
		t.Fatalf("pre-existing alice operator vanished: %v", err)
	}
}

func TestNewServer_RegistersOperatorCommands(t *testing.T) {
	t.Parallel()
	repo := persisttest.NewAdminOperatorRepoMock()

	reg := cmdsys.NewRegistry()
	srv := NewServer(ServerOpts{
		SessionStore: NewMemorySessionStore(),
		Panels:       NewPanelRegistry(),
		Logger:       logger.New(),
		Registry:     reg,
		OperatorRepo: repo,
		Config:       Config{SessionTTL: time.Hour},
	})
	t.Cleanup(srv.Stop)

	for _, verb := range []string{
		"admin.operator.create",
		"admin.operator.delete",
		"admin.operator.password",
		"admin.operator.list",
		selfPasswordVerb,
	} {
		if _, ok := reg.Lookup(verb); !ok {
			t.Errorf("verb %q not registered", verb)
		}
	}
}

// countingHasher is an auth.PasswordHasher that counts calls instead of
// running argon2id. busy makes every call fail with auth.ErrArgonBusy.
type countingHasher struct {
	verifies atomic.Int32
	busy     atomic.Bool
}

func (h *countingHasher) Hash(password string) (string, error) { return "fake$" + password, nil }

func (h *countingHasher) Verify(password, encoded string) (bool, error) {
	h.verifies.Add(1)
	if h.busy.Load() {
		return false, auth.ErrArgonBusy
	}
	return encoded == "fake$"+password, nil
}

func (h *countingHasher) DummyHash() (string, error) { return "dummy", nil }

func (h *countingHasher) NeedsRehash(string) bool { return false }

func newCountingServer(t *testing.T) (*Server, *countingHasher) {
	t.Helper()
	s := newTestServer(t)
	if err := s.operatorRepo.UpdatePasswordHash(context.Background(), "josh", "fake$p@ssw0rd!", false); err != nil {
		t.Fatal(err)
	}
	h := &countingHasher{}
	s.hasher = h
	return s, h
}

func postLogin(s *Server, ip, user, pass string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(loginRequest{Username: user, Password: pass})
	r := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login", bytes.NewReader(body))
	r.RemoteAddr = ip + ":1234"
	w := httptest.NewRecorder()
	s.handleLogin(w, r)
	return w
}

// TestAdminLogin_UnknownUserRunsVerify: an unknown operator name pays the
// same one verify as a wrong password, and gets the same answer.
func TestAdminLogin_UnknownUserRunsVerify(t *testing.T) {
	t.Parallel()
	s, h := newCountingServer(t)

	wrong := postLogin(s, "10.0.0.1", "josh", "wrong")
	if got := h.verifies.Swap(0); got != 1 {
		t.Fatalf("known operator, wrong password: %d verifies, want 1", got)
	}
	unknown := postLogin(s, "10.0.0.2", "nobody", "wrong")
	if got := h.verifies.Swap(0); got != 1 {
		t.Fatalf("unknown operator: %d verifies, want 1 (the dummy verify)", got)
	}
	if wrong.Code != http.StatusUnauthorized || unknown.Code != wrong.Code ||
		unknown.Body.String() != wrong.Body.String() {
		t.Fatalf("answers differ: wrong password %d %s, unknown operator %d %s",
			wrong.Code, wrong.Body.String(), unknown.Code, unknown.Body.String())
	}
}

// TestAdminLogin_BusyReturns503: a saturated argon2id bound answers 503 with
// Retry-After for known and unknown operators alike.
func TestAdminLogin_BusyReturns503(t *testing.T) {
	t.Parallel()
	s, h := newCountingServer(t)
	h.busy.Store(true)
	for i, user := range []string{"josh", "nobody"} {
		w := postLogin(s, "10.0.1."+strconv.Itoa(i+1), user, "p@ssw0rd!")
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status %d, want 503; body %s", user, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("%s: Retry-After %q, want \"1\"", user, got)
		}
	}
}
