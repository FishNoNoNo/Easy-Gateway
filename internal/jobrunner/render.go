package jobrunner

import (
	"context"
	"encoding/json"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// This file assembles response bodies and runs the client-facing hooks. It
// does not decide when they run: the handler that owns one client request
// calls them in order, so the sequence is visible at the call site.
//
//	POST : Intake → reserve → rows → ResponseBody → Respond
//	GET  : Intake → ResponseBody → Respond

// ResponseBody is the gateway's task object: the default client body for a
// stored task. No hooks run here.
func (r *Runner) ResponseBody(job *store.AsyncJob, model string) map[string]any {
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

// MergeBody overlays a response patch on the default body. A nil patch leaves
// the body untouched; the gateway's own fields survive unless the patch names
// them.
func MergeBody(body map[string]any, patch any) map[string]any {
	m, ok := patch.(map[string]any)
	if !ok || m == nil {
		return body
	}
	for k, v := range m {
		body[k] = v
	}
	return body
}

// MarshalBody encodes a client body.
func MarshalBody(body any) ([]byte, error) {
	return json.Marshal(body)
}

// taskResultJSON is what a worker stores in result_json: artifacts, size, the
// answer that produced them, and the usage the adapter reported.
func taskResultJSON(urls []string, size string, resp *jsengine.ResponseDoc, usage *protocol.Usage) json.RawMessage {
	out := map[string]any{"urls": urls, "size": size}
	if resp != nil {
		out["response"] = resp
	}
	if usage != nil && !usage.IsZero() {
		out["usage"] = usage
	}
	b, _ := json.Marshal(out)
	return b
}

// TaskCtx is the ctx of one hook invocation on a stored task. The handler opens
// it with the stage it is answering, runs the hooks it wants, and closes it.
// Nothing runs implicitly.
type TaskCtx struct {
	sess *jsengine.Session
	spec *provider.Spec
	r    *Runner
	job  *store.AsyncJob
}

// OpenTaskCtx mounts a task's ctx for one client request. sess is nil when the
// provider has no hooks, in which case every hook call is a no-op.
func (r *Runner) OpenTaskCtx(ctx context.Context, job *store.AsyncJob, client *jsengine.ClientDoc, stage string) *TaskCtx {
	tc := &TaskCtx{r: r, job: job}
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return tc
	}
	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return tc
	}
	spec := r.jobSpec(ctx, lp, job)
	sess, err := acquire(lp)
	if err != nil {
		r.cfg.Log.Warn("task ctx", "job", job.ID, "err", err)
		return tc
	}
	doc := r.taskCtxDoc(job, spec, model, stage)
	if client != nil {
		doc.Client = client
	}
	if err := jsengine.InitSession(sess, doc); err != nil {
		sess.Release()
		return tc
	}
	tc.sess, tc.spec = sess, spec
	return tc
}

// Close releases the JS session. Safe on a ctx with no session.
func (tc *TaskCtx) Close() {
	if tc.sess != nil {
		tc.sess.Release()
		tc.sess = nil
	}
}

// HasHooks reports whether the provider runs JS, so a caller can skip work that
// only matters with a session.
func (tc *TaskCtx) HasHooks() bool { return tc.sess != nil }

// Intake runs onClientRequest. Call it once per client request, when the
// request arrives.
func (tc *TaskCtx) Intake() *protocol.GatewayError {
	if tc.sess == nil {
		return nil
	}
	if _, ge := jsengine.CallHook(tc.sess, tc.spec.BaseURL, jsengine.HookClientRequest); ge != nil {
		return ge
	}
	return nil
}

// SetResponse exposes an upstream answer to the response hook.
func (tc *TaskCtx) SetResponse(resp *jsengine.ResponseDoc) {
	if tc.sess != nil && resp != nil {
		_ = tc.sess.SetCtxField("response", resp)
	}
}

// Respond runs beforeResponseClient and returns its raw patch.
func (tc *TaskCtx) Respond() (any, *protocol.GatewayError) {
	if tc.sess == nil {
		return nil, nil
	}
	return jsengine.CallHook(tc.sess, tc.spec.BaseURL, jsengine.HookBeforeResponse)
}

// taskCtxDoc rebuilds a task's ctx for one hook invocation. It carries the
// frozen create-time ctx plus the live row state, with the stage of the call in
// flight overriding whatever the snapshot recorded.
//
// spec is the spec the task dials (jobSpec): the readonly projections are taken
// from it so ctx.model.baseUrl names the host the request actually goes to.
func (r *Runner) taskCtxDoc(job *store.AsyncJob, spec *provider.Spec, model provider.ModelSpec, stage string) *jsengine.CtxDoc {
	doc := &jsengine.CtxDoc{Kind: string(model.Kind)}
	if snap := decodeJobSnapshot(job); snap != nil {
		jsengine.ApplySnapshot(doc, snap.Snapshot)
	}
	r.applyLiveDocs(doc, spec, model)
	doc.Stage = stage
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
	doc.Task = taskDoc(job, string(model.Kind))
	if resp := upstreamResponseOf(job.Result); resp != nil {
		doc.Response = resp
	}
	if pricing := r.pricingDoc(context.Background(), model); pricing != nil {
		doc.Pricing = pricing
	}
	return doc
}
