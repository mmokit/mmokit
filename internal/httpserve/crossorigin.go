package httpserve

import (
	"errors"
	"net/http"
)

// sameOrigin is net/http's cross-origin protection with no trusted origins
// and no bypass patterns: it allows only same-origin and non-browser
// requests. Its zero value is ready to use and Check is safe for concurrent
// use.
var sameOrigin http.CrossOriginProtection

// ErrCrossOrigin is the error CheckCrossOrigin returns for a refused request.
var ErrCrossOrigin = errors.New("cross-origin request refused")

// CheckCrossOrigin is the CSRF check for cookie-authenticated routes. It
// returns ErrCrossOrigin when r is a state-changing request a browser sent
// from a page that may not make it, and nil otherwise. Every cookie-
// authenticated listener in mmokit calls it before its handler runs; the
// caller answers 403 and logs the refusal.
//
// The rule is net/http's CrossOriginProtection (Go 1.25), with the
// --allowed-origins list as its trusted origins, matched by Allows:
//
//   - GET, HEAD and OPTIONS are never refused. A handler must not change
//     state on them.
//   - Sec-Fetch-Site "same-origin" or "none" (the user's own navigation) is
//     allowed. Every browser has sent this header since 2023.
//   - Without Sec-Fetch-Site, an Origin whose host[:port] equals the
//     request's Host is allowed. The scheme is not compared, because Host
//     carries none and r.TLS says nothing behind a TLS-terminating proxy;
//     only a browser that predates Sec-Fetch-Site reaches this rule, and
//     HSTS closes the http-to-https case it leaves.
//   - A request with neither Sec-Fetch-Site nor Origin is allowed: browsers
//     send Origin on every cross-origin POST, so it is either same-origin
//     from an old browser or a non-browser client (the C# SDK, the Go bots,
//     curl) that carries its cookie by hand and cannot be forged into
//     sending it by a web page.
//   - Otherwise (Sec-Fetch-Site "cross-site" or "same-site", or a foreign
//     Origin, "null" included) it is allowed only when o allows the Origin.
//
// "same-site" is refused because SameSite=Strict does not stop it: a page on
// another port or subdomain of the same site is same-site, and the browser
// sends a Strict cookie with its requests.
//
// The zero Origins trusts no other origin: same-origin only. The admin plane
// passes it, because the admin listener serves no CORS, so no other origin
// can use its API legitimately.
func (o Origins) CheckCrossOrigin(r *http.Request) error {
	if sameOrigin.Check(r) == nil || o.Allows(r.Header.Get("Origin")) {
		return nil
	}
	return ErrCrossOrigin
}
