package admin

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"time"

	"github.com/mmokit/mmokit/pkg/admin/static"
	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/persist"
	"github.com/mmokit/mmokit/pkg/services/auth"
	"github.com/mmokit/mmokit/pkg/universe"
)

// Config is the construction-time bundle for NewServer.
type Config struct {
	SessionTTL time.Duration // default 8h
	CookieOpts CookieOpts    // default: Path=/admin, Secure, SameSite=Strict
	// DevInsecureCookie drops Secure from the session cookie, for plain-HTTP
	// local development only (--dev-insecure-cookie). The bind address and
	// TLS settings never relax Secure: an empty host binds every interface,
	// and browsers accept Secure cookies on http://localhost.
	DevInsecureCookie bool
	LockoutMax        int           // default 5
	LockoutWin        time.Duration // default 15m
	AuditCap          int           // default 4096
	LogRingCap        int           // default 4096
	// BootstrapFile, when set, receives the first-run operator credential
	// (mode 0600, created exclusively) instead of stderr
	// (--admin-bootstrap-file). An existing file is never overwritten: the
	// first run fails closed and creates no operator.
	BootstrapFile string
	// TrustedProxies are the reverse-proxy networks whose X-Forwarded-For
	// hops are believed for the client IP the login lockout, audit and logs
	// use (--trusted-proxies). Empty trusts no proxy: the TCP peer is the
	// client.
	TrustedProxies []netip.Prefix
}

// Server is the admin HTTP handler set. Construct with NewServer; mount onto
// any net/http mux with Mount.
type Server struct {
	view         ClusterView
	registry     *cmdsys.Registry
	dispatcher   *cmdsys.Dispatcher
	sessions     SessionStore
	audit        *AuditLog
	logRing      *LogRing
	logPump      *logPump
	lockout      *Lockout
	operatorRepo persist.AdminOperatorRepository
	panels       *PanelRegistry
	bus          *TopicBus
	logger       *logger.Logger
	// hasher verifies operator passwords at login: argon2id with the
	// operator parameters, behind the process-wide argon2id bound. Tests
	// replace it with a counting fake.
	hasher auth.PasswordHasher

	cfg Config

	cancel context.CancelFunc
	// sweepDone is closed when the session sweeper exits.
	sweepDone chan struct{}
}

// ServerOpts is the runtime-injected dependency bundle. Built by the universe
// layer in bootstrap.go.
type ServerOpts struct {
	View         ClusterView
	Registry     *cmdsys.Registry
	Dispatcher   *cmdsys.Dispatcher
	SessionStore SessionStore
	Panels       *PanelRegistry
	Logger       *logger.Logger
	Process      *universe.Process // for publishers; only the Process needs to live this long
	// Bus optionally injects a pre-created topic bus. Used by mmokit so game
	// code can publish to admin topics before the Server is constructed. If
	// nil, NewServer creates one internally.
	Bus *TopicBus
	// LogRing optionally injects a pre-created ring. Used by mmokit so
	// game-side wiring and the SSE pump share the same buffer. If nil,
	// NewServer creates one sized by cfg.LogRingCap.
	LogRing *LogRing
	// LocalHostID is the label stamped on log entries that originate in
	// this process (the in-process Hook path). Empty falls back to
	// "local" — but production wiring should pass the resolved process
	// ID (cfg.HostID, or a role-derived fallback like "coordinator").
	LocalHostID string
	Config      Config
	// OperatorRepo persists admin operators. When NewServer detects
	// an empty table (Count == 0), it creates operator "admin" with
	// grants ["*.*"], a random one-time credential and
	// MustChangePassword set (see seedBootstrapOperator). Required —
	// pass an in-memory mock from pkg/persist/persisttest for tests.
	OperatorRepo persist.AdminOperatorRepository

	// sweepTick replaces the session sweeper's ticker in tests.
	sweepTick <-chan time.Time
}

