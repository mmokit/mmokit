package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/service"
)

func newHTTPTestService(t *testing.T, mutate ...func(*ServiceOpts)) (*Service, *inMemRepo, *http.ServeMux, HTTPOpts) {
	t.Helper()
	repo := newInMemRepo()
	opts := DefaultServiceOpts()
	opts.Repository = repo
	for _, m := range mutate {
		m(&opts)
	}
	s := newService(&service.Context{
		KindName: "auth", InstanceID: "test-0",
		Logger: logger.New(), Roles: map[string]struct{}{"service": {}},
	}, opts).(*Service)
	if err := s.Init(s.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	mux := http.NewServeMux()
	httpOpts := DefaultHTTPOpts()
	httpOpts.CookieSecure = false // local test, no TLS
	s.RegisterHTTP(mux, httpOpts)
	return s, repo, mux, httpOpts
}

func TestHTTPRegisterSetsCookieAndOmitsTokenFromBody(t *testing.T) {
	_, _, mux, opts := newHTTPTestService(t)
	body, _ := json.Marshal(registerRequestJSON{Username: "alice", Password: "hunter22"})
	req := httptest.NewRequest("POST", "/auth/register", bytes.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d, body=%s", w.Code, w.Body.String())
	}
	cookies := w.Result().Cookies()
	var sess *http.Cookie
	for _, c := range cookies {
		if c.Name == opts.CookieName {
			sess = c
		}
	}
	if sess == nil {
		t.Fatalf("Set-Cookie %q missing; got %v", opts.CookieName, cookies)
	}
	if !sess.HttpOnly {
		t.Errorf("HttpOnly flag not set")
	}
	if sess.SameSite != http.SameSiteStrictMode {
		t.Errorf("SameSite: got %v, want Strict", sess.SameSite)
	}
	if sess.Value == "" {
		t.Error("cookie value empty")
	}
	if bytes.Contains(w.Body.Bytes(), []byte("session_token")) {
		t.Errorf("body leaked session_token: %s", w.Body.String())
	}
}

func TestHTTPLoginThenMeRoundTrip(t *testing.T) {
	_, _, mux, _ := newHTTPTestService(t)
	regBody, _ := json.Marshal(registerRequestJSON{Username: "bob", Password: "hunter22"})
	regReq := httptest.NewRequest("POST", "/auth/register", bytes.NewReader(regBody))
	regW := httptest.NewRecorder()
	mux.ServeHTTP(regW, regReq)
	cookies := regW.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("no cookie from register")
	}

	meReq := httptest.NewRequest("GET", "/auth/me", nil)
	for _, c := range cookies {
		meReq.AddCookie(c)
	}
	meW := httptest.NewRecorder()
	mux.ServeHTTP(meW, meReq)
	if meW.Code != http.StatusOK {
		t.Fatalf("/auth/me status: got %d, body=%s", meW.Code, meW.Body.String())
	}
	var resp loginResponseJSON
	if err := json.NewDecoder(meW.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if resp.Username != "bob" {
		t.Fatalf("username mismatch: %s", resp.Username)
	}
}

func TestHTTPMeWithNoCookieReturns401(t *testing.T) {
	_, _, mux, _ := newHTTPTestService(t)
	req := httptest.NewRequest("GET", "/auth/me", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d", w.Code)
	}
}

func TestHTTPLogoutClearsCookie(t *testing.T) {
	_, _, mux, opts := newHTTPTestService(t)
	regBody, _ := json.Marshal(registerRequestJSON{Username: "carol", Password: "hunter22"})
	regReq := httptest.NewRequest("POST", "/auth/register", bytes.NewReader(regBody))
	regW := httptest.NewRecorder()
	mux.ServeHTTP(regW, regReq)
	cookies := regW.Result().Cookies()

	logoutReq := httptest.NewRequest("POST", "/auth/logout", nil)
	for _, c := range cookies {
		logoutReq.AddCookie(c)
	}
	logoutW := httptest.NewRecorder()
	mux.ServeHTTP(logoutW, logoutReq)
	if logoutW.Code != http.StatusOK {
		t.Fatalf("logout status: %d", logoutW.Code)
	}
	cleared := false
	for _, c := range logoutW.Result().Cookies() {
		if c.Name == opts.CookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logout did not clear the cookie")
	}

	// Subsequent /auth/me with the original cookie should now 401
	// (server-side session was revoked).
	meReq := httptest.NewRequest("GET", "/auth/me", nil)
	for _, c := range cookies {
		meReq.AddCookie(c)
	}
	meW := httptest.NewRecorder()
	mux.ServeHTTP(meW, meReq)
	if meW.Code != http.StatusUnauthorized {
		t.Fatalf("/auth/me after logout: got %d", meW.Code)
	}
}

func TestHTTPLoginInvalidCredentialsReturns400(t *testing.T) {
	_, _, mux, _ := newHTTPTestService(t)
	body, _ := json.Marshal(loginRequestJSON{Username: "ghost", Password: "x"})
	req := httptest.NewRequest("POST", "/auth/login", bytes.NewReader(body))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d", w.Code)
	}
}

// countingReader counts the bytes a handler pulls from a request body, so a
// test can tell "rejected after reading the limit" from "read it all, then
// rejected".
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// repeatByte is an endless reader of one byte value.
type repeatByte byte

