package e2e

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A header set with an adapter that also declares a rule. Both cases must reach
// the upstream, and the gateway key must never ride along.
const headerRulesAdapter = `defineProvider({
  apiVersion: 1, id: 'hr', name: 'HR', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{ id: 'hr-a', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/chat/completions' }],
    pricing: { currency: 'USD', inputPerMTok: 1 },
    streamUsage: true }],
  headerRules: { request: { allow: ['x-session-*', 'x-custom'] } },
  hooks: ['onClientRequest'],
  onClientRequest(ctx) {
    // lowercase spelling, like providers/opencode.js
    ctx.request.headers['x-opencode-session'] = ctx.request.headers['x-session-id']
  }
})`

const noRulesAdapter = `defineProvider({
  apiVersion: 1, id: 'nr', name: 'NR', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{ id: 'nr-a', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/chat/completions' }],
    pricing: { currency: 'USD', inputPerMTok: 1 } }],
  hooks: ['onClientRequest'],
  onClientRequest(ctx) {
    ctx.request.headers['x-opencode-session'] = ctx.request.headers['x-session-id']
  }
})`

func postWithHeaders(t *testing.T, h *harness, body string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest("POST", h.srv.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.gatewayKey)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// TestEndToEndHeaderPassthroughWithoutRules pins the default: no rule means
// every client header is forwarded, minus the headers the gateway owns.
func TestEndToEndHeaderPassthroughWithoutRules(t *testing.T) {
	var seen http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"nr": noRulesAdapter}, up.URL)
	resp, body := postWithHeaders(t, h, `{"model":"nr-a","messages":[]}`, map[string]string{
		"X-Session-Id": "sess-1",
		"X-Custom":     "kept",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if got := seen.Get("X-Session-Id"); got != "sess-1" {
		t.Fatalf("X-Session-Id not forwarded without a rule: %q", got)
	}
	if got := seen.Get("X-Custom"); got != "kept" {
		t.Fatalf("X-Custom not forwarded without a rule: %q", got)
	}
	// The hook reads the header case-insensitively.
	if got := seen.Get("X-Opencode-Session"); got != "sess-1" {
		t.Fatalf("hook did not read the header case-insensitively: %q", got)
	}
	if got := seen.Get("Authorization"); got != "Bearer sk-upstream" {
		t.Fatalf("upstream auth = %q, want the provider key", got)
	}
}

// TestEndToEndHeaderRuleNarrowsPassthrough pins the rule semantics: a rule
// narrows the default passthrough instead of starting from nothing.
func TestEndToEndHeaderRuleNarrowsPassthrough(t *testing.T) {
	var seen http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"hr": headerRulesAdapter}, up.URL)
	resp, body := postWithHeaders(t, h, `{"model":"hr-a","messages":[]}`, map[string]string{
		"X-Session-Id": "sess-1",
		"X-Dropped":    "no",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if got := seen.Get("X-Session-Id"); got != "sess-1" {
		t.Fatalf("allowed header dropped: %q", got)
	}
	if got := seen.Get("X-Opencode-Session"); got != "sess-1" {
		t.Fatalf("hook-written header missing: %q", got)
	}
	if got := seen.Get("X-Dropped"); got != "" {
		t.Fatalf("header outside the allow list was forwarded: %q", got)
	}
}

// TestEndToEndGatewayKeyNeverForwarded: the client's Authorization is consumed
// by authentication and must not reach the upstream, with or without rules.
func TestEndToEndGatewayKeyNeverForwarded(t *testing.T) {
	var auths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"hr": headerRulesAdapter, "nr": noRulesAdapter}, up.URL)
	for _, model := range []string{"hr-a", "nr-a"} {
		auths = nil
		resp, body := postWithHeaders(t, h, `{"model":"`+model+`","messages":[]}`, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: status %d %s", model, resp.StatusCode, body)
		}
		for _, a := range auths {
			if strings.Contains(a, "sk-eg-") || strings.Contains(a, h.gatewayKey) {
				t.Fatalf("%s: gateway key leaked upstream: %q", model, a)
			}
		}
	}
}

// TestEndToEndStreamSurvivesForwardedHeaders: with a rule, the client's
// Accept-Encoding must not reach the upstream, or Go stops decompressing and
// the SSE scanner reads gzip bytes.
func TestEndToEndStreamSurvivesForwardedHeaders(t *testing.T) {
	var enc atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc.Store(r.Header.Get("Accept-Encoding"))
		w.Header().Set("Content-Type", "text/event-stream")
		// Compress like a real edge would; Go only decompresses transparently
		// when the request did not ask for an encoding itself.
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		for _, f := range []string{
			`data: {"choices":[{"delta":{"content":"a"}}]}`,
			`data: {"choices":[{"delta":{"content":"b"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
			"data: [DONE]",
		} {
			_, _ = gz.Write([]byte(f + "\n\n"))
			_ = gz.Flush()
			w.(http.Flusher).Flush()
		}
		_ = gz.Close()
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"hr": headerRulesAdapter}, up.URL)
	resp, body := postWithHeaders(t, h, `{"model":"hr-a","stream":true,"messages":[]}`, map[string]string{
		"Accept-Encoding": "br, gzip",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if got, _ := enc.Load().(string); strings.Contains(got, "br") {
		t.Fatalf("the client's Accept-Encoding leaked upstream (%q): Go will not decompress the stream", got)
	}
	s := string(body)
	if !strings.Contains(s, `"content":"a"`) || !strings.Contains(s, "[DONE]") {
		t.Fatalf("stream was not decompressed/passed through: %q", s)
	}
}
