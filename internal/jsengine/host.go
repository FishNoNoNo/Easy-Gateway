package jsengine

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/grafana/sobek"
)

// host implements the gw.* API described in easy-gateway.d.ts.
type host struct {
	providerID string
	log        *slog.Logger
	traceID    string
}

func newHost(providerID string, log *slog.Logger) *host {
	return &host{providerID: providerID, log: log}
}

func (h *host) bind(rt *sobek.Runtime, s *Session) error {
	gw := rt.NewObject()

	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}

	must(gw.Set("log", func(call sobek.FunctionCall) sobek.Value {
		level := "info"
		if len(call.Arguments) > 0 {
			level = call.Arguments[0].String()
		}
		msg := ""
		if len(call.Arguments) > 1 {
			msg = call.Arguments[1].String()
		}
		fields := map[string]any{}
		if len(call.Arguments) > 2 && !sobek.IsUndefined(call.Arguments[2]) {
			if m, ok := call.Arguments[2].Export().(map[string]any); ok {
				fields = m
			}
		}
		fields["provider"] = h.providerID
		attrs := make([]any, 0, len(fields)*2)
		for k, v := range fields {
			attrs = append(attrs, k, v)
		}
		switch level {
		case "debug":
			h.log.Debug(msg, attrs...)
		case "warn":
			h.log.Warn(msg, attrs...)
		case "error":
			h.log.Error(msg, attrs...)
		default:
			h.log.Info(msg, attrs...)
		}
		return sobek.Undefined()
	}))

	must(gw.Set("uuid", func(sobek.FunctionCall) sobek.Value {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		b[6] = (b[6] & 0x0f) | 0x40
		b[8] = (b[8] & 0x3f) | 0x80
		return rt.ToValue(fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]))
	}))

	must(gw.Set("now", func(sobek.FunctionCall) sobek.Value {
		return rt.ToValue(time.Now().UnixMilli())
	}))

	must(gw.Set("random", func(sobek.FunctionCall) sobek.Value {
		var b [8]byte
		_, _ = rand.Read(b[:])
		var v uint64
		for _, x := range b {
			v = v<<8 | uint64(x)
		}
		return rt.ToValue(float64(v>>11) / float64(1<<53))
	}))

	must(gw.Set("sha256", func(call sobek.FunctionCall) sobek.Value {
		s := ""
		if len(call.Arguments) > 0 {
			s = call.Arguments[0].String()
		}
		sum := sha256.Sum256([]byte(s))
		return rt.ToValue(hex.EncodeToString(sum[:]))
	}))

	must(gw.Set("hmacSha256", func(call sobek.FunctionCall) sobek.Value {
		secret, msg := arg2(call)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(msg))
		return rt.ToValue(hex.EncodeToString(mac.Sum(nil)))
	}))

	must(gw.Set("hmacSha256Bytes", func(call sobek.FunctionCall) sobek.Value {
		secret, msg := arg2(call)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(msg))
		return rt.ToValue(mac.Sum(nil))
	}))

	b64 := rt.NewObject()
	must(b64.Set("encode", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			return rt.ToValue("")
		}
		switch v := call.Arguments[0].Export().(type) {
		case []byte:
			return rt.ToValue(base64.StdEncoding.EncodeToString(v))
		case string:
			return rt.ToValue(base64.StdEncoding.EncodeToString([]byte(v)))
		default:
			return rt.ToValue(base64.StdEncoding.EncodeToString([]byte(call.Arguments[0].String())))
		}
	}))
	must(b64.Set("decode", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			return rt.ToValue("")
		}
		b, err := base64.StdEncoding.DecodeString(call.Arguments[0].String())
		if err != nil {
			return rt.ToValue("")
		}
		return rt.ToValue(string(b))
	}))
	must(gw.Set("base64", b64))

	must(gw.Set("base64urlEncode", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			return rt.ToValue("")
		}
		var raw []byte
		switch v := call.Arguments[0].Export().(type) {
		case []byte:
			raw = v
		case string:
			raw = []byte(v)
		default:
			raw = []byte(call.Arguments[0].String())
		}
		return rt.ToValue(base64.RawURLEncoding.EncodeToString(raw))
	}))

	must(gw.Set("error", func(call sobek.FunctionCall) sobek.Value {
		code := "adapter_error"
		msg := ""
		if len(call.Arguments) > 0 {
			code = call.Arguments[0].String()
		}
		if len(call.Arguments) > 1 {
			msg = call.Arguments[1].String()
		}
		panic(rt.ToValue(map[string]any{"code": code, "message": msg}))
	}))

	return rt.Set("gw", gw)
}

