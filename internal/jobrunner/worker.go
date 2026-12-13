package jobrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/auth"
	"github.com/easy-gateway/easy-gateway/internal/endpoint"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/retry"
	"github.com/easy-gateway/easy-gateway/internal/ssrf"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// callSpec is one prepared upstream call.
// callSpec is one upstream call to make.
type callSpec struct {
	URL     string
	Method  string
	Headers map[string]string
	Query   map[string]string
	Body    []byte
	// Format is the wire shape Body is in: the endpoint's declared format. The
	// worker carries it so ctx.request.format stays truthful on create/poll.
	Format string
}

// stepResult is what one upstream step produced, after afterRequestUpstream.
type stepResult struct {
	Status   int
	Header   http.Header
	Body     []byte
	Parsed   any
	Response *jsengine.ResponseDoc
	Async    *jsengine.AsyncDoc
	Usage    map[string]any
	Settle   bool
}

// runCreate is the worker's first upstream call for a task the client already
// received as queued:
//
//	beforeRequestUpstream → upstream → afterRequestUpstream
//
// A jobId in the answer turns the task into a polled one; no jobId means the
// upstream answered in one call and the task is complete.
func (r *Runner) runCreate(ctx context.Context, lp *provider.LoadedProvider, spec *provider.Spec,
	model provider.ModelSpec, job *store.AsyncJob, key *keypool.Key,
) {
	snap := decodeJobSnapshot(job)
	if snap == nil {
		r.terminate(ctx, job, protocol.JobFailed, "task_missing_request",
			"the task row carries no stored request", nil)
		return
	}
	ep := endpointFor(snap.Endpoint, model)
	base := r.workerCtxDoc(job, spec, model)
	// The client body names the billable dimensions for a one-call endpoint
	// (image count and size, requested duration); the answer may refine them.
	r.applyBodyUsage(job, model, snap.Snapshot)
	call := r.createCall(spec, model, ep, snap.Snapshot)

	res, frozen, ge := r.runStep(ctx, lp, spec, key, base, jsengine.StageCreate, call)
	if r.cfg.Breaker != nil {
		// The create POST claimed this endpoint's circuit (Allow); the outcome
		// closes or trips it. A success is what lets a half-open circuit return
		// to closed, so it must be recorded, not only failures.
		ep := breakerEndpoint(model)
		if ge == nil {
			r.cfg.Breaker.Record(job.ProviderID, job.ModelID, ep, true)
		} else if retry.Trips(ge) {
			r.cfg.Breaker.Record(job.ProviderID, job.ModelID, ep, false)
		}
	}
	if ge != nil {
		// The create request may already have been accepted upstream. Retrying
		// could create (and bill) a second task, so a failed create ends the
		// task instead of being requeued.
		r.terminate(ctx, job, protocol.JobFailed, ge.Code, ge.Message, ge.RawBody)
		return
	}
	out := res.Async
	if out == nil {
		out = parseAsyncJobSpec(model, res.Parsed)
	}
	// Freeze the ctx the create call ended with, so state or a marker a hook
	// wrote is still there when the worker polls.
	r.carryForward(job, frozen)
	if out.JobID == "" {
		out.JobID = parseCreateJobID(model, res.Parsed)
	}
	if out.JobID != "" && (out.Status == "" || out.Status == protocol.JobInProgress) {
		if model.AsyncJob != nil && model.AsyncJob.Create.InitialStatus != "" {
			out.Status = protocol.JobStatus(model.AsyncJob.Create.InitialStatus)
		}
	}
	job.Progress = int(derefFloat(out.Progress, float64(job.Progress)))
	job.Duration = derefFloat(out.Duration, job.Duration)
	if out.Size != "" {
		job.Size = out.Size
	}
	if out.Error != nil {
		job.Error, _ = json.Marshal(out.Error)
	}

	switch {
	case out.JobID != "":
		// A real task: store the upstream id and start polling.
		job.JobID = out.JobID
		if out.Status != "" {
			job.Status = string(out.Status)
		}
		if job.Status == "" {
			job.Status = string(protocol.JobQueued)
		}
		job.NextPollAt = time.Now().Add(r.intervalAfter(spec, 0))
		job.LeaseOwner = ""
		job.LeaseExpiresAt = nil
		if err := r.cfg.Store.UpdateJobProgress(ctx, job); err != nil {
			r.cfg.Log.Warn("update job after create", "job", job.ID, "err", err)
		}
	case out.Status != "" && out.Status.Terminal():
		// The upstream answered in one call without a task id.
		r.applyTerminal(ctx, job, spec, model, out, res.Response, mergeStoredUsage(usageOf(job.Result), res.Usage))
	case len(out.URLs) > 0:
		// An answer that produced artifacts but declared no task: settle it.
		out.Status = protocol.JobCompleted
		r.applyTerminal(ctx, job, spec, model, out, res.Response, mergeStoredUsage(usageOf(job.Result), res.Usage))
	case model.AsyncJob == nil && !declaredCreate(model):
		// No task declaration and no task id: the upstream answered directly.
		// The answer is the artifact — read it in the format the gateway defines.
		urls := taskResultURLs(res.Parsed)
		out.Status = protocol.JobCompleted
		out.URLs = urls
		out.Progress = floatPtr(100)
		usage := mergeStoredUsage(usageOf(job.Result), res.Usage)
		if usage == nil {
			usage = &protocol.Usage{}
		}
		usage.PerRequest = 1
		r.applyTerminal(ctx, job, spec, model, out, res.Response, usage)
	default:
		// The model declared asyncJob but the answer carried no task id.
		r.terminate(ctx, job, protocol.JobFailed, "upstream_no_job_id",
			"create response did not contain a task id", nil)
	}
}

