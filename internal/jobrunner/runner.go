// Package jobrunner owns the async task lifecycle: polling, settlement,
// cancellation and content resolution. Adapters only convert request/response
// shapes.
package jobrunner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/auth"
	"github.com/easy-gateway/easy-gateway/internal/billing"
	"github.com/easy-gateway/easy-gateway/internal/endpoint"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/retry"
	"github.com/easy-gateway/easy-gateway/internal/ssrf"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// Config holds runner dependencies.
type Config struct {
	Store        *store.Store
	Registry     *provider.Registry
	Keys         *keypool.Selector
	Breaker      *retry.Breaker
	Billing      *billing.Service
	Auth         *auth.Applier
	HTTP         *http.Client
	Log          *slog.Logger
	InstanceID   string
	Workers      int
	LeaseTTL     time.Duration
	AllowPrivate bool
	Heartbeat    time.Duration
	CallbackBase string
}

// Runner polls jobs.
type Runner struct {
	cfg Config
}

// New builds a Runner.
func New(cfg Config) *Runner {
	if cfg.Workers <= 0 {
		cfg.Workers = 8
	}
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = 5 * time.Minute
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 30 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Runner{cfg: cfg}
}

// Cancel asks the upstream to stop a task and marks it canceled locally.
func (r *Runner) Cancel(ctx context.Context, job *store.AsyncJob) *protocol.GatewayError {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok {
		return protocol.NewError(protocol.ClassModelNotFound, "provider_gone", "provider not loaded")
	}
	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return protocol.NewError(protocol.ClassModelNotFound, "model_gone", "model not declared")
	}
	// The adapter's cancel stage builds the request; the declarative
	// asyncJob.cancel is the fallback when no hook is implemented.
	up, handled := r.cancelRequest(ctx, lp, model, job)
	if !handled {
		path := ""
		if model.AsyncJob != nil && model.AsyncJob.Cancel != nil {
			path = strings.ReplaceAll(model.AsyncJob.Cancel.PathTemplate, "{jobId}", url.PathEscape(job.JobID))
		}
		if path == "" {
			if err := r.cfg.Store.CancelJob(ctx, job.ID); err != nil {
				return protocol.NewError(protocol.ClassGateway, "cancel_failed", err.Error())
			}
			return nil
		}
		up = &endpoint.UpstreamRequest{URL: joinURL(lp.Spec.BaseURL, path), Method: "POST",
			Headers: map[string]string{}, Query: map[string]string{}}
	}
	if up != nil {
		if key, ok := r.keyFor(ctx, job); ok && key != nil {
			_ = r.cfg.Auth.Apply(ctx, lp.Spec, auth.KeyMaterial{ID: key.ID, Secret: key.Secret, Config: key.Config},
				&auth.Request{URL: up.URL, Headers: up.Headers, Query: up.Query})
		}
		if err := ssrf.CheckURL(up.URL, r.cfg.AllowPrivate); err == nil {
			req, err := http.NewRequestWithContext(ctx, orPost(up.Method), up.URL, nil)
			if err == nil {
				for k, v := range up.Headers {
					req.Header.Set(k, v)
				}
				if resp, err := r.cfg.HTTP.Do(req); err == nil {
					body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
					resp.Body.Close()
					if resp.StatusCode/100 == 2 {
						// The cancel response may carry state the adapter wants
						// to observe; run the stage response hooks.
						r.cancelResponse(ctx, job, resp, body)
					}
				}
			}
		}
	}
	if err := r.cfg.Store.CancelJob(ctx, job.ID); err != nil {
		return protocol.NewError(protocol.ClassGateway, "cancel_failed", err.Error())
	}
	return nil
}

