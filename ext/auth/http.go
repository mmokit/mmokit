package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strconv"

	"github.com/mmokit/mmokit/internal/httpserve"
	"github.com/mmokit/mmokit/pkg/authn"
	"github.com/mmokit/mmokit/pkg/ops"
)

// RegisterHTTP mounts the auth service's HTTPS endpoints on the given
// mux. Must be called after Service.Init has resolved the live
// Repository (typically via ServiceOpts.OnReady on a process that
// hosts the auth kind).
//
// Routes mounted:
//
//	POST /auth/login
//	POST /auth/register
//	POST /auth/logout
//	POST /auth/refresh
//	POST /auth/change-password
//	GET  /auth/me
//
// Request bodies are JSON of at most maxHTTPBodyBytes; response bodies
// are JSON. session_token is NEVER in any HTTP response body — it rides
// only in the Set-Cookie header.
func (s *Service) RegisterHTTP(mux *http.ServeMux, opts HTTPOpts) {
	mux.Handle("POST /auth/login", s.httpHandle(opts, s.httpLogin))
	mux.Handle("POST /auth/register", s.httpHandle(opts, s.httpRegister))
	mux.Handle("POST /auth/logout", s.httpHandle(opts, s.httpLogout))
	mux.Handle("POST /auth/refresh", s.httpHandle(opts, s.httpRefresh))
	mux.Handle("POST /auth/change-password", s.httpHandle(opts, s.httpChangePassword))
	mux.Handle("GET /auth/me", s.httpHandle(opts, s.httpMe))
}

// maxHTTPBodyBytes caps every auth request body. The largest legitimate
// body is a change-password request: two passwords, a few hundred bytes.
// Without a cap a client can make the server buffer an arbitrarily large
// username or password before any validation runs.
const maxHTTPBodyBytes = 64 << 10

