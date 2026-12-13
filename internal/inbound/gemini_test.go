package inbound

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

// A generateContent request becomes a canonical chat body: system instruction,
// user/model turns, generationConfig, tools.
func TestGeminiRequestToCanonical(t *testing.T) {
	raw := []byte(`{
	  "systemInstruction": {"parts":[{"text":"be brief"}]},
	  "contents": [
	    {"role":"user","parts":[{"text":"hi"}]},
	    {"role":"model","parts":[{"functionCall":{"name":"calc","args":{"x":1}}}]},
	    {"role":"user","parts":[{"functionResponse":{"name":"calc","response":{"result":2}}}]}
	  ],
	  "generationConfig": {"temperature":0.2,"maxOutputTokens":64,"stopSequences":["END"]},
	  "tools":[{"functionDeclarations":[{"name":"calc","description":"compute","parameters":{"type":"object","properties":{"x":{"type":"number"}}}}]}]
	}`)
	out, err := ConvertRequestModel(raw, Gemini, "gemini-2.5-pro")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "gemini-2.5-pro" {
		t.Fatalf("model %v", body["model"])
	}
	if body["temperature"].(float64) != 0.2 || body["max_tokens"].(float64) != 64 {
		t.Fatalf("generationConfig not mapped: %v", body)
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 4 { // system, user, assistant(tool call), tool result
		t.Fatalf("messages %d: %v", len(msgs), msgs)
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("system instruction not first: %v", msgs[0])
	}
	assistant := msgs[2].(map[string]any)
	if assistant["role"] != "assistant" {
		t.Fatalf("model turn role %v", assistant["role"])
	}
	tcs := assistant["tool_calls"].([]any)
	if len(tcs) != 1 || tcs[0].(map[string]any)["function"].(map[string]any)["name"] != "calc" {
		t.Fatalf("tool call not mapped: %v", assistant)
	}
	toolMsg := msgs[3].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["content"] != `{"result":2}` {
		t.Fatalf("function response not mapped: %v", toolMsg)
	}
	// The tool result must reference the id minted for the call.
	if toolMsg["tool_call_id"] != tcs[0].(map[string]any)["id"] {
		t.Fatalf("call/response ids differ: %v vs %v", toolMsg["tool_call_id"], tcs[0].(map[string]any)["id"])
	}
	tools := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools %v", tools)
	}
}

// Gemini parts with no chat counterpart are dropped, and an empty user turn is
// skipped rather than emitted.
func TestGeminiRequestDropsUnsupportedParts(t *testing.T) {
	raw := []byte(`{"contents":[
	  {"role":"user","parts":[{"executableCode":{"language":"PYTHON","code":"1+1"}}]},
	  {"role":"user","parts":[{"text":"real"}]}
	]}`)
	out, err := ConvertRequestModel(raw, Gemini, "m")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(out, &body)
	msgs := body["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["content"] != "real" {
		t.Fatalf("unsupported part not dropped: %v", msgs)
	}
}

// thinkingConfig becomes a reasoning effort tier.
func TestGeminiThinkingConfig(t *testing.T) {
	cases := map[int]string{1024: "low", 8192: "medium", 24576: "high"}
	for budget, want := range cases {
		raw := []byte(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":` +
			itoa(budget) + `}},"contents":[{"role":"user","parts":[{"text":"x"}]}]}`)
		out, _ := ConvertRequestModel(raw, Gemini, "m")
		var body map[string]any
		_ = json.Unmarshal(out, &body)
		if body["reasoning_effort"] != want {
			t.Errorf("budget %d -> %v, want %s", budget, body["reasoning_effort"], want)
		}
	}
}

// A canonical completion becomes a GenerateContentResponse: text, functionCall
// parts, finishReason and usageMetadata.
func TestGeminiResponseFromCanonical(t *testing.T) {
	canonical := []byte(`{"id":"x","object":"chat.completion","model":"m",
	  "choices":[{"index":0,"message":{"role":"assistant","content":"hi",
	    "tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"a\":1}"}}]},
	    "finish_reason":"tool_calls"}],
	  "usage":{"prompt_tokens":10,"completion_tokens":4}}`)
	out, err := ConvertResponse(canonical, Gemini, "gemini-2.5-pro")
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatal(err)
	}
	if resp["modelVersion"] != "gemini-2.5-pro" {
		t.Fatalf("modelVersion %v", resp["modelVersion"])
	}
	cands := resp["candidates"].([]any)
	cand := cands[0].(map[string]any)
	parts := cand["content"].(map[string]any)["parts"].([]any)
	if len(parts) != 2 {
		t.Fatalf("parts %v", parts)
	}
	if parts[0].(map[string]any)["text"] != "hi" {
		t.Fatalf("text part %v", parts[0])
	}
	fc := parts[1].(map[string]any)["functionCall"].(map[string]any)
	if fc["name"] != "f" || fc["args"].(map[string]any)["a"].(float64) != 1 {
		t.Fatalf("functionCall %v", fc)
	}
	usage := resp["usageMetadata"].(map[string]any)
	if usage["promptTokenCount"].(float64) != 10 || usage["candidatesTokenCount"].(float64) != 4 {
		t.Fatalf("usage %v", usage)
	}
}

// A Gemini client error is rendered in Gemini's envelope.
func TestGeminiErrorEnvelope(t *testing.T) {
	for _, f := range []struct {
		class  protocol.ErrorClass
		status string
	}{
		{protocol.ClassAuth, "UNAUTHENTICATED"},
		{protocol.ClassRate, "RESOURCE_EXHAUSTED"},
		{protocol.ClassInvalidRequest, "INVALID_ARGUMENT"},
	} {
		if got := GeminiStatus(f.class); got != f.status {
			t.Errorf("%s -> %s, want %s", f.class, got, f.status)
		}
	}
}

// A canonical stream is rewritten as GenerateContentResponse events, with a
// terminal chunk carrying usage and finishReason.
func TestGeminiStreamFromCanonical(t *testing.T) {
	in := make(chan protocol.StreamEvent, 4)
	in <- protocol.StreamEvent{Data: []byte(`{"choices":[{"delta":{"content":"he"}}]}`)}
	in <- protocol.StreamEvent{Data: []byte(`{"choices":[{"delta":{"content":"llo"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)}
	in <- protocol.StreamEvent{Data: []byte(`{"choices":[{"delta":{},"finish_reason":"stop"}]}`)}
	close(in)

	var texts []string
	var final map[string]any
	for ev := range ConvertStream(in, Gemini, "gemini-x", 0) {
		if len(ev.Data) == 0 || string(ev.Data) == "[DONE]" {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(ev.Data, &doc); err != nil {
			t.Fatalf("bad event %s: %v", ev.Data, err)
		}
		cands, _ := doc["candidates"].([]any)
		if len(cands) == 0 {
			continue
		}
		cand := cands[0].(map[string]any)
		parts, _ := cand["content"].(map[string]any)["parts"].([]any)
		for _, p := range parts {
			if txt, ok := p.(map[string]any)["text"].(string); ok && txt != "" {
				texts = append(texts, txt)
			}
		}
		if _, ok := doc["usageMetadata"]; ok {
			final = doc
		}
	}
	if strings.Join(texts, "") != "hello" {
		t.Fatalf("text %v", texts)
	}
	if final == nil || final["usageMetadata"].(map[string]any)["promptTokenCount"].(float64) != 3 {
		t.Fatalf("final usage missing: %v", final)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
