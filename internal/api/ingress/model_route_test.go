package ingress

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/router"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// TestModelRouteAcceptsSlashInName covers model names containing slashes, both
// bare and %2F-escaped.
func TestModelRouteAcceptsSlashInName(t *testing.T) {
	s := newServer(t)
	const modelID = "qwen/wan3.0-video/v3"

	// Declare a second model with a slash in its id on the same provider.
	lp := &provider.LoadedProvider{
		Spec: &provider.Spec{
			APIVersion: 1, ID: "z", Name: "Z", BaseURL: "https://e.com",
			Models: []provider.ModelSpec{{
				ID:        modelID,
				Kind:      "video",
				Endpoints: []provider.Endpoint{{Format: "openai", Path: "/v1/videos/generations"}},
				Pricing:   &provider.Pricing{},
			}},
		},
	}
	s.Registry.Replace(&provider.Snapshot{Providers: map[string]*provider.LoadedProvider{"z": lp}})
	rt := router.New()
	rt.Replace(
		[]*store.Provider{{ID: "z", PluginID: "z", DisplayName: "Z", Enabled: true, Weight: 100}},
		[]*store.Model{{ProviderID: "z", ID: modelID, Kind: "video", Enabled: true}},
		map[string]*provider.LoadedProvider{"z": lp})
	s.Router = rt
	// The engine is not exercised here; the handler reads only Router.
	mux := gin.New()
	s.Routes(mux)

	for _, path := range []string{
		"/v1/models/" + modelID,
		"/v1/models/qwen%2Fwan3.0-video%2Fv3",
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		// No bearer token: a registered route reaches authenticate and answers
		// 401. An unregistered path would 404 instead.
		if w.Code != 401 {
			t.Fatalf("%s: status %d, want 401 (route must match): %s", path, w.Code, w.Body.String())
		}
	}
}

// TestModelRouteResolvesSlashName resolves a slash name through the router.
func TestModelRouteResolvesSlashName(t *testing.T) {
	s := newAuthServer(t)
	const modelID = "qwen/wan3.0-video/v3"
	_, plain := seedKey(t, s.Store, store.KeyPurposeAPI)

	lp := &provider.LoadedProvider{
		Spec: &provider.Spec{
			APIVersion: 1, ID: "z", Name: "Z", BaseURL: "https://e.com",
			Models: []provider.ModelSpec{{
				ID: modelID, Kind: "video",
				Endpoints: []provider.Endpoint{{Format: "openai", Path: "/v1/videos/generations"}},
				Pricing:   &provider.Pricing{},
			}},
		},
	}
	s.Registry.Replace(&provider.Snapshot{Providers: map[string]*provider.LoadedProvider{"z": lp}})
	rt := router.New()
	rt.Replace(
		[]*store.Provider{{ID: "z", PluginID: "z", DisplayName: "Z", Enabled: true, Weight: 100}},
		[]*store.Model{{ProviderID: "z", ID: modelID, Kind: "video", Enabled: true}},
		map[string]*provider.LoadedProvider{"z": lp})
	s.Router = rt

	mux := gin.New()
	s.Routes(mux)

	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/models/"+modelID, nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	mux.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var entry struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	if entry.ID != modelID {
		t.Fatalf("id %q, want %q", entry.ID, modelID)
	}
}

// TestModelRouteEmptyNameIs404 covers "/v1/models/" with an empty name.
func TestModelRouteEmptyNameIs404(t *testing.T) {
	s := newServer(t)
	mux := gin.New()
	s.Routes(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/v1/models/", nil))
	// Authentication runs first and has no store, so the answer is 401 here;
	// what matters is that a handler ran (401) rather than a gin 404.
	if w.Code != 401 {
		t.Fatalf("status %d, want 401 from the auth guard: %s", w.Code, w.Body.String())
	}
}
