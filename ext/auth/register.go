package auth

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mmokit/mmokit"
)

// Register registers the auth service kind on the coordinator, mounts its
// /auth/* HTTPS routes on the gateway listener, makes the live service the
// gateway's session resolver (Config.AuthResolver and Config.AuthCookieName,
// read at the WebSocket upgrade), registers its console commands, and appends
// auth's Postgres migrations to Config.ExtraMigrations. Clients authenticate
// over HTTPS only; auth puts nothing on the op channel.
//
// Must be called BEFORE process.Build. The game must include "auth" in
// --services= when running with --mode=...,service for the kind to be
// instantiated on this process.
//
// If opts.SessionTTL is zero, defaults are used (DefaultServiceOpts: 30d
// sliding session TTL, OWASP-2024 argon2id parameters, 5-attempt 15-minute
// account lockout, 90d audit retention), keeping opts.Repository and
// opts.RepositoryFactory.
//
// If opts.Repository is nil and opts.RepositoryFactory is also nil, Register
// injects NewPostgresRepository as the factory. Tests inject an in-memory
// mock by setting opts.Repository (authtest.NewMock), which also clears the
// kind's RequiresDB.
//
// Register also applies Config.Argon2Concurrency (--argon2-concurrency) to
// the process-wide argon2id limiter; see ApplyArgonConcurrency.
func Register(p *mmokit.Process, opts ServiceOpts) error {
	ApplyArgonConcurrency(p)
	if opts.SessionTTL == 0 {
		base := DefaultServiceOpts()
		base.Repository = opts.Repository
		base.RepositoryFactory = opts.RepositoryFactory
		opts = base
	}
	if opts.Repository == nil && opts.RepositoryFactory == nil {
		opts.RepositoryFactory = func(pool *pgxpool.Pool) Repository {
			return NewPostgresRepository(pool)
		}
	}

	// Console commands are registered at startup (pre-Build) but their
	// handlers need the live Repository which only exists after Service.Init.
	// The slot bridges the gap: OnReady fills it; getRepo reads it.
	setRepo, getRepo := NewRepoSlot()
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
		opts.HTTPOpts = CrossSiteHTTPOpts(opts.HTTPOpts)
	}
	// --trusted-proxies is the only source of the proxy networks whose
	// X-Forwarded-For hops the auth endpoints believe.
	opts.TrustedProxies = p.Config().TrustedProxies
	// --allowed-origins is the only source of the other origins whose
	// state-changing /auth/* requests the cross-origin check accepts.
	opts.AllowedOrigins = p.Config().AllowedOrigins

	// liveService captures the running *Service after Service.Init;
	// the HTTP route hook below reads it when the gateway mounts its routes.
	var liveService *Service
	prev := opts.OnReady
	opts.OnReady = func(svc *Service) {
		liveService = svc
		setRepo(svc.Repository())
		p.Config().AuthResolver = svc
		p.Config().AuthCookieName = opts.HTTPOpts.CookieName
		if prev != nil {
			prev(svc)
		}
	}

	kind := Kind(opts)
	if err := p.RegisterService(kind); err != nil {
		return fmt.Errorf("auth.Register: %w", err)
	}

	p.AppendExtraMigrations(MigrationsFS())

	// Auto-include "auth" in cfg.ServiceKinds when this process WILL host
	// services (RoleService is in the mode), so that operators running the
	// binary with default flags don't have to also pass --services=auth.
	// Without this, a single-process dev server would never instantiate
	// the kind and /auth/* would not be mounted.
	//
	// In distributed setups (--mode=coordinator, --mode=gateway, --mode=host)
	// every process still calls Register at startup, but only
	// the process(es) running RoleService instantiate the kind. Auto-appending
	// here without that check would trip the Build-time panic that asserts
	// "ServiceKinds set but RoleService missing".
	cfg := p.Config()
	roles, _ := mmokit.ParseRoles(cfg.Mode)
	if roles.Has(mmokit.RoleService) {
		already := false
		for _, k := range cfg.ServiceKinds {
			if k == KindName {
				already = true
				break
			}
		}
		if !already {
			cfg.ServiceKinds = append(cfg.ServiceKinds, KindName)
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
		if err := RegisterConsoleCommands(reg, getRepo, p.DisconnectActiveUser); err != nil {
			return fmt.Errorf("auth.Register: console commands: %w", err)
		}
	}
	return nil
}

// ApplyArgonConcurrency applies the process's Config.Argon2Concurrency
// (--argon2-concurrency) to the process-wide argon2id limiter; zero keeps the
// current bound. Every optional module that hashes passwords calls it from its
// entry point (Register here, the admin dashboard's and chat's Register), so
// the flag holds whichever of them a game links. The bound is process-wide:
// with several Processes in one OS process the last non-zero setting wins.
func ApplyArgonConcurrency(p *mmokit.Process) {
	if n := p.Config().Argon2Concurrency; n > 0 {
		SetArgonConcurrency(n)
	}
}
