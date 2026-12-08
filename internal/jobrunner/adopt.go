package jobrunner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/ssrf"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// AsyncHandoff is an upstream task the engine created on a synchronous
// endpoint. The adapter declared it by returning a jobId from afterCreate.
//
// The engine has already sent the create request and holds a key lease for it;
// adopting means persisting the rows and polling from here on. No create
// request is re-sent.
type AsyncHandoff struct {
	TraceID      string
	UserID       string
	GatewayKeyID string
	PublicModel  string
	Kind         string

	ProviderID string
	PluginID   string
	ModelID    string
	KeyID      string

	Reserved int64
	// JobID is the gateway job id. Empty means the runner generates one.
	JobID string
	// UpstreamJobID is the upstream task id.
	UpstreamJobID string
	// Snapshot is the ctx frozen at creation.
	Snapshot *jsengine.Snapshot

	// Key and Lease transfer ownership to the job; the lease is released when
	// the job settles, not when the engine request returns.
	Key   *keypool.Key
	Lease *keypool.Lease
}

// Adopt persists the request and job rows for a task the engine created.
func (r *Runner) Adopt(ctx context.Context, h *AsyncHandoff) (string, *protocol.GatewayError) {
	jobID := h.JobID
	if jobID == "" {
		jobID = newID()
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	rec := &store.Request{
		TraceID: h.TraceID, InstanceID: r.cfg.InstanceID,
		UserID: h.UserID, GatewayKeyID: h.GatewayKeyID,
		PublicModel: h.PublicModel, Kind: h.Kind,
		ProviderID: h.ProviderID, ModelID: h.ModelID, ProviderKeyID: h.KeyID,
		Status: "pending", HTTPStatus: 200, CreatedAt: now,
		CostMicros: h.Reserved, BillingState: "reserve", Currency: "USD",
	}
	if err := r.cfg.Store.InsertRequest(ctx, rec); err != nil {
		return "", protocol.NewError(protocol.ClassGateway, "store_error", err.Error())
	}
	// The callback address was built from the same id.
	job := &store.AsyncJob{
		ID: jobID, RequestID: rec.ID, RequestCreated: rec.CreatedAt,
		ProviderID: h.ProviderID, PluginID: h.PluginID,
		ModelID: h.ModelID, PublicModel: h.PublicModel, ProviderKeyID: h.KeyID,
		JobID: h.UpstreamJobID, Status: string(protocol.JobQueued), ReservedMicros: h.Reserved,
		NextPollAt: time.Now(), UserID: h.UserID,
		BillingState: "reserve", Result: []byte("{}"), Error: []byte("{}"),
	}
	if h.Snapshot != nil {
		job.CtxSnapshot, _ = json.Marshal(h.Snapshot)
	}
	if err := r.cfg.Store.CreateJob(ctx, job); err != nil {
		return "", protocol.NewError(protocol.ClassGateway, "store_error", err.Error())
	}
	return job.ID, nil
}

// Wait blocks until the job reaches a terminal state or ctx expires. Any
// instance may be polling; this only reads the row.
func (r *Runner) Wait(ctx context.Context, jobID string) *protocol.GatewayError {
	interval := 100 * time.Millisecond
	for {
		job, err := r.cfg.Store.GetJob(ctx, jobID)
		if err != nil {
			return protocol.NewError(protocol.ClassGateway, "job_lookup", err.Error())
		}
		if protocol.JobStatus(job.Status).Terminal() {
			return nil
		}
		select {
		case <-ctx.Done():
			return protocol.NewError(protocol.ClassTimeout, "async_wait_timeout",
				"the upstream task did not finish within the client budget").
				WithStatus(504).WithScope(protocol.ScopeUpstream)
		case <-time.After(interval):
		}
		if interval < 500*time.Millisecond {
			interval += 50 * time.Millisecond
		}
	}
}

// Render produces the client body for a finished transparent task. The adapter
// folds the async result into its final shape with afterResponse; without that
// hook, the canonical async object is returned.
func (r *Runner) Render(ctx context.Context, jobID string) (int, []byte, *protocol.GatewayError) {
	job, err := r.cfg.Store.GetJob(ctx, jobID)
	if err != nil {
		return 0, nil, protocol.NewError(protocol.ClassGateway, "job_lookup", err.Error())
	}
	if job.Status == string(protocol.JobFailed) {
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(job.Error, &e)
		ge := protocol.NewError(protocol.ClassUpstream, orDefault(e.Code, "upstream_failed"),
			orDefault(e.Message, "upstream task failed")).WithScope(protocol.ScopeUpstream)
		return 0, nil, ge
	}

	// A transparent task keeps the create-time client doc.
	return r.RenderTask(ctx, job, nil, r.canonicalTask(job, job.PublicModel))
}

// jobKind is the task's kind, taken from the ctx snapshot.
func (r *Runner) jobKind(job *store.AsyncJob) string {
	if s := decodeSnapshot(job); s != nil && s.Kind != "" {
		return s.Kind
	}
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil {
		return ""
	}
	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return ""
	}
	return string(model.Kind)
}

