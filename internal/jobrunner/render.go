package jobrunner

import (
	"context"
	"encoding/json"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// This file owns everything a client call sees when it reads a task:
// GET /v1/{kind}/{id} and POST /v1/{kind} both go through Render.

// Render produces the client body for a stored task. PublicModel is the name
// the task was created under.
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
	return r.RenderTask(ctx, job, nil, r.canonicalTask(job, job.PublicModel))
}

// RenderTaskFor renders a stored task for one client call.
func (r *Runner) RenderTaskFor(ctx context.Context, job *store.AsyncJob, client *jsengine.ClientDoc, model string) (int, []byte, *protocol.GatewayError) {
	return r.RenderTask(ctx, job, client, r.canonicalTask(job, model))
}

// RenderTask renders a stored task for one client call:
//
//	onClientRequest → beforeResponseClient
//
// The canonical task object is the default body; beforeResponseClient may
// replace or extend it.
func (r *Runner) RenderTask(ctx context.Context, job *store.AsyncJob, client *jsengine.ClientDoc, fallback map[string]any) (int, []byte, *protocol.GatewayError) {
	body, ge := r.renderFor(ctx, job, client, fallback)
	if ge != nil {
		return 0, nil, ge
	}
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, protocol.NewError(protocol.ClassGateway, "render_body", err.Error())
	}
	return 200, b, nil
}

// renderFor mounts the job's ctx, overlays the live task state and the calling
// client, then runs the client-facing hooks.
func (r *Runner) renderFor(ctx context.Context, job *store.AsyncJob, client *jsengine.ClientDoc, fallback map[string]any) (any, *protocol.GatewayError) {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return fallback, nil
	}
	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return fallback, nil
	}
	sess, err := acquire(lp)
	if err != nil {
		r.cfg.Log.Warn("render task", "job", job.ID, "err", err)
		return fallback, nil
	}
	defer sess.Release()

	spec := r.providerSpec(ctx, lp, job.ProviderID)
	doc := r.taskCtxDoc(job, model, jsengine.StageQuery)
	if client != nil {
		doc.Client = client
	}
	if err := jsengine.InitSession(sess, doc); err != nil {
		return nil, nil
	}
	// The client may reshape its request before the response is built; on a
	// query there is nothing upstream to send, so only its body is read back.
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookClientRequest); ge != nil {
		return nil, ge
	}
	ret, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookBeforeResponse)
	if ge != nil {
		return nil, ge
	}
	if m, ok := ret.(map[string]any); ok && m != nil {
		body := make(map[string]any, len(fallback)+len(m))
		for k, v := range fallback {
			body[k] = v
		}
		for k, v := range m {
			body[k] = v
		}
		return body, nil
	}
	return fallback, nil
}

// taskCtxDoc rebuilds a task's ctx for a client-facing call (query, content,
// settle). It carries the frozen create-time ctx plus the live row state.
func (r *Runner) taskCtxDoc(job *store.AsyncJob, model provider.ModelSpec, stage string) *jsengine.CtxDoc {
	doc := &jsengine.CtxDoc{Stage: stage, Kind: string(model.Kind)}
	if snap := decodeJobSnapshot(job); snap != nil {
		jsengine.ApplySnapshot(doc, snap.Snapshot)
	}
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
