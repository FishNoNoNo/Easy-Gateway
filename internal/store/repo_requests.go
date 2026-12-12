package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Page is the standard list envelope returned by every list endpoint.
type Page[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// NewPage normalises the requested page/pageSize and builds an envelope.
func NewPage[T any](items []T, total int64, page, pageSize int) Page[T] {
	if items == nil {
		items = []T{}
	}
	return Page[T]{Items: items, Total: total, Page: page, PageSize: pageSize}
}

// NormalizePaging clamps page and pageSize to sane bounds.
func NormalizePaging(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > 500 {
		pageSize = 500
	}
	return page, pageSize
}

// RequestFilter narrows ListRequests.
type RequestFilter struct {
	UserID       string
	GatewayKeyID string
	PublicModel  string
	ProviderID   string
	Status       string
	ErrorCode    string
	TraceID      string
	Query        string // free-text: model or trace id
	From         *time.Time
	To           *time.Time
	Page         int
	PageSize     int
}

// scope applies the filter predicates to q.
func (f RequestFilter) scope(q *gorm.DB) *gorm.DB {
	if f.UserID != "" {
		q = q.Where("user_id = ?", f.UserID)
	}
	if f.GatewayKeyID != "" {
		q = q.Where("gateway_key_id = ?", f.GatewayKeyID)
	}
	if f.PublicModel != "" {
		q = q.Where("public_model = ?", f.PublicModel)
	}
	if f.ProviderID != "" {
		q = q.Where("provider_id = ?", f.ProviderID)
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.ErrorCode != "" {
		q = q.Where("error_code = ?", f.ErrorCode)
	}
	if f.TraceID != "" {
		q = q.Where("trace_id = ?", f.TraceID)
	}
	if f.Query != "" {
		like := "%" + f.Query + "%"
		q = q.Where("(public_model LIKE ? OR trace_id LIKE ?)", like, like)
	}
	if f.From != nil {
		q = q.Where("created_at >= ?", *f.From)
	}
	if f.To != nil {
		q = q.Where("created_at < ?", *f.To)
	}
	return q
}

// ListRequestsPage returns one page plus the total matching count.
func (s *Store) ListRequestsPage(ctx context.Context, f RequestFilter) (Page[*Request], error) {
	page, pageSize := NormalizePaging(f.Page, f.PageSize)

	base := f.scope(s.DB.WithContext(ctx).Model(&Request{}))
	var total int64
	if err := base.Count(&total).Error; err != nil {
		return Page[*Request]{}, err
	}

	var out []*Request
	err := f.scope(s.DB.WithContext(ctx).Model(&Request{})).
		Order("created_at DESC").
		Limit(pageSize).Offset((page - 1) * pageSize).
		Find(&out).Error
	if err != nil {
		return Page[*Request]{}, err
	}
	return NewPage(out, total, page, pageSize), nil
}

// RequestAggregate is the dashboard summary for one time window.
type RequestAggregate struct {
	Requests    int64   `json:"requests"`
	Success     int64   `json:"success"`
	Failed      int64   `json:"failed"`
	CostMicros  int64   `json:"cost_micros"`
	AvgLatency  float64 `json:"avg_latency_ms"`
	InputToken  int64   `json:"input_tokens"`
	OutputToken int64   `json:"output_tokens"`
}

// Overview computes totals since a point in time. userID == "" means all users.
func (s *Store) Overview(ctx context.Context, since time.Time, userID string) (RequestAggregate, error) {
	var o RequestAggregate
	q := s.DB.WithContext(ctx).Model(&Request{}).
		Select(`count(*) AS requests,
			COALESCE(sum(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0) AS success,
			COALESCE(sum(CASE WHEN status = 'error' THEN 1 ELSE 0 END), 0) AS failed,
			COALESCE(sum(cost_micros), 0) AS cost_micros,
			COALESCE(avg(latency_ms), 0) AS avg_latency,
			COALESCE(sum(input_tokens), 0) AS input_token,
			COALESCE(sum(output_tokens), 0) AS output_token`).
		Where("created_at >= ?", since)
	if userID != "" {
		q = q.Where("user_id = ?", userID)
	}
	err := q.Scan(&o).Error
	return o, err
}

// Bucket is one point in a time series.
type Bucket struct {
	T     time.Time `json:"t"`
	Count int64     `json:"count"`
	Cost  int64     `json:"cost_micros"`
	Error int64     `json:"error"`
}

// withUser adds the owner predicate when userID is non-empty.
func withUser(q *gorm.DB, userID string) *gorm.DB {
	if userID == "" {
		return q
	}
	return q.Where("user_id = ?", userID)
}

// Series returns counts and cost bucketed by hour or day. The bucket expression
// differs per dialect (strftime / date_trunc / DATE_FORMAT).
func (s *Store) Series(ctx context.Context, since time.Time, byHour bool, userID string) ([]Bucket, error) {
	var expr string
	switch s.Dialect {
	case Postgres:
		if byHour {
			expr = "date_trunc('hour', created_at)"
		} else {
			expr = "date_trunc('day', created_at)"
		}
	case MySQL:
		if byHour {
			expr = "DATE_FORMAT(created_at, '%Y-%m-%d %H:00:00')"
		} else {
			expr = "DATE_FORMAT(created_at, '%Y-%m-%d 00:00:00')"
		}
	default: // SQLite
		if byHour {
			expr = "strftime('%Y-%m-%d %H:00:00', created_at)"
		} else {
			expr = "strftime('%Y-%m-%d 00:00:00', created_at)"
		}
	}

	var rows []struct {
		T     string `gorm:"column:t"`
		Count int64  `gorm:"column:n"`
		Cost  int64  `gorm:"column:c"`
		Error int64  `gorm:"column:e"`
	}
	sel := fmt.Sprintf(`%s AS t, count(*) AS n, COALESCE(sum(cost_micros),0) AS c,
		COALESCE(sum(CASE WHEN status = 'error' THEN 1 ELSE 0 END),0) AS e`, expr)
	if s.Dialect == Postgres {
		// date_trunc returns timestamptz, scanned as a time value.
		var prs []struct {
			T     time.Time `gorm:"column:t"`
			Count int64     `gorm:"column:n"`
			Cost  int64     `gorm:"column:c"`
			Error int64     `gorm:"column:e"`
		}
		err := withUser(s.DB.WithContext(ctx).Model(&Request{}).Select(sel).
			Where("created_at >= ?", since), userID).
			Group("t").Order("t").
			Scan(&prs).Error
		if err != nil {
			return nil, err
		}
		out := make([]Bucket, 0, len(prs))
		for _, r := range prs {
			out = append(out, Bucket{T: r.T.UTC(), Count: r.Count, Cost: r.Cost, Error: r.Error})
		}
		return out, nil
	}

	err := withUser(s.DB.WithContext(ctx).Model(&Request{}).Select(sel).
		Where("created_at >= ?", since), userID).
		Group("t").Order("t").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]Bucket, 0, len(rows))
	for _, r := range rows {
		t, err := parseBucketTime(r.T)
		if err != nil {
			continue
		}
		out = append(out, Bucket{T: t, Count: r.Count, Cost: r.Cost, Error: r.Error})
	}
	return out, nil
}

