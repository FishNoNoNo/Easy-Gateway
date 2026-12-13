// Package provider parses and validates adapter specs emitted by JS files and
// maintains an atomically replaceable registry of loaded providers. Field names
// mirror examples/providers/easy-gateway.d.ts.
package provider

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

// AuthSpec is the declarative authentication description.
type AuthSpec struct {
	Type     string `json:"type"`
	Header   string `json:"header,omitempty"`
	Name     string `json:"name,omitempty"`
	Template string `json:"template,omitempty"`
	User     string `json:"user,omitempty"`
	TokenURL string `json:"tokenUrl,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Audience string `json:"audience,omitempty"`
	Region   string `json:"region,omitempty"`
	Service  string `json:"service,omitempty"`
}

// Caps describes model capabilities.
type Caps struct {
	Stream         bool `json:"stream,omitempty"`
	Tools          bool `json:"tools,omitempty"`
	Vision         bool `json:"vision,omitempty"`
	AudioIn        bool `json:"audioIn,omitempty"`
	AudioOut       bool `json:"audioOut,omitempty"`
	JSON           bool `json:"json,omitempty"`
	Reasoning      bool `json:"reasoning,omitempty"`
	MultipleImages bool `json:"multipleImages,omitempty"`
	Files          bool `json:"files,omitempty"`
}

// Limits are context/output limits.
type Limits struct {
	Context   int64 `json:"context,omitempty"`
	MaxOutput int64 `json:"maxOutput,omitempty"`
}

// Pricing is the adapter-declared price, in the declared currency, per unit.
type Pricing struct {
	Currency           string             `json:"currency,omitempty"`
	InputPerMTok       *float64           `json:"inputPerMTok,omitempty"`
	OutputPerMTok      *float64           `json:"outputPerMTok,omitempty"`
	CachedInputPerMTok *float64           `json:"cachedInputPerMTok,omitempty"`
	CacheWritePerMTok  *float64           `json:"cacheWritePerMTok,omitempty"`
	ReasoningPerMTok   *float64           `json:"reasoningPerMTok,omitempty"`
	PerImage           map[string]float64 `json:"perImage,omitempty"`
	PerSecond          *float64           `json:"perSecond,omitempty"`
	PerChar            *float64           `json:"perChar,omitempty"`
	PerRequest         *float64           `json:"perRequest,omitempty"`
	PerUnit            *PerUnit           `json:"perUnit,omitempty"`
	RefundOnFailure    *bool              `json:"refundOnFailure,omitempty"`
}

// PerUnit is a custom usage dimension.
type PerUnit struct {
	Name       string  `json:"name"`
	Price      float64 `json:"price"`
	UsageField string  `json:"usageField"`
}

// UsagePath declares where usage lives in an upstream response.
type UsagePath struct {
	Input         string            `json:"input,omitempty"`
	Output        string            `json:"output,omitempty"`
	Cached        string            `json:"cached,omitempty"`
	CacheWrite    string            `json:"cacheWrite,omitempty"`
	Reasoning     string            `json:"reasoning,omitempty"`
	AudioDuration string            `json:"audioDuration,omitempty"`
	Chars         string            `json:"chars,omitempty"`
	Images        string            `json:"images,omitempty"`
	StreamEvent   string            `json:"streamEvent,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
}

// RequestRules adjust the upstream body. Interface satisfaction is checked by
// the endpoint package so it can apply them to either a decoded map or raw
// bytes.
type RequestRules struct {
	ModelField string         `json:"modelField,omitempty"`
	Defaults   map[string]any `json:"defaults,omitempty"`
	Remove     []string       `json:"remove,omitempty"`
}

// IsEmpty reports whether the rules change nothing.
func (r RequestRules) IsEmpty() bool {
	return r.ModelField == "" && len(r.Defaults) == 0 && len(r.Remove) == 0
}

// BusinessError declares how to detect an HTTP-200 business failure.
type BusinessError struct {
	CodePath    string `json:"codePath"`
	OKValues    []any  `json:"okValues"`
	MessagePath string `json:"messagePath,omitempty"`
}

