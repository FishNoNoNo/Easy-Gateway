package store

import (
	"encoding/json"
	"os"
	"time"
)

func mkdirAll(dir string) error { return os.MkdirAll(dir, 0o755) }

// Time is an alias documenting that timestamps are stored in UTC.
type Time = time.Time

// Money is an integer micro-USD amount.
type Money = int64

// User is an account.
type User struct {
	ID           string    `gorm:"primaryKey;size:64" json:"id"`
	Email        string    `gorm:"uniqueIndex;size:255;not null" json:"email"`
	PasswordHash string    `gorm:"size:255;not null" json:"-"`
	Role         string    `gorm:"size:16;not null;default:user" json:"role"`
	Status       string    `gorm:"size:16;not null;default:active" json:"status"`
	QuotaMicros  Money     `gorm:"not null;default:0" json:"quota_micros"`
	UsedMicros   Money     `gorm:"not null;default:0" json:"used_micros"`
	RPMLimit     int       `gorm:"not null;default:0" json:"rpm_limit"`
	CreatedAt    time.Time `gorm:"not null" json:"created_at"`
}

// TableName is fixed so renaming the Go type never renames the table.
func (User) TableName() string { return "users" }

// Key purposes.
const (
	KeyPurposeAPI        = "api"
	KeyPurposePlayground = "playground"
)

