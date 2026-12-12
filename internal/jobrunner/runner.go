// Package jobrunner owns async task lifecycle: the client-facing create call,
// the worker's upstream calls, polling, upstream callbacks, rendering and
// settlement.
//
// Every upstream call runs the same seven-hook contract (see jsengine); the
// stage in ctx.stage tells the adapter where it is:
//
//	create   worker sends the first upstream call of a task
//	poll     worker polls an existing task
//	query    a client read is answered from the task table
//	callback an upstream called the gateway back
//	settle   the task is priced
package jobrunner

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/auth"
	"github.com/easy-gateway/easy-gateway/internal/billing"
	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/retry"
	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// Config holds runner dependencies.
type Config struct {
	Store        *store.Store
	Registry     *provider.Registry
	Keys         *keypool.Selector
	Breaker      *retry.Breaker
	Billing      *billing.Service
	Auth         *auth.Applier
	HTTP         *http.Client
	Log          *slog.Logger
	InstanceID   string
	Workers      int
	LeaseTTL     time.Duration
	AllowPrivate bool
	Heartbeat    time.Duration
	CallbackBase string
	// WebhookSecret verifies upstream callback signatures declared by an
	// adapter. Nil disables verification.
	WebhookSecret *secure.HMAC
}

// Runner polls jobs.
type Runner struct {
	cfg Config
}

// New builds a Runner.
func New(cfg Config) *Runner {
	if cfg.Workers <= 0 {
		cfg.Workers = 8
	}
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = 5 * time.Minute
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 30 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Runner{cfg: cfg}
}

// Run polls jobs until ctx is cancelled.
//
// One loop claims; a bounded goroutine pool runs the polls.
func (r *Runner) Run(ctx context.Context) {
	slots := make(chan struct{}, r.cfg.Workers)
	var wg sync.WaitGroup
	defer wg.Wait()

	// The claim tick bounds how long a due poll can wait.
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// A shutdown tick can win over ctx.Done().
			if ctx.Err() != nil {
				return
			}
			free := r.cfg.Workers - len(slots)
			if free <= 0 {
				continue
			}
			jobs, err := r.cfg.Store.ClaimJobs(ctx, r.cfg.InstanceID, free, r.cfg.LeaseTTL)
			if err != nil {
				// A cancelled context during claim is a normal shutdown.
				if ctx.Err() != nil || errors.Is(err, context.Canceled) {
					return
				}
				r.cfg.Log.Warn("claim jobs", "err", err)
				continue
			}
			for _, job := range jobs {
				slots <- struct{}{}
				wg.Add(1)
				go func(job *store.AsyncJob) {
					defer wg.Done()
					defer func() { <-slots }()
					r.pollOne(ctx, job)
				}(job)
			}
		}
	}
}

// pollOne performs one worker step for one job and updates its state.
func (r *Runner) pollOne(parent context.Context, job *store.AsyncJob) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()

	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok {
		r.terminate(ctx, job, protocol.JobFailed, "provider_gone", "provider no longer loaded", nil)
		return
	}
	spec := r.jobSpec(ctx, lp, job)
	model, found := findModel(spec, job.ModelID)
	if !found {
		r.terminate(ctx, job, protocol.JobFailed, "model_gone", "model no longer declared", nil)
		return
	}

	// A task that outlives its declared budget is expired and refunded rather
	// than polled forever.
	if d := asyncTimeout(spec, model); d > 0 && time.Since(job.CreatedAt) > d {
		r.terminate(ctx, job, protocol.JobExpired, "task_timeout",
			"task exceeded its declared timeout", nil)
		return
	}

	key, ok := r.keyFor(ctx, job)
	if !ok {
		r.requeue(ctx, job, 30*time.Second)
		return
	}

	// Heartbeat while the upstream call runs. It holds both leases the task
	// depends on: the job row, so no other instance claims it mid-call, and the
	// provider key's concurrency slot, which was taken at creation and would
	// otherwise lapse on its TTL while a long task is still using the key.
	hbCtx, stopHB := context.WithCancel(ctx)
	go r.heartbeat(hbCtx, job)
	defer stopHB()

	// A job without an upstream id has not sent its first request yet: the
	// worker sends it now (the client already received a queued task).
	if job.JobID == "" {
		r.runCreate(ctx, lp, spec, model, job, key)
		return
	}
	r.runPoll(ctx, lp, spec, model, job, key)
}

