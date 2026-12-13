package jobrunner

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/billing"
	"github.com/easy-gateway/easy-gateway/internal/endpoint"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/router"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// CreateInput is one POST that starts a task.
type CreateInput struct {
	TraceID       string
	UserID        string
	GatewayKeyID  string
	PublicModel   string
	PublicModelID int64
	// Resolution is the routing snapshot for the requested model. Create walks
	// it the same way the engine does: priority groups in order, weighted within
	// a group, every endpoint of a candidate before moving on.
	Resolution *router.Resolution
	Req        *protocol.CanonicalRequest
	Display    string
}

// CreateOutcome is what a create call produced.
type CreateOutcome struct {
	Job *store.AsyncJob
}

// Create answers a client's task request. It runs onClientRequest, reserves
// quota, persists the request and job rows, and returns the queued task. The
// first upstream call is made by the worker, never here: the client gets its
// task without waiting for the upstream.
func (r *Runner) Create(ctx context.Context, in CreateInput) (*CreateOutcome, *protocol.GatewayError) {
	if in.Resolution == nil || len(in.Resolution.Groups) == 0 {
		return nil, protocol.NewError(protocol.ClassModelNotFound, "no_target", "model has no target")
	}
	walk := router.NewWalker(in.Resolution, nil)
	lastErr := protocol.NewError(protocol.ClassUpstream, "no_available_target", "no available target")
	skipped := 0

	for {
		cand, ok := walk.Next(func(c router.Candidate) bool {
			lp, ok := r.cfg.Registry.Get(c.PluginID)
			return ok && lp.Spec != nil
		})
		if !ok {
			break
		}
		// The task path used to ignore the breaker entirely: a tripped model
		// stayed out of the sync engine, yet every task POST still queued work
		// for it. Claim the half-open probe here like the engine does; the
		// settle side records the outcome.
		if r.cfg.Breaker != nil &&
			!r.cfg.Breaker.Allow(cand.ProviderID, cand.ModelID, breakerEndpoint(cand.Model)) {
			skipped++
			continue
		}
		out, sent, ge := r.tryCreate(ctx, in, cand)
		if ge == nil {
			return out, nil
		}
		lastErr = ge
		// Once quota was held or a request left the gateway, a second target
		// must not create a second task.
		if sent {
			return nil, ge
		}
		if !endpoint.Switchable(ge.Class) {
			return nil, ge
		}
	}
	if skipped > 0 && lastErr.Code == "no_available_target" {
		return nil, protocol.NewError(protocol.ClassOverload, "all_endpoints_open",
			"every endpoint of this model is circuit-broken; reset it once the upstream recovers").
			WithStatus(503)
	}
	return nil, lastErr
}

// breakerEndpoint names the circuit a task's first upstream call belongs to.
// The task path always dials the model's first endpoint (EffectiveEndpoints[0]),
// so the key must be that endpoint's name or it would never match the sync
// path's circuits.
func breakerEndpoint(model provider.ModelSpec) string {
	return model.EffectiveEndpoints()[0].NameOrDefault()
}

