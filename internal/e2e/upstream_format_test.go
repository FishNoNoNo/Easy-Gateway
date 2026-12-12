package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// multiEndpointAdapter declares both an openai and a responses endpoint. Which
// one the engine picks is decided by the client's format, not file order.
const multiEndpointAdapter = `defineProvider({
  apiVersion: 1, id: 'me', name: 'ME', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'chat-me', kind: 'chat',
    endpoints: [
      { format: 'openai',    path: '/v1/chat/completions' },
      { format: 'responses', path: '/v1/responses' }
    ],
    pricing: { inputPerMTok: 1, outputPerMTok: 2 }
  }]
})`

// responsesUpstream answers both styles and reports which was hit.
func responsesUpstream(t *testing.T, openaiHits, responsesHits *int32, seen *map[string]any) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if seen != nil {
			*seen = body
		}
		switch r.URL.Path {
		case "/v1/responses":
			atomic.AddInt32(responsesHits, 1)
			if _, ok := body["input"]; !ok {
				t.Errorf("responses upstream got no input: %s", raw)
			}
			if _, ok := body["messages"]; ok {
				t.Error("responses upstream received messages (wrong wire shape)")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
			  "id":"resp_1","object":"response","status":"completed",
			  "output":[{"type":"message","role":"assistant",
			    "content":[{"type":"output_text","text":"hello from responses"}]}],
			  "usage":{"input_tokens":9,"output_tokens":3}
			}`))
		case "/v1/chat/completions":
			atomic.AddInt32(openaiHits, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
			  "id":"c1","object":"chat.completion","model":"chat-me",
			  "choices":[{"index":0,"message":{"role":"assistant","content":"hello from chat"},"finish_reason":"stop"}],
			  "usage":{"prompt_tokens":9,"completion_tokens":3}
			}`))
		default:
			w.WriteHeader(404)
		}
	}))
}

