package provider

import (
	"fmt"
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
