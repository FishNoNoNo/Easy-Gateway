package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// geminiAdapterUpstream declares a Gemini endpoint with the {model} placeholder
// so one path serves every model.
const geminiUpstreamAdapter = `defineProvider({
  apiVersion: 1, id: 'gm', name: 'GM', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'gemini-2.5-pro', kind: 'chat',
    endpoints: [{ format: 'gemini', path: '/v1beta/models/{model}:generateContent' }],
    pricing: { inputPerMTok: 1, outputPerMTok: 2 }
  }]
})`

// TestGeminiClientToGeminiUpstream drives the full loop: a Gemini client posts
// generateContent, the gateway routes it to a Gemini-shaped upstream, and the
// answer comes back in Gemini's shape. The upstream must never see chat
// `messages`.
func TestGeminiClientToGeminiUpstream(t *testing.T) {
	var seen map[string]any
	var sawModelInPath bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seen)
		if strings.Contains(r.URL.Path, "gemini-2.5-pro:generateContent") {
			sawModelInPath = true
		}
		if _, ok := seen["contents"]; !ok {
			t.Errorf("gemini upstream got no contents: %s", raw)
		}
		if _, ok := seen["messages"]; ok {
			t.Errorf("chat messages reached a gemini upstream: %s", raw)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"responseId":"r1","candidates":[{"content":{"role":"model","parts":[{"text":"hello from gemini"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":3}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"gm": geminiUpstreamAdapter}, up.URL)
	resp, body := postInbound(t, h, "/v1beta/models/gemini-2.5-pro:generateContent",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		map[string]string{"Authorization": "Bearer " + h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if !sawModelInPath {
		t.Fatalf("upstream did not receive the model in the path")
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("not JSON: %s", body)
	}
	cands := out["candidates"].([]any)
	parts := cands[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	if parts[0].(map[string]any)["text"] != "hello from gemini" {
		t.Fatalf("gemini answer not returned: %s", body)
	}
}

// TestGeminiClientToChatUpstream is the cross-protocol case: a Gemini client
// reaches an OpenAI-shaped upstream. The gateway converts the request to chat
// and the answer back to Gemini's shape.
func TestGeminiClientToChatUpstream(t *testing.T) {
	var seen map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seen)
		if _, ok := seen["messages"]; !ok {
			t.Errorf("chat upstream got no messages: %s", raw)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"x","choices":[{"index":0,"message":{"role":"assistant","content":"hello from chat"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":3}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"z": zeroJSAdapter}, up.URL)
	resp, body := postInbound(t, h, "/v1beta/models/chat-z:generateContent",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		map[string]string{"x-goog-api-key": h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("not JSON: %s", body)
	}
	parts := out["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	if parts[0].(map[string]any)["text"] != "hello from chat" {
		t.Fatalf("chat answer not converted to gemini: %s", body)
	}
}

// TestGeminiStreamToClient: a chat upstream's SSE stream is rendered as Gemini
// SSE events.
func TestGeminiStreamToClient(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for _, f := range []string{
			`data: {"choices":[{"delta":{"content":"he"}}]}`,
			`data: {"choices":[{"delta":{"content":"llo"}}]}`,
			`data: [DONE]`,
		} {
			_, _ = io.WriteString(w, f+"\n\n")
			fl.Flush()
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"z": zeroJSAdapter}, up.URL)
	resp, body := postInbound(t, h, "/v1beta/models/chat-z:streamGenerateContent?alt=sse",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		map[string]string{"Authorization": "Bearer " + h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type %q", ct)
	}
	var texts []string
	for _, line := range strings.Split(string(body), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			continue
		}
		var doc map[string]any
		if json.Unmarshal([]byte(payload), &doc) != nil {
			continue
		}
		cands, _ := doc["candidates"].([]any)
		if len(cands) == 0 {
			continue
		}
		parts, _ := cands[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
		for _, p := range parts {
			if txt, ok := p.(map[string]any)["text"].(string); ok {
				texts = append(texts, txt)
			}
		}
	}
	if strings.Join(texts, "") != "hello" {
		t.Fatalf("streamed text %v (body %s)", texts, body)
	}
}

// TestGeminiCountTokens: the local estimate route answers without an upstream
// call.
func TestGeminiCountTokens(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("countTokens must not call upstream")
	}))
	defer up.Close()
	h := newHarness(t, map[string]string{"z": zeroJSAdapter}, up.URL)
	resp, body := postInbound(t, h, "/v1beta/models/chat-z:countTokens",
		`{"contents":[{"role":"user","parts":[{"text":"hello world"}]}]}`,
		map[string]string{"Authorization": "Bearer " + h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out["totalTokens"].(float64) < 1 {
		t.Fatalf("totalTokens %v", out["totalTokens"])
	}
}
