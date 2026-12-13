package store

import (
	"context"
	"encoding/json"
	"time"

	"gorm.io/gorm/clause"
)

// ---- model visibility ----

// ModelView is a declared model joined with its provider, for the model
// overview page. Name is the client-visible name (alias or ID).
type ModelView struct {
	ProviderID   string `json:"provider_id"`
	ID           string `json:"id"`
	UpstreamID   string `json:"upstream_id"`
	Alias        string `json:"alias"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Enabled      bool   `json:"enabled"`
	ProviderName string `json:"provider_name"`
	Weight       int    `json:"weight"`
	Priority     int    `json:"priority"`
	ProviderOK   bool   `json:"provider_ok"`
	// Endpoints is the declared failover chain. It carries the same fields the
	// router uses, so the model page can show which endpoint a breaker row
	// belongs to (breakers are keyed by endpoint name).
	Endpoints []EndpointView `json:"endpoints"`
}

// EndpointView is one endpoint as the model page shows it.
//
// Name is what the adapter declared, and is often empty. Key is the exact
// identifier the breaker registry uses for this endpoint (declared name, else
// "format:path"), so the page can pair an endpoint with its circuit.
//
// Format is what the adapter declared, which may also be empty: an omitted
// format is the openai byte-passthrough default, and for non-chat kinds
// (image, video, audio) the protocol has no meaning at all, so the page must
// not claim one.
type EndpointView struct {
	Name   string `json:"name"`
	Key    string `json:"key"`
	Format string `json:"format"`
	Path   string `json:"path"`
	Method string `json:"method"`
}

// ListModelViews returns every declared model with its visible name and the
// owning provider's routing parameters.
func (s *Store) ListModelViews(ctx context.Context, providerID string) ([]ModelView, error) {
	q := s.DB.WithContext(ctx).Model(&Model{}).Order("provider_id, id")
	if providerID != "" {
		q = q.Where("provider_id = ?", providerID)
	}
	var rows []*Model
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}

	providers, err := s.ListProviders(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*Provider, len(providers))
	for _, p := range providers {
		byID[p.ID] = p
	}

	out := make([]ModelView, 0, len(rows))
	for _, m := range rows {
		v := ModelView{
			ProviderID: m.ProviderID, ID: m.ID, UpstreamID: m.UpstreamID,
			Alias: m.Alias, Name: m.Name(), Kind: m.Kind, Enabled: m.Enabled,
		}
		if len(m.Endpoints) > 0 {
			_ = json.Unmarshal(m.Endpoints, &v.Endpoints)
		}
		if p := byID[m.ProviderID]; p != nil {
			v.ProviderName = p.DisplayName
			if v.ProviderName == "" {
				v.ProviderName = p.ID
			}
			v.Weight, v.Priority, v.ProviderOK = p.Weight, p.Priority, p.Enabled
		}
		out = append(out, v)
	}
	return out, nil
}

// SetModelAlias sets (or clears, when alias is empty) the client-visible name
// of one declared model. No uniqueness check is performed: two models sharing a
// visible name is a valid, weighted-routing configuration.
func (s *Store) SetModelAlias(ctx context.Context, providerID, modelID, alias string) error {
	res := s.DB.WithContext(ctx).Model(&Model{}).
		Where("provider_id = ? AND id = ?", providerID, modelID).
		Update("alias", alias)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ModelsByVisibleName returns every enabled model whose visible name matches,
// together with the owning provider.
func (s *Store) ModelsByVisibleName(ctx context.Context) ([]ModelView, error) {
	views, err := s.ListModelViews(ctx, "")
	if err != nil {
		return nil, err
	}
	out := views[:0:0]
	for _, v := range views {
		if v.Enabled && v.ProviderOK {
			out = append(out, v)
		}
	}
	return out, nil
}

// ---- provider routing settings ----

// UpdateProviderSettings updates the operator-editable provider fields.
// Nil pointers leave the corresponding field unchanged.
func (s *Store) UpdateProviderSettings(ctx context.Context, id string,
	weight, priority *int, baseURL *string, enabled *bool,
) error {
	updates := map[string]any{}
	if weight != nil {
		updates["weight"] = *weight
	}
	if priority != nil {
		updates["priority"] = *priority
	}
	if baseURL != nil {
		updates["base_url"] = *baseURL
	}
	if enabled != nil {
		updates["enabled"] = *enabled
	}
	if len(updates) == 0 {
		return nil
	}
	res := s.DB.WithContext(ctx).Model(&Provider{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- price overrides ----

// PutPriceOverride records an operator price for one declared model.
func (s *Store) PutPriceOverride(ctx context.Context, o *PriceOverride) error {
	o.UpdatedAt = time.Now().UTC()
	return s.DB.WithContext(ctx).Create(o).Error
}

// LatestPriceOverride returns the newest override for a declared model.
func (s *Store) LatestPriceOverride(ctx context.Context, providerID, modelID string) (*PriceOverride, error) {
	var o PriceOverride
	err := s.DB.WithContext(ctx).
		Where("provider_id = ? AND model_id = ?", providerID, modelID).
		Order("updated_at DESC").First(&o).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return &o, nil
}

// ---- fx ----

// PutFXRate records a rate snapshot.
func (s *Store) PutFXRate(ctx context.Context, r *FXRate) error {
	if r.CapturedAt.IsZero() {
		r.CapturedAt = time.Now().UTC()
	}
	return s.DB.WithContext(ctx).Create(r).Error
}

// LatestFXRate returns the newest rate for a pair.
func (s *Store) LatestFXRate(ctx context.Context, base, quote string) (*FXRate, error) {
	var r FXRate
	err := s.DB.WithContext(ctx).
		Where("base = ? AND quote = ?", base, quote).
		Order("captured_at DESC").First(&r).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return &r, nil
}

// ---- settings ----

// GetSetting reads a settings row.
func (s *Store) GetSetting(ctx context.Context, key string) ([]byte, error) {
	var st Setting
	var cond clause.Eq
	cond.Column = clause.Column{Table: clause.CurrentTable, Name: "key"}
	cond.Value = key
	if err := s.DB.WithContext(ctx).Clauses(cond).First(&st).Error; err != nil {
		return nil, mapErr(err)
	}
	return st.Value, nil
}

// PutSetting writes a settings row.
func (s *Store) PutSetting(ctx context.Context, key string, value []byte) error {
	if len(value) == 0 {
		value = []byte("{}")
	}
	return s.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value_json", "updated_at"}),
	}).Create(&Setting{Key: key, Value: value, UpdatedAt: time.Now().UTC()}).Error
}

// ---- idempotency ----

// PutIdempotency stores the first response for a key; later writes are ignored.
func (s *Store) PutIdempotency(ctx context.Context, rec *IdempotencyRecord) error {
	if len(rec.ResponseJSON) == 0 {
		rec.ResponseJSON = []byte("null")
	}
	return s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(rec).Error
}

// GetIdempotency reads a stored response.
func (s *Store) GetIdempotency(ctx context.Context, key string) (*IdempotencyRecord, error) {
	var rec IdempotencyRecord
	// "key" is reserved in MySQL: let the dialector quote it instead of
	// writing the column name raw.
	cond := clause.Eq{
		Column: clause.Column{Table: clause.CurrentTable, Name: "key"},
		Value:  key,
	}
	err := s.DB.WithContext(ctx).
		Where(cond).
		Where("expires_at > ?", time.Now().UTC()).
		First(&rec).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return &rec, nil
}

// CleanupExpiredIdempotency deletes expired rows.
func (s *Store) CleanupExpiredIdempotency(ctx context.Context) (int64, error) {
	res := s.DB.WithContext(ctx).Where("expires_at <= ?", time.Now().UTC()).Delete(&IdempotencyRecord{})
	return res.RowsAffected, res.Error
}