// cancelRequest runs the cancel stage hooks. handled is false when the adapter
// implements no cancel hook, so the caller falls back to the declaration.
func (r *Runner) cancelRequest(ctx context.Context, lp *provider.LoadedProvider, model provider.ModelSpec, job *store.AsyncJob) (*endpoint.UpstreamRequest, bool) {
	if !lp.HasHooks {
		return nil, false
	}
	sess, err := acquire(lp)
	if err != nil {
		return nil, false
	}
	defer sess.Release()
	if !sess.Has("beforeCancel") && !sess.Has("afterCancel") {
		return nil, false
	}

	doc := &jsengine.CtxDoc{Kind: string(model.Kind), TraceID: job.ID}
	jsengine.ApplySnapshot(doc, decodeSnapshot(job))
	if doc.Async == nil {
		doc.Async = &jsengine.AsyncDoc{}
	}
	doc.Async.JobID = job.JobID
	doc.Async.Status = protocol.JobStatus(job.Status)
	doc.Request = jsengine.RequestDoc{BaseURL: lp.Spec.BaseURL, Method: "POST",
		Headers: map[string]string{}, Query: map[string]string{}}
	if err := jsengine.InitSession(sess, doc); err != nil {
		return nil, false
	}
	// Request side: beforeCancel.
	if _, ge := jsengine.CallHook(sess, lp.Spec.BaseURL, "beforeCancel"); ge != nil {
		r.cfg.Log.Warn("beforeCancel", "job", job.ID, "err", ge.Message)
	}
	rb, err := jsengine.ReadCtx(sess)
	if err != nil || rb.Request == nil {
		return nil, true
	}
	if rb.Request.URL == "" {
		return nil, true
	}
	return requestFromDoc(rb.Request), true
}

// cancelResponse runs the cancel stage's response hooks against the raw
// upstream response.
func (r *Runner) cancelResponse(ctx context.Context, job *store.AsyncJob, resp *http.Response, body []byte) {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return
	}
	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return
	}
	sess, err := acquire(lp)
	if err != nil {
		return
	}
	defer sess.Release()

	doc := &jsengine.CtxDoc{Kind: string(model.Kind), TraceID: job.ID}
	jsengine.ApplySnapshot(doc, decodeSnapshot(job))
	if doc.Async == nil {
		doc.Async = &jsengine.AsyncDoc{}
	}
	doc.Async.JobID = job.JobID
	doc.Async.Status = protocol.JobStatus(job.Status)
	if err := jsengine.InitSession(sess, doc); err != nil {
		return
	}
	var parsed any
	_ = json.Unmarshal(body, &parsed)
	respDoc := &jsengine.ResponseDoc{Status: resp.StatusCode, Headers: headerMap(resp.Header), JSON: parsed, Text: string(body)}
	_ = sess.SetCtxField("response", respDoc)

	// Upstream request cycle: afterCancel, then afterRequest.
	if _, ge := jsengine.CallHook(sess, lp.Spec.BaseURL, "afterCancel"); ge != nil {
		r.cfg.Log.Warn("afterCancel", "job", job.ID, "err", ge.Message)
	}
	if _, ge := jsengine.CallHook(sess, lp.Spec.BaseURL, "afterRequest"); ge != nil {
		r.cfg.Log.Warn("afterRequest", "job", job.ID, "err", ge.Message)
	}
}

// Run starts the worker pool until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) {
	for i := 0; i < r.cfg.Workers; i++ {
		go r.worker(ctx, i)
	}
	<-ctx.Done()
}

func (r *Runner) worker(ctx context.Context, id int) {
	// The claim tick bounds how long a due poll can wait. Transparent async
	// keeps a client request open on it, so it must stay short; the query is
	// indexed on next_poll_at and returns nothing when no job is due.
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			jobs, err := r.cfg.Store.ClaimJobs(ctx, r.cfg.InstanceID, 4, r.cfg.LeaseTTL)
			if err != nil {
				r.cfg.Log.Warn("claim jobs", "err", err)
				continue
			}
			for _, job := range jobs {
				r.pollOne(ctx, job)
			}
		}
	}
}

