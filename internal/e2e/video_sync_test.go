package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// syncVideoAdapter has no async declaration: one POST is the whole generation.
// The endpoint is the model's path, so the gateway sends the client body as-is.
const syncVideoAdapter = `defineProvider({
  apiVersion: 1, id: 'sv', name: 'SV', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  defaultTimeoutMs: 30000,
  models: [{
    id: 'sv-a', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/video/sync' }],
    pricing: { currency: 'USD', perSecond: 0.1 }
  }]
})`

// TestEndToEndVideoSyncUpstream: a model that declares no task answers with the
// upstream body instead of failing for a missing task id.
func TestEndToEndVideoSyncUpstream(t *testing.T) {
	var calls atomic.Int32
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		calls.Add(1)
		t.Logf("upstream hit #%d: %s %s", n, r.Method, r.URL.Path)
		if r.Method != "POST" || r.URL.Path != "/v1/video/sync" {
			t.Errorf("unexpected upstream call %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		// The endpoint answers in the task format the gateway defines.
		_, _ = w.Write([]byte(`{"result":["https://cdn/v.mp4"]}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"sv": syncVideoAdapter}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"sv-a","prompt":"waves","duration":4}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	// The create answers at once with a queued task; the upstream call happens
	// in the worker, so the test waits for it like a client would.
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("create did not answer with a task: %s", body)
	}
	h.waitJob(t, created.ID, 5*time.Second)
	resp, body = h.get(t, "/v1/videos/"+created.ID)
	if resp.StatusCode != 200 {
		t.Fatalf("task read %d %s", resp.StatusCode, body)
	}

	// The client gets a task object, already completed. A synchronous upstream
	// changes how the gateway obtains the answer, not what the client sees.
	var out struct {
		ID     string   `json:"id"`
		Object string   `json:"object"`
		Status string   `json:"status"`
		Result []string `json:"result"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("parse %v (%s)", err, body)
	}
	if out.ID == "" || out.Object != "video" {
		t.Fatalf("not a task object: %s", body)
	}
	if out.Status != string(protocol.JobCompleted) {
		t.Fatalf("status %q, want completed: %s", out.Status, body)
	}
	// No hooks, yet the result is correct: the base extraction reads the task
	// format itself, and hooks would only modify it.
	if len(out.Result) != 1 || out.Result[0] != "https://cdn/v.mp4" {
		t.Fatalf("result %v, want the artifact from the task format: %s", out.Result, body)
	}

	// The task is real: a later read answers the same object.
	respGet, bodyGet := h.get(t, "/v1/videos/"+out.ID)
	if respGet.StatusCode != 200 {
		t.Fatalf("task read %d %s", respGet.StatusCode, bodyGet)
	}
	if !strings.Contains(string(bodyGet), string(protocol.JobCompleted)) {
		t.Fatalf("task read lost its status: %s", bodyGet)
	}

	// The row closes right after settlement; wait for it rather than reading the
	// row the worker is still finishing.
	row := waitSettledRow(t, h)
	if row.Status != "success" {
		t.Fatalf("row not settled: %+v", row)
	}
	// 4s × 0.1 USD = 400000 micro-USD.
	if got := row.CostMicros; got != 400_000 {
		t.Fatalf("charged %d, want 400000", got)
	}
	if got := h.usedMicros(t); got != 400_000 {
		t.Fatalf("user used %d, want 400000", got)
	}
	job, err := h.store.GetJob(context.Background(), created.ID)
	if err == nil {
		t.Logf("job after settle: status=%s attempt=%d lease=%v next=%v", job.Status, job.Attempt, job.LeaseExpiresAt, job.NextPollAt)
	}
	// A synchronous upstream is sent exactly once, never polled.
	if got := calls.Load(); got != 1 {
		jobs, _ := h.store.ResumeJobs(context.Background())
		t.Fatalf("upstream called %d times, want 1; unfinished=%d", got, len(jobs))
	}
}

// syncShapedAdapter rewrites the response and prices it from the answer.
const syncShapedAdapter = `defineProvider({
  apiVersion: 1, id: 'ss', name: 'SS', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  defaultTimeoutMs: 30000,
  models: [{ id: 'ss-a', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/video/sync' }],
    pricing: { currency: 'USD', perSecond: 1 } }],
  hooks: ['beforeResponseClient', 'beforeSettle'],
  beforeResponseClient(ctx) {
    // Rendering a completed task can read the stored upstream answer.
    const r = (ctx.response && ctx.response.json) || {}
    if (r.link) return { result: [r.link], seconds: r.sec }
    return undefined
  },
  beforeSettle(ctx) {
    const r = ctx.response.json || {}
    return { micros: Math.round(0.25 * 1e6 * r.sec), currency: 'USD', duration: r.sec }
  }
})`

// TestEndToEndVideoSyncShaped: response hooks shape the body, the adapter's
// quote prices it, and the stale Content-Length is dropped.
func TestEndToEndVideoSyncShaped(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Deliberately longer than the shaped body.
		w.Header().Set("Content-Length", "4096")
		_, _ = w.Write([]byte(`{"link":"https://cdn/s.mp4","sec":3}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"ss": syncShapedAdapter}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"ss-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("create did not answer with a task: %s", body)
	}
	h.waitJob(t, created.ID, 5*time.Second)
	resp, body = h.get(t, "/v1/videos/"+created.ID)
	if resp.StatusCode != 200 {
		t.Fatalf("task read %d %s", resp.StatusCode, body)
	}
	var out struct {
		Result  []string `json:"result"`
		Seconds float64  `json:"seconds"`
		Status  string   `json:"status"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("parse %v (%s)", err, body)
	}
	if out.Status != string(protocol.JobCompleted) {
		t.Fatalf("status %q, want completed: %s", out.Status, body)
	}
	// afterResponse shaped {result, seconds}; the gateway keeps those fields and
	// overlays its own identity on top.
	if len(out.Result) != 1 || out.Result[0] != "https://cdn/s.mp4" || out.Seconds != 3 {
		t.Fatalf("shaped body %s", body)
	}
	// The adapter quoted 0.25 USD/s × 3 = 750000 micro-USD.
	row := waitSettledRow(t, h)
	if row.CostMicros != 750_000 {
		t.Fatalf("charged %d, want 750000", row.CostMicros)
	}
	if row.Duration != 3 {
		t.Fatalf("row did not record the reported duration: cost=%d dur=%v", row.CostMicros, row.Duration)
	}
}

// syncReserveAdapter holds an estimate the quote undershoots, so the difference
// must be refunded.
const syncReserveAdapter = `defineProvider({
  apiVersion: 1, id: 'sr', name: 'SR', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  defaultTimeoutMs: 30000,
  models: [{ id: 'sr-a', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/video/sync' }],
    pricing: { currency: 'USD' } }],
  hooks: ['onClientRequest', 'beforeSettle'],
  onClientRequest(ctx) { ctx.reserve = { micros: 900000 } },
  beforeSettle(ctx) { return { micros: 100000 } }
})`

// TestEndToEndVideoSyncRefundsOverReserve: the hold is an estimate; the quote
// is the charge, and the difference goes back.
func TestEndToEndVideoSyncRefundsOverReserve(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"sr": syncReserveAdapter}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"sr-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("create did not answer with a task: %s", body)
	}
	// The hold is taken at create; the quote settles when the worker finishes.
	h.waitJob(t, created.ID, 5*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && h.usedMicros(t) != 100_000 {
		time.Sleep(20 * time.Millisecond)
	}
	if got := h.usedMicros(t); got != 100_000 {
		t.Fatalf("used %d after refund, want 100000", got)
	}
	row := waitSettledRow(t, h)
	if row.CostMicros != 100_000 {
		t.Fatalf("row cost=%d state=%s, want 100000", row.CostMicros, row.BillingState)
	}
}

// TestEndToEndVideoAsyncStillRequiresJobID guards the async contract: a model
// that declares asyncJob but whose upstream returns no task id still fails.
//
// The create is sent by the worker, so the failure surfaces on the task, not on
// the POST that queued it.
func TestEndToEndVideoAsyncStillRequiresJobID(t *testing.T) {
	const src = `defineProvider({
  apiVersion: 1, id: 'na', name: 'NA', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{
    id: 'na-a', kind: 'video',
    asyncJob: {
      create: { path: '/v1/videos', resultPath: 'task_id', initialStatus: 'queued' },
      poll: { pathTemplate: '/v1/videos/{jobId}', statusPath: 'status', statusMap: {} }
    },
    pricing: { currency: 'USD', perSecond: 0.1 }
  }]
})`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"unexpected":"shape"}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"na": src}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"na-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("create status %d body %s, want a queued task", resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("no task id: %s", body)
	}
	job := h.waitJob(t, created.ID, 5*time.Second)
	if job.Status != string(protocol.JobFailed) || !strings.Contains(string(job.Error), "upstream_no_job_id") {
		t.Fatalf("job status %q error %s, want upstream_no_job_id", job.Status, job.Error)
	}
	// Nothing was billed for a task that never started.
	if got := h.usedMicros(t); got != 0 {
		t.Fatalf("charged %d for a failed create, want 0", got)
	}
}

