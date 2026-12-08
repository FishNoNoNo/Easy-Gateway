// Package jobrunner owns the async task lifecycle: polling, settlement and
// content resolution. Adapters only convert request/response shapes.
package jobrunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/auth"
	"github.com/easy-gateway/easy-gateway/internal/billing"
	"github.com/easy-gateway/easy-gateway/internal/endpoint"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/retry"
	"github.com/easy-gateway/easy-gateway/internal/secure"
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
	// WebhookSecret verifies upstream callback signatures declared by an
	// adapter. Nil disables verification.
	WebhookSecret *secure.HMAC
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

// Run polls jobs until ctx is cancelled.
//
// One loop claims; a bounded goroutine pool runs the polls.
func (r *Runner) Run(ctx context.Context) {
	slots := make(chan struct{}, r.cfg.Workers)
	var wg sync.WaitGroup
	defer wg.Wait()

	// The claim tick bounds how long a due poll can wait.
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// A shutdown tick can win over ctx.Done().
			if ctx.Err() != nil {
				return
			}
			free := r.cfg.Workers - len(slots)
			if free <= 0 {
				continue
			}
			jobs, err := r.cfg.Store.ClaimJobs(ctx, r.cfg.InstanceID, free, r.cfg.LeaseTTL)
			if err != nil {
				// A cancelled context during claim is a normal shutdown.
				if ctx.Err() != nil || errors.Is(err, context.Canceled) {
					return
				}
				r.cfg.Log.Warn("claim jobs", "err", err)
				continue
			}
			for _, job := range jobs {
				slots <- struct{}{}
				wg.Add(1)
				go func(job *store.AsyncJob) {
					defer wg.Done()
					defer func() { <-slots }()
					r.pollOne(ctx, job)
				}(job)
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
	spec := r.providerSpec(ctx, lp, job.ProviderID)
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
	job.Duration = derefFloat(res.Duration, job.Duration)
	if res.Size != "" {
		job.Size = res.Size
	}
	if res.NeedsContent || len(res.URLs) > 0 {
		job.Result = jobResultJSON(res)
	}
	if res.Error != nil {
		job.Error, _ = json.Marshal(res.Error)
	}

	if res.Status.Terminal() && !res.KeepPolling {
		r.applyTerminal(ctx, job, spec, model, res)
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

// applyTerminal records a task's final state and settles it. applyTerminalOn is
// the webhook form, which already holds a mounted session.
func (r *Runner) applyTerminal(ctx context.Context, job *store.AsyncJob, spec *provider.Spec, model provider.ModelSpec, res *jsengine.AsyncDoc) {
	r.applyTerminalOn(ctx, job, spec, model, res, nil)
}

func (r *Runner) applyTerminalOn(ctx context.Context, job *store.AsyncJob, spec *provider.Spec, model provider.ModelSpec, res *jsengine.AsyncDoc, sess *jsengine.Session) {
	job.Status = string(res.Status)
	if res.Progress != nil {
		job.Progress = int(*res.Progress)
	}
	job.Duration = derefFloat(res.Duration, job.Duration)
	if res.Size != "" {
		job.Size = res.Size
	}
	if res.NeedsContent || len(res.URLs) > 0 {
		job.Result = jobResultJSON(res)
	}
	// Resolve artifacts that the poll marked as not directly usable.
	if res.NeedsContent {
		if target, ok := r.Content(ctx, job, nil); ok && target.URL != "" {
			job.Result, _ = json.Marshal(map[string]any{"urls": []string{target.URL}})
		}
	}
	if res.Error != nil {
		job.Error, _ = json.Marshal(res.Error)
	}
	r.settleTerminalOn(ctx, job, spec, model, sess)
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
		// Restore the create-time ctx, then set the per-call fields.
		jsengine.ApplySnapshot(doc, decodeSnapshot(job))
		doc.Attempt = job.Attempt + 1
		if doc.Async == nil {
			doc.Async = &jsengine.AsyncDoc{}
		}
		doc.Async.JobID = job.JobID
		doc.Async.Status = protocol.JobStatus(job.Status)
		doc.Async.Attempt = job.Attempt + 1
		doc.Async.Progress = ptrFloat(float64(job.Progress))
		doc.Async.Duration = ptrFloat(job.Duration)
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
	if v, ok := lookup(parsed, aj.Poll.DurationPath); ok {
		if f, ok2 := toFloat(v); ok2 {
			doc.Duration = &f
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
	r.settleTerminalOn(ctx, job, spec, model, nil)
}

// settleTerminalOn is settleTerminal with an optional live session. A zero spec
// or model means the caller only knows the job row.
func (r *Runner) settleTerminalOn(ctx context.Context, job *store.AsyncJob, spec *provider.Spec, model provider.ModelSpec, sess *jsengine.Session) {
	if spec == nil || model.ID == "" {
		if lp, ok := r.cfg.Registry.Get(job.PluginID); ok {
			if spec == nil {
				spec = r.providerSpec(ctx, lp, job.ProviderID)
			}
			if model.ID == "" {
				if m, found := findModel(spec, job.ModelID); found {
					model = m
				}
			}
		}
	}
	// Price: the adapter's beforeSettle wins; otherwise perSecond/perImage from
	// the declaration; otherwise the reserved amount.
	//
	// A price table and a quote both speak the model's currency; actual is kept
	// as model-currency micros until the single fold into USD below, so the
	// refund-on-failure branches compare like with like.
	pricing := model.Pricing
	actual := job.ReservedMicros
	modelCurrency := "USD"
	if job_snap, err := r.cfg.Billing.Resolve(ctx, billing.ResolveInput{
		ProviderID: job.ProviderID, ModelID: job.ModelID, SpecPricing: pricing,
	}); err == nil && job_snap != nil {
		modelCurrency = job_snap.Currency
	}
	quote, quoteFXRate := r.runSettleHooksOn(ctx, job, model, sess)
	// quote.Micros is already folded to USD by runSettleHooksOn.
	var quoteIsUSD bool
	if quote != nil {
		actual = quote.Micros
		quoteIsUSD = true
	} else if r.cfg.Billing != nil && pricing != nil {
		snap, err := r.cfg.Billing.Resolve(ctx, billing.ResolveInput{
			ProviderID: job.ProviderID, ModelID: job.ModelID, SpecPricing: pricing,
		})
		if err == nil && snap != nil && snap.Pricing != nil {
			u := protocol.Usage{Duration: job.Duration, Images: imageCount(job)}
			if job.Size != "" {
				u.ImageSize = job.Size
			}
			// Fold the unit prices into USD first; the reserved fallback is
			// already USD.
			actual, _ = billing.Compute(billing.PricingInUSD(snap), u)
			if actual == 0 {
				actual = job.ReservedMicros
				quoteIsUSD = true
			}
		}
	}
	if actual > 0 && !quoteIsUSD && r.cfg.Billing != nil {
		micros, _, err := r.cfg.Billing.ToUSD(ctx, modelCurrency, actual, 0)
		if err == nil {
			actual = micros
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
	// A failed task with refundOnFailure (the default) is refunded outright;
	// the declarative price must not stand in for a charge.
	if job.Status == string(protocol.JobFailed) && refund {
		actual = 0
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
	// Price, and take back whatever the reservation over-covered.
	delta := job.ReservedMicros - actual
	if delta != 0 && r.cfg.Billing != nil && job.UserID != "" {
		keyID := ""
		if rec, err := r.cfg.Store.GetRequest(ctx, job.RequestID); err == nil {
			keyID = rec.GatewayKeyID
		}
		if delta > 0 {
			_ = r.cfg.Billing.Refund(ctx, job.UserID, keyID, delta)
		} else {
			_, _ = r.cfg.Billing.Reserve(ctx, job.UserID, keyID, -delta)
		}
	}
	// Close the request row the create call opened.
	r.finishRequest(ctx, job, actual, quoteFXRate)
	// Release the key slot held for the task. The row is the source of truth:
	// any instance may settle, and the lease is keyed by the row's owner.
	if job.ProviderKeyID != "" && r.cfg.Keys != nil {
		_ = r.cfg.Store.ReleaseLease(ctx, job.ProviderKeyID, r.cfg.InstanceID)
	}
}

// runSettleHooks restores the frozen ctx at the terminal state and runs the
// settlement hooks, whether or not the client is still connected.
func (r *Runner) runSettleHooks(ctx context.Context, job *store.AsyncJob, model provider.ModelSpec) (*jsengine.SettleQuote, float64) {
	return r.runSettleHooksOn(ctx, job, model, nil)
}

// runSettleHooksOn runs the settlement hooks on a live session when the caller
// already has one mounted; otherwise it rebuilds ctx from the snapshot.
//
// The returned quote is already in micro-USD; the second value is the
// currency-per-USD rate it was written in (1 for USD, 0 when no quote).
func (r *Runner) runSettleHooksOn(ctx context.Context, job *store.AsyncJob, model provider.ModelSpec, live *jsengine.Session) (*jsengine.SettleQuote, float64) {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return nil, 0
	}
	sess := live
	if sess == nil {
		s, err := acquire(lp)
		if err != nil {
			return nil, 0
		}
		defer s.Release()
		sess = s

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
		if err := jsengine.InitSession(sess, doc); err != nil {
			return nil, 0
		}
	}
	if pricing := r.pricingDoc(ctx, model); pricing != nil {
		_ = sess.SetCtxField("pricing", pricing)
	}
	spec := r.providerSpec(ctx, lp, job.ProviderID)
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, "afterUsage"); ge != nil {
		r.cfg.Log.Warn("afterUsage", "job", job.ID, "err", ge.Message)
	}
	q := quoteFromHook(sess, spec.BaseURL, "beforeSettle")
	if q == nil {
		if rb, err := jsengine.ReadCtx(sess); err == nil {
			q = jsengine.QuoteOf(rb.Quote)
		}
	}
	if q == nil {
		return nil, 0
	}
	// A quote without a currency is in the model's currency, like ctx.pricing.
	modelCurrency, modelRate := "USD", float64(1)
	if snap, err := r.cfg.Billing.Resolve(ctx, billing.ResolveInput{
		ProviderID: job.ProviderID, ModelID: job.ModelID, SpecPricing: model.Pricing,
	}); err == nil && snap != nil {
		modelCurrency = snap.Currency
		if snap.PricingFXRate > 0 {
			modelRate = snap.PricingFXRate
		}
	}
	rate, err := r.convertQuote(ctx, q, modelCurrency, modelRate)
	if err != nil {
		r.cfg.Log.Warn("adapter beforeSettle quote", "job", job.ID, "err", err, "currency", q.Currency)
		return nil, 0
	}
	return q, rate
}

// convertQuote folds a model-currency quote into micro-USD, returning the rate
// used. An empty currency inherits the model's.
func (r *Runner) convertQuote(ctx context.Context, q *jsengine.SettleQuote, modelCurrency string, fxRate float64) (float64, error) {
	currency := q.Currency
	if currency == "" {
		currency = modelCurrency
	}
	if currency == "" || currency == "USD" {
		return 1, nil
	}
	if r.cfg.Billing == nil {
		return 0, fmt.Errorf("cannot convert %s quote without billing", currency)
	}
	// Only the model's own currency matches the snapshot's rate.
	rate := 0.0
	if currency == modelCurrency {
		rate = fxRate
	}
	micros, rate, err := r.cfg.Billing.ToUSD(ctx, currency, q.Micros, rate)
	if err != nil {
		return 0, err
	}
	q.Micros = micros
	q.Currency = currency
	return rate, nil
}

// quoteFromHook runs one settlement hook and reads its { micros } return.
func quoteFromHook(sess *jsengine.Session, baseURL, hook string) *jsengine.SettleQuote {
	ret, ge := jsengine.CallHook(sess, baseURL, hook)
	if ge != nil {
		return nil
	}
	m, ok := ret.(map[string]any)
	if !ok {
		return nil
	}
	return jsengine.QuoteOf(m)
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
func (r *Runner) finishRequest(ctx context.Context, job *store.AsyncJob, actual int64, quoteFXRate float64) {
	rec, err := r.cfg.Store.GetRequest(ctx, job.RequestID)
	if err != nil {
		return
	}
	now := time.Now().UTC()
	rec.Status = "success"
	rec.HTTPStatus = 200
	rec.CostMicros = actual
	rec.BillingState = "settled"
	if quoteFXRate > 0 {
		rec.PricingFXRate = &quoteFXRate
	}
	rec.FinishedAt = &now
	rec.Duration = job.Duration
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

// providerSpec resolves the spec a provider instance dials through, with the
// operator's base_url override applied.
func (r *Runner) providerSpec(ctx context.Context, lp *provider.LoadedProvider, providerID string) *provider.Spec {
	if lp == nil || lp.Spec == nil {
		return nil
	}
	spec := lp.Spec
	if r.cfg.Store == nil || providerID == "" {
		return spec
	}
	p, err := r.cfg.Store.GetProvider(ctx, providerID)
	if err != nil || p.BaseURL == "" {
		return spec
	}
	overridden := *spec
	overridden.BaseURL = p.BaseURL
	return &overridden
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
	if v, ok := toFloat(m["duration"]); ok {
		u.Duration = v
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

func headerMap(h http.Header) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

// valueMap flattens url.Values to the first value each.
func valueMap(v url.Values) map[string]string {
	if len(v) == 0 {
		return nil
	}
	out := make(map[string]string, len(v))
	for k, vs := range v {
		if len(vs) > 0 {
			out[k] = vs[0]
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

// jobResultJSON stores the poll outcome: the artifact list, the size, and the
// flag that says whether the URLs still need the content stage.
func jobResultJSON(res *jsengine.AsyncDoc) json.RawMessage {
	out := map[string]any{"urls": res.URLs, "size": res.Size}
	if res.NeedsContent {
		out["needsContent"] = true
	}
	b, _ := json.Marshal(out)
	return b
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