// pollOne performs a single poll for one job and updates its state.
func (r *Runner) pollOne(parent context.Context, job *store.AsyncJob) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()

	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok {
		r.terminate(ctx, job, protocol.JobFailed, "provider_gone", "provider no longer loaded")
		return
	}
	spec := lp.Spec
	model, found := findModel(spec, job.ModelID)
	if !found {
		r.terminate(ctx, job, protocol.JobFailed, "model_gone", "model no longer declared")
		return
	}

	// A task that outlives its declared budget is expired and refunded rather
	// than polled forever.
	if d := asyncTimeout(spec, model); d > 0 && time.Since(job.CreatedAt) > d {
		r.terminate(ctx, job, protocol.JobExpired, "task_timeout",
			"task exceeded its declared timeout")
		return
	}

	key, ok := r.keyFor(ctx, job)
	if !ok {
		r.requeue(ctx, job, 30*time.Second)
		return
	}

	// Heartbeat while the poll runs.
	hbCtx, stopHB := context.WithCancel(ctx)
	go r.heartbeat(hbCtx, job)

	res, ge := r.doPoll(ctx, lp, spec, model, job, key)
	stopHB()
	if ge != nil {
		if ge.Class == protocol.ClassRate || ge.Class == protocol.ClassNetwork || ge.Class == protocol.ClassTimeout {
			r.requeue(ctx, job, r.nextInterval(job, spec))
			return
		}
		r.terminate(ctx, job, protocol.JobFailed, ge.Code, ge.Message)
		return
	}

	job.Status = string(res.Status)
	if res.Progress != nil {
		job.Progress = int(*res.Progress)
	}
	job.Seconds = derefFloat(res.Seconds, job.Seconds)
	if res.Size != "" {
		job.Size = res.Size
	}
	if len(res.URLs) > 0 {
		job.Result, _ = json.Marshal(map[string]any{"urls": res.URLs, "size": res.Size})
	}
	if res.Error != nil {
		job.Error, _ = json.Marshal(res.Error)
	}

	if res.Status.Terminal() && !res.KeepPolling {
		r.settleTerminal(ctx, job, spec, model)
		return
	}
	job.Attempt++
	job.NextPollAt = time.Now().Add(r.nextInterval(job, spec))
	job.LeaseOwner = ""
	job.LeaseExpiresAt = nil
	if err := r.cfg.Store.UpdateJobProgress(ctx, job); err != nil {
		r.cfg.Log.Warn("update job progress", "job", job.ID, "err", err)
	}
}

