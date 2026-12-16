package inbound

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("not JSON: %s", raw)
	}
	return m
}

func messages(t *testing.T, body map[string]any) []any {
	t.Helper()
	list, ok := body["messages"].([]any)
	if !ok {
		t.Fatalf("no messages in %v", body)
	}
	return list
}

// TestResponsesInputBecomesMessages is the Codex regression: a Responses body
// has input/instructions and no messages. An upstream that only speaks chat
// rejects it with "missing field messages", so the conversion must produce one.
func TestResponsesInputBecomesMessages(t *testing.T) {
	raw := []byte(`{
	  "model":"gpt-5",
	  "instructions":"be terse",
	  "input":[
	    {"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}
	  ]
	}`)
	out, err := ConvertRequest(raw, Responses)
	if err != nil {
		t.Fatal(err)
	}
	body := decode(t, out)
	msgs := messages(t, body)
	if body["model"] != "gpt-5" {
		t.Fatalf("model %v", body["model"])
	}
	if len(msgs) != 2 {
		t.Fatalf("want system+user, got %v", msgs)
	}
	sys := msgs[0].(map[string]any)
	if sys["role"] != "system" || sys["content"] != "be terse" {
		t.Fatalf("instructions not mapped: %v", sys)
	}
	user := msgs[1].(map[string]any)
	if user["role"] != "user" || user["content"] != "hi" {
		t.Fatalf("user turn %v", user)
	}
}

// TestResponsesStringInput covers the shorthand input:"..." form.
func TestResponsesStringInput(t *testing.T) {
	out, err := ConvertRequest([]byte(`{"model":"m","input":"hello"}`), Responses)
	if err != nil {
		t.Fatal(err)
	}
	msgs := messages(t, decode(t, out))
	if len(msgs) != 1 || msgs[0].(map[string]any)["content"] != "hello" {
		t.Fatalf("%v", msgs)
	}
}

// TestResponsesFunctionCallPair: function_call and function_call_output items
// become an assistant tool_calls turn followed by a role:"tool" message.
func TestResponsesFunctionCallPair(t *testing.T) {
	raw := []byte(`{
	  "model":"m","input":[
	    {"type":"function_call","call_id":"c1","name":"f","arguments":"{\"x\":1}"},
	    {"type":"function_call_output","call_id":"c1","output":"42"}
	  ]
	}`)
	out, err := ConvertRequest(raw, Responses)
	if err != nil {
		t.Fatal(err)
	}
	msgs := messages(t, decode(t, out))
	if len(msgs) != 2 {
		t.Fatalf("want assistant+tool, got %v", msgs)
	}
	a := msgs[0].(map[string]any)
	if a["role"] != "assistant" || a["tool_calls"] == nil {
		t.Fatalf("assistant turn %v", a)
	}
	tool := msgs[1].(map[string]any)
	if tool["role"] != "tool" || tool["tool_call_id"] != "c1" || tool["content"] != "42" {
		t.Fatalf("tool turn %v", tool)
	}
}

// TestAnthropicRequestShape: system, tool_use and tool_result map onto the
// canonical chat shape.
func TestAnthropicRequestShape(t *testing.T) {
	raw := []byte(`{
	  "model":"claude-x","max_tokens":64,"system":"be brief",
	  "messages":[
	    {"role":"user","content":"hi"},
	    {"role":"assistant","content":[
	      {"type":"text","text":"calling"},
	      {"type":"tool_use","id":"t1","name":"f","input":{"x":1}}
	    ]},
	    {"role":"user","content":[
	      {"type":"tool_result","tool_use_id":"t1","content":"ok"}
	    ]}
	  ]
	}`)
	out, err := ConvertRequest(raw, Anthropic)
	if err != nil {
		t.Fatal(err)
	}
	body := decode(t, out)
	msgs := messages(t, body)
	if len(msgs) != 4 {
		t.Fatalf("want system,user,assistant,tool; got %v", msgs)
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("system not lifted: %v", msgs[0])
	}
	asst := msgs[2].(map[string]any)
	tcs, _ := asst["tool_calls"].([]any)
	if len(tcs) != 1 {
		t.Fatalf("tool_use not mapped: %v", asst)
	}
	tool := msgs[3].(map[string]any)
	if tool["role"] != "tool" || tool["tool_call_id"] != "t1" || tool["content"] != "ok" {
		t.Fatalf("tool_result %v", tool)
	}
	if body["max_tokens"].(float64) != 64 {
		t.Fatalf("max_tokens %v", body["max_tokens"])
	}
}