// floatPtr returns a pointer to v, for AsyncDoc fields.
func floatPtr(v float64) *float64 { return &v }

// runStep runs one upstream call through the shared pipeline:
//
//	(beforeRequestUpstream) → auth → upstream → (afterRequestUpstream)
func (r *Runner) runStep(ctx context.Context, lp *provider.LoadedProvider, spec *provider.Spec,
	key *keypool.Key, base *jsengine.CtxDoc, stage string, def *callSpec,
) (*stepResult, *jsengine.Snapshot, *protocol.GatewayError) {
	call := def
	var sess *jsengine.Session
	if lp.HasHooks {
		s, err := acquire(lp)
		if err != nil {
			return nil, nil, protocol.AsGateway(err, "js_pool_busy")
		}
		sess = s
		defer sess.Release()

		base.Stage = stage
		if err := jsengine.InitSession(sess, base); err != nil {
			return nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_init", err.Error())
		}
		reqDoc := jsengine.RequestDoc{
			URL: call.URL, BaseURL: spec.BaseURL, Method: call.Method,
			Headers: call.Headers, Query: call.Query, Body: bodyOf(call.Body),
			Format: call.Format,
		}
		if err := sess.SetCtxField("request", reqDoc); err != nil {
			return nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_request", err.Error())
		}
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookBeforeUpstream); ge != nil {
			return nil, nil, ge
		}
		rb, err := jsengine.ReadCtx(sess)
		if err != nil {
			return nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
		}
		if rb.Request != nil {
			call = &callSpec{
				URL: rb.Request.URL, Method: rb.Request.Method,
				Headers: rb.Request.Headers, Query: rb.Request.Query,
			}
			if rb.Request.Body != nil {
				call.Body, _ = json.Marshal(rb.Request.Body)
			}
		}
	}

	// Auth runs on the final request, after the adapter shaped it.
	if err := r.applyAuth(ctx, spec, key, call); err != nil {
		return nil, nil, protocol.NewError(protocol.ClassAdapter, "auth_failed", err.Error())
	}

	res, ge := r.invoke(ctx, spec, call)
	if ge != nil {
		return nil, nil, ge
	}

	if sess != nil {
		res.Response = &jsengine.ResponseDoc{Status: res.Status, Headers: headerMap(res.Header), JSON: res.Parsed}
		_ = sess.SetCtxField("response", res.Response)
		ret, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookAfterUpstream)
		if ge != nil {
			return nil, nil, ge
		}
		if u := jsengine.UsageOf(ret); u != nil {
			res.Usage = u
			_ = sess.SetCtxField("usage", u)
		}
		res.Settle = jsengine.SettleRequested(ret)
		rb, err := jsengine.ReadCtx(sess)
		if err != nil {
			return nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
		}
		res.Async = rb.Async
		if res.Async != nil && res.Async.Settle {
			res.Settle = true
		}
		if res.Usage == nil && rb.Usage != nil {
			res.Usage = rb.Usage
		}
	}
	var snap *jsengine.Snapshot
	if sess != nil {
		snap, _ = jsengine.CaptureSnapshot(sess)
	}
	return res, snap, nil
}

