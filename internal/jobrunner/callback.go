package jobrunner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// This file owns upstream callbacks: verification, the onUpstreamCallback hook,
// and the terminal hand-off.

// ErrWebhookUnauthorized means the callback's signature did not verify.
var ErrWebhookUnauthorized = errors.New("webhook: signature mismatch")

// ErrWebhookNoHook means the job's adapter implements no onUpstreamCallback.
var ErrWebhookNoHook = errors.New("webhook: adapter implements no onUpstreamCallback")

// ErrWebhookNotTerminal means onUpstreamCallback answered without a terminal status.
var ErrWebhookNotTerminal = errors.New("webhook: onUpstreamCallback returned no terminal status")

// WebhookCallback is one upstream callback.
type WebhookCallback struct {
	Text    string
	Body    any // parsed JSON; nil when the body was not JSON
	Headers map[string]string
	Query   map[string]string
	Rest    string
}

// Webhook applies an upstream callback to a task:
//
//	verify → onUpstreamCallback → task row → beforeSettle
//
// It returns (false, nil) when the job is already terminal.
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
	if !sess.Has(jsengine.HookUpstreamCallback) {
		return false, ErrWebhookNoHook
	}

	doc := r.taskCtxDoc(job, model, jsengine.StageCallback)
	doc.TraceID = job.ID
	doc.RequestID = job.ID
	doc.Webhook = &jsengine.WebhookDoc{
		Body: cb.Body, Text: cb.Text, Headers: cb.Headers, Query: cb.Query, Rest: cb.Rest,
	}
	if err := jsengine.InitSession(sess, doc); err != nil {
		return false, err
	}
	// onClientRequest may still reshape the client context; the callback's own
	// data lives in ctx.callback.
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookClientRequest); ge != nil {
		return false, ge
	}
	ret, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookUpstreamCallback)
	if ge != nil {
		return false, ge
	}
	rb, err := jsengine.ReadCtx(sess)
	if err != nil {
		return false, err
	}
	res := rb.Async
	if res == nil || res.Status == "" || !res.Status.Terminal() {
		if !jsengine.SettleRequested(ret) {
			return false, ErrWebhookNotTerminal
		}
		res = &jsengine.AsyncDoc{Status: protocol.JobCompleted}
	}

	// A webhook may carry the upstream id when the create response did not.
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
	if res.Progress != nil {
		job.Progress = int(*res.Progress)
	}
	if res.Duration != nil {
		job.Duration = *res.Duration
	}
	if res.Size != "" {
		job.Size = res.Size
	}
	if len(res.URLs) > 0 || res.NeedsContent {
		job.Result = taskResultJSON(res.URLs, job.Size, nil, nil)
	}
	if res.Error != nil {
		job.Error, _ = json.Marshal(res.Error)
	}
	r.settleTerminalOn(ctx, job, spec, model, sess)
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
