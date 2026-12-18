package endpoint

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

// This file owns the "responses" upstream format: the OpenAI Responses API as a
// wire the gateway sends to. It is the mirror image of internal/inbound's
// Responses handling — that one adapts a Responses *client*, this one adapts a
// Responses *upstream*. Chat completions is the canonical shape on both sides,
// so the two never meet.
//
// Only the parts the gateway routes are converted. Responses-only knobs with no
// chat counterpart (store, previous_response_id, reasoning effort objects,
// built-in tools) are dropped rather than forwarded, because the canonical body
// never carried them.

// ToResponsesRequest converts a canonical chat request into a Responses
// request. tool_calls and role:"tool" messages become the flat function_call /
// function_call_output items the Responses API expects. modelField names the
// output key the model goes under (usually "model").
func ToResponsesRequest(body map[string]any, model provider.ModelSpec, rules provider.RequestRules, modelField string) (map[string]any, error) {
	out := map[string]any{orDefault(modelField, "model"): model.UpstreamName()}

	// system messages become instructions; they are not part of input.
	var sys []string
	var input []any
	list, _ := body["messages"].([]any)
	var pendingCalls []any
	flush := func() {
		if len(pendingCalls) == 0 {
			return
		}
		input = append(input, pendingCalls...)
		pendingCalls = nil
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		switch role {
		case "system", "developer":
			if s := contentText(m["content"]); s != "" {
				sys = append(sys, s)
			}
		case "assistant":
			flush()
			if text := contentText(m["content"]); text != "" {
				input = append(input, map[string]any{
					"type": "message", "role": "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": text}},
				})
			}
			if tcs, ok := m["tool_calls"].([]any); ok {
				for _, tc := range tcs {
					t, _ := tc.(map[string]any)
					fn, _ := t["function"].(map[string]any)
					args, _ := fn["arguments"].(string)
					if args == "" {
						args = "{}"
					}
					input = append(input, map[string]any{
						"type": "function_call", "call_id": t["id"],
						"name": fn["name"], "arguments": args,
					})
				}
			}
		case "tool":
			input = append(input, map[string]any{
				"type": "function_call_output", "call_id": m["tool_call_id"],
				"output": contentText(m["content"]),
			})
		default:
			flush()
			input = append(input, map[string]any{
				"type": "message", "role": role, "content": chatToResponsesContent(m["content"]),
			})
		}
	}
	flush()
	if len(sys) > 0 {
		out["instructions"] = strings.Join(sys, "\n\n")
	}
	if len(input) > 0 {
		out["input"] = input
	}

	for _, k := range []string{"temperature", "top_p", "stream"} {
		if v, ok := body[k]; ok {
			out[k] = v
		}
	}
	if v, ok := body["max_tokens"]; ok {
		out["max_output_tokens"] = v
	} else if v, ok := body["max_completion_tokens"]; ok {
		out["max_output_tokens"] = v
	}
	if v, ok := body["tools"]; ok {
		out["tools"] = chatToResponsesTools(v)
	}
	if v, ok := body["tool_choice"]; ok {
		out["tool_choice"] = chatToResponsesToolChoice(v)
	}
	for k, v := range rules.Defaults {
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	for _, k := range rules.Remove {
		delete(out, k)
	}
	return out, nil
}

func chatToResponsesContent(v any) any {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		parts := make([]any, 0, len(c))
		for _, item := range c {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch m["type"] {
			case "text":
				parts = append(parts, map[string]any{"type": "input_text", "text": m["text"]})
			case "image_url":
				url := ""
				if iu, ok := m["image_url"].(map[string]any); ok {
					url, _ = iu["url"].(string)
				}
				if url != "" {
					parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
				}
			}
		}
		return parts
	}
	return nil
}

func chatToResponsesTools(v any) any {
	list, ok := v.([]any)
	if !ok {
		return v
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, _ := t["function"].(map[string]any)
		if fn == nil {
			out = append(out, t)
			continue
		}
		tool := map[string]any{"type": "function", "name": fn["name"]}
		if d, ok := fn["description"]; ok {
			tool["description"] = d
		}
		tool["parameters"] = orEmptySchema(fn["parameters"])
		out = append(out, tool)
	}
	return out
}

func chatToResponsesToolChoice(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	if fn, ok := m["function"].(map[string]any); ok {
		return map[string]any{"type": "function", "name": fn["name"]}
	}
	return v
}

