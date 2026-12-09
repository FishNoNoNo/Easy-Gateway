// Package engine orchestrates a single request: routing, key selection, hook
// execution, upstream IO, retries, and settlement. It is the only package that
// knows the full ordering.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/auth"
	"github.com/easy-gateway/easy-gateway/internal/billing"
	"github.com/easy-gateway/easy-gateway/internal/endpoint"
	"github.com/easy-gateway/easy-gateway/internal/jobrunner"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/retry"
	"github.com/easy-gateway/easy-gateway/internal/router"
	"github.com/easy-gateway/easy-gateway/internal/ssrf"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// Clock allows tests to fake time.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// Config holds engine dependencies.
type Config struct {
	Registry     *provider.Registry
	Router       *router.Router
	Keys         *keypool.Selector
	Breaker      *retry.Breaker
	Billing      *billing.Service
	Store        *store.Store
	Auth         *auth.Applier
	HTTP         *http.Client
	Log          *slog.Logger
	Clock        Clock
	InstanceID   string
	MaxAttempts  int
	UpstreamTO   time.Duration
	ClientTO     time.Duration
	Heartbeat    time.Duration
	AllowPrivate bool
	// Jobs adopts async tasks the adapters declare on a normal request. Nil
	// disables transparent async: an adapter that returns a jobId is an error.
	Jobs Jobs
	// CallbackBase is the public base URL callbacks are built from. Empty means
	// the adapter is handed no ctx.async.callbackUrl.
	CallbackBase string
}

// Engine is the request orchestrator.
type Engine struct {
	cfg  Config
	rnd  *rand.Rand
	rndM sync.Mutex
}