// Endpoint is one protocol + path pair. Multiple endpoints form a failover
// chain inside a single model.
type Endpoint struct {
	Format         string            `json:"format,omitempty"`
	Path           string            `json:"path"`
	Method         string            `json:"method,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	Request        *RequestRules     `json:"request,omitempty"`
	StreamFormat   string            `json:"streamFormat,omitempty"`
	StreamUsage    *bool             `json:"streamUsage,omitempty"`
	Multipart      *bool             `json:"multipart,omitempty"`
	BinaryResponse *bool             `json:"binaryResponse,omitempty"`
	ImageResponse  string            `json:"imageResponse,omitempty"`
	Usage          *UsagePath        `json:"usage,omitempty"`
	Name           string            `json:"name,omitempty"`
}

// FormatOrDefault resolves the wire format. An omitted format means openai
// byte passthrough, which is the only conversion non-chat kinds ever need;
// anthropic is an explicit opt-in for chat models.
func (e Endpoint) FormatOrDefault() string {
	if e.Format == "" {
		return "openai"
	}
	return e.Format
}

// NameOrDefault returns a stable identifier for logs and breakers.
func (e Endpoint) NameOrDefault() string {
	if e.Name != "" {
		return e.Name
	}
	return e.FormatOrDefault() + ":" + e.Path
}

// AsyncJobSpec is the declarative async task description.
type AsyncJobSpec struct {
	Create struct {
		Path          string `json:"path"`
		ResultPath    string `json:"resultPath"`
		StatusPath    string `json:"statusPath,omitempty"`
		ProgressPath  string `json:"progressPath,omitempty"`
		InitialStatus string `json:"initialStatus"`
	} `json:"create"`
	Poll struct {
		PathTemplate string            `json:"pathTemplate"`
		StatusPath   string            `json:"statusPath"`
		ProgressPath string            `json:"progressPath,omitempty"`
		ResultPath   string            `json:"resultPath,omitempty"`
		DurationPath string            `json:"durationPath,omitempty"`
		ErrorPath    string            `json:"errorPath,omitempty"`
		IntervalMs   int               `json:"intervalMs,omitempty"`
		TimeoutMs    int               `json:"timeoutMs,omitempty"`
		StatusMap    map[string]string `json:"statusMap"`
	} `json:"poll"`
	Webhook *AsyncWebhookSpec `json:"webhook,omitempty"`
}

// AsyncWebhookSpec declares webhook parsing. A declared Header is required on
// every callback and carries an HMAC-SHA256 signature over the raw body.
type AsyncWebhookSpec struct {
	Header string `json:"header,omitempty"`
	// Encoding is the signature encoding: "hex" (default) or "base64".
	Encoding string `json:"encoding,omitempty"`
	// Prefix, when set, is stripped from the header value before comparing, e.g.
	// "sha256=" for GitHub-style headers.
	Prefix string `json:"prefix,omitempty"`
}

// ModelSpec is one model declared by an adapter.
type ModelSpec struct {
	ID             string            `json:"id"`
	UpstreamID     string            `json:"upstreamId,omitempty"`
	Kind           protocol.Kind     `json:"kind"`
	Endpoints      []Endpoint        `json:"endpoints,omitempty"`
	Caps           *Caps             `json:"caps,omitempty"`
	Limits         *Limits           `json:"limits,omitempty"`
	Pricing        *Pricing          `json:"pricing,omitempty"`
	Usage          *UsagePath        `json:"usage,omitempty"`
	Request        *RequestRules     `json:"request,omitempty"`
	BusinessError  *BusinessError    `json:"businessError,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	StreamUsage    *bool             `json:"streamUsage,omitempty"`
	Multipart      *bool             `json:"multipart,omitempty"`
	BinaryResponse *bool             `json:"binaryResponse,omitempty"`
	ImageResponse  string            `json:"imageResponse,omitempty"`
	AsyncJob       *AsyncJobSpec     `json:"asyncJob,omitempty"`
}

// UpstreamName returns the model name sent to the upstream.
func (m ModelSpec) UpstreamName() string {
	if m.UpstreamID != "" {
		return m.UpstreamID
	}
	return m.ID
}

