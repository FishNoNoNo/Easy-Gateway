// Package ssrf validates absolute URLs before the gateway dials them. The check
// runs on the literal URL and again inside a dialer control hook on the IP
// actually connected to; the second check defeats DNS rebinding.
package ssrf

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// ErrBlocked is returned for a disallowed destination.
type ErrBlocked struct{ Reason string }

func (e *ErrBlocked) Error() string { return "ssrf: " + e.Reason }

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
	// so this is a fast rejection, not the only line of defence.
	ips, err := net.LookupIP(host)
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

// Control is the dialer control hook. It receives the raw address string
// "ip:port" resolved at dial time.
func Control(allowPrivate bool) func(network, address string, c interface{}) error {
	return func(network, address string, _ interface{}) error {
		if allowPrivate {
			return nil
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return &ErrBlocked{Reason: "bad dial address"}
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return &ErrBlocked{Reason: "dial target is not an IP"}
		}
		if forbiddenIP(ip) {
			return &ErrBlocked{Reason: fmt.Sprintf("dial target %s is not allowed", ip)}
		}
		return nil
	}
}