// invoke sends the HTTP call and parses the answer.
func (r *Runner) invoke(ctx context.Context, spec *provider.Spec, call *callSpec) (*stepResult, *protocol.GatewayError) {
	if err := ssrf.CheckURL(call.URL, r.cfg.AllowPrivate); err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "ssrf_blocked", err.Error())
	}
	upCtx := ctx
	if d := spec.DefaultTimeoutMs; d > 0 {
		var cancel context.CancelFunc
		upCtx, cancel = context.WithTimeout(ctx, time.Duration(d)*time.Millisecond)
		defer cancel()
	}
	method := call.Method
	if method == "" {
		method = "POST"
	}
	req, err := http.NewRequestWithContext(upCtx, method, call.URL, bytes.NewReader(call.Body))
	if err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "bad_upstream_request", err.Error())
	}
	for k, v := range call.Headers {
		req.Header.Set(k, v)
	}
	if len(call.Query) > 0 {
		q := req.URL.Query()
		for k, v := range call.Query {
			q.Set(k, v)
		}
		req.URL.RawQuery = q.Encode()
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := r.cfg.HTTP.Do(req)
	if err != nil {
		e := retry.Classify(0, nil, nil, nil, err, nil).Err
		if upCtx.Err() == context.DeadlineExceeded {
			e = protocol.NewError(protocol.ClassTimeout, "upstream_timeout",
				"upstream did not answer within its declared budget")
		}
		return nil, e
	}
	defer resp.Body.Close()
	body := readAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		// The body is parsed for the message only; the raw bytes travel with the
		// error so the task's request record can show exactly what the upstream
		// answered.
		var parsed any
		if json.Unmarshal(body, &parsed) != nil {
			parsed = string(body)
		}
		return nil, retry.Classify(resp.StatusCode, resp.Header, parsed, body, nil, nil).Err
	}
	var parsed any
	_ = json.Unmarshal(body, &parsed)
	return &stepResult{Status: resp.StatusCode, Header: resp.Header, Body: body, Parsed: parsed}, nil
}

// applyAuth applies the declared auth to the final call.
func (r *Runner) applyAuth(ctx context.Context, spec *provider.Spec, key *keypool.Key, call *callSpec) error {
	if r.cfg.Auth == nil || key == nil {
		return nil
	}
	ar := &auth.Request{URL: call.URL, Headers: call.Headers, Query: call.Query}
	if err := r.cfg.Auth.Apply(ctx, spec, auth.KeyMaterial{
		ID: key.ID, Secret: key.Secret, Config: key.Config,
	}, ar); err != nil {
		return err
	}
	call.URL, call.Headers, call.Query = ar.URL, ar.Headers, ar.Query
	return nil
}

// createCall is the first upstream call.
//
// A model with endpoints sends the canonical body to the endpoint's path. A
// model that declares only an asyncJob sends it to asyncJob.create.path: there
// is no endpoint to derive the address from.
func (r *Runner) createCall(spec *provider.Spec, model provider.ModelSpec, ep provider.Endpoint, snap *jsengine.Snapshot) *callSpec {
	call := &callSpec{
		Method: "POST", Headers: map[string]string{}, Query: map[string]string{},
		Format: ep.FormatOrDefault(),
	}
	body := snap.Body
	if body == nil {
		body = bodyOf([]byte(snap.RawBody))
	}
	raw, _ := json.Marshal(body)

	if len(model.Endpoints) > 0 {
		req := &protocol.CanonicalRequest{
			ClientFormat: snap.ClientFormat,
			ClientBody:   []byte(snap.ClientBody),
		}
		req.SetRawBody(raw)
		if up, err := endpoint.BuildUpstream(req, spec, model, ep); err == nil {
			call.URL, call.Method = up.URL, up.Method
			call.Headers, call.Query, call.Body = up.Headers, up.Query, up.Body
		}
	} else {
		path := ep.Path
		if model.AsyncJob != nil && model.AsyncJob.Create.Path != "" {
			path = model.AsyncJob.Create.Path
		}
		call.URL = joinURL(spec.BaseURL, path)
		call.Body = raw
	}
	if call.URL == "" {
		call.URL = joinURL(spec.BaseURL, ep.Path)
	}
	mergeStaticHeaders(call, spec, model, ep)
	return call
}

