package admin

import (
	"encoding/json"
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
	allowed, retry := s.lockout.Check(r, false)
	if !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())))
		writeJSONError(w, http.StatusTooManyRequests, "too many attempts")
		return
	}

	op, err := s.operatorRepo.GetByUsername(r.Context(), strings.ToLower(req.Username))
	if err != nil {
		// already counted as a failure by the Check above
		s.audit.Append(AuditEntry{
			Username: req.Username, IP: remoteAddr(r).String(), Verb: "auth.login",
			OK: false, Error: "unknown user",
			StartedAt: time.Now(), FinishedAt: time.Now(),
		})
		s.logger.Log("admin", "login-fail user=%s ip=%s reason=unknown-user", req.Username, remoteAddr(r))
		writeJSONError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	ok2, err := auth.VerifyPassword(req.Password, op.PasswordHash)
	if err != nil || !ok2 {
		s.audit.Append(AuditEntry{
			Username: req.Username, IP: remoteAddr(r).String(), Verb: "auth.login",
			OK: false, Error: "bad password",
			StartedAt: time.Now(), FinishedAt: time.Now(),
		})
		s.logger.Log("admin", "login-fail user=%s ip=%s reason=bad-password", req.Username, remoteAddr(r))
		writeJSONError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}

	// Successful login — reset the IP failure counter.
	_, _ = s.lockout.Check(r, true)

	expiresAt := time.Now().Add(s.cfg.SessionTTL)
	rec := SessionRecord{
		Username:           req.Username,
		Grants:             op.Grants,
		MustChangePassword: op.MustChangePassword,
		IP:                 remoteAddr(r).String(),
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
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	tok := readSessionToken(r)
	if tok != "" {
		_ = s.sessions.Delete(auth.HashToken(tok))
	}
	clearSessionCookie(w, s.cfg.CookieOpts)
	caller, _ := callerFrom(r)
	s.audit.Append(AuditEntry{
		Username: caller.ID, IP: remoteAddr(r).String(), Verb: "auth.logout",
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
	})
}