// TestSameFormatEndpointChosenFirst: a Responses client must reach the
// responses endpoint even though it is declared second.
func TestSameFormatEndpointChosenFirst(t *testing.T) {
	var openaiHits, responsesHits int32
	var seen map[string]any
	up := responsesUpstream(t, &openaiHits, &responsesHits, &seen)
	defer up.Close()
	h := newHarness(t, map[string]string{"me": multiEndpointAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/responses", `{"model":"chat-me","input":"hi"}`,
		map[string]string{"Authorization": "Bearer " + h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if responsesHits != 1 || openaiHits != 0 {
		t.Fatalf("hits: openai=%d responses=%d, want the responses endpoint only", openaiHits, responsesHits)
	}
	// The upstream received a Responses body, not a chat one.
	if _, ok := seen["input"]; !ok {
		t.Fatalf("upstream body %v", seen)
	}
	// And the client's answer is Responses-shaped.
	var out struct {
		Object string `json:"object"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Object != "response" {
		t.Fatalf("answer %s", body)
	}
}

// TestOpenAIClientStillUsesOpenAIPath: the same adapter must keep serving an
// OpenAI client through the openai endpoint.
func TestOpenAIClientStillUsesOpenAIPath(t *testing.T) {
	var openaiHits, responsesHits int32
	up := responsesUpstream(t, &openaiHits, &responsesHits, nil)
	defer up.Close()
	h := newHarness(t, map[string]string{"me": multiEndpointAdapter}, up.URL)

	resp, body := h.post(t, "/v1/chat/completions", `{"model":"chat-me","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if openaiHits != 1 || responsesHits != 0 {
		t.Fatalf("hits: openai=%d responses=%d", openaiHits, responsesHits)
	}
	if !strings.Contains(string(body), "hello from chat") {
		t.Fatalf("body %s", body)
	}
}

// TestSameFormatForwardsClientFieldsVerbatim: the full loop. A Responses client
// sends fields the canonical shape has no slot for (store, reasoning); the
// same-format upstream must receive them, and the client must get the upstream's
// native Responses answer rather than a canonical-then-rendered one.
func TestSameFormatForwardsClientFieldsVerbatim(t *testing.T) {
	var seen map[string]any
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		seen = body
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
		  "id":"resp_upstream","object":"response","status":"completed",
		  "output":[{"type":"message","role":"assistant",
		    "content":[{"type":"output_text","text":"native answer"}]}],
		  "usage":{"input_tokens":4,"output_tokens":2}
		}`))
	}))
	defer up.Close()
	h := newHarness(t, map[string]string{"me": multiEndpointAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/responses", `{
	  "model":"chat-me","input":"hi",
	  "store":true,"reasoning":{"effort":"high"}
	}`, map[string]string{"Authorization": "Bearer " + h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}

	mu.Lock()
	got := seen
	mu.Unlock()
	if got == nil {
		t.Fatal("upstream saw no body")
	}
	if got["store"] != true {
		t.Fatalf("store not forwarded: %v", got)
	}
	if got["reasoning"] == nil {
		t.Fatalf("reasoning not forwarded: %v", got)
	}
	if _, ok := got["input"]; !ok {
		t.Fatalf("input missing: %v", got)
	}
	if _, ok := got["messages"]; ok {
		t.Fatalf("client's Responses body was converted to chat: %v", got)
	}

	// The client's answer is the upstream's own response object.
	var out struct {
		ID     string `json:"id"`
		Object string `json:"object"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Object != "response" {
		t.Fatalf("answer %s", body)
	}
	if out.ID != "resp_upstream" {
		t.Fatalf("answer id %q, want the upstream's own id (no re-render)", out.ID)
	}
}

// TestSameFormatStreamPassesThrough: a same-format stream reaches the client
// with the upstream's native event names, not canonical chat chunks.
func TestSameFormatStreamPassesThrough(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":3}}}\n\n")
	}))
	defer up.Close()
	h := newHarness(t, map[string]string{"me": multiEndpointAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/responses", `{"model":"chat-me","input":"hi","stream":true}`,
		map[string]string{"Authorization": "Bearer " + h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	got := string(body)
	if !strings.Contains(got, "response.output_text.delta") {
		t.Fatalf("native event missing:\n%s", got)
	}
	// Chat chunk shape would prove a canonical round trip happened.
	if strings.Contains(got, "chat.completion.chunk") {
		t.Fatalf("stream was converted to canonical chunks:\n%s", got)
	}

	// Usage must still be billed from the native stream.
	want := int64(7*1 + 3*2)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && h.usedMicros(t) != want {
		time.Sleep(20 * time.Millisecond)
	}
	if got := h.usedMicros(t); got != want {
		t.Fatalf("charged %d, want %d", got, want)
	}
}

// TestResponsesUpstreamStreamBillsUsage: a streamed Responses answer must bill
// the input/output tokens it reported. The converter owns the usage (it arrives
// inside response.completed), so a missing capture would charge nothing.
func TestResponsesUpstreamStreamBillsUsage(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1000,\"output_tokens\":500}}}\n\n")
	}))
	defer up.Close()
	h := newHarness(t, map[string]string{"me": multiEndpointAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/responses", `{"model":"chat-me","input":"hi","stream":true}`,
		map[string]string{"Authorization": "Bearer " + h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	// pricing: inputPerMTok 1, outputPerMTok 2 → 1000*1 + 500*2 micro-USD.
	want := int64(1000*1 + 500*2)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && h.usedMicros(t) != want {
		time.Sleep(20 * time.Millisecond)
	}
	if got := h.usedMicros(t); got != want {
		t.Fatalf("charged %d micro-USD, want %d", got, want)
	}
}

// TestResponsesUpstreamStreamToResponsesClient: the full same-format path,
// streaming, with usage captured from the upstream's response.completed.
func TestResponsesUpstreamStreamToResponsesClient(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hel\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"lo\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")
	}))
	defer up.Close()
	h := newHarness(t, map[string]string{"me": multiEndpointAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/responses", `{"model":"chat-me","input":"hi","stream":true}`,
		map[string]string{"Authorization": "Bearer " + h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	got := string(body)
	if !strings.Contains(got, "response.output_text.delta") {
		t.Fatalf("no text delta events:\n%s", got)
	}
	if !strings.Contains(got, "response.completed") {
		t.Fatalf("no completion event:\n%s", got)
	}
}