// New builds an Engine.
func New(cfg Config) *Engine {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Clock == nil {
		cfg.Clock = realClock{}
	}
	if cfg.HTTP == nil {
		cfg.HTTP = http.DefaultClient
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.UpstreamTO <= 0 {
		cfg.UpstreamTO = 120 * time.Second
	}
	if cfg.ClientTO <= 0 {
		cfg.ClientTO = 300 * time.Second
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 15 * time.Second
	}
	return &Engine{cfg: cfg, rnd: rand.New(rand.NewSource(time.Now().UnixNano()))}
}

// ClientTimeout exposes the configured client budget.
func (e *Engine) ClientTimeout() time.Duration { return e.cfg.ClientTO }

// Request is one ingress call.
type Request struct {
	TraceID      string
	UserID       string
	GatewayKeyID string
	Req          *protocol.CanonicalRequest
	Stream       bool
	Deadline     time.Time
	// StartedAt is when the gateway began the request, pinned in Do. The stream
	// loop needs it to measure time-to-first-byte.
	StartedAt    time.Time
	IdemKey      string
	Display      string
	DisableRetry bool
	// AsyncJobID is the gateway job id for a task this request may create. It is
	// generated before the upstream call so ctx.async.callbackUrl can embed it;
	// a synchronous response simply never uses it.
	AsyncJobID string
}

// Result is either a complete body or a stream channel.
type Result struct {
	Status int
	Header http.Header
	Body   []byte
	Stream <-chan protocol.StreamEvent
	// Async is set when the adapter declared an async task on this call. The
	// engine hands it to the job runner instead of settling.
	Async *jobrunner.AsyncHandoff
}

// Jobs is the job runner as the engine sees it: adopt an upstream task the
// adapter already created, wait for its terminal state, and render the final
// client response.
type Jobs interface {
	Adopt(ctx context.Context, h *jobrunner.AsyncHandoff) (jobID string, ge *protocol.GatewayError)
	Wait(ctx context.Context, jobID string) *protocol.GatewayError
	Render(ctx context.Context, jobID string) (status int, body []byte, ge *protocol.GatewayError)
}

// Do runs the full request lifecycle. Retries all happen before the first
// byte is returned to the client.
func (e *Engine) Do(ctx context.Context, req Request) (Result, error) {
	start := e.cfg.Clock.Now()
	req.StartedAt = start
	// The job id is generated before any upstream call: ctx.async.callbackUrl
	// embeds it, and adopting the task later persists the row under this id.
	if req.AsyncJobID == "" {
		req.AsyncJobID = jobrunner.NewID()
	}
	if req.Deadline.IsZero() {
		req.Deadline = start.Add(e.cfg.ClientTO)
	}

	res, err := e.cfg.Router.Resolve(req.Req.Model)
	if err != nil {
		return Result{}, err
	}
	if req.Req.Kind == "" {
		req.Req.Kind = res.Kind
	}
	if req.Req.Kind != res.Kind {
		return Result{}, protocol.NewError(protocol.ClassCapability, "kind_mismatch",
			fmt.Sprintf("model %s is %s, request is %s", res.PublicName, res.Kind, req.Req.Kind))
	}
	req.Req.Stream = req.Stream

	// created_at is part of the row identity used by the second write
	// (streams persist twice), so it must not be re-derived.
	createdAt := e.cfg.Clock.Now().UTC().Truncate(time.Millisecond)
	rec := &store.Request{
		CreatedAt: createdAt,
		TraceID:   req.TraceID, InstanceID: e.cfg.InstanceID,
		UserID: req.UserID, GatewayKeyID: req.GatewayKeyID,
		PublicModel: res.PublicName, Kind: string(req.Req.Kind),
		Status: "pending", Stream: req.Stream, Currency: "USD", BillingState: "reserved",
	}

	// Idempotency: replaying a completed key returns the stored response.
	if req.IdemKey != "" && !req.Stream && e.cfg.Store != nil {
		if rec2, err := e.cfg.Store.GetIdempotency(ctx, req.IdemKey); err == nil {
			return Result{Status: rec2.StatusCode, Header: http.Header{"Content-Type": {"application/json"}}, Body: rec2.ResponseJSON}, nil
		}
	}

	costs := &costState{}
	result, ge := e.attemptChain(ctx, req, res, rec, costs)
	// A handed-off stream is owned by streamLoop, which writes the row when the
	// stream ends. Writing rec here would race it and persist a second row.
	if ge == nil && req.Stream && result.Stream != nil {
		return result, nil
	}
	// An adapter that declared an async task hands control to the job runner.
	// The client request stays open (transparent async) or returns immediately
	// (task-style), depending on what Render does.
	if ge == nil && result.Async != nil {
		return e.adoptAsync(ctx, req, res, rec, costs, result.Async)
	}

	now := e.cfg.Clock.Now()
	rec.LatencyMs = int(now.Sub(start).Milliseconds())
	rec.FinishedAt = &now
	if ge != nil {
		rec.Status = "error"
		rec.HTTPStatus = ge.HTTPStatus
		rec.ErrorScope = string(ge.Scope)
		rec.ErrorCode = ge.Code
		rec.ErrorMsg = truncate(ge.Message, 1024)
	} else {
		rec.Status = "success"
		rec.HTTPStatus = result.Status
	}
	if err := e.finalize(ctx, req, rec, costs, ge == nil); err != nil {
		e.cfg.Log.Error("finalize request", "err", err, "trace_id", req.TraceID)
	}
	if ge != nil {
		e.maybeStoreIdempotency(ctx, req, nil, ge)
		return Result{}, ge
	}
	if !req.Stream {
		e.maybeStoreIdempotency(ctx, req, &result, nil)
	}
	return result, nil
}

// adoptAsync hands an adapter-declared task to the job runner and, for a
// transparent endpoint, blocks until it reaches a terminal state.
func (e *Engine) adoptAsync(ctx context.Context, req Request, res *router.Resolution, rec *store.Request, costs *costState, h *jobrunner.AsyncHandoff) (Result, error) {
	if e.cfg.Jobs == nil {
		e.releaseHold(ctx, req, costs)
		return Result{}, protocol.NewError(protocol.ClassCapability, "async_unsupported",
			"adapter declared an async task but the job runner is disabled")
	}
	h.Reserved = costs.held
	jobID, ge := e.cfg.Jobs.Adopt(ctx, h)
	if ge != nil {
		if h.Lease != nil {
			h.Lease.Release() // the task never became a job row
		}
		// The hold never reached a job row, so this request still owns it.
		e.releaseHold(ctx, req, costs)
		return Result{}, ge
	}
	// The job row now carries the hold as its reservation.
	costs.held = 0
	// The client budget bounds the wait, not the task: a timeout returns 504
	// while the worker keeps polling to the terminal state.
	waitCtx := ctx
	if !req.Deadline.IsZero() {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithDeadline(ctx, req.Deadline)
		defer cancel()
	}
	if ge := e.cfg.Jobs.Wait(waitCtx, jobID); ge != nil {
		return Result{}, ge
	}
	status, body, ge := e.cfg.Jobs.Render(ctx, jobID)
	if ge != nil {
		return Result{}, ge
	}
	return Result{Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: body}, nil
}

// costState accumulates usage across attempts.
type costState struct {
	usage protocol.Usage
	// held is the outstanding quota hold taken from ctx.reserve. Attempts add
	// to it; a failed attempt releases its own hold, and settlement converts the
	// rest into a real charge (delta = actual - held). It is micro-USD.
	held int64
	// reserveFXRate is the declared-currency-per-USD rate the most recent hold
	// was converted with, for the request row's pricing_fx_rate.
	reserveFXRate float64
	actual        int64
	snapshot      *billing.Snapshot
	// settleOverride is set when the adapter's beforeSettle returned an
	// explicit price; settle() then leaves actual alone.
	settleOverride bool
	// quoteFXRate is the declared-currency-per-USD rate the adapter's quote was
	// converted with (1 for USD). Zero means no quote priced this request.
	quoteFXRate float64
}

// modelCurrency returns the currency the model's prices and amounts are
// written in, plus the currency-per-USD rate resolved with them. An empty
// currency means USD.
func (e *Engine) modelCurrency(cand router.Candidate) (string, float64) {
	if e.cfg.Billing == nil {
		return "USD", 1
	}
	snap, err := e.cfg.Billing.Resolve(context.Background(), billing.ResolveInput{
		ProviderID: cand.ProviderID, ModelID: cand.ModelID, SpecPricing: cand.Model.Pricing,
	})
	if err != nil || snap == nil {
		return "USD", 1
	}
	rate := snap.PricingFXRate
	if rate <= 0 {
		rate = 1
	}
	return snap.Currency, rate
}

// holdReserve converts a ctx.reserve and charges its quota hold. A reservation
// with no currency defaults to the model's declared currency: every amount an
// adapter writes is in that currency unless it says otherwise.
func (e *Engine) holdReserve(ctx context.Context, req Request, costs *costState, r *jsengine.ReserveDoc, modelCurrency string, fxRate float64) *protocol.GatewayError {
	if r == nil || r.Micros <= 0 || e.cfg.Billing == nil || req.UserID == "" {
		return nil
	}
	currency := r.Currency
	if currency == "" {
		currency = modelCurrency
	}
	micros, rate, err := e.cfg.Billing.ToUSD(ctx, currency, r.Micros, fxRate)
	if err != nil {
		return protocol.NewError(protocol.ClassAdapter, "reserve_currency", err.Error())
	}
	if micros <= 0 {
		return nil
	}
	ok, rerr := e.cfg.Billing.Reserve(ctx, req.UserID, req.GatewayKeyID, micros)
	if rerr != nil {
		return protocol.NewError(protocol.ClassGateway, "quota_error", rerr.Error())
	}
	if !ok {
		return protocol.NewError(protocol.ClassRate, "quota_exceeded", "quota exceeded").WithStatus(402)
	}
	costs.held += micros
	costs.reserveFXRate = rate
	return nil
}

// releaseHold refunds the outstanding hold.
func (e *Engine) releaseHold(ctx context.Context, req Request, costs *costState) {
	if costs.held <= 0 || e.cfg.Billing == nil {
		return
	}
	_ = e.cfg.Billing.Refund(context.WithoutCancel(ctx), req.UserID, req.GatewayKeyID, costs.held)
	costs.held = 0
}

// attemptChain walks priority groups, targets, keys and endpoints in order.
func (e *Engine) attemptChain(ctx context.Context, req Request, res *router.Resolution, rec *store.Request, costs *costState) (Result, *protocol.GatewayError) {
	// Budget counts every upstream attempt, including ones spent walking the
	// endpoint list. X-EG-Retry: false collapses it to a single attempt while
	// still allowing endpoint failover.
	maxAttempts := maxInt(e.cfg.MaxAttempts, 6)
	if req.DisableRetry {
		maxAttempts = 1
	}
	budget := retry.NewBudget(maxAttempts, req.Deadline)
	lastErr := protocol.NewError(protocol.ClassUpstream, "no_available_target", "no available target")

	for _, group := range res.Groups {
		// Try each candidate in the group until one is healthy.
		tried := map[string]bool{}
		for len(tried) < len(group) {
			cand, ok := e.pickCandidate(group, tried)
			if !ok {
				break
			}
			tried[cand.ProviderID+"/"+cand.ModelID] = true

			lp, ok := e.cfg.Registry.Get(cand.PluginID)
			if !ok || lp.Spec == nil {
				continue
			}
			endpoints := effectiveEndpoints(cand.Model)
			if len(endpoints) == 0 {
				lastErr = protocol.NewError(protocol.ClassAdapter, "no_endpoint", "model has no endpoint and no hooks")
				continue
			}
			for epIdx, ep := range endpoints {
				if !e.cfg.Breaker.Allow(cand.ProviderID, cand.ModelID, ep.NameOrDefault()) {
					continue
				}
				// Key exclusions are per endpoint: a key that failed on one
				// endpoint may still work on a different host/protocol.
				result, ge := e.tryTarget(ctx, req, lp, cand, ep, epIdx, map[string]bool{}, budget, rec, costs)
				if ge == nil {
					return result, nil
				}
				lastErr = ge
				e.cfg.Breaker.Record(cand.ProviderID, cand.ModelID, ep.NameOrDefault(), false)
				if !endpoint.Switchable(ge.Class) || !budget.CanAttempt() {
					// Fatal for this request.
					if ge.Class == protocol.ClassInvalidRequest || ge.Class == protocol.ClassAuth ||
						ge.Class == protocol.ClassContent || ge.Class == protocol.ClassCapability {
						return Result{}, ge
					}
					if !budget.CanAttempt() {
						return Result{}, ge
					}
				}
				// A target-scoped error means the whole target is unusable.
				if ge.Scope == protocol.ScopeTarget {
					break
				}
			}
		}
	}
	return Result{}, lastErr
}

func (e *Engine) pickCandidate(group []router.Candidate, tried map[string]bool) (router.Candidate, bool) {
	eligible := make([]router.Candidate, 0, len(group))
	for _, c := range group {
		if tried[c.ProviderID+"/"+c.ModelID] {
			continue
		}
		if _, ok := e.cfg.Registry.Get(c.PluginID); !ok {
			continue
		}
		eligible = append(eligible, c)
	}
	if len(eligible) == 0 {
		return router.Candidate{}, false
	}
	e.rndM.Lock()
	defer e.rndM.Unlock()
	total := 0
	for _, c := range eligible {
		w := c.Weight
		if w <= 0 {
			continue
		}
		total += w
	}
	if total == 0 {
		return eligible[e.rnd.Intn(len(eligible))], true
	}
	n := e.rnd.Intn(total)
	for _, c := range eligible {
		if c.Weight <= 0 {
			continue
		}
		n -= c.Weight
		if n < 0 {
			return c, true
		}
	}
	return eligible[len(eligible)-1], true
}

func effectiveEndpoints(model provider.ModelSpec) []provider.Endpoint {
	if len(model.Endpoints) > 0 {
		return model.Endpoints
	}
	// Hook-only models get a synthetic endpoint so the loop runs once.
	return []provider.Endpoint{{Format: "openai", Path: "", Name: "hooks"}}
}

// tryTarget executes one (target, endpoint) attempt, including the key loop.
func (e *Engine) tryTarget(ctx context.Context, req Request, lp *provider.LoadedProvider, cand router.Candidate, ep provider.Endpoint, epIdx int, excluded map[string]bool, budget *retry.Budget, rec *store.Request, costs *costState) (Result, *protocol.GatewayError) {
	spec := lp.Spec
	// An operator base_url override wins over the adapter's default.
	if cand.BaseURL != "" {
		overridden := *spec
		overridden.BaseURL = cand.BaseURL
		spec = &overridden
	}
	var lastGe *protocol.GatewayError
	totalEndpoints := len(effectiveEndpoints(cand.Model))
	for {
		if !budget.CanAttempt() {
			if lastGe != nil {
				return Result{}, lastGe
			}
			return Result{}, protocol.NewError(protocol.ClassTimeout, "deadline_exceeded", "request budget exhausted")
		}

		key, lease, err := e.cfg.Keys.Acquire(ctx, keypool.SelectReq{
			ProviderID: cand.ProviderID, ModelID: cand.ModelID, Kind: req.Req.Kind, Exclude: excluded,
		})
		if err != nil {
			if lastGe == nil {
				return Result{}, protocol.AsGateway(err, "key_pool_exhausted")
			}
			// A different endpoint may not share the key's fate.
			if epIdx < totalEndpoints-1 && endpoint.Switchable(lastGe.Class) {
				return Result{}, lastGe
			}
			if !lastGe.Retriable {
				return Result{}, lastGe
			}
			// All keys are cooling: wait out the backoff on the same endpoint.
			// Waiting does not consume an upstream attempt.
			delay := retry.Backoff(budget.Attempts()+1, 200*time.Millisecond, 5*time.Second, 0.25)
			if delay > budget.Remaining() {
				return Result{}, lastGe
			}
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return Result{}, lastGe
			}
			excluded = map[string]bool{}
			continue
		}
		if !budget.CanAttempt() {
			lease.Release()
			if lastGe != nil {
				return Result{}, lastGe
			}
			return Result{}, protocol.NewError(protocol.ClassTimeout, "deadline_exceeded", "request budget exhausted")
		}
		attempt := budget.Take()
		e.cfg.Keys.CountRPM(key.ID)

		km := auth.KeyMaterial{ID: key.ID, Secret: key.Secret, Config: key.Config}
		result, ge := e.tryOnce(ctx, req, lp, spec, cand, ep, km, attempt, rec, costs)
		if ge == nil && result.Async != nil {
			// The task outlives this request: the key lease transfers to the
			// job and is released at its terminal state.
			result.Async.Key = key
			result.Async.Lease = lease
			result.Async.ProviderID = cand.ProviderID
			result.Async.PluginID = cand.PluginID
			result.Async.ModelID = cand.ModelID
			result.Async.KeyID = key.ID
			result.Async.TraceID = req.TraceID
			result.Async.UserID = req.UserID
			result.Async.GatewayKeyID = req.GatewayKeyID
			result.Async.PublicModel = cand.Name
			result.Async.Kind = string(req.Req.Kind)
			e.cfg.Keys.MarkSuccess(key.ID)
			return result, nil
		}
		lease.Release()

		if ge == nil {
			e.cfg.Keys.MarkSuccess(key.ID)
			return result, nil
		}

		switch ge.Class {
		case protocol.ClassRate, protocol.ClassOverload:
			e.cfg.Keys.Cool(ctx, key.ID, ge.Class, retryAfterOf(ge), attempt)
		case protocol.ClassAuth:
			e.cfg.Keys.Disable(ctx, key.ID, "upstream auth failure")
			excluded[key.ID] = true
			continue
		case protocol.ClassNetwork, protocol.ClassTimeout:
			e.cfg.Keys.Cool(ctx, key.ID, ge.Class, 0, attempt)
		}

		if ge.Scope == protocol.ScopeKey {
			excluded[key.ID] = true
			lastGe = ge
			// Try another key in the same pool before giving up on the target.
			continue
		}
		return Result{}, ge
	}
}