func arg2(call sobek.FunctionCall) (string, string) {
	var a, b string
	if len(call.Arguments) > 0 {
		a = call.Arguments[0].String()
	}
	if len(call.Arguments) > 1 {
		b = call.Arguments[1].String()
	}
	return a, b
}

// CtxDoc is the JSON document handed to a JS session. It is a superset of the
// fields in Ctx from the .d.ts; hooks read and write it, and the engine reads
// back the parts it needs.
type CtxDoc struct {
	TraceID   string `json:"traceId"`
	Attempt   int    `json:"attempt"`
	Kind      string `json:"kind"`
	Stream    bool   `json:"stream"`
	RequestID string `json:"requestId"`
	UserID    string `json:"userId,omitempty"`
	// Stage is the one phase signal adapters get: create / sync / query /
	// poll / callback / settle.
	Stage string `json:"stage"`

	Key        KeyDoc            `json:"key"`
	Provider   ProviderDoc       `json:"provider"`
	Model      ModelDoc          `json:"model"`
	RawBody    string            `json:"rawBody"`
	RawHeaders map[string]string `json:"rawHeaders"`
	Pricing    map[string]any    `json:"pricing"`
	// ClientBody / ClientFormat are the client's own request bytes and wire
	// protocol. They are not exposed to adapters; they exist so the ctx can be
	// snapshotted with everything a same-format first call needs.
	ClientBody   string `json:"clientBody,omitempty"`
	ClientFormat string `json:"clientFormat,omitempty"`

	Request  RequestDoc     `json:"request"`
	Body     any            `json:"body"`
	State    map[string]any `json:"state"`
	Client   *ClientDoc     `json:"client,omitempty"`
	Task     *TaskDoc       `json:"task,omitempty"`
	Response *ResponseDoc   `json:"response,omitempty"`
	Webhook  *WebhookDoc    `json:"callback,omitempty"`
	Usage    map[string]any `json:"usage,omitempty"`
	Quote    map[string]any `json:"quote,omitempty"`
	Reserve  *ReserveDoc    `json:"reserve,omitempty"`
	Async    *AsyncDoc      `json:"async,omitempty"`
	Error    *ErrorDoc      `json:"error,omitempty"`
	Stop     bool           `json:"stop,omitempty"`
}

// KeyDoc is the key projection visible to JS.
type KeyDoc struct {
	ID     string         `json:"id"`
	Label  string         `json:"label"`
	Prefix string         `json:"prefix"`
	Config map[string]any `json:"config"`
	Secret string         `json:"secret,omitempty"`
}

// ProviderDoc is the provider projection.
type ProviderDoc struct {
	ID      string         `json:"id"`
	BaseURL string         `json:"baseUrl"`
	Config  map[string]any `json:"config"`
}

// ModelDoc is the model projection.
type ModelDoc struct {
	UpstreamID string `json:"upstreamId"`
	PublicName string `json:"publicName"`
	Kind       string `json:"kind"`
	BaseURL    string `json:"baseUrl"`
}

// ClientDoc is ctx.client: the request that started this call.
type ClientDoc struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Query   map[string]string `json:"query,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	// Format is the client's wire protocol: "openai", "anthropic" or
	// "responses". It is the shape the body arrived in, before any conversion.
	// Adapters that branch on client protocol read this instead of matching on
	// Path, which varies by entry point.
	Format string `json:"format,omitempty"`
}

// TaskDoc is ctx.task: the gateway's task object, projected from the job row.
type TaskDoc struct {
	ID         string      `json:"id"`
	Object     string      `json:"object"`
	PublicName string      `json:"model"`
	Status     string      `json:"status"`
	Progress   int         `json:"progress"`
	Duration   float64     `json:"duration"`
	Size       string      `json:"size,omitempty"`
	URLs       []string    `json:"result,omitempty"`
	CreatedAt  int64       `json:"createdAt"`
	FinishedAt *int64      `json:"finishedAt,omitempty"`
	Error      *AsyncError `json:"error,omitempty"`
}

// RequestDoc is ctx.request.
type RequestDoc struct {
	URL     string            `json:"url"`
	BaseURL string            `json:"baseUrl"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Query   map[string]string `json:"query"`
	Body    any               `json:"body"`
	// Format is the wire protocol Body is in: "openai", "anthropic" or
	// "responses". It is the endpoint's declared format, so the hook can tell
	// which shape it is editing without guessing from field names.
	Format string `json:"format,omitempty"`
}