// tryCreate runs the client side of one target: onClientRequest, reservation,
// and the two rows. sent reports whether anything durable was created.
func (r *Runner) tryCreate(ctx context.Context, in CreateInput, cand router.Candidate) (out *CreateOutcome, sent bool, ge *protocol.GatewayError) {
	jobID := newID()
	lp, ok := r.cfg.Registry.Get(cand.PluginID)
	if !ok {
		return nil, false, protocol.NewError(protocol.ClassModelNotFound, "provider_gone", "provider not loaded")
	}
	spec := r.providerSpec(ctx, lp, cand.ProviderID)
	model, found := findModel(spec, cand.ModelID)
	if !found {
		return nil, false, protocol.NewError(protocol.ClassModelNotFound, "model_gone", "model not declared")
	}
	ep := model.EffectiveEndpoints()[0]

	key, lease, err := r.cfg.Keys.Acquire(ctx, keypool.SelectReq{
		ProviderID: cand.ProviderID, ModelID: cand.ModelID, Kind: in.Req.Kind,
	})
	if err != nil {
		return nil, false, protocol.AsGateway(err, "key_pool_exhausted")
	}
	releaseOnFail := true
	defer func() {
		if releaseOnFail {
			lease.Release()
		}
	}()

	var snapshot *jsengine.Snapshot
	var snapshotBody any
	var reserved int64
	var reserveCurrency string
	if lp.HasHooks {
		sess, err := acquire(lp)
		if err != nil {
			return nil, false, protocol.AsGateway(err, "js_pool_busy")
		}
		defer sess.Release()

		doc := r.createDoc(in, spec, model, key, jobID)
		doc.Request = r.skeletonDoc(in, spec, model, ep)
		if err := jsengine.InitSession(sess, doc); err != nil {
			return nil, false, protocol.NewError(protocol.ClassAdapter, "ctx_init", err.Error())
		}
		// Client side only. onClientRequest may reshape ctx.body, declare the
		// task async, and set ctx.reserve.
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookClientRequest); ge != nil {
			return nil, false, ge
		}
		rb, err := jsengine.ReadCtx(sess)
		if err != nil {
			return nil, false, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
		}
		if rb.Body != nil {
			doc.Body = rb.Body
			snapshotBody = rb.Body
		}
		if rb.Async != nil {
			doc.Async = rb.Async
		}
		if rb.Reserve != nil {
			reserved = rb.Reserve.Micros
			reserveCurrency = rb.Reserve.Currency
		}
		if snap, err := jsengine.CaptureSnapshot(sess); err == nil {
			snapshot = snap
		}
	}
	if snapshot != nil && snapshotBody != nil {
		// The worker rebuilds the first upstream call from the snapshot, so the
		// shaped body must travel with it.
		snapshot.Body = snapshotBody
	}
	if snapshot == nil {
		// No JS: the worker still needs the canonical body to build a request.
		snapshot = &jsengine.Snapshot{
			Kind: string(in.Req.Kind), Stage: jsengine.StageCreate,
			RawBody: string(in.Req.RawBody), RawHeaders: headerMap(in.Req.Headers),
			ClientBody: string(in.Req.ClientBody), ClientFormat: in.Req.ClientFormat,
			Client: &jsengine.ClientDoc{
				Method: in.Req.Method, Path: in.Req.Path,
				Query: valueMap(in.Req.Query), Headers: headerMap(in.Req.Headers),
				Format: in.Req.ClientFormat,
			},
		}
		snapshot.Body = bodyOf(in.Req.RawBody)
	}

	// A task created from a client call is async by definition; the worker
	// sends the first upstream request.
	snapshot.Stage = jsengine.StageCreate

	micros, ge := r.convertReserve(ctx, cand, model, in.Req, reserved, reserveCurrency)
	if ge != nil {
		return nil, false, ge
	}
	if micros > 0 {
		ok, err := r.cfg.Billing.Reserve(ctx, in.UserID, in.GatewayKeyID, micros)
		if err != nil {
			return nil, false, protocol.NewError(protocol.ClassGateway, "quota_error", err.Error())
		}
		if !ok {
			return nil, false, protocol.NewError(protocol.ClassRate, "quota_exceeded", "quota exceeded").WithStatus(402)
		}
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	rec := &store.Request{
		TraceID: in.TraceID, InstanceID: r.cfg.InstanceID,
		UserID: in.UserID, GatewayKeyID: in.GatewayKeyID,
		PublicModel: in.PublicModel, Kind: string(in.Req.Kind),
		ProviderID: cand.ProviderID, ModelID: cand.ModelID, ProviderKeyID: key.ID,
		Status: "pending", HTTPStatus: 200, CreatedAt: now,
		CostMicros: micros, BillingState: "reserve", Currency: "USD",
	}
	if err := r.cfg.Store.InsertRequest(ctx, rec); err != nil {
		r.refund(ctx, in.UserID, in.GatewayKeyID, micros)
		return nil, true, protocol.NewError(protocol.ClassGateway, "store_error", err.Error())
	}

	job := &store.AsyncJob{
		ID: jobID, RequestID: rec.ID, RequestCreated: rec.CreatedAt,
		ProviderID: cand.ProviderID, PluginID: cand.PluginID,
		ModelID: cand.ModelID, PublicModel: in.PublicModel, ProviderKeyID: key.ID,
		KeyLeaseOwner: lease.Owner,
		JobID:         "", Status: string(protocol.JobQueued), ReservedMicros: micros,
		NextPollAt: time.Now(), UserID: in.UserID,
		BillingState: "reserve", Result: []byte("{}"), Error: []byte("{}"),
	}
	job.CtxSnapshot = encodeJobSnapshot(&jobSnapshot{
		Snapshot: snapshot, Endpoint: ep.NameOrDefault(), BaseURL: spec.BaseURL,
	})
	if err := r.cfg.Store.CreateJob(ctx, job); err != nil {
		r.refund(ctx, in.UserID, in.GatewayKeyID, micros)
		return nil, true, protocol.NewError(protocol.ClassGateway, "store_error", err.Error())
	}
	// The lease belongs to the job now; settleTerminal releases it.
	releaseOnFail = false
	return &CreateOutcome{Job: job}, true, nil
}

