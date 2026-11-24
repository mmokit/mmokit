package httpserve

import (
	"fmt"
	"net/url"
	"strings"
)

// Origins is the browser-origin allowlist (--allowed-origins): the one list
// that decides credentialed CORS, the WebSocket upgrade's Origin check and the
// cross-origin check on cookie-authenticated state-changing requests
// (CheckCrossOrigin). Parse it with ParseOrigins; the zero value allows
// nothing.
//
// Entries are exact serialized origins, scheme://host[:port], matched exactly
// after the same normalization the browser applies (lowercase scheme and host,
// default port dropped). There is no wildcard: a credentialed CORS answer must
// echo one exact origin, and a pattern would let a WebSocket accept an origin
// CORS refuses.
type Origins struct {
	list []string            // normalized, in flag order, deduplicated
	set  map[string]struct{} // the same entries
}

// ParseOrigins parses a list of origins. An empty list is valid and allows no
// cross-origin browser access. Any entry that is not exactly an origin
// (a wildcard, a scheme-less host, a path, a query, user info) is an error
// naming it.
func ParseOrigins(entries []string) (Origins, error) {
	o := Origins{set: make(map[string]struct{}, len(entries))}
	for _, e := range entries {
		n, err := normalizeOrigin(e)
		if err != nil {
			return Origins{}, fmt.Errorf("allowed origin %q: %w", e, err)
		}
		if _, dup := o.set[n]; dup {
			continue
		}
		o.set[n] = struct{}{}
		o.list = append(o.list, n)
	}
	return o, nil
}

// Allows reports whether the Origin header value origin is on the list. "null"
// and anything that is not an origin are never allowed.
func (o Origins) Allows(origin string) bool {
	if len(o.set) == 0 || origin == "" {
		return false
	}
	n, err := normalizeOrigin(origin)
	if err != nil {
		return false
	}
	_, ok := o.set[n]
	return ok
}

// Empty reports whether the list allows no cross-origin browser access.
func (o Origins) Empty() bool { return len(o.list) == 0 }

// List returns the normalized entries in flag order. The caller must not
// modify it.
func (o Origins) List() []string { return o.list }

// String renders the list as the comma-separated form the flag reads.
func (o Origins) String() string { return strings.Join(o.list, ",") }

// WebSocketPatterns returns the list as coder/websocket AcceptOptions
// OriginPatterns. That library matches each pattern with path.Match against
// "scheme://host" (lowercased) when the pattern contains "://", so escaping
// path.Match's metacharacters makes each pattern match exactly the origin it
// names, an IPv6 literal's brackets included, and nothing else: the WebSocket
// check then agrees with Allows.
func (o Origins) WebSocketPatterns() []string {
	if len(o.list) == 0 {
		return nil
	}
	out := make([]string, len(o.list))
	for i, n := range o.list {
		out[i] = globEscaper.Replace(n)
	}
	return out
}

var globEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`)

// normalizeOrigin returns s as a serialized origin (RFC 6454 §6.1): lowercase
// scheme://host, with the port only when it is not the scheme's default.
func normalizeOrigin(s string) (string, error) {
	if strings.ContainsAny(s, "*?\\ \t") {
		return "", fmt.Errorf("not an origin: wildcards and spaces are not allowed; list each origin exactly, e.g. https://play.example.com")
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("not an origin: %v", err)
	}
	if u.Scheme == "" || u.Host == "" || u.Opaque != "" {
		return "", fmt.Errorf("not an origin: want scheme://host[:port], e.g. https://play.example.com")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("not an origin: an origin has no user info, path, query or fragment")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("not an origin: empty host")
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + host + ":" + port, nil
	}
	return scheme + "://" + host, nil
}
