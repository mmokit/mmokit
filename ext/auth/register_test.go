package auth_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/ext/auth"
	"github.com/mmokit/mmokit/ext/auth/authtest"
)

// TestRegisterWithMock registers auth against an in-memory repository (no
// Build, so no Postgres) and checks that it puts nothing on the client op
// channel: clients authenticate over HTTPS only (MOD-1.2).
func TestRegisterWithMock(t *testing.T) {
	p := mmokit.New(mmokit.Config{Mode: "all"})
	if err := auth.Register(p, auth.ServiceOpts{Repository: authtest.NewMock()}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	authPkg := reflect.TypeFor[auth.AuthLoginRequest]().PkgPath()
	for _, e := range p.Wire().TypedOps() {
		if e.RequestType.PkgPath() == authPkg {
			t.Errorf("Register registered op %s: auth is HTTPS only", e.RequestType)
		}
	}
}

// TestRegisterStampsResolverOnReady: once the service is up, Register has made
// it the gateway's session resolver and handed the gateway its cookie name,
// the two Config fields the core reads at the WebSocket upgrade and on
// POST /auth/udp-key.
func TestRegisterStampsResolverOnReady(t *testing.T) {
	p := mmokit.New(mmokit.Config{
		Mode: "all", CellsX: 1, CellsY: 1, Headless: true,
		HTTPPort: -1, ControlListen: "127.0.0.1:0",
	})
	opts := auth.DefaultServiceOpts()
	opts.Repository = authtest.NewMock()
	opts.HTTPOpts.CookieName = "game-session"
	ready := make(chan *auth.Service, 1)
	opts.OnReady = func(svc *auth.Service) { ready <- svc }
	if err := auth.Register(p, opts); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if p.Config().AuthResolver != nil {
		t.Fatal("AuthResolver set before the service started")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Start(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })

	var svc *auth.Service
	select {
	case svc = <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("auth service never became ready")
	}
	if got := p.Config().AuthResolver; got != svc {
		t.Errorf("AuthResolver = %v, want the live *auth.Service", got)
	}
	if got := p.Config().AuthCookieName; got != "game-session" {
		t.Errorf("AuthCookieName = %q, want %q", got, "game-session")
	}
}