// createDoc is the ctx handed to onClientRequest.
func (r *Runner) createDoc(in CreateInput, spec *provider.Spec, model provider.ModelSpec, key *keypool.Key, jobID string) *jsengine.CtxDoc {
	doc := &jsengine.CtxDoc{
		TraceID: in.TraceID, Attempt: 1, Stage: jsengine.StageCreate,
		Kind: string(in.Req.Kind), RequestID: in.TraceID, UserID: in.UserID,
		Provider: jsengine.ProviderDoc{ID: spec.ID, BaseURL: spec.BaseURL},
		Model: jsengine.ModelDoc{
			UpstreamID: model.UpstreamName(), PublicName: model.ID,
			Kind: string(model.Kind), BaseURL: spec.BaseURL,
		},
		Key: jsengine.KeyDoc{
			ID: key.ID, Label: key.ID, Prefix: prefixOf(key.Secret),
			Config: key.Config, Secret: secretIf(spec, key.Secret),
		},
		Body:       bodyOf(in.Req.RawBody),
		State:      map[string]any{},
		Pricing:    map[string]any{},
		RawBody:    string(in.Req.RawBody),
		RawHeaders: headerMap(in.Req.Headers),
		ClientBody: string(in.Req.ClientBody), ClientFormat: in.Req.ClientFormat,
		Async: &jsengine.AsyncDoc{CallbackURL: r.callbackURL(jobID)},
		Client: &jsengine.ClientDoc{
			Method: in.Req.Method, Path: in.Req.Path,
			Query: valueMap(in.Req.Query), Headers: headerMap(in.Req.Headers),
			Format: in.Req.ClientFormat,
		},
	}
	if pricing := r.pricingDoc(context.Background(), model); pricing != nil {
		doc.Pricing = pricing
	}
	return doc
}

// skeletonDoc is the default outbound request before beforeRequestUpstream.
func (r *Runner) skeletonDoc(in CreateInput, spec *provider.Spec, model provider.ModelSpec, ep provider.Endpoint) jsengine.RequestDoc {
	up, err := endpoint.BuildUpstream(in.Req, spec, model, ep)
	if err != nil {
		return jsengine.RequestDoc{BaseURL: spec.BaseURL, Method: "POST", Headers: map[string]string{}}
	}
	up.Headers = mergeClientHeaders(up.Headers, in.Req.Headers, spec.HeaderRules)
	return jsengine.RequestDoc{
		URL: up.URL, BaseURL: spec.BaseURL, Method: up.Method,
		Headers: up.Headers, Query: up.Query, Body: bodyOf(up.Body),
		Format: ep.FormatOrDefault(),
	}
}

