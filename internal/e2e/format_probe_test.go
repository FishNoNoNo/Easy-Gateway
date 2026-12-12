package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// formatProbeAdapter records what the hook sees on both sides. It writes its
// answer into the response body so the test can read it back without a second
// channel.
const formatProbeAdapter = `defineProvider({
  apiVersion: 1, id: 'fp', name: 'FP', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'chat-fp', kind: 'chat',
    endpoints: [{ format: 'anthropic', path: '/v1/messages' }],
    pricing: { inputPerMTok: 1, outputPerMTok: 2 }
  }],
  hooks: ['beforeRequestUpstream', 'beforeResponseClient'],
  beforeRequestUpstream(ctx) {
    ctx.state.seenClientFormat = ctx.client.format
    ctx.state.seenRequestFormat = ctx.request.format
  },
  beforeResponseClient(ctx) {
    return {
      id: 'x', object: 'chat.completion', model: 'chat-fp',
      choices: [{ index: 0, finish_reason: 'stop', message: {
        role: 'assistant',
        content: 'client=' + ctx.state.seenClientFormat + ' request=' + ctx.state.seenRequestFormat
      }}],
      usage: { prompt_tokens: 1, completion_tokens: 1 }
    }
  }
})`

// anthropicUpstream accepts a Messages request and answers in Messages shape.
func anthropicUpstream(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		dec := json.NewDecoder(r.Body)
		_ = dec.Decode(&body)
		if _, ok := body["messages"]; !ok {
			t.Errorf("anthropic upstream got no messages: %v", body)
		}
		if _, ok := body["max_tokens"]; !ok {
			t.Errorf("anthropic upstream got no max_tokens: %v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
		  "id":"msg_1","type":"message","role":"assistant",
		  "content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",
		  "usage":{"input_tokens":1,"output_tokens":1}
		}`))
	}))
}

// readOnlyHookAdapter has a hook that only reads ctx.client, never touches the
// body. A same-format call must still go through verbatim: the mere presence of
// a hook must not force the canonical round trip.
const readOnlyHookAdapter = `defineProvider({
  apiVersion: 1, id: 'ro', name: 'RO', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'chat-ro', kind: 'chat',
    endpoints: [{ format: 'anthropic', path: '/v1/messages' }],
    pricing: { inputPerMTok: 1, outputPerMTok: 2 }
  }],
  hooks: ['onClientRequest'],
  onClientRequest(ctx) {
    ctx.state.clientFormat = ctx.client.format
  }
})`

// TestReadOnlyHookKeepsDirectPath: an adapter hook that reads but does not edit
// the body must not lose the client's original bytes. Fields the canonical
// shape has no slot for still reach the upstream.
func TestReadOnlyHookKeepsDirectPath(t *testing.T) {
	var got map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dec := json.NewDecoder(r.Body)
		_ = dec.Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
		  "id":"msg_1","type":"message","role":"assistant",
		  "content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",
		  "usage":{"input_tokens":2,"output_tokens":1}
		}`))
	}))
	defer up.Close()
	h := newHarness(t, map[string]string{"ro": readOnlyHookAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/messages", `{
	  "model":"chat-ro","max_tokens":16,
	  "thinking":{"type":"enabled","budget_tokens":2048},
	  "system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],
	  "messages":[{"role":"user","content":"hi"}]
	}`, map[string]string{
		"x-api-key":    h.gatewayKey,
		"Content-Type": "application/json",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	// A canonical round trip would have dropped both of these.
	if got["thinking"] == nil {
		t.Fatalf("thinking dropped by a read-only hook: %v", got)
	}
	sys, _ := got["system"].([]any)
	if len(sys) == 0 {
		t.Fatalf("system blocks dropped: %v", got["system"])
	}
	if _, ok := sys[0].(map[string]any)["cache_control"]; !ok {
		t.Fatalf("cache_control dropped: %v", sys[0])
	}
}

// TestHooksSeeBothFormats: a hook can read the client protocol and the wire
// shape of the body it was handed, without guessing field names.
func TestHooksSeeBothFormats(t *testing.T) {
	up := anthropicUpstream(t)
	defer up.Close()
	h := newHarness(t, map[string]string{"fp": formatProbeAdapter}, up.URL)

	resp, body := postInbound(t, h, "/v1/messages", `{
	  "model":"chat-fp","max_tokens":16,"messages":[{"role":"user","content":"hi"}]
	}`, map[string]string{
		"x-api-key":    h.gatewayKey,
		"Content-Type": "application/json",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var out struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(body, &out); err != nil || len(out.Content) == 0 {
		t.Fatalf("answer %s", body)
	}
	// The adapter saw an anthropic client and an anthropic upstream body.
	want := "client=anthropic request=anthropic"
	if out.Content[0].Text != want {
		t.Fatalf("hook saw %q, want %q", out.Content[0].Text, want)
	}
}