// tryOnce assembles the request (hooks included), sends it, and handles the
// response.
func (e *Engine) tryOnce(ctx context.Context, req Request, lp *provider.LoadedProvider, spec *provider.Spec, cand router.Candidate, ep provider.Endpoint, km auth.KeyMaterial, attempt int, rec *store.Request, costs *costState) (Result, *protocol.GatewayError) {
	up, sess, reserve, ge := e.assemble(ctx, req, lp, spec, cand, ep, km, attempt)
	if ge != nil {
		if sess != nil {
			sess.Release()
		}
		return Result{}, ge
	}

	// Hold ctx.reserve before the upstream call: an adapter that declares a
	// reservation is charged quota up front, and every failure below releases
	// it. A held reservation survives the attempt in costs, so a retry on
	// another key or target does not lose it.
	before := costs.held
	// The model's currency and rate scope an amount the adapter left bare: an
	// adapter writing {micros: 1400000} for a CNY model means 1.4 CNY.
	modelCurrency, modelRate := e.modelCurrency(cand)
	if rge := e.holdReserve(ctx, req, costs, reserve, modelCurrency, modelRate); rge != nil {
		if sess != nil {
			sess.Release()
		}
		return Result{}, rge
	}
	// release undoes this attempt's hold only; earlier holds stay charged until
	// settlement, because they may belong to the attempt that succeeds.
	settled := false
	release := func() {
		if settled || costs.held <= before {
			return
		}
		_ = e.cfg.Billing.Refund(context.WithoutCancel(ctx), req.UserID, req.GatewayKeyID, costs.held-before)
		costs.held = before
	}

	// Upstream timeout is capped by the client's remaining budget. A streaming
	// response hands the cancel to the stream loop, which reads the body after
	// this function returns.
	upCtx, cancel := context.WithTimeout(ctx, minDur(e.cfg.UpstreamTO, time.Until(req.Deadline)))
	streamHandoff := false
	defer func() {
		if !streamHandoff {
			cancel()
		}
	}()
	// Registered after the cancel defer so it runs before it; a handoff owns the
	// hold from here, and a stream settles in finishStream instead.
	defer func() {
		if !streamHandoff {
			release()
		}
	}()

	httpReq, err := buildHTTPRequest(upCtx, up)
	if err != nil {
		if sess != nil {
			sess.Release()
		}
		return Result{}, protocol.NewError(protocol.ClassAdapter, "bad_upstream_request", err.Error())
	}
	if err := ssrf.CheckURL(up.URL, e.cfg.AllowPrivate); err != nil {
		if sess != nil {
			sess.Release()
		}
		return Result{}, protocol.NewError(protocol.ClassAdapter, "ssrf_blocked", err.Error())
	}

	resp, err := e.cfg.HTTP.Do(httpReq)
	if err != nil {
		if sess != nil {
			sess.Release()
		}
		d := retry.Classify(0, nil, nil, err, nil)
		d.Err.Scope = protocol.ScopeKey
		return Result{}, d.Err
	}

	rec.ProviderID = cand.ProviderID
	rec.ModelID = cand.ModelID
	rec.ProviderKeyID = km.ID
	rec.RetryCount = attempt - 1
	if body, err := req.Req.Body(); err == nil {
		if n, ok := asFloat(body["n"]); ok && n > 0 {
			costs.usage.Images = int64(n)
		} else if cand.Model.Kind == protocol.KindImage && costs.usage.Images == 0 {
			costs.usage.Images = 1 // the default when the client omits n
		}
		if s, ok := body["size"].(string); ok {
			costs.usage.ImageSize = s
		}
	}

	if req.Stream && resp.StatusCode/100 == 2 && isStreaming(ep, spec) {
		// The stream outlives this function; the loop owns the cancel func.
		// The hold stays charged: finishStream settles against costs.held.
		streamHandoff = true
		res := e.handleStream(upCtx, cancel, req, lp, spec, cand, ep, km, resp, sess, rec, costs)
		return res, nil
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if readErr != nil {
		if sess != nil {
			sess.Release()
		}
		return Result{}, protocol.NewError(protocol.ClassNetwork, "upstream_read", readErr.Error()).WithScope(protocol.ScopeKey)
	}
	if resp.StatusCode/100 != 2 {
		return Result{}, e.classifyStatus(ctx, sess, spec, resp, body)
	}
	res, hge := e.handleBuffered(ctx, sess, spec, cand, ep, resp, body, rec, costs, req.AsyncJobID)
	// A successful response owns the hold past this function: finalize settles
	// it, or adoptAsync hands it to the job row.
	if hge == nil {
		settled = true
	}
	return res, hge
}

// assemble runs request-side hooks and builds the outbound request. It also
// returns ctx.reserve as the adapter left it.
func (e *Engine) assemble(ctx context.Context, req Request, lp *provider.LoadedProvider, spec *provider.Spec, cand router.Candidate, ep provider.Endpoint, km auth.KeyMaterial, attempt int) (*endpoint.UpstreamRequest, *jsengine.Session, *jsengine.ReserveDoc, *protocol.GatewayError) {
	up, err := endpoint.BuildUpstream(req.Req, spec, cand.Model, ep)
	if err != nil {
		return nil, nil, nil, protocol.AsGateway(err, "build_upstream")
	}
	// Header rules apply to the client's headers first.
	up.Headers = mergeClientHeaders(up.Headers, req.Req.Headers, spec.HeaderRules)

	if !usesJS(lp) {
		if err := e.applyAuth(ctx, spec, km, up); err != nil {
			return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "auth_failed", err.Error()).WithScope(protocol.ScopeProvider)
		}
		return up, nil, nil, nil
	}

	sess, err := acquireSession(ctx, lp)
	if err != nil {
		return nil, nil, nil, protocol.AsGateway(err, "js_pool_busy")
	}
	doc := e.buildCtxDoc(req, spec, cand, km, ep, attempt)
	body, _ := req.Req.Body()
	doc.Body = body
	// Hooks see the endpoint-converted body.
	var converted any
	_ = json.Unmarshal(up.Body, &converted)
	doc.Request = jsengine.RequestDoc{
		URL: up.URL, BaseURL: spec.BaseURL, Method: up.Method,
		Headers: up.Headers, Query: up.Query, Body: converted,
	}
	if err := jsengine.InitSession(sess, doc); err != nil {
		sess.Release()
		return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_init", err.Error())
	}
	// Request side of the first upstream call.
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, "onRequestStart"); ge != nil {
		sess.Release()
		return nil, nil, nil, ge
	}
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, "beforeRequest"); ge != nil {
		sess.Release()
		return nil, nil, nil, ge
	}
	if rb, err := jsengine.ReadCtx(sess); err == nil && rb.Async != nil && rb.Async.Enabled {
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "beforeCreate"); ge != nil {
			sess.Release()
			return nil, nil, nil, ge
		}
	}
	rb, err := jsengine.ReadCtx(sess)
	if err != nil {
		sess.Release()
		return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
	}
	up = requestFromDoc(rb.Request)
	// Auth templates run on the final request, after hooks.
	if err := e.applyAuth(ctx, spec, km, up); err != nil {
		sess.Release()
		return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "auth_failed", err.Error()).WithScope(protocol.ScopeProvider)
	}
	return up, sess, rb.Reserve, nil
}

