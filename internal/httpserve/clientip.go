package httpserve

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"
)

// ParseTrustedProxies parses a comma-separated list of reverse-proxy networks
// (--trusted-proxies). Each entry is a CIDR prefix ("10.0.0.0/8",
// "2001:db8::/32") or a bare address, which means that one host (/32 or
// /128). Whitespace and empty entries are ignored, so "" is the empty list:
// trust no proxy. Any other entry is an error naming it.
func ParseTrustedProxies(csv string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, entry := range SplitList(csv) {
		if p, err := netip.ParsePrefix(entry); err == nil {
			if p.Addr().Zone() != "" {
				return nil, fmt.Errorf("trusted proxy %q: a zone is not allowed", entry)
			}
			out = append(out, normalizePrefix(p))
			continue
		}
		a, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: not a CIDR prefix or an IP address", entry)
		}
		if a.Zone() != "" {
			return nil, fmt.Errorf("trusted proxy %q: a zone is not allowed", entry)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// normalizePrefix masks p and rewrites an IPv4-mapped IPv6 prefix
// (::ffff:10.0.0.0/104) as the IPv4 prefix it denotes, because ClientIP
// compares unmapped addresses.
func normalizePrefix(p netip.Prefix) netip.Prefix {
	a := p.Addr()
	if a.Is4In6() && p.Bits() >= 96 {
		return netip.PrefixFrom(a.Unmap(), p.Bits()-96).Masked()
	}
	return p.Masked()
}

// FormatPrefixes renders prefixes as the comma-separated form
// ParseTrustedProxies reads, for startup logs.
func FormatPrefixes(prefixes []netip.Prefix) string {
	parts := make([]string, len(prefixes))
	for i, p := range prefixes {
		parts[i] = p.String()
	}
	return strings.Join(parts, ",")
}

// ClientIP returns the address of the client that sent r.
//
// The direct peer (r.RemoteAddr) is the client unless it is a trusted proxy.
// X-Forwarded-For is client-controlled text up to the hop the first trusted
// proxy appended, so it is read only when the peer is trusted, and then from
// the right: each trusted proxy appends the address it received the request
// from, so the first hop, walking leftwards, that is not itself a trusted
// proxy is the client. Hops to its left were written by the client and are
// ignored. If every hop is trusted the leftmost one is the client (a request
// that originated inside the proxy tier). If a hop cannot be parsed before an
// untrusted one is found, the header was not written by a trusted proxy and
// the nearest trusted address already walked is returned: never an address
// the client could have chosen.
//
// Several X-Forwarded-For header lines are read as one list in order. A hop
// may carry a port, IPv6 brackets or a zone; the zone is dropped, and
// IPv4-mapped IPv6 addresses compare as IPv4. The standardised Forwarded
// header (RFC 7239) is not read. With no trusted proxies the header is never
// consulted. The zero Addr means RemoteAddr itself was unparseable.
func ClientIP(r *http.Request, trusted []netip.Prefix) netip.Addr {
	peer := parseHop(r.RemoteAddr)
	if !peer.IsValid() || !isTrusted(peer, trusted) {
		return peer
	}
	hops := forwardedHops(r.Header.Values("X-Forwarded-For"))
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		a := parseHop(hops[i])
		if !a.IsValid() {
			return client
		}
		client = a
		if !isTrusted(a, trusted) {
			return a
		}
	}
	return client
}

// forwardedHops splits every X-Forwarded-For line into its comma-separated
// hops, in order, trimmed, dropping empties.
func forwardedHops(lines []string) []string {
	var hops []string
	for _, line := range lines {
		hops = append(hops, SplitList(line)...)
	}
	return hops
}

// parseHop parses one address as it appears in RemoteAddr or an
// X-Forwarded-For hop: "1.2.3.4", "1.2.3.4:5678", "2001:db8::1",
// "[2001:db8::1]", "[2001:db8::1]:443", optionally with a zone. It returns the
// zero Addr for anything else ("unknown", an obfuscated identifier).
func parseHop(s string) netip.Addr {
	var a netip.Addr
	if ap, err := netip.ParseAddrPort(s); err == nil {
		a = ap.Addr()
	} else if v, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")); err == nil {
		a = v
	} else {
		return netip.Addr{}
	}
	return a.WithZone("").Unmap()
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// SplitList splits a comma-separated flag value, trimming whitespace and
// dropping empty entries.
func SplitList(csv string) []string {
	var out []string
	for _, p := range strings.Split(csv, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
