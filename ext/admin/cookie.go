package admin

import (
	"net/http"
	"time"
)

// cookieName is the admin session cookie. Distinct from the game-auth cookie
// so the two domains don't collide on shared hosts.
const cookieName = "admin_session"

// CookieOpts controls cookie attributes for both writes and reads.
type CookieOpts struct {
	Domain   string // empty = host-only
	Path     string // default "/admin"
	Secure   bool   // true unless Config.DevInsecureCookie
	SameSite http.SameSite
}

func defaultCookieOpts() CookieOpts {
	return CookieOpts{
		Path:     "/admin",
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	}
}

func setSessionCookie(w http.ResponseWriter, opts CookieOpts, token string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    token,
		Domain:   opts.Domain,
		Path:     opts.Path,
		Expires:  time.Now().Add(ttl),
		MaxAge:   int(ttl.Seconds()),
		HttpOnly: true,
		Secure:   opts.Secure,
		SameSite: opts.SameSite,
	})
}

func clearSessionCookie(w http.ResponseWriter, opts CookieOpts) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Domain:   opts.Domain,
		Path:     opts.Path,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   opts.Secure,
		SameSite: opts.SameSite,
	})
}

func readSessionToken(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return c.Value
}