// doPoll runs one poll request through the adapter's hooks.
func (r *Runner) doPoll(ctx context.Context, lp *provider.LoadedProvider, spec *provider.Spec, model provider.ModelSpec, job *store.AsyncJob, key *keypool.Key) (*jsengine.AsyncDoc, *protocol.GatewayError) {
	// Build the base request: poll path from asyncJob, or the create path.
	pollPath := ""
	if model.AsyncJob != nil && model.AsyncJob.Poll.PathTemplate != "" {
		pollPath = strings.ReplaceAll(model.AsyncJob.Poll.PathTemplate, "{jobId}", url.PathEscape(job.JobID))
	} else if len(model.Endpoints) > 0 {
		pollPath = model.Endpoints[0].Path
	}
	up := &endpoint.UpstreamRequest{
		URL: joinURL(spec.BaseURL, pollPath), Method: "GET",
		Headers: map[string]string{}, Query: map[string]string{},
	}
	if key != nil {
		_ = r.cfg.Auth.Apply(ctx, spec, auth.KeyMaterial{ID: key.ID, Secret: key.Secret, Config: key.Config},
			&auth.Request{URL: up.URL, Headers: up.Headers, Query: up.Query})
	}

	var sess *jsengine.Session
	if lp.HasHooks {
		s, err := acquire(lp)
		if err != nil {
			return nil, protocol.AsGateway(err, "js_pool_busy")
		}
		sess = s
		defer sess.Release()

		doc := &jsengine.CtxDoc{
			TraceID: job.ID, Attempt: job.Attempt + 1,
			Kind: string(model.Kind), RequestID: job.ID,
			Provider: jsengine.ProviderDoc{ID: spec.ID, BaseURL: spec.BaseURL},
			Model: jsengine.ModelDoc{UpstreamID: model.UpstreamName(), PublicName: model.ID,
				Kind: string(model.Kind), BaseURL: spec.BaseURL},
			Request: jsengine.RequestDoc{URL: up.URL, BaseURL: spec.BaseURL, Method: "GET",
				Headers: up.Headers, Query: up.Query},
			Body:  map[string]any{},
			State: map[string]any{},
			Async: &jsengine.AsyncDoc{
				JobID: job.JobID, Status: protocol.JobStatus(job.Status), Attempt: job.Attempt + 1,
				CallbackURL: r.cfg.CallbackBase,
			},
			Pricing: map[string]any{},
		}
		// Restore everything the create call knew, then override the per-call
		// fields. adapters rely on ctx.body/state/pricing surviving the gap.
		jsengine.ApplySnapshot(doc, decodeSnapshot(job))
		doc.Attempt = job.Attempt + 1
		if doc.Async == nil {
			doc.Async = &jsengine.AsyncDoc{}
		}
		doc.Async.JobID = job.JobID
		doc.Async.Status = protocol.JobStatus(job.Status)
		doc.Async.Attempt = job.Attempt + 1
		doc.Async.Progress = ptrFloat(float64(job.Progress))
		doc.Async.Seconds = ptrFloat(job.Seconds)
		doc.Async.Size = job.Size
		doc.Async.URLs = resultURLs(job.Result)
		doc.Async.Error = jobError(job.Error)
		doc.Request = jsengine.RequestDoc{URL: up.URL, BaseURL: spec.BaseURL, Method: "GET",
			Headers: up.Headers, Query: up.Query}
		if pricing := r.pricingDoc(ctx, model); pricing != nil {
			doc.Pricing = pricing
		}
		if err := jsengine.InitSession(sess, doc); err != nil {
			return nil, protocol.NewError(protocol.ClassAdapter, "ctx_init", err.Error())
		}
		// Request side: beforePoll.
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "beforePoll"); ge != nil {
			return nil, ge
		}
		rb, err := jsengine.ReadCtx(sess)
		if err != nil {
			return nil, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
		}
		if rb.Request != nil && rb.Request.URL != "" {
			up.URL = rb.Request.URL
			up.Method = rb.Request.Method
			if rb.Request.Headers != nil {
				up.Headers = rb.Request.Headers
			}
			if rb.Request.Query != nil {
				up.Query = rb.Request.Query
			}
			if rb.Request.Body != nil {
				if b, e := json.Marshal(rb.Request.Body); e == nil {
					up.Body = b
				}
			}
		}
	}

	if err := ssrf.CheckURL(up.URL, r.cfg.AllowPrivate); err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "ssrf_blocked", err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, orGet(up.Method), up.URL, nil)
	if err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "bad_poll_request", err.Error())
	}
	for k, v := range up.Headers {
		req.Header.Set(k, v)
	}
	resp, err := r.cfg.HTTP.Do(req)
	if err != nil {
		d := retry.Classify(0, nil, nil, err, nil)
		return nil, d.Err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		return nil, retry.Classify(resp.StatusCode, resp.Header, string(body), nil, nil).Err
	}

	// Business error (HTTP 200 with a failure code).
	var parsed any
	_ = json.Unmarshal(body, &parsed)

	var out *jsengine.AsyncDoc
	if sess != nil {
		doc := &jsengine.ResponseDoc{Status: resp.StatusCode, Headers: headerMap(resp.Header), JSON: parsed}
		_ = sess.SetCtxField("response", doc)
		// Upstream request cycle: afterPoll, then afterRequest.
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "afterPoll"); ge != nil {
			return nil, ge
		}
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "afterRequest"); ge != nil {
			return nil, ge
		}
		if rb, err := jsengine.ReadCtx(sess); err == nil && rb.Async != nil {
			out = rb.Async
		}
	}
	if out == nil {
		out = parseAsyncJobSpec(model, parsed)
	}
	if out.Status == "" {
		out.Status = protocol.JobInProgress
	}
	return out, nil
}

