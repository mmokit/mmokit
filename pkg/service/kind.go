// Package service is the pluggable services framework. Game devs
// register service Kinds via Process.RegisterService; the engine
// instantiates them on processes whose --mode includes "service" and
// whose --services list names them. A kind's client ops are typed ops
// (mmokit.RegisterOp) dispatched on the gateway; running instances are
// announced to the coordinator and listed in PeerList.
//
// v1 is stateless: services may hold local caches but cross-instance
// authoritative state is unsupported (no peer broadcast primitive in
// Context). Use the DB for any state that must be coherent across
// instances. See docs/archive/superpowers/specs/2026-04-27-pluggable-services-design.md.
package service

import "io/fs"

// Kind is the descriptor for a service that game code registers with
// the engine.
//
// Each services-role process instantiates exactly one Service per
// listed Kind via Factory.
type Kind struct {
	// Name is the unique kind identifier; matches the token used in
	// --services= and shown in console / metrics.
	Name string

	// Factory constructs a Service. Called once per process at services-
	// role startup. Must not block (do real init in Service.Init).
	Factory func(ctx *Context) Service

	// RequiresDB causes Build() to error when DB is not configured.
	RequiresDB bool

	// MetricsPrefix is the prometheus metric prefix for this kind's
	// per-instance metrics. Defaults to Name when empty.
	MetricsPrefix string

	// HealthCheck is an optional liveness probe. Called only on demand
	// by `service info` fanout and /health aggregation — not periodically.
	// Default = nil = "healthy if Init succeeded".
	HealthCheck func(svc Service) error

	// Description is human-readable text shown in `service info <name>`.
	Description string

	// Migrations is an optional filesystem of golang-migrate-style files
	// (NNN_name.up.sql / NNN_name.down.sql) owned by this service kind.
	// When non-nil, the engine applies them at Postgres open time, after
	// the engine's built-in schema, on any process whose Config opens a
	// DB — regardless of whether this kind is selected via --services.
	// Schema must be present everywhere any instance might run.
	//
	// Each kind's migrations get their own schema_migrations_service_<name>
	// version table so numbering is independent across services and from
	// the engine's own migrations.
	Migrations fs.FS

	// MigrationsRoot is the directory inside Migrations that holds the
	// .sql files. Empty means the FS root.
	MigrationsRoot string
}
