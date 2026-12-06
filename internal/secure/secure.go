// Package secure holds the small primitives used across the gateway:
// AES-256-GCM for provider keys and OAuth tokens, and the gateway-key hash.
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Box encrypts and decrypts short secrets with AES-256-GCM.
type Box struct {
	aead cipher.AEAD
}

// NewBox requires a 32-byte master key.
func NewBox(master []byte) (*Box, error) {
	if len(master) != 32 {
		return nil, fmt.Errorf("master key must be 32 bytes, got %d", len(master))
	}
	block, err := aes.NewCipher(master)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Encrypt returns nonce||ciphertext.
func (b *Box) Encrypt(plain []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plain, nil), nil
}

// Decrypt reverses Encrypt.
func (b *Box) Decrypt(enc []byte) ([]byte, error) {
	ns := b.aead.NonceSize()
	if len(enc) < ns {
		return nil, errors.New("secure: ciphertext too short")
	}
	return b.aead.Open(nil, enc[:ns], enc[ns:], nil)
}

// EncryptString encrypts a string.
func (b *Box) EncryptString(s string) ([]byte, error) { return b.Encrypt([]byte(s)) }

// DecryptString decrypts a string.
func (b *Box) DecryptString(enc []byte) (string, error) {
	p, err := b.Decrypt(enc)
	return string(p), err
}

// GatewayKey is a minted client key: the plaintext is shown once, only the
// hash and a searchable prefix are stored.
type GatewayKey struct {
	Plaintext string
	Prefix    string
	Hash      string
}

// MintGatewayKey creates a new key with 32 bytes of entropy. The stored hash is
// SHA-256(pepper || key); the key is already high-entropy, so a fast hash is
// appropriate.
func MintGatewayKey(pepper string) (GatewayKey, error) {
	buf := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return GatewayKey{}, err
	}
	plain := "sk-eg-" + base64.RawURLEncoding.EncodeToString(buf)
	return GatewayKey{
		Plaintext: plain,
		Prefix:    plain[:12],
		Hash:      HashGatewayKey(pepper, plain),
	}, nil
}

// HashGatewayKey computes the stored hash.
func HashGatewayKey(pepper, key string) string {
	mac := hmac.New(sha256.New, []byte(pepper))
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

// DisplayPrefix renders a key for lists: first 6 and last 4.
func DisplayPrefix(key string) string {
	if len(key) <= 12 {
		return "***"
	}
	return key[:6] + "…" + key[len(key)-4:]
}

// KeyPrefixOf returns the indexed prefix of a presented key.
func KeyPrefixOf(key string) string {
	if len(key) <= 12 {
		return key
	}
	return key[:12]
}

// RandomPassword returns a readable random password for bootstrap.
func RandomPassword() string {
	buf := make([]byte, 12)
	_, _ = io.ReadFull(rand.Reader, buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

// SplitBearer extracts the token from an Authorization header.
func SplitBearer(h string) (string, bool) {
	const p = "bearer "
	if len(h) <= len(p) || !strings.EqualFold(h[:len(p)], p) {
		return "", false
	}
	return strings.TrimSpace(h[len(p):]), true
}
