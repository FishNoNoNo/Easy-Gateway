package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

var patternCache sync.Map // string -> *regexp.Regexp

// compileHeaderPattern builds a case-insensitive matcher where '*' is any run
// of characters (including empty).
func compileHeaderPattern(p string) (*regexp.Regexp, error) {
	if p == "" {
		return nil, fmt.Errorf("empty pattern")
	}
	if v, ok := patternCache.Load(p); ok {
		return v.(*regexp.Regexp), nil
	}
	parts := strings.Split(strings.ToLower(p), "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	re, err := regexp.Compile("^" + strings.Join(parts, ".*") + "$")
	if err != nil {
		return nil, err
	}
	patternCache.Store(p, re)
	return re, nil
}

// MatchHeader reports whether name matches a wildcard pattern (case-insensitive).
func MatchHeader(pattern, name string) bool {
	re, err := compileHeaderPattern(pattern)
	if err != nil {
		return false
	}
	return re.MatchString(strings.ToLower(name))
}

// droppedRequestHeaders are never forwarded from the client to an upstream,
// whether or not the adapter declares headerRules. Three groups:
//
//   - hop-by-hop headers (RFC 9110 §7.6.1): they describe the client-gateway
//     connection, and HTTP/2 rejects several of them outright.
//   - framing headers Go owns: the outbound body is rebuilt, so the client's
//     Content-Length would describe the wrong bytes, and Host names the gateway.
//   - gateway headers: the client's Authorization carries the gateway key and
//     must never reach a third party; X-EG-* and Idempotency-Key are control
//     headers for this gateway; Cookie belongs to the admin session.
//
// Accept-Encoding is dropped for a mechanical reason: when the outbound request
// carries it, Go's transport stops decompressing the response transparently, so
// a gzip/brotli body would reach the SSE scanner as compressed bytes. Dropping
// it lets Go negotiate and decompress on our behalf.
var droppedRequestHeaders = map[string]bool{
	"connection":          true,
	"keep-alive":          true,
	"proxy-connection":    true,
	"proxy-authenticate":  true,
	"proxy-authorization": true,
	"te":                  true,
	"trailer":             true,
	"transfer-encoding":   true,
	"upgrade":             true,
	"content-length":      true,
	"host":                true,
	"accept-encoding":     true,
	"authorization":       true,
	// x-api-key is the gateway credential when an Anthropic client presents
	// it; an adapter that needs it upstream declares its own value via auth.
	"x-api-key":       true,
	"cookie":          true,
	"idempotency-key": true,
}

// ForwardClientHeaders selects the client headers that may reach the upstream.
// Without a rule every header outside droppedRequestHeaders passes through;
// with a rule the filter runs on that same set, so a rule narrows the default
// rather than starting from nothing.
func ForwardClientHeaders(client http.Header, rules *HeaderRules) map[string]string {
	out := make(map[string]string, len(client))
	for k, vs := range client {
		if len(vs) == 0 {
			continue
		}
		lk := strings.ToLower(k)
		if droppedRequestHeaders[lk] || strings.HasPrefix(lk, "x-eg-") {
			continue
		}
		out[k] = vs[0]
	}
	if rules != nil && rules.Request != nil {
		out = FilterHeaders(rules.Request, out)
	}
	return out
}

// MergeClientHeaders folds the forwardable client headers into the headers the
// adapter already set; adapter-declared headers win.
func MergeClientHeaders(in map[string]string, client http.Header, rules *HeaderRules) map[string]string {
	if in == nil {
		in = map[string]string{}
	}
	for k, v := range ForwardClientHeaders(client, rules) {
		if _, exists := in[k]; exists {
			continue
		}
		in[k] = v
	}
	return in
}

// FilterHeaders applies a HeaderFilter to header values. A nil filter returns
// the input unchanged. Filtering runs before any Go-injected headers are added.
func FilterHeaders(f *HeaderFilter, in map[string]string) map[string]string {
	if f == nil {
		return in
	}
	out := make(map[string]string, len(in))
	if len(f.Allow) > 0 {
		for k, v := range in {
			for _, p := range f.Allow {
				if MatchHeader(p, k) {
					out[k] = v
					break
				}
			}
		}
		return out
	}
	for k, v := range in {
		drop := false
		for _, p := range f.Deny {
			if MatchHeader(p, k) {
				drop = true
				break
			}
		}
		if !drop {
			out[k] = v
		}
	}
	return out
}
