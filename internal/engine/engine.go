// Package engine orchestrates a single synchronous client request: routing, key
// selection, hook execution, upstream IO, retries, and settlement. Task-shaped
// requests (image/video, anything with a job row) are owned by jobrunner; this
// package never adopts a task.
package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/auth"
	"github.com/FishNoNoNo/Easy-Gateway/internal/billing"
	"github.com/FishNoNoNo/Easy-Gateway/internal/endpoint"
	"github.com/FishNoNoNo/Easy-Gateway/internal/jsengine"
	"github.com/FishNoNoNo/Easy-Gateway/internal/keypool"
	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
	"github.com/FishNoNoNo/Easy-Gateway/internal/retry"
	"github.com/FishNoNoNo/Easy-Gateway/internal/router"
	"github.com/FishNoNoNo/Easy-Gateway/internal/ssrf"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

// Clock allows tests to fake time.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// Config holds engine dependencies.
type Config struct {
	Registry    *provider.Registry
	Router      *router.Router
	Keys        *keypool.Selector
	Breaker     *retry.Breaker
	Billing     *billing.Service
	Store       *store.Store
	Auth        *auth.Applier
	HTTP        *http.Client
	Log         *slog.Logger
	Clock       Clock
	InstanceID  string
	MaxAttempts int
	UpstreamTO  time.Duration
	// StreamIdle bounds the gap between two upstream stream frames. It is not a
	// total budget: a generation that keeps producing tokens may run for as long
	// as the client's own deadline allows.
	StreamIdle   time.Duration
	ClientTO     time.Duration
	Heartbeat    time.Duration
	AllowPrivate bool
}

// Engine is the request orchestrator.
type Engine struct {
	cfg Config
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
	if cfg.StreamIdle <= 0 {
		cfg.StreamIdle = 120 * time.Second
	}
	if cfg.ClientTO <= 0 {
		cfg.ClientTO = 300 * time.Second
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 15 * time.Second
	}
	return &Engine{cfg: cfg}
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
}

// Result is either a complete body or a stream channel.
type Result struct {
	Status int
	Header http.Header
	Body   []byte
	Stream <-chan protocol.StreamEvent
	// NativeClientFormat is set when the answer is already in the client's own
	// wire format: the chosen endpoint speaks the same protocol the client does,
	// so the body (or stream) came through untouched and the ingress layer must
	// not convert it again. An empty value means the answer is canonical.
	NativeClientFormat string
	// Synthetic marks a stream the engine produced from a buffered answer (the
	// upstream ignored `stream`). It is already complete, so Do persists the
	// record rather than handing ownership to a stream loop.
	Synthetic bool
}

