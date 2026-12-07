package admin

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

func testBox(t *testing.T) *secure.Box {
	t.Helper()
	box, err := secure.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func testStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "testkey.db"),
		Log:    testLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func TestEnsureTestKeyIsCreatedOnceAndUsable(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	box := testBox(t)

	k, err := EnsureTestKey(ctx, st, box, "pepper", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if k.Purpose != store.KeyPurposePlayground || k.Name != TestKeyName {
		t.Fatalf("unexpected key: purpose=%q name=%q", k.Purpose, k.Name)
	}
	// The stored plaintext must hash to the stored key hash.
	plain, err := TestKeyPlaintext(box, k)
	if err != nil {
		t.Fatal(err)
	}
	byHash, err := st.GetGatewayKeyByHash(ctx, secure.HashGatewayKey("pepper", plain))
	if err != nil {
		t.Fatal(err)
	}
	if byHash.ID != k.ID {
		t.Fatalf("plaintext resolves to %s, want %s", byHash.ID, k.ID)
	}

	// A second call must return the same key, not mint another.
	again, err := EnsureTestKey(ctx, st, box, "pepper", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != k.ID {
		t.Fatalf("second call minted a new key: %s vs %s", again.ID, k.ID)
	}

	// Keys are per account.
	other, err := EnsureTestKey(ctx, st, box, "pepper", "u2")
	if err != nil {
		t.Fatal(err)
	}
	if other.ID == k.ID {
		t.Fatal("two accounts share a test key")
	}
}

func TestEnsureTestKeyReplacesOneWithoutSecret(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	box := testBox(t)

	broken := &store.GatewayKey{
		ID: testKeyID("u1"), UserID: "u1", Name: TestKeyName,
		KeyPrefix: "sk-eg-AAAAAA", KeyHash: "deadbeef",
		Purpose: store.KeyPurposePlayground, Status: "active",
	}
	if err := st.CreateGatewayKey(ctx, broken); err != nil {
		t.Fatal(err)
	}
	k, err := EnsureTestKey(ctx, st, box, "pepper", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if k.ID != broken.ID {
		t.Fatalf("replacement should reuse the per-account id, got %s", k.ID)
	}
	if len(k.SecretEnc) == 0 {
		t.Fatal("replacement has no secret")
	}
}