// TestAnthropicResponseEnvelope: a canonical completion becomes a Messages
// object with text blocks and Anthropic usage.
func TestAnthropicResponseEnvelope(t *testing.T) {
	raw := []byte(`{
	  "id":"chatcmpl-1","object":"chat.completion","model":"m",
	  "choices":[{"index":0,"message":{"role":"assistant","content":"hello"},
	    "finish_reason":"stop"}],
	  "usage":{"prompt_tokens":10,"completion_tokens":3,
	    "prompt_tokens_details":{"cached_tokens":4,"cache_write_tokens":2}}
	}`)
	out, err := ConvertResponse(raw, Anthropic, "claude-x")
	if err != nil {
		t.Fatal(err)
	}
	body := decode(t, out)
	if body["type"] != "message" || body["role"] != "assistant" {
		t.Fatalf("%v", body)
	}
	if body["stop_reason"] != "end_turn" {
		t.Fatalf("stop_reason %v", body["stop_reason"])
	}
	content := body["content"].([]any)
	if len(content) != 1 || content[0].(map[string]any)["text"] != "hello" {
		t.Fatalf("content %v", content)
	}
	usage := body["usage"].(map[string]any)
	// Cache tokens are reported separately, so input excludes both subsets.
	if usage["input_tokens"].(float64) != 4 || usage["output_tokens"].(float64) != 3 {
		t.Fatalf("usage %v", usage)
	}
	if usage["cache_read_input_tokens"].(float64) != 4 {
		t.Fatalf("cache usage %v", usage)
	}
	if usage["cache_creation_input_tokens"].(float64) != 2 {
		t.Fatalf("cache write usage %v", usage)
	}
}

// TestAnthropicErrorResponse: an upstream error object becomes the Anthropic
// error envelope.
func TestAnthropicErrorResponse(t *testing.T) {
	out, err := ConvertResponse([]byte(`{"error":{"type":"rate_limit_error","message":"slow down"}}`), Anthropic, "m")
	if err != nil {
		t.Fatal(err)
	}
	body := decode(t, out)
	if body["type"] != "error" {
		t.Fatalf("%v", body)
	}
	e := body["error"].(map[string]any)
	if e["type"] != "rate_limit_error" || e["message"] != "slow down" {
		t.Fatalf("%v", e)
	}
}

// TestAnthropicStreamShape drives a small chat stream through the converter.
func TestAnthropicStreamShape(t *testing.T) {
	in := make(chan protocol.StreamEvent, 4)
	in <- protocol.StreamEvent{Data: []byte(`{"choices":[{"delta":{"content":"he"}}]}`)}
	in <- protocol.StreamEvent{Data: []byte(`{"choices":[{"delta":{"content":"llo"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":2}}`)}
	close(in)

	var events []string
	var texts []string
	for ev := range ConvertStream(in, Anthropic, "claude-x", 9) {
		events = append(events, ev.Event)
		if ev.Event == "content_block_delta" {
			var d map[string]any
			_ = json.Unmarshal(ev.Data, &d)
			texts = append(texts, d["delta"].(map[string]any)["text"].(string))
		}
	}

	got := strings.Join(events, ",")
	for _, want := range []string{"message_start", "content_block_start", "content_block_delta",
		"content_block_stop", "message_delta", "message_stop"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in %s", want, got)
		}
	}
	if strings.Join(texts, "") != "hello" {
		t.Fatalf("text %v", texts)
	}
}

