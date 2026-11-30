package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mmokit/mmokit/internal/httpserve"
	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/services/auth"
)

type ctxKey int

const ctxKeyCaller ctxKey = 1

// errPasswordChangeRequired is the 403 reason a must-change-password session
// gets from every route it may not reach. The SPA matches on it.
const errPasswordChangeRequired = "password change required"

// selfPasswordGrant is added to every admin HTTP caller so any operator can
// change their own password whatever their grants. It is one literal
// capability whose handler acts only on the caller's own account and
// requires the current password; an explicit "!admin.self.password" grant
// still denies it (deny wins the tie).
var selfPasswordGrant = cmdsys.Grant{Pattern: string(selfPasswordCapability), Allow: true}

// passwordChangeRoute reports whether a must-change-password session may
// reach r: the self-service password verb, plus logout and the session view
// so the SPA can render the change form or sign out.
func passwordChangeRoute(r *http.Request) bool {
	switch r.URL.Path {
	case "/admin/api/auth/logout", "/admin/api/auth/session":
		return true
	case "/admin/api/commands/" + selfPasswordVerb:
		return r.Method == http.MethodPost
	}
	return false
}

// requireSameOrigin is the CSRF check in front of every /admin/api route,
// applied before the session lookup so a forged request never touches the
// session. It accepts the dashboard's own origin and non-browser clients
// only (httpserve.Origins.CheckCrossOrigin with the zero Origins):
// --allowed-origins is the player client's list, and the admin listener
// serves no CORS, so no other origin has a legitimate use for this API.
// SameSite=Strict on the session cookie is not enough on its own: a page on
// another port or subdomain of the same site is same-site and gets the cookie.
func (s *Server) requireSameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := (httpserve.Origins{}).CheckCrossOrigin(r); err != nil {
			s.logf("cross-origin-refused %s %s origin=%q sec-fetch-site=%q ip=%s",
				r.Method, r.URL.Path, r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site"), s.clientIP(r))
			writeJSONError(w, http.StatusForbidden, err.Error())
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireSession is the middleware applied to every /admin/api/* route except
// /admin/api/auth/login. It looks up the session, builds a cmdsys.Caller from
// the operator's grants, and stores it on the request context.
//
// A session whose operator must change their password reaches only
// passwordChangeRoute, and its caller carries no grant but the self-service
// one, so the dispatcher refuses everything else as well.
func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := readSessionToken(r)
		if token == "" {
			writeJSONError(w, http.StatusUnauthorized, "missing session")
			return
		}
		hash := auth.HashToken(token)
		rec, ok := s.sessions.Lookup(hash)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "invalid or expired session")
			return
		}
		// Sliding TTL bump (rate-limited to once per minute per session).
		if time.Since(rec.LastSeenAt) > time.Minute {
			_ = s.sessions.Touch(hash, s.cfg.SessionTTL)
		}
		if rec.MustChangePassword && !passwordChangeRoute(r) {
			s.logger.Log("admin", "denied user=%s %s %s reason=password-change-required",
				rec.Username, r.Method, r.URL.Path)
			writeJSONError(w, http.StatusForbidden, errPasswordChangeRequired)
			return
		}
		ctx := context.WithValue(r.Context(), ctxKeyCaller, sessionCaller(rec))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// sessionCaller is the cmdsys caller a session acts as: the operator's
// grants plus selfPasswordGrant, or only selfPasswordGrant while the
// operator must change their password.
func sessionCaller(rec SessionRecord) cmdsys.Caller {
	grants := parseGrants(rec.Grants)
	if rec.MustChangePassword {
		grants = grants[:0]
	}
	return cmdsys.Caller{
		ID:     rec.Username,
		Source: cmdsys.SourceAdminHTTP,
		Grants: append(grants, selfPasswordGrant),
	}
}

// RequireGrant guards a route mounted outside Mount, as pkg/universe mounts
// the diagnostics under /admin/api/diag/: the same-origin check and the
// session lookup every /admin/api route gets, then grant. A request without a
// valid session answers 401, one whose operator lacks grant (or must change
// their password first) 403; h runs only otherwise. Mount the result under
// /admin/, where the session cookie (Path=/admin) is sent.
func (s *Server) RequireGrant(grant cmdsys.Capability, h http.Handler) http.Handler {
	return s.requireSameOrigin(s.requireSession(s.requireGrant(grant, h)))
}

// requireGrant answers 403 unless the caller requireSession stored holds
// grant. It logs every refusal with the operator, route and grant.
func (s *Server) requireGrant(grant cmdsys.Capability, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, _ := callerFrom(r)
		if !cmdsys.Check(caller, grant) {
			s.logf("denied user=%s %s %s reason=missing-grant grant=%s", caller.ID, r.Method, r.URL.Path, grant)
			writeJSONError(w, http.StatusForbidden, "missing "+string(grant)+" grant")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func parseGrants(strs []string) []cmdsys.Grant {
	out := make([]cmdsys.Grant, 0, len(strs))
	for _, s := range strs {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		allow := true
		if strings.HasPrefix(s, "!") {
			allow = false
			s = s[1:]
		}
		out = append(out, cmdsys.Grant{Pattern: s, Allow: allow})
	}
	return out
}

func callerFrom(r *http.Request) (cmdsys.Caller, bool) {
	c, ok := r.Context().Value(ctxKeyCaller).(cmdsys.Caller)
	return c, ok
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

// Request body caps, applied with http.MaxBytesReader before decoding.
// maxCommandBodyBytes bounds a cmdsys verb's arguments, the one admin body
// whose size follows operator input (world-editor objects, broadcast text);
// every verb's arguments today are a few KiB at most. Every other admin body
// has a small fixed shape (login credentials, a log-category toggle) and gets
// maxSmallBodyBytes, the same cap as the player auth service.
const (
	maxSmallBodyBytes   = 64 << 10
	maxCommandBodyBytes = 1 << 20
)

// writeBodyError answers a failed request-body decode: 413 when the body
// exceeded its MaxBytesReader cap (the reader stopped at the cap; logged),
// otherwise 400 with msg.
func (s *Server) writeBodyError(w http.ResponseWriter, r *http.Request, err error, msg string) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		if s.logger != nil {
			s.logger.Log("admin", "body-too-large %s %s limit=%d ip=%s", r.Method, r.URL.Path, tooLarge.Limit, s.clientIP(r))
		}
		writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	writeJSONError(w, http.StatusBadRequest, msg)
}
