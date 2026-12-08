package jobrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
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

// CreateInput is one POST that starts an async task.
type CreateInput struct {
	TraceID       string
	UserID        string
	GatewayKeyID  string
	PublicModel   string
	PublicModelID int64
	Cand          ProviderModelRef
	Req           *protocol.CanonicalRequest
	Display       string
}

// ProviderModelRef points at one loaded provider/model.
type ProviderModelRef struct {
	// Host is the provider instance id (used for keys, billing, logs).
	Host string
	// Plugin is the adapter file backing the provider (used to load the spec).
	Plugin string
	Model  string
}

// Create creates an upstream task, reserves quota, and persists the request and
// job rows. Order: create hooks (ctx.reserve), quota reservation, create
// request, then insert requests + async_jobs holding the key lease. If the
// insert fails after the upstream accepted, the reservation is refunded.
func (r *Runner) Create(ctx context.Context, in CreateInput) (*store.AsyncJob, *protocol.GatewayError) {
	jobID := newID()
	lp, ok := r.cfg.Registry.Get(in.Cand.Plugin)
	if !ok {
		return nil, protocol.NewError(protocol.ClassModelNotFound, "provider_gone", "provider not loaded")
	}
	spec := r.providerSpec(ctx, lp, in.Cand.Host)
	model, found := findModel(spec, in.Cand.Model)
	if !found {
		return nil, protocol.NewError(protocol.ClassModelNotFound, "model_gone", "model not declared")
	}

	key, lease, err := r.cfg.Keys.Acquire(ctx, keypool.SelectReq{
		ProviderID: in.Cand.Host, ModelID: in.Cand.Model, Kind: in.Req.Kind,
	})
	if err != nil {
		return nil, protocol.AsGateway(err, "key_pool_exhausted")
	}
	// The lease is held for the whole task lifecycle and released at terminal
	// settlement; only a failure path releases it here.
	releaseOnFail := true
	defer func() {
		if releaseOnFail {
			lease.Release()
		}
	}()

	ep := provider.Endpoint{Format: "openai", Name: "hooks"}
	if len(model.Endpoints) > 0 {
		ep = model.Endpoints[0]
	}
	up, err := endpoint.BuildUpstream(in.Req, spec, model, ep)
	if err != nil {
		return nil, protocol.AsGateway(err, "build_upstream")
	}

	var reserved int64
	// reserveCurrency is what the adapter wrote in ctx.reserve.currency; empty
	// means "the model's currency".
	var reserveCurrency string
	var snapshot *jsengine.Snapshot
	callback := r.callbackURL(jobID)
	var sess *jsengine.Session
	if lp.HasHooks {
		s, err := acquire(lp)
		if err != nil {
			return nil, protocol.AsGateway(err, "js_pool_busy")
		}
		sess = s
		defer sess.Release()

		doc := &jsengine.CtxDoc{
			TraceID: in.TraceID, Attempt: 1,
			Kind: string(in.Req.Kind), RequestID: in.TraceID, UserID: in.UserID,
			Provider: jsengine.ProviderDoc{ID: spec.ID, BaseURL: spec.BaseURL},
			Model: jsengine.ModelDoc{UpstreamID: model.UpstreamName(), PublicName: model.ID,
				Kind: string(model.Kind), BaseURL: spec.BaseURL},
			Key: jsengine.KeyDoc{ID: key.ID, Label: key.ID, Prefix: prefixOf(key.Secret),
				Config: key.Config, Secret: secretIf(spec, key.Secret)},
			Request: jsengine.RequestDoc{URL: up.URL, BaseURL: spec.BaseURL, Method: up.Method,
				Headers: up.Headers, Query: up.Query, Body: bodyOf(up.Body)},
			Body:       bodyOf(in.Req.RawBody),
			State:      map[string]any{},
			Async:      &jsengine.AsyncDoc{CallbackURL: callback},
			Pricing:    map[string]any{},
			RawBody:    string(in.Req.RawBody),
			RawHeaders: headerMap(in.Req.Headers),
			Client: &jsengine.ClientDoc{
				Method: in.Req.Method, Path: in.Req.Path,
				Query: valueMap(in.Req.Query), Headers: headerMap(in.Req.Headers),
			},
		}
		if pricing := r.pricingDoc(ctx, model); pricing != nil {
			doc.Pricing = pricing
		}
		if err := jsengine.InitSession(sess, doc); err != nil {
			return nil, protocol.NewError(protocol.ClassAdapter, "ctx_init", err.Error())
		}
		// Request side of the create call.
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "onRequestStart"); ge != nil {
			return nil, ge
		}
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "beforeRequest"); ge != nil {
			return nil, ge
		}
		if rb, err := jsengine.ReadCtx(sess); err == nil && rb.Async != nil && rb.Async.Enabled {
			if _, ge := jsengine.CallHook(sess, spec.BaseURL, "beforeCreate"); ge != nil {
				return nil, ge
			}
		}
		rb, err := jsengine.ReadCtx(sess)
		if err != nil {
			return nil, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
		}
		if rb.Request != nil && rb.Request.URL != "" {
			up.URL = rb.Request.URL
			up.Method = rb.Request.Method
			up.Headers = rb.Request.Headers
			up.Query = rb.Request.Query
			if rb.Request.Body != nil {
				if b, e := json.Marshal(rb.Request.Body); e == nil {
					up.Body = b
				}
			}
		}
		if rb.Reserve != nil {
			reserved = rb.Reserve.Micros
			reserveCurrency = rb.Reserve.Currency
		}
	}
	// Resolve the price snapshot once: it names the model's currency, which is
	// the unit of any bare reserve the adapter wrote and of the declarative
	// estimate below.
	var snap *billing.Snapshot
	if r.cfg.Billing != nil {
		if s, err := r.cfg.Billing.Resolve(ctx, billing.ResolveInput{
			ProviderID: in.Cand.Host, ModelID: in.Cand.Model, SpecPricing: model.Pricing,
		}); err == nil {
			snap = s
		}
	}
	modelCurrency, modelRate := "USD", float64(1)
	if snap != nil {
		modelCurrency = snap.Currency
		if snap.PricingFXRate > 0 {
			modelRate = snap.PricingFXRate
		}
	}
	if reserved > 0 && r.cfg.Billing != nil {
		// A reserve without a currency is in the model's currency.
		currency := modelCurrency
		if reserveCurrency != "" {
			currency = reserveCurrency
		}
		micros, _, err := r.cfg.Billing.ToUSD(ctx, currency, reserved, modelRate)
		if err != nil {
			return nil, protocol.NewError(protocol.ClassAdapter, "reserve_currency", err.Error())
		}
		reserved = micros
	}
	if reserved == 0 && r.cfg.Billing != nil && snap != nil && snap.Pricing != nil {
		// Declarative estimate: perRequest, or perSecond × requested duration.
		body := bodyOf(in.Req.RawBody)
		duration := 0.0
		if m, ok := body.(map[string]any); ok {
			if v, ok := toFloat(m["duration"]); ok {
				duration = v
			}
		}
		estimated, _ := billing.Compute(snap.Pricing, protocol.Usage{Duration: duration, Images: 1, ImageSize: ""})
		if estimated > 0 {
			micros, _, err := r.cfg.Billing.ToUSD(ctx, modelCurrency, estimated, modelRate)
			if err != nil {
				return nil, protocol.NewError(protocol.ClassAdapter, "reserve_currency", err.Error())
			}
			reserved = micros
		}
	}

	// Apply auth to the final request.
	ar := &auth.Request{URL: up.URL, Headers: up.Headers, Query: up.Query}
	if err := r.cfg.Auth.Apply(ctx, spec, auth.KeyMaterial{ID: key.ID, Secret: key.Secret, Config: key.Config}, ar); err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "auth_failed", err.Error())
	}
	up.URL, up.Headers, up.Query = ar.URL, ar.Headers, ar.Query

	if err := ssrf.CheckURL(up.URL, r.cfg.AllowPrivate); err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "ssrf_blocked", err.Error())
	}

	if reserved > 0 && r.cfg.Billing != nil {
		ok, err := r.cfg.Billing.Reserve(ctx, in.UserID, in.GatewayKeyID, reserved)
		if err != nil {
			return nil, protocol.NewError(protocol.ClassGateway, "quota_error", err.Error())
		}
		if !ok {
			return nil, protocol.NewError(protocol.ClassRate, "quota_exceeded", "quota exceeded").WithStatus(402)
		}
	}

	req, err := http.NewRequestWithContext(ctx, orPost(up.Method), up.URL, bytes.NewReader(up.Body))
	if err != nil {
		r.refund(ctx, in.UserID, in.GatewayKeyID, reserved)
		return nil, protocol.NewError(protocol.ClassAdapter, "bad_create_request", err.Error())
	}
	for k, v := range up.Headers {
		req.Header.Set(k, v)
	}
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.cfg.HTTP.Do(req)
	if err != nil {
		r.refund(ctx, in.UserID, in.GatewayKeyID, reserved)
		d := retry.Classify(0, nil, nil, err, nil)
		return nil, d.Err
	}
	defer resp.Body.Close()
	body := readAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		r.refund(ctx, in.UserID, in.GatewayKeyID, reserved)
		return nil, retry.Classify(resp.StatusCode, resp.Header, string(body), nil, nil).Err
	}
	var parsed any
	_ = json.Unmarshal(body, &parsed)

	upstreamJobID := ""
	if sess != nil {
		doc := &jsengine.ResponseDoc{Status: resp.StatusCode, Headers: headerMap(resp.Header), JSON: parsed}
		_ = sess.SetCtxField("response", doc)
		// Upstream request cycle: afterCreate, then afterRequest.
		if rb, err := jsengine.ReadCtx(sess); err == nil && rb.Async != nil && rb.Async.Enabled {
			if _, ge := jsengine.CallHook(sess, spec.BaseURL, "afterCreate"); ge != nil {
				return nil, ge
			}
		}
		if _, ge := jsengine.CallHook(sess, spec.BaseURL, "afterRequest"); ge != nil {
			r.refund(ctx, in.UserID, in.GatewayKeyID, reserved)
			return nil, ge
		}
		if rb, err := jsengine.ReadCtx(sess); err == nil && rb.Async != nil {
			upstreamJobID = rb.Async.JobID
		}
		// Freeze the whole ctx for the poll/content calls to restore.
		if snap, err := jsengine.CaptureSnapshot(sess); err == nil {
			snapshot = snap
		}
	}
	if upstreamJobID == "" {
		upstreamJobID = parseCreateJobID(model, parsed)
	}
	if upstreamJobID == "" {
		r.refund(ctx, in.UserID, in.GatewayKeyID, reserved)
		return nil, protocol.NewError(protocol.ClassUpstream, "upstream_no_job_id",
			"create response did not contain a task id").WithScope(protocol.ScopeUpstream)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	rec := &store.Request{
		TraceID: in.TraceID, InstanceID: r.cfg.InstanceID,
		UserID: in.UserID, GatewayKeyID: in.GatewayKeyID,
		PublicModel: in.PublicModel, Kind: string(in.Req.Kind),
		ProviderID: in.Cand.Host, ModelID: in.Cand.Model, ProviderKeyID: key.ID,
		Status: "pending", HTTPStatus: resp.StatusCode, CreatedAt: now,
		CostMicros: reserved, BillingState: "reserve", Currency: "USD",
	}
	if err := r.cfg.Store.InsertRequest(ctx, rec); err != nil {
		r.refund(ctx, in.UserID, in.GatewayKeyID, reserved)
		return nil, protocol.NewError(protocol.ClassGateway, "store_error", err.Error())
	}

	job := &store.AsyncJob{
		ID: jobID, RequestID: rec.ID, RequestCreated: rec.CreatedAt,
		ProviderID: in.Cand.Host, PluginID: in.Cand.Plugin,
		ModelID: in.Cand.Model, PublicModel: in.PublicModel, ProviderKeyID: key.ID,
		JobID: upstreamJobID, Status: string(protocol.JobQueued), ReservedMicros: reserved,
		NextPollAt: time.Now().Add(2 * time.Second), UserID: in.UserID,
		BillingState: "reserve", Result: []byte("{}"), Error: []byte("{}"),
	}
	if snapshot != nil {
		job.CtxSnapshot, _ = json.Marshal(snapshot)
	}
	if err := r.cfg.Store.CreateJob(ctx, job); err != nil {
		r.refund(ctx, in.UserID, in.GatewayKeyID, reserved)
		return nil, protocol.NewError(protocol.ClassGateway, "store_error", err.Error())
	}

	// The lease now belongs to the job; settleTerminal releases it.
	releaseOnFail = false
	return job, nil
}

