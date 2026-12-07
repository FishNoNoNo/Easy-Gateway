package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// TestKeyName is the display name of the per-account test key.
const TestKeyName = "playground"

// EnsureTestKey returns the account's test key, creating one when absent.
func EnsureTestKey(ctx context.Context, st *store.Store, box *secure.Box, pepper, userID string) (*store.GatewayKey, error) {
	if userID == "" {
		return nil, errors.New("test key needs a user")
	}
	if box == nil {
		return nil, errors.New("test key needs the secret box")
	}
	if k, err := st.GetGatewayKeyByPurpose(ctx, userID, store.KeyPurposePlayground); err == nil {
		if len(k.SecretEnc) == 0 {
			if err := st.DeleteGatewayKey(ctx, k.ID); err != nil {
				return nil, err
			}
			return mintTestKey(ctx, st, box, pepper, userID)
		}
		return k, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	return mintTestKey(ctx, st, box, pepper, userID)
}

func mintTestKey(ctx context.Context, st *store.Store, box *secure.Box, pepper, userID string) (*store.GatewayKey, error) {
	minted, err := secure.MintGatewayKey(pepper)
	if err != nil {
		return nil, err
	}
	enc, err := box.EncryptString(minted.Plaintext)
	if err != nil {
		return nil, err
	}
	k := &store.GatewayKey{
		ID: testKeyID(userID), UserID: userID, Name: TestKeyName,
		KeyPrefix: minted.Prefix, KeyHash: minted.Hash,
		Purpose: store.KeyPurposePlayground, Status: "active", SecretEnc: enc,
		CreatedAt: time.Now().UTC(),
	}
	if err := st.CreateGatewayKey(ctx, k); err != nil {
		// The primary key already holds this account's test key.
		if existing, getErr := st.GetGatewayKeyByPurpose(ctx, userID, store.KeyPurposePlayground); getErr == nil {
			return existing, nil
		}
		return nil, err
	}
	return k, nil
}

// testKeyID is stable per account.
func testKeyID(userID string) string {
	sum := sha256.Sum256([]byte("easy-gateway/test-key/" + userID))
	return "gk_" + hex.EncodeToString(sum[:12])
}

// TestKeyPlaintext decrypts the stored test key.
func TestKeyPlaintext(box *secure.Box, k *store.GatewayKey) (string, error) {
	if box == nil || len(k.SecretEnc) == 0 {
		return "", errors.New("test key has no stored secret")
	}
	return box.DecryptString(k.SecretEnc)
}

func (s *Server) testKey(ctx context.Context, userID string) (keyID, plaintext string, err error) {
	k, err := EnsureTestKey(ctx, s.Store, s.Box, s.Pepper, userID)
	if err != nil {
		return "", "", err
	}
	p, err := TestKeyPlaintext(s.Box, k)
	if err != nil {
		return "", "", err
	}
	return k.ID, p, nil
}
