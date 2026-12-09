package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// webhookAdapter ends its tasks on an upstream callback.
const webhookAdapter = `defineProvider({
  apiVersion: 1, id: 'wh', name: 'WH', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 60000, maxIntervalMs: 60000, timeoutMs: 20000 },
  models: [{
    id: 'wh-a', kind: 'video',
    asyncJob: {
      create: { path: '/v1/videos', resultPath: 'task_id', initialStatus: 'queued' },
      poll: { pathTemplate: '/v1/videos/{jobId}', statusPath: 'status',
              resultPath: 'urls', statusMap: { done: 'completed', failed: 'failed' } },
      webhook: {}
    },
    pricing: { currency: 'USD', perSecond: 0.1 },
  }],
  hooks: ['onClientRequest', 'onUpstreamCallback'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    const b = ctx.body || {}
    const body = { prompt: b.prompt, duration: Number(b.duration || 5) }
    if (ctx.async && ctx.async.callbackUrl) body.callback_url = ctx.async.callbackUrl
    ctx.body = body
  },
  // The prompt picks the outcome so tests can drive both terminal states.
  // A callback whose path does not end in "done" is not a terminal one.
  onUpstreamCallback(ctx) {
    const w = ctx.callback || {}
    if (!/done$/.test(w.rest || '')) return { status: 'in_progress' }
    if ((ctx.body || {}).prompt === 'fail') {
      return { status: 'failed', error: { code: 'content_policy', message: 'rejected' } }
    }
    return {
      status: 'completed',
      progress: 100,
      urls: ['https://cdn/w.mp4'],
      duration: 4,
      settle: true,
    }
  }
})`

// createWebhookJob creates a task through /v1/videos and waits for the worker's
// first upstream call, which is what the adapter sees the callback url in.
func createWebhookJob(t *testing.T, h *harness, prompt string, seen *string) (jobID, callbackURL string) {
	t.Helper()
	body := fmt.Sprintf(`{"model":"wh-a","prompt":%q,"duration":4}`, prompt)
	resp, respBody := h.post(t, "/v1/videos", body)
	if resp.StatusCode != 200 {
		t.Fatalf("create: status %d body %s", resp.StatusCode, respBody)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil || out.ID == "" {
		t.Fatalf("create body has no id: %s", respBody)
	}
	if seen != nil {
		// The create request is sent by the worker, so wait for it to land
		// before reading what the adapter saw.
		waitFor(t, 5*time.Second, func() bool {
			job, err := h.store.GetJob(context.Background(), out.ID)
			return err == nil && job.JobID != ""
		})
		return out.ID, *seen
	}
	return out.ID, ""
}

// waitFor polls until cond holds or the deadline passes.
func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met before deadline")
}