func (r *Runner) refund(ctx context.Context, userID, gatewayKeyID string, micros int64) {
	if micros <= 0 || r.cfg.Billing == nil {
		return
	}
	_ = r.cfg.Billing.Refund(ctx, userID, gatewayKeyID, micros)
}

// CallbackURL assembles a callback address; the gateway job id is the path
// token. Adapters may append a suffix, captured as ctx.webhook.rest.
func CallbackURL(base, jobID string) string {
	if base == "" || jobID == "" {
		return ""
	}
	return base + "/webhook/" + url.PathEscape(jobID)
}

func (r *Runner) callbackURL(jobID string) string {
	return CallbackURL(r.cfg.CallbackBase, jobID)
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
		return fmt.Sprint(v)
	}
	return ""
}

func bodyOf(b []byte) any {
	if len(b) == 0 {
		return map[string]any{}
	}
	var v any
	if json.Unmarshal(b, &v) != nil {
		return map[string]any{}
	}
	return v
}

func prefixOf(s string) string {
	if len(s) <= 6 {
		return "***"
	}
	return s[:6] + "…"
}

func secretIf(spec *provider.Spec, s string) string {
	if spec.ExposeSecret {
		return s
	}
	return ""
}

func orPost(m string) string {
	if m == "" {
		return "POST"
	}
	return m
}

func readAll(r interface{ Read([]byte) (int, error) }) []byte {
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := r.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
		if len(buf) > 8<<20 {
			break
		}
	}
	return buf
}

func newID() string { return NewID() }
