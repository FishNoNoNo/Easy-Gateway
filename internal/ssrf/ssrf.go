// Package ssrf validates absolute URLs before the gateway dials them. The check
// runs on the literal URL and again inside a dialer control hook on the IP
// actually connected to; the second check defeats DNS rebinding.
package ssrf

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrBlocked is returned for a disallowed destination.
type ErrBlocked struct{ Reason string }

func (e *ErrBlocked) Error() string { return "ssrf: " + e.Reason }

// dnsTTL bounds how long a resolved host is trusted. It is short enough that a
// rebinding attempt is re-resolved regularly, and long enough that a busy
// provider host costs one lookup per minute rather than one per request.
const dnsTTL = 60 * time.Second

// maxDNSEntries caps the cache so a request stream naming many distinct hosts
// cannot grow it without bound.
const maxDNSEntries = 4096

type dnsEntry struct {
	ips     []net.IP
	expires time.Time
}

var (
	dnsMu    sync.Mutex
	dnsCache = map[string]dnsEntry{}
)

// lookupCached resolves host, reusing a result for dnsTTL. A failed lookup is
// not cached: the dialer reports the real error.
func lookupCached(host string) ([]net.IP, error) {
	now := time.Now()
	dnsMu.Lock()
	if e, ok := dnsCache[host]; ok && now.Before(e.expires) {
		dnsMu.Unlock()
		return e.ips, nil
	}
	dnsMu.Unlock()

	ips, err := net.LookupIP(host)
	if err != nil {
		return nil, err
	}
	// Copy: the slice is shared with every caller for the TTL.
	cached := append([]net.IP(nil), ips...)
	dnsMu.Lock()
	if len(dnsCache) >= maxDNSEntries {
		// Drop expired entries; if none expired, drop the whole map rather than
		// evicting one by one. This is a safety valve, not a hot path.
		for k, e := range dnsCache {
			if now.After(e.expires) {
				delete(dnsCache, k)
			}
		}
		if len(dnsCache) >= maxDNSEntries {
			dnsCache = map[string]dnsEntry{}
		}
	}
	dnsCache[host] = dnsEntry{ips: cached, expires: now.Add(dnsTTL)}
	dnsMu.Unlock()
	return cached, nil
}

// CheckURL validates scheme and host address ranges.
func CheckURL(raw string, allowPrivate bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return &ErrBlocked{Reason: "invalid url"}
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return &ErrBlocked{Reason: "scheme must be http or https"}
	}
	host := u.Hostname()
	if host == "" {
		return &ErrBlocked{Reason: "missing host"}
	}
	if allowPrivate {
		return nil
	}
	if isLiteral(host) {
		ip := net.ParseIP(host)
		if ip != nil && forbiddenIP(ip) {
			return &ErrBlocked{Reason: "destination IP is not allowed"}
		}
		return nil
	}
	// Resolve and check every address. The dialer re-checks post-resolution,
	// so this is a fast rejection, not the only line of defence. The lookup is
	// cached: without it every request to a provider pays a DNS round trip,
	// and a hijacked DNS answer would only be caught by the dialer anyway.
	ips, err := lookupCached(host)
	if err != nil {
		// Let the dial fail naturally rather than leaking DNS details.
		return nil
	}
	for _, ip := range ips {
		if forbiddenIP(ip) {
			return &ErrBlocked{Reason: "destination resolves to a private address"}
		}
	}
	return nil
}

func isLiteral(host string) bool {
	return strings.Contains(host, ":") || net.ParseIP(host) != nil
}

// forbiddenIP rejects loopback, private, link-local, multicast, and
// unspecified addresses.
func forbiddenIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	// 100.64.0.0/10 (CGNAT) and 169.254.169.254 (cloud metadata) are commonly
	// reachable from inside a VPC.
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		if v4[0] == 169 && v4[1] == 254 {
			return true
		}
	}
	return false
}

// Control returns the dialer control hook. It receives the raw "ip:port"
// resolved at dial time, which is the address the connection will actually be
// made to — so it sees through DNS rebinding, unlike the literal-URL check.
//
// The returned function matches net.Dialer.Control.
func Control(allowPrivate bool) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		if allowPrivate {
			return nil
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return &ErrBlocked{Reason: "bad dial address"}
		}
		ip := net.ParseIP(host)
		if ip == nil {
			// The dialer hands Control the resolved IP, never a name.
			return &ErrBlocked{Reason: "dial target is not an IP"}
		}
		if forbiddenIP(ip) {
			return &ErrBlocked{Reason: fmt.Sprintf("dial target %s is not allowed", ip)}
		}
		return nil
	}
}
