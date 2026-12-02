package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"testing"

	"github.com/mmokit/mmokit/pkg/ops"
)

// TestAuthOverHTTPOnly is MOD-1.2's exit test. Clients authenticate over
// HTTPS only: the session rides an httpOnly cookie, and the gateway binds a
// connection from that cookie through Resolve at the WebSocket upgrade (or
// from the UDP key drawn with it). The op-channel auth ops, which the facade
// once registered from exported Service.Handle* methods, are deleted.
//
// It drives register, login, change-password and logout through the mux the
// gateway mounts and checks each step through both /auth/me and Resolve, then
// asserts that the service exposes no exported method taking an op context:
// nothing outside the package can wire auth onto the op channel again.
func TestAuthOverHTTPOnly(t *testing.T) {
	s, _, mux, opts := newHTTPTestService(t)

	post := func(path string, body any, c *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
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
		t.Helper()
		req := httptest.NewRequest("GET", "/auth/me", nil)
		req.AddCookie(c)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code
	}
	// upgrade reports whether the gateway's WebSocket-upgrade check would
	// bind a connection carrying c.
	upgrade := func(c *http.Cookie) bool {
		t.Helper()
		_, err := s.Resolve(context.Background(), c.Value, netip.Addr{})
		return err == nil
	}

	regW := post("/auth/register", registerRequestJSON{Username: "ivy", Password: "hunter22"}, nil)
	registered := authCookie(regW, opts)
	if regW.Code != http.StatusOK || registered == nil {
		t.Fatalf("register: status %d, cookie %v, body=%s", regW.Code, registered, regW.Body.String())
	}
	var regBody loginResponseJSON
	if err := json.Unmarshal(regW.Body.Bytes(), &regBody); err != nil || regBody.Username != "ivy" || regBody.UserID == "" {
		t.Fatalf("register body %s: %v", regW.Body.String(), err)
	}
	if me(registered) != http.StatusOK || !upgrade(registered) {
		t.Fatal("the registered session does not authenticate")
	}

	loginW := post("/auth/login", loginRequestJSON{Username: "ivy", Password: "hunter22"}, nil)
	loggedIn := authCookie(loginW, opts)
	if loginW.Code != http.StatusOK || loggedIn == nil {
		t.Fatalf("login: status %d, cookie %v, body=%s", loginW.Code, loggedIn, loginW.Body.String())
	}
	if me(loggedIn) != http.StatusOK || !upgrade(loggedIn) {
		t.Fatal("the logged-in session does not authenticate")
	}

	cpW := post("/auth/change-password", changePasswordRequestJSON{
		CurrentPassword: "hunter22", NewPassword: "newer-than-eight",
	}, loggedIn)
	rotated := authCookie(cpW, opts)
	if cpW.Code != http.StatusOK || rotated == nil {
		t.Fatalf("change-password: status %d, cookie %v, body=%s", cpW.Code, rotated, cpW.Body.String())
	}
	for name, c := range map[string]*http.Cookie{"registered": registered, "logged-in": loggedIn} {
		if me(c) != http.StatusUnauthorized || upgrade(c) {
			t.Errorf("the %s session survived the password change", name)
		}
	}
	if me(rotated) != http.StatusOK || !upgrade(rotated) {
		t.Fatal("the rotated session does not authenticate")
	}
	if w := post("/auth/login", loginRequestJSON{Username: "ivy", Password: "hunter22"}, nil); w.Code != http.StatusBadRequest {
		t.Errorf("login with the old password: status %d, want 400", w.Code)
	}

	outW := post("/auth/logout", struct{}{}, rotated)
	if outW.Code != http.StatusOK {
		t.Fatalf("logout: status %d, body=%s", outW.Code, outW.Body.String())
	}
	if c := authCookie(outW, opts); c == nil || c.MaxAge >= 0 {
		t.Errorf("logout did not clear the cookie: %v", c)
	}
	if me(rotated) != http.StatusUnauthorized || upgrade(rotated) {
		t.Error("the session survived logout")
	}

	opCtx := reflect.TypeFor[*ops.OpContext]()
	st := reflect.TypeFor[*Service]()
	for i := range st.NumMethod() {
		m := st.Method(i)
		for in := range m.Type.NumIn() {
			if m.Type.In(in) == opCtx {
				t.Errorf("Service.%s takes an *ops.OpContext: auth is HTTP only", m.Name)
			}
		}
	}
}
