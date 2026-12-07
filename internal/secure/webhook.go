package secure

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

// HMAC verifies upstream callback signatures, with one secret per provider.
type HMAC struct {
	master []byte
}

// NewHMAC builds the verifier from the 32-byte master key.
func NewHMAC(master []byte) *HMAC { return &HMAC{master: append([]byte(nil), master...)} }

// Derive returns the provider's signing secret.
func (h *HMAC) Derive(providerID string) []byte {
	mac := hmac.New(sha256.New, h.master)
	mac.Write([]byte("easy-gateway/webhook:" + providerID))
	return mac.Sum(nil)
}

// Sign computes a signature: HMAC-SHA256 over body, hex or base64.
func (h *HMAC) Sign(providerID, encoding string, body []byte) string {
	mac := hmac.New(sha256.New, h.Derive(providerID))
	mac.Write(body)
	switch encoding {
	case "base64":
		return base64.StdEncoding.EncodeToString(mac.Sum(nil))
	default:
		return hex.EncodeToString(mac.Sum(nil))
	}
}

// Verify compares a presented signature in constant time. An unknown encoding
// is a mismatch.
func (h *HMAC) Verify(providerID, encoding, presented string, body []byte) bool {
	switch encoding {
	case "", "hex", "base64":
	default:
		return false
	}
	expected := h.Sign(providerID, encoding, body)
	return hmac.Equal([]byte(strings.ToLower(expected)), []byte(strings.ToLower(presented)))
}
