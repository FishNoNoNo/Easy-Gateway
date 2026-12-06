package store

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// AdminRefreshToken is one issued refresh token; only a hash is stored. Tokens
// rotate: a refresh marks the old row used and inserts a new one. A reused token
// is treated as theft and revokes the whole family.
type AdminRefreshToken struct {
	ID        string     `gorm:"primaryKey;size:64" json:"id"`
	UserID    string     `gorm:"index;size:64;not null" json:"user_id"`
	TokenHash string     `gorm:"uniqueIndex;size:128;not null" json:"-"`
	// Family groups the rotations from one login.
	Family     string     `gorm:"index;size:64;not null" json:"family"`
	ExpiresAt  time.Time  `gorm:"index;not null" json:"expires_at"`
	UsedAt     *time.Time `json:"used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `gorm:"not null" json:"created_at"`
}

func (AdminRefreshToken) TableName() string { return "admin_refresh_tokens" }

// CreateRefreshToken stores a new refresh token row.
func (s *Store) CreateRefreshToken(ctx context.Context, t *AdminRefreshToken) error {
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC()
	}
	return s.DB.WithContext(ctx).Create(t).Error
}

// ErrRefreshReused means a refresh token was presented after it had been used,
// which signals theft; the caller revokes the whole family.
var ErrRefreshReused = errors.New("store: refresh token reused")

// ConsumeRefreshToken atomically marks a token used and returns it. It returns
// ErrRefreshReused for an already-used token and ErrNotFound for an unknown,
// revoked or expired one.
func (s *Store) ConsumeRefreshToken(ctx context.Context, hash string) (*AdminRefreshToken, error) {
	now := time.Now().UTC()
	var out AdminRefreshToken
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Look up regardless of state to tell a replay from an unknown token.
		err := tx.Where("token_hash = ?", hash).First(&out).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if out.RevokedAt != nil || now.After(out.ExpiresAt) {
			return ErrNotFound
		}
		if out.UsedAt != nil {
			return ErrRefreshReused
		}
		res := tx.Model(&AdminRefreshToken{}).
			Where("id = ? AND used_at IS NULL", out.ID).
			Update("used_at", now)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			// Another request consumed it first: treat as replay.
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// FindRefreshToken returns the row for a hash regardless of its state, so a
// replay still reveals which family to revoke.
func (s *Store) FindRefreshToken(ctx context.Context, hash string) (*AdminRefreshToken, error) {
	var out AdminRefreshToken
	err := s.DB.WithContext(ctx).Where("token_hash = ?", hash).First(&out).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeRefreshFamily revokes every token in a rotation chain.
func (s *Store) RevokeRefreshFamily(ctx context.Context, family string) error {
	now := time.Now().UTC()
	return s.DB.WithContext(ctx).Model(&AdminRefreshToken{}).
		Where("family = ? AND revoked_at IS NULL", family).
		Update("revoked_at", now).Error
}

// RevokeAllRefreshTokens ends every session for one user (logout everywhere).
func (s *Store) RevokeAllRefreshTokens(ctx context.Context, userID string) error {
	now := time.Now().UTC()
	return s.DB.WithContext(ctx).Model(&AdminRefreshToken{}).
		Where("user_id = ? AND revoked_at IS NULL", userID).
		Update("revoked_at", now).Error
}

// PurgeExpiredRefreshTokens deletes rows past their expiry.
func (s *Store) PurgeExpiredRefreshTokens(ctx context.Context) (int64, error) {
	res := s.DB.WithContext(ctx).
		Where("expires_at <= ?", time.Now().UTC()).
		Delete(&AdminRefreshToken{})
	return res.RowsAffected, res.Error
}
