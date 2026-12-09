package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/store"
)

// Exactly providers/vcube-video.js: pricing.currency=CNY, reserve from a helper,
// beforeSettle echoes reserve with NO currency field.
const probeVcubeAdapter = `defineProvider({
  apiVersion: 1, id: 'pv', name: 'PV', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'pv-a', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/videos' }],
    pricing: { currency: 'CNY' } }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream', 'beforeSettle'],
  onClientRequest(ctx) {
    ctx.async.enabled = true;
    ctx.reserve = { micros: settle(ctx) };
  },
  beforeRequestUpstream(ctx) {
    if (ctx.stage === 'poll') {
      return { method: 'GET', url: ctx.provider.baseUrl + '/v1/tasks/' + ctx.async.jobId };
    }
    return { method: 'POST', url: ctx.provider.baseUrl + '/v1/videos', body: ctx.body };
  },
  afterRequestUpstream(ctx) {
    if (ctx.stage === 'create') return { jobId: 'u1', status: 'queued' };
    const r = ctx.response.json || {};
    if (r.status === 'done') return { status: 'completed', progress: 100, urls: ['https://cdn/v.mp4'], settle: true };
    return { status: 'in_progress', progress: 50 };
  },
  beforeSettle(ctx) { return { micros: ctx.reserve.micros } }
});

function settle(ctx) {
  const body = ctx.body;
  const duration = body.duration || 5;
  const resolution = body.resolution || '1080p';
  let unit = 0.7;
  if (resolution === '480p') unit = 0.17;
  else if (resolution === '720p') unit = 0.34;
  return unit * 1000000 * duration;
}`

func TestDeclaredCurrencyIsModelDefault(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			_, _ = w.Write([]byte(`{"task_id":"u1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"done"}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"pv": probeVcubeAdapter}, up.URL)
	if err := h.store.PutFXRate(context.Background(), &store.FXRate{
		Base: "USD", Quote: "CNY", Rate: 7.2, Source: "manual", CapturedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h.bill.InvalidatePriceCache()

	_, body := h.post(t, "/v1/videos", `{"model":"pv-a","prompt":"x","duration":2}`)
	var out struct{ ID string `json:"id"` }
	_ = json.Unmarshal(body, &out)
	if out.ID != "" {
		h.waitJob(t, out.ID, 5*time.Second)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	// 2s × 0.7 CNY = 1.4 CNY; /7.2 = 194444 micro-USD. The adapter
	// wrote no currency anywhere: pricing.currency is the model default.
	if got := h.usedMicros(t); got != 194_444 {
		t.Fatalf("used micros %d, want 194444", got)
	}
}