// ResponseDoc is ctx.response, present on the response side.
type ResponseDoc struct {
	Status    int               `json:"status"`
	Headers   map[string]string `json:"headers"`
	JSON      any               `json:"json,omitempty"`
	Text      string            `json:"text,omitempty"`
	Canonical any               `json:"canonical,omitempty"`
}

// WebhookDoc is ctx.callback, present only while onUpstreamCallback runs.
type WebhookDoc struct {
	// Body is the parsed JSON body; nil when the callback was not JSON.
	Body any `json:"body,omitempty"`
	// Text is the raw body.
	Text string `json:"text,omitempty"`
	// Headers are the callback request headers.
	Headers map[string]string `json:"headers,omitempty"`
	// Query are the callback query parameters.
	Query map[string]string `json:"query,omitempty"`
	// Rest is the path captured by /webhook/:token/*rest, with the leading
	// slash stripped; empty when the callback URL had no suffix.
	Rest string `json:"rest,omitempty"`
}

// ReserveDoc is ctx.reserve.
type ReserveDoc struct {
	Micros int64  `json:"micros"`
	Reason string `json:"reason,omitempty"`
	// Currency the reservation is written in; empty or "USD" means micro-USD.
	// Like a quote, Go converts it with the fx rate before holding quota.
	Currency string `json:"currency,omitempty"`
}

// AsyncDoc is ctx.async. Status is typed so callers can ask it whether the
// job reached a terminal state.
type AsyncDoc struct {
	// Enabled is the explicit "this request is async" signal. It comes from the
	// model's async flag or from a hook setting it during beforeRequest, and
	// decides whether beforeCreate runs. afterCreate may also set it.
	Enabled        bool               `json:"enabled,omitempty"`
	JobID          string             `json:"jobId,omitempty"`
	Status         protocol.JobStatus `json:"status,omitempty"`
	Progress       *float64           `json:"progress,omitempty"`
	URLs           []string           `json:"urls,omitempty"`
	Duration       *float64           `json:"duration,omitempty"`
	Size           string             `json:"size,omitempty"`
	Error          *AsyncError        `json:"error,omitempty"`
	CallbackURL    string             `json:"callbackUrl,omitempty"`
	Attempt        int                `json:"attempt,omitempty"`
	PreviousStatus string             `json:"previousStatus,omitempty"`
	// NeedsContent is the adapter's own marker: the upstream answer is not the
	// final artifact, and the adapter will fetch it from the upstream's content
	// endpoint on a later call. Go does not act on it; it is carried through the
	// ctx so adapter code can branch on it.
	NeedsContent bool `json:"needsContent,omitempty"`
	// Settle asks Go to price the task now, even without a terminal status.
	// A terminal status settles anyway; this is for adapters whose upstream
	// finishes without one.
	Settle bool `json:"settle,omitempty"`
}

