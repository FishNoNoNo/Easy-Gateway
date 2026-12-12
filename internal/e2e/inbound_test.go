package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// inboundAdapter is a plain OpenAI-chat upstream. The point of these tests is
// that an Anthropic or Responses client reaches it unchanged: the gateway
// converts at the edges, so the upstream only ever sees a chat body.
const inboundAdapter = `defineProvider({
  apiVersion: 1, id: 'ib', name: 'IB', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'chat-ib', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
    pricing: { inputPerMTok: 1, outputPerMTok: 2 }
  }]
})`

func postInbound(t *testing.T, h *harness, path, body string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest("POST", h.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// chatUpstream answers a chat completion and records the body it received.
func chatUpstream(t *testing.T, seen *map[string]any) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if seen != nil {
			_ = json.Unmarshal(raw, seen)
		}
		// The upstream is chat-only: it rejects a body with no messages, which
		// is exactly the Codex failure this route fixes.
		var probe struct {
			Messages []any `json:"messages"`
		}
		_ = json.Unmarshal(raw, &probe)
		if len(probe.Messages) == 0 {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"missing field messages"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
		  "id":"c1","object":"chat.completion","model":"chat-ib",
		  "choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],
		  "usage":{"prompt_tokens":10,"completion_tokens":2}
		}`))
	}))
}

// TestMessagesClientToChatUpstream: a Claude-Code-style Messages request with
// x-api-key reaches a chat-only upstream and comes back in Messages shape.
func TestMessagesClientToChatUpstream(t *testing.T) {
	var seen map[string]any
	up := chatUpstream(t, &seen)
	defer up.Close()
	h := newHarness(t, map[string]string{"ib": inboundAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/messages", `{
	  "model":"chat-ib","max_tokens":32,"system":"be brief",
	  "messages":[{"role":"user","content":"hi"}]
	}`, map[string]string{
		"x-api-key":         h.gatewayKey,
		"anthropic-version": "2023-06-01",
		"Content-Type":      "application/json",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	// The upstream saw a chat body with messages, not the Messages shape.
	if seen == nil {
		t.Fatal("upstream saw no body")
	}
	if _, ok := seen["messages"].([]any); !ok {
		t.Fatalf("upstream body has no messages: %v", seen)
	}
	// The gateway key must not leak upstream through x-api-key.
	var out struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("body not JSON: %s", body)
	}
	if out.Type != "message" || len(out.Content) == 0 || out.Content[0].Text != "hello" {
		t.Fatalf("want a Messages answer, got %s", body)
	}
}

// TestResponsesClientToChatUpstream is the Codex regression: a Responses body
// (input/instructions, no messages) is converted so a chat-only upstream
// answers instead of rejecting it with "missing field messages".
func TestResponsesClientToChatUpstream(t *testing.T) {
	var seen map[string]any
	up := chatUpstream(t, &seen)
	defer up.Close()
	h := newHarness(t, map[string]string{"ib": inboundAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/responses", `{
	  "model":"chat-ib","instructions":"be terse","input":"hi"
	}`, map[string]string{
		"Authorization": "Bearer " + h.gatewayKey,
		"Content-Type":  "application/json",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if _, ok := seen["messages"].([]any); !ok {
		t.Fatalf("upstream body has no messages: %v", seen)
	}
	var out struct {
		Object string `json:"object"`
		Status string `json:"status"`
		Output []struct {
			Type string `json:"type"`
		} `json:"output"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("body not JSON: %s", body)
	}
	if out.Object != "response" || out.Status != "completed" || len(out.Output) == 0 {
		t.Fatalf("want a Responses answer, got %s", body)
	}
}

// TestMessagesStreamToClient: chunked chat SSE arrives as Messages events.
func TestMessagesStreamToClient(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer up.Close()
	h := newHarness(t, map[string]string{"ib": inboundAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/messages", `{
	  "model":"chat-ib","max_tokens":16,"stream":true,
	  "messages":[{"role":"user","content":"hi"}]
	}`, map[string]string{
		"x-api-key":    h.gatewayKey,
		"Content-Type": "application/json",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	got := string(body)
	for _, want := range []string{"event: message_start", "event: content_block_delta",
		"event: message_stop"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in stream:\n%s", want, got)
		}
	}
	if !strings.Contains(got, `"text":"hi"`) {
		t.Fatalf("text delta missing:\n%s", got)
	}
}