// NewServer wires the dependencies. Caller still owns the publishers' lifetime
// — they stop when Server.Stop is called.
func NewServer(opts ServerOpts) *Server {
	cfg := opts.Config
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 8 * time.Hour
	}
	if cfg.AuditCap == 0 {
		cfg.AuditCap = 4096
	}
	if cfg.LogRingCap == 0 {
		cfg.LogRingCap = 4096
	}
	if cfg.CookieOpts == (CookieOpts{}) {
		cfg.CookieOpts = defaultCookieOpts()
	}
	if cfg.DevInsecureCookie {
		cfg.CookieOpts.Secure = false
	}
	bus := opts.Bus
	if bus == nil {
		bus = NewTopicBus(0)
	}
	ring := opts.LogRing
	if ring == nil {
		ring = NewLogRing(cfg.LogRingCap)
	}
	s := &Server{
		view:         opts.View,
		registry:     opts.Registry,
		dispatcher:   opts.Dispatcher,
		sessions:     opts.SessionStore,
		audit:        NewAuditLog(cfg.AuditCap),
		logRing:      ring,
		lockout:      NewLockout(cfg.LockoutMax, cfg.LockoutWin),
		operatorRepo: opts.OperatorRepo,
		panels:       opts.Panels,
		bus:          bus,
		logger:       opts.Logger,
		hasher:       auth.Argon2idHasher{Params: auth.DefaultArgonParams()},
		cfg:          cfg,
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.logPump = newLogPump(s.logRing, bus, opts.LocalHostID)
	go s.logPump.Run(ctx)
	if s.sessions != nil {
		s.startSessionSweeper(ctx, opts.sweepTick)
	}
	if opts.Logger != nil {
		opts.Logger.AddHook(s.logPump)
	}
	if opts.Process != nil {
		startPublishers(ctx, opts.Process, opts.View, bus)
	}
	if opts.Panels != nil {
		_ = RegisterBuiltinPanels(opts.Panels)
	}
	if opts.Registry != nil && opts.Logger != nil {
		if err := RegisterLogCommands(opts.Registry, opts.Logger); err != nil {
			// Best-effort: a shared registry may already have log.set
			// from a prior NewServer. Logging the failure is enough.
			opts.Logger.Log("admin", "RegisterLogCommands: %v", err)
		}
	}
	// First run: an empty operator table gets one operator with a random
	// credential that must be changed at first sign-in. A failure leaves
	// the table empty (fail closed) and is retried on the next start; it
	// goes to stderr as well because the admin log category is off by
	// default and the dashboard is unusable until it is fixed.
	if err := seedBootstrapOperator(ctx, opts.OperatorRepo, opts.Logger, cfg.BootstrapFile, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "admin: first-run operator not created: %v\n", err)
		if opts.Logger != nil {
			opts.Logger.Log("admin", "bootstrap operator not created: %v", err)
		}
	}
	if opts.Registry != nil && opts.OperatorRepo != nil {
		if err := RegisterOperatorCommands(opts.Registry, opts.OperatorRepo, s.sessions, opts.Logger); err != nil {
			if opts.Logger != nil {
				opts.Logger.Log("admin", "register operator commands: %v", err)
			}
		}
	}
	return s
}

// Stop halts the publishers and the session sweeper, waits for the sweeper
// to exit, and closes the bus.
func (s *Server) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.sweepDone != nil {
		<-s.sweepDone
	}
	s.bus.Close()
}

// sessionSweepInterval is how often the session sweeper removes expired
// admin sessions. Lookup already refuses an expired session, so the sweep
// bounds memory, not access.
const sessionSweepInterval = time.Minute

