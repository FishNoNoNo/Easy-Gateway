package endpoint

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

func anthropicSpec() *provider.Spec {
	return &provider.Spec{
		APIVersion: 1, ID: "anthropic", Name: "Anthropic",
		BaseURL: "https://api.anthropic.com",
		Headers: map[string]string{"anthropic-version": "2023-06-01"},
	}
}

func anthropicModel() provider.ModelSpec {
	return provider.ModelSpec{
		ID: "claude-sonnet-4-5", Kind: protocol.KindChat,
		Endpoints: []provider.Endpoint{{Format: "anthropic", Path: "/v1/messages"}},
		Pricing:   &provider.Pricing{},
	}
}

func TestBuildUpstreamOpenAIPassthrough(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://api.deepseek.com", Headers: map[string]string{"x-p": "1"}}
	model := provider.ModelSpec{ID: "deepseek-chat", Kind: protocol.KindChat}
	raw := []byte(`{"model":"client-name","messages":[{"role":"user","content":"hi"}],"temperature":0.3}`)
	req := &protocol.CanonicalRequest{Model: "client-name", Kind: protocol.KindChat, RawBody: raw}

	out, err := BuildUpstream(req, spec, model, provider.Endpoint{Format: "openai", Path: "/chat/completions"})
	if err != nil {
		t.Fatal(err)
	}
	if out.URL != "https://api.deepseek.com/chat/completions" {
		t.Fatalf("url %q", out.URL)
	}
	var body map[string]any
	if err := json.Unmarshal(out.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "deepseek-chat" {
		t.Fatalf("model not replaced: %v", body["model"])
	}
	if body["temperature"] != 0.3 {
		t.Fatal("temperature must be preserved")
	}
	if out.Headers["x-p"] != "1" {
		t.Fatal("provider header missing")
	}
}

func TestBuildUpstreamDefaultsDoNotOverride(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://e.com"}
	model := provider.ModelSpec{
		ID: "m", Kind: protocol.KindChat,
		Request: &provider.RequestRules{Defaults: map[string]any{"max_tokens": 8192, "top_k": 5}},
	}
	req := &protocol.CanonicalRequest{RawBody: []byte(`{"model":"x","max_tokens":100}`)}
	out, err := BuildUpstream(req, spec, model, provider.Endpoint{Format: "openai", Path: "/v1/x"})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(out.Body, &body)
	if body["max_tokens"].(float64) != 100 {
		t.Fatalf("default must not override explicit value: %v", body["max_tokens"])
	}
	if body["top_k"].(float64) != 5 {
		t.Fatal("default should be added when absent")
	}
}

func TestBuildUpstreamRemove(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://e.com"}
	model := provider.ModelSpec{
		ID: "o4-mini", Kind: protocol.KindChat,
		Request: &provider.RequestRules{Remove: []string{"temperature"}},
	}
	req := &protocol.CanonicalRequest{RawBody: []byte(`{"model":"x","temperature":1}`)}
	out, _ := BuildUpstream(req, spec, model, provider.Endpoint{Format: "openai", Path: "/v1/x"})
	var body map[string]any
	_ = json.Unmarshal(out.Body, &body)
	if _, ok := body["temperature"]; ok {
		t.Fatal("temperature should be removed")
	}
}

func TestBuildUpstreamOmittedFormatIsPassthrough(t *testing.T) {
	// format is only the chat-protocol shortcut; omitting it means openai
	// passthrough, which is what every non-chat kind wants anyway.
	spec := &provider.Spec{BaseURL: "https://e.com"}
	model := provider.ModelSpec{ID: "gpt-image-2", Kind: protocol.KindImage}
	raw := []byte(`{"model":"client-name","prompt":"a cat","size":"1024x1024"}`)
	req := &protocol.CanonicalRequest{Model: "client-name", Kind: protocol.KindImage, RawBody: raw}

	out, err := BuildUpstream(req, spec, model, provider.Endpoint{Path: "/v1/images/generations"})
	if err != nil {
		t.Fatal(err)
	}
	if out.URL != "https://e.com/v1/images/generations" {
		t.Fatalf("url %q", out.URL)
	}
	var body map[string]any
	if err := json.Unmarshal(out.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "gpt-image-2" {
		t.Fatalf("model not replaced: %v", body["model"])
	}
	if body["prompt"] != "a cat" {
		t.Fatal("non-format fields must pass through untouched")
	}
}

func TestEndpointNameOmittedFormat(t *testing.T) {
	ep := provider.Endpoint{Path: "/v1/images/generations"}
	if got := ep.NameOrDefault(); got != "openai:/v1/images/generations" {
		t.Fatalf("name %q", got)
	}
}

func TestToAnthropicRequest(t *testing.T) {
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "system", "content": "You are terse."},
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"role": "assistant", "content": "hello"},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": "42"},
		},
		"max_tokens": float64(256),
		"tools": []any{map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": "calc", "description": "math",
				"parameters": map[string]any{"type": "object"},
			},
		}},
	}
	out, err := ToAnthropicRequest(body, anthropicModel(), anthropicModel().Endpoints[0], "model")
	if err != nil {
		t.Fatal(err)
	}
	if out["system"] != "You are terse." {
		t.Fatalf("system not extracted: %v", out["system"])
	}
	msgs := out["messages"].([]map[string]any)
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages after system extraction, got %d", len(msgs))
	}
	if msgs[2]["role"] != "user" {
		t.Fatalf("tool result should become a user message: %v", msgs[2])
	}
	tools := out["tools"].([]any)
	tool := tools[0].(map[string]any)
	if tool["name"] != "calc" || tool["input_schema"] == nil {
		t.Fatalf("tool conversion wrong: %v", tool)
	}
}