// Do runs the full request lifecycle. Retries all happen before the first
// byte is returned to the client.
func (e *Engine) Do(ctx context.Context, req Request) (Result, error) {
	start := e.cfg.Clock.Now()
	req.StartedAt = start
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
	// stream ends. Writing rec here would race it and persist a second row. A
	// synthetic stream (a buffered answer wrapped for a stream client) is
	// already complete, so it falls through to the normal persistence below.
	if ge == nil && req.Stream && result.Stream != nil && !result.Synthetic {
		return result, nil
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
		rec.ErrorBody = protocol.RecordBody(ge.RawBody)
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
func (e *Engine) modelCurrency(ctx context.Context, cand router.Candidate) (string, float64) {
	if e.cfg.Billing == nil {
		return "USD", 1
	}
	snap, err := e.cfg.Billing.Resolve(ctx, billing.ResolveInput{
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
	maxAttempts := e.cfg.MaxAttempts
	if req.DisableRetry {
		maxAttempts = 1
	}
	budget := retry.NewBudget(maxAttempts, req.Deadline)
	walk := router.NewWalker(res, nil) // nil = the walker's shared, mutex-guarded source
	lastErr := protocol.NewError(protocol.ClassUpstream, "no_available_target", "no available target")
	// skipped counts endpoints a breaker refused. When the walk ends with the
	// sentinel above and this is non-zero, the honest answer is "everything is
	// tripped", not "no target" — the operator can reset it.
	skipped := 0

	for {
		// A candidate whose adapter is gone cannot serve anything; the walker
		// burns it so the loop still terminates.
		cand, ok := walk.Next(func(c router.Candidate) bool {
			lp, ok := e.cfg.Registry.Get(c.PluginID)
			return ok && lp.Spec != nil
		})
		if !ok {
			break
		}
		lp, _ := e.cfg.Registry.Get(cand.PluginID)
		// Same-protocol endpoints come first: a matching format needs no
		// conversion, which is both faster and lossless.
		endpoints := endpoint.EndpointsForClient(cand.Model, req.Req.ClientFormat)
		if len(endpoints) == 0 {
			lastErr = protocol.NewError(protocol.ClassAdapter, "no_endpoint", "model has no endpoint and no hooks")
			continue
		}
		for epIdx, ep := range endpoints {
			if !e.cfg.Breaker.Allow(cand.ProviderID, cand.ModelID, ep.NameOrDefault()) {
				skipped++
				continue
			}
			// Key exclusions are per endpoint: a key that failed on one
			// endpoint may still work on a different host/protocol.
			result, ge := e.tryTarget(ctx, req, lp, cand, ep, epIdx, map[string]bool{}, budget, rec, costs)
			if ge == nil {
				// A success is what closes a half-open circuit. Recording only
				// failures left every tripped endpoint either open or stuck
				// probing, so a recovered upstream stayed unusable.
				e.cfg.Breaker.Record(cand.ProviderID, cand.ModelID, ep.NameOrDefault(), true)
				return result, nil
			}
			lastErr = ge
			// Only failures that say the endpoint itself is unhealthy count.
			// A 400/401 says the request or the credential is wrong, and it
			// would trip the circuit for every other client.
			if retry.Trips(ge) {
				e.cfg.Breaker.Record(cand.ProviderID, cand.ModelID, ep.NameOrDefault(), false)
			}
			// A class that is not switchable is final: another endpoint of the
			// same model shares the failure (a rejected request stays rejected).
			if !endpoint.Switchable(ge.Class) || !budget.CanAttempt() {
				return Result{}, ge
			}
			// A target-scoped error means the whole target is unusable. Only the
			// endpoint list is cut short here: another candidate in the same
			// priority group is still worth trying.
			if ge.Scope == protocol.ScopeTarget {
				break
			}
		}
	}
	if skipped > 0 && lastErr.Code == "no_available_target" {
		return Result{}, protocol.NewError(protocol.ClassOverload, "all_endpoints_open",
			"every endpoint of this model is circuit-broken; reset it once the upstream recovers").
			WithStatus(503)
	}
	return Result{}, lastErr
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
	totalEndpoints := len(endpoint.EndpointsForClient(cand.Model, req.Req.ClientFormat))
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
			// Waiting does not consume an upstream attempt. An upstream that said
			// Retry-After is honoured rather than guessed at, because retrying
			// earlier is a second 429.
			delay := retry.Backoff(budget.Attempts()+1, 200*time.Millisecond, 5*time.Second, 0.25)
			if ra := lastGe.RetryAfter; ra > delay {
				delay = ra
			}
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
	modelCurrency, modelRate := e.modelCurrency(ctx, cand)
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

	// The outbound request lives under the client's budget, not the upstream
	// timeout: a streaming answer that keeps producing tokens must not be cut at
	// UpstreamTO. The upstream timeout is applied as a timer instead, and it is
	// disarmed once response headers arrive for a stream.
	upCtx, cancel := context.WithDeadline(ctx, req.Deadline)
	headerTimer := time.AfterFunc(minDur(e.cfg.UpstreamTO, time.Until(req.Deadline)), cancel)
	streamHandoff := false
	defer func() {
		if !streamHandoff {
			headerTimer.Stop()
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
		d := retry.Classify(0, nil, nil, nil, err, nil)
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

	if req.Stream && resp.StatusCode/100 == 2 {
		// A body that is not SSE is read whole below and then wrapped into
		// chunks, so a client that asked for stream still gets a well-formed
		// stream from an upstream that ignored `stream` (or a hook that answered
		// directly).
		if isStreamingResponse(resp) {
			// Headers are in: the upstream timeout no longer applies. Only the idle
			// timer in the stream loop and the client's own budget bound the stream.
			headerTimer.Stop()
			// The stream outlives this function; the loop owns the cancel func.
			// The hold stays charged: finishStream settles against costs.held.
			streamHandoff = true
			res := e.handleStream(upCtx, cancel, req, lp, spec, cand, ep, km, resp, sess, rec, costs)
			return res, nil
		}
	}
	defer resp.Body.Close()

	// A declared Content-Length over the cap is refused before reading anything;
	// a body that hits the cap without one is refused after the read. Either way
	// a truncated JSON document never reaches the client as a success.
	if resp.ContentLength > maxUpstreamBody {
		if sess != nil {
			sess.Release()
		}
		return Result{}, protocol.NewError(protocol.ClassUpstream, "upstream_body_too_large",
			fmt.Sprintf("upstream body exceeds %d bytes", maxUpstreamBody)).WithScope(protocol.ScopeUpstream)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamBody+1))
	if readErr != nil {
		if sess != nil {
			sess.Release()
		}
		return Result{}, protocol.NewError(protocol.ClassNetwork, "upstream_read", readErr.Error()).WithScope(protocol.ScopeKey)
	}
	if len(body) > maxUpstreamBody {
		if sess != nil {
			sess.Release()
		}
		return Result{}, protocol.NewError(protocol.ClassUpstream, "upstream_body_too_large",
			fmt.Sprintf("upstream body exceeds %d bytes", maxUpstreamBody)).WithScope(protocol.ScopeUpstream)
	}
	if resp.StatusCode/100 != 2 {
		return Result{}, e.classifyStatus(ctx, sess, spec, resp, body)
	}
	if req.Stream {
		// The upstream answered with a single JSON document. Emit it as one
		// chunk plus a terminal frame so the client's SSE decoder completes.
		res, hge := e.handleBuffered(ctx, req, sess, spec, cand, ep, resp, body, rec, costs)
		if hge == nil {
			settled = true
			res = asStreamResult(res)
		}
		return res, hge
	}
	res, hge := e.handleBuffered(ctx, req, sess, spec, cand, ep, resp, body, rec, costs)
	// A successful response owns the hold past this function: finalize settles
	// it.
	if hge == nil {
		settled = true
	}
	return res, hge
}

// asStreamResult turns a buffered answer into a short stream. A chat.completion
// object is re-rendered as one chat.completion.chunk with finish_reason, so a
// client decoding chunks sees a well-formed stream; anything else (an upstream's
// own chunk, a non-chat body) is emitted verbatim.
func asStreamResult(res Result) Result {
	body := res.Body
	if chunk := completionToChunk(body); chunk != nil {
		body = chunk
	}
	ch := make(chan protocol.StreamEvent, 2)
	ch <- protocol.StreamEvent{Data: body}
	ch <- protocol.StreamEvent{Data: []byte("[DONE]")}
	close(ch)
	res.Stream = ch
	res.Body = nil
	// The record is written by Do, not by a stream loop: this stream was
	// produced synchronously and is already complete.
	res.Synthetic = true
	return res
}

// completionToChunk rewrites a chat.completion into a single chat.completion.chunk
// carrying every choice's message as its delta. It returns nil when the body is
// not a completion object.
//
// A completion may carry several choices (the client sent n > 1); each one must
// keep its index and finish_reason, or the later candidates are silently lost.
func completionToChunk(body []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil
	}
	if obj, _ := doc["object"].(string); obj != "chat.completion" {
		return nil
	}
	choices, _ := doc["choices"].([]any)
	out := make([]any, 0, len(choices))
	for i, c := range choices {
		choice, _ := c.(map[string]any)
		var delta map[string]any
		if msg, ok := choice["message"].(map[string]any); ok {
			delta = msg
		}
		if delta == nil {
			delta = map[string]any{}
		}
		var index any = i
		if idx, ok := choice["index"]; ok && idx != nil {
			index = idx
		}
		var finish any = "stop"
		if fr, ok := choice["finish_reason"]; ok && fr != nil {
			finish = fr
		}
		out = append(out, map[string]any{"index": index, "delta": delta, "finish_reason": finish})
	}
	if len(out) == 0 {
		// A completion with no choices still has to yield one decodable chunk.
		out = append(out, map[string]any{
			"index": 0, "delta": map[string]any{}, "finish_reason": "stop",
		})
	}
	doc["object"] = "chat.completion.chunk"
	doc["choices"] = out
	b, err := json.Marshal(doc)
	if err != nil {
		return nil
	}
	return b
}

// assemble runs the client-side and request-side hooks and builds the outbound
// request:
//
//	onClientRequest → (shaped canonical body) → beforeRequestUpstream → auth
func (e *Engine) assemble(ctx context.Context, req Request, lp *provider.LoadedProvider, spec *provider.Spec, cand router.Candidate, ep provider.Endpoint, km auth.KeyMaterial, attempt int) (*endpoint.UpstreamRequest, *jsengine.Session, *jsengine.ReserveDoc, *protocol.GatewayError) {
	base, err := endpoint.BuildUpstream(req.Req, spec, cand.Model, ep)
	if err != nil {
		return nil, nil, nil, protocol.AsGateway(err, "build_upstream")
	}
	base.Headers = mergeClientHeaders(base.Headers, req.Req.Headers, spec.HeaderRules)
	// The outbound body before any hook runs. A hook's ctx.request read-back
	// echoes this body too, so comparing against it tells a hook that rewrote
	// the body from one that only read it.
	baseBody := append([]byte(nil), base.Body...)

	if !usesJS(lp) {
		if err := e.applyAuth(ctx, spec, km, base); err != nil {
			return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "auth_failed", err.Error()).WithScope(protocol.ScopeProvider)
		}
		return base, nil, nil, nil
	}

	sess, err := acquireSession(ctx, lp)
	if err != nil {
		return nil, nil, nil, protocol.AsGateway(err, "js_pool_busy")
	}
	doc := e.buildCtxDoc(ctx, req, spec, cand, km, ep, attempt)
	doc.Stage = jsengine.StageSync
	body, _ := req.Req.Body()
	doc.Body = body
	doc.Request = requestDocOf(base, ep.FormatOrDefault())
	// The canonical body before the hook ran, to tell a hook that edited it
	// from one that merely read it. ctx.body always echoes back through the
	// ctx, so its presence alone says nothing.
	origBody, _ := json.Marshal(body)
	if err := jsengine.InitSession(sess, doc); err != nil {
		sess.Release()
		return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_init", err.Error())
	}

	// Client side: shape the canonical request and, if this route is a task,
	// declare it. A sync endpoint cannot become a task; that is an adapter
	// mistake worth surfacing.
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookClientRequest); ge != nil {
		sess.Release()
		return nil, nil, nil, ge
	}
	rb, err := jsengine.ReadCtx(sess)
	if err != nil {
		sess.Release()
		return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
	}
	// An adapter that declares a task here is on the wrong route: this engine
	// answers synchronously and has no job runner.
	if rb.Async != nil && rb.Async.Enabled {
		sess.Release()
		return nil, nil, nil, protocol.NewError(protocol.ClassCapability, "async_on_sync_endpoint",
			"onClientRequest declared a task on a synchronous endpoint; use the task route").
			WithScope(protocol.ScopeProvider)
	}
	// Two independent slots come back from the hook:
	//
	//	ctx.body          the canonical body; ctx.request.body echoes the body
	//	                  BuildUpstream derived from it before the hook ran
	//	ctx.request       url / method / headers / query, plus that echo
	//
	// A ctx.body rewrite wins: re-derive the endpoint body from it. An untouched
	// echo must be ignored, or adopting ctx.request would silently undo the
	// rewrite and, on a same-format call, drop the client's original bytes.
	bodyEdited := rb.Body != nil && bodyChanged(origBody, rb.Body)
	if bodyEdited {
		if shaped, err := rebuildBody(req.Req, rb.Body, spec, cand.Model, ep); err == nil {
			doc.Request.Body = shaped
		}
	}
	if rb.Request != nil {
		requestEdited := bodyChanged(baseBody, rb.Request.Body)
		doc.Request.URL = rb.Request.URL
		doc.Request.BaseURL = rb.Request.BaseURL
		doc.Request.Method = rb.Request.Method
		doc.Request.Headers = rb.Request.Headers
		doc.Request.Query = rb.Request.Query
		doc.Request.Format = rb.Request.Format
		if requestEdited && !bodyEdited {
			// The hook rewrote the outbound body directly; it is authoritative.
			doc.Request.Body = rb.Request.Body
		}
	}
	if err := sess.SetCtxField("request", doc.Request); err != nil {
		sess.Release()
		return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_request", err.Error())
	}

	// Request side: the hook sees the final outbound request skeleton.
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookBeforeUpstream); ge != nil {
		sess.Release()
		return nil, nil, nil, ge
	}
	rb, err = jsengine.ReadCtx(sess)
	if err != nil {
		sess.Release()
		return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
	}
	up := requestFromDoc(rb.Request)
	// Auth templates run on the final request, after hooks.
	if err := e.applyAuth(ctx, spec, km, up); err != nil {
		sess.Release()
		return nil, nil, nil, protocol.NewError(protocol.ClassAdapter, "auth_failed", err.Error()).WithScope(protocol.ScopeProvider)
	}
	return up, sess, rb.Reserve, nil
}

// bodyChanged reports whether a hook's ctx.body differs from the canonical body
// it was given. It compares canonical JSON so key order and formatting do not
// count as an edit.
func bodyChanged(orig []byte, now any) bool {
	if now == nil {
		return false
	}
	cur, err := json.Marshal(now)
	if err != nil {
		// An unmarshalable body cannot be compared; treat it as an edit so a
		// genuinely broken hook surfaces rather than silently passing through.
		return true
	}
	return !bytes.Equal(canonicalJSON(orig), canonicalJSON(cur))
}

// canonicalJSON re-encodes JSON with sorted maps and normalised numbers so two
// encodings of the same document compare equal.
func canonicalJSON(raw []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	b, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return b
}

// rebuildBody converts a shaped canonical body through the endpoint rules and
// returns the upstream body value.
func rebuildBody(orig *protocol.CanonicalRequest, shaped any, spec *provider.Spec, model provider.ModelSpec, ep provider.Endpoint) (any, error) {
	raw, err := json.Marshal(shaped)
	if err != nil {
		return nil, err
	}
	r2 := &protocol.CanonicalRequest{
		Model: orig.Model, Kind: orig.Kind, Stream: orig.Stream,
		ClientFormat: orig.ClientFormat,
		Method:       orig.Method, Path: orig.Path,
		Headers: orig.Headers, Query: orig.Query,
	}
	// A same-format endpoint sends the client's bytes verbatim, so a hook that
	// rewrites ctx.body has no upstream body to derive from: its shaped form
	// must not be forwarded in the client's wire shape. Drop ClientBody here so
	// BuildUpstream converts the shaped canonical form as usual.
	r2.SetRawBody(raw)
	built, err := endpoint.BuildUpstream(r2, spec, model, ep)
	if err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(built.Body, &v); err != nil {
		return nil, err
	}
	return v, nil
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

func (e *Engine) buildCtxDoc(ctx context.Context, req Request, spec *provider.Spec, cand router.Candidate, km auth.KeyMaterial, ep provider.Endpoint, attempt int) *jsengine.CtxDoc {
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
			Format: req.Req.ClientFormat,
		},
	}
	// ctx.async is always present so hooks need no nil check.
	doc.Async = &jsengine.AsyncDoc{}
	if costs := e.pricingForDoc(ctx, cand); costs != nil {
		doc.Pricing = costs
	}
	return doc
}

