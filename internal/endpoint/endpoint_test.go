package endpoint

import (
	"encoding/json"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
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
	if usage.Input != 17 || usage.Output != 7 || usage.Cached != 5 {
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
		{"message_start", `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10,"output_tokens":1}}}`},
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
	if s.Usage().Output != 9 {
		t.Fatalf("usage %+v", s.Usage())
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