func TestToAnthropicRequestDefaultMaxTokens(t *testing.T) {
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "x"}}}
	ep := provider.Endpoint{Format: "anthropic", Path: "/v1/messages",
		Request: &provider.RequestRules{Defaults: map[string]any{"max_tokens": 4096}}}
	out, err := ToAnthropicRequest(body, anthropicModel(), ep, "model")
	if err != nil {
		t.Fatal(err)
	}
	if out["max_tokens"] != 4096 {
		t.Fatalf("max_tokens %v", out["max_tokens"])
	}
}

func TestAnthropicResponseConversion(t *testing.T) {
	raw := []byte(`{
		"id":"msg_1","type":"message","role":"assistant",
		"content":[{"type":"text","text":"hello "},{"type":"tool_use","id":"tu1","name":"calc","input":{"x":1}}],
		"stop_reason":"tool_use",
		"usage":{"input_tokens":10,"cache_read_input_tokens":5,"cache_creation_input_tokens":2,"output_tokens":7}
	}`)
	out, usage, err := ParseResponse("anthropic", anthropicModel(), 200, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	if usage.Input != 17 || usage.Output != 7 || usage.Cached != 5 || usage.CacheWrite != 2 {
		t.Fatalf("usage %+v", usage)
	}
	m := out.(map[string]any)
	choice := m["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "tool_calls" {
		t.Fatalf("finish %v", choice["finish_reason"])
	}
	msg := choice["message"].(map[string]any)
	if msg["content"] != "hello " {
		t.Fatalf("content %v", msg["content"])
	}
	tcs := msg["tool_calls"].([]any)
	if len(tcs) != 1 {
		t.Fatalf("tool calls %v", tcs)
	}
}

func TestAnthropicSSEStream(t *testing.T) {
	s := NewAnthropicSSE("claude")
	events := []struct{ name, data string }{
		{"message_start", `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10,"output_tokens":1,"cache_read_input_tokens":5,"cache_creation_input_tokens":2}}}`},
		{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" there"}}`},
		{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu1","name":"calc","input":{}}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}`},
		{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}}`},
		{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`},
		{"message_stop", `{"type":"message_stop"}`},
	}
	var text string
	var sawTool, sawDone bool
	for _, e := range events {
		out, done, err := s.Handle(e.name, []byte(e.data))
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range out {
			if string(frame) == "[DONE]" {
				sawDone = true
				continue
			}
			var chunk map[string]any
			if err := json.Unmarshal(frame, &chunk); err != nil {
				t.Fatalf("bad chunk %s: %v", frame, err)
			}
			ch := chunk["choices"].([]any)[0].(map[string]any)
			delta := ch["delta"].(map[string]any)
			if c, ok := delta["content"].(string); ok {
				text += c
			}
			if _, ok := delta["tool_calls"]; ok {
				sawTool = true
			}
		}
		if done {
			break
		}
	}
	if text != "Hi there" {
		t.Fatalf("text %q", text)
	}
	if !sawTool {
		t.Fatal("tool call delta not emitted")
	}
	if !sawDone {
		t.Fatal("DONE not emitted")
	}
	if u := s.Usage(); u.Output != 9 || u.Input != 17 || u.Cached != 5 || u.CacheWrite != 2 {
		t.Fatalf("usage %+v", u)
	}
}