// ParseResponsesResponse converts a Responses answer into a canonical chat
// completion plus usage. The usage object uses input_tokens/output_tokens, not
// prompt_tokens/completion_tokens, which is why the shared openai parser cannot
// read it.
func ParseResponsesResponse(body []byte, model provider.ModelSpec) (any, protocol.Usage, error) {
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		// A non-JSON body is not a Responses answer; let the caller record it.
		return nil, protocol.Usage{}, nil
	}
	if e, ok := resp["error"]; ok {
		return map[string]any{"error": e}, usageToProtocol(resp["usage"]), nil
	}

	var text strings.Builder
	var toolCalls []any
	if output, ok := resp["output"].([]any); ok {
		for _, item := range output {
			it, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch it["type"] {
			case "message":
				writeResponsesText(&text, it["content"])
			case "function_call":
				args, _ := it["arguments"].(string)
				if args == "" {
					args = "{}"
				}
				toolCalls = append(toolCalls, map[string]any{
					"id":   it["call_id"],
					"type": "function",
					"function": map[string]any{
						"name":      it["name"],
						"arguments": args,
					},
				})
			}
		}
	}

	msg := map[string]any{"role": "assistant", "content": text.String()}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	finish := "stop"
	if len(toolCalls) > 0 {
		finish = "tool_calls"
	}
	out := map[string]any{
		"id":      orAny(resp["id"], "chatcmpl-responses"),
		"object":  "chat.completion",
		"created": 0,
		"model":   model.UpstreamName(),
		"choices": []any{map[string]any{
			"index": 0, "message": msg, "finish_reason": finish,
		}},
	}
	if u := usageFromResponses(resp["usage"]); u != nil {
		out["usage"] = u
	}
	return out, usageToProtocol(resp["usage"]), nil
}

// usageFromResponses renders Responses usage in the canonical chat shape.
func usageFromResponses(v any) map[string]any {
	u, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	in := int64(0)
	if n, ok := u["input_tokens"].(float64); ok {
		in = int64(n)
	}
	out := int64(0)
	if n, ok := u["output_tokens"].(float64); ok {
		out = int64(n)
	}
	cached := int64(0)
	if d, ok := u["input_tokens_details"].(map[string]any); ok {
		if n, ok := d["cached_tokens"].(float64); ok {
			cached = int64(n)
		}
	}
	res := map[string]any{
		"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out,
	}
	if cached > 0 {
		res["prompt_tokens_details"] = map[string]any{"cached_tokens": cached}
	}
	return res
}

func usageToProtocol(v any) protocol.Usage {
	u, ok := v.(map[string]any)
	if !ok {
		return protocol.Usage{}
	}
	var out protocol.Usage
	out.Input = usageInt(u, "input_tokens")
	out.Output = usageInt(u, "output_tokens")
	out.RawUsage = copyMap(u)
	if d, ok := u["input_tokens_details"].(map[string]any); ok {
		out.Cached = usageInt(d, "cached_tokens")
	}
	if d, ok := u["output_tokens_details"].(map[string]any); ok {
		out.Reasoning = usageInt(d, "reasoning_tokens")
	}
	// Responses reports cached tokens as a subset of input_tokens already.
	if out.Cached > out.Input {
		out.Cached = out.Input
	}
	return out
}

func writeResponsesText(b *strings.Builder, v any) {
	list, ok := v.([]any)
	if !ok {
		return
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if m["type"] == "output_text" {
			if t, ok := m["text"].(string); ok {
				b.WriteString(t)
			}
		}
	}
}

// ResponsesSSE converts a Responses event stream into canonical chat chunks.
type ResponsesSSE struct {
	model  string
	usage  protocol.Usage
	reason string
	// finished records that a terminal frame was already emitted, so Finalize
	// does not repeat it.
	finished bool
	// sawTool turns the finish reason into tool_calls when the stream carried a
	// function call but no response.completed.
	sawTool bool
	// toolIdx maps a Responses output_index to a stable chat tool index.
	toolIdx map[int]int
}

// NewResponsesSSE creates a Responses stream converter.
func NewResponsesSSE(model string) *ResponsesSSE {
	return &ResponsesSSE{model: model}
}