// EffectiveEndpoints returns the endpoints to try in order. A hook-only model
// (no declared endpoints) gets one synthetic entry so callers can iterate a
// list unconditionally.
func (m ModelSpec) EffectiveEndpoints() []Endpoint {
	if len(m.Endpoints) > 0 {
		return m.Endpoints
	}
	return []Endpoint{{Format: "openai", Name: "hooks"}}
}

// HeaderFilter is one allow/deny list.
type HeaderFilter struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// HeaderRules pairs request and response filters.
type HeaderRules struct {
	Request  *HeaderFilter `json:"request,omitempty"`
	Response *HeaderFilter `json:"response,omitempty"`
}

// AsyncDefaults are provider-level polling defaults.
type AsyncDefaults struct {
	IntervalMs    int `json:"intervalMs,omitempty"`
	MaxIntervalMs int `json:"maxIntervalMs,omitempty"`
	TimeoutMs     int `json:"timeoutMs,omitempty"`
}

// Spec is a validated provider adapter.
type Spec struct {
	APIVersion       int               `json:"apiVersion"`
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	BaseURL          string            `json:"baseUrl"`
	Auth             *AuthSpec         `json:"auth,omitempty"`
	Headers          map[string]string `json:"headers,omitempty"`
	DefaultTimeoutMs int               `json:"defaultTimeoutMs,omitempty"`
	AutoExpose       *bool             `json:"autoExpose,omitempty"`
	DefaultWeight    *int              `json:"defaultWeight,omitempty"`
	ExposeSecret     bool              `json:"exposeSecret,omitempty"`
	AsyncDefaults    *AsyncDefaults    `json:"asyncDefaults,omitempty"`
	HeaderRules      *HeaderRules      `json:"headerRules,omitempty"`
	Models           []ModelSpec       `json:"models"`
	Hooks            []string          `json:"hooks,omitempty"`
}

// AutoExposeEnabled resolves the autoExpose default (true).
func (s Spec) AutoExposeEnabled() bool { return s.AutoExpose == nil || *s.AutoExpose }

// Weight resolves the default weight (100).
func (s Spec) Weight() int {
	if s.DefaultWeight == nil || *s.DefaultWeight <= 0 {
		return 100
	}
	return *s.DefaultWeight
}

// KnownHookNames is the closed set allowed in Spec.Hooks. selftest is a
// load-time diagnostic and is never listed there.
var KnownHookNames = map[string]bool{
	"onClientRequest":       true,
	"beforeRequestUpstream": true,
	"afterRequestUpstream":  true,
	"beforeResponseClient":  true,
	"onUpstreamCallback":    true,
	"beforeSettle":          true,
	"onError":               true,
}

// ForbiddenModelFields are rejected at load time: aliases are a gateway
// concern, not an adapter concern.
var ForbiddenModelFields = []string{"aliases"}

// ValidationError is one load-time problem tied to an optional location.
type ValidationError struct {
	Code   string
	Path   string
	Detail string
}

func (e ValidationError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("%s at %s: %s", e.Code, e.Path, e.Detail)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Detail)
}

// ParseSpec decodes and validates a raw JSON spec object.
func ParseSpec(raw []byte) (*Spec, []ValidationError) {
	var s Spec
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, []ValidationError{{Code: "invalid_spec", Detail: err.Error()}}
	}
	errs := ValidateForbidden(&s, raw)
	errs = append(errs, Validate(&s)...)
	if len(errs) > 0 {
		return nil, errs
	}
	return &s, nil
}

// ValidateForbidden rejects fields that belong to the gateway, not adapters.
func ValidateForbidden(s *Spec, raw []byte) []ValidationError {
	var errs []ValidationError
	var doc struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return errs
	}
	for i, m := range doc.Models {
		for _, f := range ForbiddenModelFields {
			if _, ok := m[f]; ok {
				errs = append(errs, ValidationError{
					Code:   "forbidden_field",
					Path:   fmt.Sprintf("models[%d].%s", i, f),
					Detail: "aliases are a gateway concern; declare them in the admin UI",
				})
			}
		}
	}
	_ = s
	return errs
}

// HasHooks reports whether a provider declared any hooks.
func HasHooks(s *Spec) bool { return len(s.Hooks) > 0 }