// AsyncError is a poll error reported by an adapter.
type AsyncError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// ErrorDoc is ctx.error.
type ErrorDoc struct {
	Status  int    `json:"status,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// InitSession serialises the ctx document into the session.
func InitSession(s *Session, doc *CtxDoc) error {
	if doc.State == nil {
		doc.State = map[string]any{}
	}
	if doc.Pricing == nil {
		// Always present so adapters can read ctx.pricing without a guard.
		doc.Pricing = map[string]any{}
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return s.initJSON(b)
}

// ReadBack exports the ctx after hooks ran and returns the parts of interest.
type ReadBack struct {
	Request  *RequestDoc
	Body     any
	State    map[string]any
	Usage    map[string]any
	Quote    map[string]any
	Reserve  *ReserveDoc
	Async    *AsyncDoc
	Error    *ErrorDoc
	Stop     bool
	Client   *ClientDoc
	Task     *TaskDoc
	Response *ResponseDoc
	Webhook  *WebhookDoc
}

// Snapshot is the ctx persisted with an async job. Key.Secret and Response are
// not part of it.
type Snapshot struct {
	Kind       string            `json:"kind"`
	Stage      string            `json:"stage,omitempty"`
	UserID     string            `json:"userId,omitempty"`
	Body       any               `json:"body,omitempty"`
	State      map[string]any    `json:"state,omitempty"`
	Async      *AsyncDoc         `json:"async,omitempty"`
	Pricing    map[string]any    `json:"pricing,omitempty"`
	RawBody    string            `json:"rawBody,omitempty"`
	RawHeaders map[string]string `json:"rawHeaders,omitempty"`
	// ClientBody is the request in the client's own wire format, kept so an
	// endpoint that speaks that format can be sent it verbatim on the first
	// call. Empty when the client already spoke the canonical shape.
	ClientBody   string         `json:"clientBody,omitempty"`
	ClientFormat string         `json:"clientFormat,omitempty"`
	Reserve      *ReserveDoc    `json:"reserve,omitempty"`
	Usage        map[string]any `json:"usage,omitempty"`
	Quote        map[string]any `json:"quote,omitempty"`
	// Model and Provider are the readonly projections hooks read. They are
	// persisted so a session rebuilt from this snapshot (poll, webhook,
	// terminal pricing) still sees ctx.model.upstreamId and friends.
	Model    *ModelDoc    `json:"model,omitempty"`
	Provider *ProviderDoc `json:"provider,omitempty"`
	// Client is the public request that created the task. It is persisted so
	// poll and terminal rendering all know which client call they are
	// answering.
	Client *ClientDoc `json:"client,omitempty"`
}

// CaptureSnapshot exports the live ctx as a job snapshot. The caller stores it
// with the task, so whatever a hook wrote survives to the next call.
func CaptureSnapshot(s *Session) (*Snapshot, error) {
	raw, err := s.CtxJSON()
	if err != nil {
		return nil, err
	}
	var doc CtxDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	doc.Key.Secret = ""
	doc.Response = nil
	return &Snapshot{
		Kind: doc.Kind, Stage: doc.Stage, UserID: doc.UserID, Body: doc.Body, State: doc.State,
		Async: doc.Async, Pricing: doc.Pricing, RawBody: doc.RawBody,
		RawHeaders: doc.RawHeaders, Reserve: doc.Reserve, Client: doc.Client,
		ClientBody: doc.ClientBody, ClientFormat: doc.ClientFormat,
		Usage: doc.Usage, Quote: doc.Quote,
		Model: &doc.Model, Provider: &doc.Provider,
	}, nil
}

// ApplySnapshot fills the persistent parts of a ctx document from a snapshot.
func ApplySnapshot(doc *CtxDoc, s *Snapshot) {
	if s == nil {
		return
	}
	if s.Kind != "" {
		doc.Kind = s.Kind
	}
	if s.Stage != "" {
		doc.Stage = s.Stage
	}
	if s.UserID != "" {
		doc.UserID = s.UserID
	}
	doc.Body = s.Body
	if s.State != nil {
		doc.State = s.State
	}
	doc.Async = s.Async
	if s.Pricing != nil {
		doc.Pricing = s.Pricing
	}
	doc.RawBody = s.RawBody
	doc.RawHeaders = s.RawHeaders
	doc.Reserve = s.Reserve
	doc.Client = s.Client
	if s.Model != nil {
		doc.Model = *s.Model
	}
	if s.Provider != nil {
		doc.Provider = *s.Provider
	}
}

// ReadCtx exports and decodes the live ctx.
func ReadCtx(s *Session) (*ReadBack, error) {
	raw, err := s.CtxJSON()
	if err != nil {
		return nil, err
	}
	var doc struct {
		Request  *RequestDoc    `json:"request"`
		Body     any            `json:"body"`
		State    map[string]any `json:"state"`
		Usage    map[string]any `json:"usage"`
		Quote    map[string]any `json:"quote"`
		Reserve  *ReserveDoc    `json:"reserve"`
		Async    *AsyncDoc      `json:"async"`
		Error    *ErrorDoc      `json:"error"`
		Stop     bool           `json:"stop"`
		Client   *ClientDoc     `json:"client"`
		Task     *TaskDoc       `json:"task"`
		Response *ResponseDoc   `json:"response"`
		Webhook  *WebhookDoc    `json:"callback"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return &ReadBack{
		Request: doc.Request, Body: doc.Body, State: doc.State, Usage: doc.Usage,
		Quote: doc.Quote, Reserve: doc.Reserve, Async: doc.Async,
		Error: doc.Error, Stop: doc.Stop, Client: doc.Client,
		Task: doc.Task, Response: doc.Response,
		Webhook: doc.Webhook,
	}, nil
}

