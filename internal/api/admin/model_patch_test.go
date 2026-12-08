package admin

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/provider"
)

// TestPatchModelWithSlashInID covers a model id containing slashes.
func TestPatchModelWithSlashInID(t *testing.T) {
	const modelID = "qwen/wan3.0-video/v3"
	s, _ := newDataServer(t, map[string]*provider.Spec{
		"slashy": {
			APIVersion: 1, ID: "slashy", Name: "Slashy", BaseURL: "https://api.example.com",
			Models: []provider.ModelSpec{{ID: modelID, Kind: "video"}},
		},
	})

	// Mount the route under a fake session, as newDataServer does.
	r := gin.New()
	g := r.Group("/api", func(c *gin.Context) {
		c.Set(ctxSessionKey, &Session{UserID: "u-admin", Role: RoleAdmin})
		c.Next()
	})
	g.POST("/providers", s.handleCreateProvider)
	g.POST("/providers/:id/models", s.RequireCSRF(), s.handleAddProviderModels)
	g.PATCH("/models", s.RequireCSRF(), s.handlePatchModel)

	if w := doJSON(r, "POST", "/api/providers", `{"id":"p1","plugin_id":"slashy"}`); w.Code != 200 {
		t.Fatalf("setup create failed: %d %s", w.Code, w.Body.String())
	}
	// Creating a provider adds no models; the harness adds the one it needs.
	if w := doCSRF(r, "POST", "/api/providers/p1/models",
		`{"model_ids":["`+modelID+`"]}`); w.Code != 200 {
		t.Fatalf("setup add model failed: %d %s", w.Code, w.Body.String())
	}

	patch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PATCH", "/api/models", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		// RequireCSRF rejects unsafe methods without the custom header.
		req.Header.Set("X-Requested-With", "egw")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := patch(`{"provider_id":"p1","model_id":"` + modelID + `","alias":"wan"}`)
	if w.Code != 200 {
		t.Fatalf("patch failed: %d %s", w.Code, w.Body.String())
	}

	models, err := s.Store.ListModels(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 {
		t.Fatalf("got %d models, want 1", len(models))
	}
	if models[0].ID != modelID || models[0].Alias != "wan" {
		t.Fatalf("model not updated: id=%q alias=%q", models[0].ID, models[0].Alias)
	}

	// An empty identifier is refused rather than treated as "all models".
	if w := patch(`{"provider_id":"p1","model_id":""}`); w.Code != 400 {
		t.Fatalf("empty model_id: status %d, want 400: %s", w.Code, w.Body.String())
	}

	// The CSRF header is still required on the new route.
	req := httptest.NewRequest("PATCH", "/api/models",
		strings.NewReader(`{"provider_id":"p1","model_id":"`+modelID+`"}`))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("missing CSRF: status %d, want 403", w.Code)
	}
}

