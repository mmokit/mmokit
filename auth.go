package mmokit

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mmokit/mmokit/pkg/services/auth"
	authpg "github.com/mmokit/mmokit/pkg/services/auth/postgres"
	"github.com/mmokit/mmokit/pkg/universe"
)

// AuthOpts is mmokit's facade type for auth.ServiceOpts.
type AuthOpts = auth.ServiceOpts

// AuthRepository is mmokit's facade type for auth.Repository (used by tests
// injecting an in-memory mock).
type AuthRepository = auth.Repository

// DefaultAuthOpts returns sane defaults: 30d sliding session TTL, OWASP-2024
// argon2id parameters, 5-attempt 15-minute account lockout, 90d audit retention.
// See pkg/services/auth/kind.go for the full default set.
func DefaultAuthOpts() AuthOpts { return auth.DefaultServiceOpts() }

// RegisterAuthService registers the engine-tier auth service kind on the
// coordinator, mounts its /auth/* HTTPS routes on the gateway listener, makes
// the live service the gateway's session resolver (Config.AuthResolver, read
// at the WebSocket upgrade), registers its console commands, and appends
// auth's Postgres migrations to Config.ExtraMigrations. Clients authenticate
// over HTTPS only; auth puts nothing on the op channel.
//
// Must be called BEFORE coord.Build(). The game must include "auth" in
// --services= when running with --mode=...,service for the kind to be
// instantiated on this process.
//
// If opts.SessionTTL is zero, defaults are used (DefaultAuthOpts()).
//
// If opts.Repository is nil and opts.RepositoryFactory is also nil,
// RegisterAuthService injects auth/postgres.New as the factory. Tests that
// want to inject an in-memory mock should set opts.Repository directly
// (see RegisterAuthServiceWithMock).
func RegisterAuthService(p *universe.Process, opts AuthOpts) error {
	if opts.SessionTTL == 0 {
		base := DefaultAuthOpts()
		base.Repository = opts.Repository
		base.RepositoryFactory = opts.RepositoryFactory
		opts = base
	}
	if opts.Repository == nil && opts.RepositoryFactory == nil {
		opts.RepositoryFactory = func(pool *pgxpool.Pool) auth.Repository {
			return authpg.New(pool)
		}
	}

	// Console commands are registered at facade time (pre-Build) but their
	// handlers need the live Repository which only exists after Service.Init.
	// The slot bridges the gap: OnReady fills it; getRepo reads it.
	setRepo, getRepo := auth.NewRepoSlot()
	if opts.Repository != nil {
		// Mock injection — repo is live now; populate immediately so commands
		// invoked before Service.Init still work.
		setRepo(opts.Repository)
	}
	// --dev-insecure-cookie overrides Secure regardless of caller intent.
	if p.Config().DevInsecureCookie {
		opts.HTTPOpts.CookieSecure = false
	}
	// Cross-origin serving (Config.AllowedOrigins set) requires
	// SameSite=None; Secure so the session cookie rides the cross-site
	// fetch(credentials: 'include') and the cookie-authenticated WebSocket
	// upgrade from an allowlisted page. This wins over --dev-insecure-cookie
	// (Secure forced true); localhost is a secure context so local
	// cross-origin testing still works.
	if len(p.Config().AllowedOrigins) > 0 {
		opts.HTTPOpts = auth.CrossSiteHTTPOpts(opts.HTTPOpts)
	}
	// --trusted-proxies is the only source of the proxy networks whose
	// X-Forwarded-For hops the auth endpoints believe.
	opts.TrustedProxies = p.Config().TrustedProxies
	// --allowed-origins is the only source of the other origins whose
	// state-changing /auth/* requests the cross-origin check accepts.
	opts.AllowedOrigins = p.Config().AllowedOrigins

	// liveService captures the running *auth.Service after Service.Init;
	// the HTTP route hook below reads it when the gateway mounts its routes.
	var liveService *auth.Service
	prev := opts.OnReady
	opts.OnReady = func(svc *auth.Service) {
		liveService = svc
		setRepo(svc.Repository())
		p.Config().AuthResolver = svc
		p.Config().AuthHTTPOpts = opts.HTTPOpts
		if prev != nil {
			prev(svc)
		}
	}

	kind := auth.Kind(opts)
	if err := p.RegisterService(kind); err != nil {
		return fmt.Errorf("RegisterAuthService: %w", err)
	}

	p.AppendExtraMigrations(auth.MigrationsFS())

	// Auto-include "auth" in cfg.ServiceKinds when this process WILL host
	// services (RoleService is in the mode), so that operators running the
	// binary with default flags don't have to also pass --services=auth.
	// Without this, a single-process dev server would never instantiate
	// the kind and /auth/* would not be mounted.
	//
	// In distributed setups (--mode=coordinator, --mode=gateway, --mode=host)
	// every process still calls RegisterAuthService at facade time, but only
	// the process(es) running RoleService instantiate the kind. Auto-appending
	// here without that check would trip the Build-time panic that asserts
	// "ServiceKinds set but RoleService missing".
	cfg := p.Config()
	roles, _ := universe.ParseRoles(cfg.Mode)
	if roles.Has(universe.RoleService) {
		already := false
		for _, k := range cfg.ServiceKinds {
			if k == auth.KindName {
				already = true
				break
			}
		}
		if !already {
			cfg.ServiceKinds = append(cfg.ServiceKinds, auth.KindName)
		}
	}

	prevHTTP := cfg.HTTPRoutes
	cfg.HTTPRoutes = func(mux *http.ServeMux) {
		if prevHTTP != nil {
			prevHTTP(mux)
		}
		if liveService != nil {
			liveService.RegisterHTTP(mux, opts.HTTPOpts)
		}
	}

	if reg := p.CmdRegistry(); reg != nil {
		if err := auth.RegisterConsoleCommands(reg, getRepo, p.DisconnectActiveUser); err != nil {
			return fmt.Errorf("RegisterAuthService: console commands: %w", err)
		}
	}
	return nil
}

// RegisterAuthServiceWithMock is the test-fixture variant that wires auth
// against an in-memory AuthRepository (typically authtest.NewMock()). Skips
// Postgres entirely — the auth kind's RequiresDB flag is automatically
// false because opts.Repository is non-nil.
func RegisterAuthServiceWithMock(p *universe.Process, repo AuthRepository) error {
	opts := DefaultAuthOpts()
	opts.Repository = repo
	return RegisterAuthService(p, opts)
}