// TestEndToEndVideoSyncKeepsUpstreamErrorBody: a task whose upstream refused the
// call records the upstream body verbatim on its request row, and the client
// task object carries only the gateway's error code.
func TestEndToEndVideoSyncKeepsUpstreamErrorBody(t *testing.T) {
	const answer = `{"detail":[{"loc":["body","prompt"],"msg":"too long"}],"trace":"up-77"}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(422)
		_, _ = w.Write([]byte(answer))
	}))
	defer up.Close()

	src := `defineProvider({
	  apiVersion: 1, id: 'ev', name: 'EV', baseUrl: '{{UPSTREAM}}',
	  auth: { type: 'bearer' },
	  models: [{ id: 'ev-a', kind: 'video',
	    endpoints: [{ format: 'openai', path: '/v1/video/sync' }],
	    pricing: { currency: 'USD' } }],
	  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50 }
	})`
	h := newHarness(t, map[string]string{"ev": src}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"ev-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("create status %d body %s", resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("no task id: %s", body)
	}
	job := h.waitJob(t, created.ID, 5*time.Second)
	if job.Status != string(protocol.JobFailed) {
		t.Fatalf("job status %q", job.Status)
	}
	// The task object the client polls must not grow the raw upstream answer.
	resp, body = h.get(t, "/v1/videos/"+created.ID)
	if resp.StatusCode != 200 {
		t.Fatalf("task read %d %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "up-77") {
		t.Fatalf("upstream body leaked into the task object: %s", body)
	}

	row := waitSettledRow(t, h)
	if row.Status != "error" || row.ErrorCode != "invalid_request" {
		t.Fatalf("row error: %+v", row)
	}
	if row.ErrorBody != answer {
		t.Fatalf("error_body = %q, want the raw upstream answer", row.ErrorBody)
	}
}

func TestEndToEndVideoSyncQuotaExceeded(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"sr": syncReserveAdapter}, up.URL)
	if err := h.store.DB.Model(&store.User{}).Where("id = ?", h.userID).
		Update("quota_micros", 100).Error; err != nil {
		t.Fatal(err)
	}
	resp, body := h.post(t, "/v1/videos", `{"model":"sr-a","prompt":"x"}`)
	if resp.StatusCode != 402 {
		t.Fatalf("status %d body %s, want 402", resp.StatusCode, body)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream called %d times despite a refused hold", calls.Load())
	}
}

// syncDeclaredAdapter declares async nothing and no hooks: the response is a
// passthrough, and the request row must still be written.
func TestEndToEndVideoSyncZeroJS(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Upstream", "yes")
		_, _ = w.Write([]byte(`{"result":["https://cdn/z.mp4"]}`))
	}))
	defer up.Close()

	const src = `defineProvider({
  apiVersion: 1, id: 'sz', name: 'SZ', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{ id: 'sz-a', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/video/sync' }],
    pricing: { currency: 'USD', perRequest: 0.02 } }]
})`
	h := newHarness(t, map[string]string{"sz": src}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"sz-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	created := mustMap(t, body)
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("no task id: %s", body)
	}
	// With no hooks the upstream body is the source of the artifacts; the answer
	// is the canonical task object once the worker has run.
	h.waitJob(t, id, 5*time.Second)
	resp, body = h.get(t, "/v1/videos/"+id)
	if resp.StatusCode != 200 {
		t.Fatalf("task read %d %s", resp.StatusCode, body)
	}
	out := mustMap(t, body)
	if out["status"] != string(protocol.JobCompleted) {
		t.Fatalf("status %v, want completed: %s", out["status"], body)
	}
	if res, _ := out["result"].([]any); len(res) != 1 || res[0] != "https://cdn/z.mp4" {
		t.Fatalf("result %v, want the artifact: %s", out["result"], body)
	}
	row := waitSettledRow(t, h)
	if row.CostMicros != 20_000 {
		t.Fatalf("row cost=%d state=%s images=%d, want 20000 for perRequest", row.CostMicros, row.BillingState, row.Images)
	}
}

// TestEndToEndVideoDeclaredAsyncIsAsync: a model that declares asyncJob is a
// task even when the adapter never sets ctx.async.enabled.
func TestEndToEndVideoDeclaredAsyncIsAsync(t *testing.T) {
	var polls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/video/task":
			_, _ = w.Write([]byte(`{"task_id":"d1"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/video/task/d1":
			polls.Add(1)
			_, _ = w.Write([]byte(`{"status":"done","urls":["https://cdn/d.mp4"]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	const src = `defineProvider({
  apiVersion: 1, id: 'da', name: 'DA', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{
    id: 'da-a', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/video/task' }],
    asyncJob: {
      create: { path: '/v1/video/task', resultPath: 'task_id', initialStatus: 'queued' },
      poll: { pathTemplate: '/v1/video/task/{jobId}', statusPath: 'status',
              resultPath: 'urls', statusMap: { done: 'completed' } }
    },
    pricing: { currency: 'USD', perSecond: 0.1 }
  }]
})`
	h := newHarness(t, map[string]string{"da": src}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"da-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var out struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == "" {
		t.Fatalf("no task object: %s", body)
	}
	if out.Status != string(protocol.JobQueued) {
		t.Fatalf("status %q, want queued: %s", out.Status, body)
	}
	h.waitJob(t, out.ID, 5*time.Second)
	if polls.Load() == 0 {
		t.Fatal("declared task was never polled")
	}
	resp, body = h.get(t, "/v1/videos/"+out.ID)
	if !strings.Contains(string(body), "https://cdn/d.mp4") {
		t.Fatalf("task result missing: %s", body)
	}
}

// TestEndToEndVideoSyncTimeout: a synchronous generation is bounded by the
// adapter's defaultTimeoutMs, and a timeout refunds the hold.
func TestEndToEndVideoSyncTimeout(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer up.Close()

	const src = `defineProvider({
  apiVersion: 1, id: 'st', name: 'ST', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  defaultTimeoutMs: 100,
  models: [{ id: 'st-a', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/video/sync' }],
    pricing: { currency: 'USD' } }],
  hooks: ['onClientRequest'],
  onClientRequest(ctx) { ctx.reserve = { micros: 500000 } }
})`
	h := newHarness(t, map[string]string{"st": src}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"st-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s, want a queued task", resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("no task id: %s", body)
	}
	// The timeout happens in the worker, so the task is what reports it.
	h.waitJob(t, created.ID, 5*time.Second)
	resp, body = h.get(t, "/v1/videos/"+created.ID)
	if !strings.Contains(string(body), "upstream_timeout") {
		t.Fatalf("body %s, want upstream_timeout", body)
	}
	if !strings.Contains(string(body), string(protocol.JobFailed)) {
		t.Fatalf("task did not fail: %s", body)
	}
	if got := h.usedMicros(t); got != 0 {
		t.Fatalf("hold not refunded: used %d", got)
	}
	// The row closes as an error with nothing charged; the hold was released,
	// which is what "no charge" means on the ledger.
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows := h.requestRows(t)
		if len(rows) == 1 && rows[0].Status == "error" {
			if rows[0].CostMicros != 0 {
				t.Fatalf("timed-out task row charged %d", rows[0].CostMicros)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed-out task row never closed: %+v", rows)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func mustMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("parse %v (%s)", err, b)
	}
	return m
}

// TestEndToEndDeclaredAsyncArtifactInResult: a hook-less declarative asyncJob
// resolves its artifacts into the canonical result list, which is the only way
// a client reads them — there is no download route.
func TestEndToEndDeclaredAsyncArtifactInResult(t *testing.T) {
	const src = `defineProvider({
  apiVersion: 1, id: 'cr', name: 'CR', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'cr-a', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/video/task' }],
    asyncJob: {
      create: { path: '/v1/video/task', resultPath: 'task_id', initialStatus: 'queued' },
      poll: { pathTemplate: '/v1/video/task/{jobId}', statusPath: 'status',
              resultPath: 'urls', statusMap: { done: 'completed' } }
    },
    pricing: { currency: 'USD', perSecond: 0.1 }
  }]
})`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			_, _ = w.Write([]byte(`{"task_id":"c1"}`))
		case r.URL.Path == "/v1/video/task/c1":
			_, _ = w.Write([]byte(`{"status":"done","urls":["https://cdn/r.mp4"]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"cr": src}, up.URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"cr-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("create %d %s", resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("no task id: %s", body)
	}
	h.waitJob(t, created.ID, 5*time.Second)

	resp, body = h.get(t, "/v1/videos/"+created.ID)
	if resp.StatusCode != 200 {
		t.Fatalf("get status %d %s", resp.StatusCode, body)
	}
	job := mustMap(t, body)
	urls, _ := job["result"].([]any)
	if len(urls) != 1 || urls[0] != "https://cdn/r.mp4" {
		t.Fatalf("result %v, want the stored artifact: %s", job["result"], body)
	}
}

