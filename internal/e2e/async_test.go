package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// imageAsyncAdapter is a transparent-async image adapter: one client request,
// the upstream returns a task id, and the gateway polls to completion on the
// client's behalf.
const imageAsyncAdapter = `defineProvider({
  apiVersion: 1, id: 'img', name: 'Img', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{
    id: 'img-a', kind: 'image',
    pricing: { currency: 'USD', perImage: { default: 0.5 } },
  }],
  hooks: ['beforeRequest', 'afterCreate', 'beforePoll', 'afterPoll',
          'afterResponse', 'beforeSettle'],
  beforeRequest(ctx) {
    const b = ctx.body || {}
    ctx.request.method = 'POST'
    ctx.request.url = ctx.provider.baseUrl + '/v1/images/generations'
    ctx.request.body = { prompt: b.prompt, n: Number(b.n || 1) }
    return undefined
  },
  afterCreate(ctx) {
    const r = ctx.response.json || {}
    if (!r.task_id) throw gw.error('upstream_no_job_id', 'no task_id')
    return { jobId: r.task_id, status: 'queued' }
  },
  beforePoll(ctx) {
    ctx.request.method = 'GET'
    ctx.request.url = ctx.provider.baseUrl + '/v1/images/tasks/' + encodeURIComponent(ctx.async.jobId)
    return undefined
  },
  afterPoll(ctx) {
    const d = ctx.response.json || {}
    if (d.status === 'done') {
      return { status: 'completed', progress: 100, urls: d.urls, size: d.size }
    }
    return { status: 'in_progress', progress: d.progress }
  },
  afterResponse(ctx) {
    const a = ctx.async || {}
    return { created: 1, data: (a.urls || []).map(function (u, i) { return { url: u, index: i } }) }
  },
  beforeSettle(ctx) {
    const a = ctx.async || {}
    const n = (a.urls && a.urls.length) || 1
    const unit = (ctx.pricing && ctx.pricing.perImage && ctx.pricing.perImage.default) || 0
    return { micros: unit * n, currency: 'USD' }
  }
})`

func TestEndToEndImageTransparentAsync(t *testing.T) {
	var creates, polls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/images/generations":
			creates.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["n"] != float64(2) {
				t.Errorf("n not forwarded: %v", body)
			}
			_, _ = w.Write([]byte(`{"task_id":"t1","status":"queued"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/images/tasks/t1":
			if polls.Add(1) < 2 {
				_, _ = w.Write([]byte(`{"status":"running","progress":50}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"done","urls":["https://cdn/a.png","https://cdn/b.png"],"size":"1024x1024"}`))
		default:
			t.Errorf("unexpected upstream call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"img": imageAsyncAdapter}, up.URL)
	resp, body := h.post(t, "/v1/images/generations", `{"model":"img-a","prompt":"a cat","n":2}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var out struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 2 || out.Data[0].URL != "https://cdn/a.png" {
		t.Fatalf("unexpected body %s", body)
	}
	if creates.Load() != 1 {
		t.Fatalf("create sent %d times, want 1", creates.Load())
	}
	if polls.Load() < 2 {
		t.Fatalf("polled %d times, want >=2", polls.Load())
	}
	// beforeSettle returned 0.5 USD per image × 2 = 1 USD.
	if got := h.usedMicros(t); got != 1_000_000 {
		t.Fatalf("charged %d micro-USD, want 1000000", got)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 {
		t.Fatalf("request rows %d, want 1", len(rows))
	}
	if rows[0].Status != "success" {
		t.Fatalf("request row not closed: %+v", rows[0])
	}
}

// videoTaskAdapter is a task-style adapter: the client sees a task object.
const videoTaskAdapter = `defineProvider({
  apiVersion: 1, id: 'vid', name: 'Vid', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{
    id: 'vid-a', kind: 'video',
    pricing: { currency: 'USD', perSecond: 0.1 },
  }],
  hooks: ['beforeRequest', 'afterCreate', 'beforePoll', 'afterPoll'],
  beforeRequest(ctx) {
    ctx.request.method = 'POST'
    ctx.request.url = ctx.provider.baseUrl + '/v1/videos/text2video'
    ctx.request.body = { prompt: (ctx.body || {}).prompt }
    return undefined
  },
  afterCreate(ctx) {
    const r = ctx.response.json || {}
    return { jobId: r.task_id, status: 'queued' }
  },
  beforePoll(ctx) {
    ctx.request.method = 'GET'
    ctx.request.url = ctx.provider.baseUrl + '/v1/videos/text2video/' + encodeURIComponent(ctx.async.jobId)
    return undefined
  },
  afterPoll(ctx) {
    const d = ctx.response.json || {}
    if (d.status === 'done') {
      return { status: 'completed', progress: 100, urls: ['https://cdn/v.mp4'], seconds: 5 }
    }
    return { status: 'in_progress', progress: d.progress }
  }
})`

func TestEndToEndVideoTaskStyle(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/videos/text2video":
			_, _ = w.Write([]byte(`{"task_id":"v1"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/text2video/v1":
			_, _ = w.Write([]byte(`{"status":"done"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"vid": videoTaskAdapter}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"vid-a","prompt":"waves"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out["status"] != "queued" {
		t.Fatalf("task object not returned: %s", body)
	}
}
