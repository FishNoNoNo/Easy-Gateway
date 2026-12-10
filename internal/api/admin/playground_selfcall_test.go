package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/gin-gonic/gin"
)

// newPlaygroundServer mounts the playground routes behind a fake session, with
// a real store so the test key can be minted. self is the base URL the server
// should use for its own /v1 calls.
func newPlaygroundServer(t *testing.T, self string) (*Server, *gin.Engine) {
	t.Helper()
	box, err := secure.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		Log: testLog(), Tokens: testTokenConfig, Pepper: "pepper",
		Store: testStore(t), Box: box,
		TestKeySecret: secure.TestKeySecret(make([]byte, 32)),
		SelfURL:       self,
	}
	r := gin.New()
	g := r.Group("/api", func(c *gin.Context) {
		c.Set(ctxSessionKey, &Session{UserID: "u1", Role: RoleUser})
		c.Next()
	})
	g.POST("/playground/proxy", s.handlePlaygroundProxy)
	g.POST("/playground/stream", s.handlePlaygroundStream)
	g.GET("/playground/images/:id", s.handlePlaygroundImageGet)
	return s, r
}

// A TLS edge that redirects plain http to https, like the production ingress.
// A forwarded POST replayed as a GET answers 404, which is exactly the
// production symptom. The gateway must never send its self-call here.
func newRedirectingEdge(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	hits := 0
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "https://"+r.Host+r.URL.Path, http.StatusMovedPermanently)
	}))
	t.Cleanup(edge.Close)
	return edge, &hits
}

// The gateway's real /v1 surface: it must see the request itself.
func newGatewayStub(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	hits := 0
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer sk-eg-") {
			t.Errorf("self-call missing bearer: %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get(secure.TestKeyHeader) == "" {
			t.Error("self-call missing test-key proof")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"job-1","status":"completed"}`))
	}))
	t.Cleanup(stub.Close)
	return stub, &hits
}

func TestPlaygroundProxyCallsSelfURLNotInboundHost(t *testing.T) {
	edge, edgeHits := newRedirectingEdge(t)
	gateway, gatewayHits := newGatewayStub(t)
	_, r := newPlaygroundServer(t, gateway.URL)

	// The browser reaches the admin API through the edge's host.
	req := httptest.NewRequest(http.MethodPost, "/api/playground/proxy",
		strings.NewReader(`{"path":"/v1/images/generations","payload":{"model":"m","prompt":"x"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = strings.TrimPrefix(edge.URL, "http://")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if *edgeHits != 0 {
		t.Fatalf("self-call went to the inbound host %d time(s); it must go to SelfURL", *edgeHits)
	}
	if *gatewayHits != 1 {
		t.Fatalf("gateway saw %d self-call(s), want 1", *gatewayHits)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "job-1") {
		t.Fatalf("body not relayed: %s", w.Body.String())
	}
}

func TestPlaygroundProxyUsesInboundHostAsFallback(t *testing.T) {
	// Without SelfURL (embedded tests, single host) the inbound host is used,
	// which keeps the old single-binary behaviour working.
	gateway, hits := newGatewayStub(t)
	_, r := newPlaygroundServer(t, "")

	req := httptest.NewRequest(http.MethodPost, "/api/playground/proxy",
		strings.NewReader(`{"path":"/v1/images/generations","payload":{"model":"m"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = strings.TrimPrefix(gateway.URL, "http://")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if *hits != 1 {
		t.Fatalf("gateway saw %d call(s), want 1", *hits)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", w.Code)
	}
}

func TestPlaygroundImageGetCallsSelfURL(t *testing.T) {
	edge, edgeHits := newRedirectingEdge(t)
	gateway, gatewayHits := newGatewayStub(t)
	_, r := newPlaygroundServer(t, gateway.URL)

	req := httptest.NewRequest(http.MethodGet, "/api/playground/images/job-1", nil)
	req.Host = strings.TrimPrefix(edge.URL, "http://")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if *edgeHits != 0 {
		t.Fatalf("poll went to the inbound host %d time(s)", *edgeHits)
	}
	if *gatewayHits != 1 {
		t.Fatalf("gateway saw %d poll(s), want 1", *gatewayHits)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", w.Code)
	}
}

func TestPlaygroundStreamCallsSelfURL(t *testing.T) {
	edge, edgeHits := newRedirectingEdge(t)
	gateway, gatewayHits := newGatewayStub(t)
	_, r := newPlaygroundServer(t, gateway.URL)

	req := httptest.NewRequest(http.MethodPost, "/api/playground/stream",
		strings.NewReader(`{"path":"/v1/chat/completions","payload":{"model":"m"}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Host = strings.TrimPrefix(edge.URL, "http://")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if *edgeHits != 0 {
		t.Fatalf("stream went to the inbound host %d time(s)", *edgeHits)
	}
	if *gatewayHits != 1 {
		t.Fatalf("gateway saw %d stream(s), want 1", *gatewayHits)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", w.Code)
	}
}
