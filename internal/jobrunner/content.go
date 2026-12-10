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

// This file owns the artifact stage: the worker resolving what URL to store,
// and fetching bytes when the adapter asks the gateway to proxy them. A client
// /content call runs its hooks in the ingress handler, not here.

// ContentTarget is the artifact the content stage resolved.
type ContentTarget struct {
	URL         string
	Headers     map[string]string
	Filename    string
	ContentType string
	Binary      bool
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

// resolveContent runs the content stage for the worker: the upstream answer
// marked artifacts the client cannot use directly, so the adapter's content
// hook turns them into a URL worth storing.
//
// There is no client request here, so onClientRequest does not run;
// beforeResponseClient runs once.
func (r *Runner) resolveContent(ctx context.Context, job *store.AsyncJob) {
	tc := r.OpenTaskCtx(ctx, job, nil, jsengine.StageContent)
	defer tc.Close()
	if !tc.HasHooks() {
		return
	}
	tc.SetResponse(upstreamResponseOf(job.Result))
	ret, ge := tc.Respond()
	if ge != nil {
		return
	}
	cd := jsengine.ContentOf(ret)
	if cd == nil || cd.URL == "" {
		return
	}
	job.Result, _ = json.Marshal(map[string]any{"urls": []string{cd.URL}})
}
