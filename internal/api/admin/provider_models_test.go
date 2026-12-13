package admin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

// newModelServer mounts the provider/model routes behind a fake admin session.
func newModelServer(t *testing.T, specs map[string]*provider.Spec) (*Server, *gin.Engine) {
	t.Helper()
	s, _ := newDataServer(t, specs)
	r := gin.New()
	g := r.Group("/api", func(c *gin.Context) {
		c.Set(ctxSessionKey, &Session{UserID: "u-admin", Role: RoleAdmin})
		c.Next()
	})
	g.POST("/providers", s.handleCreateProvider)
	g.GET("/plugins/:id/models", s.handlePluginModels)
	g.GET("/providers/:id/models", s.handleProviderModels)
	g.POST("/providers/:id/models", s.RequireCSRF(), s.handleAddProviderModels)
	g.DELETE("/providers/:id/models", s.RequireCSRF(), s.handleDeleteProviderModel)
	return s, r
}

func chatModels(ids ...string) []provider.ModelSpec {
	out := make([]provider.ModelSpec, 0, len(ids))
	for _, id := range ids {
		out = append(out, provider.ModelSpec{ID: id, Kind: "chat"})
	}
	return out
}

// Creating a provider must not materialise any model rows: the models table is
// the operator's chosen subset, not a copy of the adapter.
func TestCreateProviderAddsNoModels(t *testing.T) {
	s, r := newModelServer(t, map[string]*provider.Spec{
		"cat": {APIVersion: 1, ID: "cat", Name: "Catalogue", BaseURL: "https://api.example.com",
			Models: chatModels("m1", "m2")},
	})

	if w := doJSON(r, "POST", "/api/providers", `{"id":"p1","plugin_id":"cat"}`); w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	models, err := s.Store.ListModels(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 0 {
		t.Fatalf("creating a provider must add no models, got %d", len(models))
	}
}

// The plugin model list comes from the in-memory spec, so it is always current.
func TestPluginModelsComeFromRegistry(t *testing.T) {
	_, r := newModelServer(t, map[string]*provider.Spec{
		"cat": {APIVersion: 1, ID: "cat", Name: "Catalogue", BaseURL: "https://api.example.com",
			Models: []provider.ModelSpec{
				{ID: "m1", Kind: "chat", Caps: &provider.Caps{Stream: true}},
				{ID: "m2", UpstreamID: "upstream-2", Kind: "embedding"},
			}},
	})

	req := doJSON(r, "GET", "/api/plugins/cat/models", "")
	if req.Code != 200 {
		t.Fatalf("list: %d %s", req.Code, req.Body.String())
	}
	var rows []pluginModelView
	if err := json.Unmarshal(req.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d models, want 2", len(rows))
	}
	if rows[0].ID != "m1" || rows[0].UpstreamID != "m1" || rows[0].Kind != "chat" {
		t.Fatalf("row 0 wrong: %+v", rows[0])
	}
	if rows[0].Caps["stream"] != true {
		t.Fatalf("caps not projected: %+v", rows[0].Caps)
	}
	if rows[1].UpstreamID != "upstream-2" {
		t.Fatalf("upstream id not honoured: %+v", rows[1])
	}

	// A plugin that is not loaded answers 404 rather than an empty list.
	if w := doJSON(r, "GET", "/api/plugins/nope/models", ""); w.Code != 404 {
		t.Fatalf("unknown plugin: %d %s", w.Code, w.Body.String())
	}
}

// Adding models validates every id before writing, and is idempotent.
func TestAddProviderModelsValidatesThenAdds(t *testing.T) {
	s, r := newModelServer(t, map[string]*provider.Spec{
		"cat": {APIVersion: 1, ID: "cat", Name: "Catalogue", BaseURL: "https://api.example.com",
			Models: chatModels("m1", "m2")},
	})
	if w := doJSON(r, "POST", "/api/providers", `{"id":"p1","plugin_id":"cat"}`); w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}

	// One unknown id rejects the whole request and writes nothing.
	w := doCSRF(r, "POST", "/api/providers/p1/models", `{"model_ids":["m1","ghost"]}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "unknown_model") {
		t.Fatalf("expected unknown_model, got %d %s", w.Code, w.Body.String())
	}
	if models, _ := s.Store.ListModels(context.Background(), "p1"); len(models) != 0 {
		t.Fatalf("a rejected request must not add anything, got %d", len(models))
	}

	w = doCSRF(r, "POST", "/api/providers/p1/models", `{"model_ids":["m1","m2"]}`)
	if w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"added":2`) {
		t.Fatalf("expected added=2, got %s", w.Body.String())
	}

	// Re-adding reports zero new rows.
	w = doCSRF(r, "POST", "/api/providers/p1/models", `{"model_ids":["m1"]}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"added":0`) {
		t.Fatalf("re-add: %d %s", w.Code, w.Body.String())
	}
	if models, _ := s.Store.ListModels(context.Background(), "p1"); len(models) != 2 {
		t.Fatalf("got %d models, want 2", len(models))
	}
}