func (e *Engine) applyAuth(ctx context.Context, spec *provider.Spec, km auth.KeyMaterial, up *endpoint.UpstreamRequest) error {
	if e.cfg.Auth == nil {
		return nil
	}
	ar := &auth.Request{URL: up.URL, Headers: up.Headers, Query: up.Query}
	if err := e.cfg.Auth.Apply(ctx, spec, km, ar); err != nil {
		return err
	}
	up.URL = ar.URL
	up.Headers = ar.Headers
	up.Query = ar.Query
	return nil
}

func (e *Engine) buildCtxDoc(req Request, spec *provider.Spec, cand router.Candidate, km auth.KeyMaterial, ep provider.Endpoint, attempt int) *jsengine.CtxDoc {
	secret := ""
	if spec.ExposeSecret {
		secret = km.Secret
	}
	doc := &jsengine.CtxDoc{
		TraceID: req.TraceID, Attempt: attempt,
		Kind: string(req.Req.Kind), Stream: req.Stream, RequestID: req.TraceID,
		UserID: req.UserID,
		Key: jsengine.KeyDoc{
			ID: km.ID, Label: km.ID, Prefix: prefixOf(km.Secret),
			Config: km.Config, Secret: secret,
		},
		Provider: jsengine.ProviderDoc{ID: spec.ID, BaseURL: spec.BaseURL},
		Model: jsengine.ModelDoc{
			UpstreamID: cand.Model.UpstreamName(), PublicName: cand.Model.ID,
			Kind: string(cand.Model.Kind), BaseURL: spec.BaseURL,
		},
		RawBody:    string(req.Req.RawBody),
		RawHeaders: headerMap(req.Req.Headers),
		State:      map[string]any{},
		Pricing:    map[string]any{},
		Client: &jsengine.ClientDoc{
			Method: req.Req.Method, Path: req.Req.Path,
			Query: valueMap(req.Req.Query), Headers: headerMap(req.Req.Headers),
		},
	}
	// ctx.async is always present so hooks need no nil check.
	doc.Async = &jsengine.AsyncDoc{CallbackURL: e.callbackURL(req.AsyncJobID)}
	if cand.Model.AsyncJob != nil {
		doc.Async.Enabled = true
	}
	if costs := e.pricingForDoc(cand); costs != nil {
		doc.Pricing = costs
	}
	return doc
}

