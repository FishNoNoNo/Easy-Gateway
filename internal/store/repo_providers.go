package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CreateProvider inserts a provider instance. settings is optional extra config.
func (s *Store) CreateProvider(ctx context.Context, p *Provider, settings map[string]any) error {
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	if len(settings) > 0 {
		b, err := marshalJSON(settings)
		if err != nil {
			return err
		}
		p.ConfigJSON = b
	}
	if len(p.ConfigJSON) == 0 {
		p.ConfigJSON = []byte("{}")
	}
	if p.Weight == 0 {
		p.Weight = 100
	}
	return s.DB.WithContext(ctx).Create(p).Error
}

// DeleteProvider removes a provider instance and its keys and model rows. The
// plugin record is untouched: other providers may still reference it.
func (s *Store) DeleteProvider(ctx context.Context, id string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("provider_id = ?", id).Delete(&ProviderKey{}).Error; err != nil {
			return err
		}
		if err := tx.Where("provider_id = ?", id).Delete(&Model{}).Error; err != nil {
			return err
		}
		res := tx.Delete(&Provider{}, "id = ?", id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// DeclaredModel is one model an adapter declares, in the shape the store
// writes. The admin API converts provider.ModelSpec into this so store stays
// free of a dependency on the provider package.
type DeclaredModel struct {
	ID         string
	UpstreamID string
	Kind       string
	Endpoints  []byte
	Caps       []byte
	Pricing    []byte
	Raw        []byte
}

// AddProviderModel materialises one model the operator explicitly added to a
// provider. Nothing happens when the row already exists: alias, enabled and
// pricing are operator state and must survive a re-add.
//
// A model row is never created implicitly. The adapter's declared models are
// only a catalogue; the models table is the operator's chosen subset.
func (s *Store) AddProviderModel(ctx context.Context, providerID string, m DeclaredModel) (bool, error) {
	upstream := m.UpstreamID
	if upstream == "" {
		upstream = m.ID
	}
	res := s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&Model{
		ProviderID: providerID, ID: m.ID, UpstreamID: upstream, Kind: m.Kind,
		Endpoints: m.Endpoints, Caps: m.Caps, Pricing: m.Pricing,
		Raw: m.Raw, Enabled: true,
	})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// DeleteProviderModel removes one model from a provider and drops its price
// overrides, which are meaningless without the row. The adapter file is not
// touched.
func (s *Store) DeleteProviderModel(ctx context.Context, providerID, modelID string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("provider_id = ? AND model_id = ?", providerID, modelID).
			Delete(&PriceOverride{}).Error; err != nil {
			return err
		}
		res := tx.Where("provider_id = ? AND id = ?", providerID, modelID).Delete(&Model{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// UpsertPlugin records an adapter file's capabilities.
func (s *Store) UpsertPlugin(ctx context.Context, p *Plugin) error {
	return s.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"name", "file", "version", "checksum", "base_url", "has_hooks",
			"model_count", "models_json", "load_error", "loaded_at",
		}),
	}).Create(p).Error
}

// ListPlugins returns every known plugin file.
func (s *Store) ListPlugins(ctx context.Context) ([]*Plugin, error) {
	var out []*Plugin
	if err := s.DB.WithContext(ctx).Order("id").Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// GetPlugin fetches one plugin.
func (s *Store) GetPlugin(ctx context.Context, id string) (*Plugin, error) {
	var p Plugin
	if err := s.DB.WithContext(ctx).First(&p, "id = ?", id).Error; err != nil {
		return nil, mapErr(err)
	}
	return &p, nil
}

// DisablePluginsExcept marks plugins not in keep with a "file missing" error.
// The row is kept so an operator sees what disappeared.
func (s *Store) DisablePluginsExcept(ctx context.Context, keep []string) error {
	q := s.DB.WithContext(ctx).Model(&Plugin{}).
		Where("load_error <> ?", "adapter file missing")
	if len(keep) > 0 {
		q = q.Where("id NOT IN ?", keep)
	}
	return q.Update("load_error", "adapter file missing").Error
}

// UpsertProvider inserts or updates a provider instance. Weight, priority and
// base_url are not updated on conflict: they are operator settings.
func (s *Store) UpsertProvider(ctx context.Context, p *Provider) error {
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	return s.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"display_name", "plugin_id", "enabled", "config_json",
		}),
	}).Create(p).Error
}

