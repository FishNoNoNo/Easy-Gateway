package jobrunner

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/billing"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// This file owns the task end: terminal state, pricing, refunds and the row
// close. Every path that finishes a task funnels through settleTerminal.

// applyTerminal records a task's final state and settles it. resp and usage are
// the upstream answer that produced the terminal state, stored so the render
// and settle hooks can read ctx.response later.
func (r *Runner) applyTerminal(ctx context.Context, job *store.AsyncJob, spec *provider.Spec, model provider.ModelSpec, res *jsengine.AsyncDoc, resp *jsengine.ResponseDoc, usage *protocol.Usage) {
	job.Status = string(res.Status)
	if res.Progress != nil {
		job.Progress = int(*res.Progress)
	}
	job.Duration = derefFloat(res.Duration, job.Duration)
	if res.Size != "" {
		job.Size = res.Size
	}
	if len(res.URLs) > 0 || resp != nil || usage != nil {
		job.Result = taskResultJSON(res.URLs, job.Size, resp, usage)
	}
	if res.Error != nil {
		job.Error, _ = json.Marshal(res.Error)
	}
	r.settleTerminal(ctx, job, spec, model, nil)
}

// settleTerminalOn is settleTerminal with an optional live session (the
// webhook path already holds one).
func (r *Runner) settleTerminalOn(ctx context.Context, job *store.AsyncJob, spec *provider.Spec, model provider.ModelSpec, sess *jsengine.Session) {
	r.settleTerminal(ctx, job, spec, model, sess)
}

// settleTerminal prices a finished task, settles the hold, closes the request
// row and releases the key slot.
func (r *Runner) settleTerminal(ctx context.Context, job *store.AsyncJob, spec *provider.Spec, model provider.ModelSpec, sess *jsengine.Session) {
	if spec == nil || model.ID == "" {
		if lp, ok := r.cfg.Registry.Get(job.PluginID); ok {
			if spec == nil {
				spec = r.jobSpec(ctx, lp, job)
			}
			if model.ID == "" {
				if m, found := findModel(spec, job.ModelID); found {
					model = m
				}
			}
		}
	}
	// Price: the adapter's beforeSettle wins; otherwise the declared price;
	// otherwise the reserved amount.
	pricing := model.Pricing
	quote, quoteFXRate, reported := r.runSettleHook(ctx, job, model, sess)
	usage := protocol.Usage{Duration: job.Duration, Images: imageCount(job), ImageSize: job.Size, PerRequest: 1}
	if stored := usageOf(job.Result); stored != nil {
		usage = *stored
		usage.PerRequest = 1
	}
	if reported != nil {
		if reported.Duration != 0 {
			usage.Duration = reported.Duration
		}
		if reported.Images != 0 {
			usage.Images = reported.Images
		}
		if reported.ImageSize != "" {
			usage.ImageSize = reported.ImageSize
		}
	}
	if usage.Duration == 0 {
		usage.Duration = job.Duration
	}
	if usage.ImageSize == "" {
		usage.ImageSize = job.Size
	}
	if usage.Images == 0 {
		usage.Images = imageCount(job)
	}
	actual := r.chargeFor(ctx, job.ProviderID, job.ModelID, pricing, job.ReservedMicros, quote, usage)
	if usage.Duration != 0 {
		job.Duration = usage.Duration
	}
	if usage.ImageSize != "" {
		job.Size = usage.ImageSize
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

	won, err := r.cfg.Store.FinishJob(ctx, job, actual)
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
	r.finishRequest(ctx, job, actual, quoteFXRate)
	// Release the key slot held for the task. The row is the source of truth:
	// any instance may settle, so the slot is addressed by the owner recorded at
	// creation, not by this instance's id.
	if job.ProviderKeyID != "" && r.cfg.Keys != nil {
		if err := r.cfg.Keys.ReleaseLease(ctx, job.ProviderKeyID, job.KeyLeaseOwner); err != nil {
			r.cfg.Log.Warn("release key lease", "job", job.ID,
				"key", job.ProviderKeyID, "owner", job.KeyLeaseOwner, "err", err)
		}
	}
}

// chargeFor resolves what a task actually costs, in micro-USD.
func (r *Runner) chargeFor(ctx context.Context, providerID, modelID string,
	pricing *provider.Pricing, reserved int64, quote *jsengine.SettleQuote, usage protocol.Usage,
) int64 {
	switch {
	case quote != nil:
		return quote.Micros
	case r.cfg.Billing != nil && pricing != nil:
		if snap, err := r.cfg.Billing.Resolve(ctx, billing.ResolveInput{
			ProviderID: providerID, ModelID: modelID, SpecPricing: pricing,
		}); err == nil && snap != nil && snap.Pricing != nil {
			if actual, _ := billing.Compute(billing.PricingInUSD(snap), usage); actual > 0 {
				return actual
			}
		}
	}
	return reserved
}

// runSettleHook restores the frozen ctx at the terminal state and runs
// beforeSettle, whether or not the client is still connected.
func (r *Runner) runSettleHook(ctx context.Context, job *store.AsyncJob, model provider.ModelSpec, live *jsengine.Session) (*jsengine.SettleQuote, float64, *protocol.Usage) {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return nil, 0, nil
	}
	spec := r.jobSpec(ctx, lp, job)
	sess := live
	if sess == nil {
		s, err := acquire(lp)
		if err != nil {
			return nil, 0, nil
		}
		defer s.Release()
		sess = s
		doc := r.taskCtxDoc(job, spec, model, jsengine.StageSettle)
		if err := jsengine.InitSession(sess, doc); err != nil {
			return nil, 0, nil
		}
	}
	if pricing := r.pricingDoc(ctx, model); pricing != nil {
		_ = sess.SetCtxField("pricing", pricing)
	}

	ret, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookBeforeSettle)
	var reported *protocol.Usage
	if ge != nil {
		r.cfg.Log.Warn("beforeSettle", "job", job.ID, "err", ge.Message)
	} else if ret != nil {
		u := protocol.Usage{}
		mergeUsage(&u, ret.(map[string]any))
		reported = &u
	}
	rb, err := jsengine.ReadCtx(sess)
	if err == nil && rb.Usage != nil {
		idle := protocol.Usage{}
		mergeUsage(&idle, rb.Usage)
		reported = &idle
	}
	var q *jsengine.SettleQuote
	if m, ok := ret.(map[string]any); ok {
		q = jsengine.QuoteOf(m)
	}
	if q == nil && err == nil {
		q = jsengine.QuoteOf(rb.Quote)
	}
	if q == nil {
		return nil, 0, reported
	}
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
		return nil, 0, reported
	}
	return q, rate, reported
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
		return 0, errors.New("billing is not configured")
	}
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
	// A task has no synchronous call to time, so latency is the row's whole
	// life: creation to settlement. Without this the column keeps its zero
	// default and the request list shows every task as 0ms.
	latency := now.Sub(rec.CreatedAt.UTC()).Milliseconds()
	if latency < 0 {
		latency = 0
	}
	rec.LatencyMs = int(latency)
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
			Body    string `json:"body"`
		}
		_ = json.Unmarshal(job.Error, &e)
		rec.ErrorCode = e.Code
		rec.ErrorMsg = e.Message
		rec.ErrorBody = e.Body
		rec.ErrorScope = string(protocol.ScopeUpstream)
	}
	if err := r.cfg.Store.UpdateRequest(ctx, rec); err != nil {
		r.cfg.Log.Warn("update request at settle", "request", job.RequestID, "err", err)
	}
}
