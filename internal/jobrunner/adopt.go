package jobrunner

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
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
	JobID    string
	Snapshot *jsengine.Snapshot

	// Key and Lease transfer ownership to the job; the lease is released when
	// the job settles, not when the engine request returns.
	Key   *keypool.Key
	Lease *keypool.Lease
}

// Adopt persists the request and job rows for a task the engine created. The
// key lease stays held: settleTerminal releases it at the terminal state.
func (r *Runner) Adopt(ctx context.Context, h *AsyncHandoff) (string, *protocol.GatewayError) {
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
	job := &store.AsyncJob{
		ID: newID(), RequestID: rec.ID, RequestCreated: rec.CreatedAt,
		ProviderID: h.ProviderID, PluginID: h.PluginID,
		ModelID: h.ModelID, ProviderKeyID: h.KeyID,
		JobID: h.JobID, Status: string(protocol.JobQueued), ReservedMicros: h.Reserved,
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

	if body, ok := r.renderHook(ctx, job); ok {
		return 200, body, nil
	}
	body, _ := json.Marshal(canonicalJobBody(job))
	return 200, body, nil
}

// renderHook runs afterResponse with the final ctx and returns its JSON body.
func (r *Runner) renderHook(ctx context.Context, job *store.AsyncJob) ([]byte, bool) {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return nil, false
	}
	sess, err := acquire(lp)
	if err != nil {
		return nil, false
	}
	defer sess.Release()

	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return nil, false
	}
	doc := &jsengine.CtxDoc{Kind: string(model.Kind)}
	jsengine.ApplySnapshot(doc, decodeSnapshot(job))
	if doc.Async == nil {
		doc.Async = &jsengine.AsyncDoc{}
	}
	doc.Async.JobID = job.JobID
	doc.Async.Status = protocol.JobStatus(job.Status)
	doc.Async.Progress = ptrFloat(float64(job.Progress))
	doc.Async.Seconds = ptrFloat(job.Seconds)
	doc.Async.Size = job.Size
	doc.Async.URLs = resultURLs(job.Result)
	doc.Async.Error = jobError(job.Error)
	if pricing := r.pricingDoc(ctx, model); pricing != nil {
		doc.Pricing = pricing
	}
	if err := jsengine.InitSession(sess, doc); err != nil {
		return nil, false
	}
	ret, ge := jsengine.CallHook(sess, lp.Spec.BaseURL, "afterResponse")
	if ge != nil || ret == nil {
		return nil, false
	}
	body, err := json.Marshal(ret)
	if err != nil {
		return nil, false
	}
	return body, true
}

func canonicalJobBody(job *store.AsyncJob) map[string]any {
	out := map[string]any{
		"id": job.ID, "object": "task", "created_at": job.CreatedAt.Unix(),
		"status": job.Status, "progress": job.Progress, "seconds": job.Seconds,
	}
	if job.Size != "" {
		out["size"] = job.Size
	}
	if urls := resultURLs(job.Result); len(urls) > 0 {
		out["url"] = urls[0]
	}
	if e := jobError(job.Error); e != nil {
		out["error"] = e
	}
	if job.FinishedAt != nil {
		out["finished_at"] = job.FinishedAt.Unix()
	}
	return out
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// ContentTarget is the artifact address the content stage resolved.
type ContentTarget struct {
	URL         string
	Headers     map[string]string
	Filename    string
	ContentType string
}

// Content runs the adapter's content stage against the frozen ctx. ok is false
// when the adapter implements no content hook, so the caller redirects to the
// stored result instead.
func (r *Runner) Content(ctx context.Context, job *store.AsyncJob) (*ContentTarget, bool) {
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

	doc := &jsengine.CtxDoc{Kind: string(model.Kind), TraceID: job.ID}
	jsengine.ApplySnapshot(doc, decodeSnapshot(job))
	if doc.Async == nil {
		doc.Async = &jsengine.AsyncDoc{}
	}
	doc.Async.JobID = job.JobID
	doc.Async.Status = protocol.JobStatus(job.Status)
	doc.Async.URLs = resultURLs(job.Result)
	doc.Async.Seconds = ptrFloat(job.Seconds)
	doc.Async.Size = job.Size
	if err := jsengine.InitSession(sess, doc); err != nil {
		return nil, false
	}
	// content has no upstream HTTP call to sign, so beforeContent only builds
	// the target; afterContent runs once the artifact target is known.
	ret, ge := jsengine.CallHook(sess, lp.Spec.BaseURL, "beforeContent")
	if ge != nil {
		r.cfg.Log.Warn("beforeContent", "job", job.ID, "err", ge.Message)
		return nil, false
	}
	out := contentFrom(ret)
	if out == nil {
		if rb, rerr := jsengine.ReadCtx(sess); rerr == nil && rb.Content != nil {
			out = &ContentTarget{URL: rb.Content.URL, Headers: rb.Content.Headers,
				Filename: rb.Content.Filename, ContentType: rb.Content.ContentType}
		}
	}
	// afterContent can rewrite filename / contentType / headers.
	if out != nil && sess.Has("afterContent") {
		_ = sess.SetCtxField("content", &jsengine.ContentDoc{
			URL: out.URL, Headers: out.Headers, Filename: out.Filename, ContentType: out.ContentType,
		})
		if ret, err := sess.Call("afterContent"); err == nil {
			if ct := contentFrom(ret); ct != nil && ct.URL != "" {
				out = ct
			}
		}
	}
	return out, true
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
	return t
}