// ApplyOutbound merges an OutboundRequest return value into the request doc;
// return values win over in-place ctx mutations.
func ApplyOutbound(req *RequestDoc, ret any, baseURL string) {
	if ret == nil {
		return
	}
	m, ok := ret.(map[string]any)
	if !ok {
		return
	}
	if v, ok := str(m, "url"); ok {
		req.URL = v
	} else if p, ok := str(m, "path"); ok {
		req.URL = baseURL + p
	}
	if v, ok := str(m, "method"); ok {
		req.Method = v
	}
	if hm, ok := m["headers"].(map[string]any); ok {
		if req.Headers == nil {
			req.Headers = map[string]string{}
		}
		for k, vv := range hm {
			req.Headers[k] = fmt.Sprint(vv)
		}
	}
	if qm, ok := m["query"].(map[string]any); ok {
		if req.Query == nil {
			req.Query = map[string]string{}
		}
		for k, vv := range qm {
			req.Query[k] = fmt.Sprint(vv)
		}
	}
	if b, ok := m["body"]; ok {
		req.Body = b
	}
}

func str(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok && s != ""
}

// ApplyAsync merges a stage hook's return value into ctx.async. Hooks may write
// ctx.async in place, return an object, or both; return values win.
func ApplyAsync(a *AsyncDoc, ret any) {
	m, ok := ret.(map[string]any)
	if !ok {
		return
	}
	if v, ok := m["enabled"].(bool); ok {
		a.Enabled = v
	}
	if v, ok := str(m, "jobId"); ok {
		a.JobID = v
	}
	if v, ok := str(m, "status"); ok {
		a.Status = protocol.JobStatus(v)
	}
	if v, ok := num(m["progress"]); ok {
		a.Progress = &v
	}
	if v, ok := num(m["duration"]); ok {
		a.Duration = &v
	}
	if v, ok := str(m, "size"); ok {
		a.Size = v
	}
	if v, ok := m["urls"].([]any); ok {
		a.URLs = a.URLs[:0]
		for _, u := range v {
			if s, ok := u.(string); ok && s != "" {
				a.URLs = append(a.URLs, s)
			}
		}
	}
	if em, ok := m["error"].(map[string]any); ok {
		e := &AsyncError{}
		if v, ok := str(em, "code"); ok {
			e.Code = v
		}
		if v, ok := str(em, "message"); ok {
			e.Message = v
		}
		a.Error = e
	}
	if v, ok := m["needsContent"].(bool); ok {
		a.NeedsContent = v
	}
	if v, ok := m["settle"].(bool); ok {
		a.Settle = v
	}
}

// SettleQuote is the price an adapter's beforeSettle asked for. Micros is
// written in Currency; empty or "USD" means micro-USD.
type SettleQuote struct {
	Micros   int64  `json:"micros"`
	Currency string `json:"currency,omitempty"`
}

// QuoteOf reads a { micros, currency } map.
func QuoteOf(m map[string]any) *SettleQuote {
	if m == nil {
		return nil
	}
	v, ok := num(m["micros"])
	if !ok {
		return nil
	}
	q := &SettleQuote{Micros: int64(v)}
	if c, ok := m["currency"].(string); ok {
		q.Currency = c
	}
	return q
}

func num(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// HookErrorToProtocol converts a variant map (from a hook return) to an error.
func HookErrorToProtocol(e *ErrorDoc) *protocol.GatewayError {
	if e == nil || (e.Code == "" && e.Message == "") {
		return nil
	}
	status := e.Status
	if status == 0 {
		status = 502
	}
	ge := protocol.NewError(protocol.ClassUpstream, orString(e.Code, "upstream_error"), e.Message)
	ge.WithStatus(status)
	return ge
}
