package e2e

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The opencode adapter's peak/off-peak pricing must actually reach settlement.
// It writes ctx.state.peak in onClientRequest and quotes in beforeSettle.
const peakPricingAdapter = `defineProvider({
  apiVersion: 1, id: 'pk', name: 'PK', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{ id: 'pk-a', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/chat/completions' }],
    pricing: { currency: 'USD', inputPerMTok: 2, outputPerMTok: 8 } }],
  hooks: ['onClientRequest', 'beforeSettle'],
  onClientRequest(ctx) { ctx.state.mult = 2 },
  beforeSettle(ctx) {
    const p = ctx.pricing || {}
    const u = ctx.usage || {}
    const m = (ctx.state && ctx.state.mult) || 1
    return {
      micros: Math.round(((u.input || 0) * (p.inputPerMTok || 0) + (u.output || 0) * (p.outputPerMTok || 0)) * m),
      currency: p.currency || 'USD',
    }
  }
})`

func TestEndToEndPeakPricingDoubles(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1000000,"completion_tokens":0}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"pk": peakPricingAdapter}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"pk-a","messages":[]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	// 1M tokens * 2 micro-USD/Mtok = 2,000,000; peak doubles it.
	if got := h.usedMicros(t); got != 4_000_000 {
		t.Fatalf("charged %d micros, want 4000000 (2x peak)", got)
	}
}
