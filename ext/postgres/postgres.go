// Package postgres is the optional PostgreSQL implementation of the
// engine's persistence interfaces (pkg/persist). Open returns a *Store, a
// persist.Store whose repositories are Players and AdminOperators; Pool
// exposes the connection pool to code that keeps its own tables. A game that
// wants a database links this package and either opens a Store itself and
// hands it to Config.DBStore, or calls Register so the process opens one from
// --postgres-url. A game that does neither links no SQL driver.
package postgres

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/pkg/persist"
)

const (
	poolMaxConnsCap     = 32
	poolMaxConnsPerCPU  = 4
	poolMinConns        = 4
	poolMaxConnLifetime = 30 * time.Minute
	poolMaxConnIdleTime = 5 * time.Minute
	poolHealthCheckIntv = 1 * time.Minute
)

// Store is the PostgreSQL-backed persistence root. Holds a single
// pgxpool.Pool shared by every repository it hands out.
type Store struct {
	pool *pgxpool.Pool
}

var _ persist.Store = (*Store)(nil)

// Open creates a connection pool, pings the server, runs any pending schema
// migrations (the engine's, then each source in order), and returns a
// ready-to-use Store. The caller must call Close when finished.
//
// Each source is applied after the engine's built-in migrations, with its own
// version table "schema_migrations_<Label>", so its versions are independent
// of the engine's schema and of every other source. Label must be non-empty;
// pick something stable and unique per source.
func Open(ctx context.Context, url string, sources ...persist.MigrationSource) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("postgres: parse url: %w", err)
	}

	maxConns := max(min(runtime.NumCPU()*poolMaxConnsPerCPU, poolMaxConnsCap), poolMinConns)
	cfg.MaxConns = int32(maxConns)
	cfg.MinConns = poolMinConns
	cfg.MaxConnLifetime = poolMaxConnLifetime
	cfg.MaxConnIdleTime = poolMaxConnIdleTime
	cfg.HealthCheckPeriod = poolHealthCheckIntv

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("postgres: new pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}

	if err := runMigrations(url, sources); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: %w", err)
	}

	return &Store{pool: pool}, nil
}

// Close releases the connection pool. Safe to call multiple times
// (pgxpool.Pool.Close is idempotent).
func (s *Store) Close() {
	s.pool.Close()
}

// Pool returns the underlying pgx connection pool. Reserved for callers
// (notably service framework consumers) that need to issue ad-hoc queries
// against tables outside the typed repository interfaces.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Players returns the PlayerRepository implementation, a *PlayerRepo.
func (s *Store) Players() persist.PlayerRepository { return NewPlayerRepo(s.pool) }

// AdminOperators returns the AdminOperatorRepository implementation.
func (s *Store) AdminOperators() persist.AdminOperatorRepository {
	return &adminOperatorRepo{pool: s.pool}
}

// PoolOf returns the connection pool behind db, the Store a process runs
// against (service.Context.DB, Config.DBStore). Service kinds that keep their
// own tables call it from Init. It panics when db is not a *Store from this
// package: a service that declares RequiresDB on another backend has no pool
// to reach, and that is a wiring error to surface at startup.
func PoolOf(db persist.Store) *pgxpool.Pool {
	s, ok := db.(*Store)
	if !ok {
		panic(fmt.Sprintf("postgres.PoolOf: store is %T, not a *postgres.Store", db))
	}
	return s.pool
}

// Register makes p open its Store with Open when it is given --postgres-url
// (Config.PostgresURL) and no pre-opened Config.DBStore, by installing
// Config.OpenStore. The process then owns the Store and closes it at
// shutdown. Call it before p.Build; a game that opens its Store itself and
// assigns Config.DBStore does not need it.
func Register(p *mmokit.Process) {
	p.Config().OpenStore = func(ctx context.Context, url string, sources []persist.MigrationSource) (persist.Store, error) {
		return Open(ctx, url, sources...)
	}
}
