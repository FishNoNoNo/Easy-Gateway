package admin

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Session is what a signed access token carries. It is reconstructed on every
// request from the token alone: the server keeps no session state.
type Session struct {
	UserID string
	Role   string
	// ExpiresAt is the access token's expiry, used by the client to decide
	// when to refresh ahead of time.
	ExpiresAt time.Time
	_         struct{}
}

// TokenConfig tunes access and refresh token lifetimes.
type TokenConfig struct {
	// AccessTTL is short: the client refreshes before it expires.
	AccessTTL time.Duration
	// RefreshTTL is how long a login may be renewed without re-entering a
	// password.
	RefreshTTL time.Duration
	// Secret signs access tokens (HS256).
	Secret []byte
}

// DefaultTokenConfig gives a 15 minute access token and a 7 day refresh token.
func DefaultTokenConfig(secret []byte) TokenConfig {
	return TokenConfig{AccessTTL: 15 * time.Minute, RefreshTTL: 7 * 24 * time.Hour, Secret: secret}
}

// Claims is the access token payload.
type Claims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}

// SignAccess issues a short-lived HS256 token.
func SignAccess(cfg TokenConfig, userID, role string) (string, time.Time, error) {
	now := time.Now()
	exp := now.Add(cfg.AccessTTL)
	claims := Claims{
		Role: role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(cfg.Secret)
	if err != nil {
		return "", time.Time{}, err
	}
	return tok, exp, nil
}

// VerifyAccess parses and validates a token. Signature, expiry and algorithm
// are all checked; the algorithm is pinned to HS256 so a token cannot ask to be
// verified with "none".
func VerifyAccess(cfg TokenConfig, raw string) (*Session, error) {
	var claims Claims
	_, err := jwt.ParseWithClaims(raw, &claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method %v", t.Header["alg"])
		}
		return cfg.Secret, nil
	}, jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		return nil, err
	}
	if claims.Subject == "" {
		return nil, fmt.Errorf("token has no subject")
	}
	return &Session{
		UserID:    claims.Subject,
		Role:      claims.Role,
		ExpiresAt: claims.ExpiresAt.Time,
	}, nil
}

// NewRefreshToken mints an opaque refresh token and its storage hash. The
// plaintext only ever exists in the cookie; the database stores the hash.
func NewRefreshToken() (plaintext, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	plaintext = base64.RawURLEncoding.EncodeToString(buf)
	return plaintext, HashRefreshToken(plaintext), nil
}

// HashRefreshToken is a plain SHA-256: refresh tokens are 256 bits of random
// data, so a fast hash is appropriate and a slow KDF would only add latency.
func HashRefreshToken(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// NewFamilyID labels a rotation chain.
func NewFamilyID() string {
	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

// ConstantTimeEqual compares two secrets without leaking their length via
// timing.
func ConstantTimeEqual(a, b string) bool {
	return hmac.Equal([]byte(a), []byte(b))
}