// httpHandle wraps an inner handler with the cross-origin check, the body
// cap and shared logging. Inner handlers return (status, body, err); err is
// logged and a 500 is sent to the client.
//
// The cross-origin check (httpserve.Origins.CheckCrossOrigin) refuses a
// state-changing request a browser sent from a page that is neither this
// origin nor in ServiceOpts.AllowedOrigins, with 403, before the handler
// runs. It covers login and register too: a forged login would sign the
// victim's browser into the attacker's account. Non-browser clients, which
// send neither Origin nor Sec-Fetch-Site, are unaffected.
func (s *Service) httpHandle(opts HTTPOpts, fn func(w http.ResponseWriter, r *http.Request, opts HTTPOpts) (int, any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := s.origins.CheckCrossOrigin(r); err != nil {
			s.ctx.Logger.Log(logCat, "http %s %s: cross-origin request refused (origin=%q sec-fetch-site=%q ip=%s)",
				r.Method, r.URL.Path, r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site"),
				httpserve.ClientIP(r, s.opts.TrustedProxies))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(authErrorJSON{Code: AuthErrorInternal, Message: httpserve.ErrCrossOrigin.Error()})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxHTTPBodyBytes)
		status, body, err := fn(w, r, opts)
		if err != nil {
			s.ctx.Logger.Log(logCat, "http handler %s %s: %v", r.Method, r.URL.Path, err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if e, ok := body.(authErrorJSON); ok && e.RetryAfterMs > 0 {
			// RFC 9110 Retry-After, in whole seconds rounded up, for the
			// 429 (rate limited) and 503 (argon2id saturated) answers.
			w.Header().Set("Retry-After", strconv.FormatInt((e.RetryAfterMs+999)/1000, 10))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	})
}

// decodeHTTPBody decodes the JSON request body into dst. On failure it
// returns the status and body to answer with and ok=false: 413 for a body
// over maxHTTPBodyBytes (read no further than the cap, and logged), 400
// for anything else.
func (s *Service) decodeHTTPBody(r *http.Request, dst any) (status int, body any, ok bool) {
	err := json.NewDecoder(r.Body).Decode(dst)
	if err == nil {
		return 0, nil, true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		s.ctx.Logger.Log(logCat, "http %s %s: body over %d bytes rejected (ip=%s)",
			r.Method, r.URL.Path, tooLarge.Limit, httpserve.ClientIP(r, s.opts.TrustedProxies))
		return http.StatusRequestEntityTooLarge, authErrorJSON{
			Code: AuthErrorInternal, Message: "request body too large",
		}, false
	}
	return http.StatusBadRequest, authErrorJSON{
		Code: AuthErrorInternal, Message: "bad request body",
	}, false
}

// newHTTPOpCtx builds an OpContext for the HTTP path. ConnID is 0 (no
// WS connection); ClientIP is the request's client address behind the
// trusted proxies (httpserve.ClientIP); Bag is left empty
// (logout/change-password get the bound session token from the cookie via
// httpSessionToken instead).
func newHTTPOpCtx(r *http.Request, trusted []netip.Prefix) *ops.OpContext {
	return &ops.OpContext{
		ConnID:   0,
		ClientIP: httpserve.ClientIP(r, trusted),
	}
}

// httpStatusFromAuthError maps an authError code to an HTTP status.
// Any non-authError gets 500.
func httpStatusFromAuthError(err error) int {
	ae, ok := err.(*authError)
	if !ok {
		return http.StatusInternalServerError
	}
	switch ae.Code {
	case AuthErrorInvalidCredentials,
		AuthErrorUsernameInvalid,
		AuthErrorPasswordTooWeak:
		return http.StatusBadRequest
	case AuthErrorUsernameTaken:
		return http.StatusConflict
	case AuthErrorAccountLocked,
		AuthErrorRateLimited:
		return http.StatusTooManyRequests
	case AuthErrorUnavailable:
		return http.StatusServiceUnavailable
	case AuthErrorTokenInvalid,
		AuthErrorTokenExpired,
		AuthErrorNotAuthenticated,
		AuthErrorMFARequired,
		AuthErrorMFAInvalid:
		return http.StatusUnauthorized
	default:
		return http.StatusInternalServerError
	}
}

// authErrorJSON is the shape of an error response body. The
// HTTP-friendly error code is included alongside the AuthError enum
// value so clients have a stable mapping.
type authErrorJSON struct {
	Code    AuthError `json:"code"`
	Message string    `json:"message"`
	// RetryAfterMs is non-zero on RATE_LIMITED and UNAVAILABLE.
	RetryAfterMs int64 `json:"retry_after_ms,omitempty"`
}

func authJSONFromError(err error) authErrorJSON {
	ae, ok := err.(*authError)
	if !ok {
		return authErrorJSON{
			Code: AuthErrorInternal, Message: err.Error(),
		}
	}
	out := authErrorJSON{Code: ae.Code, Message: ae.Msg}
	if ae.Metadata != nil {
		out.RetryAfterMs = ae.Metadata.RetryAfterMs
	}
	return out
}

// loginResponseJSON is what /auth/login + /auth/register return on
// success. session_token is intentionally absent — the cookie carries
// it.
type loginResponseJSON struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
}

// loginRequestJSON mirrors AuthLoginRequest.
type loginRequestJSON struct {
	Username string `json:"username"`
	Password string `json:"password"`
	MFACode  string `json:"mfa_code,omitempty"`
}

func (s *Service) httpLogin(w http.ResponseWriter, r *http.Request, opts HTTPOpts) (int, any, error) {
	var req loginRequestJSON
	if status, body, ok := s.decodeHTTPBody(r, &req); !ok {
		return status, body, nil
	}
	opCtx := newHTTPOpCtx(r, s.opts.TrustedProxies)
	resp, err := s.handleLogin(opCtx, &AuthLoginRequest{
		Username: req.Username, Password: req.Password, MFACode: req.MFACode,
	})
	if err != nil {
		return httpStatusFromAuthError(err), authJSONFromError(err), nil
	}
	setAuthCookie(w, opts, resp.SessionToken, s.opts.SessionTTL)
	return http.StatusOK, loginResponseJSON{
		UserID: resp.UserID, Username: resp.Username, ExpiresAtMs: resp.ExpiresAtMs,
	}, nil
}

// ----- /auth/register -----

// registerRequestJSON mirrors AuthRegisterRequest.
type registerRequestJSON struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Email    string `json:"email,omitempty"`
}

func (s *Service) httpRegister(w http.ResponseWriter, r *http.Request, opts HTTPOpts) (int, any, error) {
	var req registerRequestJSON
	if status, body, ok := s.decodeHTTPBody(r, &req); !ok {
		return status, body, nil
	}
	opCtx := newHTTPOpCtx(r, s.opts.TrustedProxies)
	resp, err := s.handleRegister(opCtx, &AuthRegisterRequest{
		Username: req.Username, Password: req.Password, Email: req.Email,
	})
	if err != nil {
		return httpStatusFromAuthError(err), authJSONFromError(err), nil
	}
	setAuthCookie(w, opts, resp.SessionToken, s.opts.SessionTTL)
	return http.StatusOK, loginResponseJSON{
		UserID: resp.UserID, Username: resp.Username, ExpiresAtMs: resp.ExpiresAtMs,
	}, nil
}

// ----- /auth/logout -----

// httpSessionToken extracts the session token from the request cookie.
// Used by handlers that need the bound session (logout, change-password).
func httpSessionToken(r *http.Request, opts HTTPOpts) string {
	return readAuthCookie(r, opts)
}

func (s *Service) httpLogout(w http.ResponseWriter, r *http.Request, opts HTTPOpts) (int, any, error) {
	tok := httpSessionToken(r, opts)
	if tok == "" {
		// No cookie — already logged out as far as the client is
		// concerned. Clear any stale cookie just in case and return 200.
		clearAuthCookie(w, opts)
		return http.StatusOK, struct{}{}, nil
	}
	opCtx := newHTTPOpCtx(r, s.opts.TrustedProxies)
	WithSessionToken(opCtx, tok)
	if err := s.handleLogout(opCtx, &AuthLogoutRequest{}); err != nil {
		// Even on error we clear the cookie so the client returns to
		// login. The audit row (or its absence) tracks the server
		// state.
		clearAuthCookie(w, opts)
		return httpStatusFromAuthError(err), authJSONFromError(err), nil
	}
	clearAuthCookie(w, opts)
	return http.StatusOK, struct{}{}, nil
}

