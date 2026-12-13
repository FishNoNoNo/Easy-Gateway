package endpoint

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

func geminiModel() provider.ModelSpec {
	return provider.ModelSpec{
		ID: "gemini-2.5-pro", Kind: protocol.KindChat,
		Limits: &provider.Limits{MaxOutput: 8192},
	}
}

// A canonical chat body becomes a generateContent request: contents,
// systemInstruction, generationConfig, functionDeclarations.
func TestBuildUpstreamGemini(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://generativelanguage.googleapis.com"}
	raw := []byte(`{"model":"gemini-2.5-pro","temperature":0.3,"max_tokens":128,
	  "messages":[
	    {"role":"system","content":"brief"},
	    {"role":"user","content":"hi"},
	    {"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"calc","arguments":"{\"x\":1}"}}]},
	    {"role":"tool","tool_call_id":"c1","name":"calc","content":"{\"result\":2}"}
	  ],
	  "tools":[{"type":"function","function":{"name":"calc","description":"compute","parameters":{"type":"object","properties":{"x":{"type":"number"}},"additionalProperties":false}}}]}`)
	req := &protocol.CanonicalRequest{Model: "gemini-2.5-pro", Kind: protocol.KindChat, RawBody: raw}
	out, err := BuildUpstream(req, spec, geminiModel(), provider.Endpoint{
		Format: "gemini", Path: "/v1beta/models/{model}:generateContent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.URL != "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:generateContent" {
		t.Fatalf("URL %q", out.URL)
	}
	var body map[string]any
	if err := json.Unmarshal(out.Body, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["messages"]; ok {
		t.Fatalf("chat messages leaked into the Gemini body: %s", out.Body)
	}
	si := body["systemInstruction"].(map[string]any)["parts"].([]any)
	if si[0].(map[string]any)["text"] != "brief" {
		t.Fatalf("systemInstruction %v", si)
	}
	contents := body["contents"].([]any)
	if len(contents) != 3 { // user, model(call), user(result)
		t.Fatalf("contents %d: %v", len(contents), contents)
	}
	if contents[1].(map[string]any)["role"] != "model" {
		t.Fatalf("assistant turn role %v", contents[1])
	}
	call := contents[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionCall"].(map[string]any)
	if call["name"] != "calc" || call["args"].(map[string]any)["x"].(float64) != 1 {
		t.Fatalf("functionCall %v", call)
	}
	gc := body["generationConfig"].(map[string]any)
	if gc["temperature"].(float64) != 0.3 || gc["maxOutputTokens"].(float64) != 128 {
		t.Fatalf("generationConfig %v", gc)
	}
	decl := body["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)
	params := decl["parameters"].(map[string]any)
	if _, ok := params["additionalProperties"]; ok {
		t.Fatalf("additionalProperties must be stripped: %v", params)
	}
}

// reasoning_effort becomes thinkingConfig, and maxTokens folds the budget in.
func TestBuildUpstreamGeminiThinking(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://g"}
	raw := []byte(`{"model":"m","reasoning_effort":"high","messages":[{"role":"user","content":"x"}]}`)
	req := &protocol.CanonicalRequest{Model: "m", Kind: protocol.KindChat, RawBody: raw}
	out, err := BuildUpstream(req, spec, geminiModel(), provider.Endpoint{Format: "gemini", Path: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(out.Body, &body)
	tc := body["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)
	if tc["thinkingBudget"].(float64) != 24576 || tc["includeThoughts"] != true {
		t.Fatalf("thinkingConfig %v", tc)
	}
}

// A Gemini answer becomes a canonical chat completion, and usage is read from
// usageMetadata.
func TestParseGeminiResponse(t *testing.T) {
	raw := []byte(`{"responseId":"r1","candidates":[{"content":{"role":"model","parts":[
	    {"text":"hello"},{"functionCall":{"name":"f","args":{"a":1}}}]},"finishReason":"STOP"}],
	  "usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"thoughtsTokenCount":2,"cachedContentTokenCount":3}}`)
	out, usage, err := ParseResponse("gemini", geminiModel(), 200, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	if usage.Input != 10 || usage.Output != 6 || usage.Cached != 3 || usage.Reasoning != 2 {
		t.Fatalf("usage %+v", usage)
	}
	m := out.(map[string]any)
	choice := m["choices"].([]any)[0].(map[string]any)
	msg := choice["message"].(map[string]any)
	if msg["content"] != "hello" {
		t.Fatalf("content %v", msg["content"])
	}
	if choice["finish_reason"] != "tool_calls" {
		t.Fatalf("finish %v", choice["finish_reason"])
	}
}

// A Gemini SSE stream becomes chat chunks; function calls are emitted whole.
func TestGeminiSSE(t *testing.T) {
	s := NewGeminiSSE("gemini-x")
	outs, _, err := s.Handle("", []byte(`{"candidates":[{"content":{"parts":[{"text":"he"}]}}]}`))
	if err != nil || len(outs) == 0 {
		t.Fatalf("text frame: %v %v", outs, err)
	}
	outs, _, _ = s.Handle("", []byte(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":{"a":1}}}]},"finishReason":"STOP"}]}`))
	if len(outs) == 0 {
		t.Fatal("tool frame missing")
	}
	var chunk map[string]any
	if err := json.Unmarshal(outs[0], &chunk); err != nil {
		t.Fatal(err)
	}
	tc := chunk["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	if tc["function"].(map[string]any)["name"] != "f" {
		t.Fatalf("tool call %v", tc)
	}
	frames := s.Finalize()
	if len(frames) == 0 || string(frames[len(frames)-1]) != "[DONE]" {
		t.Fatalf("finalize %q", frames)
	}
	if again := s.Finalize(); len(again) != 0 {
		t.Fatalf("finalize not idempotent: %q", again)
	}
}

// The {model} placeholder must be substituted even when the path has no
// action, and must not appear in a path without it.
func TestGeminiModelPlaceholder(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://g"}
	req := &protocol.CanonicalRequest{Model: "m", Kind: protocol.KindChat, RawBody: []byte(`{"model":"m","messages":[{"role":"user","content":"x"}]}`)}
	out, err := BuildUpstream(req, spec, geminiModel(), provider.Endpoint{Format: "gemini", Path: "/v1beta/models/{model}:streamGenerateContent?alt=sse"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.URL, "{model}") || !strings.Contains(out.URL, "gemini-2.5-pro:streamGenerateContent") {
		t.Fatalf("placeholder not substituted: %q", out.URL)
	}
}
