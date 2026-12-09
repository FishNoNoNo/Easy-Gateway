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

// cnyQuoteChatAdapter prices with beforeSettle in CNY.
const cnyQuoteChatAdapter = `defineProvider({
  apiVersion: 1, id: 'cq', name: 'CQ', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{ id: 'cq-a', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }] }],
  hooks: ['beforeSettle'],
  beforeSettle(ctx) {
    return { micros: 7 * 1000000, currency: 'CNY' }
  }
})`

// cnyQuoteVideoAdapter reserves and quotes in CNY on the async path.
const cnyQuoteVideoAdapter = `defineProvider({
  apiVersion: 1, id: 'cv', name: 'CV', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'cv-a', kind: 'video' }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream', 'beforeSettle'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    ctx.reserve = { micros: 7 * 1000000, currency: 'CNY' }
    ctx.body = { prompt: (ctx.body || {}).prompt }
  },
  beforeRequestUpstream(ctx) {
    if (ctx.stage === 'poll') {
      return { method: 'GET', url: ctx.provider.baseUrl + '/v1/videos/' + encodeURIComponent(ctx.async.jobId) }
    }
    return { method: 'POST', url: ctx.provider.baseUrl + '/v1/videos', body: ctx.body }
  },
  afterRequestUpstream(ctx) {
    const d = ctx.response.json || {}
    if (ctx.stage === 'create') {
      return { jobId: d.task_id, status: 'queued' }
    }
    if (d.status === 'done') {
      return { status: 'completed', progress: 100, urls: ['https://cdn/v.mp4'], duration: 5, settle: true }
    }
    return { status: 'in_progress', progress: d.progress }
  },
  beforeSettle(ctx) {
    return { micros: 7 * 1000000, currency: 'CNY' }
  }
})`

// seedCNY installs a 7 CNY-per-USD rate.
func seedCNY(t *testing.T, h *harness) {
	t.Helper()
	if err := h.store.PutFXRate(context.Background(), &store.FXRate{
		Base: "USD", Quote: "CNY", Rate: 7, Source: "manual", CapturedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h.bill.InvalidatePriceCache()
}

// TestEndToEndSyncQuoteCNY: 7 CNY at 7 CNY/USD settles 1 USD.
func TestEndToEndSyncQuoteCNY(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}]}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"cq": cnyQuoteChatAdapter}, up.URL)
	seedCNY(t, h)

	resp, body := h.post(t, "/v1/chat/completions", `{"model":"cq-a","messages":[]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if got := h.usedMicros(t); got != 1_000_000 {
		t.Fatalf("charged %d micro-USD, want 1000000", got)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 {
		t.Fatalf("request rows %d, want 1", len(rows))
	}
	if rows[0].CostMicros != 1_000_000 {
		t.Fatalf("row cost %d, want 1000000 (%+v)", rows[0].CostMicros, rows[0])
	}
	if rows[0].BillingState != "settled" {
		t.Fatalf("billing state %q, want settled (%+v)", rows[0].BillingState, rows[0])
	}
	if rows[0].PricingFXRate == nil || *rows[0].PricingFXRate != 7 {
		t.Fatalf("pricing_fx_rate %v, want 7 (%+v)", rows[0].PricingFXRate, rows[0])
	}
}

// The async path converts both the reservation and the terminal quote.
func TestEndToEndAsyncQuoteCNY(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/videos":
			_, _ = w.Write([]byte(`{"task_id":"v9"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/v9":
			_, _ = w.Write([]byte(`{"status":"done","progress":100}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"cv": cnyQuoteVideoAdapter}, up.URL)
	seedCNY(t, h)

	resp, body := h.post(t, "/v1/videos", `{"model":"cv-a","prompt":"waves"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == "" {
		t.Fatalf("create body has no id: %s", body)
	}
	h.waitJob(t, out.ID, 5*time.Second)
	if got := waitSettledMicros(t, h); got != 1_000_000 {
		t.Fatalf("charged %d micro-USD, want 1000000", got)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 {
		t.Fatalf("request rows %d, want 1", len(rows))
	}
	// The job turns terminal before finishRequest closes the row, so poll for
	// the settled state instead of reading it right after waitJob.
	row := waitSettledRow(t, h)
	if row.CostMicros != 1_000_000 {
		t.Fatalf("row cost %d, want 1000000 (%+v)", row.CostMicros, row)
	}
	if row.BillingState != "settled" {
		t.Fatalf("billing state %q, want settled (%+v)", row.BillingState, row)
	}
	if row.PricingFXRate == nil || *row.PricingFXRate != 7 {
		t.Fatalf("pricing_fx_rate %v, want 7 (%+v)", row.PricingFXRate, row)
	}
}

// waitSettledMicros polls used_micros until the job's settlement has landed.
func waitSettledMicros(t *testing.T, h *harness) int64 {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var got int64
	for time.Now().Before(deadline) {
		got = h.usedMicros(t)
		if got == 1_000_000 {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	return got
}

// waitSettledRow polls the request row until the job runner has closed it.
func waitSettledRow(t *testing.T, h *harness) *store.Request {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows := h.requestRows(t)
		if len(rows) == 1 && rows[0].BillingState == "settled" {
			return rows[0]
		}
		time.Sleep(20 * time.Millisecond)
	}
	rows := h.requestRows(t)
	if len(rows) == 0 {
		t.Fatal("no request row")
	}
	t.Fatalf("request row never settled: %+v", rows[0])
	return nil
}