// ----- /auth/refresh -----

func (s *Service) httpRefresh(w http.ResponseWriter, r *http.Request, opts HTTPOpts) (int, any, error) {
	tok := httpSessionToken(r, opts)
	if tok == "" {
		return http.StatusUnauthorized, authErrorJSON{
			Code:    AuthErrorNotAuthenticated,
			Message: "no session cookie",
		}, nil
	}
	ip := httpserve.ClientIP(r, s.opts.TrustedProxies)
	resolved, err := s.Resolve(r.Context(), tok, ip)
	if errors.Is(err, authn.ErrRateLimited) {
		return s.sessionCheckRateLimited(r, ip)
	}
	if err != nil {
		clearAuthCookie(w, opts)
		return http.StatusUnauthorized, authErrorJSON{
			Code:    AuthErrorTokenInvalid,
			Message: "invalid session",
		}, nil
	}
	// Resolve already slid expires_at on the server side; rewrite the
	// cookie max-age to match so the client sees the same expiry.
	setAuthCookie(w, opts, tok, s.opts.SessionTTL)
	return http.StatusOK, loginResponseJSON{
		UserID:      resolved.UserID.String(),
		Username:    resolved.Username,
		ExpiresAtMs: resolved.ExpiresAt.UnixMilli(),
	}, nil
}

// sessionCheckRateLimited answers /auth/me or /auth/refresh from an address
// locked out for failed session checks (Service.Resolve): 429 with
// Retry-After, and the cookie left alone. The cookie may be valid, and
// clearing it would let anyone sharing the address sign its users out.
func (s *Service) sessionCheckRateLimited(r *http.Request, ip netip.Addr) (int, any, error) {
	_, retry := s.resolveRL.Locked(ip)
	s.ctx.Logger.Log(logCat, "http %s %s: session check refused, ip=%s locked out for %s", r.Method, r.URL.Path, ip, retry)
	return http.StatusTooManyRequests, authErrorJSON{
		Code: AuthErrorRateLimited, Message: "too many failed session checks", RetryAfterMs: retry.Milliseconds(),
	}, nil
}

// ----- /auth/me -----

func (s *Service) httpMe(w http.ResponseWriter, r *http.Request, opts HTTPOpts) (int, any, error) {
	tok := httpSessionToken(r, opts)
	if tok == "" {
		return http.StatusUnauthorized, authErrorJSON{
			Code:    AuthErrorNotAuthenticated,
			Message: "no session cookie",
		}, nil
	}
	ip := httpserve.ClientIP(r, s.opts.TrustedProxies)
	resolved, err := s.Resolve(r.Context(), tok, ip)
	if errors.Is(err, authn.ErrRateLimited) {
		return s.sessionCheckRateLimited(r, ip)
	}
	if err != nil {
		clearAuthCookie(w, opts)
		return http.StatusUnauthorized, authErrorJSON{
			Code:    AuthErrorTokenInvalid,
			Message: "invalid session",
		}, nil
	}
	// Resolve already slid expiry; rewrite the cookie max-age too so
	// idle tab refreshes effectively keep the session alive (matches
	// the behavior the web client had with localStorage).
	setAuthCookie(w, opts, tok, s.opts.SessionTTL)
	return http.StatusOK, loginResponseJSON{
		UserID:      resolved.UserID.String(),
		Username:    resolved.Username,
		ExpiresAtMs: resolved.ExpiresAt.UnixMilli(),
	}, nil
}

// ----- /auth/change-password -----

type changePasswordRequestJSON struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

func (s *Service) httpChangePassword(w http.ResponseWriter, r *http.Request, opts HTTPOpts) (int, any, error) {
	tok := httpSessionToken(r, opts)
	if tok == "" {
		return http.StatusUnauthorized, authErrorJSON{
			Code:    AuthErrorNotAuthenticated,
			Message: "no session cookie",
		}, nil
	}
	var req changePasswordRequestJSON
	if status, body, ok := s.decodeHTTPBody(r, &req); !ok {
		return status, body, nil
	}
	opCtx := newHTTPOpCtx(r, s.opts.TrustedProxies)
	WithSessionToken(opCtx, tok)
	newTok, _, err := s.handleChangePassword(opCtx, &AuthChangePasswordRequest{
		CurrentPassword: req.CurrentPassword, NewPassword: req.NewPassword,
	})
	if err != nil {
		return httpStatusFromAuthError(err), authJSONFromError(err), nil
	}
	// The change revoked every session of the user, this cookie's
	// included, and opened a fresh one for this caller: re-issue the
	// cookie with it, with the same attributes as login.
	setAuthCookie(w, opts, newTok, s.opts.SessionTTL)
	return http.StatusOK, struct{}{}, nil
}