// parseAsyncJobSpec applies the declarative asyncJob rules.
func parseAsyncJobSpec(model provider.ModelSpec, parsed any) *jsengine.AsyncDoc {
	aj := model.AsyncJob
	if aj == nil {
		return &jsengine.AsyncDoc{Status: protocol.JobInProgress}
	}
	doc := &jsengine.AsyncDoc{Status: protocol.JobInProgress}
	if v, ok := lookup(parsed, aj.Poll.StatusPath); ok {
		if mapped, ok2 := aj.Poll.StatusMap[fmt.Sprint(v)]; ok2 {
			doc.Status = protocol.JobStatus(mapped)
		}
	}
	if v, ok := lookup(parsed, aj.Poll.ProgressPath); ok {
		if f, ok2 := toFloat(v); ok2 {
			doc.Progress = &f
		}
	}
	if v, ok := lookup(parsed, aj.Poll.SecondsPath); ok {
		if f, ok2 := toFloat(v); ok2 {
			doc.Seconds = &f
		}
	}
	if v, ok := lookup(parsed, aj.Poll.ResultPath); ok {
		switch urls := v.(type) {
		case string:
			doc.URLs = []string{urls}
		case []any:
			for _, u := range urls {
				if s, ok := u.(string); ok {
					doc.URLs = append(doc.URLs, s)
				}
			}
		}
	}
	return doc
}

func (r *Runner) settleTerminal(ctx context.Context, job *store.AsyncJob, spec *provider.Spec, model provider.ModelSpec) {
	// Price: the adapter's beforeSettle wins; otherwise perSecond/perImage from
	// the declaration; otherwise the reserved amount.
	pricing := model.Pricing
	actual := job.ReservedMicros
	if quote := r.runSettleHooks(ctx, job, model); quote != nil {
		actual = quote.Micros
	} else if r.cfg.Billing != nil && pricing != nil {
		snap, err := r.cfg.Billing.Resolve(ctx, billing.ResolveInput{
			ProviderID: job.ProviderID, ModelID: job.ModelID, SpecPricing: pricing,
		})
		if err == nil && snap != nil && snap.Pricing != nil {
			u := protocol.Usage{Seconds: job.Seconds, Images: imageCount(job)}
			if job.Size != "" {
				u.ImageSize = job.Size
			}
			actual, _ = billing.Compute(snap.Pricing, u)
			if actual == 0 {
				actual = job.ReservedMicros
			}
		}
	}
	refund := true
	if pricing != nil && pricing.RefundOnFailure != nil {
		refund = *pricing.RefundOnFailure
	}
	if job.Status == string(protocol.JobFailed) && !refund {
		actual = job.ReservedMicros
	}
	if job.Status == string(protocol.JobExpired) {
		actual = 0 // default to full refund on timeout
	}

	won, err := r.cfg.Store.FinishJob(ctx, job.ID, string(job.Status), actual,
		job.Result, job.Error)
	if err != nil {
		r.cfg.Log.Warn("finish job", "job", job.ID, "err", err)
		return
	}
	if !won {
		return // another instance settled it
	}
	delta := actual - job.ReservedMicros
	if delta != 0 && r.cfg.Billing != nil && job.UserID != "" {
		_, _ = r.cfg.Billing.Reserve(ctx, job.UserID, delta)
	}
	// Close the request row the create call opened.
	r.finishRequest(ctx, job, actual)
	// Release the key slot held for the task.
	if job.ProviderKeyID != "" && r.cfg.Keys != nil {
		_ = r.cfg.Store.ReleaseLease(ctx, job.ProviderKeyID, r.cfg.InstanceID)
	}
}