// callbackURL is the callback address handed to the adapter.
func (e *Engine) callbackURL(jobID string) string {
	return jobrunner.CallbackURL(e.cfg.CallbackBase, jobID)
}

func (e *Engine) pricingForDoc(cand router.Candidate) map[string]any {
	if e.cfg.Billing == nil {
		return nil
	}
	snap, err := e.cfg.Billing.Resolve(context.Background(), billing.ResolveInput{
		ProviderID: cand.ProviderID, ModelID: cand.ModelID, SpecPricing: cand.Model.Pricing, Display: "USD",
	})
	if err != nil || snap == nil || snap.Pricing == nil {
		return nil
	}
	p := snap.Pricing
	m := map[string]any{}
	// The model's declared currency is the unit of every number below and of
	// everything the adapter writes to ctx.reserve / beforeSettle. Exposing it
	// lets a hook echo amounts without repeating the currency.
	m["currency"] = snap.Currency
	if p.InputPerMTok != 0 {
		m["inputPerMTok"] = p.InputPerMTok
	}
	if p.OutputPerMTok != 0 {
		m["outputPerMTok"] = p.OutputPerMTok
	}
	if p.CachedInputPerMTok != 0 {
		m["cachedInputPerMTok"] = p.CachedInputPerMTok
	}
	if p.CacheWritePerMTok != 0 {
		m["cacheWritePerMTok"] = p.CacheWritePerMTok
	}
	if p.ReasoningPerMTok != 0 {
		m["reasoningPerMTok"] = p.ReasoningPerMTok
	}
	if p.PerSecond != 0 {
		m["perSecond"] = p.PerSecond
	}
	if p.PerChar != 0 {
		m["perChar"] = p.PerChar
	}
	if p.PerRequest != 0 {
		m["perRequest"] = p.PerRequest
	}
	if len(p.PerImage) > 0 {
		im := map[string]any{}
		for k, v := range p.PerImage {
			im[k] = v
		}
		m["perImage"] = im
	}
	if p.PerUnit != nil {
		m["perUnit"] = map[string]any{"name": p.PerUnit.Name, "price": p.PerUnit.Price, "usageField": p.PerUnit.UsageField}
	}
	m["refundOnFailure"] = p.RefundOnFailure
	return m
}