// terminate ends a task with an error. raw is the upstream body exactly as it
// arrived (nil when there was no upstream answer); it is carried on the job so
// the request record can keep it, and is never rendered to a client.
func (r *Runner) terminate(ctx context.Context, job *store.AsyncJob, status protocol.JobStatus, code, msg string, raw []byte) {
	job.Status = string(status)
	job.Error, _ = json.Marshal(map[string]string{
		"code": code, "message": msg, "body": protocol.RecordBody(raw),
	})
	r.settleTerminal(ctx, job, nil, provider.ModelSpec{}, nil)
}

func (r *Runner) requeue(ctx context.Context, job *store.AsyncJob, d time.Duration) {
	job.NextPollAt = time.Now().Add(d)
	job.LeaseOwner = ""
	job.LeaseExpiresAt = nil
	_ = r.cfg.Store.UpdateJobProgress(ctx, job)
}

func (r *Runner) nextInterval(job *store.AsyncJob, spec *provider.Spec) time.Duration {
	return r.intervalAfter(spec, job.Attempt)
}

// intervalAfter is the backoff for poll number attempt (1 = first poll).
func (r *Runner) intervalAfter(spec *provider.Spec, attempt int) time.Duration {
	base := 3 * time.Second
	max := 15 * time.Second
	if spec != nil && spec.AsyncDefaults != nil {
		if spec.AsyncDefaults.IntervalMs > 0 {
			base = time.Duration(spec.AsyncDefaults.IntervalMs) * time.Millisecond
		}
		if spec.AsyncDefaults.MaxIntervalMs > 0 {
			max = time.Duration(spec.AsyncDefaults.MaxIntervalMs) * time.Millisecond
		}
	}
	d := base
	for i := 0; i < attempt && i < 8; i++ {
		d *= 2
		if d >= max {
			return max
		}
	}
	return d
}

// heartbeat keeps both leases the task depends on alive: the job row, so no
// other instance claims it mid-call, and the provider key's concurrency slot,
// which was taken at creation and would otherwise lapse on its TTL while the
// task is still using the key.
//
// It renews once before waiting for the first tick. The key slot outlives any
// single poll (many polls per task), so renewing only on a tick would let it
// lapse between them; renewing on entry means every claim refreshes it.
func (r *Runner) heartbeat(ctx context.Context, job *store.AsyncJob) {
	r.renewLeases(ctx, job)
	t := time.NewTicker(r.cfg.Heartbeat)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.renewLeases(ctx, job)
		}
	}
}

func (r *Runner) renewLeases(ctx context.Context, job *store.AsyncJob) {
	_ = r.cfg.Store.RenewJobLease(ctx, job.ID, r.cfg.InstanceID, r.cfg.LeaseTTL)
	if job.ProviderKeyID == "" || r.cfg.Keys == nil {
		return
	}
	// The slot belongs to the instance that created the task, which may not be
	// this one; renew it under the recorded owner.
	if err := r.cfg.Keys.RenewLease(ctx, job.ProviderKeyID, job.KeyLeaseOwner); err != nil {
		r.cfg.Log.Warn("renew key lease", "job", job.ID, "err", err)
	}
}

func (r *Runner) keyFor(ctx context.Context, job *store.AsyncJob) (*keypool.Key, bool) {
	if r.cfg.Keys == nil {
		return nil, true
	}
	keys := r.cfg.Keys.KeysFor(job.ProviderID)
	for _, k := range keys {
		if k.ID == job.ProviderKeyID {
			return k, true
		}
	}
	return nil, false
}

func acquire(lp *provider.LoadedProvider) (*jsengine.Session, error) {
	p, ok := lp.Pool.(*jsengine.Pool)
	if !ok || p == nil {
		return nil, protocol.NewError(protocol.ClassGateway, "js_pool_unavailable", "JS pool not initialised")
	}
	return p.Acquire(context.Background(), 100*time.Millisecond)
}

// providerSpec resolves the spec a provider instance dials through, with the
// operator's base_url override applied.
func (r *Runner) providerSpec(ctx context.Context, lp *provider.LoadedProvider, providerID string) *provider.Spec {
	if lp == nil || lp.Spec == nil {
		return nil
	}
	spec := lp.Spec
	if r.cfg.Store == nil || providerID == "" {
		return spec
	}
	p, err := r.cfg.Store.GetProvider(ctx, providerID)
	if err != nil || p.BaseURL == "" {
		return spec
	}
	overridden := *spec
	overridden.BaseURL = p.BaseURL
	return &overridden
}

