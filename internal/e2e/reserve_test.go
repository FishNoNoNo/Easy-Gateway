package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/store"
)

// reserveChatAdapter reserves in beforeRequest on a synchronous chat call.
const reserveChatAdapter = `defineProvider({
  apiVersion: 1, id: 'rc', name: 'RC', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{ id: 'rc-a', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }] }],
  hooks: ['onClientRequest', 'beforeSettle'],
  onClientRequest(ctx) {
    ctx.reserve = { micros: 500000, reason: 'estimate' }
  },
  beforeSettle(ctx) {
    return { micros: 300000, currency: 'USD' }
  }
})`

// TestEndToEndSyncReserveHold: a 0.5 USD estimate with a 0.3 USD real price
// settles at 0.3 USD.
func TestEndToEndSyncReserveHold(t *testing.T) {
	var h *harness
	var chargedAtUpstream int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The hold must already be visible while the upstream call is in flight.
		chargedAtUpstream = h.usedMicros(t)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}]}`))
	}))
	defer up.Close()

	h = newHarness(t, map[string]string{"rc": reserveChatAdapter}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"rc-a","messages":[]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if got := h.usedMicros(t); got != 300_000 {
		t.Fatalf("settled %d micro-USD, want 300000", got)
	}
	if chargedAtUpstream != 500_000 {
		t.Fatalf("hold at upstream %d, want 500000", chargedAtUpstream)
	}
}

// reserveFailureAdapter reserves, then the upstream fails.
const reserveFailureAdapter = `defineProvider({
  apiVersion: 1, id: 'rf', name: 'RF', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{ id: 'rf-a', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
    pricing: { currency: 'USD', inputPerMTok: 1 } }],
  hooks: ['onClientRequest'],
  onClientRequest(ctx) {
    ctx.reserve = { micros: 500000, reason: 'estimate' }
  }
})`

func TestEndToEndSyncReserveReleasedOnFailure(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"rf": reserveFailureAdapter}, up.URL)
	resp, _ := h.post(t, "/v1/chat/completions", `{"model":"rf-a","messages":[]}`)
	if resp.StatusCode/100 != 4 && resp.StatusCode/100 != 5 {
		t.Fatalf("unexpected status %d", resp.StatusCode)
	}
	if got := h.usedMicros(t); got != 0 {
		t.Fatalf("hold not released: %d micro-USD left", got)
	}
}

// reserveAsyncAdapter declares a reservation on an image task.
const reserveAsyncAdapter = `defineProvider({
  apiVersion: 1, id: 'ra', name: 'RA', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'ra-a', kind: 'image' }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream', 'beforeSettle'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    ctx.reserve = { micros: 500000, reason: 'estimate' }
    ctx.body = { prompt: (ctx.body || {}).prompt }
  },
  beforeRequestUpstream(ctx) {
    if (ctx.stage === 'poll') {
      return { method: 'GET', url: ctx.provider.baseUrl + '/v1/images/tasks/' + encodeURIComponent(ctx.async.jobId) }
    }
    return { method: 'POST', url: ctx.provider.baseUrl + '/v1/images/generations', body: ctx.body }
  },
  afterRequestUpstream(ctx) {
    const d = ctx.response.json || {}
    if (ctx.stage === 'create') {
      return { jobId: d.task_id, status: 'queued' }
    }
    if (d.status === 'done') {
      return { status: 'completed', progress: 100, urls: ['https://cdn/a.png'], settle: true }
    }
    return { status: 'in_progress', progress: d.progress }
  },
  beforeSettle(ctx) {
    return { micros: 250000, currency: 'USD' }
  }
})`

// TestEndToEndAsyncReserveTransfers: an image task keeps the hold and settles
// at its terminal state.
func TestEndToEndAsyncReserveTransfers(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/images/generations":
			_, _ = w.Write([]byte(`{"task_id":"i1"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/images/tasks/i1":
			_, _ = w.Write([]byte(`{"status":"done","progress":100}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"ra": reserveAsyncAdapter}, up.URL)
	resp, body := h.post(t, "/v1/images/generations", `{"model":"ra-a","prompt":"cat"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == "" {
		t.Fatalf("create body has no task id: %s", body)
	}
	// The task settles in the background: poll briefly for the delta.
	h.waitJob(t, out.ID, 5*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	var got int64
	for time.Now().Before(deadline) {
		if got = h.usedMicros(t); got == 250_000 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got != 250_000 {
		t.Fatalf("settled %d micro-USD, want 250000", got)
	}
}

// TestEndToEndReserveQuotaExceeded: a reservation over quota refuses the call
// before any upstream request.
func TestEndToEndReserveQuotaExceeded(t *testing.T) {
	var upstreamCalls int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}]}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"rb": reserveBigAdapter}, up.URL)
	// Shrink the user's quota so a 1,000,000 micro hold cannot fit.
	if err := h.store.DB.Model(&store.User{}).Where("id = ?", h.userID).
		Update("quota_micros", 100).Error; err != nil {
		t.Fatal(err)
	}
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"rb-a","messages":[]}`)
	if resp.StatusCode != 402 {
		t.Fatalf("status %d body %s, want 402", resp.StatusCode, body)
	}
	if upstreamCalls != 0 {
		t.Fatalf("upstream called %d times despite refused reservation", upstreamCalls)
	}
}

const reserveBigAdapter = `defineProvider({
  apiVersion: 1, id: 'rb', name: 'RB', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{ id: 'rb-a', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
    pricing: { currency: 'USD', inputPerMTok: 1 } }],
  hooks: ['onClientRequest'],
  onClientRequest(ctx) {
    ctx.reserve = { micros: 1000000, reason: 'big' }
  }
})`

// reserveEchoAdapter prices by echoing the reservation back. beforeSettle reads
// ctx.reserve, so the hold and the final charge must match exactly.
const reserveEchoAdapter = `defineProvider({
  apiVersion: 1, id: 're', name: 'RE', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{ id: 're-a', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
    pricing: { currency: 'USD', inputPerMTok: 1 } }],
  hooks: ['onClientRequest', 'beforeSettle'],
  onClientRequest(ctx) {
    ctx.reserve = { micros: 250000, reason: 'estimate' }
  },
  beforeSettle(ctx) {
    // ctx.reserve is still mounted here; echo it so the charge equals the hold.
    return { micros: ctx.reserve.micros, currency: 'USD' }
  }
})`

// TestEndToEndBeforeSettleSeesReserve proves beforeSettle can read ctx.reserve
// on the synchronous path, and that echoing it settles to exactly that amount.
func TestEndToEndBeforeSettleSeesReserve(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}]}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"re": reserveEchoAdapter}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"re-a","messages":[]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if got := h.usedMicros(t); got != 250_000 {
		t.Fatalf("charged %d, want 250000 (ctx.reserve echoed)", got)
	}
}

// reserveEchoAsyncAdapter does the same on the async path, where the terminal
// ctx is rebuilt from the stored snapshot.
const reserveEchoAsyncAdapter = `defineProvider({
  apiVersion: 1, id: 'rea', name: 'REA', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'rea-a', kind: 'video' }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream', 'beforeSettle'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    ctx.reserve = { micros: 400000, reason: 'estimate' }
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
    // Rebuilt from the snapshot: reserve must have survived it.
    return { micros: ctx.reserve.micros, currency: 'USD' }
  }
})`

func TestEndToEndBeforeSettleSeesReserveAsync(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/videos":
			_, _ = w.Write([]byte(`{"task_id":"v7"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/v7":
			_, _ = w.Write([]byte(`{"status":"done","progress":100}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"rea": reserveEchoAsyncAdapter}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"rea-a","prompt":"x"}`)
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
	deadline := time.Now().Add(5 * time.Second)
	var got int64
	for time.Now().Before(deadline) {
		if got = h.usedMicros(t); got == 400_000 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got != 400_000 {
		t.Fatalf("charged %d, want 400000 (ctx.reserve survived the snapshot)", got)
	}
}