// webhookUpstream serves task creation and a poll that never completes.
func webhookUpstream(t *testing.T, seen *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/videos":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			if s, ok := b["callback_url"].(string); ok && seen != nil {
				*seen = s
			}
			_, _ = w.Write([]byte(`{"task_id":"up-1"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/up-1":
			// Polling must not be the path that completes the job; it only ever
			// reports in_progress.
			_, _ = w.Write([]byte(`{"status":"running"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestEndToEndWebhookCompletesJob(t *testing.T) {
	var callbackURL string
	h := newHarness(t, map[string]string{"wh": webhookAdapter}, webhookUpstream(t, &callbackURL).URL)
	jobID, _ := createWebhookJob(t, h, "waves", &callbackURL)

	// The callback address the adapter saw must resolve to this job.
	if !strings.HasSuffix(callbackURL, "/webhook/"+jobID) {
		t.Fatalf("callback url %q does not embed job id %q", callbackURL, jobID)
	}

	// A callback with an extra path segment and query must land on the same job.
	path := "/webhook/" + jobID + "/kling/done?token=x"
	body := `{"status":"done","urls":["https://cdn/w.mp4"],"duration":4}`
	if status, resp := h.postRaw(t, path, body); status != http.StatusNoContent {
		t.Fatalf("webhook status %d body %s", status, resp)
	}

	job := h.waitJob(t, jobID, 5*time.Second)
	if job.Status != string(protocol.JobCompleted) {
		t.Fatalf("job status %q, want completed", job.Status)
	}
	if job.SettledMicros != 400_000 {
		// 0.1 USD/s at 4 s = 0.4 USD = 400000 micro-USD.
		t.Fatalf("settled %d micros, want 400000", job.SettledMicros)
	}
	if job.BillingState != "settled" {
		t.Fatalf("billing state %q", job.BillingState)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 || rows[0].Status != "success" || rows[0].BillingState != "settled" {
		t.Fatalf("request row not closed: %+v", rows)
	}
	if rows[0].CostMicros != 400_000 {
		t.Fatalf("request cost %d, want 400000", rows[0].CostMicros)
	}
	if got := h.usedMicros(t); got != 400_000 {
		t.Fatalf("user charged %d, want 400000", got)
	}
}

func TestEndToEndWebhookNonTerminalKeepsJob(t *testing.T) {
	h := newHarness(t, map[string]string{"wh": webhookAdapter}, webhookUpstream(t, nil).URL)
	jobID, _ := createWebhookJob(t, h, "waves", nil)

	// The hook's non-terminal answer must not change the job.
	body := `{"status":"failed"}`
	if status, _ := h.postRaw(t, "/webhook/"+jobID, body); status != http.StatusNoContent {
		t.Fatalf("webhook status %d", status)
	}
	job, err := h.store.GetJob(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if protocol.JobStatus(job.Status).Terminal() {
		t.Fatalf("non-terminal hook result settled the job: %q", job.Status)
	}
	if job.BillingState != "reserve" {
		t.Fatalf("billing state changed: %q", job.BillingState)
	}
	if got := h.usedMicros(t); got != 400_000 {
		t.Fatalf("reservation changed: %d", got)
	}
}

func TestEndToEndWebhookFailedRefunds(t *testing.T) {
	h := newHarness(t, map[string]string{"wh": webhookAdapter}, webhookUpstream(t, nil).URL)
	jobID, _ := createWebhookJob(t, h, "fail", nil)

	if status, _ := h.postRaw(t, "/webhook/"+jobID+"/done", `{}`); status != http.StatusNoContent {
		t.Fatalf("webhook status %d", status)
	}
	job := h.waitJob(t, jobID, 5*time.Second)
	if job.Status != string(protocol.JobFailed) {
		t.Fatalf("job status %q", job.Status)
	}
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(job.Error, &e)
	if e.Code != "content_policy" {
		t.Fatalf("error %s", job.Error)
	}
	// refundOnFailure defaults to true: the reservation is returned.
	if got := h.usedMicros(t); got != 0 {
		t.Fatalf("failed task charged %d", got)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 || rows[0].Status != "error" {
		t.Fatalf("request row: %+v", rows)
	}
}

func TestEndToEndWebhookLateAndUnknown(t *testing.T) {
	h := newHarness(t, map[string]string{"wh": webhookAdapter}, webhookUpstream(t, nil).URL)
	jobID, _ := createWebhookJob(t, h, "waves", nil)

	first := `{}`
	if status, _ := h.postRaw(t, "/webhook/"+jobID+"/done", first); status != http.StatusNoContent {
		t.Fatalf("first webhook %d", status)
	}
	settled := h.waitJob(t, jobID, 5*time.Second)
	if settled.SettledMicros != 400_000 {
		t.Fatalf("settled %d", settled.SettledMicros)
	}

	// A duplicate callback answers 200 and changes neither status nor money.
	second := `{}`
	if status, _ := h.postRaw(t, "/webhook/"+jobID+"/done", second); status != http.StatusOK {
		t.Fatalf("late webhook %d, want 200", status)
	}
	again := h.waitJob(t, jobID, time.Second)
	if again.Status != settled.Status || again.SettledMicros != settled.SettledMicros ||
		again.FinishedAt == nil || !again.FinishedAt.Equal(*settled.FinishedAt) {
		t.Fatalf("late callback changed the settled job: before %+v after %+v", settled, again)
	}

	// An unknown job id is a 404.
	if status, _ := h.postRaw(t, "/webhook/does-not-exist", first); status != http.StatusNotFound {
		t.Fatalf("unknown job webhook %d, want 404", status)
	}
}

const noWebhookHookAdapter = `defineProvider({
  apiVersion: 1, id: 'nw', name: 'NW', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 60000, maxIntervalMs: 60000, timeoutMs: 20000 },
  models: [{
    id: 'nw-a', kind: 'video',
    pricing: { currency: 'USD', perSecond: 0.1 },
  }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    ctx.body = { prompt: (ctx.body || {}).prompt }
  },
  beforeRequestUpstream(ctx) {
    if (ctx.stage === 'poll') {
      return { method: 'GET', url: ctx.provider.baseUrl + '/v1/videos/' + ctx.async.jobId }
    }
    return { method: 'POST', url: ctx.provider.baseUrl + '/v1/videos', body: ctx.body }
  },
  afterRequestUpstream(ctx) {
    if (ctx.stage === 'create') return { jobId: (ctx.response.json || {}).task_id, status: 'queued' }
    return { status: 'in_progress', progress: 10 }
  }
})`

func TestEndToEndWebhookWithoutHookKeepsState(t *testing.T) {
	h := newHarness(t, map[string]string{"nw": noWebhookHookAdapter}, webhookUpstream(t, nil).URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"nw-a","prompt":"x","duration":2}`)
	if resp.StatusCode != 200 {
		t.Fatalf("create %d %s", resp.StatusCode, body)
	}
	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &out)

	if status, _ := h.postRaw(t, "/webhook/"+out.ID, `{"status":"done"}`); status != http.StatusNoContent {
		t.Fatalf("webhook without hook %d, want 204", status)
	}
	job, err := h.store.GetJob(context.Background(), out.ID)
	if err != nil {
		t.Fatal(err)
	}
	if protocol.JobStatus(job.Status).Terminal() {
		t.Fatalf("callback settled a job whose adapter has no onWebhook: %q", job.Status)
	}
	if job.BillingState != "reserve" {
		t.Fatalf("billing state changed: %q", job.BillingState)
	}
}

// signedWebhookAdapter declares a signature header.
const signedWebhookAdapter = `defineProvider({
  apiVersion: 1, id: 'sw', name: 'SW', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 60000, maxIntervalMs: 60000, timeoutMs: 20000 },
  models: [{
    id: 'sw-a', kind: 'video',
    asyncJob: {
      create: { path: '/v1/videos', resultPath: 'task_id', initialStatus: 'queued' },
      poll: { pathTemplate: '/v1/videos/{jobId}', statusPath: 'status', statusMap: {} },
      webhook: { header: 'x-signature' }
    },
    pricing: { currency: 'USD', perRequest: 1 }
  }],
  hooks: ['onClientRequest', 'onUpstreamCallback'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    ctx.body = { prompt: (ctx.body || {}).prompt }
  },
  onUpstreamCallback(ctx) {
    return { status: 'completed', urls: ['https://cdn/s.mp4'], duration: 3, settle: true }
  }
})`

func TestEndToEndWebhookSignature(t *testing.T) {
	h := newHarness(t, map[string]string{"sw": signedWebhookAdapter}, webhookUpstream(t, nil).URL)
	resp, body := h.post(t, "/v1/videos", `{"model":"sw-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("create %d %s", resp.StatusCode, body)
	}
	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &out)

	// The signing secret is bound to the adapter id, not the provider instance.
	hm := secure.NewHMAC(testMaster)
	payload := `{"status":"done","urls":["https://cdn/s.mp4"]}`
	sig := hm.Sign("sw", "", []byte(payload))

	// Missing signature is rejected.
	if status, _ := h.postRaw(t, "/webhook/"+out.ID, payload); status != http.StatusUnauthorized {
		t.Fatalf("unsigned webhook %d, want 401", status)
	}
	// A wrong signature is rejected.
	if status, _ := h.postRawHeader(t, "/webhook/"+out.ID, payload, map[string]string{
		"X-Signature": strings.Repeat("0", len(sig)),
	}); status != http.StatusUnauthorized {
		t.Fatalf("bad signature %d, want 401", status)
	}
	// The right one settles the task.
	if status, _ := h.postRawHeader(t, "/webhook/"+out.ID, payload, map[string]string{
		"X-Signature": sig,
	}); status != http.StatusNoContent {
		t.Fatalf("good signature %d, want 204", status)
	}
	job := h.waitJob(t, out.ID, 5*time.Second)
	if job.Status != string(protocol.JobCompleted) {
		t.Fatalf("job not completed: %q", job.Status)
	}
}

func TestEndToEndWebhookBodyTooLarge(t *testing.T) {
	h := newHarness(t, map[string]string{"wh": webhookAdapter}, webhookUpstream(t, nil).URL)
	jobID, _ := createWebhookJob(t, h, "waves", nil)
	// Limits.JSON is 4 MiB in the harness.
	big := `{"status":"done","pad":"` + strings.Repeat("a", 5<<20) + `"}`
	if status, _ := h.postRaw(t, "/webhook/"+jobID, big); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body %d, want 413", status)
	}
	job, err := h.store.GetJob(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if protocol.JobStatus(job.Status).Terminal() {
		t.Fatalf("oversized body settled the job: %q", job.Status)
	}
}

func TestEndToEndWebhookConcurrentWithPoll(t *testing.T) {
	// The upstream poll reports done at the same moment the callback arrives;
	// FinishJob's condition lets only one of them settle.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/videos":
			_, _ = w.Write([]byte(`{"task_id":"up-1"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/up-1":
			// The poll reaches the same terminal state as the callback.
			_, _ = w.Write([]byte(`{"status":"done","urls":["https://cdn/w.mp4"],"duration":4}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()
	h := newHarness(t, map[string]string{"wh": webhookAdapter}, up.URL)
	jobID, _ := createWebhookJob(t, h, "waves", nil)
	body := `{}`

	// Fire the callback and a due poll at the same time.
	_ = h.store.BumpJob(context.Background(), jobID)
	statusCh := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("POST", h.srv.URL+"/webhook/"+jobID+"/done", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			statusCh <- 0
			return
		}
		resp.Body.Close()
		statusCh <- resp.StatusCode
	}()
	select {
	case status := <-statusCh:
		if status != http.StatusNoContent && status != http.StatusOK {
			t.Fatalf("webhook status %d", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("webhook did not return")
	}
	job := h.waitJob(t, jobID, 5*time.Second)
	if job.BillingState != "settled" || job.SettledMicros != 400_000 {
		t.Fatalf("job settled wrong: state=%q micros=%d", job.BillingState, job.SettledMicros)
	}
	if got := h.usedMicros(t); got != 400_000 {
		t.Fatalf("charged %d, want 400000 (settled twice?)", got)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 || rows[0].BillingState != "settled" {
		t.Fatalf("request row settled more than once: %+v", rows)
	}
}

// --- helpers ---

// postRaw posts without the gateway bearer token: callbacks do not carry one.
func (h *harness) postRaw(t *testing.T, path, body string) (int, []byte) {
	return h.postRawHeader(t, path, body, nil)
}

func (h *harness) postRawHeader(t *testing.T, path, body string, headers map[string]string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest("POST", h.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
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
	return resp.StatusCode, b
}

func (h *harness) waitJob(t *testing.T, id string, d time.Duration) *store.AsyncJob {
	t.Helper()
	deadline := time.Now().Add(d)
	var last *store.AsyncJob
	for time.Now().Before(deadline) {
		job, err := h.store.GetJob(context.Background(), id)
		if err == nil {
			last = job
			if protocol.JobStatus(job.Status).Terminal() {
				return job
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if last == nil {
		t.Fatalf("job %s not found", id)
	}
	t.Fatalf("job %s did not settle: status %q", id, last.Status)
	return nil
}

// TestEndToEndTransparentAsyncCallbackURL: the callback address an adapter sees
// on an image task resolves to the adopted row.
func TestEndToEndTransparentAsyncCallbackURL(t *testing.T) {
	src := `defineProvider({
  apiVersion: 1, id: 'ta', name: 'TA', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{
    id: 'ta-a', kind: 'image',
    pricing: { currency: 'USD', perImage: { default: 0.5 } },
  }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    ctx.body = { prompt: (ctx.body || {}).prompt, cb: ctx.async.callbackUrl }
  },
  beforeRequestUpstream(ctx) {
    if (ctx.stage === 'poll') {
      return { method: 'GET', url: ctx.provider.baseUrl + '/v1/images/' + ctx.async.jobId }
    }
    return { method: 'POST', url: ctx.provider.baseUrl + '/v1/images', body: ctx.body }
  },
  afterRequestUpstream(ctx) {
    const d = ctx.response.json || {}
    if (ctx.stage === 'create') return { jobId: d.task_id, status: 'queued' }
    if (d.status === 'done') return { status: 'completed', urls: d.urls, settle: true }
    return { status: 'in_progress' }
  }
})`
	var seen string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/images":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			seen, _ = b["cb"].(string)
			_, _ = w.Write([]byte(`{"task_id":"i1"}`))
		default:
			_, _ = w.Write([]byte(`{"status":"done","urls":["https://cdn/i.png"]}`))
		}
	}))
	defer up.Close()
	h := newHarness(t, map[string]string{"ta": src}, up.URL)

	resp, body := h.post(t, "/v1/images/generations", `{"model":"ta-a","prompt":"x"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("no task id: %s", body)
	}
	// The create request is the worker's; wait for it to reach the upstream.
	waitFor(t, 5*time.Second, func() bool {
		job, err := h.store.GetJob(context.Background(), created.ID)
		return err == nil && job.JobID != ""
	})
	if !strings.HasPrefix(seen, "http://gateway.test/webhook/") {
		t.Fatalf("adapter saw no callback url: %q", seen)
	}
	rowID := strings.TrimPrefix(seen, "http://gateway.test/webhook/")
	job, err := h.store.GetJob(context.Background(), rowID)
	if err != nil {
		t.Fatalf("callback id %q does not resolve to a job row: %v", rowID, err)
	}
	if job.JobID != "i1" {
		t.Fatalf("row upstream id %q, want i1", job.JobID)
	}
}