// startSessionSweeper runs SessionStore.DeleteExpired on every tick until
// ctx ends, then closes s.sweepDone. tick replaces the sessionSweepInterval
// ticker in tests; nil uses the ticker.
func (s *Server) startSessionSweeper(ctx context.Context, tick <-chan time.Time) {
	var ticker *time.Ticker
	if tick == nil {
		ticker = time.NewTicker(sessionSweepInterval)
		tick = ticker.C
	}
	s.sweepDone = make(chan struct{})
	go func() {
		defer close(s.sweepDone)
		if ticker != nil {
			defer ticker.Stop()
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick:
				n, err := s.sessions.DeleteExpired()
				switch {
				case err != nil:
					s.logf("session sweep failed: %v", err)
				case n > 0:
					s.logf("session sweep removed=%d", n)
				}
			}
		}
	}()
}

// logf logs under the admin category when the server has a logger.
func (s *Server) logf(format string, args ...any) {
	if s.logger != nil {
		s.logger.Log("admin", format, args...)
	}
}

// Mount registers all admin routes on the given mux. Pass the AdminListen
// or HTTPPort mux; the static SPA is served from /admin/.
func (s *Server) Mount(mux *http.ServeMux) {
	// Static SPA — Task 16 puts the real embed.FS at staticDist.
	mux.Handle("/admin/", http.StripPrefix("/admin", http.FileServer(http.FS(staticDist))))

	// Auth — login is unauthenticated (lockout is the only gate).
	mux.HandleFunc("/admin/api/auth/login", s.handleLogin)
	mux.Handle("/admin/api/auth/logout", s.requireSession(http.HandlerFunc(s.handleLogout)))
	mux.Handle("/admin/api/auth/session", s.requireSession(http.HandlerFunc(s.handleSession)))

	// Read API.
	mux.Handle("/admin/api/cluster", s.requireSession(http.HandlerFunc(s.handleCluster)))
	mux.Handle("/admin/api/cells", s.requireSession(http.HandlerFunc(s.handleCells)))
	mux.Handle("/admin/api/cells/", s.requireSession(http.HandlerFunc(s.handleCells)))
	mux.Handle("/admin/api/hosts", s.requireSession(http.HandlerFunc(s.handleHosts)))
	mux.Handle("/admin/api/gateways", s.requireSession(http.HandlerFunc(s.handleGateways)))
	mux.Handle("/admin/api/players", s.requireSession(http.HandlerFunc(s.handlePlayers)))
	mux.Handle("/admin/api/players/", s.requireSession(http.HandlerFunc(s.handlePlayers)))
	mux.Handle("/admin/api/events", s.requireSession(http.HandlerFunc(s.handleEvents)))
	mux.Handle("/admin/api/perf/", s.requireSession(http.HandlerFunc(s.handlePerf)))
	mux.Handle("/admin/api/audit", s.requireSession(http.HandlerFunc(s.handleAudit)))
	mux.Handle("/admin/api/logs/recent", s.requireSession(http.HandlerFunc(s.handleLogsRecent)))
	mux.Handle("/admin/api/panels", s.requireSession(http.HandlerFunc(s.handlePanels)))
	mux.Handle("/admin/api/logs/categories", s.requireSession(http.HandlerFunc(s.handleLogCategories)))
	mux.Handle("/admin/api/logs/categories/", s.requireSession(http.HandlerFunc(s.handleLogToggle)))

	// Commands.
	mux.Handle("/admin/api/commands", s.requireSession(http.HandlerFunc(s.handleCommandsList)))
	mux.Handle("/admin/api/commands/", s.requireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			s.handleCommandDescribe(w, r)
		case http.MethodPost:
			s.handleCommandInvoke(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "GET or POST")
		}
	})))

	// Stream.
	mux.Handle("/admin/api/stream", s.requireSession(http.HandlerFunc(s.handleStream)))
}

// staticDist is the SPA filesystem, embedded from pkg/admin/static/dist via
// the //go:embed directive in pkg/admin/static/dist.go. v1 ships a placeholder
// index.html; the real Svelte SPA is built into dist/ by `just admin-build`
// in a follow-up plan.
var staticDist fs.FS = mustSubFS(static.FS, "dist")

