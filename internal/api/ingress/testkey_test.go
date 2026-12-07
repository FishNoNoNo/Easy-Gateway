package ingress

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// testKeySecret is the server-side proof key for the test cases.
var testKeySecret = secure.TestKeySecret(make([]byte, 32))

// newAuthServer builds a server with a real store so key lookups work.
func newAuthServer(t *testing.T) *Server {
	t.Helper()
	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "ingress.db"),
		Log:    testLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	s := newServer(t)
	s.Store = st
	s.TestKeySecret = testKeySecret
	s.Pepper = "pepper"
	return s
}

func seedKey(t *testing.T, st *store.Store, purpose string) (id, plain string) {
	t.Helper()
	minted, err := secure.MintGatewayKey("pepper")
	if err != nil {
		t.Fatal(err)
	}
	k := &store.GatewayKey{
		ID: "gk_" + purpose, UserID: "u1", Name: purpose,
		KeyPrefix: minted.Prefix, KeyHash: minted.Hash,
		Purpose: purpose, Status: "active",
	}
	if err := st.CreateGatewayKey(context.Background(), k); err != nil {
		t.Fatal(err)
	}
	return k.ID, minted.Plaintext
}

func TestTestKeyRejectedWithoutProof(t *testing.T) {
	s := newAuthServer(t)
	_, plain := seedKey(t, s.Store, store.KeyPurposePlayground)
	mux := gin.New()
	s.Routes(mux)

	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("status %d, want 403: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "test_key_restricted") {
		t.Fatalf("body %s", w.Body.String())
	}

	// A wrong proof is refused the same way.
	req = httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	req.Header.Set(secure.TestKeyHeader, "not-the-proof")
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("wrong proof: status %d", w.Code)
	}
}

func TestTestKeyAcceptedWithProof(t *testing.T) {
	s := newAuthServer(t)
	id, plain := seedKey(t, s.Store, store.KeyPurposePlayground)
	mux := gin.New()
	s.Routes(mux)

	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	req.Header.Set(secure.TestKeyHeader, secure.TestKeyProof(testKeySecret, id))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

func TestNormalKeyNeedsNoProof(t *testing.T) {
	s := newAuthServer(t)
	_, plain := seedKey(t, s.Store, store.KeyPurposeAPI)
	mux := gin.New()
	s.Routes(mux)

	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}
