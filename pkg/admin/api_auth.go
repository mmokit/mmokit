package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mmokit/mmokit/pkg/services/auth"
)

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type loginResponse struct {
	User      string    `json:"user"`
	Grants    []string  `json:"grants"`
	ExpiresAt time.Time `json:"expiresAt"`
	// MustChangePassword tells the SPA that this session may only change
	// the operator's own password (selfPasswordVerb); every other route
	// answers 403 errPasswordChangeRequired.
	MustChangePassword bool `json:"mustChangePassword"`
	// Reads and Topics (sessionAccess) are what the session may read and
	// stream; empty while the password must change.
	sessionAccess
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req loginRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxSmallBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeBodyError(w, r, err, "invalid JSON")
		return
	}
	if req.Username == "" || req.Password == "" {
		writeJSONError(w, http.StatusBadRequest, "username and password required")
		return
	}

	// Check current lockout state without counting this attempt yet —
	// pass success=false but the limiter only locks on a NEW failure.
	allowed, retry := s.lockout.Check(s.clientIP(r), false)
	if !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())))
		writeJSONError(w, http.StatusTooManyRequests, "too many attempts")
		return
	}

	// Both paths below pay exactly one argon2id verify and answer the same
	// 401, so neither timing nor the response tells an unknown operator
	// name from a wrong password.
	op, err := s.operatorRepo.GetByUsername(r.Context(), strings.ToLower(req.Username))
	if err != nil {
		if s.verifyDummy(req.Password) {
			s.writeArgonBusy(w, r, req.Username)
			return
		}
		// already counted as a failure by the Check above
		s.audit.Append(AuditEntry{
			Username: req.Username, IP: s.clientIP(r).String(), Verb: "auth.login",
			OK: false, Error: "unknown user",
			StartedAt: time.Now(), FinishedAt: time.Now(),
		})
		s.logger.Log("admin", "login-fail user=%s ip=%s reason=unknown-user", req.Username, s.clientIP(r))
		writeJSONError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	ok2, err := s.hasher.Verify(req.Password, op.PasswordHash)
	if errors.Is(err, auth.ErrArgonBusy) {
		s.writeArgonBusy(w, r, req.Username)
		return
	}
	if err != nil || !ok2 {
		s.audit.Append(AuditEntry{
			Username: req.Username, IP: s.clientIP(r).String(), Verb: "auth.login",
			OK: false, Error: "bad password",
			StartedAt: time.Now(), FinishedAt: time.Now(),
		})
		s.logger.Log("admin", "login-fail user=%s ip=%s reason=bad-password", req.Username, s.clientIP(r))
		writeJSONError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}

	// Successful login — reset the IP failure counter.
	_, _ = s.lockout.Check(s.clientIP(r), true)

	expiresAt := time.Now().Add(s.cfg.SessionTTL)
	rec := SessionRecord{
		Username:           req.Username,
		Grants:             op.Grants,
		MustChangePassword: op.MustChangePassword,
		IP:                 s.clientIP(r).String(),
		UserAgent:          r.UserAgent(),
		ExpiresAt:          expiresAt,
	}
	token, _, err := s.sessions.Create(rec)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "session create failed")
		return
	}
	setSessionCookie(w, s.cfg.CookieOpts, token, s.cfg.SessionTTL)
	s.audit.Append(AuditEntry{
		Username: req.Username, IP: rec.IP, Verb: "auth.login",
		OK: true, StartedAt: time.Now(), FinishedAt: time.Now(),
	})
	s.logger.Log("admin", "login user=%s ip=%s must_change_password=%t", req.Username, rec.IP, rec.MustChangePassword)
	writeJSON(w, http.StatusOK, loginResponse{
		User:               req.Username,
		Grants:             op.Grants,
		ExpiresAt:          expiresAt,
		MustChangePassword: rec.MustChangePassword,
		sessionAccess:      s.accessFor(sessionCaller(rec)),
	})
}

// verifyDummy runs the verify an unknown operator name would have cost had
// it existed, against a hash with the operator parameters, and discards the
// result. It reports whether the argon2id bound was saturated.
func (s *Server) verifyDummy(password string) (busy bool) {
	dummy, err := s.hasher.DummyHash()
	if err == nil {
		_, err = s.hasher.Verify(password, dummy)
	}
	if errors.Is(err, auth.ErrArgonBusy) {
		return true
	}
	if err != nil {
		s.logger.Log("admin", "login dummy verify failed: %v", err)
	}
	return false
}

// writeArgonBusy answers a login shed because the process-wide argon2id
// bound stayed saturated: 503 with Retry-After, never "invalid credentials".
func (s *Server) writeArgonBusy(w http.ResponseWriter, r *http.Request, username string) {
	s.logger.Log("admin", "login-busy user=%s ip=%s reason=argon2id-saturated", username, s.clientIP(r))
	w.Header().Set("Retry-After", strconv.Itoa(int(auth.ArgonRetryAfter.Seconds())))
	writeJSONError(w, http.StatusServiceUnavailable, "server busy, retry shortly")
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	tok := readSessionToken(r)
	if tok != "" {
		_ = s.sessions.Delete(auth.HashToken(tok))
	}
	clearSessionCookie(w, s.cfg.CookieOpts)
	caller, _ := callerFrom(r)
	s.audit.Append(AuditEntry{
		Username: caller.ID, IP: s.clientIP(r).String(), Verb: "auth.logout",
		OK: true, StartedAt: time.Now(), FinishedAt: time.Now(),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	caller, ok := callerFrom(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "no session")
		return
	}
	hash := auth.HashToken(readSessionToken(r))
	rec, _ := s.sessions.Lookup(hash)
	writeJSON(w, http.StatusOK, loginResponse{
		User:               caller.ID,
		Grants:             rec.Grants,
		ExpiresAt:          rec.ExpiresAt,
		MustChangePassword: rec.MustChangePassword,
		sessionAccess:      s.accessFor(caller),
	})
}