// Removing a model takes the model_id from the query string, so ids containing
// slashes work.
func TestDeleteProviderModelWithSlashInID(t *testing.T) {
	const modelID = "qwen/wan3.0-video/v3"
	s, r := newModelServer(t, map[string]*provider.Spec{
		"slashy": {APIVersion: 1, ID: "slashy", Name: "Slashy", BaseURL: "https://api.example.com",
			Models: []provider.ModelSpec{{ID: modelID, Kind: "video"}}},
	})
	if w := doJSON(r, "POST", "/api/providers", `{"id":"p1","plugin_id":"slashy"}`); w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if w := doCSRF(r, "POST", "/api/providers/p1/models",
		`{"model_ids":["`+modelID+`"]}`); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}

	req := doCSRF(r, "DELETE", "/api/providers/p1/models?model_id="+modelID, "")
	if req.Code != 200 {
		t.Fatalf("delete: %d %s", req.Code, req.Body.String())
	}
	if models, _ := s.Store.ListModels(context.Background(), "p1"); len(models) != 0 {
		t.Fatalf("model should be removed, got %d", len(models))
	}

	// A missing model_id is a 400, not a silent no-op.
	if w := doCSRF(r, "DELETE", "/api/providers/p1/models", ""); w.Code != 400 {
		t.Fatalf("missing model_id: %d %s", w.Code, w.Body.String())
	}
}

// The provider-scoped endpoint returns only that provider's models, in the
// same shape as the catalogue endpoint.
func TestGetProviderModelsIsScoped(t *testing.T) {
	_, r := newModelServer(t, map[string]*provider.Spec{
		"cat": {APIVersion: 1, ID: "cat", Name: "Catalogue", BaseURL: "https://api.example.com",
			Models: chatModels("m1", "m2")},
	})
	for _, id := range []string{"p1", "p2"} {
		if w := doJSON(r, "POST", "/api/providers", `{"id":"`+id+`","plugin_id":"cat"}`); w.Code != 200 {
			t.Fatalf("create %s: %d %s", id, w.Code, w.Body.String())
		}
	}
	if w := doCSRF(r, "POST", "/api/providers/p1/models", `{"model_ids":["m1"]}`); w.Code != 200 {
		t.Fatalf("add p1: %d %s", w.Code, w.Body.String())
	}
	if w := doCSRF(r, "POST", "/api/providers/p2/models", `{"model_ids":["m2"]}`); w.Code != 200 {
		t.Fatalf("add p2: %d %s", w.Code, w.Body.String())
	}

	read := func(id string) []ModelViewJSON {
		w := doJSON(r, "GET", "/api/providers/"+id+"/models", "")
		if w.Code != 200 {
			t.Fatalf("get %s: %d %s", id, w.Code, w.Body.String())
		}
		var rows []ModelViewJSON
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}

	p1 := read("p1")
	if len(p1) != 1 || p1[0].ProviderID != "p1" || p1[0].ID != "m1" {
		t.Fatalf("p1 rows wrong: %+v", p1)
	}
	p2 := read("p2")
	if len(p2) != 1 || p2[0].ID != "m2" {
		t.Fatalf("p2 rows wrong: %+v", p2)
	}
}