// convertReserve folds a ctx.reserve written in the model's currency into
// micro-USD.
func (r *Runner) convertReserve(ctx context.Context, cand router.Candidate, model provider.ModelSpec, req *protocol.CanonicalRequest, micros int64, currency string) (int64, *protocol.GatewayError) {
	if micros <= 0 {
		// No adapter reservation: fall back to the declared price estimate so a
		// task still holds quota up front.
		if r.cfg.Billing == nil || model.Pricing == nil {
			return 0, nil
		}
		snap, err := r.cfg.Billing.Resolve(ctx, billing.ResolveInput{
			ProviderID: cand.ProviderID, ModelID: cand.ModelID, SpecPricing: model.Pricing,
		})
		if err != nil || snap == nil || snap.Pricing == nil {
			return 0, nil
		}
		// Estimate from the request itself: a video reserves per requested second,
		// an image per requested count.
		var n int64 = 1
		duration := 0.0
		if body, err := req.Body(); err == nil {
			if v, ok := toFloat(body["n"]); ok && v > 0 {
				n = int64(v)
			}
			if v, ok := toFloat(body["duration"]); ok {
				duration = v
			}
		}
		estimated, _ := billing.Compute(snap.Pricing, protocol.Usage{Images: n, Duration: duration})
		if estimated <= 0 {
			return 0, nil
		}
		usd, _, err := r.cfg.Billing.ToUSD(ctx, snap.Currency, estimated, snap.PricingFXRate)
		if err != nil {
			return 0, nil
		}
		return usd, nil
	}
	if r.cfg.Billing == nil {
		return 0, nil
	}
	snap, err := r.cfg.Billing.Resolve(ctx, billing.ResolveInput{
		ProviderID: cand.ProviderID, ModelID: cand.ModelID, SpecPricing: model.Pricing,
	})
	if err != nil || snap == nil {
		return 0, nil
	}
	if currency == "" {
		currency = snap.Currency
	}
	usd, _, err := r.cfg.Billing.ToUSD(ctx, currency, micros, snap.PricingFXRate)
	if err != nil {
		return 0, protocol.NewError(protocol.ClassAdapter, "reserve_currency", err.Error())
	}
	return usd, nil
}

func (r *Runner) refund(ctx context.Context, userID, gatewayKeyID string, micros int64) {
	if micros <= 0 || r.cfg.Billing == nil {
		return
	}
	_ = r.cfg.Billing.Refund(ctx, userID, gatewayKeyID, micros)
}

func (r *Runner) pricingDoc(ctx context.Context, model provider.ModelSpec) map[string]any {
	if r.cfg.Billing == nil || model.Pricing == nil {
		return nil
	}
	snap, err := r.cfg.Billing.Resolve(ctx, billing.ResolveInput{SpecPricing: model.Pricing})
	if err != nil || snap == nil || snap.Pricing == nil {
		return nil
	}
	p := snap.Pricing
	m := map[string]any{"currency": snap.Currency}
	if p.PerSecond != 0 {
		m["perSecond"] = p.PerSecond
	}
	if p.PerRequest != 0 {
		m["perRequest"] = p.PerRequest
	}
	if p.InputPerMTok != 0 {
		m["inputPerMTok"] = p.InputPerMTok
	}
	if p.OutputPerMTok != 0 {
		m["outputPerMTok"] = p.OutputPerMTok
	}
	if len(p.PerImage) > 0 {
		im := map[string]any{}
		for k, v := range p.PerImage {
			im[k] = v
		}
		m["perImage"] = im
	}
	m["refundOnFailure"] = p.RefundOnFailure
	return m
}

func parseCreateJobID(model provider.ModelSpec, parsed any) string {
	if model.AsyncJob == nil {
		return ""
	}
	if v, ok := lookup(parsed, model.AsyncJob.Create.ResultPath); ok {
		return toString(v)
	}
	return ""
}

// mergeClientHeaders applies headerRules.request to the client's headers and
// fills in any the adapter did not set.
func mergeClientHeaders(in map[string]string, client http.Header, rules *provider.HeaderRules) map[string]string {
	return provider.MergeClientHeaders(in, client, rules)
}

func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}