// jobSpec resolves the spec a task dials through. It is providerSpec pinned to
// the base URL recorded when the task was created.
//
// A task sticks to the host it started on. Moving it mid-flight — by an
// operator editing provider.base_url, or by a peer instance resolving a
// different row — would send the follow-up calls of one task to a second host
// that has never heard of its upstream id. The frozen ctx already hands hooks
// that base URL as ctx.model.baseUrl, so this also keeps what the adapter sees
// and what the gateway dials in agreement.
func (r *Runner) jobSpec(ctx context.Context, lp *provider.LoadedProvider, job *store.AsyncJob) *provider.Spec {
	spec := r.providerSpec(ctx, lp, job.ProviderID)
	if spec == nil {
		return nil
	}
	snap := decodeJobSnapshot(job)
	if snap == nil || snap.BaseURL == "" {
		// Tasks created before the base URL was part of the snapshot keep
		// following the live row.
		return spec
	}
	overridden := *spec
	overridden.BaseURL = snap.BaseURL
	return &overridden
}

func findModel(spec *provider.Spec, id string) (provider.ModelSpec, bool) {
	for _, m := range spec.Models {
		if m.ID == id {
			return m, true
		}
	}
	return provider.ModelSpec{}, false
}

func joinURL(base, path string) string {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}

func lookup(doc any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}
	cur := doc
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

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	// sobek exports an integral JS number as int64, so an adapter's
	// `{ duration: 3 }` arrives as int64, not float64.
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// mergeUsage folds adapter-reported usage into u.
func mergeUsage(u *protocol.Usage, m map[string]any) {
	if v, ok := toFloat(m["duration"]); ok {
		u.Duration = v
	}
	if v, ok := toFloat(m["images"]); ok {
		u.Images = int64(v)
	}
	if s, ok := m["size"].(string); ok {
		u.ImageSize = s
	}
	if v, ok := toFloat(m["input"]); ok {
		u.Input = int64(v)
	}
	if v, ok := toFloat(m["output"]); ok {
		u.Output = int64(v)
	}
	if v, ok := toFloat(m["cached"]); ok {
		u.Cached = int64(v)
	}
	if v, ok := toFloat(m["cacheWrite"]); ok {
		u.CacheWrite = int64(v)
	}
	if v, ok := toFloat(m["reasoning"]); ok {
		u.Reasoning = int64(v)
	}
	if v, ok := toFloat(m["chars"]); ok {
		u.Chars = int64(v)
	}
}

