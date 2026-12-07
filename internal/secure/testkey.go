package secure

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// TestKeyHeader is the proof header the admin server adds on /v1 calls made
// with a test key.
const TestKeyHeader = "X-EG-Test-Key"

// TestKeySecret derives the proof key from the master key.
func TestKeySecret(master []byte) []byte {
	mac := hmac.New(sha256.New, master)
	mac.Write([]byte("easy-gateway/test-key-secret"))
	return mac.Sum(nil)
}

// TestKeyProof derives the proof for one test key: HMAC-SHA256 over the key id.
func TestKeyProof(secret []byte, keyID string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("easy-gateway/test-key:" + keyID))
	return hex.EncodeToString(mac.Sum(nil))
}
