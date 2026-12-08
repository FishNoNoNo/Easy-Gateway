package jobrunner

import (
	"context"
	"errors"
	"strings"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// ErrWebhookUnauthorized means the callback's signature did not verify.
var ErrWebhookUnauthorized = errors.New("webhook: signature mismatch")

// ErrWebhookNoHook means the job's adapter implements no onWebhook hook.
var ErrWebhookNoHook = errors.New("webhook: adapter implements no onWebhook")

// ErrWebhookNotTerminal means onWebhook answered without a terminal status.
var ErrWebhookNotTerminal = errors.New("webhook: onWebhook returned no terminal status")

// WebhookCallback is one upstream callback.
type WebhookCallback struct {
	Text    string
	Body    any // parsed JSON; nil when the body was not JSON
	Headers map[string]string
	Query   map[string]string
	Rest    string
}

// Webhook applies an upstream callback to a task. It returns (false, nil) when
// the job is already terminal. A callback that reaches onWebhook settles the
// task on the adapter's returned status.
func (r *Runner) Webhook(ctx context.Context, job *store.AsyncJob, cb WebhookCallback) (bool, error) {
	if protocol.JobStatus(job.Status).Terminal() {
		return false, nil
	}
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil {
		return false, errors.New("provider not loaded")
	}
	spec := r.providerSpec(ctx, lp, job.ProviderID)
	model, found := findModel(spec, job.ModelID)
	if !found {
		return false, errors.New("model not declared")
	}
	if err := VerifyWebhook(r.cfg.WebhookSecret, spec, model, cb); err != nil {
		return false, err
	}
	if !lp.HasHooks {
		return false, ErrWebhookNoHook
	}
	sess, err := acquire(lp)
	if err != nil {
		return false, err
	}
	defer sess.Release()
	if !sess.Has("onWebhook") {
		return false, ErrWebhookNoHook
	}

	doc := &jsengine.CtxDoc{Kind: string(model.Kind), TraceID: job.ID, RequestID: job.ID}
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
	doc.Webhook = &jsengine.WebhookDoc{
		Body: cb.Body, Text: cb.Text, Headers: cb.Headers, Query: cb.Query, Rest: cb.Rest,
	}
	if pricing := r.pricingDoc(ctx, model); pricing != nil {
		doc.Pricing = pricing
	}
	if err := jsengine.InitSession(sess, doc); err != nil {
		return false, err
	}
	// onWebhook's return merges into ctx.async, the same shape afterPoll uses.
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, "onWebhook"); ge != nil {
		return false, ge
	}
	rb, err := jsengine.ReadCtx(sess)
	if err != nil {
		return false, err
	}
	res := rb.Async
	if res == nil || res.Status == "" || !res.Status.Terminal() {
		return false, ErrWebhookNotTerminal
	}

	// A webhook may carry the upstream id when the create response did not.
	// The row only accepts it while unfinished and empty.
	if res.JobID != "" && job.JobID == "" {
		if ok, err := r.cfg.Store.SetUpstreamJobID(ctx, job.ID, res.JobID); err == nil && ok {
			job.JobID = res.JobID
		}
	}
	// Re-read so settlement acts on the row as it stands now, not the copy the
	// handler loaded.
	fresh, err := r.cfg.Store.GetJob(ctx, job.ID)
	if err != nil {
		return false, err
	}
	if protocol.JobStatus(fresh.Status).Terminal() {
		return false, nil // a poll settled it while the hook ran
	}
	if fresh.JobID != "" && job.JobID != "" && fresh.JobID != job.JobID {
		return false, errors.New("webhook: upstream job id mismatch")
	}
	job = fresh
	job.Status = string(res.Status)

	// The hook already ran with the terminal status merged into ctx.async, so
	// settle from that same session instead of rebuilding the ctx.
	r.applyTerminalOn(ctx, job, spec, model, res, sess)
	return true, nil
}

// VerifyWebhook checks a callback's signature when the adapter declared one.
func VerifyWebhook(hmac *secure.HMAC, spec *provider.Spec, model provider.ModelSpec, cb WebhookCallback) error {
	aj := model.AsyncJob
	if hmac == nil || spec == nil || aj == nil || aj.Webhook == nil || aj.Webhook.Header == "" {
		return nil
	}
	sig := headerValue(cb.Headers, aj.Webhook.Header)
	if sig == "" {
		return ErrWebhookUnauthorized
	}
	if aj.Webhook.Prefix != "" {
		if len(sig) < len(aj.Webhook.Prefix) || sig[:len(aj.Webhook.Prefix)] != aj.Webhook.Prefix {
			return ErrWebhookUnauthorized
		}
		sig = sig[len(aj.Webhook.Prefix):]
	}
	if !hmac.Verify(spec.ID, aj.Webhook.Encoding, sig, []byte(cb.Text)) {
		return ErrWebhookUnauthorized
	}
	return nil
}

// headerValue looks a header up case-insensitively.
func headerValue(h map[string]string, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}
