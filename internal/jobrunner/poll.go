package jobrunner

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// runPoll is one worker poll of a task that already has an upstream id:
//
//	beforeRequestUpstream → upstream → afterRequestUpstream
//
// afterRequestUpstream reports the task's status; a terminal status settles.
func (r *Runner) runPoll(ctx context.Context, lp *provider.LoadedProvider, spec *provider.Spec,
	model provider.ModelSpec, job *store.AsyncJob, key *keypool.Key,
) {
	// A missing snapshot is not fatal for a poll: the row still names the task,
	// and the poll path rebuilds everything it needs from the provider spec.
	// Only the create call depends on the frozen client request.
	snap := decodeJobSnapshot(job)
	endpointName := ""
	if snap != nil {
		endpointName = snap.Endpoint
	}
	ep := endpointFor(endpointName, model)
	base := r.workerCtxDoc(job, spec, model)
	base.Async.JobID = job.JobID
	call := r.pollCall(spec, model, ep, job.JobID)

	res, frozen, ge := r.runStep(ctx, lp, spec, key, base, jsengine.StagePoll, call)
	if ge != nil {
		r.handleUpstreamFailure(ctx, job, ge, spec)
		return
	}

	out := res.Async
	if out == nil {
		out = parseAsyncJobSpec(model, res.Parsed)
	}
	// Freeze the ctx this call ended with, so a marker or counter a hook wrote
	// is still there on the next poll.
	r.carryForward(job, frozen)
	if out.Status == "" {
		out.Status = protocol.JobInProgress
	}
	job.Status = string(out.Status)
	if out.Progress != nil {
		job.Progress = int(*out.Progress)
	}
	job.Duration = derefFloat(out.Duration, job.Duration)
	if out.Size != "" {
		job.Size = out.Size
	}
	if len(out.URLs) > 0 {
		job.Result = taskResultJSON(out.URLs, job.Size, res.Response, mergeStoredUsage(usageOf(job.Result), res.Usage))
	}
	if out.Error != nil {
		job.Error, _ = json.Marshal(out.Error)
	}
	// afterRequestUpstream may ask Go to settle without a terminal status.
	if out.Settle || res.Settle {
		job.Status = string(protocol.JobCompleted)
		job.Progress = 100
	}

	if out.Status.Terminal() || res.Settle {
		r.applyTerminal(ctx, job, spec, model, out, res.Response, mergeStoredUsage(usageOf(job.Result), res.Usage))
		return
	}
	job.NextPollAt = time.Now().Add(r.nextInterval(job, spec))
	job.LeaseOwner = ""
	job.LeaseExpiresAt = nil
	if err := r.cfg.Store.UpdateJobProgress(ctx, job); err != nil {
		r.cfg.Log.Warn("update job progress", "job", job.ID, "err", err)
	}
}

// workerCtxDoc is the ctx a worker step starts from: the frozen create-time
// snapshot plus the live task state.
func (r *Runner) workerCtxDoc(job *store.AsyncJob, spec *provider.Spec, model provider.ModelSpec) *jsengine.CtxDoc {
	doc := &jsengine.CtxDoc{
		TraceID: job.ID, Attempt: job.Attempt, RequestID: job.ID,
		Provider: jsengine.ProviderDoc{ID: spec.ID, BaseURL: spec.BaseURL},
		Model: jsengine.ModelDoc{
			UpstreamID: model.UpstreamName(), PublicName: model.ID,
			Kind: string(model.Kind), BaseURL: spec.BaseURL,
		},
		State: map[string]any{},
		Async: &jsengine.AsyncDoc{
			JobID: job.JobID, Status: protocol.JobStatus(job.Status),
			Attempt: job.Attempt, CallbackURL: r.cfg.CallbackBase,
		},
		Pricing: map[string]any{},
	}
	if snap := decodeJobSnapshot(job); snap != nil {
		jsengine.ApplySnapshot(doc, snap.Snapshot)
	}
	// The readonly projections describe the provider the task dials, so they
	// come from the live spec, not from the snapshot's copy of it.
	r.applyLiveDocs(doc, spec, model)
	if doc.Async == nil {
		doc.Async = &jsengine.AsyncDoc{}
	}
	doc.Async.JobID = job.JobID
	doc.Async.Status = protocol.JobStatus(job.Status)
	doc.Async.Attempt = job.Attempt
	doc.Async.Progress = ptrFloat(float64(job.Progress))
	doc.Async.Duration = ptrFloat(job.Duration)
	doc.Async.Size = job.Size
	doc.Async.URLs = resultURLs(job.Result)
	doc.Async.Error = jobError(job.Error)
	doc.Task = taskDoc(job, string(model.Kind))
	if pricing := r.pricingDoc(context.Background(), model); pricing != nil {
		doc.Pricing = pricing
	}
	return doc
}

// applyLiveDocs overwrites the readonly projections with the spec the task
// actually dials.
//
// ApplySnapshot restores ctx.model/ctx.provider from the frozen ctx so a hook
// sees the same identifiers on every call, and it is right about everything
// except baseUrl: that one ages. The task now sticks to the base URL recorded
// at creation (jobSpec), so the projections must carry that same value rather
// than the snapshot's copy, which stops matching as soon as an operator edits
// provider.base_url.
func (r *Runner) applyLiveDocs(doc *jsengine.CtxDoc, spec *provider.Spec, model provider.ModelSpec) {
	if spec == nil {
		return
	}
	doc.Provider = jsengine.ProviderDoc{
		ID: spec.ID, BaseURL: spec.BaseURL, Config: doc.Provider.Config,
	}
	doc.Model = jsengine.ModelDoc{
		UpstreamID: model.UpstreamName(), PublicName: model.ID,
		Kind: string(model.Kind), BaseURL: spec.BaseURL,
	}
}

// applyAuth was removed: runStep applies auth to the final call.

// parseAsyncJobSpec applies the declarative asyncJob rules.
func parseAsyncJobSpec(model provider.ModelSpec, parsed any) *jsengine.AsyncDoc {
	aj := model.AsyncJob
	if aj == nil {
		return &jsengine.AsyncDoc{Status: protocol.JobInProgress}
	}
	doc := &jsengine.AsyncDoc{Status: protocol.JobInProgress}
	if v, ok := lookup(parsed, aj.Poll.StatusPath); ok {
		if mapped, ok2 := aj.Poll.StatusMap[fmtString(v)]; ok2 {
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

// replaceJobID substitutes {jobId} in a poll path template.
func replaceJobID(tmpl, jobID string) string {
	return strings.ReplaceAll(tmpl, "{jobId}", jobID)
}

func fmtString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return toString(v)
}
