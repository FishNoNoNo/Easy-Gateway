package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// imageAsyncAdapter is a task-style image adapter: the client gets the task
// object at once and polls /v1/images/{id} for the result.
const imageAsyncAdapter = `defineProvider({
  apiVersion: 1, id: 'img', name: 'Img', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{
    id: 'img-a', kind: 'image',
    pricing: { currency: 'USD', perImage: { default: 0.5 } },
  }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream', 'beforeSettle'],
  onClientRequest(ctx) {
    const b = ctx.body || {}
    ctx.async.enabled = true
    ctx.body = { prompt: b.prompt, n: Number(b.n || 1) }
  },
  beforeRequestUpstream(ctx) {
    if (ctx.stage === 'poll') {
      return { method: 'GET', url: ctx.provider.baseUrl + '/v1/images/tasks/' + encodeURIComponent(ctx.async.jobId) }
    }
    return { method: 'POST', url: ctx.provider.baseUrl + '/v1/images/generations', body: ctx.body }
  },
  afterRequestUpstream(ctx) {
    const r = ctx.response.json || {}
    if (ctx.stage === 'create') {
      if (!r.task_id) throw gw.error('upstream_no_job_id', 'no task_id')
      return { jobId: r.task_id, status: 'queued' }
    }
    if (r.status === 'done') {
      return { status: 'completed', progress: 100, urls: r.urls, size: r.size, settle: true }
    }
    return { status: 'in_progress', progress: r.progress }
  },
  beforeSettle(ctx) {
    const a = ctx.async || {}
    const n = (a.urls && a.urls.length) || 1
    const unit = (ctx.pricing && ctx.pricing.perImage && ctx.pricing.perImage.default) || 0
    return { micros: unit * n, currency: 'USD' }
  }
})`

