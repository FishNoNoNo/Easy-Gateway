package admin

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/store"
	"github.com/gin-gonic/gin"
)

// newRequestsServer mounts the request list behind a fixed session so the
// scoping and filtering can be exercised without minting tokens.
func newRequestsServer(t *testing.T, userID, role string) (*store.Store, *gin.Engine) {
	t.Helper()
	st := testStore(t)
	s := &Server{Log: testLog(), Tokens: testTokenConfig, Pepper: "pepper", Store: st}
	r := gin.New()
	g := r.Group("/api", func(c *gin.Context) {
		c.Set(ctxSessionKey, &Session{UserID: userID, Role: role})
		c.Next()
	})
	g.GET("/requests", s.handleRequests)
	g.GET("/requests/export", s.handleExportRequests)
	return st, r
}

// seedRequest inserts one record owned by userID and called with keyID.
func seedRequest(t *testing.T, st *store.Store, userID, keyID, trace string) {
	t.Helper()
	err := st.InsertRequest(t.Context(), &store.Request{
		TraceID: trace, InstanceID: "i", UserID: userID, GatewayKeyID: keyID,
		PublicModel: "m", Kind: "chat", Status: "success",
		CreatedAt: time.Now().UTC(), Currency: "USD", BillingState: "settled",
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestRequestsFilterByGatewayKey checks that one key's traffic can be listed
// on its own, and that narrowing by key composes with the user scope.
func TestRequestsFilterByGatewayKey(t *testing.T) {
	st, mux := newRequestsServer(t, "u1", RoleUser)

	// The same pair of keys under two accounts so a key filter that ignored
	// the user scope would leak a row.
	for _, row := range []struct{ user, key, trace string }{
		{"u1", "gk_a", "t-a1"}, {"u1", "gk_b", "t-b1"},
		{"u1", "gk_a", "t-a2"}, {"u2", "gk_a", "t-a-other"},
	} {
		seedRequest(t, st, row.user, row.key, row.trace)
	}

	cases := []struct {
		name  string
		query string
		total int
	}{
		{"one key", "?gateway_key_id=gk_a", 2},
		{"the other key", "?gateway_key_id=gk_b", 1},
		{"unknown key", "?gateway_key_id=gk_none", 0},
		{"key plus model", "?gateway_key_id=gk_a&model=m", 2},
		{"key plus wrong model", "?gateway_key_id=gk_a&model=nope", 0},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/requests"+c.query, nil))
		if w.Code != 200 {
			t.Fatalf("%s: status %d", c.name, w.Code)
		}
		var page struct {
			Total int64 `json:"total"`
			Items []struct {
				UserID       string `json:"user_id"`
				GatewayKeyID string `json:"gateway_key_id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if int(page.Total) != c.total {
			t.Errorf("%s: total %d want %d", c.name, page.Total, c.total)
		}
		for _, it := range page.Items {
			if it.UserID != "u1" {
				t.Errorf("%s: row of %q leaked into a non-admin's list", c.name, it.UserID)
			}
			if c.query == "?gateway_key_id=gk_a" && it.GatewayKeyID != "gk_a" {
				t.Errorf("%s: row of key %q in a gk_a list", c.name, it.GatewayKeyID)
			}
		}
	}
}