// GatewayKey is a client-facing API key.
type GatewayKey struct {
	ID        string `gorm:"primaryKey;size:64" json:"id"`
	UserID    string `gorm:"index;size:64;not null" json:"user_id"`
	Name      string `gorm:"size:128" json:"name"`
	KeyPrefix string `gorm:"index;size:32;not null" json:"key_prefix"`
	KeyHash   string `gorm:"uniqueIndex;size:128;not null" json:"-"`
	Purpose   string `gorm:"size:16;not null;default:api" json:"purpose"`
	Status    string `gorm:"size:16;not null;default:active" json:"status"`
	// SecretEnc is the encrypted plaintext of a test key.
	SecretEnc   []byte     `json:"-"`
	RPMLimit    int        `gorm:"not null;default:0" json:"rpm_limit"`
	QuotaMicros Money      `gorm:"not null;default:0" json:"quota_micros"`
	UsedMicros  Money      `gorm:"not null;default:0" json:"used_micros"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	CreatedAt   time.Time  `gorm:"not null" json:"created_at"`
}

func (GatewayKey) TableName() string { return "gateway_keys" }

// Provider is a provider instance created from a plugin, with its own base
// URL, credentials and weight. Several providers may reference the same
// plugin, e.g. two accounts on the same upstream. Weight and Priority split
// traffic when several providers declare models under the same visible name.
type Provider struct {
	ID          string `gorm:"primaryKey;size:64" json:"id"`
	DisplayName string `gorm:"size:128" json:"display_name"`
	// PluginID references the adapter file that backs this provider.
	PluginID string `gorm:"index;size:64;not null" json:"plugin_id"`
	Enabled  bool   `gorm:"not null;default:true" json:"enabled"`
	// Weight is used for weighted random selection (1-10000, 0 = fallback only).
	Weight int `gorm:"not null;default:100" json:"weight"`
	// Priority groups providers: lower values are tried first.
	Priority int `gorm:"not null;default:0" json:"priority"`
	// BaseURL overrides the adapter default. Empty means "use the plugin's".
	BaseURL string `gorm:"size:255" json:"base_url"`
	// ConfigJSON holds provider-specific settings passed to the adapter as
	// ctx.provider.config.
	ConfigJSON json.RawMessage `gorm:"type:text;serializer:json" json:"config_json"`
	CreatedAt  time.Time       `gorm:"not null" json:"created_at"`
}

func (Provider) TableName() string { return "providers" }

// Plugin is the discovery record for one adapter file: what it declares,
// whether it compiled, and the load error when it did not.
type Plugin struct {
	ID         string `gorm:"primaryKey;size:64" json:"id"`
	Name       string `gorm:"size:128" json:"name"`
	File       string `gorm:"size:255" json:"file"`
	Version    int    `gorm:"not null;default:0" json:"version"`
	Checksum   string `gorm:"size:64" json:"checksum"`
	BaseURL    string `gorm:"size:255" json:"base_url"`
	HasHooks   bool   `gorm:"not null;default:false" json:"has_hooks"`
	ModelCount int    `gorm:"not null;default:0" json:"model_count"`
	// ModelsJSON is the declared model list, shown when choosing a plugin.
	ModelsJSON json.RawMessage `gorm:"column:models_json;type:text;serializer:json" json:"models_json"`
	LoadError  string          `gorm:"type:text" json:"load_error"`
	LoadedAt   *time.Time      `json:"loaded_at,omitempty"`
}

func (Plugin) TableName() string { return "plugins" }

// ProviderKey is one key in a provider's pool.
type ProviderKey struct {
	ID             string          `gorm:"primaryKey;size:64" json:"id"`
	ProviderID     string          `gorm:"index:idx_provider_keys_provider,priority:1;size:64;not null" json:"provider_id"`
	Label          string          `gorm:"size:128" json:"label"`
	SecretEnc      []byte          `gorm:"not null" json:"-"`
	Weight         int             `gorm:"not null;default:100" json:"weight"`
	MaxConcurrency int             `gorm:"not null;default:0" json:"max_concurrency"`
	RPMLimit       int             `gorm:"not null;default:0" json:"rpm_limit"`
	Status         string          `gorm:"index:idx_provider_keys_provider,priority:2;size:16;not null;default:active" json:"status"`
	CooldownUntil  *time.Time      `json:"cooldown_until,omitempty"`
	LastError      string          `gorm:"type:text" json:"last_error"`
	ModelFilter    json.RawMessage `gorm:"column:model_filter_json;type:text;serializer:json" json:"model_filter_json"`
	CreatedAt      time.Time       `gorm:"not null" json:"created_at"`
}

func (ProviderKey) TableName() string { return "provider_keys" }

// ProviderKeyLease is one concurrency slot held for a key.
type ProviderKeyLease struct {
	KeyID      string    `gorm:"primaryKey;size:64" json:"key_id"`
	InstanceID string    `gorm:"primaryKey;size:128" json:"instance_id"`
	AcquiredAt time.Time `gorm:"not null" json:"acquired_at"`
	ExpiresAt  time.Time `gorm:"index;not null" json:"expires_at"`
}

func (ProviderKeyLease) TableName() string { return "provider_key_leases" }

// ProviderKeyOAuth caches an OAuth2 access token.
type ProviderKeyOAuth struct {
	KeyID          string    `gorm:"primaryKey;size:64" json:"key_id"`
	AccessTokenEnc []byte    `gorm:"not null" json:"-"`
	ExpiresAt      time.Time `gorm:"not null" json:"expires_at"`
	Scope          string    `gorm:"size:255" json:"scope"`
}

func (ProviderKeyOAuth) TableName() string { return "provider_key_oauth" }

// Model is a model declared by an adapter, visible to clients under Name().
// Several providers may declare the same visible name; requests are split
// across them by provider Weight and Priority.
type Model struct {
	ProviderID string `gorm:"primaryKey;size:64" json:"provider_id"`
	// ID is the upstream model name and the default client-visible name.
	ID         string `gorm:"primaryKey;size:128" json:"id"`
	UpstreamID string `gorm:"size:128" json:"upstream_id"`
	// Alias overrides the client-visible name.
	Alias     string          `gorm:"index;size:128" json:"alias"`
	Kind      string          `gorm:"index;size:32;not null" json:"kind"`
	Endpoints json.RawMessage `gorm:"column:endpoints_json;type:text;serializer:json" json:"endpoints_json"`
	Caps      json.RawMessage `gorm:"column:caps_json;type:text;serializer:json" json:"caps_json"`
	Pricing   json.RawMessage `gorm:"column:pricing_json;type:text;serializer:json" json:"pricing_json"`
	Raw       json.RawMessage `gorm:"column:raw_json;type:text;serializer:json" json:"raw_json"`
	Enabled   bool            `gorm:"not null;default:true" json:"enabled"`
}

func (Model) TableName() string { return "models" }

// Name is the client-visible model name: the alias when set, else the ID.
func (m *Model) Name() string {
	if m.Alias != "" {
		return m.Alias
	}
	return m.ID
}

// PriceOverride is an operator-set price for one declared model.
type PriceOverride struct {
	ID         uint            `gorm:"primaryKey" json:"id"`
	ProviderID string          `gorm:"index;size:64;not null" json:"provider_id"`
	ModelID    string          `gorm:"index;size:128;not null" json:"model_id"`
	Pricing    json.RawMessage `gorm:"column:pricing_json;type:text;not null;serializer:json" json:"pricing_json"`
	UpdatedBy  string          `gorm:"size:64" json:"updated_by"`
	UpdatedAt  time.Time       `gorm:"not null" json:"updated_at"`
}

func (PriceOverride) TableName() string { return "price_overrides" }

// FXRate is one snapshot: 1 base = Rate quote.
type FXRate struct {
	Base       string    `gorm:"primaryKey;size:8" json:"base"`
	Quote      string    `gorm:"primaryKey;size:8" json:"quote"`
	CapturedAt time.Time `gorm:"primaryKey" json:"captured_at"`
	Rate       float64   `gorm:"not null" json:"rate"`
	Source     string    `gorm:"size:32" json:"source"`
}

func (FXRate) TableName() string { return "fx_rates" }

// Setting is one key/value settings row.
type Setting struct {
	Key       string          `gorm:"primaryKey;size:128" json:"key"`
	Value     json.RawMessage `gorm:"column:value_json;type:text;serializer:json" json:"value_json"`
	UpdatedAt time.Time       `gorm:"not null" json:"updated_at"`
}

func (Setting) TableName() string { return "settings" }

// IdempotencyRecord stores the first response for an Idempotency-Key.
type IdempotencyRecord struct {
	Key          string          `gorm:"primaryKey;size:255" json:"key"`
	UserID       string          `gorm:"index;size:64;not null" json:"user_id"`
	RequestID    int64           `gorm:"not null" json:"request_id"`
	ResponseJSON json.RawMessage `gorm:"column:response_json;type:text;not null;serializer:json" json:"response_json"`
	StatusCode   int             `gorm:"not null;default:200" json:"status_code"`
	ExpiresAt    time.Time       `gorm:"index;not null" json:"expires_at"`
}

func (IdempotencyRecord) TableName() string { return "idempotency_keys" }

// AuditLog is one admin write action.
type AuditLog struct {
	ID        uint            `gorm:"primaryKey" json:"id"`
	Actor     string          `gorm:"size:64" json:"actor"`
	Action    string          `gorm:"size:64;not null" json:"action"`
	Target    string          `gorm:"size:255" json:"target"`
	Detail    json.RawMessage `gorm:"column:detail_json;type:text;serializer:json" json:"detail_json"`
	CreatedAt time.Time       `gorm:"not null" json:"created_at"`
}

func (AuditLog) TableName() string { return "audit_logs" }

// RequestPayload optionally stores request/response bodies.
type RequestPayload struct {
	RequestID int64     `gorm:"primaryKey" json:"request_id"`
	CreatedAt time.Time `gorm:"primaryKey" json:"created_at"`
	ReqBody   []byte    `json:"-"`
	RespBody  []byte    `json:"-"`
	Truncated bool      `gorm:"not null;default:false" json:"truncated"`
}

func (RequestPayload) TableName() string { return "request_payloads" }

// Request is one call record.
type Request struct {
	ID               int64           `gorm:"primaryKey" json:"id"`
	CreatedAt        time.Time       `gorm:"index;not null" json:"created_at"`
	TraceID          string          `gorm:"index;size:64;not null" json:"trace_id"`
	InstanceID       string          `gorm:"size:128;not null" json:"instance_id"`
	UserID           string          `gorm:"index;size:64" json:"user_id,omitempty"`
	GatewayKeyID     string          `gorm:"size:64" json:"gateway_key_id,omitempty"`
	PublicModel      string          `gorm:"index;size:128;not null" json:"public_model"`
	Kind             string          `gorm:"size:32;not null" json:"kind"`
	ProviderID       string          `gorm:"size:64" json:"provider_id,omitempty"`
	ModelID          string          `gorm:"size:128" json:"model_id,omitempty"`
	ProviderKeyID    string          `gorm:"size:64" json:"provider_key_id,omitempty"`
	Status           string          `gorm:"size:16;not null" json:"status"`
	HTTPStatus       int             `gorm:"not null;default:0" json:"http_status"`
	Stream           bool            `gorm:"not null;default:false" json:"stream"`
	RetryCount       int             `gorm:"not null;default:0" json:"retry_count"`
	LatencyMs        int             `gorm:"not null;default:0" json:"latency_ms"`
	TTFBMs           int             `gorm:"not null;default:0" json:"ttfb_ms"`
	InputTokens      int64           `gorm:"not null;default:0" json:"input_tokens"`
	OutputTokens     int64           `gorm:"not null;default:0" json:"output_tokens"`
	CachedTokens     int64           `gorm:"not null;default:0" json:"cached_tokens"`
	CacheWriteTokens int64           `gorm:"not null;default:0" json:"cache_write_tokens"`
	ReasoningTokens  int64           `gorm:"not null;default:0" json:"reasoning_tokens"`
	Images           int64           `gorm:"not null;default:0" json:"images"`
	Duration         float64         `gorm:"not null;default:0" json:"duration"`
	Chars            int64           `gorm:"not null;default:0" json:"chars"`
	Units            json.RawMessage `gorm:"column:units_json;type:text;serializer:json" json:"units_json,omitempty"`
	UsageEstimated   bool            `gorm:"not null;default:false" json:"usage_estimated"`
	CostMicros       Money           `gorm:"not null;default:0" json:"cost_micros"`
	Currency         string          `gorm:"size:8;not null;default:USD" json:"currency"`
	FXRate           *float64        `json:"fx_rate,omitempty"`
	PricingFXRate    *float64        `json:"pricing_fx_rate,omitempty"`
	BillingState     string          `gorm:"size:16;not null;default:settled" json:"billing_state"`
	ErrorScope       string          `gorm:"size:16" json:"error_scope,omitempty"`
	ErrorCode        string          `gorm:"size:64" json:"error_code,omitempty"`
	ErrorMsg         string          `gorm:"type:text" json:"error_msg,omitempty"`
	// ErrorBody is the upstream response body exactly as it arrived, stored
	// without parsing when the attempt failed. It is what the upstream said,
	// not the gateway's summary of it.
	ErrorBody     string          `gorm:"type:text" json:"error_body,omitempty"`
	PriceSnapshot json.RawMessage `gorm:"column:price_snapshot;type:text;serializer:json" json:"price_snapshot,omitempty"`
	FinishedAt    *time.Time      `json:"finished_at,omitempty"`
}

func (Request) TableName() string { return "requests" }

// AsyncJob is an asynchronous upstream task tracked by the gateway.
type AsyncJob struct {
	ID             string    `gorm:"primaryKey;size:64" json:"id"`
	RequestID      int64     `gorm:"index;not null" json:"request_id"`
	RequestCreated time.Time `gorm:"not null" json:"request_created_at"`
	ProviderID     string    `gorm:"size:64;not null" json:"provider_id"`
	PluginID       string    `gorm:"size:64" json:"plugin_id"`
	ModelID        string    `gorm:"size:128;not null" json:"model_id"`
	// PublicModel is the client-facing name the task was created under.
	PublicModel   string `gorm:"size:128;not null;default:''" json:"public_model"`
	ProviderKeyID string `gorm:"size:64;not null" json:"provider_key_id"`
	// KeyLeaseOwner is the instance that holds the provider key's concurrency
	// slot. The slot is taken at creation, but the task may be claimed and
	// settled by another instance, so the release and the renewals address the
	// lease row by this value rather than by the caller's own instance id.
	KeyLeaseOwner string          `gorm:"size:128" json:"key_lease_owner"`
	JobID         string          `gorm:"size:255;not null" json:"job_id"`
	Status        string          `gorm:"index;size:16;not null;default:queued" json:"status"`
	Progress      int             `gorm:"not null;default:0" json:"progress"`
	Duration      float64         `gorm:"not null;default:0" json:"duration"`
	Size          string          `gorm:"size:32" json:"size"`
	Result        json.RawMessage `gorm:"column:result_json;type:text;serializer:json" json:"result_json"`
	Error         json.RawMessage `gorm:"column:error_json;type:text;serializer:json" json:"error_json"`
	// CtxSnapshot is the adapter ctx frozen at creation time.
	CtxSnapshot    json.RawMessage `gorm:"column:ctx_snapshot;type:text;serializer:json" json:"ctx_snapshot,omitempty"`
	ReservedMicros Money           `gorm:"not null;default:0" json:"reserved_micros"`
	SettledMicros  Money           `gorm:"not null;default:0" json:"settled_micros"`
	BillingState   string          `gorm:"size:16;not null;default:reserve" json:"billing_state"`
	LeaseOwner     string          `gorm:"size:128" json:"lease_owner"`
	LeaseExpiresAt *time.Time      `json:"lease_expires_at,omitempty"`
	NextPollAt     time.Time       `gorm:"index;not null" json:"next_poll_at"`
	Attempt        int             `gorm:"not null;default:0" json:"attempt"`
	UserID         string          `gorm:"index;size:64" json:"user_id"`
	CreatedAt      time.Time       `gorm:"not null" json:"created_at"`
	FinishedAt     *time.Time      `json:"finished_at,omitempty"`
}

func (AsyncJob) TableName() string { return "async_jobs" }

// allModels is the migration set.
func allModels() []any {
	return []any{
		&User{}, &GatewayKey{}, &Plugin{}, &Provider{}, &ProviderKey{}, &ProviderKeyLease{},
		&ProviderKeyOAuth{}, &Model{}, &PriceOverride{}, &FXRate{}, &Setting{},
		&IdempotencyRecord{}, &AuditLog{}, &RequestPayload{}, &Request{}, &AsyncJob{},
		&AdminRefreshToken{},
	}
}