// The model page lists endpoints so the operator can match them to breaker
// rows. Those must come from the loaded adapter, not from the endpoints_json
// column: the router re-reads the spec on every rebuild, so the column goes
// stale as soon as an adapter file changes.
func TestModelEndpointsComeFromTheLoadedAdapter(t *testing.T) {
	s, r := newModelServer(t, map[string]*provider.Spec{
		"cat": {APIVersion: 1, ID: "cat", Name: "Catalogue", BaseURL: "https://api.example.com",
			Models: []provider.ModelSpec{{
				ID: "m1", Kind: "chat",
				Endpoints: []provider.Endpoint{{Format: "openai", Path: "/chat/completions"}},
			}}},
	})
	if w := doJSON(r, "POST", "/api/providers", `{"id":"p1","plugin_id":"cat"}`); w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if w := doCSRF(r, "POST", "/api/providers/p1/models", `{"model_ids":["m1"]}`); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}

	// The adapter is edited: it now declares a second, protocol-matching
	// endpoint. Only the registry knows; the model row still holds the old list.
	s.Registry.Replace(&provider.Snapshot{Providers: map[string]*provider.LoadedProvider{
		"cat": {Spec: &provider.Spec{APIVersion: 1, ID: "cat", Name: "Catalogue",
			BaseURL: "https://api.example.com", Models: []provider.ModelSpec{{
				ID: "m1", Kind: "chat",
				Endpoints: []provider.Endpoint{
					{Format: "openai", Path: "/chat/completions"},
					{Format: "anthropic", Path: "/anthropic/v1/messages"},
				},
			}}}},
	}})

	var rows []struct {
		Endpoints []struct {
			Name   string `json:"name"`
			Key    string `json:"key"`
			Format string `json:"format"`
			Path   string `json:"path"`
		} `json:"endpoints"`
	}
	w := doJSON(r, "GET", "/api/providers/p1/models", "")
	if w.Code != 200 {
		t.Fatalf("get: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || len(rows[0].Endpoints) != 2 {
		t.Fatalf("endpoints not taken from the adapter: %s", w.Body.String())
	}
	// key is what the breaker registry uses; name is only what the adapter
	// wrote, and is empty when it named nothing.
	if got := rows[0].Endpoints[1].Key; got != "anthropic:/anthropic/v1/messages" {
		t.Fatalf("endpoint key %q, want the breaker's key", got)
	}
	if got := rows[0].Endpoints[1].Name; got != "" {
		t.Fatalf("endpoint name %q, want the declared name (empty here)", got)
	}
}

// A non-chat endpoint usually declares no format. The API must report that
// empty rather than inventing "openai": the page would otherwise label an
// image/video endpoint with a protocol the adapter never wrote.
func TestEndpointFormatIsOnlyWhatTheAdapterDeclared(t *testing.T) {
	_, r := newModelServer(t, map[string]*provider.Spec{
		"img": {APIVersion: 1, ID: "img", Name: "Images", BaseURL: "https://api.example.com",
			Models: []provider.ModelSpec{{
				ID: "gpt-image-2", Kind: "image",
				Endpoints: []provider.Endpoint{{Path: "/v1/images/generations"}},
			}}},
	})
	if w := doJSON(r, "POST", "/api/providers", `{"id":"p1","plugin_id":"img"}`); w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if w := doCSRF(r, "POST", "/api/providers/p1/models", `{"model_ids":["gpt-image-2"]}`); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}

	var rows []struct {
		Endpoints []struct {
			Name   string `json:"name"`
			Key    string `json:"key"`
			Format string `json:"format"`
		} `json:"endpoints"`
	}
	w := doJSON(r, "GET", "/api/providers/p1/models", "")
	if w.Code != 200 {
		t.Fatalf("get: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || len(rows[0].Endpoints) != 1 {
		t.Fatalf("unexpected rows: %s", w.Body.String())
	}
	ep := rows[0].Endpoints[0]
	if ep.Format != "" {
		t.Fatalf("format %q, want empty (the adapter declared none)", ep.Format)
	}
	if ep.Key != "openai:/v1/images/generations" {
		t.Fatalf("key %q, want the breaker's default-format key", ep.Key)
	}
}

// ModelViewJSON is the subset the test reads back.
type ModelViewJSON struct {
	ProviderID string `json:"provider_id"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Enabled    bool   `json:"enabled"`
}
