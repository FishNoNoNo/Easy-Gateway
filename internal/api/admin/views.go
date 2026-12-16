package admin

import (
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

// The JSON columns are json.RawMessage, so they marshal as the document they
// hold and handlers can return store models directly. Only the request and
// audit lists need a projection: they drop the heavy JSON columns that a table
// never renders.

// requestRow is one row of GET /api/requests. The detail endpoint returns
// the full store.Request instead.
type requestRow struct {
	ID               int64       `json:"id"`
	CreatedAt        time.Time   `json:"created_at"`
	TraceID          string      `json:"trace_id"`
	UserID           string      `json:"user_id,omitempty"`
	GatewayKeyID     string      `json:"gateway_key_id,omitempty"`
	PublicModel      string      `json:"public_model"`
	Kind             string      `json:"kind"`
	ProviderID       string      `json:"provider_id,omitempty"`
	ModelID          string      `json:"model_id,omitempty"`
	Status           string      `json:"status"`
	HTTPStatus       int         `json:"http_status"`
	Stream           bool        `json:"stream"`
	RetryCount       int         `json:"retry_count"`
	LatencyMs        int         `json:"latency_ms"`
	TTFBMs           int         `json:"ttfb_ms"`
	InputTokens      int64       `json:"input_tokens"`
	OutputTokens     int64       `json:"output_tokens"`
	CachedTokens     int64       `json:"cached_tokens"`
	CacheWriteTokens int64       `json:"cache_write_tokens"`
	ReasoningTokens  int64       `json:"reasoning_tokens"`
	Images           int64       `json:"images"`
	Duration          float64     `json:"duration"`
	Chars            int64       `json:"chars"`
	UsageEstimated   bool        `json:"usage_estimated"`
	CostMicros       store.Money `json:"cost_micros"`
	Currency         string      `json:"currency"`
	BillingState     string      `json:"billing_state"`
	ErrorScope       string      `json:"error_scope,omitempty"`
	ErrorCode        string      `json:"error_code,omitempty"`
	ErrorMsg         string      `json:"error_msg,omitempty"`
	FinishedAt       *time.Time  `json:"finished_at,omitempty"`
}

func newRequestRow(r *store.Request) requestRow {
	return requestRow{
		ID: r.ID, CreatedAt: r.CreatedAt, TraceID: r.TraceID,
		UserID: r.UserID, GatewayKeyID: r.GatewayKeyID,
		PublicModel: r.PublicModel, Kind: r.Kind,
		ProviderID: r.ProviderID, ModelID: r.ModelID,
		Status: r.Status, HTTPStatus: r.HTTPStatus, Stream: r.Stream,
		RetryCount: r.RetryCount, LatencyMs: r.LatencyMs, TTFBMs: r.TTFBMs,
		InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
		CachedTokens: r.CachedTokens, CacheWriteTokens: r.CacheWriteTokens,
		ReasoningTokens: r.ReasoningTokens,
		Images: r.Images, Duration: r.Duration, Chars: r.Chars,
		UsageEstimated: r.UsageEstimated,
		CostMicros:     r.CostMicros, Currency: r.Currency,
		BillingState: r.BillingState,
		ErrorScope:   r.ErrorScope, ErrorCode: r.ErrorCode, ErrorMsg: r.ErrorMsg,
		FinishedAt: r.FinishedAt,
	}
}

func newRequestRows(rows []*store.Request) []requestRow {
	out := make([]requestRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, newRequestRow(r))
	}
	return out
}

// auditRow is one row of GET /api/audit. The detail document is left to
// the detail endpoint so a page of entries stays small.
type auditRow struct {
	ID        uint      `json:"id"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	CreatedAt time.Time `json:"created_at"`
}

func newAuditRow(a store.AuditLog) auditRow {
	return auditRow{ID: a.ID, Actor: a.Actor, Action: a.Action, Target: a.Target, CreatedAt: a.CreatedAt}
}

// pluginView is one row of GET /api/plugins: the stored adapter plus how
// many providers reference it.
type pluginView struct {
	store.Plugin
	ProviderCount int `json:"provider_count"`
}

func newPluginView(p *store.Plugin, providerCount int) pluginView {
	return pluginView{Plugin: *p, ProviderCount: providerCount}
}