// runSettleHooks restores the frozen ctx at the terminal state and runs the
// settlement hooks. This happens whether or not the client is still connected.
func (r *Runner) runSettleHooks(ctx context.Context, job *store.AsyncJob, model provider.ModelSpec) *jsengine.SettleQuote {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return nil
	}
	sess, err := acquire(lp)
	if err != nil {
		return nil
	}
	defer sess.Release()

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
		return nil
	}
	var quote *jsengine.SettleQuote
	if _, ge := jsengine.CallHook(sess, lp.Spec.BaseURL, "afterUsage"); ge != nil {
		r.cfg.Log.Warn("afterUsage", "job", job.ID, "err", ge.Message)
	}
	if ret, ge := jsengine.CallHook(sess, lp.Spec.BaseURL, "beforeSettle"); ge != nil {
		r.cfg.Log.Warn("beforeSettle", "job", job.ID, "err", ge.Message)
	} else if m, ok := ret.(map[string]any); ok {
		if v, ok := toFloat(m["micros"]); ok {
			quote = &jsengine.SettleQuote{Micros: int64(v)}
			if c, ok := m["currency"].(string); ok {
				quote.Currency = c
			}
		}
	}
	return quote
}

// imageCount is the number of artifacts a job produced; image billing is per
// image, video billing per second.
func imageCount(job *store.AsyncJob) int64 {
	if n := len(resultURLs(job.Result)); n > 0 {
		return int64(n)
	}
	return 1
}

// finishRequest closes the request row opened at creation.
func (r *Runner) finishRequest(ctx context.Context, job *store.AsyncJob, actual int64) {
	rec, err := r.cfg.Store.GetRequest(ctx, job.RequestID)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	rec.Status = "success"
	rec.HTTPStatus = 200
	rec.CostMicros = actual
	rec.BillingState = "settled"
	rec.FinishedAt = &now
	rec.Seconds = job.Seconds
	rec.Images = imageCount(job)
	if job.Status == string(protocol.JobFailed) {
		rec.Status = "error"
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(job.Error, &e)
		rec.ErrorCode = e.Code
		rec.ErrorMsg = e.Message
		rec.ErrorScope = string(protocol.ScopeUpstream)
	}
	if err := r.cfg.Store.UpdateRequest(ctx, rec); err != nil {
		r.cfg.Log.Warn("update request at settle", "request", job.RequestID, "err", err)
	}
}

func (r *Runner) terminate(ctx context.Context, job *store.AsyncJob, status protocol.JobStatus, code, msg string) {
	job.Status = string(status)
	job.Error, _ = json.Marshal(map[string]string{"code": code, "message": msg})
	r.settleTerminal(ctx, job, nil, provider.ModelSpec{})
}

func (r *Runner) requeue(ctx context.Context, job *store.AsyncJob, d time.Duration) {
	job.NextPollAt = time.Now().Add(d)
	job.LeaseOwner = ""
	job.LeaseExpiresAt = nil
	_ = r.cfg.Store.UpdateJobProgress(ctx, job)
}

func (r *Runner) nextInterval(job *store.AsyncJob, spec *provider.Spec) time.Duration {
	base := 3 * time.Second
	max := 15 * time.Second
	if spec != nil && spec.AsyncDefaults != nil {
		if spec.AsyncDefaults.IntervalMs > 0 {
			base = time.Duration(spec.AsyncDefaults.IntervalMs) * time.Millisecond
		}
		if spec.AsyncDefaults.MaxIntervalMs > 0 {
			max = time.Duration(spec.AsyncDefaults.MaxIntervalMs) * time.Millisecond
		}
	}
	d := base
	for i := 0; i < job.Attempt && i < 8; i++ {
		d *= 2
		if d >= max {
			return max
		}
	}
	return d
}