func requestDocOf(up *endpoint.UpstreamRequest, format string) jsengine.RequestDoc {
	var body any
	if len(up.Body) > 0 {
		_ = json.Unmarshal(up.Body, &body)
	}
	return jsengine.RequestDoc{
		URL: up.URL, Method: up.Method, Headers: up.Headers, Query: up.Query, Body: body,
		Format: format,
	}
}

func (e *Engine) pricingForDoc(ctx context.Context, cand router.Candidate) map[string]any {
	if e.cfg.Billing == nil {
		return nil
	}
	snap, err := e.cfg.Billing.Resolve(ctx, billing.ResolveInput{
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

// handleBuffered parses a non-streaming response and runs the response-side
// hooks:
//
//	afterRequestUpstream → beforeResponseClient → beforeSettle
func (e *Engine) handleBuffered(ctx context.Context, req Request, sess *jsengine.Session, spec *provider.Spec, cand router.Candidate, ep provider.Endpoint, resp *http.Response, body []byte, rec *store.Request, costs *costState) (Result, *protocol.GatewayError) {
	// Binary endpoints return bytes, not JSON: proxied verbatim, with only
	// usage-from-headers and pricing applied. They are an explicit compatibility
	// path (`binaryResponse: true`), not the canonical audio envelope.
	if isBinaryResponse(cand.Model, ep, resp.Header) {
		if sess != nil {
			sess.Release()
		}
		u, _ := endpoint.ParseUsageFromHeaders(resp.Header, endpoint.EffectiveUsagePath(cand.Model, ep))
		costs.usage.Add(u)
		e.applySpeechCharsFallback(req, cand, costs)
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
			return Result{}, protocol.NewError(protocol.ClassUpstream, "business_error", msg).
				WithScope(protocol.ScopeUpstream).WithRawBody(body)
		}
	}

	classified, usage, _ := endpoint.ParseResponse(ep.FormatOrDefault(), cand.Model, resp.StatusCode, resp.Header, body)
	// Declared usage paths override what the format parser read: a non-chat
	// upstream (DashScope's usage.characters / usage.seconds, for example) sits
	// outside the chat usage shape, so its counters are declared in the adapter.
	if up := endpoint.EffectiveUsagePath(cand.Model, ep); up != nil {
		endpoint.MergeDeclaredUsage(&usage, endpoint.ParseUsagePath(body, up))
	}
	costs.usage.Add(usage)
	e.applySpeechCharsFallback(req, cand, costs)

	// result is the audio envelope's free slot. It is beforeResponseClient's
	// return value; when the adapter has no such hook, the upstream's own JSON
	// is passed through there (unmodified). Audio kinds never return the bare
	// upstream body.
	var result any
	hasResult := false
	// shaped marks a beforeResponseClient body that replaces the upstream one.
	// The body is swapped in place so every successful path below funnels
	// through the single settle() call at the end.
	shaped := false
	if sess != nil {
		rs := &jsengine.ResponseDoc{Status: resp.StatusCode, Headers: headerMap(resp.Header), JSON: classified}
		if err := sess.SetCtxField("response", rs); err != nil {
			sess.Release()
			return Result{}, protocol.NewError(protocol.ClassAdapter, "ctx_response", err.Error())
		}
		// Upstream response side.
		ret, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookAfterUpstream)
		if ge != nil {
			sess.Release()
			return Result{}, ge
		}
		if u := jsengine.UsageOf(ret); u != nil {
			mergeUsage(&costs.usage, u)
		}
		if rb, err := jsengine.ReadCtx(sess); err == nil && rb.Usage != nil {
			mergeUsage(&costs.usage, rb.Usage)
		}

		// Client response side: the hook produces the body the client sees.
		clientBody, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookBeforeResponse)
		if ge != nil {
			sess.Release()
			return Result{}, ge
		}

		// Settlement hooks get the last word on price.
		modelCurrency, modelRate := e.modelCurrency(ctx, cand)
		if q, rate, err := e.runSettleHook(ctx, sess, &costs.usage, modelCurrency, modelRate); err == nil && q != nil {
			costs.actual = q.Micros
			costs.settleOverride = true
			costs.quoteFXRate = rate
		}
		sess.Release()
		if clientBody != nil {
			if cand.Model.Kind.IsAudio() {
				result, hasResult = clientBody, true
			} else if b, err := json.Marshal(clientBody); err == nil {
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

	if cand.Model.Kind.IsAudio() {
		if !hasResult {
			result = classified
		}
		out, err := audioEnvelope(cand.Model.Kind, cand.Name, result, costs.usage, e.cfg.Clock.Now())
		if err != nil {
			return Result{}, protocol.NewError(protocol.ClassAdapter, "audio_envelope", err.Error())
		}
		b, err := json.Marshal(out)
		if err != nil {
			return Result{}, protocol.NewError(protocol.ClassAdapter, "audio_envelope", err.Error())
		}
		return Result{Status: resp.StatusCode, Header: resultHeader(spec, resp), Body: b}, nil
	}
	if shaped {
		return Result{Status: resp.StatusCode, Header: resultHeader(spec, resp), Body: body}, nil
	}

	outBody := body
	// A converted upstream format is reshaped back to the canonical answer.
	// openai passthrough already is canonical, hence the explicit check.
	//
	// A same-format request is the mirror case: the client speaks the format
	// the upstream answers in, so its native answer is already what the client
	// expects and must not be reshaped into the canonical form.
	if f := ep.FormatOrDefault(); (f == "anthropic" || f == "responses" || f == "gemini") && f != req.Req.ClientFormat {
		if b, err := json.Marshal(classified); err == nil {
			outBody = b
		}
	}
	res := Result{Status: resp.StatusCode, Header: clientResponseHeader(spec, resp), Body: outBody}
	if f := ep.FormatOrDefault(); f != "openai" && f == req.Req.ClientFormat {
		// The upstream spoke the client's protocol, so this body is native.
		res.NativeClientFormat = f
	}
	return res, nil
}

// audioEnvelope wraps an audio answer in the canonical shape. The envelope
// fields are fixed and produced by Go; result is the adapter's free-form
// payload (audio URL/bytes, transcript text, segments, artifacts, ...) and is
// never inspected here.
func audioEnvelope(kind protocol.Kind, model string, result any, usage protocol.Usage, now time.Time) (map[string]any, error) {
	out := map[string]any{
		"id":         "audio_" + randomID(),
		"object":     string(kind),
		"model":      model,
		"created_at": now.Unix(),
		"result":     result,
	}
	if !usage.IsZero() {
		out["usage"] = usageDoc(usage)
	}
	return out, nil
}

// randomID returns 16 random hex characters for ids Go has to mint.
func randomID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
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
// It owns the session it is handed: every exit releases it, whether or not
// the adapter implements onError.
func (e *Engine) classifyStatus(ctx context.Context, sess *jsengine.Session, spec *provider.Spec, resp *http.Response, body []byte) *protocol.GatewayError {
	if sess != nil {
		defer sess.Release()
	}
	var parsed any
	_ = json.Unmarshal(body, &parsed)
	var mapping *retry.HookMapping
	if sess != nil && sess.Has(jsengine.HookOnError) {
		doc := &jsengine.ResponseDoc{Status: resp.StatusCode, Headers: headerMap(resp.Header), JSON: parsed, Text: string(body)}
		_ = sess.SetCtxField("response", doc)
		_ = sess.SetCtxField("error", &jsengine.ErrorDoc{
			Status: resp.StatusCode, Code: "upstream_error", Message: string(body),
		})
		ret, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookOnError)
		if ge == nil {
			mapping = parseHookMapping(ret)
		}
		rb, _ := jsengine.ReadCtx(sess)
		if rb != nil && rb.Error != nil && rb.Error.Code != "" && rb.Error.Code != "upstream_error" {
			return jsengine.HookErrorToProtocol(rb.Error).WithRawBody(body)
		}
	}
	d := retry.Classify(resp.StatusCode, resp.Header, parsed, body, nil, mapping)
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

// runSettleHook runs beforeSettle and returns the adapter quote in micro-USD,
// with the currency-per-USD rate it was written in (1 for USD).
//
// A quote without a currency is in the model's currency, the same unit
// ctx.pricing and ctx.reserve use.
func (e *Engine) runSettleHook(ctx context.Context, sess *jsengine.Session, usage *protocol.Usage, modelCurrency string, fxRate float64) (*jsengine.SettleQuote, float64, error) {
	if sess == nil {
		return nil, 0, nil
	}
	// beforeSettle prices from ctx.usage, so the accumulated usage must be on
	// the ctx before the hook runs. A hook that writes ctx.usage itself still
	// wins: ReadCtx below merges whatever it left there.
	if usage != nil {
		_ = sess.SetCtxField("usage", usageDoc(*usage))
	}
	ret, ge := jsengine.CallHook(sess, "", jsengine.HookBeforeSettle)
	if ge != nil {
		return nil, 0, ge
	}
	var quote *jsengine.SettleQuote
	if m, ok := ret.(map[string]any); ok {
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
	rec.ReasoningTokens = costs.usage.Reasoning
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
	return provider.MergeClientHeaders(in, client, rules)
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

// usageDoc renders usage in the shape ctx.usage carries for adapters.
func usageDoc(u protocol.Usage) map[string]any {
	doc := map[string]any{}
	put := func(k string, v int64) {
		if v != 0 {
			doc[k] = v
		}
	}
	put("input", u.Input)
	put("output", u.Output)
	put("cached", u.Cached)
	put("cacheWrite", u.CacheWrite)
	put("reasoning", u.Reasoning)
	put("images", u.Images)
	put("chars", u.Chars)
	if u.Duration != 0 {
		doc["duration"] = u.Duration
	}
	if len(u.Units) > 0 {
		doc["units"] = u.Units
	}
	if len(u.RawUsage) > 0 {
		doc["rawUsage"] = u.RawUsage
	}
	return doc
}

func mergeUsage(dst *protocol.Usage, m map[string]any) {
	get := func(k string) int64 {
		switch v := m[k].(type) {
		case float64:
			return int64(v)
		case int64:
			// sobek exports an integral JS number as int64.
			return v
		case int:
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
	if v := firstNonZero(get("cacheWrite"), nested("prompt_tokens_details", "cache_write_tokens")); v != 0 {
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
	if v, ok := asFloat(m["duration"]); ok {
		dst.Duration = v
	}
}

// applySpeechCharsFallback fills usage.Chars for speech models when neither the
// upstream nor a hook reported it: perChar pricing is per input character, and
// most TTS upstreams return raw audio with no usage at all. Without this a
// per-char model settles at zero. The input text is counted in runes so Chinese
// text counts one per character rather than per UTF-8 byte.
func (e *Engine) applySpeechCharsFallback(req Request, cand router.Candidate, costs *costState) {
	if cand.Model.Kind != protocol.KindSpeech || costs.usage.Chars != 0 {
		return
	}
	body, err := req.Req.Body()
	if err != nil {
		return
	}
	text, _ := body["input"].(string)
	if text == "" {
		return
	}
	costs.usage.Chars = int64(len([]rune(text)))
}

func retryAfterOf(ge *protocol.GatewayError) time.Duration {
	if ge == nil {
		return 0
	}
	// classifyStatus attaches the parsed Retry-After to the error; retrying
	// before it expires would be an immediate second 429.
	return ge.RetryAfter
}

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

// maxUpstreamBody caps a buffered upstream answer. A body over the cap is a
// truncated JSON document, so the read is treated as a failure rather than
// silently forwarded.
const maxUpstreamBody = 64 << 20

// isStreamingResponse reports whether an upstream 2xx response is really an
// event stream. The client asked for one, but an upstream is free to answer
// with a single JSON document (some ignore `stream`, some adapter hooks answer
// directly). The declared streamFormat is the adapter's word; the content type
// is the upstream's. Either saying "not SSE" means the body must be read whole.
func isStreamingResponse(resp *http.Response) bool {
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if ct == "" {
		// No content type is common for hand-rolled streaming servers. Treat it
		// as a stream so the common case keeps its zero-copy path; a body that
		// turns out to be JSON is caught by the first frame yielding nothing.
		return true
	}
	return strings.HasPrefix(ct, "text/event-stream")
}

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