// parseBucketTime accepts the common shapes a text datetime arrives in.
func parseBucketTime(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04:05.999999999",
		time.RFC3339,
		"2006-01-02 15:04:05-07:00",
		"2006-01-02T15:04:05Z07:00",
	}
	var lastErr error
	for _, l := range layouts {
		if t, err := time.Parse(l, v); err == nil {
			return t.UTC(), nil
		} else {
			lastErr = err
		}
	}
	return time.Time{}, lastErr
}

// ModelUsage is per-model aggregation for the distribution chart.
type ModelUsage struct {
	PublicModel string `json:"public_model"`
	Count       int64  `json:"count"`
	CostMicros  int64  `json:"cost_micros"`
}

// TopModels returns the busiest models in the window.
func (s *Store) TopModels(ctx context.Context, since time.Time, limit int, userID string) ([]ModelUsage, error) {
	if limit <= 0 {
		limit = 5
	}
	out := []ModelUsage{}
	err := withUser(s.DB.WithContext(ctx).Model(&Request{}).
		Select("public_model, count(*) AS count, COALESCE(sum(cost_micros),0) AS cost_micros").
		Where("created_at >= ?", since), userID).
		Group("public_model").
		Order("count DESC").Limit(limit).
		Scan(&out).Error
	return out, err
}

