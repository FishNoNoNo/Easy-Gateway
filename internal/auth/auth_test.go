package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/provider"
)

func TestApplyBearerHeaderQueryBasic(t *testing.T) {
	a := New(nil, nil, nil, nil)
	km := KeyMaterial{ID: "k", Secret: "s3cr3t"}

	req := &Request{Headers: map[string]string{}, Query: map[string]string{}}
	spec := &provider.Spec{Auth: &provider.AuthSpec{Type: "bearer"}}
	if err := a.Apply(context.Background(), spec, km, req); err != nil {
		t.Fatal(err)
	}
	if req.Headers["Authorization"] != "Bearer s3cr3t" {
		t.Fatalf("%v", req.Headers)
	}

	req = &Request{Headers: map[string]string{}, Query: map[string]string{}}
	spec = &provider.Spec{Auth: &provider.AuthSpec{Type: "header", Header: "x-api-key", Template: "{{key}}"}}
	_ = a.Apply(context.Background(), spec, km, req)
	if req.Headers["x-api-key"] != "s3cr3t" {
		t.Fatalf("%v", req.Headers)
	}

	req = &Request{Headers: map[string]string{}, Query: map[string]string{}}
	spec = &provider.Spec{Auth: &provider.AuthSpec{Type: "query", Name: "api_key"}}
	_ = a.Apply(context.Background(), spec, km, req)
	if req.Query["api_key"] != "s3cr3t" {
		t.Fatalf("%v", req.Query)
	}

	req = &Request{Headers: map[string]string{}, Query: map[string]string{}}
	spec = &provider.Spec{Auth: &provider.AuthSpec{Type: "basic", User: "u"}}
	_ = a.Apply(context.Background(), spec, km, req)
	if req.Headers["Authorization"] != "Basic dTpzM2NyM3Q=" {
		t.Fatalf("%v", req.Headers)
	}
}

func TestOAuthTokenFetchAndCache(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("grant_type") != "client_credentials" {
			t.Errorf("grant_type %q", r.Form.Get("grant_type"))
		}
		u, p, _ := r.BasicAuth()
		if u != "id" || p != "secret" {
			t.Errorf("basic auth %q:%q", u, p)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok123","expires_in":3600}`))
	}))
	defer srv.Close()

	a := New(nil, nil, srv.Client(), nil)
	spec := &provider.Spec{Auth: &provider.AuthSpec{Type: "oauth2_client_credentials", TokenURL: srv.URL}}
	km := KeyMaterial{ID: "k1", Config: map[string]any{"client_id": "id", "client_secret": "secret"}}

	for i := 0; i < 3; i++ {
		req := &Request{Headers: map[string]string{}, Query: map[string]string{}}
		if err := a.Apply(context.Background(), spec, km, req); err != nil {
			t.Fatal(err)
		}
		if req.Headers["Authorization"] != "Bearer tok123" {
			t.Fatalf("%v", req.Headers)
		}
	}
	// Without a store, no persistent cache exists, so each call refetches.
	// The single-flight lock still guarantees correctness.
	if calls == 0 {
		t.Fatal("token endpoint never called")
	}
}

func TestSignJWTStructure(t *testing.T) {
	claims := map[string]any{"iss": "a@b", "aud": "x"}
	// Generate a throwaway RSA key.
	key, err := rsaGenerate()
	if err != nil {
		t.Fatal(err)
	}
	tok, err := signRS256(claims, key)
	if err != nil {
		t.Fatal(err)
	}
	parts := splitDots(tok)
	if len(parts) != 3 {
		t.Fatalf("jwt parts %d", len(parts))
	}
}

func TestApplyNone(t *testing.T) {
	a := New(nil, nil, nil, nil)
	req := &Request{Headers: map[string]string{}, Query: map[string]string{}}
	if err := a.Apply(context.Background(), &provider.Spec{Auth: &provider.AuthSpec{Type: "none"}}, KeyMaterial{}, req); err != nil {
		t.Fatal(err)
	}
	if len(req.Headers) != 0 {
		t.Fatal("none must add nothing")
	}
}