func requestFromDoc(d *jsengine.RequestDoc) *endpoint.UpstreamRequest {
	up := &endpoint.UpstreamRequest{
		URL: d.URL, Method: d.Method, Headers: d.Headers, Query: d.Query,
	}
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

func usesJS(lp *provider.LoadedProvider) bool { return lp.HasHooks }

func acquireSession(ctx context.Context, lp *provider.LoadedProvider) (*jsengine.Session, error) {
	p, ok := lp.Pool.(*jsengine.Pool)
	if !ok || p == nil {
		return nil, protocol.NewError(protocol.ClassGateway, "js_pool_unavailable", "JS pool not initialised")
	}
	return p.Acquire(ctx, 100*time.Millisecond)
}

// handleBuffered parses a non-streaming response and runs response hooks.
func (e *Engine) handleBuffered(ctx context.Context, sess *jsengine.Session, spec *provider.Spec, cand router.Candidate, ep provider.Endpoint, resp *http.Response, body []byte, rec *store.Request, costs *costState, asyncJobID string) (Result, *protocol.GatewayError) {
	// Binary endpoints return bytes, not JSON: proxied verbatim, with only
	// usage-from-headers and pricing applied.
	if isBinaryResponse(cand.Model, ep, resp.Header) {
		if sess != nil {
			sess.Release()
		}
		u, _ := endpoint.ParseUsageFromHeaders(resp.Header, endpoint.EffectiveUsagePath(cand.Model, ep))
		costs.usage.Add(u)
		costs.usage.PerRequest = 1
		e.settle(ctx, cand, costs)
		return Result{Status: resp.StatusCode, Header: clientResponseHeader(spec, resp), Body: body}, nil
	}

	// Business-error detection (HTTP 200 but code != ok).
	if be := endpoint.BusinessErrorOf(cand.Model, ep); be != nil {
		if msg, failed := detectBusinessError(body, be); failed {
			if sess != nil {
				sess.Release()
			}
			return Result{}, protocol.NewError(protocol.ClassUpstream, "business_error", msg).WithScope(protocol.ScopeUpstream)
		}
	}

	classified, usage, _ := endpoint.ParseResponse(ep.FormatOrDefault(), cand.Model, resp.StatusCode, resp.Header, body)
	costs.usage.Add(usage)

	// shaped marks an afterResponse body that replaces the upstream one. The
	// body is swapped in place so every successful path below funnels through
	// the single settle() call at the end, instead of each exit pricing itself.
	shaped := false
	if sess != nil {
		rs := &jsengine.ResponseDoc{Status: resp.StatusCode, Headers: headerMap(resp.Header), JSON: classified}
		if err := sess.SetCtxField("response", rs); err != nil {
			sess.Release()
			return Result{}, protocol.NewError(protocol.ClassAdapter, "ctx_response", err.Error())
		}
		// Upstream request cycle: afterCreate, then afterRequest. afterCreate
		// only runs when beforeRequest declared this request async.
		if rb, err := jsengine.ReadCtx(sess); err == nil && rb.Async != nil && rb.Async.Enabled {
			if _, ge := jsengine.CallHook(sess, spec.BaseURL, "afterCreate"); ge != nil {
				sess.Release()
				return Result{}, ge
			}
		}
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "afterRequest"); ge != nil {
			sess.Release()
			return Result{}, ge
		}
		if rb, err := jsengine.ReadCtx(sess); err == nil && rb.Async != nil && rb.Async.JobID != "" {
			snap, _ := jsengine.CaptureSnapshot(sess)
			sess.Release()
			return Result{
				Status: resp.StatusCode,
				Async: &jobrunner.AsyncHandoff{
					JobID: asyncJobID, UpstreamJobID: rb.Async.JobID, Snapshot: snap,
					Kind: string(cand.Model.Kind),
				},
			}, nil
		}
		// Not a task: client response side.
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "beforeResponse"); ge != nil {
			sess.Release()
			return Result{}, ge
		}
		clientBody, ge := jsengine.CallHook(sess, spec.BaseURL, "afterResponse")
		if ge != nil {
			sess.Release()
			return Result{}, ge
		}
		if rb, err := jsengine.ReadCtx(sess); err == nil && rb.Usage != nil {
			mergeUsage(&costs.usage, rb.Usage)
		}
		// Settlement hooks get the last word on price.
		modelCurrency, modelRate := e.modelCurrency(cand)
		if q, rate, err := e.runSettleHooks(ctx, sess, &costs.usage, modelCurrency, modelRate); err == nil && q != nil {
			costs.actual = q.Micros
			costs.settleOverride = true
			costs.quoteFXRate = rate
		}
		sess.Release()
		if clientBody != nil {
			if b, err := json.Marshal(clientBody); err == nil {
				body = b
				shaped = true
			}
		}
	}

	// Per-request pricing is charged once, after a successful attempt. Every
	// successful exit above falls through to here, so a new exit cannot forget
	// to price the request.
	costs.usage.PerRequest = 1
	e.settle(ctx, cand, costs)

	if shaped {
		return Result{Status: resp.StatusCode, Header: resultHeader(spec, resp), Body: body}, nil
	}

	outBody := body
	if ep.FormatOrDefault() == "anthropic" {
		if b, err := json.Marshal(classified); err == nil {
			outBody = b
		}
	}
	return Result{Status: resp.StatusCode, Header: clientResponseHeader(spec, resp), Body: outBody}, nil
}

func resultHeader(spec *provider.Spec, resp *http.Response) http.Header {
	header := clientResponseHeader(spec, resp)
	header.Set("Content-Type", "application/json")
	return header
}

// clientResponseHeader builds the header map sent to the client from the
// upstream response. The body may no longer be the upstream bytes (adapter
// shaping, anthropic conversion), so body-framing headers would describe the
// wrong length; the HTTP server recomputes them from what is actually written.
func clientResponseHeader(spec *provider.Spec, resp *http.Response) http.Header {
	header := http.Header{}
	for k, v := range filteredResponseHeaders(resp.Header, spec.HeaderRules) {
		if isBodyFramingHeader(k) {
			continue
		}
		header[k] = []string{v}
	}
	return header
}

func isBodyFramingHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Content-Length", "Transfer-Encoding":
		return true
	}
	return false
}

// classifyStatus builds a classified error and lets onError refine it.
func (e *Engine) classifyStatus(ctx context.Context, sess *jsengine.Session, spec *provider.Spec, resp *http.Response, body []byte) *protocol.GatewayError {
	var parsed any
	_ = json.Unmarshal(body, &parsed)
	var mapping *retry.HookMapping
	if sess != nil && sess.Has("onError") {
		doc := &jsengine.ResponseDoc{Status: resp.StatusCode, Headers: headerMap(resp.Header), JSON: parsed, Text: string(body)}
		_ = sess.SetCtxField("response", doc)
		ret, err := sess.Call("onError", map[string]any{
			"status": resp.StatusCode, "message": string(body),
		})
		if err == nil && ret != nil {
			mapping = parseHookMapping(ret)
		}
		rb, _ := jsengine.ReadCtx(sess)
		if rb != nil && rb.Error != nil {
			sess.Release()
			return jsengine.HookErrorToProtocol(rb.Error)
		}
		sess.Release()
	}
	d := retry.Classify(resp.StatusCode, resp.Header, parsed, nil, mapping)
	if d.Err.Class == protocol.ClassRate || d.Err.Class == protocol.ClassOverload ||
		d.Err.Class == protocol.ClassNetwork || d.Err.Class == protocol.ClassTimeout {
		d.Err.Scope = protocol.ScopeKey
	}
	if d.Err.Class == protocol.ClassModelNotFound {
		d.Err.Scope = protocol.ScopeTarget
	}
	return d.Err
}

