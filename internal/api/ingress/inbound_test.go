package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/store"
)

// TestAnthropicRouteAcceptsXAPIKey: Claude Code authenticates with x-api-key,
// not Authorization. The route must exist and the header must authenticate.
func TestAnthropicRouteAcceptsXAPIKey(t *testing.T) {
	s := newAuthServer(t)
	_, plain := seedKey(t, s.Store, store.KeyPurposeAPI)
	mux := gin.New()
	s.Routes(mux)

	// No upstream is reachable; reaching the engine (not 404/401) is the point.
	// The base fixture registers no model, so a model_not_found error still
	// proves the route and x-api-key auth ran before routing.
	req := httptest.NewRequest("POST", "/v1/messages",
		strings.NewReader(`{"model":"chat-z","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", plain)
	req.Header.Set("anthropic-version", "2023-06-01")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code == http.StatusUnauthorized {
		t.Fatalf("x-api-key was not accepted: %s", w.Body.String())
	}
	var body struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Type != "error" {
		t.Fatalf("want an Anthropic error envelope, got %d %s", w.Code, w.Body.String())
	}
}

// TestAnthropicErrorEnvelope: with a gateway key but no upstream, the answer
// must still be an Anthropic error envelope, not the OpenAI one.
func TestAnthropicErrorEnvelope(t *testing.T) {
	s := newAuthServer(t)
	_, plain := seedKey(t, s.Store, store.KeyPurposeAPI)
	mux := gin.New()
	s.Routes(mux)

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{}`))
	req.Header.Set("x-api-key", plain)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var body struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not JSON: %s", w.Body.String())
	}
	if body.Type != "error" || body.Error.Type == "" {
		t.Fatalf("want an Anthropic error envelope, got %s", w.Body.String())
	}
}

// TestResponsesErrorEnvelope: /v1/responses answers in the Responses shape.
func TestResponsesErrorEnvelope(t *testing.T) {
	s := newAuthServer(t)
	_, plain := seedKey(t, s.Store, store.KeyPurposeAPI)
	mux := gin.New()
	s.Routes(mux)

	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+plain)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	var body struct {
		Error struct {
			Message string `json:"message"`
			Param   any    `json:"param"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not JSON: %s", w.Body.String())
	}
	if body.Error.Message == "" {
		t.Fatalf("want a Responses error envelope, got %s", w.Body.String())
	}
}

// TestCountTokensAnswers: count_tokens is local and must not need an upstream.
func TestCountTokensAnswers(t *testing.T) {
	s := newAuthServer(t)
	_, plain := seedKey(t, s.Store, store.KeyPurposeAPI)
	mux := gin.New()
	s.Routes(mux)

	req := httptest.NewRequest("POST", "/v1/messages/count_tokens",
		strings.NewReader(`{"model":"chat-z","messages":[{"role":"user","content":"hello world"}]}`))
	req.Header.Set("x-api-key", plain)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		InputTokens int64 `json:"input_tokens"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.InputTokens <= 0 {
		t.Fatalf("input_tokens %d", body.InputTokens)
	}
}
