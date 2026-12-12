package e2e

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// Two endpoints so a failover would be visible, plus an onClientRequest that
// counts its calls.
const failoverAdapter = `defineProvider({
  apiVersion: 1, id: 'fo', name: 'FO', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'fo-a', kind: 'chat',
    endpoints: [
      { format: 'openai', path: '/chat/completions' },
      { format: 'anthropic', path: '/anthropic/v1/messages' }
    ],
    pricing: { currency: 'USD', inputPerMTok: 1 }
  }],
  hooks: ['onClientRequest'],
  onClientRequest(ctx) { ctx.state.hits = (ctx.state.hits || 0) + 1 }
})`

// TestEndToEndRejectedRequestDoesNotFailOver: a request the upstream rejects
// (4xx) is final. The gateway must not replay it against the model's second
// endpoint, which would run onClientRequest twice for one client call.
func TestEndToEndRejectedRequestDoesNotFailOver(t *testing.T) {
	var hits int32
	var paths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		paths = append(paths, r.URL.Path)
		w.WriteHeader(402)
		_, _ = w.Write([]byte(`{"error":{"message":"insufficient balance"}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"fo": failoverAdapter}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"fo-a","messages":[]}`)
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hit %d times (%v), want 1: one client request, one upstream call", got, paths)
	}
	if resp.StatusCode/100 != 4 {
		t.Fatalf("status %d body %s, want a 4xx for an upstream refusal", resp.StatusCode, body)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 || rows[0].RetryCount != 0 {
		t.Fatalf("request rows: %+v", rows)
	}
}

// TestEndToEndUpstreamErrorDoesNotFailOver: an upstream 5xx that the status
// table does not classify as retriable (501 is ClassUpstream, not overload) is
// final for the endpoint list. Before this, the engine walked on to the second
// endpoint, so one client call produced two upstream calls and two
// onClientRequest runs.
func TestEndToEndUpstreamErrorDoesNotFailOver(t *testing.T) {
	var hits int32
	var paths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		paths = append(paths, r.URL.Path)
		w.WriteHeader(501)
		_, _ = w.Write([]byte(`{"error":{"message":"not implemented"}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"fo": failoverAdapter}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"fo-a","messages":[]}`)
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("upstream hit %d times (%v), want 1", got, paths)
	}
	if resp.StatusCode != 502 {
		t.Fatalf("status %d body %s, want 502 for an upstream 5xx", resp.StatusCode, body)
	}
}