func TestSwitchable(t *testing.T) {
	yes := []protocol.ErrorClass{protocol.ClassNetwork, protocol.ClassTimeout,
		protocol.ClassRate, protocol.ClassOverload, protocol.ClassModelNotFound}
	no := []protocol.ErrorClass{protocol.ClassInvalidRequest, protocol.ClassAuth,
		protocol.ClassContent, protocol.ClassCapability}
	for _, c := range yes {
		if !Switchable(c) {
			t.Errorf("%s should switch endpoint", c)
		}
	}
	for _, c := range no {
		if Switchable(c) {
			t.Errorf("%s must not switch endpoint", c)
		}
	}
}

// patchRaw must only touch what the rules name: field order and numeric
// literals of everything else survive, which is the point of the byte-level
// passthrough.
func TestPatchRawPreservesBytes(t *testing.T) {
	raw := []byte(`{"zeta":1.50,"model":"old","messages":[],"alpha":{"b":2,"a":1}}`)
	out, err := patchRaw(raw, provider.RequestRules{
		Defaults: map[string]any{"max_tokens": 8192},
		Remove:   []string{"zeta"},
	}, "model", "upstream-name", false, false)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "upstream-name" || doc["max_tokens"].(float64) != 8192 {
		t.Fatalf("patch not applied: %s", out)
	}
	if _, ok := doc["zeta"]; ok {
		t.Fatal("remove not applied")
	}
	// Nested object order must be untouched: no decode/encode round trip.
	if !strings.Contains(string(out), `"alpha":{"b":2,"a":1}`) {
		t.Fatalf("nested bytes rewritten: %s", out)
	}
}

