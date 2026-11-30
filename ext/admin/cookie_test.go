package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/persist/persisttest"
)

// TestCookieOpts_SecureByDefault pins evidence §7 hole #2: the admin session
// cookie was not Secure whenever the bind address looked like loopback, and an
// empty host (":9101", the default) counted as loopback although it binds
// every interface, so the cookie went out without Secure even with TLS
// configured. Config no longer takes the bind address or the TLS settings, so
// neither can relax the flag; only --dev-insecure-cookie can.
func TestCookieOpts_SecureByDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		cfg        Config
		wantSecure bool
	}{
		{"default", Config{}, true},
		{"dev-insecure-cookie", Config{DevInsecureCookie: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.cfg.SessionTTL = time.Hour
			srv := NewServer(ServerOpts{
				SessionStore: NewMemorySessionStore(),
				Panels:       NewPanelRegistry(),
				Logger:       logger.New(),
				OperatorRepo: persisttest.NewAdminOperatorRepoMock(),
				Config:       tc.cfg,
			})
			t.Cleanup(srv.Stop)

			w := httptest.NewRecorder()
			setSessionCookie(w, srv.cfg.CookieOpts, "token", time.Hour)
			cookies := w.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("Set-Cookie count = %d, want 1", len(cookies))
			}
			c := cookies[0]
			if c.Secure != tc.wantSecure {
				t.Errorf("Secure = %v, want %v", c.Secure, tc.wantSecure)
			}
			if !c.HttpOnly {
				t.Error("HttpOnly = false, want true")
			}
			if c.SameSite != http.SameSiteStrictMode {
				t.Errorf("SameSite = %v, want Strict", c.SameSite)
			}
		})
	}
}
