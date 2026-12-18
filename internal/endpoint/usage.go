package endpoint

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

// ParseUsagePath reads the usage counters a ModelSpec/Endpoint declares with
// provider.UsagePath out of a JSON response body. Upstreams that report their
// usage outside the OpenAI chat shape (DashScope's usage.characters / usage.seconds,
// for instance) are handled by declaring the paths in the adapter instead of
// writing a hook that copies numbers by hand.
//
// Only non-zero fields are populated. Path syntax is dots plus array indexes,
// e.g. "output.usage[0].chars".
func ParseUsagePath(body []byte, path *provider.UsagePath) protocol.Usage {
	if path == nil || len(bytes.TrimSpace(body)) == 0 {
		return protocol.Usage{}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return protocol.Usage{}
	}
	var u protocol.Usage
	setInt := func(dst *int64, p string) {
		if p == "" {
			return
		}
		if v, ok := lookupJSON(doc, p); ok {
			if n, ok := usageNumber(v); ok && n != 0 {
				*dst = int64(n)
			}
		}
	}
	setFloat := func(dst *float64, p string) {
		if p == "" {
			return
		}
		if v, ok := lookupJSON(doc, p); ok {
			if n, ok := usageNumber(v); ok && n != 0 {
				*dst = n
			}
		}
	}
	setInt(&u.Input, path.Input)
	setInt(&u.Output, path.Output)
	setInt(&u.Cached, path.Cached)
	setInt(&u.CacheWrite, path.CacheWrite)
	setInt(&u.Reasoning, path.Reasoning)
	setFloat(&u.Duration, path.AudioDuration)
	setInt(&u.Chars, path.Chars)
	setInt(&u.Images, path.Images)
	return u
}

// RawUsageOf decodes a response body and returns the object under key as the
// upstream reported it, without mapping any fields. Each format names its
// usage object differently ("usage" for OpenAI/Anthropic, "usageMetadata" for
// Gemini), so the caller passes the key.
func RawUsageOf(body []byte, key string) map[string]any {
	var doc map[string]any
	if json.Unmarshal(body, &doc) != nil {
		return nil
	}
	m, _ := doc[key].(map[string]any)
	return m
}

// copyMap returns a shallow copy of m, so a later map rewrite in the caller
// cannot mutate the raw usage captured earlier.
func copyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// mergeMaps returns a map with prev's keys overlaid by next's. Stream frames
// often split one usage object across events (Anthropic: message_start has
// input, message_delta has output), so the raw copy accumulates instead of
// being replaced.
func mergeMaps(prev, next map[string]any) map[string]any {
	if len(prev) == 0 {
		return copyMap(next)
	}
	out := copyMap(prev)
	for k, v := range next {
		out[k] = v
	}
	return out
}

// MergeDeclaredUsage folds declared usage onto parsed usage: a declared
// non-zero counter overrides what the format parser read, because the
// declaration is the adapter's explicit word on where the counter lives.
func MergeDeclaredUsage(dst *protocol.Usage, d protocol.Usage) {
	if d.Input != 0 {
		dst.Input = d.Input
	}
	if d.Output != 0 {
		dst.Output = d.Output
	}
	if d.Cached != 0 {
		dst.Cached = d.Cached
	}
	if d.CacheWrite != 0 {
		dst.CacheWrite = d.CacheWrite
	}
	if d.Reasoning != 0 {
		dst.Reasoning = d.Reasoning
	}
	if d.Duration != 0 {
		dst.Duration = d.Duration
	}
	if d.Chars != 0 {
		dst.Chars = d.Chars
	}
	if d.Images != 0 {
		dst.Images = d.Images
	}
}

// lookupJSON walks a decoded JSON document by a dotted path with optional
// array indexes: "usage.prompt_tokens", "output.choices[0].chars".
func lookupJSON(doc any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}
	cur := doc
	for _, seg := range strings.Split(path, ".") {
		if seg == "" {
			continue
		}
		name := seg
		rest := ""
		if i := strings.IndexByte(seg, '['); i >= 0 {
			name, rest = seg[:i], seg[i:]
		}
		if name != "" {
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			v, ok := m[name]
			if !ok {
				return nil, false
			}
			cur = v
		}
		for rest != "" {
			if rest[0] != '[' {
				return nil, false
			}
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return nil, false
			}
			idx, err := strconv.Atoi(rest[1:end])
			if err != nil || idx < 0 {
				return nil, false
			}
			arr, ok := cur.([]any)
			if !ok || idx >= len(arr) {
				return nil, false
			}
			cur = arr[idx]
			rest = rest[end+1:]
		}
	}
	return cur, cur != nil
}

// usageNumber reads a numeric JSON value, accepting a numeric string too
// (some upstreams quote counters).
func usageNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}