// pollCall is a worker poll: the declared poll template, or the create path.
func (r *Runner) pollCall(spec *provider.Spec, model provider.ModelSpec, ep provider.Endpoint, upstreamJobID string) *callSpec {
	path := ""
	if model.AsyncJob != nil && model.AsyncJob.Poll.PathTemplate != "" {
		path = replaceJobID(model.AsyncJob.Poll.PathTemplate, upstreamJobID)
	} else {
		path = ep.Path
	}
	call := &callSpec{
		URL: joinURL(spec.BaseURL, path), Method: "GET",
		Headers: map[string]string{}, Query: map[string]string{},
		Format: ep.FormatOrDefault(),
	}
	mergeStaticHeaders(call, spec, model, ep)
	return call
}

// mergeStaticHeaders applies provider, model and endpoint header declarations.
func mergeStaticHeaders(call *callSpec, spec *provider.Spec, model provider.ModelSpec, ep provider.Endpoint) {
	if call.Headers == nil {
		call.Headers = map[string]string{}
	}
	for k, v := range spec.Headers {
		call.Headers[k] = v
	}
	for k, v := range model.Headers {
		call.Headers[k] = v
	}
	for k, v := range ep.Headers {
		call.Headers[k] = v
	}
}

// handleUpstreamFailure requeues retriable failures and terminates the rest.
func (r *Runner) handleUpstreamFailure(ctx context.Context, job *store.AsyncJob, ge *protocol.GatewayError, spec *provider.Spec) {
	if ge.Class == protocol.ClassRate || ge.Class == protocol.ClassNetwork || ge.Class == protocol.ClassTimeout {
		r.requeue(ctx, job, r.nextInterval(job, spec))
		return
	}
	r.terminate(ctx, job, protocol.JobFailed, ge.Code, ge.Message, ge.RawBody)
}

// taskResultURLs reads an artifact list out of a task-shaped response.
func taskResultURLs(v any) []string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	raw, ok := m["result"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, u := range raw {
		if s, ok := u.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

// applyBodyUsage records the billable dimensions the client asked for, so a
// one-call answer is priced like the request path would price it. They live in
// result_json's usage, which settlement reads before falling back to the row.
func (r *Runner) applyBodyUsage(job *store.AsyncJob, model provider.ModelSpec, snap *jsengine.Snapshot) {
	body, _ := snap.Body.(map[string]any)
	if body == nil {
		return
	}
	var u protocol.Usage
	if n, ok := toFloat(body["n"]); ok && n > 0 {
		u.Images = int64(n)
	} else if model.Kind == protocol.KindImage {
		u.Images = 1
	}
	if s, ok := body["size"].(string); ok {
		u.ImageSize = s
	}
	if d, ok := toFloat(body["duration"]); ok {
		u.Duration = d
	}
	if !u.IsZero() {
		job.Result = taskResultJSON(nil, "", nil, &u)
	}
}

// mergeStoredUsage folds the dimensions the client body declared underneath the
// ones the adapter reported.
func mergeStoredUsage(stored *protocol.Usage, reported map[string]any) *protocol.Usage {
	out := protocol.Usage{}
	if stored != nil {
		out = *stored
	}
	mergeUsage(&out, reported)
	if out.IsZero() {
		return nil
	}
	return &out
}

// declaredCreate reports whether the model's asyncJob declaration alone makes
// this a task (no hook is needed).
func declaredCreate(model provider.ModelSpec) bool { return model.AsyncJob != nil }
