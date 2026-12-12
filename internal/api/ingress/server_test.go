package ingress

import (
	"github.com/gin-gonic/gin"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/auth"
	"github.com/easy-gateway/easy-gateway/internal/engine"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/retry"
	"github.com/easy-gateway/easy-gateway/internal/router"
	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

func testLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newServer(t *testing.T) *Server {
	t.Helper()
	reg := provider.NewRegistry()
	lp := &provider.LoadedProvider{
		Spec: &provider.Spec{
			APIVersion: 1, ID: "z", Name: "Z", BaseURL: "https://e.com",
			Models: []provider.ModelSpec{{
				ID: "chat-z", Kind: "chat",
				Endpoints: []provider.Endpoint{{Format: "openai", Path: "/v1/chat/completions"}},
				Pricing:   &provider.Pricing{},
				Caps:      &provider.Caps{Stream: true},
			}},
		},
	}
	reg.Replace(&provider.Snapshot{Providers: map[string]*provider.LoadedProvider{"z": lp}})
	rt := router.New()
	rt.Replace(
		[]*store.Provider{{ID: "z", DisplayName: "Z", Enabled: true, Weight: 100}},
		[]*store.Model{{ProviderID: "z", ID: "chat-z", Kind: "chat", Enabled: true}},
		map[string]*provider.LoadedProvider{"z": lp})

	eng := engine.New(engine.Config{
		Registry: reg, Router: rt, Keys: keypool.NewStatic(nil),
		Breaker: retry.NewBreaker(retry.DefaultBreakerConfig()),
		Auth:    auth.New(nil, nil, nil, nil),
		Log:     testLog(), MaxAttempts: 1, UpstreamTO: time.Second, ClientTO: time.Second,
	})
	return &Server{
		Engine: eng, Router: rt, Registry: reg, Log: testLog(),
		Pepper: "pepper",
		Limits: Limits{JSON: 1 << 20, Multipart: 1 << 20},
	}
}

func TestMissingAuthIs401(t *testing.T) {
	s := newServer(t)
	mux := gin.New()
	s.Routes(mux)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"chat-z"}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("status %d", w.Code)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if body.Error.Code != "missing_api_key" {
		t.Fatalf("code %q", body.Error.Code)
	}
}

func TestModelsRequiresAuth(t *testing.T) {
	s := newServer(t)
	mux := gin.New()
	s.Routes(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/v1/models", nil))
	if w.Code != 401 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestRawRouteRegistered(t *testing.T) {
	s := newServer(t)
	mux := gin.New()
	s.Routes(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/v1/raw/nope/foo", strings.NewReader("{}")))
	if w.Code == http.StatusNotFound {
		t.Fatal("raw route not registered")
	}
}

func TestErrorEnvelopeShape(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	writeError(c, protocol.NewError(protocol.ClassInvalidRequest, "missing_model", "model is required"))
	if w.Code != 400 {
		t.Fatalf("status %d", w.Code)
	}
	var body struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Type != "invalid_request_error" || body.Error.Code != "missing_model" {
		t.Fatalf("envelope %+v", body)
	}
}

func TestWriteStreamFrames(t *testing.T) {
	ch := make(chan protocol.StreamEvent, 2)
	ch <- protocol.StreamEvent{Data: []byte(`{"a":1}`)}
	ch <- protocol.StreamEvent{Event: "error", Data: []byte(`{"b":2}`)}
	close(ch)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	writeStream(c, engine.Result{Status: 200, Stream: ch})
	out := w.Body.String()
	if !strings.Contains(out, `data: {"a":1}`) {
		t.Fatalf("missing plain frame: %q", out)
	}
	if !strings.Contains(out, "event: error") {
		t.Fatalf("missing event name: %q", out)
	}
	if w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", w.Header().Get("Content-Type"))
	}
}

// TestWriteStreamKeepAliveIsComment: the keep-alive must leave as an SSE
// comment. Written as a data field it reaches the client's JSON decoder, which
// fails the whole stream ("malformed server-sent event JSON").
func TestWriteStreamKeepAliveIsComment(t *testing.T) {
	ch := make(chan protocol.StreamEvent, 1)
	ch <- protocol.StreamEvent{Comment: "ping"}
	close(ch)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	writeStream(c, engine.Result{Status: 200, Stream: ch})
	if got := w.Body.String(); got != ": ping\n\n" {
		t.Fatalf("keep-alive frame %q, want an SSE comment", got)
	}
}

// TestWriteStreamSplitsMultiLineData: an SSE data field cannot contain a raw
// newline, or the client sees a truncated payload.
func TestWriteStreamSplitsMultiLineData(t *testing.T) {
	ch := make(chan protocol.StreamEvent, 1)
	ch <- protocol.StreamEvent{Data: []byte("{\"a\":\n1}")}
	close(ch)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	writeStream(c, engine.Result{Status: 200, Stream: ch})
	if got := w.Body.String(); got != "data: {\"a\":\ndata: 1}\n\n" {
		t.Fatalf("multi-line data frame %q", got)
	}
}

func TestGatewayKeyMintIsDeterministic(t *testing.T) {
	k, err := secure.MintGatewayKey("pepper")
	if err != nil {
		t.Fatal(err)
	}
	if k.Hash != secure.HashGatewayKey("pepper", k.Plaintext) {
		t.Fatal("hash mismatch")
	}
	if strings.HasPrefix(k.Plaintext, "sk-eg-") == false {
		t.Fatalf("unexpected key format: %s", k.Plaintext)
	}
}
