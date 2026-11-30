// Package persist defines the engine's persistence interfaces: the Store
// root a process runs against (Config.DBStore), the domain-typed
// repositories it hands out (PlayerRepository, AdminOperatorRepository),
// and the Opener seam through which a process opens a Store from
// --postgres-url. Every operation is typed to its domain; there is no
// generic key-value store.
//
// The package names no driver. The PostgreSQL implementation lives in the
// optional ext/postgres module, which a game links only when it wants a
// database, so a minimal game links no SQL driver at all.
package persist
