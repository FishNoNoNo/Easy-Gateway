package admin

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/store"
	"github.com/gin-gonic/gin"
)

// newDataServer builds a server with a real (temp SQLite) store and a registry
// holding the given plugins, and mounts a fake session so audit calls work.
func newDataServer(t *testing.T, specs map[string]*provider.Spec) (*Server, *gin.Engine) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "admin.db"),
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	reg := provider.NewRegistry()
	snap := &provider.Snapshot{Providers: map[string]*provider.LoadedProvider{}}
	for id, spec := range specs {
		snap.Providers[id] = &provider.LoadedProvider{Spec: spec}
		if err := st.UpsertPlugin(ctx, &store.Plugin{
			ID: id, Name: spec.Name, File: id + ".js", BaseURL: spec.BaseURL,
			ModelCount: len(spec.Models),
		}); err != nil {
			t.Fatal(err)
		}
	}
	reg.Replace(snap)

	s := &Server{Log: testLog(), Tokens: testTokenConfig, Pepper: "pepper", Store: st, Registry: reg}

	r := gin.New()
	g := r.Group("/api", func(c *gin.Context) {
		c.Set(ctxSessionKey, &Session{UserID: "u-admin", Role: RoleAdmin})
		c.Next()
	})
	g.POST("/providers", s.handleCreateProvider)
	g.PATCH("/providers/:id", s.handlePatchProvider)
	return s, r
}

func doJSON(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	return doJSONHeaders(r, method, path, body, nil)
}

// doJSONHeaders is doJSON with extra request headers. Routes behind
// RequireCSRF need X-Requested-With.
func doJSONHeaders(r *gin.Engine, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// doCSRF is doJSON for routes behind RequireCSRF.
func doCSRF(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	return doJSONHeaders(r, method, path, body, map[string]string{"X-Requested-With": "egw"})
}

func TestCreateProviderRequiresBaseURLWhenPluginHasNone(t *testing.T) {
	_, r := newDataServer(t, map[string]*provider.Spec{
		"nodefault": {APIVersion: 1, ID: "nodefault", Name: "NoDefault", BaseURL: ""},
		"withdef":   {APIVersion: 1, ID: "withdef", Name: "WithDefault", BaseURL: "https://api.example.com"},
	})

	// No plugin default and no override: rejected.
	w := doJSON(r, "POST", "/api/providers",
		`{"id":"p1","plugin_id":"nodefault"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "base_url_required") {
		t.Fatalf("expected base_url_required, got %d %s", w.Code, w.Body.String())
	}

	// Providing one succeeds.
	w = doJSON(r, "POST", "/api/providers",
		`{"id":"p1","plugin_id":"nodefault","base_url":"https://proxy.example.com"}`)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d %s", w.Code, w.Body.String())
	}

	// A plugin with a default needs nothing.
	w = doJSON(r, "POST", "/api/providers",
		`{"id":"p2","plugin_id":"withdef"}`)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d %s", w.Code, w.Body.String())
	}
}

func TestPatchProviderCannotClearRequiredBaseURL(t *testing.T) {
	_, r := newDataServer(t, map[string]*provider.Spec{
		"nodefault": {APIVersion: 1, ID: "nodefault", Name: "NoDefault", BaseURL: ""},
		"withdef":   {APIVersion: 1, ID: "withdef", Name: "WithDefault", BaseURL: "https://api.example.com"},
	})

	if w := doJSON(r, "POST", "/api/providers",
		`{"id":"p1","plugin_id":"nodefault","base_url":"https://proxy.example.com"}`); w.Code != 200 {
		t.Fatalf("setup create failed: %d %s", w.Code, w.Body.String())
	}
	if w := doJSON(r, "POST", "/api/providers",
		`{"id":"p2","plugin_id":"withdef"}`); w.Code != 200 {
		t.Fatalf("setup create failed: %d %s", w.Code, w.Body.String())
	}

	// Clearing the override on a plugin without a default is rejected.
	w := doJSON(r, "PATCH", "/api/providers/p1", `{"base_url":""}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "base_url_required") {
		t.Fatalf("expected base_url_required, got %d %s", w.Code, w.Body.String())
	}

	// Clearing it where the plugin HAS a default is fine (falls back).
	w = doJSON(r, "PATCH", "/api/providers/p2", `{"base_url":""}`)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d %s", w.Code, w.Body.String())
	}

	// Updating another setting without touching base_url still works.
	w = doJSON(r, "PATCH", "/api/providers/p1", `{"weight":250}`)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d %s", w.Code, w.Body.String())
	}
}
