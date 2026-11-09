package aibots

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// This mirrors pkg/middlewares/wafqueue/realip.go, adapted to a small prefix slice (the AI bots
// monitor has no large CIDR trie — it only needs the real client IP for LOGGING a match, never to
// key a block, so a linear scan over a handful of trusted-proxy prefixes is ample).
//
// A header value is only trusted when the immediate peer (RemoteAddr) is a member of the
// trusted-proxy set; otherwise the peer address itself is used. This avoids attributing a match
// to a CDN/proxy edge IP instead of the real client (same principle as the WAF real-IP fix).

// DefaultRealIPHeaders is the ordered default list of headers consulted for the real client IP.
var DefaultRealIPHeaders = []string{"CF-Connecting-IP", "X-Real-Ip", "X-Forwarded-For"}

// RealIPResolver resolves the real client IP from a request, honouring a trusted-proxy allowlist.
type RealIPResolver struct {
	headers []string
	trusted []netip.Prefix
}

// NewRealIPResolver builds a resolver. Empty headers ⇒ DefaultRealIPHeaders. Unparseable trusted
// entries are skipped.
func NewRealIPResolver(headers, trustedProxies []string) *RealIPResolver {
	hs := headers
	if len(hs) == 0 {
		hs = DefaultRealIPHeaders
	}
	var trusted []netip.Prefix
	for _, s := range trustedProxies {
		if p, ok := parsePrefix(s); ok {
			trusted = append(trusted, p)
		}
	}
	return &RealIPResolver{headers: hs, trusted: trusted}
}

// Resolve returns the real client IP. It never errors: on any ambiguity it falls back to the peer
// address.
func (r *RealIPResolver) Resolve(req *http.Request) netip.Addr {
	peer := peerAddr(req.RemoteAddr)
	if peer.IsValid() && r.trustedContains(peer) {
		for _, h := range r.headers {
			v := req.Header.Get(h)
			if v == "" {
				continue
			}
			if addr, ok := firstTrustworthyIP(v); ok {
				return addr
			}
		}
	}
	return peer
}

func (r *RealIPResolver) trustedContains(addr netip.Addr) bool {
	a := addr.Unmap()
	for _, p := range r.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func parsePrefix(s string) (netip.Prefix, bool) {
	if s == "" {
		return netip.Prefix{}, false
	}
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), true
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), true
	}
	return netip.Prefix{}, false
}

func peerAddr(remoteAddr string) netip.Addr {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	host = strings.TrimSpace(host)
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap()
	}
	return netip.Addr{}
}

func firstTrustworthyIP(v string) (netip.Addr, bool) {
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if h, _, err := net.SplitHostPort(part); err == nil {
			part = h
		}
		if addr, err := netip.ParseAddr(part); err == nil {
			return addr.Unmap(), true
		}
	}
	return netip.Addr{}, false
}