func TestPatchRawStreamUsage(t *testing.T) {
	raw := []byte(`{"model":"x","stream":true}`)
	out, err := patchRaw(raw, provider.RequestRules{}, "model", "m", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"stream_options":{"include_usage":true}`) {
		t.Fatalf("stream usage not injected: %s", out)
	}
	// The client's own stream_options win.
	raw = []byte(`{"model":"x","stream":true,"stream_options":{"include_usage":false}}`)
	out, err = patchRaw(raw, provider.RequestRules{}, "model", "m", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `"include_usage":true`) {
		t.Fatalf("client stream_options overridden: %s", out)
	}
}

// A key that contains a dot is a literal key, not a nested path.
func TestPatchRawEscapesDottedKeys(t *testing.T) {
	raw := []byte(`{"model":"x","a.b":1}`)
	out, err := patchRaw(raw, provider.RequestRules{Remove: []string{"a.b"}}, "model", "m", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `"a.b"`) {
		t.Fatalf("dotted key not removed: %s", out)
	}
}

// An upstream that closes without message_stop must still produce [DONE], or
// the client waits until its own read times out.
func TestAnthropicSSEFinalizeOnEOF(t *testing.T) {
	s := NewAnthropicSSE("claude")
	if _, _, err := s.Handle("message_start", []byte(`{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":10}}}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Handle("content_block_delta", []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`)); err != nil {
		t.Fatal(err)
	}
	frames := s.Finalize()
	if len(frames) == 0 || string(frames[len(frames)-1]) != "[DONE]" {
		t.Fatalf("finalize did not end the stream: %q", frames)
	}
	// The terminal chunk must carry a finish reason so the client stops.
	var sawFinish bool
	for _, f := range frames {
		if string(f) == "[DONE]" {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal(f, &chunk); err != nil {
			t.Fatal(err)
		}
		if _, ok := chunk["choices"].([]any)[0].(map[string]any)["finish_reason"]; ok {
			sawFinish = true
		}
	}
	if !sawFinish {
		t.Fatal("finalize emitted no finish reason")
	}
	// Idempotent: a stream that already ended owes nothing.
	if again := s.Finalize(); len(again) != 0 {
		t.Fatalf("second finalize emitted %q", again)
	}
}

// Parallel function calls in a Responses stream must get distinct chat tool
// indexes, or an OpenAI client merges their arguments.
func TestResponsesSSEParallelTools(t *testing.T) {
	c := NewResponsesSSE("gpt-5")
	_, _, _ = c.Handle("", []byte(`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"c1","name":"a"}}`))
	_, _, _ = c.Handle("", []byte(`{"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","call_id":"c2","name":"b"}}`))
	outs, _, err := c.Handle("", []byte(`{"type":"response.function_call_arguments.delta","output_index":2,"delta":"{}"}`))
	if err != nil {
		t.Fatal(err)
	}
	var idx float64 = -1
	var chunk map[string]any
	if err := json.Unmarshal(outs[0], &chunk); err != nil {
		t.Fatal(err)
	}
	tc := chunk["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	idx = tc["index"].(float64)
	if idx == 0 {
		t.Fatalf("second call reused index 0: %v", tc)
	}
}

func TestResponsesSSEFinalizeOnEOF(t *testing.T) {
	c := NewResponsesSSE("gpt-5")
	frames := c.Finalize()
	if len(frames) == 0 || string(frames[len(frames)-1]) != "[DONE]" {
		t.Fatalf("finalize did not end the stream: %q", frames)
	}
	if again := c.Finalize(); len(again) != 0 {
		t.Fatalf("second finalize emitted %q", again)
	}
}

// Without an explicit max_tokens the model's own output ceiling is the default,
// so a small model does not get a value it must reject.
func TestToAnthropicRequestUsesModelMaxOutput(t *testing.T) {
	m := anthropicModel()
	m.Limits = &provider.Limits{MaxOutput: 1024}
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "x"}}}
	out, err := ToAnthropicRequest(body, m, provider.Endpoint{Format: "anthropic", Path: "/v1/messages"}, "model")
	if err != nil {
		t.Fatal(err)
	}
	if out["max_tokens"] != 1024 {
		t.Fatalf("max_tokens %v, want the model limit", out["max_tokens"])
	}
}

// A portable reasoning_effort must become an Anthropic thinking block on an
// Anthropic-shaped upstream, and the budget must not exceed max_tokens.
func TestToAnthropicRequestReasoningEffort(t *testing.T) {
	body := map[string]any{
		"messages":         []any{map[string]any{"role": "user", "content": "x"}},
		"reasoning_effort": "high",
	}
	out, err := ToAnthropicRequest(body, anthropicModel(), provider.Endpoint{Format: "anthropic", Path: "/v1/messages"}, "model")
	if err != nil {
		t.Fatal(err)
	}
	th, ok := out["thinking"].(map[string]any)
	if !ok || th["type"] != "enabled" {
		t.Fatalf("thinking not mapped: %v", out["thinking"])
	}
	if mt := out["max_tokens"].(int); mt <= th["budget_tokens"].(int) {
		t.Fatalf("max_tokens %d cannot hold budget %v", mt, th["budget_tokens"])
	}
}

// TestOpenAIUsageReadsAllDetails: the generic non-streaming parser must keep
// cache write and reasoning tokens, not only the cached-read subset.
func TestOpenAIUsageReadsAllDetails(t *testing.T) {
	raw := []byte(`{
	  "id":"c1","object":"chat.completion",
	  "choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
	  "usage":{"prompt_tokens":100,"completion_tokens":60,
	    "prompt_tokens_details":{"cached_tokens":20,"cache_write_tokens":10},
	    "completion_tokens_details":{"reasoning_tokens":15}}
	}`)
	_, u, err := ParseResponse("openai", anthropicModel(), 200, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Input != 100 || u.Output != 60 || u.Cached != 20 || u.CacheWrite != 10 || u.Reasoning != 15 {
		t.Fatalf("usage %+v", u)
	}
}
