package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mmokit/mmokit"
)

// TestHTTPLogoutClosesLiveWebSocket: POST /auth/logout revokes the session
// and the gateway closes the live WebSocket bound to it, in an all-in-one
// process where the auth service and the gateway share the services bus.
// Another player's connection is untouched.
func TestHTTPLogoutClosesLiveWebSocket(t *testing.T) {
	process, base := startAllPreset(t, registerWhoAmI)
	aliceCookie := registerPlayer(t, base, "alice")
	alice := connectWithCookie(t, process, base, aliceCookie)
	bob := connectChatClient(t, process, base, "bob")
	awaitPlayerCellOp(t, alice, "alice")
	awaitPlayerCellOp(t, bob, "bob")

	if code := postAuth(t, base, "/auth/logout", aliceCookie, ""); code != http.StatusOK {
		t.Fatalf("logout: status %d", code)
	}
	awaitClosed(t, alice, "alice's WebSocket after logout")
	awaitPlayerCellOp(t, bob, "bob")
}

// TestSessionRevocationClosesOnlyItsConnections: logging out one session of a
// user leaves the connection bound to another session open; a password
// change, which revokes every session but the fresh one it issues, closes it.
func TestSessionRevocationClosesOnlyItsConnections(t *testing.T) {
	process, base := startAllPreset(t, registerWhoAmI)
	playing := registerPlayer(t, base, "carol")
	ws := connectWithCookie(t, process, base, playing)
	awaitPlayerCellOp(t, ws, "carol")

	other := loginPlayer(t, base, "carol", "hunter22-password")
	if code := postAuth(t, base, "/auth/logout", other, ""); code != http.StatusOK {
		t.Fatalf("logout of the other session: status %d", code)
	}
	awaitPlayerCellOp(t, ws, "carol") // still open

	changer := loginPlayer(t, base, "carol", "hunter22-password")
	body := `{"current_password":"hunter22-password","new_password":"a-newer-password"}`
	if code := postAuth(t, base, "/auth/change-password", changer, body); code != http.StatusOK {
		t.Fatalf("change-password: status %d", code)
	}
	awaitClosed(t, ws, "carol's WebSocket after a password change from another session")
}

// registerWhoAmI registers the whoAmI op awaitPlayerCellOp uses.
func registerWhoAmI(p *mmokit.Process) {
	mmokit.RegisterOp[whoAmIRequest, whoAmIResponse](p, mmokit.RoutePlayerCell,
		func(ctx *mmokit.OpContext, req *whoAmIRequest) (*whoAmIResponse, error) {
			return &whoAmIResponse{Username: ctx.Username, Nonce: req.Nonce}, nil
		})
}

// connectWithCookie upgrades a WebSocket carrying cookie and the schema
// fingerprint, as connectChatClient does for a fresh registration.
func connectWithCookie(t *testing.T, process *mmokit.Process, base string, cookie *http.Cookie) *chatClient {
	t.Helper()
	fingerprint := mmokit.FormatSchemaFingerprint(process.SchemaFingerprint())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hdr := http.Header{}
	hdr.Set("Cookie", cookie.Name+"="+cookie.Value)
	conn, _, err := websocket.Dial(ctx, "ws://"+base+"/ws?schema="+fingerprint, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn.SetReadLimit(1 << 20)
	t.Cleanup(func() { _ = conn.CloseNow() })
	return &chatClient{conn: conn}
}

// loginPlayer POSTs /auth/login and returns the new session's cookie.
func loginPlayer(t *testing.T, base, username, password string) *http.Cookie {
	t.Helper()
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)
	resp := doAuth(t, base, "/auth/login", nil, body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s: status %d", username, resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Value != "" {
			return c
		}
	}
	t.Fatalf("login %s: no session cookie", username)
	return nil
}

// postAuth POSTs an /auth/* route with cookie and a JSON body ("" for none)
// and returns the status.
func postAuth(t *testing.T, base, path string, cookie *http.Cookie, body string) int {
	t.Helper()
	return doAuth(t, base, path, cookie, body).StatusCode
}

func doAuth(t *testing.T, base, path string, cookie *http.Cookie, body string) *http.Response {
	t.Helper()
	if body == "" {
		body = "{}"
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+base+path, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	_ = resp.Body.Close()
	return resp
}

// awaitClosed reads, discarding frames, until the server closes the
// connection; it fails if the connection is still open after 5 s.
func awaitClosed(t *testing.T, c *chatClient, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, _, err := c.conn.Read(ctx)
		if err == nil {
			continue
		}
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Fatalf("%s: still open after 5 s", what)
		}
		return
	}
}