// Validate checks the spec against the contract.
func Validate(s *Spec) []ValidationError {
	var errs []ValidationError
	add := func(code, path, detail string) {
		errs = append(errs, ValidationError{Code: code, Path: path, Detail: detail})
	}

	if s.APIVersion != 1 {
		add("api_version_unsupported", "apiVersion", fmt.Sprintf("%d", s.APIVersion))
	}
	if s.ID == "" {
		add("invalid_spec", "id", "required")
	}
	if s.Name == "" {
		add("invalid_spec", "name", "required")
	}
	if s.Auth != nil {
		validateAuth(s.Auth, add)
	}
	if s.HeaderRules != nil {
		validateHeaderRules(s.HeaderRules, add)
	}

	seen := map[string]bool{}
	for i, m := range s.Models {
		mp := fmt.Sprintf("models[%d]", i)
		if m.ID == "" {
			add("invalid_model", mp+".id", "required")
		}
		if seen[m.ID] {
			add("duplicate_model_id", mp+".id", m.ID)
		}
		seen[m.ID] = true
		if !m.Kind.Valid() {
			add("invalid_kind", mp+".kind", string(m.Kind))
		}
		for j, ep := range m.Endpoints {
			epPath := fmt.Sprintf("%s.endpoints[%d]", mp, j)
			// Omitted format means openai passthrough (the wire shape the
			// gateway speaks natively); only an unknown non-empty value is an
			// error. anthropic, responses and gemini are explicit chat-model
			// opt-ins.
			if ep.Format != "" && ep.Format != "openai" && ep.Format != "anthropic" &&
				ep.Format != "responses" && ep.Format != "gemini" {
				add("invalid_endpoint", epPath+".format", ep.Format)
			}
			// These formats convert to/from chat completions; they are shortcuts
			// for kind=chat only and have no meaning for other kinds.
			if (ep.Format == "anthropic" || ep.Format == "responses" || ep.Format == "gemini") && m.Kind != protocol.KindChat {
				add("invalid_endpoint", epPath+".format",
					ep.Format+" format only applies to kind=chat")
			}
			if !strings.HasPrefix(ep.Path, "/") {
				add("invalid_endpoint_path", epPath+".path", ep.Path)
			}
		}
		if m.Pricing == nil && !implHasHook(s, "beforeSettle") {
			add("missing_pricing", mp+".pricing", "required unless beforeSettle is implemented")
		}
		if aj := m.AsyncJob; aj != nil && aj.Webhook != nil {
			switch aj.Webhook.Encoding {
			case "", "hex", "base64":
			default:
				add("invalid_webhook", mp+".asyncJob.webhook.encoding", "expected hex or base64")
			}
		}
	}

	// Hook whitelist consistency.
	declared := map[string]bool{}
	for _, h := range s.Hooks {
		if !KnownHookNames[h] {
			add("unknown_hook", "hooks", h)
			continue
		}
		declared[h] = true
	}

	return errs
}

func implHasHook(s *Spec, name string) bool {
	for _, h := range s.Hooks {
		if h == name {
			return true
		}
	}
	return false
}

func validateAuth(a *AuthSpec, add func(code, path, detail string)) {
	switch a.Type {
	case "none", "bearer", "basic", "gcp_service_account", "aws_sigv4":
	case "header":
		if a.Header == "" {
			add("invalid_auth", "auth.header", "required for type=header")
		}
	case "query":
		if a.Name == "" {
			add("invalid_auth", "auth.name", "required for type=query")
		}
	case "oauth2_client_credentials":
		if a.TokenURL == "" {
			add("invalid_auth", "auth.tokenUrl", "required")
		}
	default:
		add("invalid_auth", "auth.type", a.Type)
	}
}

func validateHeaderRules(r *HeaderRules, add func(code, path, detail string)) {
	for name, f := range map[string]*HeaderFilter{"request": r.Request, "response": r.Response} {
		if f == nil {
			continue
		}
		if len(f.Allow) > 0 && len(f.Deny) > 0 {
			add("header_rules_conflict", "headerRules."+name, "allow and deny are mutually exclusive")
		}
		for _, p := range append(append([]string{}, f.Allow...), f.Deny...) {
			if _, err := compileHeaderPattern(p); err != nil {
				add("invalid_header_pattern", "headerRules."+name, p)
			}
		}
	}
}