func (r *Runner) heartbeat(ctx context.Context, job *store.AsyncJob) {
	t := time.NewTicker(r.cfg.Heartbeat)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = r.cfg.Store.RenewJobLease(ctx, job.ID, r.cfg.InstanceID, r.cfg.LeaseTTL)
		}
	}
}

func (r *Runner) keyFor(ctx context.Context, job *store.AsyncJob) (*keypool.Key, bool) {
	if r.cfg.Keys == nil {
		return nil, true
	}
	keys := r.cfg.Keys.KeysFor(job.ProviderID)
	for _, k := range keys {
		if k.ID == job.ProviderKeyID {
			return k, true
		}
	}
	return nil, false
}

func acquire(lp *provider.LoadedProvider) (*jsengine.Session, error) {
	p, ok := lp.Pool.(*jsengine.Pool)
	if !ok || p == nil {
		return nil, protocol.NewError(protocol.ClassGateway, "js_pool_unavailable", "JS pool not initialised")
	}
	return p.Acquire(context.Background(), 100*time.Millisecond)
}

func findModel(spec *provider.Spec, id string) (provider.ModelSpec, bool) {
	for _, m := range spec.Models {
		if m.ID == id {
			return m, true
		}
	}
	return provider.ModelSpec{}, false
}

func joinURL(base, path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}

func lookup(doc any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}
	cur := doc
	for _, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[seg]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case int:
		return float64(n), true
	}
	return 0, false
}

// mergeUsage folds adapter-reported usage into u.
func mergeUsage(u *protocol.Usage, m map[string]any) {
	if v, ok := toFloat(m["seconds"]); ok {
		u.Seconds = v
	}
	if v, ok := toFloat(m["images"]); ok {
		u.Images = int64(v)
	}
	if s, ok := m["size"].(string); ok {
		u.ImageSize = s
	}
}

func derefFloat(p *float64, d float64) float64 {
	if p == nil {
		return d
	}
	return *p
}

func orGet(m string) string {
	if m == "" {
		return "GET"
	}
	return m
}

// requestFromDoc rebuilds an upstream request from a hook's request doc.
func requestFromDoc(d *jsengine.RequestDoc) *endpoint.UpstreamRequest {
	up := &endpoint.UpstreamRequest{URL: d.URL, Method: d.Method, Headers: d.Headers, Query: d.Query}
	if d.Body != nil {
		if b, err := json.Marshal(d.Body); err == nil {
			up.Body = b
		}
	}
	if up.Headers == nil {
		up.Headers = map[string]string{}
	}
	if up.Query == nil {
		up.Query = map[string]string{}
	}
	return up
}

func headerMap(h http.Header) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

func decodeSnapshot(job *store.AsyncJob) *jsengine.Snapshot {
	if len(job.CtxSnapshot) == 0 {
		return nil
	}
	var s jsengine.Snapshot
	if err := json.Unmarshal(job.CtxSnapshot, &s); err != nil {
		return nil
	}
	return &s
}

func ptrFloat(v float64) *float64 { return &v }

// asyncTimeout resolves the task deadline: the model's poll timeout wins over
// the provider default. Zero means no deadline.
func asyncTimeout(spec *provider.Spec, model provider.ModelSpec) time.Duration {
	if model.AsyncJob != nil && model.AsyncJob.Poll.TimeoutMs > 0 {
		return time.Duration(model.AsyncJob.Poll.TimeoutMs) * time.Millisecond
	}
	if spec != nil && spec.AsyncDefaults != nil && spec.AsyncDefaults.TimeoutMs > 0 {
		return time.Duration(spec.AsyncDefaults.TimeoutMs) * time.Millisecond
	}
	return 0
}

func resultURLs(raw json.RawMessage) []string {
	var r struct {
		URLs []string `json:"urls"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.URLs
}

func jobError(raw json.RawMessage) *jsengine.AsyncError {
	if len(raw) == 0 {
		return nil
	}
	var e jsengine.AsyncError
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil
	}
	if e.Code == "" && e.Message == "" {
		return nil
	}
	return &e
}