// Handle processes one Responses SSE event. Responses events carry their own
// `type` field and are usually sent without an `event:` line, so the type is
// read from the payload.
func (s *ResponsesSSE) Handle(event string, data []byte) (out [][]byte, done bool, err error) {
	var ev map[string]any
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, false, fmt.Errorf("responses sse: %w", err)
	}
	typ, _ := ev["type"].(string)
	if typ == "" {
		typ = event
	}
	switch typ {
	case "response.output_text.delta":
		delta, _ := ev["delta"].(string)
		if delta == "" {
			return nil, false, nil
		}
		return [][]byte{mustJSON(s.chunk(map[string]any{"content": delta}, nil))}, false, nil

	case "response.output_item.added":
		item, _ := ev["item"].(map[string]any)
		if item != nil && item["type"] == "function_call" {
			// A Responses stream may carry several function calls — one per
			// output item. Each gets its own chat tool index so parallel calls
			// are not merged into one.
			idx := s.toolIndex(intAt(ev, "output_index"))
			s.sawTool = true
			return [][]byte{mustJSON(s.chunk(map[string]any{
				"tool_calls": []any{map[string]any{
					"index": idx, "id": item["call_id"], "type": "function",
					"function": map[string]any{"name": item["name"], "arguments": ""},
				}},
			}, nil))}, false, nil
		}
		return nil, false, nil

	case "response.function_call_arguments.delta":
		delta, _ := ev["delta"].(string)
		if delta == "" {
			return nil, false, nil
		}
		idx := s.toolIndex(intAt(ev, "output_index"))
		s.sawTool = true
		return [][]byte{mustJSON(s.chunk(map[string]any{
			"tool_calls": []any{map[string]any{
				"index": idx, "function": map[string]any{"arguments": delta},
			}},
		}, nil))}, false, nil

	case "response.completed":
		resp, _ := ev["response"].(map[string]any)
		if resp != nil {
			s.usage = usageToProtocol(resp["usage"])
			if hasFunctionCall(resp["output"]) {
				s.reason = "tool_calls"
			} else {
				s.reason = "stop"
			}
		}
		s.finished = true
		chunk := s.chunk(map[string]any{}, &s.reason)
		if s.usage.Input != 0 || s.usage.Output != 0 {
			chunk["usage"] = map[string]any{
				"prompt_tokens":     s.usage.Input,
				"completion_tokens": s.usage.Output,
				"total_tokens":      s.usage.Input + s.usage.Output,
			}
		}
		return [][]byte{mustJSON(chunk), []byte("[DONE]")}, true, nil

	case "response.failed", "error":
		s.finished = true
		e, _ := ev["error"].(map[string]any)
		payload, _ := json.Marshal(map[string]any{"error": e})
		return [][]byte{payload}, true, nil
	}
	return nil, false, nil
}

// toolIndex maps a Responses output_index to a stable chat tool index. Calls
// arrive interleaved with text items, so the raw output position is not a tool
// index; a running counter per output item keeps parallel calls distinct.
func (s *ResponsesSSE) toolIndex(outputIndex int) int {
	if s.toolIdx == nil {
		s.toolIdx = map[int]int{}
	}
	if idx, ok := s.toolIdx[outputIndex]; ok {
		return idx
	}
	idx := len(s.toolIdx)
	s.toolIdx[outputIndex] = idx
	return idx
}

// Finalize completes a stream whose upstream ended without response.completed
// or an error event. Without it an OpenAI client waits for [DONE] until the
// connection drops; the stop chunk carries the reason the stream implied.
func (s *ResponsesSSE) Finalize() [][]byte {
	if s.finished {
		return nil
	}
	s.finished = true
	reason := s.reason
	if reason == "" {
		if s.sawTool {
			reason = "tool_calls"
		} else {
			reason = "stop"
		}
	}
	chunk := s.chunk(map[string]any{}, &reason)
	if s.usage.Input != 0 || s.usage.Output != 0 {
		chunk["usage"] = map[string]any{
			"prompt_tokens":     s.usage.Input,
			"completion_tokens": s.usage.Output,
			"total_tokens":      s.usage.Input + s.usage.Output,
		}
	}
	return [][]byte{mustJSON(chunk), []byte("[DONE]")}
}

// Usage returns the accumulated usage.
func (s *ResponsesSSE) Usage() protocol.Usage { return s.usage }

func (s *ResponsesSSE) chunk(delta map[string]any, finish *string) map[string]any {
	c := map[string]any{
		"id": "chatcmpl-responses", "object": "chat.completion.chunk",
		"created": nowUnix(), "model": s.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta}},
	}
	if finish != nil {
		c["choices"].([]any)[0].(map[string]any)["finish_reason"] = *finish
	}
	return c
}

func hasFunctionCall(v any) bool {
	list, ok := v.([]any)
	if !ok {
		return false
	}
	for _, item := range list {
		if m, ok := item.(map[string]any); ok && m["type"] == "function_call" {
			return true
		}
	}
	return false
}
