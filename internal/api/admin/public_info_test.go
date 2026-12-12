package admin

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/store"
	"github.com/gin-gonic/gin"
)

// TestPublicInfoIsUnauthenticatedAndAnonymous covers the landing page's data
// source: it must answer without a session and must never leak identities,
// addresses or key material.
func TestPublicInfoIsUnauthenticatedAndAnonymous(t *testing.T) {
	st := testStore(t)
	ctx := t.Context()
	now := time.Now().UTC()

	// One provider with two models, one of them aliased.
	if err := st.CreateProvider(ctx, &store.Provider{
		ID: "p1", DisplayName: "P1", PluginID: "plug", Enabled: true,
	}, nil); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*store.Model{
		{ProviderID: "p1", ID: "upstream-a", Alias: "chat-a", Kind: "chat", Enabled: true},
		{ProviderID: "p1", ID: "upstream-b", Kind: "embedding", Enabled: true},
	} {
		if err := st.UpsertModel(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.InsertRequest(ctx, &store.Request{
		TraceID: "t1", InstanceID: "i", UserID: "u-secret@example.com",
		PublicModel: "chat-a", Kind: "chat", ProviderID: "p1",
		Status: "success", CreatedAt: now, Currency: "USD", BillingState: "settled",
	}); err != nil {
		t.Fatal(err)
	}

	s := &Server{Log: testLog(), Tokens: testTokenConfig, Store: st}
	r := gin.New()
	g := r.Group("/api")
	g.GET("/public/info", s.handlePublicInfo)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/public/info", nil))
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, leak := range []string{"u-secret@example.com", "upstream-a", "upstream-b"} {
		if strings.Contains(body, leak) {
			t.Fatalf("public info leaked %q: %s", leak, body)
		}
	}

	var got struct {
		Providers    int      `json:"providers"`
		Models       int      `json:"models"`
		Kinds        int      `json:"kinds"`
		KindNames    []string `json:"kind_names"`
		Requests     int64    `json:"requests_total"`
		Users        int64    `json:"users"`
		BasePath     string   `json:"base_path"`
		Version      string   `json:"version"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Providers != 1 || got.Models != 2 || got.Kinds != 2 {
		t.Fatalf("catalogue shape wrong: %+v", got)
	}
	if got.Requests != 1 || got.Users != 1 {
		t.Fatalf("traffic totals wrong: %+v", got)
	}
	if got.BasePath != "/v1" || got.Version == "" {
		t.Fatalf("missing base path or version: %+v", got)
	}
	if len(got.KindNames) != 2 {
		t.Fatalf("kind names wrong: %v", got.KindNames)
	}
}