// RenderTaskFor renders a stored task for one client call.
func (r *Runner) RenderTaskFor(ctx context.Context, job *store.AsyncJob, client *jsengine.ClientDoc, model string) (int, []byte, *protocol.GatewayError) {
	return r.RenderTask(ctx, job, client, r.canonicalTask(job, model))
}

// RenderTask renders a stored task for one client call. The adapter's
// afterResponse patches the canonical task object.
func (r *Runner) RenderTask(ctx context.Context, job *store.AsyncJob, client *jsengine.ClientDoc, fallback map[string]any) (int, []byte, *protocol.GatewayError) {
	patch, ge := r.renderFor(ctx, job, client)
	if ge != nil {
		return 0, nil, ge
	}
	body := fallback
	if m, ok := patch.(map[string]any); ok && m != nil {
		body = make(map[string]any, len(fallback)+len(m))
		for k, v := range fallback {
			body[k] = v
		}
		for k, v := range m {
			body[k] = v
		}
	}
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, protocol.NewError(protocol.ClassGateway, "render_body", err.Error())
	}
	return 200, b, nil
}

// canonicalTask is the gateway's task object, the fallback body for every task
// endpoint.
func (r *Runner) canonicalTask(job *store.AsyncJob, model string) map[string]any {
	if model == "" {
		model = job.PublicModel
	}
	out := map[string]any{
		"id": job.ID, "object": taskObject(r.jobKind(job)), "model": model,
		"created_at": job.CreatedAt.Unix(), "status": job.Status,
		"progress": job.Progress, "duration": job.Duration,
	}
	if job.Size != "" {
		out["size"] = job.Size
	}
	if urls := resultURLs(job.Result); len(urls) > 0 {
		out["result"] = urls
	}
	if e := jobError(job.Error); e != nil {
		out["error"] = e
	}
	if job.FinishedAt != nil {
		out["finished_at"] = job.FinishedAt.Unix()
	}
	return out
}

// renderFor mounts the job's ctx, overlays the live task state and the calling
// client, then runs the client-response hooks.
func (r *Runner) renderFor(ctx context.Context, job *store.AsyncJob, client *jsengine.ClientDoc) (any, *protocol.GatewayError) {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return nil, nil
	}
	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return nil, nil
	}
	sess, err := acquire(lp)
	if err != nil {
		r.cfg.Log.Warn("render task", "job", job.ID, "err", err)
		return nil, nil
	}
	defer sess.Release()

	spec := r.providerSpec(ctx, lp, job.ProviderID)
	doc := &jsengine.CtxDoc{Kind: string(model.Kind)}
	jsengine.ApplySnapshot(doc, decodeSnapshot(job))
	if doc.Async == nil {
		doc.Async = &jsengine.AsyncDoc{}
	}
	doc.Async.JobID = job.JobID
	doc.Async.Status = protocol.JobStatus(job.Status)
	doc.Async.Progress = ptrFloat(float64(job.Progress))
	doc.Async.Duration = ptrFloat(job.Duration)
	doc.Async.Size = job.Size
	doc.Async.URLs = resultURLs(job.Result)
	doc.Async.Error = jobError(job.Error)
	doc.Task = taskDoc(job, doc.Kind)
	if client != nil {
		doc.Client = client
	}
	if pricing := r.pricingDoc(ctx, model); pricing != nil {
		doc.Pricing = pricing
	}
	if err := jsengine.InitSession(sess, doc); err != nil {
		return nil, nil
	}
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, "beforeResponse"); ge != nil {
		return nil, ge
	}
	ret, ge := jsengine.CallHook(sess, spec.BaseURL, "afterResponse")
	if ge != nil {
		return nil, ge
	}
	return ret, nil
}

// taskDoc projects the stored job into ctx.task.
func taskDoc(job *store.AsyncJob, kind string) *jsengine.TaskDoc {
	t := &jsengine.TaskDoc{
		ID: job.ID, Object: taskObject(kind), PublicName: job.PublicModel,
		Status: job.Status, Progress: job.Progress, Duration: job.Duration,
		Size: job.Size, URLs: resultURLs(job.Result), Error: jobError(job.Error),
	}
	if !job.CreatedAt.IsZero() {
		t.CreatedAt = job.CreatedAt.Unix()
	}
	if job.FinishedAt != nil {
		v := job.FinishedAt.Unix()
		t.FinishedAt = &v
	}
	return t
}

