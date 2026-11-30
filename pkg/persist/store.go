package persist

import (
	"context"
	"io/fs"
)

// Store is the engine persistence root a process runs against
// (Config.DBStore): the repositories the engine itself reads, and the
// lifecycle of whatever connection backs them. Service kinds receive it as
// service.Context.DB. A service that keeps its own tables reaches the
// backend's native handle through that backend's package (ext/postgres
// PoolOf), never through this interface.
type Store interface {
	// Players returns the engine player-identity repository.
	Players() PlayerRepository
	// AdminOperators returns the admin dashboard operator repository.
	AdminOperators() AdminOperatorRepository
	// Close releases the backing connections. Safe to call more than once.
	Close()
}

// MigrationSource is one migration source applied when a Store opens:
// golang-migrate-style files (NNN_name.up.sql / NNN_name.down.sql) at Root
// inside FS. Label scopes the source's version table, so each source
// versions independently of the engine's schema and of every other source;
// keep it stable across deploys.
type MigrationSource struct {
	FS    fs.FS
	Root  string
	Label string
}

// Opener opens a Store at url, applies the engine's own migrations and then
// each source in order, and returns the ready Store. A process that is given
// --postgres-url (Config.PostgresURL) and no pre-opened Config.DBStore opens
// its store through Config.OpenStore, which a backend module installs
// (ext/postgres Register); the core links no driver.
type Opener func(ctx context.Context, url string, sources []MigrationSource) (Store, error)