func mustSubFS(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// bootstrapUsername names the first-run operator.
const bootstrapUsername = "admin"

// bootstrapCredentialBytes is the first-run credential's entropy: 192 bits,
// 32 base64url characters.
const bootstrapCredentialBytes = 24

// seedBootstrapOperator creates the first-run operator when the table is
// empty: username "admin", grants ["*.*"], a crypto/rand credential stored
// only as its argon2id hash, and MustChangePassword set, so a session opened
// with it can do nothing but change that password (requireSession). A
// non-empty table is left alone.
//
// The credential is delivered exactly once, out of band: written to
// bootstrapFile (created with O_EXCL, mode 0600) when one is configured,
// otherwise printed to stderr. It never passes through the process logger,
// which feeds the admin log ring and remote log forwarding; the logger gets
// the event without the secret. Every failure leaves no operator behind, so
// nobody is left holding a credential that does not exist, or an operator
// exists whose credential nobody received.
func seedBootstrapOperator(ctx context.Context, repo persist.AdminOperatorRepository, log *logger.Logger, bootstrapFile string, stderr io.Writer) error {
	if repo == nil {
		return nil
	}
	n, err := repo.Count(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	raw := make([]byte, bootstrapCredentialBytes)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Errorf("generate credential: %w", err)
	}
	cred := base64.RawURLEncoding.EncodeToString(raw)
	hash, err := auth.HashPassword(cred, auth.DefaultArgonParams())
	if err != nil {
		return err
	}

	// The file is claimed before the operator exists: O_EXCL refuses an
	// existing path (a symlink included), so a stale or planted file is
	// never overwritten and no operator is created.
	if bootstrapFile != "" {
		if err := writeBootstrapFile(bootstrapFile, cred); err != nil {
			return err
		}
	}
	if err := repo.Create(ctx, &persist.AdminOperator{
		Username:           bootstrapUsername,
		PasswordHash:       hash,
		Grants:             []string{"*.*"},
		MustChangePassword: true,
	}); err != nil {
		if bootstrapFile != "" {
			_ = os.Remove(bootstrapFile)
		}
		return err
	}

	if bootstrapFile != "" {
		_, err = fmt.Fprintf(stderr, "admin: first-run operator %q created; its one-time password is in %s (mode 0600). "+
			"Sign in at /admin/ and set a new password, then delete the file.\n", bootstrapUsername, bootstrapFile)
	} else {
		_, err = fmt.Fprintf(stderr, "\n"+
			"================================================================\n"+
			" mmokit admin: first-run operator created\n"+
			"   username: %s\n"+
			"   password: %s\n"+
			" Shown once and never logged. Sign in at /admin/ and set a new\n"+
			" password; the session can do nothing else until you do.\n"+
			"================================================================\n\n",
			bootstrapUsername, cred)
	}
	if err != nil && bootstrapFile == "" {
		// The credential reached nobody: undo, so the next start retries.
		_ = repo.Delete(ctx, bootstrapUsername)
		return fmt.Errorf("print credential: %w", err)
	}
	if log != nil {
		dest := "stderr"
		if bootstrapFile != "" {
			dest = "file " + bootstrapFile
		}
		log.Log("admin", "bootstrap operator created user=%s must_change_password=true credential=%s",
			bootstrapUsername, dest)
	}
	return nil
}

// writeBootstrapFile creates path exclusively with mode 0600 and writes the
// credential followed by a newline. A partial write removes the file.
func writeBootstrapFile(path, cred string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("bootstrap file %s already exists; it is never overwritten: "+
				"remove it (or point --admin-bootstrap-file elsewhere) and restart", path)
		}
		return fmt.Errorf("bootstrap file: %w", err)
	}
	_, werr := f.WriteString(cred + "\n")
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(path)
		return fmt.Errorf("bootstrap file %s: %w", path, werr)
	}
	return nil
}
