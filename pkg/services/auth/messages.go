// Package auth — messages.go defines the request and response types the
// auth handlers share with the /auth/* HTTPS endpoints (http.go), and the
// stable AuthError codes those endpoints return in their JSON error bodies.
// Clients authenticate over HTTPS only; none of these types is on the client
// wire.

package auth

// AuthError is the stable code identifying an auth failure mode. Wire
// values must not change once shipped — clients branch on this.
//
// Defined as a package-local Go const set so the auth subsystem owns its
// error vocabulary without leaking into a shared engine namespace.
type AuthError uint32

const (
	AuthErrorUnspecified        AuthError = 0
	AuthErrorInvalidCredentials AuthError = 1
	AuthErrorUsernameTaken      AuthError = 2
	AuthErrorUsernameInvalid    AuthError = 3
	AuthErrorPasswordTooWeak    AuthError = 4
	AuthErrorAccountLocked      AuthError = 5
	AuthErrorRateLimited        AuthError = 6
	AuthErrorMFARequired        AuthError = 7
	AuthErrorMFAInvalid         AuthError = 8
	AuthErrorTokenInvalid       AuthError = 9
	AuthErrorTokenExpired       AuthError = 10
	AuthErrorNotAuthenticated   AuthError = 11
	AuthErrorInternal           AuthError = 12
	// AuthErrorUnavailable: the server's argon2id bound stayed saturated;
	// retry after RetryAfterMs. Says nothing about the credentials.
	AuthErrorUnavailable AuthError = 13
)

// AuthErrorMetadata carries per-error retry / disambiguation info. Lives
// on the *authError struct returned by handlers; RetryAfterMs is serialized
// into the HTTP JSON error body and its Retry-After header.
type AuthErrorMetadata struct {
	RetryAfterMs int64
	Canonical    string // canonical (lowercased) username for USERNAME_TAKEN
}

// AuthLoginRequest is the login request. Mirrors the JSON shape accepted by
// /auth/login.
type AuthLoginRequest struct {
	Username string
	Password string
	MFACode  string
}

// AuthLoginResponse is a successful login. SessionToken goes into the
// session cookie, never into a response body.
type AuthLoginResponse struct {
	UserID       string
	Username     string
	SessionToken string
	ExpiresAtMs  int64
}

// AuthRegisterRequest is the register request. Mirrors the JSON shape
// accepted by /auth/register.
type AuthRegisterRequest struct {
	Username string
	Password string
	Email    string
}

// AuthRegisterResponse is a successful registration, which also signs the
// new user in. SessionToken goes into the session cookie, never into a
// response body.
type AuthRegisterResponse struct {
	UserID       string
	Username     string
	SessionToken string
	ExpiresAtMs  int64
}

// AuthLogoutRequest is the logout request; the session comes from the
// cookie (WithSessionToken).
type AuthLogoutRequest struct{}

// AuthChangePasswordRequest is the change-password request. Mirrors the
// JSON shape accepted by /auth/change-password; the session comes from the
// cookie (WithSessionToken).
type AuthChangePasswordRequest struct {
	CurrentPassword string
	NewPassword     string
}