func derefFloat(p *float64, d float64) float64 {
	if p == nil {
		return d
	}
	return *p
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

// jobSnapshot is the ctx frozen at create time, plus what the worker needs to
// rebuild the first upstream call without the client's request. It is
// rewritten after every worker call, so hook-written ctx state survives.
type jobSnapshot struct {
	*jsengine.Snapshot
	Endpoint string `json:"endpoint,omitempty"`
	// BaseURL is the provider base URL the client call resolved (operator
	// overrides included); the worker may be on another instance.
	BaseURL string `json:"baseUrl,omitempty"`
}

func decodeJobSnapshot(job *store.AsyncJob) *jobSnapshot {
	if len(job.CtxSnapshot) == 0 {
		return nil
	}
	var s jobSnapshot
	if err := json.Unmarshal(job.CtxSnapshot, &s); err != nil {
		return nil
	}
	return &s
}

func encodeJobSnapshot(s *jobSnapshot) json.RawMessage {
	if s == nil {
		return nil
	}
	b, _ := json.Marshal(s)
	return b
}

// carryForward freezes the adapter ctx back into the task's snapshot after a
// worker call, so whatever a hook wrote — ctx.state, ctx.async markers like
// needsContent, counters — is still there on the next poll, on any instance.
//
// The row itself is written by the caller's normal UpdateJobProgress /
// FinishJob; this only replaces the snapshot payload they carry.
func (r *Runner) carryForward(job *store.AsyncJob, frozen *jsengine.Snapshot) {
	if frozen == nil {
		return
	}
	prev := decodeJobSnapshot(job)
	next := &jobSnapshot{Snapshot: frozen}
	if prev != nil {
		// A worker call has no client request; keep the create-time one, which
		// the render hooks still read as ctx.client.
		frozen.Client = prev.Client
		next.Endpoint = prev.Endpoint
		next.BaseURL = prev.BaseURL
	}
	frozen.Stage = jsengine.StagePoll
	job.CtxSnapshot = encodeJobSnapshot(next)
}

// usageOf reads the runtime usage a worker stored with the task result.
func usageOf(raw json.RawMessage) *protocol.Usage {
	if len(raw) == 0 {
		return nil
	}
	var r struct {
		Usage *protocol.Usage `json:"usage"`
	}
	if json.Unmarshal(raw, &r) != nil || r.Usage == nil {
		return nil
	}
	return r.Usage
}

func resultURLs(raw json.RawMessage) []string {
	var r struct {
		URLs []string `json:"urls"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.URLs
}

func jobError(raw json.RawMessage) *jsengine.AsyncError {
	if len(raw) == 0 {
		return nil
	}
	var e jsengine.AsyncError
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil
	}
	if e.Code == "" && e.Message == "" {
		return nil
	}
	return &e
}

// asyncTimeout resolves the task deadline: the model's poll timeout wins over
// the provider default. Zero means no deadline.
func asyncTimeout(spec *provider.Spec, model provider.ModelSpec) time.Duration {
	if model.AsyncJob != nil && model.AsyncJob.Poll.TimeoutMs > 0 {
		return time.Duration(model.AsyncJob.Poll.TimeoutMs) * time.Millisecond
	}
	if spec != nil && spec.AsyncDefaults != nil && spec.AsyncDefaults.TimeoutMs > 0 {
		return time.Duration(spec.AsyncDefaults.TimeoutMs) * time.Millisecond
	}
	return 0
}

// imageCount is the number of artifacts a job produced; image billing is per
// image, video billing per second.
func imageCount(job *store.AsyncJob) int64 {
	if n := len(resultURLs(job.Result)); n > 0 {
		return int64(n)
	}
	return 1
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

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func ptrFloat(v float64) *float64 { return &v }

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

// CallbackURL assembles a callback address; the gateway job id is the path
// token. Adapters may append a suffix, captured as ctx.callback.rest.
func CallbackURL(base, jobID string) string {
	if base == "" || jobID == "" {
		return ""
	}
	return base + "/webhook/" + url.PathEscape(jobID)
}

func (r *Runner) callbackURL(jobID string) string {
	return CallbackURL(r.cfg.CallbackBase, jobID)
}

func newID() string { return NewID() }

// endpointFor resolves the endpoint a task uses by its stable name.
func endpointFor(name string, model provider.ModelSpec) provider.Endpoint {
	eps := model.EffectiveEndpoints()
	for _, ep := range eps {
		if ep.NameOrDefault() == name {
			return ep
		}
	}
	if len(eps) > 0 {
		return eps[0]
	}
	return provider.Endpoint{}
}

// taskObject is the canonical `object` discriminator. An empty kind falls back
// to "task".
func taskObject(kind string) string {
	if kind == "" {
		return "task"
	}
	return kind
}

// taskDoc projects the stored job into ctx.task.
func taskDoc(job *store.AsyncJob, kind string) *jsengine.TaskDoc {
	t := &jsengine.TaskDoc{
		ID: job.ID, Object: taskObject(kind), PublicName: job.PublicModel,
		Status: job.Status, Progress: job.Progress, Duration: job.Duration,
		Size: job.Size, URLs: resultURLs(job.Result), Error: jobError(job.Error),
	}
	if !job.CreatedAt.IsZero() {
		t.CreatedAt = job.CreatedAt.Unix()
	}
	if job.FinishedAt != nil {
		v := job.FinishedAt.Unix()
		t.FinishedAt = &v
	}
	return t
}

// jobKind is the task's kind, taken from the ctx snapshot.
func (r *Runner) jobKind(job *store.AsyncJob) string {
	if s := decodeJobSnapshot(job); s != nil && s.Kind != "" {
		return s.Kind
	}
	lp, ok := r.cfg.Registry.Get(job.PluginID)
	if !ok || lp.Spec == nil {
		return ""
	}
	model, found := findModel(lp.Spec, job.ModelID)
	if !found {
		return ""
	}
	return string(model.Kind)
}

// KindOf is the task's kind, for the ingress layer to keep one collection's
// routes from reading another's tasks.
func (r *Runner) KindOf(job *store.AsyncJob) string { return r.jobKind(job) }

// upstreamResponseOf returns the upstream answer stored with a synchronous
// task, mounted as ctx.response when the row is rendered.
func upstreamResponseOf(raw json.RawMessage) *jsengine.ResponseDoc {
	if len(raw) == 0 {
		return nil
	}
	var r struct {
		Response *jsengine.ResponseDoc `json:"response"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	return r.Response
}
