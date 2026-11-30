package admin

import (
	"context"
	"encoding/hex"
	"net/http"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/persist"
	"github.com/mmokit/mmokit/pkg/persist/persisttest"
)

// loginClient signs user in on a fresh cookie jar (a separate browser) and
// returns the client.
func loginClient(t *testing.T, base string, c *http.Client, user, password string) *http.Client {
	t.Helper()
	if code, body := doJSON(t, c, http.MethodPost, base+"/auth/login",
		map[string]string{"username": user, "password": password}); code != http.StatusOK {
		t.Fatalf("%s login: %d %v", user, code, body)
	}
	return c
}

// sessionStatus is the status of GET /auth/session for c's cookie.
func sessionStatus(t *testing.T, base string, c *http.Client) int {
	t.Helper()
	code, _ := doJSON(t, c, http.MethodGet, base+"/auth/session", nil)
	return code
}

// TestOperatorDeleteRevokesSessions is MOD-0.12's exit test for hole #8:
// deleting an operator ends every session that operator holds, at once,
// instead of leaving them valid until they expire. Other operators'
// sessions are untouched. The second session signs in with the name in
// another case, which login accepts and stores as typed.
func TestOperatorDeleteRevokesSessions(t *testing.T) {
	t.Parallel()
	repo := persisttest.NewAdminOperatorRepoMock()
	seedOperator(t, repo, "root", "root-password-1", []string{"*.*"})
	seedOperator(t, repo, "alice", "alice-password-1", []string{"cell.*"})
	ts := bootstrapTestServer(t, repo, "")
	base := ts.URL + "/admin/api"

	alice1 := loginClient(t, base, jarClient(t, ts), "alice", "alice-password-1")
	alice2 := loginClient(t, base, jarClient(t, ts), "ALICE", "alice-password-1")
	root := loginClient(t, base, jarClient(t, ts), "root", "root-password-1")

	if code, body := doJSON(t, root, http.MethodPost, base+"/commands/admin.operator.delete",
		map[string]string{"username": "alice"}); code != http.StatusOK {
		t.Fatalf("root admin.operator.delete alice = %d %v, want 200", code, body)
	}
	for i, c := range []*http.Client{alice1, alice2} {
		if code := sessionStatus(t, base, c); code != http.StatusUnauthorized {
			t.Errorf("deleted operator's session %d: GET /auth/session = %d, want 401", i+1, code)
		}
	}
	if code := sessionStatus(t, base, root); code != http.StatusOK {
		t.Errorf("deleting alice ended root's session: GET /auth/session = %d, want 200", code)
	}
}

// TestOperatorPasswordChangeRevokesSessions: a password change, whether an
// operator resets someone else's (admin.operator.password) or changes their
// own (admin.self.password), ends every session the changed operator holds,
// the one that made a self-service change included; the SPA signs back in
// with the new password after a self change. The new password signs in.
func TestOperatorPasswordChangeRevokesSessions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		verb string
		// byRoot: root makes the change; otherwise alice's first session.
		byRoot bool
		args   map[string]string
	}{
		{"operator", "admin.operator.password", true,
			map[string]string{"username": "alice", "password": "alice-password-2"}},
		{"self", selfPasswordVerb, false,
			map[string]string{"current": "alice-password-1", "new": "alice-password-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := persisttest.NewAdminOperatorRepoMock()
			seedOperator(t, repo, "root", "root-password-1", []string{"*.*"})
			seedOperator(t, repo, "alice", "alice-password-1", []string{"cell.*"})
			ts := bootstrapTestServer(t, repo, "")
			base := ts.URL + "/admin/api"

			alice1 := loginClient(t, base, jarClient(t, ts), "alice", "alice-password-1")
			alice2 := loginClient(t, base, jarClient(t, ts), "alice", "alice-password-1")
			root := loginClient(t, base, jarClient(t, ts), "root", "root-password-1")

			changer := alice1
			if tc.byRoot {
				changer = root
			}
			if code, body := doJSON(t, changer, http.MethodPost, base+"/commands/"+tc.verb, tc.args); code != http.StatusOK {
				t.Fatalf("%s = %d %v, want 200", tc.verb, code, body)
			}
			for i, c := range []*http.Client{alice1, alice2} {
				if code := sessionStatus(t, base, c); code != http.StatusUnauthorized {
					t.Errorf("alice's session %d after %s: GET /auth/session = %d, want 401", i+1, tc.verb, code)
				}
			}
			if code := sessionStatus(t, base, root); code != http.StatusOK {
				t.Errorf("root's session after %s: GET /auth/session = %d, want 200", tc.verb, code)
			}
			fresh := loginClient(t, base, jarClient(t, ts), "alice", "alice-password-2")
			if code := sessionStatus(t, base, fresh); code != http.StatusOK {
				t.Errorf("session opened with the new password: GET /auth/session = %d, want 200", code)
			}
		})
	}
}

// TestSessionSweeperDeletesExpired is MOD-0.12's exit test for the second
// half of hole #8: DeleteExpired had no caller, so expired sessions stayed
// in the store for the life of the process. NewServer starts a sweeper that
// removes them on every tick, and Stop ends it.
func TestSessionSweeperDeletesExpired(t *testing.T) {
	t.Parallel()
	store := NewMemorySessionStore()
	_, expired, err := store.Create(SessionRecord{Username: "old", ExpiresAt: time.Now().Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	_, live, err := store.Create(SessionRecord{Username: "cur", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	// An existing operator keeps NewServer from seeding (and printing) a
	// first-run credential.
	repo := persisttest.NewAdminOperatorRepoMock()
	if err := repo.Create(context.Background(), &persist.AdminOperator{Username: "root", PasswordHash: "unused"}); err != nil {
		t.Fatal(err)
	}

	tick := make(chan time.Time)
	reg := cmdsys.NewRegistry()
	disp := cmdsys.NewDispatcher(cmdsys.DispatcherConfig{Registry: reg})
	t.Cleanup(func() { _ = disp.Close() })
	srv := NewServer(ServerOpts{
		Registry:     reg,
		Dispatcher:   disp,
		SessionStore: store,
		Panels:       NewPanelRegistry(),
		Logger:       logger.New(),
		OperatorRepo: repo,
		Config:       Config{SessionTTL: time.Hour},
		sweepTick:    tick,
	})

	// The tick channel is unbuffered and the sweeper handles one tick at a
	// time, so the second send returns only after the first sweep finished.
	for i := range 2 {
		select {
		case tick <- time.Now():
		case <-time.After(5 * time.Second):
			srv.Stop()
			t.Fatalf("tick %d: no session sweeper is receiving ticks", i+1)
		}
	}
	stored := func(hash []byte) bool {
		store.mu.RLock()
		defer store.mu.RUnlock()
		_, ok := store.records[hex.EncodeToString(hash)]
		return ok
	}
	if stored(expired) {
		t.Error("expired session still stored after a sweep")
	}
	if !stored(live) {
		t.Error("sweep removed a live session")
	}

	srv.Stop()
	select {
	case <-srv.sweepDone:
	default:
		t.Fatal("session sweeper still running after Stop")
	}
}
