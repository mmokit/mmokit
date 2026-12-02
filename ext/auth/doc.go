// Package auth provides mmokit's engine-tier identity service.
//
// Auth is an optional module: a game opts in with Register, which installs
// the service as the gateway's session resolver (the core's authn.Resolver
// seam). A game that does not call it links none of this package. Auth gives:
//   - argon2id password storage
//   - opaque 256-bit session tokens with sliding TTL
//   - per-IP rate limiting of login, register and failed session checks
//   - per-account lockout (DB-persistent)
//   - audit log
//   - schema seam for OIDC v2 (auth.identities table present from day one)
//
// Auth is wire-protocol-agnostic. Per-connection / per-message authentication
// (UDP AEAD, DTLS, sequence + replay window) is the gateway's concern; the
// auth service knows nothing about it.
//
// See docs/archive/superpowers/specs/2026-05-01-auth-service-design.md for the
// full design.
package auth