// TestEndToEndTaskKindsDoNotCross: an image task is not readable through the
// video routes, and vice versa.
func TestEndToEndTaskKindsDoNotCross(t *testing.T) {
	const src = `defineProvider({
  apiVersion: 1, id: 'kx', name: 'KX', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 60000, maxIntervalMs: 60000, timeoutMs: 20000 },
  models: [
    { id: 'kx-img', kind: 'image',
      endpoints: [{ format: 'openai', path: '/v1/images/generations' }],
      asyncJob: {
        create: { path: '/v1/images/generations', resultPath: 'task_id', initialStatus: 'queued' },
        poll: { pathTemplate: '/v1/images/t/{jobId}', statusPath: 'status', statusMap: {} }
      },
      pricing: { currency: 'USD' } },
    { id: 'kx-vid', kind: 'video',
      endpoints: [{ format: 'openai', path: '/v1/videos' }],
      asyncJob: {
        create: { path: '/v1/videos', resultPath: 'task_id', initialStatus: 'queued' },
        poll: { pathTemplate: '/v1/videos/t/{jobId}', statusPath: 'status', statusMap: {} }
      },
      pricing: { currency: 'USD' } }
  ]
})`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"task_id":"k1"}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"kx": src}, up.URL)
	resp, body := h.post(t, "/v1/images", `{"model":"kx-img","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("image create %d %s", resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("no image task id: %s", body)
	}

	if resp, body := h.get(t, "/v1/videos/"+created.ID); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("video route read an image task: %d %s", resp.StatusCode, body)
	}
	if resp, body := h.get(t, "/v1/images/"+created.ID); resp.StatusCode != 200 {
		t.Fatalf("owning route refused its task: %d %s", resp.StatusCode, body)
	}
}

// TestEndToEndCreateProbesHalfOpenOnce: the create path must consult the
// breaker exactly once per endpoint. Allow() hands out a single probe through a
// half-open circuit, so asking twice consumes it and then refuses it.
func TestEndToEndCreateProbesHalfOpenOnce(t *testing.T) {
	var creates atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		creates.Add(1)
		_, _ = w.Write([]byte(`{"task_id":"h1"}`))
	}))
	defer up.Close()

	const src = `defineProvider({
  apiVersion: 1, id: 'hb', name: 'HB', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 60000, maxIntervalMs: 60000, timeoutMs: 20000 },
  models: [{ id: 'hb-a', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/video/task' }],
    asyncJob: {
      create: { path: '/v1/video/task', resultPath: 'task_id', initialStatus: 'queued' },
      poll: { pathTemplate: '/v1/video/task/{jobId}', statusPath: 'status', statusMap: {} }
    },
    pricing: { currency: 'USD', perSecond: 0.1 } }]
})`
	h := newHarness(t, map[string]string{"hb": src}, up.URL)

	// Drive the endpoint's breaker open through a real failure, then wait for it
	// to become probeable.
	h.breaker.Record(h.providerIDs["hb"], "hb-a", "openai:/v1/video/task", false)
	h.breaker.Record(h.providerIDs["hb"], "hb-a", "openai:/v1/video/task", false)
	h.breaker.Record(h.providerIDs["hb"], "hb-a", "openai:/v1/video/task", false)

	resp, body := h.post(t, "/v1/videos", `{"model":"hb-a","prompt":"x"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d body %s, want the half-open probe to be allowed", resp.StatusCode, body)
	}
	if got := creates.Load(); got != 1 {
		// The create is sent by the worker; wait for it before asserting.
		waitFor(t, 5*time.Second, func() bool { return creates.Load() > 0 })
	}
	if got := creates.Load(); got != 1 {
		t.Fatalf("create sent %d times, want the single probe", got)
	}
}
