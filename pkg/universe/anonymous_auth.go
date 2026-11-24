package universe

import "fmt"

// clientHTTPAddr is the address the gateway's client HTTP listener binds for
// HTTPPort: every interface. startHTTPListener and the AnonymousAuth guard
// both read it, so the guard judges the address that is actually bound.
func clientHTTPAddr(port int) string { return fmt.Sprintf(":%d", port) }

// checkAnonymousAuth refuses Config.AnonymousAuth on a process that would
// serve it to the network. AnonymousAuth gives every WebSocket upgrade a fresh
// player session with no login, so on a reachable listener anyone can join as
// a player. Build calls it and panics with the error, before anything binds.
//
// It is allowed when the process serves no clients (no gateway role, the
// client listener disabled with HTTPPort < 0, or --dump-schema, which exits
// before any listener starts), when the client listener binds loopback, or
// under --dev-anonymous-auth (Config.DevAnonymousAuth), the local-development
// escape hatch. The client listener binds every interface today (see
// clientHTTPAddr), so a process that serves clients needs the flag.
func checkAnonymousAuth(cfg Config, roles Roles) error {
	if !cfg.AnonymousAuth || cfg.DevAnonymousAuth || cfg.DumpSchema ||
		!roles.Has(RoleGateway) || cfg.HTTPPort < 0 {
		return nil
	}
	return anonymousAuthBindError(clientHTTPAddr(cfg.HTTPPort))
}

// anonymousAuthBindError is checkAnonymousAuth's address rule: nil when addr
// binds loopback only (isLoopbackBind, the one loopback predicate), otherwise
// the refusal naming addr and the way out.
func anonymousAuthBindError(addr string) error {
	if isLoopbackBind(addr) {
		return nil
	}
	return fmt.Errorf("anonymous auth (Config.AnonymousAuth) gives every WebSocket connection a player session without login, "+
		"and the client listener %s is reachable beyond loopback; register an auth service "+
		"(mmokit.RegisterAuthService) or, for local development only, pass --dev-anonymous-auth", addr)
}