// GetProvider fetches one provider row.
func (s *Store) GetProvider(ctx context.Context, id string) (*Provider, error) {
	var p Provider
	if err := s.DB.WithContext(ctx).First(&p, "id = ?", id).Error; err != nil {
		return nil, mapErr(err)
	}
	return &p, nil
}

// ListProviders lists all providers.
func (s *Store) ListProviders(ctx context.Context) ([]*Provider, error) {
	var out []*Provider
	if err := s.DB.WithContext(ctx).Order("id").Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// UpsertModel records a model row, updating its declared shape on conflict but
// never its operator-visible name (alias).
//
// Production paths use AddProviderModel instead: a model row exists only
// because an operator added it, so re-declaration must not silently re-enable
// or reshape anything they configured. UpsertModel exists for imports and
// tests.
func (s *Store) UpsertModel(ctx context.Context, m *Model) error {
	return s.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "provider_id"}, {Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"upstream_id", "kind", "endpoints_json", "caps_json",
			"pricing_json", "raw_json", "enabled",
		}),
	}).Create(m).Error
}

// ListModels returns models, optionally for one provider.
func (s *Store) ListModels(ctx context.Context, providerID string) ([]*Model, error) {
	q := s.DB.WithContext(ctx).Order("provider_id, id")
	if providerID != "" {
		q = q.Where("provider_id = ?", providerID)
	}
	var out []*Model
	if err := q.Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// GetModel fetches one model.
func (s *Store) GetModel(ctx context.Context, providerID, id string) (*Model, error) {
	var m Model
	if err := s.DB.WithContext(ctx).Where("provider_id = ? AND id = ?", providerID, id).First(&m).Error; err != nil {
		return nil, mapErr(err)
	}
	return &m, nil
}

// SetModelEnabled toggles a model.
func (s *Store) SetModelEnabled(ctx context.Context, providerID, id string, enabled bool) error {
	res := s.DB.WithContext(ctx).Model(&Model{}).
		Where("provider_id = ? AND id = ?", providerID, id).
		Update("enabled", enabled)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- provider keys ----

// CreateProviderKey inserts a key in a provider pool.
func (s *Store) CreateProviderKey(ctx context.Context, k *ProviderKey) error {
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	return s.DB.WithContext(ctx).Create(k).Error
}

// ListProviderKeys lists keys of a provider.
func (s *Store) ListProviderKeys(ctx context.Context, providerID string) ([]*ProviderKey, error) {
	q := s.DB.WithContext(ctx).Order("created_at")
	if providerID != "" {
		q = q.Where("provider_id = ?", providerID)
	}
	var out []*ProviderKey
	if err := q.Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// ListActiveProviderKeys lists active keys of a provider.
func (s *Store) ListActiveProviderKeys(ctx context.Context, providerID string) ([]*ProviderKey, error) {
	var out []*ProviderKey
	if err := s.DB.WithContext(ctx).
		Where("provider_id = ? AND status = ?", providerID, "active").
		Order("created_at").Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateProviderKeyState updates weight, concurrency, rpm and status.
//
// This is a struct update with an explicit column list rather than a
// map[string]any: GORM applies the serializer:json field tag only on the
// struct path, so a map would bypass it and store the JSON column as a raw
// []byte (a BLOB in SQLite) while the other write paths store text.
func (s *Store) UpdateProviderKeyState(ctx context.Context, k *ProviderKey) error {
	res := s.DB.WithContext(ctx).Model(&ProviderKey{}).Where("id = ?", k.ID).
		Select("label", "weight", "max_concurrency", "rpm_limit", "status", "model_filter_json").
		Updates(k)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// CoolProviderKey sets a cooldown and optional error text.
func (s *Store) CoolProviderKey(ctx context.Context, id string, until time.Time, lastErr string) error {
	if err := s.DB.WithContext(ctx).Model(&ProviderKey{}).Where("id = ?", id).
		Updates(map[string]any{"cooldown_until": until, "last_error": lastErr}).Error; err != nil {
		return err
	}
	return s.Notify(ctx, "eg_key_state", `{"key_id":"`+id+`"}`)
}

// DisableProviderKey disables a key.
func (s *Store) DisableProviderKey(ctx context.Context, id, reason string) error {
	if err := s.DB.WithContext(ctx).Model(&ProviderKey{}).Where("id = ?", id).
		Updates(map[string]any{"status": "disabled", "last_error": reason}).Error; err != nil {
		return err
	}
	return s.Notify(ctx, "eg_key_state", `{"key_id":"`+id+`"}`)
}

// RecoverProviderKey clears cooldown and re-enables.
func (s *Store) RecoverProviderKey(ctx context.Context, id string) error {
	if err := s.DB.WithContext(ctx).Model(&ProviderKey{}).Where("id = ?", id).
		Updates(map[string]any{"status": "active", "cooldown_until": nil, "last_error": ""}).Error; err != nil {
		return err
	}
	return s.Notify(ctx, "eg_key_state", `{"key_id":"`+id+`"}`)
}

// DeleteProviderKey removes a key.
func (s *Store) DeleteProviderKey(ctx context.Context, id string) error {
	res := s.DB.WithContext(ctx).Delete(&ProviderKey{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// AcquireLease atomically reserves one concurrency slot for a key. The
// check-and-insert runs in a transaction that locks the provider_keys row, so
// concurrent callers serialise. SQLite's single writer gives the same guarantee.
func (s *Store) AcquireLease(ctx context.Context, keyID, instanceID string, maxConcurrency int, ttl time.Duration) (bool, error) {
	if maxConcurrency <= 0 {
		return true, nil
	}
	now := time.Now().UTC()
	ok := false
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Serialise per key.
		var pinned ProviderKey
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id").First(&pinned, "id = ?", keyID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil // no such key; report not acquired
			}
			return err
		}
		// Clear expired leases for this key.
		if err := tx.Where("key_id = ? AND expires_at <= ?", keyID, now).Delete(&ProviderKeyLease{}).Error; err != nil {
			return err
		}
		var live int64
		if err := tx.Model(&ProviderKeyLease{}).
			Where("key_id = ? AND expires_at > ?", keyID, now).
			Count(&live).Error; err != nil {
			return err
		}
		if live >= int64(maxConcurrency) {
			return nil
		}
		if err := tx.Create(&ProviderKeyLease{
			KeyID: keyID, InstanceID: instanceID,
			AcquiredAt: now, ExpiresAt: now.Add(ttl),
		}).Error; err != nil {
			return err
		}
		ok = true
		return nil
	})
	return ok, err
}

// ReleaseLease deletes one lease owned by an instance for a key.
func (s *Store) ReleaseLease(ctx context.Context, keyID, instanceID string) error {
	return s.DB.WithContext(ctx).
		Where("key_id = ? AND instance_id = ?", keyID, instanceID).
		Delete(&ProviderKeyLease{}).Error
}

// RenewLease extends every lease held by an instance for a key.
func (s *Store) RenewLease(ctx context.Context, keyID, instanceID string, ttl time.Duration) error {
	return s.DB.WithContext(ctx).Model(&ProviderKeyLease{}).
		Where("key_id = ? AND instance_id = ?", keyID, instanceID).
		Update("expires_at", time.Now().UTC().Add(ttl)).Error
}

// CountLeases counts live leases for a key (diagnostics).
func (s *Store) CountLeases(ctx context.Context, keyID string) (int64, error) {
	var n int64
	err := s.DB.WithContext(ctx).Model(&ProviderKeyLease{}).
		Where("key_id = ? AND expires_at > ?", keyID, time.Now().UTC()).
		Count(&n).Error
	return n, err
}

// ---- oauth token cache ----

// GetOAuthToken returns a cached access token.
func (s *Store) GetOAuthToken(ctx context.Context, keyID string) ([]byte, time.Time, string, error) {
	var t ProviderKeyOAuth
	if err := s.DB.WithContext(ctx).First(&t, "key_id = ?", keyID).Error; err != nil {
		return nil, time.Time{}, "", mapErr(err)
	}
	return t.AccessTokenEnc, t.ExpiresAt, t.Scope, nil
}

// PutOAuthToken stores a cached access token.
func (s *Store) PutOAuthToken(ctx context.Context, keyID string, enc []byte, exp time.Time, scope string) error {
	return s.DB.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"access_token_enc", "expires_at", "scope"}),
	}).Create(&ProviderKeyOAuth{
		KeyID: keyID, AccessTokenEnc: enc, ExpiresAt: exp, Scope: scope,
	}).Error
}
