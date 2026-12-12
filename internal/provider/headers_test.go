package provider

import (
	"net/http"
	"testing"
)

func clientHeaders() http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer sk-eg-gateway-key")
	h.Set("X-Session-Id", "sess")
	h.Set("User-Agent", "harness/1.0")
	h.Set("Accept-Encoding", "br, gzip")
	h.Set("Content-Length", "42")
	h.Set("Cookie", "admin=1")
	h.Set("Idempotency-Key", "idem")
	h.Set("X-EG-Retry", "false")
	h.Set("Connection", "close")
	h.Set("X-Trace", "t1")
	return h
}

func TestForwardClientHeadersNoRulePassesEverythingElse(t *testing.T) {
	got := ForwardClientHeaders(clientHeaders(), nil)
	for _, k := range []string{"X-Session-Id", "User-Agent", "X-Trace"} {
		if _, ok := got[k]; !ok {
			t.Fatalf("%s should be forwarded without a rule: %v", k, got)
		}
	}
	for _, k := range []string{"Authorization", "Accept-Encoding", "Content-Length",
		"Cookie", "Idempotency-Key", "X-EG-Retry", "Connection"} {
		if _, ok := got[k]; ok {
			t.Fatalf("%s must never be forwarded: %v", k, got)
		}
	}
}

func TestForwardClientHeadersRuleNarrows(t *testing.T) {
	rules := &HeaderRules{Request: &HeaderFilter{Allow: []string{"x-session-*"}}}
	got := ForwardClientHeaders(clientHeaders(), rules)
	if _, ok := got["X-Session-Id"]; !ok {
		t.Fatalf("allowed header missing: %v", got)
	}
	if _, ok := got["User-Agent"]; ok {
		t.Fatalf("a rule must narrow the passthrough: %v", got)
	}
}

func TestForwardClientHeadersDenyRunsOnPassthrough(t *testing.T) {
	rules := &HeaderRules{Request: &HeaderFilter{Deny: []string{"x-session-*"}}}
	got := ForwardClientHeaders(clientHeaders(), rules)
	if _, ok := got["X-Session-Id"]; ok {
		t.Fatalf("denied header still forwarded: %v", got)
	}
	if _, ok := got["X-Trace"]; !ok {
		t.Fatalf("deny must keep everything else: %v", got)
	}
}

func TestMergeClientHeadersAdapterWins(t *testing.T) {
	in := map[string]string{"X-Session-Id": "adapter"}
	got := MergeClientHeaders(in, clientHeaders(), nil)
	if got["X-Session-Id"] != "adapter" {
		t.Fatalf("adapter header overwritten: %v", got)
	}
	if _, ok := got["X-Trace"]; !ok {
		t.Fatalf("client header not merged: %v", got)
	}
}