// taskObject is the canonical `object` discriminator. An empty kind falls back
// to "task".
func taskObject(kind string) string {
	if kind == "" {
		return "task"
	}
	return kind
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// ContentTarget is the artifact the content stage resolved.
type ContentTarget struct {
	URL         string
	Headers     map[string]string
	Filename    string
	ContentType string
	Binary      bool
}

// Content runs the adapter's content stage against the frozen ctx. ok is false
// when the adapter implements no content hook. A nil client keeps the
// create-time ctx.client.
func (r *Runner) Content(ctx context.Context, job *store.AsyncJob, client *jsengine.ClientDoc) (*ContentTarget, bool) {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return nil, false
	}
	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return nil, false
	}
	sess, err := acquire(lp)
	if err != nil {
		return nil, false
	}
	defer sess.Release()
	if !sess.Has("beforeContent") && !sess.Has("afterContent") {
		return nil, false
	}
	spec := r.providerSpec(ctx, lp, job.ProviderID)

	doc := &jsengine.CtxDoc{Kind: string(model.Kind), TraceID: job.ID}
	jsengine.ApplySnapshot(doc, decodeSnapshot(job))
	if doc.Async == nil {
		doc.Async = &jsengine.AsyncDoc{}
	}
	doc.Async.JobID = job.JobID
	doc.Async.Status = protocol.JobStatus(job.Status)
	doc.Async.URLs = resultURLs(job.Result)
	doc.Async.Duration = ptrFloat(job.Duration)
	doc.Async.Size = job.Size
	doc.Task = taskDoc(job, r.jobKind(job))
	if client != nil {
		doc.Client = client
	}
	if err := jsengine.InitSession(sess, doc); err != nil {
		return nil, false
	}
	// content has no upstream HTTP call to sign, so beforeContent only builds
	// the target; afterContent runs once it is known.
	ret, ge := jsengine.CallHook(sess, spec.BaseURL, "beforeContent")
	if ge != nil {
		r.cfg.Log.Warn("beforeContent", "job", job.ID, "err", ge.Message)
		return nil, false
	}
	out := contentFrom(ret)
	if out == nil {
		if rb, rerr := jsengine.ReadCtx(sess); rerr == nil && rb.Content != nil {
			out = &ContentTarget{URL: rb.Content.URL, Headers: rb.Content.Headers,
				Filename: rb.Content.Filename, ContentType: rb.Content.ContentType, Binary: rb.Content.Binary}
		}
	}
	// afterContent can rewrite filename / contentType / headers.
	if out != nil && sess.Has("afterContent") {
		_ = sess.SetCtxField("content", &jsengine.ContentDoc{
			URL: out.URL, Headers: out.Headers, Filename: out.Filename,
			ContentType: out.ContentType, Binary: out.Binary,
		})
		if ret, err := sess.Call("afterContent"); err == nil {
			if ct := contentFrom(ret); ct != nil && ct.URL != "" {
				out = ct
			}
		}
	}
	return out, true
}

// OpenContent fetches a binary artifact. The caller must close the body.
func (r *Runner) OpenContent(ctx context.Context, target *ContentTarget) (*http.Response, *protocol.GatewayError) {
	if err := ssrf.CheckURL(target.URL, r.cfg.AllowPrivate); err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "ssrf_blocked", err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.URL, nil)
	if err != nil {
		return nil, protocol.NewError(protocol.ClassUpstream, "content_request", err.Error())
	}
	for k, v := range target.Headers {
		req.Header.Set(k, v)
	}
	resp, err := r.cfg.HTTP.Do(req)
	if err != nil {
		return nil, protocol.AsGateway(err, "content_fetch")
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		return nil, protocol.NewError(protocol.ClassUpstream, "content_fetch",
			"upstream returned "+resp.Status).WithScope(protocol.ScopeUpstream)
	}
	return resp, nil
}

func contentFrom(ret any) *ContentTarget {
	m, ok := ret.(map[string]any)
	if !ok {
		return nil
	}
	t := &ContentTarget{}
	if s, ok := m["url"].(string); ok {
		t.URL = s
	}
	if h, ok := m["headers"].(map[string]any); ok {
		t.Headers = map[string]string{}
		for k, v := range h {
			t.Headers[k] = fmt.Sprint(v)
		}
	}
	if s, ok := m["filename"].(string); ok {
		t.Filename = s
	}
	if s, ok := m["contentType"].(string); ok {
		t.ContentType = s
	}
	if b, ok := m["binary"].(bool); ok {
		t.Binary = b
	}
	return t
}