func parseHookMapping(v any) *retry.HookMapping {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	hm := &retry.HookMapping{}
	if s, ok := m["class"].(string); ok {
		hm.Class = s
	}
	if s, ok := m["code"].(string); ok {
		hm.Code = s
	}
	if s, ok := m["scope"].(string); ok {
		hm.Scope = s
	}
	if b, ok := m["retriable"].(bool); ok {
		hm.Retriable = &b
	}
	return hm
}

// isBinaryResponse reports whether the upstream body should be proxied as
// bytes instead of parsed as JSON.
func isBinaryResponse(model provider.ModelSpec, ep provider.Endpoint, h http.Header) bool {
	if endpoint.EffectiveBool(model.BinaryResponse, ep.BinaryResponse) {
		return true
	}
	ct := strings.ToLower(h.Get("Content-Type"))
	if ct == "" {
		return false
	}
	// Speech endpoints commonly omit binaryResponse, so the Content-Type is
	// the fallback signal.
	for _, prefix := range []string{"audio/", "image/", "video/", "application/octet-stream",
		"application/pdf", "application/zip"} {
		if strings.HasPrefix(ct, prefix) {
			return true
		}
	}
	return false
}

// settle computes and applies the final cost.
func (e *Engine) settle(ctx context.Context, cand router.Candidate, costs *costState) {
	if e.cfg.Billing == nil {
		return
	}
	snap, err := e.cfg.Billing.Resolve(ctx, billing.ResolveInput{
		ProviderID: cand.ProviderID, ModelID: cand.ModelID, SpecPricing: cand.Model.Pricing,
	})
	if err != nil || snap == nil {
		return
	}
	costs.snapshot = snap
	if costs.settleOverride {
		return // the adapter priced this request explicitly
	}
	// The price table is in the model's currency; fold it into the USD ledger
	// unit by unit, so the charge matches the per-unit prices ctx.pricing
	// showed the adapter (converting the total afterwards would drift).
	micros, _ := billing.Compute(billing.PricingInUSD(snap), costs.usage)
	costs.actual = micros
	if snap.Currency != "" && snap.Currency != "USD" && snap.PricingFXRate > 0 {
		costs.quoteFXRate = snap.PricingFXRate
	}
}

// runSettleHooks runs the settlement hooks and returns the adapter quote in
// micro-USD, with the currency-per-USD rate it was written in (1 for USD).
//
// A quote without a currency is in the model's currency, the same unit
// ctx.pricing and ctx.reserve use.
func (e *Engine) runSettleHooks(ctx context.Context, sess *jsengine.Session, usage *protocol.Usage, modelCurrency string, fxRate float64) (*jsengine.SettleQuote, float64, error) {
	// afterUsage may return the usage object instead of writing ctx.usage.
	if ret, ge := jsengine.CallHook(sess, "", "afterUsage"); ge != nil {
		return nil, 0, ge
	} else if m, ok := ret.(map[string]any); ok {
		mergeUsage(usage, m)
	}
	var quote *jsengine.SettleQuote
	if ret, ge := jsengine.CallHook(sess, "", "beforeSettle"); ge != nil {
		return nil, 0, ge
	} else if m, ok := ret.(map[string]any); ok {
		quote = jsengine.QuoteOf(m)
	}
	rb, err := jsengine.ReadCtx(sess)
	if err != nil {
		return quote, 0, err
	}
	if rb.Usage != nil {
		mergeUsage(usage, rb.Usage)
	}
	// A hook may write ctx.quote instead of returning it.
	if quote == nil {
		quote = jsengine.QuoteOf(rb.Quote)
	}
	if quote == nil {
		return nil, 0, nil
	}
	rate, err := e.convertQuote(ctx, quote, modelCurrency, fxRate)
	if err != nil {
		// Fall back to the declared price when no rate exists.
		e.cfg.Log.Warn("adapter beforeSettle quote", "err", err, "currency", quote.Currency)
		return nil, 0, nil
	}
	return quote, rate, nil
}

// convertQuote converts a model-currency quote to micro-USD and reports the
// rate used. An empty currency inherits the model's.
func (e *Engine) convertQuote(ctx context.Context, q *jsengine.SettleQuote, modelCurrency string, fxRate float64) (float64, error) {
	currency := q.Currency
	if currency == "" {
		currency = modelCurrency
	}
	if currency == "" || currency == "USD" {
		return 1, nil
	}
	if e.cfg.Billing == nil {
		return 0, fmt.Errorf("cannot convert %s quote without billing", currency)
	}
	// The snapshot's rate describes the model's currency. A quote in another
	// currency must look up its own rate, or a USD model would pass 1 through
	// and treat CNY as USD.
	rate := 0.0
	if currency == modelCurrency {
		rate = fxRate
	}
	micros, rate, err := e.cfg.Billing.ToUSD(ctx, currency, q.Micros, rate)
	if err != nil {
		return 0, err
	}
	q.Micros = micros
	q.Currency = currency
	return rate, nil
}

func (e *Engine) finalize(ctx context.Context, req Request, rec *store.Request, costs *costState, ok bool) error {
	rec.InputTokens = costs.usage.Input
	rec.OutputTokens = costs.usage.Output
	rec.CachedTokens = costs.usage.Cached
	rec.CacheWriteTokens = costs.usage.CacheWrite
	rec.Images = costs.usage.Images
	rec.Duration = costs.usage.Duration
	rec.Chars = costs.usage.Chars
	if costs.usage.Units != nil {
		rec.Units, _ = json.Marshal(costs.usage.Units)
	}
	if costs.snapshot != nil {
		rec.CostMicros = costs.actual
		rec.PricingFXRate = &costs.snapshot.PricingFXRate
		if costs.quoteFXRate > 0 {
			// The quote's own currency rate, not the declared price's.
			rec.PricingFXRate = &costs.quoteFXRate
		} else if costs.reserveFXRate > 0 {
			rec.PricingFXRate = &costs.reserveFXRate
		}
		if costs.snapshot.FXRate > 0 {
			rec.FXRate = &costs.snapshot.FXRate
		}
		rec.Currency = costs.snapshot.Display
		rec.PriceSnapshot = snapJSON(costs.snapshot)
		rec.BillingState = "settled"
		if e.cfg.Billing != nil && req.UserID != "" {
			delta := costs.actual - costs.held
			_ = e.cfg.Billing.Settle(ctx, billing.SettleInput{
				Request: rec, UserID: req.UserID, KeyID: req.GatewayKeyID,
				Delta: delta, Actual: costs.actual,
			})
			costs.held = 0
		}
	} else if costs.held > 0 {
		// No price snapshot means settle() never ran; release the hold.
		e.releaseHold(ctx, req, costs)
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = e.cfg.Clock.Now().UTC().Truncate(time.Millisecond)
	}
	if e.cfg.Store == nil {
		return nil
	}
	if err := e.cfg.Store.UpsertRequest(ctx, rec); err != nil {
		return err
	}
	return nil
}

