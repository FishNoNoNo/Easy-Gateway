package jobrunner

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/ssrf"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// This file owns the artifact stage: resolving what URL the client downloads
// and proxying it when the adapter asks for bytes.

// ContentTarget is the artifact the content stage resolved.
type ContentTarget struct {
	URL         string
	Headers     map[string]string
	Filename    string
	ContentType string
	Binary      bool
}

// Content asks the adapter where a task's artifact lives:
//
//	onClientRequest → beforeResponseClient
//
// The hook answers with { url, headers?, filename?, contentType?, binary? }.
// ok is false when the adapter has no hooks or produced no target, in which
// case the caller falls back to the stored result URLs.
func (r *Runner) Content(ctx context.Context, job *store.AsyncJob, client *jsengine.ClientDoc) (*ContentTarget, bool) {
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil || !lp.HasHooks {
		return nil, false
	}
	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return nil, false
	}
	sess, err := acquire(lp)
	if err != nil {
		return nil, false
	}
	defer sess.Release()

	spec := r.providerSpec(ctx, lp, job.ProviderID)
	doc := r.taskCtxDoc(job, model, jsengine.StageContent)
	if client != nil {
		doc.Client = client
	}
	if err := jsengine.InitSession(sess, doc); err != nil {
		return nil, false
	}
	if _, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookClientRequest); ge != nil {
		r.cfg.Log.Warn("onClientRequest (content)", "job", job.ID, "err", ge.Message)
		return nil, false
	}
	ret, ge := jsengine.CallHook(sess, spec.BaseURL, jsengine.HookBeforeResponse)
	if ge != nil {
		r.cfg.Log.Warn("beforeResponseClient (content)", "job", job.ID, "err", ge.Message)
		return nil, false
	}
	if c := jsengine.ContentOf(ret); c != nil {
		return &ContentTarget{
			URL: c.URL, Headers: c.Headers, Filename: c.Filename,
			ContentType: c.ContentType, Binary: c.Binary,
		}, true
	}
	return nil, true
}

// OpenContent fetches a binary artifact. The caller must close the body.
func (r *Runner) OpenContent(ctx context.Context, target *ContentTarget) (*http.Response, *protocol.GatewayError) {
	if err := ssrf.CheckURL(target.URL, r.cfg.AllowPrivate); err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "ssrf_blocked", err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.URL, nil)
	if err != nil {
		return nil, protocol.NewError(protocol.ClassUpstream, "content_request", err.Error())
	}
	for k, v := range target.Headers {
		req.Header.Set(k, v)
	}
	resp, err := r.cfg.HTTP.Do(req)
	if err != nil {
		return nil, protocol.AsGateway(err, "content_fetch")
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		return nil, protocol.NewError(protocol.ClassUpstream, "content_fetch",
			"upstream returned "+resp.Status).WithScope(protocol.ScopeUpstream)
	}
	return resp, nil
}

// resolveContent runs the content stage and stores the single artifact URL it
// resolved, if any.
func (r *Runner) resolveContent(ctx context.Context, job *store.AsyncJob) {
	target, ok := r.Content(ctx, job, nil)
	if !ok || target.URL == "" {
		return
	}
	job.Result, _ = json.Marshal(map[string]any{"urls": []string{target.URL}})
}