// TestResponsesResponseShape: a canonical completion becomes a Responses object
// with an output_text item.
func TestResponsesResponseShape(t *testing.T) {
	raw := []byte(`{"choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
	  "usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	out, err := ConvertResponse(raw, Responses, "gpt-5")
	if err != nil {
		t.Fatal(err)
	}
	body := decode(t, out)
	if body["object"] != "response" || body["status"] != "completed" {
		t.Fatalf("%v", body)
	}
	output := body["output"].([]any)
	item := output[0].(map[string]any)
	if item["type"] != "message" {
		t.Fatalf("item %v", item)
	}
	part := item["content"].([]any)[0].(map[string]any)
	if part["type"] != "output_text" || part["text"] != "hi" {
		t.Fatalf("part %v", part)
	}
}

// TestResponsesStreamCompletedCarriesOutput: Codex reads the final
// response.completed event as the answer, so its output list must hold the
// text item that streamed before it.
func TestResponsesStreamCompletedCarriesOutput(t *testing.T) {
	in := make(chan protocol.StreamEvent, 4)
	in <- protocol.StreamEvent{Data: []byte(`{"choices":[{"delta":{"content":"hi"}}]}`)}
	in <- protocol.StreamEvent{Data: []byte(`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)}
	close(in)

	var completed map[string]any
	for ev := range ConvertStream(in, Responses, "gpt-5", 0) {
		if ev.Event != "response.completed" {
			continue
		}
		var d map[string]any
		_ = json.Unmarshal(ev.Data, &d)
		completed = d["response"].(map[string]any)
	}
	if completed == nil {
		t.Fatal("no response.completed event")
	}
	output, _ := completed["output"].([]any)
	if len(output) == 0 {
		t.Fatalf("response.completed output is empty: %v", completed)
	}
	item := output[0].(map[string]any)
	part := item["content"].([]any)[0].(map[string]any)
	if part["text"] != "hi" {
		t.Fatalf("output text %v", part)
	}
}

// TestOpenAIPassthrough: the canonical format is a no-op on both sides.
func TestOpenAIPassthrough(t *testing.T) {
	raw := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	out, err := ConvertRequest(raw, OpenAI)
	if err != nil || string(out) != string(raw) {
		t.Fatalf("request changed: %s %v", out, err)
	}
	resp := []byte(`{"choices":[]}`)
	out, err = ConvertResponse(resp, OpenAI, "m")
	if err != nil || string(out) != string(resp) {
		t.Fatalf("response changed: %s %v", out, err)
	}
}

// A Claude client's thinking budget must survive the hop to an OpenAI-shaped
// upstream as a reasoning effort tier, not be dropped.
func TestAnthropicThinkingBecomesReasoningEffort(t *testing.T) {
	raw := []byte(`{"model":"claude-x","max_tokens":64,
	  "thinking":{"type":"enabled","budget_tokens":20000},
	  "messages":[{"role":"user","content":"hi"}]}`)
	out, err := ConvertRequest(raw, Anthropic)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort %v, want high for a 20k budget", body["reasoning_effort"])
	}

	// A disabled thinking block carries no strength.
	raw = []byte(`{"model":"claude-x","max_tokens":64,"thinking":{"type":"disabled"},
	  "messages":[{"role":"user","content":"hi"}]}`)
	out, _ = ConvertRequest(raw, Anthropic)
	body = map[string]any{}
	_ = json.Unmarshal(out, &body)
	if _, ok := body["reasoning_effort"]; ok {
		t.Fatalf("disabled thinking produced an effort: %v", body["reasoning_effort"])
	}
}

func TestEffortTiers(t *testing.T) {
	cases := map[int]string{0: "medium", 1024: "low", 8000: "medium", 32000: "high"}
	for budget, want := range cases {
		got := effortFromThinking(map[string]any{"type": "enabled", "budget_tokens": float64(budget)})
		if got != want {
			t.Errorf("budget %d -> %q, want %q", budget, got, want)
		}
	}
}