func (b repeatByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

// oversizedJSON is a syntactically valid JSON object whose username field is
// size bytes long, produced lazily so the test never allocates the body.
func oversizedJSON(size int64) *countingReader {
	return &countingReader{r: io.MultiReader(
		strings.NewReader(`{"username":"`),
		io.LimitReader(repeatByte('a'), size),
		strings.NewReader(`","password":"hunter22","current_password":"hunter22","new_password":"hunter23"}`),
	)}
}

// Every auth route that decodes a JSON body must cap it at 64 KiB: a larger
// body answers 413 and is not read past the limit. Without the cap a client
// can make the server buffer an arbitrarily large username or password before
// any validation runs.
func TestAuthRejectsOversizedBody(t *testing.T) {
	const limit = 64 << 10
	_, _, mux, _ := newHTTPTestService(t)

	regBody, _ := json.Marshal(registerRequestJSON{Username: "dave", Password: "hunter22"})
	regW := httptest.NewRecorder()
	mux.ServeHTTP(regW, httptest.NewRequest("POST", "/auth/register", bytes.NewReader(regBody)))
	if regW.Code != http.StatusOK {
		t.Fatalf("register: status %d, body=%s", regW.Code, regW.Body.String())
	}
	cookies := regW.Result().Cookies()

	for _, path := range []string{"/auth/login", "/auth/register", "/auth/change-password"} {
		t.Run(path, func(t *testing.T) {
			body := oversizedJSON(4 << 20)
			req := httptest.NewRequest("POST", path, body)
			for _, c := range cookies {
				req.AddCookie(c)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("status: got %d, want 413; body=%s", w.Code, w.Body.String())
			}
			if body.n > limit+1 {
				t.Errorf("handler read %d body bytes, want at most %d", body.n, limit+1)
			}
		})
	}

	// Just under the cap is an ordinary request: decoded, then refused on its
	// merits rather than its size.
	under := oversizedJSON(limit - 256)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/auth/login", under))
	if w.Code == http.StatusRequestEntityTooLarge {
		t.Fatalf("a %d-byte body was refused as too large", under.n)
	}
}

// authCookie returns the session cookie w set, or nil.
func authCookie(w *httptest.ResponseRecorder, opts HTTPOpts) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == opts.CookieName {
			return c
		}
	}
	return nil
}

// TestPasswordChangeRotatesCurrentToken is MOD-0.12's exit test for fix 18
// (WS-002/4 (b)): a password change revoked the user's other sessions but
// kept the token that made the change, so a stolen copy of the current
// cookie survived the change meant to lock the thief out. The change now
// revokes every existing session, the current one included, and re-issues
// the cookie with a fresh token and the login cookie's attributes.
func TestPasswordChangeRotatesCurrentToken(t *testing.T) {
	s, _, _, _ := newHTTPTestService(t)
	mux := http.NewServeMux()
	opts := DefaultHTTPOpts() // Secure, as in production
	s.RegisterHTTP(mux, opts)

	post := func(path string, body any, c *http.Cookie) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", path, bytes.NewReader(raw))
		if c != nil {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	me := func(c *http.Cookie) int {
		req := httptest.NewRequest("GET", "/auth/me", nil)
		req.AddCookie(c)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}

	regW := post("/auth/register", registerRequestJSON{Username: "erin", Password: "hunter22"}, nil)
	current := authCookie(regW, opts)
	if regW.Code != http.StatusOK || current == nil {
		t.Fatalf("register: status %d, cookie %v", regW.Code, current)
	}
	loginW := post("/auth/login", loginRequestJSON{Username: "erin", Password: "hunter22"}, nil)
	other := authCookie(loginW, opts)
	if loginW.Code != http.StatusOK || other == nil {
		t.Fatalf("login: status %d, cookie %v", loginW.Code, other)
	}

	w := post("/auth/change-password", changePasswordRequestJSON{
		CurrentPassword: "hunter22", NewPassword: "newer-than-eight",
	}, current)
	if w.Code != http.StatusOK {
		t.Fatalf("change-password: status %d, body=%s", w.Code, w.Body.String())
	}
	rotated := authCookie(w, opts)
	if rotated == nil {
		t.Fatal("change-password did not re-issue the session cookie")
	}
	if rotated.Value == "" || rotated.Value == current.Value || rotated.Value == other.Value {
		t.Fatalf("re-issued cookie carries an old or empty token")
	}
	if !rotated.HttpOnly || !rotated.Secure || rotated.SameSite != http.SameSiteStrictMode {
		t.Errorf("re-issued cookie HttpOnly=%v Secure=%v SameSite=%v, want true true Strict",
			rotated.HttpOnly, rotated.Secure, rotated.SameSite)
	}
	if want := int(s.opts.SessionTTL.Seconds()); rotated.MaxAge != want || rotated.Path != opts.CookiePath {
		t.Errorf("re-issued cookie MaxAge=%d Path=%q, want %d %q", rotated.MaxAge, rotated.Path, want, opts.CookiePath)
	}
	if strings.Contains(w.Body.String(), rotated.Value) {
		t.Errorf("change-password body leaked the session token: %s", w.Body.String())
	}

	if code := me(current); code != http.StatusUnauthorized {
		t.Errorf("/auth/me with the token that made the change: %d, want 401", code)
	}
	if code := me(other); code != http.StatusUnauthorized {
		t.Errorf("/auth/me with another session's token: %d, want 401", code)
	}
	if code := me(rotated); code != http.StatusOK {
		t.Errorf("/auth/me with the re-issued token: %d, want 200", code)
	}
}