// ProviderUsage is per-provider aggregation for the provider table.
type ProviderUsage struct {
	ProviderID string `json:"provider_id"`
	Count      int64  `json:"count"`
	CostMicros int64  `json:"cost_micros"`
}

// ProviderUsageSince aggregates requests by provider.
func (s *Store) ProviderUsageSince(ctx context.Context, since time.Time) ([]ProviderUsage, error) {
	var out []ProviderUsage
	err := s.DB.WithContext(ctx).Model(&Request{}).
		Select("provider_id, count(*) AS count, COALESCE(sum(cost_micros),0) AS cost_micros").
		Where("created_at >= ? AND provider_id <> ''", since).
		Group("provider_id").
		Scan(&out).Error
	return out, err
}

// TopFailures returns failure counts grouped by model/provider.
func (s *Store) TopFailures(ctx context.Context, since time.Time, limit int, userID string) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 5
	}
	var rows []struct {
		PublicModel string
		ProviderID  string
		N           int64
		ErrorCode   string
	}
	err := withUser(s.DB.WithContext(ctx).Model(&Request{}).
		Select("public_model, COALESCE(provider_id,'') AS provider_id, count(*) AS n, COALESCE(max(error_code),'') AS error_code").
		Where("created_at >= ? AND status = 'error'", since), userID).
		Group("public_model, provider_id").
		Order("n DESC").Limit(limit).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, map[string]any{
			"public_model": r.PublicModel, "provider_id": r.ProviderID,
			"count": r.N, "error_code": r.ErrorCode,
		})
	}
	return out, nil
}

// scopeWhere narrows a query to one user when id is non-empty. Callers pass ""
// for an administrator's global view.
func scopeWhere(column, id string) (string, []any) {
	if id == "" {
		return "", nil
	}
	return column + " = ?", []any{id}
}

// SetPriceSnapshotJSON marshals a snapshot value.
func SetPriceSnapshotJSON(v any) []byte {
	b, err := marshalJSON(v)
	if err != nil {
		return nil
	}
	return b
}

// ---- CRUD ----

// InsertRequest writes a request record and fills ID/CreatedAt.
func (s *Store) InsertRequest(ctx context.Context, r *Request) error {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	return s.DB.WithContext(ctx).Create(r).Error
}

// UpdateRequest overwrites a record identified by id.
//
// A struct update with an explicit column list keeps the serializer:json field
// tags in effect; a map[string]any would bind the JSON columns as raw []byte.
func (s *Store) UpdateRequest(ctx context.Context, r *Request) error {
	res := s.DB.WithContext(ctx).Model(&Request{}).Where("id = ?", r.ID).
		Select("trace_id", "instance_id", "user_id", "gateway_key_id", "public_model",
			"kind", "provider_id", "model_id", "provider_key_id", "status", "http_status",
			"stream", "retry_count", "latency_ms", "ttfb_ms", "input_tokens",
			"output_tokens", "cached_tokens", "cache_write_tokens", "images", "duration",
			"chars", "units_json", "usage_estimated", "cost_micros", "currency", "fx_rate",
			"pricing_fx_rate", "billing_state", "error_scope", "error_code", "error_msg",
			"error_body", "price_snapshot", "finished_at").
		Updates(r)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// UpsertRequest inserts when the id is unset, otherwise updates.
func (s *Store) UpsertRequest(ctx context.Context, r *Request) error {
	if r.ID != 0 {
		return s.UpdateRequest(ctx, r)
	}
	return s.InsertRequest(ctx, r)
}

// GetRequest fetches one record by id.
func (s *Store) GetRequest(ctx context.Context, id int64) (*Request, error) {
	var r Request
	if err := s.DB.WithContext(ctx).First(&r, "id = ?", id).Error; err != nil {
		return nil, mapErr(err)
	}
	return &r, nil
}

// ListRequests returns matching records (unpaged; prefer ListRequestsPage).
func (s *Store) ListRequests(ctx context.Context, f RequestFilter) ([]*Request, error) {
	page, pageSize := NormalizePaging(f.Page, f.PageSize)
	var out []*Request
	err := f.scope(s.DB.WithContext(ctx).Model(&Request{})).
		Order("created_at DESC").
		Limit(pageSize).Offset((page - 1) * pageSize).
		Find(&out).Error
	return out, err
}
