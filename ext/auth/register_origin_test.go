package auth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/ext/auth"
	"github.com/mmokit/mmokit/ext/auth/authtest"
)

// TestRegisterAllowedOrigins pins Register's wiring of MOD-0.16's
// cross-origin check: Register hands --allowed-origins
// (Config.AllowedOrigins) to the auth service, so a state-changing /auth/*
// request from an allowlisted origin passes both the gateway listener's check
// and the auth service's own, while a foreign origin is refused. Without the
// wiring the auth service would trust no other origin and refuse the
// allowlisted one too.
func TestRegisterAllowedOrigins(t *testing.T) {
	const allowed = "https://play.example.net"
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()

	p := mmokit.New(mmokit.Config{
		Mode: "all", CellsX: 1, CellsY: 1, Headless: true,
		HTTPPort: port, ControlListen: "127.0.0.1:0",
		AllowedOrigins: []string{allowed},
	})
	if err := auth.Register(p, auth.ServiceOpts{Repository: authtest.NewMock()}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Start(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })

	register := func(user, origin string) int {
		t.Helper()
		body := fmt.Sprintf(`{"username":%q,"password":"hunter22"}`, user)
		deadline := time.Now().Add(10 * time.Second)
		for {
			req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/auth/register", port), bytes.NewReader([]byte(body)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", origin)
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			resp, err := http.DefaultClient.Do(req)
			if errors.Is(err, syscall.ECONNREFUSED) && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			if err != nil {
				t.Fatalf("POST /auth/register: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusNotFound && time.Now().Before(deadline) {
				// Listener up before the auth routes: not yet.
				time.Sleep(20 * time.Millisecond)
				continue
			}
			return resp.StatusCode
		}
	}

	if code := register("alice", allowed); code != http.StatusOK {
		t.Errorf("register from allowlisted origin %s: status %d, want 200", allowed, code)
	}
	if code := register("mallory", "https://evil.example"); code != http.StatusForbidden {
		t.Errorf("register from a foreign origin: status %d, want 403", code)
	}
}