func (e *Engine) maybeStoreIdempotency(ctx context.Context, req Request, res *Result, ge *protocol.GatewayError) {
	if req.IdemKey == "" || req.Stream || e.cfg.Store == nil {
		return
	}
	status := 200
	var body []byte
	if ge != nil {
		status = ge.HTTPStatus
		body, _ = json.Marshal(protocol.ErrorBody{Error: protocol.ErrorDetail{
			Message: ge.Message, Type: protocol.ErrorTypeFor(ge.Class), Code: ge.Code,
		}})
	} else {
		status = res.Status
		body = res.Body
	}
	_ = e.cfg.Store.PutIdempotency(ctx, &store.IdempotencyRecord{
		Key: req.IdemKey, UserID: req.UserID, StatusCode: status,
		ResponseJSON: body, ExpiresAt: time.Now().Add(10 * time.Minute),
	})
}

// ---- helpers ----

func buildHTTPRequest(ctx context.Context, up *endpoint.UpstreamRequest) (*http.Request, error) {
	var reader io.Reader
	if up.Body != nil {
		reader = bytes.NewReader(up.Body)
	}
	req, err := http.NewRequestWithContext(ctx, up.Method, up.URL, reader)
	if err != nil {
		return nil, err
	}
	for k, v := range up.Headers {
		req.Header.Set(k, v)
	}
	if len(up.Query) > 0 {
		q := req.URL.Query()
		for k, v := range up.Query {
			q.Set(k, v)
		}
		req.URL.RawQuery = q.Encode()
	}
	if up.Body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func mergeClientHeaders(in map[string]string, client http.Header, rules *provider.HeaderRules) map[string]string {
	if in == nil {
		in = map[string]string{}
	}
	if rules == nil || rules.Request == nil {
		return in
	}
	filtered := provider.FilterHeaders(rules.Request, headerMap(client))
	for k, v := range filtered {
		if _, exists := in[k]; exists {
			continue
		}
		in[k] = v
	}
	return in
}

func filteredResponseHeaders(h http.Header, rules *provider.HeaderRules) map[string]string {
	m := headerMap(h)
	if rules == nil || rules.Response == nil {
		return m
	}
	return provider.FilterHeaders(rules.Response, m)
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

func detectBusinessError(body []byte, be *provider.BusinessError) (string, bool) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", false
	}
	code, ok := lookupPath(doc, be.CodePath)
	if !ok {
		return "", false
	}
	for _, okv := range be.OKValues {
		if fmt.Sprint(okv) == fmt.Sprint(code) {
			return "", false
		}
	}
	msg := ""
	if be.MessagePath != "" {
		if v, ok := lookupPath(doc, be.MessagePath); ok {
			msg = fmt.Sprint(v)
		}
	}
	if msg == "" {
		msg = "upstream business error: " + fmt.Sprint(code)
	}
	return msg, true
}

func lookupPath(doc map[string]any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}
	var cur any = doc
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

func mergeUsage(dst *protocol.Usage, m map[string]any) {
	get := func(k string) int64 {
		switch v := m[k].(type) {
		case float64:
			return int64(v)
		case json.Number:
			n, _ := v.Int64()
			return n
		}
		return 0
	}
	// Both the canonical names (input/output) and the OpenAI wire names
	// (prompt_tokens/completion_tokens) appear in passthrough frames.
	first := func(keys ...string) int64 {
		for _, k := range keys {
			if v := get(k); v != 0 {
				return v
			}
		}
		return 0
	}
	if v := first("input", "prompt_tokens"); v != 0 {
		dst.Input = v
	}
	if v := first("output", "completion_tokens"); v != 0 {
		dst.Output = v
	}
	// Passthrough frames report cache hits and reasoning tokens one level down.
	nested := func(obj, key string) int64 {
		m2, ok := m[obj].(map[string]any)
		if !ok {
			return 0
		}
		switch v := m2[key].(type) {
		case float64:
			return int64(v)
		case json.Number:
			n, _ := v.Int64()
			return n
		}
		return 0
	}
	firstNonZero := func(vals ...int64) int64 {
		for _, v := range vals {
			if v != 0 {
				return v
			}
		}
		return 0
	}
	if v := firstNonZero(get("cached"), nested("prompt_tokens_details", "cached_tokens")); v != 0 {
		dst.Cached = v
	}
	if v := get("cacheWrite"); v != 0 {
		dst.CacheWrite = v
	}
	if v := firstNonZero(get("reasoning"), nested("completion_tokens_details", "reasoning_tokens")); v != 0 {
		dst.Reasoning = v
	}
	if v := get("images"); v != 0 {
		dst.Images = v
	}
	if v := get("chars"); v != 0 {
		dst.Chars = v
	}
	if v, ok := m["duration"].(float64); ok {
		dst.Duration = v
	}
}

func retryAfterOf(ge *protocol.GatewayError) time.Duration { return 0 }

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minDur(a, b time.Duration) time.Duration {
	if b <= 0 || a < b {
		return a
	}
	return b
}

func isStreaming(ep provider.Endpoint, spec *provider.Spec) bool { return true }

func prefixOf(secret string) string {
	if len(secret) <= 6 {
		return "***"
	}
	return secret[:6] + "…"
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func snapJSON(s *billing.Snapshot) json.RawMessage {
	if s == nil {
		return nil
	}
	b, _ := json.Marshal(map[string]any{
		"pricing": s.Pricing, "currency": s.Currency,
		"pricing_fx_rate": s.PricingFXRate, "fx_rate": s.FXRate,
	})
	return b
}

var (
	_ = errors.New
	_ = sync.Once{}
)

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}
