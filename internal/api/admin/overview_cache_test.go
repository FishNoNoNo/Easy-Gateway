package admin

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/cache"
	"github.com/FishNoNoNo/Easy-Gateway/internal/retry"
	"github.com/FishNoNoNo/Easy-Gateway/internal/router"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
	"github.com/gin-gonic/gin"
)

// TestOverviewCacheRoundTrip covers the read-through cache around the overview
// aggregates: the second request is served from the cache, scope is part of
// the key (a different user never sees a cached payload), and the live fields
// are never stored in the cache entry.
func TestOverviewCacheRoundTrip(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, r := range []*store.Request{
		{
			TraceID: "ovc-a", InstanceID: "i", UserID: "u-cache-a", PublicModel: "m1",
			Kind: "chat", ProviderID: "p1", Status: "success",
			CreatedAt: now, Currency: "USD", BillingState: "settled",
		},
		{
			TraceID: "ovc-b", InstanceID: "i", UserID: "u-cache-b", PublicModel: "m2",
			Kind: "chat", ProviderID: "p1", Status: "success",
			CreatedAt: now, Currency: "USD", BillingState: "settled",
		},
	} {
		if err := st.InsertRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	mem := cache.NewMemory(8)
	s := &Server{
		Log: testLog(), Tokens: testTokenConfig, Pepper: "pepper", Store: st,
		Breaker: retry.NewBreaker(retry.DefaultBreakerConfig()), Router: router.New(),
		StatsCache: mem, StatsCacheTTL: time.Minute,
	}
	r := gin.New()
	s.Routes(r)

	get := func(uid string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/overview?range=24h", nil)
		if uid != "" {
			req.URL.RawQuery += "&user_id=" + uid
		}
		req.AddCookie(authCookie(t, uid, "admin"))
		r.ServeHTTP(w, req)
		return w
	}

	// First call for u-cache-a populates the cache; second serves the hit.
	w1 := get("u-cache-a")
	if w1.Code != 200 {
		t.Fatalf("first overview failed: %d %s", w1.Code, w1.Body.String())
	}
	w2 := get("u-cache-a")
	if w2.Code != 200 {
		t.Fatalf("second overview failed: %d %s", w2.Code, w2.Body.String())
	}
	if w1.Body.String() != w2.Body.String() {
		t.Fatalf("cached payload differs from fresh:\nfresh=%s\ncached=%s", w1.Body.String(), w2.Body.String())
	}
	var got struct {
		Summary struct {
			Requests int64 `json:"requests"`
		} `json:"summary"`
		Heatmap []store.ActivityCell `json:"heatmap"`
		Flows   []store.FlowRow      `json:"flows"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Summary.Requests != 1 {
		t.Fatalf("scoped requests = %d, want 1", got.Summary.Requests)
	}
	if got.Heatmap == nil || got.Flows == nil {
		t.Fatalf("heatmap/flows must be arrays, got %v / %v", got.Heatmap, got.Flows)
	}

	// The payload stored under u-cache-a's key must not carry the live
	// per-request fields, so their stale values can never be replayed.
	raw, ok := mem.Get(ctx, "eg:overview:v1:24h:u-cache-a:admin")
	if !ok {
		t.Fatal("overview aggregates were not cached under the expected key")
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	for _, live := range []string{"breakers", "routing"} {
		if _, present := stored[live]; present {
			t.Fatalf("live field %q must not be cached", live)
		}
	}

	// A different scope is a cache miss: the cached payload for u-cache-a
	// must never answer for u-cache-b.
	wb := get("u-cache-b")
	if wb.Code != 200 {
		t.Fatalf("other-scope overview failed: %d", wb.Code)
	}
	var gotB struct {
		Summary struct {
			Requests int64 `json:"requests"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(wb.Body.Bytes(), &gotB); err != nil {
		t.Fatal(err)
	}
	if gotB.Summary.Requests != 1 {
		t.Fatalf("u-cache-b requests = %d, want 1", gotB.Summary.Requests)
	}
	if _, ok := mem.Get(ctx, "eg:overview:v1:24h:u-cache-b:admin"); !ok {
		t.Fatal("u-cache-b's payload should have its own cache entry")
	}
}

// TestOverviewCacheDisabledByDefault guards the opt-in contract: with no TTL,
// nothing is written to the cache.
func TestOverviewCacheDisabledByDefault(t *testing.T) {
	st := testStore(t)
	s := &Server{
		Log: testLog(), Tokens: testTokenConfig, Pepper: "pepper", Store: st,
		Breaker: retry.NewBreaker(retry.DefaultBreakerConfig()), Router: router.New(),
		StatsCache: cache.NewMemory(4), StatsCacheTTL: 0,
	}
	r := gin.New()
	s.Routes(r)

	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/overview?range=24h", nil)
	req.AddCookie(authCookie(t, "u-cache-a", "admin"))
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("overview failed: %d %s", w.Code, w.Body.String())
	}
	if _, ok := s.StatsCache.Get(context.Background(), "eg:overview:v1:24h:u-cache-a:admin"); ok {
		t.Fatal("cache must stay empty when StatsCacheTTL is zero")
	}
}
