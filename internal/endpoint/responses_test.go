package endpoint

import (
	"encoding/json"
	"testing"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

func responsesModel() provider.ModelSpec {
	return provider.ModelSpec{
		ID: "gpt-5", Kind: protocol.KindChat,
		Endpoints: []provider.Endpoint{{Format: "responses", Path: "/v1/responses"}},
		Pricing:   &provider.Pricing{},
	}
}

// TestEndpointsForClientPrefersSameFormat: a matching endpoint moves to the
// front; the rest keep their declared order behind it.
func TestEndpointsForClientPrefersSameFormat(t *testing.T) {
	model := provider.ModelSpec{Endpoints: []provider.Endpoint{
		{Format: "openai", Path: "/chat/completions"},
		{Format: "anthropic", Path: "/v1/messages"},
	}}
	got := EndpointsForClient(model, "anthropic")
	if len(got) != 2 || got[0].Format != "anthropic" || got[1].Format != "openai" {
		t.Fatalf("order %+v", got)
	}
	// No match: declaration order is untouched.
	got = EndpointsForClient(model, "responses")
	if got[0].Format != "openai" {
		t.Fatalf("no-match order %+v", got)
	}
	// Empty client format: untouched.
	got = EndpointsForClient(model, "")
	if got[0].Format != "openai" {
		t.Fatalf("empty-client order %+v", got)
	}
}

// TestBuildUpstreamResponses: a canonical chat body becomes a Responses request.
func TestBuildUpstreamResponses(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://api.openai.com"}
	raw := []byte(`{
	  "model":"client-name",
	  "messages":[
	    {"role":"system","content":"be terse"},
	    {"role":"user","content":"hi"}
	  ],
	  "max_tokens":64,
	  "temperature":0.2
	}`)
	req := &protocol.CanonicalRequest{Model: "client-name", Kind: protocol.KindChat, RawBody: raw}

	out, err := BuildUpstream(req, spec, responsesModel(), provider.Endpoint{Format: "responses", Path: "/v1/responses"})
	if err != nil {
		t.Fatal(err)
	}
	if out.URL != "https://api.openai.com/v1/responses" {
		t.Fatalf("url %q", out.URL)
	}
	var body map[string]any
	if err := json.Unmarshal(out.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "gpt-5" {
		t.Fatalf("model not replaced: %v", body["model"])
	}
	if body["instructions"] != "be terse" {
		t.Fatalf("system not lifted into instructions: %v", body["instructions"])
	}
	if body["max_output_tokens"].(float64) != 64 {
		t.Fatalf("max_tokens not mapped: %v", body["max_output_tokens"])
	}
	if _, hasMessages := body["messages"]; hasMessages {
		t.Fatal("Responses body must not carry messages")
	}
	input, ok := body["input"].([]any)
	if !ok || len(input) != 1 {
		t.Fatalf("input %v", body["input"])
	}
}

// TestParseResponsesResponse: usage uses input_tokens/output_tokens and the
// answer is reshaped into a chat completion.
func TestParseResponsesResponse(t *testing.T) {
	raw := []byte(`{
	  "id":"resp_1","object":"response","status":"completed",
	  "output":[
	    {"type":"message","role":"assistant",
	     "content":[{"type":"output_text","text":"hello"}]}
	  ],
	  "usage":{"input_tokens":10,"output_tokens":4,
	    "input_tokens_details":{"cached_tokens":3}}
	}`)
	resp, usage, err := ParseResponse("responses", responsesModel(), 200, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	if usage.Input != 10 || usage.Output != 4 || usage.Cached != 3 {
		t.Fatalf("usage %+v", usage)
	}
	m, ok := resp.(map[string]any)
	if !ok {
		t.Fatalf("resp %T", resp)
	}
	choices, _ := m["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("choices %v", m["choices"])
	}
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "hello" {
		t.Fatalf("content %v", msg["content"])
	}
}

// TestResponsesSSE: streamed Responses events become chat chunks and usage is
// captured from response.completed.
func TestResponsesSSE(t *testing.T) {
	c := NewResponsesSSE("gpt-5")
	outs, done, err := c.Handle("", []byte(`{"type":"response.output_text.delta","delta":"hel"}`))
	if err != nil || done || len(outs) == 0 {
		t.Fatalf("delta: outs=%d done=%v err=%v", len(outs), done, err)
	}
	_, done, _ = c.Handle("", []byte(`{"type":"response.completed","response":{"usage":{"input_tokens":5,"output_tokens":2}}}`))
	if !done {
		t.Fatal("response.completed must end the stream")
	}
	if u := c.Usage(); u.Input != 5 || u.Output != 2 {
		t.Fatalf("usage %+v", u)
	}
}

// TestDirectSameFormatKeepsUnknownFields is the point of the same-format path:
// a Responses body carrying fields the canonical shape has no slot for reaches
// the upstream intact. The canonical body in RawBody deliberately lacks them.
func TestDirectSameFormatKeepsUnknownFields(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://api.openai.com"}
	clientBody := []byte(`{
	  "model":"client-name",
	  "input":"hi",
	  "store":true,
	  "previous_response_id":"resp_prev",
	  "reasoning":{"effort":"high"},
	  "tools":[{"type":"web_search"}]
	}`)
	canonical := []byte(`{"model":"client-name","messages":[{"role":"user","content":"hi"}]}`)
	req := &protocol.CanonicalRequest{
		Model: "client-name", Kind: protocol.KindChat,
		ClientFormat: "responses", ClientBody: clientBody,
	}
	req.SetRawBody(canonical)

	out, err := BuildUpstream(req, spec, responsesModel(), provider.Endpoint{Format: "responses", Path: "/v1/responses"})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(out.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["store"] != true {
		t.Fatalf("store dropped: %v", body)
	}
	if body["previous_response_id"] != "resp_prev" {
		t.Fatalf("previous_response_id dropped: %v", body)
	}
	if body["reasoning"] == nil {
		t.Fatalf("reasoning dropped: %v", body)
	}
	// The model field is still rewritten to the upstream id.
	if body["model"] != "gpt-5" {
		t.Fatalf("model not replaced: %v", body["model"])
	}
	// The client body, not the canonical one, was sent.
	if body["input"] != "hi" {
		t.Fatalf("input missing: %v", body)
	}
	if _, ok := body["messages"]; ok {
		t.Fatal("canonical messages leaked into a Responses body")
	}
}

// TestDirectSameFormatAppliesRules: endpoint request rules still run on the
// direct body.
func TestDirectSameFormatAppliesRules(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://api.anthropic.com"}
	req := &protocol.CanonicalRequest{
		Model: "c", Kind: protocol.KindChat,
		ClientFormat: "anthropic",
		ClientBody:   []byte(`{"model":"c","messages":[{"role":"user","content":"hi"}]}`),
	}
	req.SetRawBody([]byte(`{"model":"c","messages":[{"role":"user","content":"hi"}]}`))
	model := provider.ModelSpec{ID: "claude", Kind: protocol.KindChat}
	ep := provider.Endpoint{
		Format: "anthropic", Path: "/v1/messages",
		Request: &provider.RequestRules{
			Defaults: map[string]any{"max_tokens": 8192},
			Remove:   []string{"messages"},
		},
	}
	out, err := BuildUpstream(req, spec, model, ep)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(out.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["max_tokens"].(float64) != 8192 {
		t.Fatalf("default not applied: %v", body)
	}
	if _, ok := body["messages"]; ok {
		t.Fatal("remove rule not applied")
	}
}

// TestNoClientBodyFallsBackToConversion: without a client body the endpoint
// converts the canonical form as before.
func TestNoClientBodyFallsBackToConversion(t *testing.T) {
	spec := &provider.Spec{BaseURL: "https://api.openai.com"}
	req := &protocol.CanonicalRequest{
		Model: "m", Kind: protocol.KindChat, ClientFormat: "openai",
	}
	req.SetRawBody([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	out, err := BuildUpstream(req, spec, responsesModel(), provider.Endpoint{Format: "responses", Path: "/v1/responses"})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(out.Body, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["input"]; !ok {
		t.Fatalf("openai client must still be converted to Responses: %v", body)
	}
}

// TestValidationAcceptsResponsesFormat lives in the provider package, where
// spec parsing is defined.

// TestResponsesUsageReadsReasoning: output_tokens_details.reasoning_tokens is
// a subset of output_tokens and must be captured for reporting and pricing.
func TestResponsesUsageReadsReasoning(t *testing.T) {
	raw := []byte(`{
	  "id":"resp_1","object":"response","status":"completed",
	  "output":[{"type":"message","role":"assistant",
	    "content":[{"type":"output_text","text":"hi"}]}],
	  "usage":{"input_tokens":10,"output_tokens":8,
	    "input_tokens_details":{"cached_tokens":3},
	    "output_tokens_details":{"reasoning_tokens":5}}
	}`)
	_, u, err := ParseResponse("responses", responsesModel(), 200, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Input != 10 || u.Output != 8 || u.Cached != 3 || u.Reasoning != 5 {
		t.Fatalf("usage %+v", u)
	}
}
