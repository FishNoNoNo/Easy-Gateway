package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CreateUser inserts a user.
func (s *Store) CreateUser(ctx context.Context, u *User) error {
	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now().UTC()
	}
	return s.DB.WithContext(ctx).Create(u).Error
}

// GetUser looks up by id.
func (s *Store) GetUser(ctx context.Context, id string) (*User, error) {
	var u User
	if err := s.DB.WithContext(ctx).First(&u, "id = ?", id).Error; err != nil {
		return nil, mapErr(err)
	}
	return &u, nil
}

// GetUserByEmail looks up by email.
func (s *Store) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	var u User
	if err := s.DB.WithContext(ctx).First(&u, "email = ?", email).Error; err != nil {
		return nil, mapErr(err)
	}
	return &u, nil
}

// ListUsers returns all users.
func (s *Store) ListUsers(ctx context.Context) ([]*User, error) {
	var out []*User
	if err := s.DB.WithContext(ctx).Order("created_at").Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// UserFilter narrows ListUsersPage.
type UserFilter struct {
	Role     string
	Status   string
	Query    string // email substring
	Page     int
	PageSize int
}

// ListUsersPage returns one page of users plus the total.
func (s *Store) ListUsersPage(ctx context.Context, f UserFilter) (Page[*User], error) {
	page, pageSize := NormalizePaging(f.Page, f.PageSize)
	build := func() *gorm.DB {
		q := s.DB.WithContext(ctx).Model(&User{})
		if f.Role != "" {
			q = q.Where("role = ?", f.Role)
		}
		if f.Status != "" {
			q = q.Where("status = ?", f.Status)
		}
		if f.Query != "" {
			q = q.Where("email LIKE ?", "%"+f.Query+"%")
		}
		return q
	}
	var total int64
	if err := build().Count(&total).Error; err != nil {
		return Page[*User]{}, err
	}
	var out []*User
	// Newest first: a freshly created account is on page 1, so the operator
	// does not have to search for it. id breaks ties so paging stays stable.
	if err := build().Order("created_at DESC").Order("id DESC").Limit(pageSize).Offset((page - 1) * pageSize).Find(&out).Error; err != nil {
		return Page[*User]{}, err
	}
	return NewPage(out, total, page, pageSize), nil
}

// UserSummary is the per-user roll-up shown in the user list and detail page.
type UserSummary struct {
	UserID      string  `json:"user_id"`
	KeyCount    int64   `json:"key_count"`
	Requests    int64   `json:"requests"`
	CostMicros  int64   `json:"cost_micros"`
	LastSeen    string  `json:"last_seen"`
}

// SummariseUsers aggregates key counts and today's usage per user.
func (s *Store) SummariseUsers(ctx context.Context, since time.Time) (map[string]UserSummary, error) {
	out := map[string]UserSummary{}

	var keyRows []struct {
		UserID string `gorm:"column:user_id"`
		N      int64  `gorm:"column:n"`
	}
	if err := s.DB.WithContext(ctx).Model(&GatewayKey{}).
		Select("user_id, count(*) AS n").
		Where("status = ? AND purpose <> ?", "active", KeyPurposePlayground).
		Group("user_id").Scan(&keyRows).Error; err != nil {
		return nil, err
	}
	for _, r := range keyRows {
		v := out[r.UserID]
		v.UserID = r.UserID
		v.KeyCount = r.N
		out[r.UserID] = v
	}

	var usageRows []struct {
		UserID     string    `gorm:"column:user_id"`
		N          int64     `gorm:"column:n"`
		Cost       int64     `gorm:"column:c"`
		LastSeen   time.Time `gorm:"column:last_seen"`
	}
	if err := s.DB.WithContext(ctx).Model(&Request{}).
		Select("user_id, count(*) AS n, COALESCE(sum(cost_micros),0) AS c, max(created_at) AS last_seen").
		Where("created_at >= ? AND user_id <> ''", since).
		Group("user_id").Scan(&usageRows).Error; err != nil {
		return nil, err
	}
	for _, r := range usageRows {
		v := out[r.UserID]
		v.UserID = r.UserID
		v.Requests = r.N
		v.CostMicros = r.Cost
		if !r.LastSeen.IsZero() {
			v.LastSeen = r.LastSeen.UTC().Format(time.RFC3339)
		}
		out[r.UserID] = v
	}
	return out, nil
}

// UpdateUser updates mutable fields.
func (s *Store) UpdateUser(ctx context.Context, u *User) error {
	res := s.DB.WithContext(ctx).Model(&User{}).Where("id = ?", u.ID).Updates(map[string]any{
		"email":         u.Email,
		"role":          u.Role,
		"status":        u.Status,
		"quota_micros":  u.QuotaMicros,
		"rpm_limit":     u.RPMLimit,
		"password_hash": u.PasswordHash,
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ChargeUser atomically adds delta to used_micros if the quota allows it.
// A negative delta (refund) is always applied. quota_micros = 0 means
// unlimited, matching ChargeGatewayKey and the admin UI.
func (s *Store) ChargeUser(ctx context.Context, id string, delta int64) (bool, error) {
	q := s.DB.WithContext(ctx).Model(&User{}).Where("id = ?", id)
	if delta > 0 {
		q = q.Where("quota_micros = 0 OR used_micros + ? <= quota_micros", delta)
	}
	res := q.UpdateColumn("used_micros", gorm.Expr("used_micros + ?", delta))
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// LoadUsedMicros reads the current usage so callers can refresh their view.
func (s *Store) LoadUsedMicros(ctx context.Context, id string) (int64, error) {
	var u User
	if err := s.DB.WithContext(ctx).Select("used_micros").First(&u, "id = ?", id).Error; err != nil {
		return 0, mapErr(err)
	}
	return u.UsedMicros, nil
}

// SetUserPassword replaces the password hash.
func (s *Store) SetUserPassword(ctx context.Context, id, hash string) error {
	res := s.DB.WithContext(ctx).Model(&User{}).Where("id = ?", id).Update("password_hash", hash)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- gateway keys ----

// CreateGatewayKey inserts a gateway key.
func (s *Store) CreateGatewayKey(ctx context.Context, k *GatewayKey) error {
	if k.CreatedAt.IsZero() {
		k.CreatedAt = time.Now().UTC()
	}
	return s.DB.WithContext(ctx).Create(k).Error
}

// GetGatewayKeyByHash resolves a bearer token.
func (s *Store) GetGatewayKeyByHash(ctx context.Context, hash string) (*GatewayKey, error) {
	var k GatewayKey
	if err := s.DB.WithContext(ctx).First(&k, "key_hash = ?", hash).Error; err != nil {
		return nil, mapErr(err)
	}
	return &k, nil
}

// GetGatewayKeyByPurpose returns one key of the given purpose for a user. It is
// how the playground finds the account's test key.
func (s *Store) GetGatewayKeyByPurpose(ctx context.Context, userID, purpose string) (*GatewayKey, error) {
	var k GatewayKey
	if err := s.DB.WithContext(ctx).
		Where("user_id = ? AND purpose = ?", userID, purpose).
		Order("created_at").First(&k).Error; err != nil {
		return nil, mapErr(err)
	}
	return &k, nil
}

// ListGatewayKeys lists keys, optionally for one user.
func (s *Store) ListGatewayKeys(ctx context.Context, userID string) ([]*GatewayKey, error) {
	q := s.DB.WithContext(ctx).Order("created_at DESC")
	if userID != "" {
		q = q.Where("user_id = ?", userID)
	}
	var out []*GatewayKey
	if err := q.Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateGatewayKeyMeta updates the editable fields of an API key.
func (s *Store) UpdateGatewayKeyMeta(ctx context.Context, id string, name *string, status *string, rpm *int, quota *int64, expires *time.Time) error {
	updates := map[string]any{}
	if name != nil {
		updates["name"] = *name
	}
	if status != nil {
		updates["status"] = *status
	}
	if rpm != nil {
		updates["rpm_limit"] = *rpm
	}
	if quota != nil {
		updates["quota_micros"] = *quota
	}
	if expires != nil {
		updates["expires_at"] = *expires
	}
	if len(updates) == 0 {
		return nil
	}
	res := s.DB.WithContext(ctx).Model(&GatewayKey{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ListGatewayKeysPage returns one page of keys with the owner's email joined in.
func (s *Store) ListGatewayKeysPage(ctx context.Context, userID string, page, pageSize int) (Page[GatewayKeyView], error) {
	page, pageSize = NormalizePaging(page, pageSize)
	build := func() *gorm.DB {
		q := s.DB.WithContext(ctx).Model(&GatewayKey{})
		if userID != "" {
			q = q.Where("user_id = ?", userID)
		}
		return q
	}
	var total int64
	if err := build().Count(&total).Error; err != nil {
		return Page[GatewayKeyView]{}, err
	}
	var rows []*GatewayKey
	if err := build().Order("created_at DESC").Limit(pageSize).Offset((page - 1) * pageSize).Find(&rows).Error; err != nil {
		return Page[GatewayKeyView]{}, err
	}

	// Join the owner email in one extra query rather than N lookups.
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.UserID)
	}
	emailByID := map[string]string{}
	if len(ids) > 0 {
		var users []User
		if err := s.DB.WithContext(ctx).Select("id, email").Where("id IN ?", ids).Find(&users).Error; err != nil {
			return Page[GatewayKeyView]{}, err
		}
		for _, u := range users {
			emailByID[u.ID] = u.Email
		}
	}

	items := make([]GatewayKeyView, 0, len(rows))
	for _, r := range rows {
		items = append(items, GatewayKeyView{
			ID: r.ID, UserID: r.UserID, UserEmail: emailByID[r.UserID],
			Name: r.Name, Prefix: r.KeyPrefix, Purpose: r.Purpose, Status: r.Status,
			RPMLimit: r.RPMLimit, QuotaMicros: r.QuotaMicros, UsedMicros: r.UsedMicros,
			ExpiresAt: r.ExpiresAt, CreatedAt: r.CreatedAt,
		})
	}
	return NewPage(items, total, page, pageSize), nil
}

// GatewayKeyView is a key with its owner's email resolved. The plaintext and
// its ciphertext are never part of a view.
type GatewayKeyView struct {
	ID          string     `json:"id"`
	UserID      string     `json:"user_id"`
	UserEmail   string     `json:"user_email"`
	Name        string     `json:"name"`
	Prefix      string     `json:"prefix"`
	Purpose     string     `json:"purpose"`
	Status      string     `json:"status"`
	RPMLimit    int        `json:"rpm_limit"`
	QuotaMicros int64      `json:"quota_micros"`
	UsedMicros  int64      `json:"used_micros"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// DeleteGatewayKey removes a key.
func (s *Store) DeleteGatewayKey(ctx context.Context, id string) error {
	res := s.DB.WithContext(ctx).Delete(&GatewayKey{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// ChargeGatewayKey atomically adds delta; quota 0 means unlimited.
func (s *Store) ChargeGatewayKey(ctx context.Context, id string, delta int64) (bool, error) {
	q := s.DB.WithContext(ctx).Model(&GatewayKey{}).Where("id = ?", id)
	if delta > 0 {
		q = q.Where("quota_micros = 0 OR used_micros + ? <= quota_micros", delta)
	}
	res := q.UpdateColumn("used_micros", gorm.Expr("used_micros + ?", delta))
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// CreateAudit appends an audit entry.
func (s *Store) CreateAudit(ctx context.Context, actor, action, target string, detail []byte) error {
	if len(detail) == 0 {
		detail = []byte("{}")
	}
	return s.DB.WithContext(ctx).Create(&AuditLog{
		Actor: actor, Action: action, Target: target, Detail: detail, CreatedAt: time.Now().UTC(),
	}).Error
}

// ListAudit returns recent audit entries.
func (s *Store) ListAudit(ctx context.Context, limit int) ([]AuditLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var out []AuditLog
	if err := s.DB.WithContext(ctx).Order("id DESC").Limit(limit).Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// GetAudit fetches one audit entry by id.
func (s *Store) GetAudit(ctx context.Context, id uint) (*AuditLog, error) {
	var a AuditLog
	if err := s.DB.WithContext(ctx).First(&a, "id = ?", id).Error; err != nil {
		return nil, mapErr(err)
	}
	return &a, nil
}

// mapErr converts GORM's not-found error to ErrNotFound.
func mapErr(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}

// upsertClause builds an "insert or update" clause for the active dialect.
func upsertClause(s *Store, cols []clause.Column, updates []string) clause.OnConflict {
	oc := clause.OnConflict{Columns: cols}
	if s.Dialect == MySQL {
		oc = clause.OnConflict{
			Columns:   cols,
			DoUpdates: clause.AssignmentColumns(updates),
		}
		// GORM renders MySQL "ON DUPLICATE KEY UPDATE" from this clause.
	}
	oc.DoUpdates = clause.AssignmentColumns(updates)
	return oc
}