func TestEndToEndImageTaskStyle(t *testing.T) {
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
	resp, body := h.post(t, "/v1/images", `{"model":"img-a","prompt":"a cat","n":2}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var out struct {
		ID     string `json:"id"`
		Object string `json:"object"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.ID == "" || out.Status != "queued" {
		t.Fatalf("create did not answer with a task: %s", body)
	}
	if out.Object != "image" {
		t.Fatalf("object %q, want image: %s", out.Object, body)
	}
	// The first upstream call is the worker's, so give it a moment to land.
	createdDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(createdDeadline) && creates.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if creates.Load() != 1 {
		t.Fatalf("create sent %d times, want 1", creates.Load())
	}

	// The worker polls in the background; the client reads the row.
	h.waitJob(t, out.ID, 5*time.Second)
	resp, body = h.get(t, "/v1/images/"+out.ID)
	if resp.StatusCode != 200 {
		t.Fatalf("task read %d %s", resp.StatusCode, body)
	}
	var polled struct {
		Status string   `json:"status"`
		Result []string `json:"result"`
	}
	if err := json.Unmarshal(body, &polled); err != nil {
		t.Fatal(err)
	}
	if polled.Status != "completed" {
		t.Fatalf("status %q, want completed: %s", polled.Status, body)
	}
	if len(polled.Result) != 2 || polled.Result[0] != "https://cdn/a.png" {
		t.Fatalf("unexpected result %s", body)
	}
	if polls.Load() < 2 {
		t.Fatalf("polled %d times, want >=2", polls.Load())
	}
	// beforeSettle returned 0.5 USD per image × 2 = 1 USD.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h.usedMicros(t) == 1_000_000 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := h.usedMicros(t); got != 1_000_000 {
		t.Fatalf("charged %d micro-USD, want 1000000", got)
	}
	// Settlement and the row update are the worker's last two steps, so the
	// row lags the terminal status by a moment.
	row := waitSettledRow(t, h)
	if row.Status != "success" {
		t.Fatalf("request row not closed: %+v", row)
	}
	// A task has no single synchronous call to time, so latency is its whole
	// life. A zero here is the bug the column's default used to hide.
	if row.LatencyMs <= 0 {
		t.Fatalf("latency_ms %d, want the task's wall time", row.LatencyMs)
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
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    ctx.body = { prompt: (ctx.body || {}).prompt }
  },
  beforeRequestUpstream(ctx) {
    if (ctx.stage === 'poll') {
      return { method: 'GET', url: ctx.provider.baseUrl + '/v1/videos/text2video/' + encodeURIComponent(ctx.async.jobId) }
    }
    return { method: 'POST', url: ctx.provider.baseUrl + '/v1/videos/text2video', body: ctx.body }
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
	// The canonical object is the task's kind, and artifacts live in result.
	if out["object"] != "video" {
		t.Fatalf("object %v, want video: %s", out["object"], body)
	}
	// The create answers with the public model name; a poll must answer with the
	// same name instead of an empty one.
	if out["model"] != "vid-a" {
		t.Fatalf("create model %v, want vid-a", out["model"])
	}
	id, _ := out["id"].(string)
	// The name is stored on the job row, so a poll needs no second lookup.
	row, err := h.store.GetJob(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if row.PublicModel != "vid-a" {
		t.Fatalf("job row public_model %q, want vid-a", row.PublicModel)
	}
	// Wait for the poll worker to reach the terminal state before asserting on
	// the artifact list.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		row, err = h.store.GetJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == "completed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	resp, body = h.get(t, "/v1/videos/"+id)
	if resp.StatusCode != 200 {
		t.Fatalf("poll status %d %s", resp.StatusCode, body)
	}
	var polled map[string]any
	if err := json.Unmarshal(body, &polled); err != nil {
		t.Fatal(err)
	}
	if polled["model"] != "vid-a" {
		t.Fatalf("polled model %v, want vid-a: %s", polled["model"], body)
	}
	if polled["object"] != "video" {
		t.Fatalf("polled object %v, want video: %s", polled["object"], body)
	}
	res, _ := polled["result"].([]any)
	if len(res) != 1 || res[0] != "https://cdn/v.mp4" {
		t.Fatalf("polled result %v, want the artifact list: %s", polled["result"], body)
	}
}

// ctxCarryAdapter proves ctx state survives between worker calls: a poll reads
// whatever the previous poll wrote (a marker and a counter) and switches the
// upstream path when the marker is set.
const ctxCarryAdapter = `defineProvider({
  apiVersion: 1, id: 'cc', name: 'CC', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'cc-a', kind: 'video', pricing: { currency: 'USD', perSecond: 0.1 } }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream'],
  onClientRequest(ctx) { ctx.async.enabled = true },
  beforeRequestUpstream(ctx) {
    if (ctx.stage !== 'poll') {
      return { method: 'POST', url: ctx.provider.baseUrl + '/v1/videos', body: ctx.body }
    }
    const job = encodeURIComponent(ctx.async.jobId)
    // needsContent was written by the previous poll; it picks the content path.
    const path = ctx.async.needsContent ? '/v1/videos/' + job + '/content' : '/v1/videos/' + job
    gw.log('info', 'poll', { n: ctx.state.polls, needsContent: ctx.async.needsContent, path: path })
    return { method: 'GET', url: ctx.provider.baseUrl + path }
  },
  afterRequestUpstream(ctx) {
    const d = ctx.response.json || {}
    if (ctx.stage === 'create') {
      return { jobId: d.task_id, status: 'queued' }
    }
    // Count polls across ctx rebuilds.
    ctx.state.polls = (ctx.state.polls || 0) + 1
    if (d.url) {
      return { status: 'completed', urls: [d.url], settle: true }
    }
    // Not terminal: mark that the next poll must ask the content endpoint.
    return { status: 'in_progress', needsContent: true }
  }
})`

// TestEndToEndCtxStateSurvivesPolls: whatever a hook writes to ctx — a marker,
// a counter — is still there on the next poll. The snapshot is rewritten after
// every worker call, so it also works across instances.
func TestEndToEndCtxStateSurvivesPolls(t *testing.T) {
	var statusPolls, contentPolls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/videos":
			_, _ = w.Write([]byte(`{"task_id":"t9"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/t9":
			statusPolls.Add(1)
			_, _ = w.Write([]byte(`{"status":"rendering"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/t9/content":
			contentPolls.Add(1)
			_, _ = w.Write([]byte(`{"url":"https://cdn/final.mp4"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"cc": ctxCarryAdapter}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"cc-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("create %d %s", resp.StatusCode, body)
	}
	var created map[string]any
	_ = json.Unmarshal(body, &created)
	id, _ := created["id"].(string)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		row, err := h.store.GetJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == "completed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// The marker written by poll 1 sent poll 2 to the content endpoint.
	if contentPolls.Load() == 0 {
		t.Fatal("needsContent from the previous poll did not reach the next one")
	}
	if statusPolls.Load() != 1 {
		t.Fatalf("status polls %d, want 1 (the rest go to content)", statusPolls.Load())
	}
	// The counter kept across rebuilds reached 2 (one status, one content).
	row, err := h.store.GetJob(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	snap := snapshotState(t, row.CtxSnapshot)
	if got, _ := snap["polls"].(float64); got != 2 {
		t.Fatalf("ctx.state.polls = %v, want 2 across polls: %v", snap["polls"], snap)
	}

	_, body = h.get(t, "/v1/videos/"+id)
	job := mustMap(t, body)
	res, _ := job["result"].([]any)
	if len(res) != 1 || res[0] != "https://cdn/final.mp4" {
		t.Fatalf("result %v, want the artifact from the content endpoint: %s", job["result"], body)
	}
	if _, leaked := job["needsContent"]; leaked {
		t.Fatalf("internal flag leaked to the client: %s", body)
	}
}

// snapshotState reads ctx.state out of a stored job snapshot.
func snapshotState(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var snap struct {
		State map[string]any `json:"state"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	return snap.State
}

// stageAwareAdapter records the stage every client-facing hook ran under, so a
// test can prove POST renders as create, GET as query, and that
// onClientRequest runs once per client request.
const stageAwareAdapter = `defineProvider({
  apiVersion: 1, id: 'sa', name: 'SA', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'sa-a', kind: 'video', pricing: { currency: 'USD', perSecond: 0.1 } }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream', 'beforeResponseClient'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    // Each run appends a marker, so a second run on the same POST shows up.
    ctx.state.intake = (ctx.state.intake || []).concat(ctx.stage)
  },
  beforeRequestUpstream(ctx) {
    if (ctx.stage === 'poll') {
      return { method: 'GET', url: ctx.provider.baseUrl + '/v1/videos/' + encodeURIComponent(ctx.async.jobId) }
    }
    return { method: 'POST', url: ctx.provider.baseUrl + '/v1/videos', body: ctx.body }
  },
  afterRequestUpstream(ctx) {
    const d = ctx.response.json || {}
    if (ctx.stage === 'create') return { jobId: d.task_id, status: 'queued' }
    if (d.status === 'done') {
      return { status: 'completed', progress: 100, urls: ['https://cdn/v.mp4'], duration: 5, settle: true }
    }
    return { status: 'in_progress' }
  },
  beforeResponseClient(ctx) {
    return { renderStage: ctx.stage, intake: ctx.state.intake || [] }
  }
})`

// TestEndToEndTaskRenderStage pins the contract that the caller decides stage:
// the POST render is a "create" and must not re-run onClientRequest, while a
// GET render is a "query" and must run it.
func TestEndToEndTaskRenderStage(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/videos":
			_, _ = w.Write([]byte(`{"task_id":"sa1"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/sa1":
			_, _ = w.Write([]byte(`{"status":"done","progress":100}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"sa": stageAwareAdapter}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"sa-a","prompt":"waves"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("create %d %s", resp.StatusCode, body)
	}
	var created map[string]any
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created["renderStage"] != "create" {
		t.Fatalf("POST render stage %v, want create: %s", created["renderStage"], body)
	}
	// The POST ran onClientRequest exactly once, in Create.
	if intake, _ := created["intake"].([]any); len(intake) != 1 {
		t.Fatalf("POST ran onClientRequest %d times, want 1: %s", len(intake), body)
	}

	id, _ := created["id"].(string)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		row, err := h.store.GetJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == "completed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	resp, body = h.get(t, "/v1/videos/"+id)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var read map[string]any
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatal(err)
	}
	if read["renderStage"] != "query" {
		t.Fatalf("GET render stage %v, want query: %s", read["renderStage"], body)
	}
	// ctx.state starts from the create-time snapshot, so the read appends its
	// own "query" after the recorded "create". One run per stage, never twice.
	intake, _ := read["intake"].([]any)
	if len(intake) != 2 || intake[0] != "create" || intake[1] != "query" {
		t.Fatalf("GET intake %v, want [create query] with no repeat: %s", intake, body)
	}
}

// clientAwareAdapter shapes its response by ctx.client.method.
const clientAwareAdapter = `defineProvider({
  apiVersion: 1, id: 'ca', name: 'CA', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'ca-a', kind: 'video', pricing: { currency: 'USD', perSecond: 0.1 } }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream', 'beforeResponseClient'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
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
  beforeResponseClient(ctx) {
    const c = ctx.client || {}
    const t = ctx.task || {}
    if (c.method === 'GET') {
      // 状态查询：网关已经把任务对象放好，直接返回即可。
      return { shape: 'status', path: c.path, urls: ctx.async.urls,
               id: t.id, model: t.model, status: t.status }
    }
    return { shape: 'create', path: c.path, id: t.id, model: t.model }
  }
})`

// TestEndToEndVideoHooksSeeClientCall checks the response-side hooks on
// /v1/videos and that ctx.client names the call in flight.
func TestEndToEndVideoHooksSeeClientCall(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/videos":
			_, _ = w.Write([]byte(`{"task_id":"ca1"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/ca1":
			_, _ = w.Write([]byte(`{"status":"done","progress":100}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"ca": clientAwareAdapter}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"ca-a","prompt":"waves"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("create %d %s", resp.StatusCode, body)
	}
	var created map[string]any
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created["shape"] != "create" || created["path"] != "/v1/videos" {
		t.Fatalf("create did not see its own client call: %s", body)
	}
	if created["status"] != "queued" {
		t.Fatalf("task status %v, want queued (canonical field kept): %s", created["status"], body)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("canonical id lost through the adapter patch: %s", body)
	}
	// ctx.task carries the gateway's own task object, so an adapter can return
	// it verbatim instead of rebuilding id / model.
	if created["model"] != "ca-a" {
		t.Fatalf("ctx.task.model missing or wrong: %s", body)
	}

	// Let the poll worker reach the terminal state before reading it.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		row, err := h.store.GetJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == "completed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	resp, body = h.get(t, "/v1/videos/"+id)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var polled map[string]any
	if err := json.Unmarshal(body, &polled); err != nil {
		t.Fatal(err)
	}
	if polled["shape"] != "status" || polled["path"] != "/v1/videos/"+id {
		t.Fatalf("status read did not see its own client call: %s", body)
	}
	urls, _ := polled["urls"].([]any)
	if len(urls) != 1 || urls[0] != "https://cdn/v.mp4" {
		t.Fatalf("poll urls %v, want the completed link: %s", polled["urls"], body)
	}
	if polled["status"] != "completed" || polled["id"] != id {
		t.Fatalf("canonical fields lost through the adapter patch: %s", body)
	}
}

// plainAsyncAdapter declares no response-side hook.
const plainAsyncAdapter = `defineProvider({
  apiVersion: 1, id: 'pl', name: 'PL', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'pl-a', kind: 'image', pricing: { currency: 'USD', perImage: { default: 0.5 } } }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream'],
  onClientRequest(ctx) { ctx.async.enabled = true },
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
      return { status: 'completed', progress: 100, urls: ['https://cdn/a.png', 'https://cdn/b.png'], settle: true }
    }
    return { status: 'in_progress' }
  }
})`

// TestEndToEndCanonicalTaskShape pins the default task body.
func TestEndToEndCanonicalTaskShape(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/images/generations":
			_, _ = w.Write([]byte(`{"task_id":"p1"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/images/tasks/p1":
			_, _ = w.Write([]byte(`{"status":"done"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"pl": plainAsyncAdapter}, up.URL)
	resp, body := h.post(t, "/v1/images", `{"model":"pl-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var created map[string]any
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created["object"] != "image" {
		t.Fatalf("object %v, want image: %s", created["object"], body)
	}
	if created["model"] != "pl-a" {
		t.Fatalf("model %v, want pl-a: %s", created["model"], body)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("id missing: %s", body)
	}
	if _, has := created["url"]; has {
		t.Fatalf("legacy singular url must be gone, artifacts live in result: %s", body)
	}

	// Artifacts appear on the polled row, not on the create answer.
	h.waitJob(t, id, 5*time.Second)
	resp, body = h.get(t, "/v1/images/"+id)
	if resp.StatusCode != 200 {
		t.Fatalf("task read %d %s", resp.StatusCode, body)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out["object"] != "image" || out["model"] != "pl-a" || out["id"] != id {
		t.Fatalf("canonical fields lost on the polled row: %s", body)
	}
	if _, has := out["url"]; has {
		t.Fatalf("legacy singular url must be gone, artifacts live in result: %s", body)
	}
	res, _ := out["result"].([]any)
	if len(res) != 2 || res[0] != "https://cdn/a.png" {
		t.Fatalf("result %v, want both artifacts: %s", out["result"], body)
	}
}
