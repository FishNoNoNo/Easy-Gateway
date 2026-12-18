package endpoint

import (
	"encoding/json"
	"fmt"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

// AnthropicSSE converts an Anthropic Messages SSE stream into OpenAI
// chat.completion.chunk frames. Output StreamEvent.Data already holds the JSON;
// the caller writes "data: " + Data + "\n\n".
type AnthropicSSE struct {
	model    string
	id       string
	created  int64
	started  bool
	idx      int
	toolBy   map[int]int // anthropic content block index -> openai tool index
	nextTool int
	usage    protocol.Usage
	// finished records that a terminal frame (message_stop, or an error) was
	// already emitted, so Finalize does not repeat it.
	finished bool
	// finishReason and usageReported capture the stop reason and final usage
	// from message_delta, for the terminal chunk Finalize may still need.
	finishReason string
	usageSent    bool
}

// NewAnthropicSSE creates a stream converter.
func NewAnthropicSSE(model string) *AnthropicSSE {
	return &AnthropicSSE{
		model:  model,
		id:     "chatcmpl-anthropic",
		toolBy: map[int]int{},
	}
}

// Handle processes one SSE event (name + data). It returns OpenAI chunk
// payloads (each already JSON) and a done flag.
func (s *AnthropicSSE) Handle(event string, data []byte) (out [][]byte, done bool, err error) {
	var ev map[string]any
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, false, fmt.Errorf("anthropic sse: %w", err)
	}
	switch event {
	case "message_start":
		s.started = true
		msg, _ := ev["message"].(map[string]any)
		if msg != nil {
			if id, ok := msg["id"].(string); ok && id != "" {
				s.id = id
			}
			if u, ok := msg["usage"].(map[string]any); ok {
				s.usage.Cached = usageInt(u, "cache_read_input_tokens")
				s.usage.CacheWrite = usageInt(u, "cache_creation_input_tokens")
				s.usage.Input = usageInt(u, "input_tokens") + s.usage.Cached + s.usage.CacheWrite
				s.usage.Output = usageInt(u, "output_tokens")
				s.usage.RawUsage = copyMap(u)
			}
		}
		chunk := s.chunk(map[string]any{"role": "assistant", "content": ""}, nil)
		return [][]byte{mustJSON(chunk)}, false, nil

	case "content_block_start":
		block, _ := ev["content_block"].(map[string]any)
		if block == nil {
			return nil, false, nil
		}
		if block["type"] == "tool_use" {
			idx := intAt(ev, "index")
			toolIdx := s.nextTool
			s.nextTool++
			s.toolBy[idx] = toolIdx
			delta := map[string]any{"tool_calls": []any{map[string]any{
				"index": toolIdx,
				"id":    block["id"],
				"type":  "function",
				"function": map[string]any{
					"name":      block["name"],
					"arguments": "",
				},
			}}}
			return [][]byte{mustJSON(s.chunk(delta, nil))}, false, nil
		}
		return nil, false, nil

	case "content_block_delta":
		delta, _ := ev["delta"].(map[string]any)
		if delta == nil {
			return nil, false, nil
		}
		switch delta["type"] {
		case "text_delta":
			text, _ := delta["text"].(string)
			return [][]byte{mustJSON(s.chunk(map[string]any{"content": text}, nil))}, false, nil
		case "input_json_delta":
			idx := intAt(ev, "index")
			toolIdx, ok := s.toolBy[idx]
			if !ok {
				return nil, false, nil
			}
			partial, _ := delta["partial_json"].(string)
			d := map[string]any{"tool_calls": []any{map[string]any{
				"index": toolIdx,
				"function": map[string]any{
					"arguments": partial,
				},
			}}}
			return [][]byte{mustJSON(s.chunk(d, nil))}, false, nil
		}
		return nil, false, nil

	case "message_delta":
		if d, ok := ev["delta"].(map[string]any); ok {
			if sr, ok := d["stop_reason"].(string); ok {
				finish := mapStopReason(sr)
				if u, ok := ev["usage"].(map[string]any); ok {
					s.usage.Output = usageInt(u, "output_tokens")
					s.usage.RawUsage = mergeMaps(s.usage.RawUsage, u)
				}
				s.finishReason = finish
				s.usageSent = true
				chunk := s.chunk(map[string]any{}, &finish)
				chunk["usage"] = map[string]any{
					"prompt_tokens":     s.usage.Input,
					"completion_tokens": s.usage.Output,
					"total_tokens":      s.usage.Input + s.usage.Output,
				}
				return [][]byte{mustJSON(chunk)}, false, nil
			}
		}
		return nil, false, nil

	case "message_stop":
		s.finished = true
		return [][]byte{[]byte("[DONE]")}, true, nil

	case "error":
		s.finished = true
		e, _ := ev["error"].(map[string]any)
		payload, _ := json.Marshal(map[string]any{"error": e})
		return [][]byte{payload}, true, nil
	}
	return nil, false, nil
}

// Finalize completes a stream whose upstream ended without its protocol's own
// terminal event. In the Anthropic case message_stop is missing, so the client
// would wait forever for [DONE]; a stop chunk is emitted first if
// message_delta never carried the finish reason, so the client sees the end
// signal it expects.
func (s *AnthropicSSE) Finalize() [][]byte {
	if s.finished {
		return nil
	}
	s.finished = true
	var out [][]byte
	if !s.usageSent {
		finish := s.finishReason
		if finish == "" {
			finish = "stop"
		}
		chunk := s.chunk(map[string]any{}, &finish)
		chunk["usage"] = map[string]any{
			"prompt_tokens":     s.usage.Input,
			"completion_tokens": s.usage.Output,
			"total_tokens":      s.usage.Input + s.usage.Output,
		}
		out = append(out, mustJSON(chunk))
	}
	return append(out, []byte("[DONE]"))
}

// StreamConverter turns one upstream SSE event into canonical (OpenAI chat
// chunk) frames. done reports that the upstream stream reached its end.
//
// Finalize runs once when the upstream stream ends for any reason. A converter
// that has not emitted its terminal frame yet must do so there: Anthropic
// clients wait for message_stop, and an OpenAI client waiting for [DONE] hangs
// until the connection is closed. The engine calls it on EOF too, not only on
// the protocol's own end event.
type StreamConverter interface {
	Handle(event string, data []byte) (out [][]byte, done bool, err error)
	// Finalize returns the frames that complete the stream. It is idempotent:
	// a converter whose protocol end was already seen returns nothing.
	Finalize() [][]byte
	Usage() protocol.Usage
}

// NewStreamConverter returns the converter for an upstream format, or nil when
// the format is openai and its frames pass through unchanged.
func NewStreamConverter(format, model string) StreamConverter {
	switch format {
	case "anthropic":
		return NewAnthropicSSE(model)
	case "responses":
		return NewResponsesSSE(model)
	case "gemini":
		return NewGeminiSSE(model)
	}
	return nil
}

// Usage returns the accumulated usage.
func (s *AnthropicSSE) Usage() protocol.Usage { return s.usage }

func (s *AnthropicSSE) chunk(delta map[string]any, finish *string) map[string]any {
	if s.created == 0 {
		s.created = nowUnix()
	}
	c := map[string]any{
		"id":      s.id,
		"object":  "chat.completion.chunk",
		"created": s.created,
		"model":   s.model,
		"choices": []any{map[string]any{
			"index": 0,
			"delta": delta,
		}},
	}
	if finish != nil {
		ch := c["choices"].([]any)[0].(map[string]any)
		ch["finish_reason"] = *finish
	}
	return c
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(`{"error":{"message":"encode failed"}}`)
	}
	return b
}

func usageInt(u map[string]any, key string) int64 {
	switch v := u[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func intAt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func nowUnix() int64 { return timeNow().Unix() }

// ParseResponse parses a non-streaming upstream response into a canonical
// response object plus usage.
func ParseResponse(format string, model provider.ModelSpec, status int, header map[string][]string, body []byte) (any, protocol.Usage, error) {
	switch format {
	case "anthropic":
		resp, err := ToAnthropicResponse(body, model)
		if err != nil {
			return nil, protocol.Usage{}, err
		}
		u := protocol.Usage{}
		if um, ok := resp["usage"].(map[string]any); ok {
			u = usageFromChatUsage(um)
		}
		// The converted usage above is the OpenAI shape; the raw copy must be
		// the upstream's own Anthropic object, not the converted one.
		u.RawUsage = RawUsageOf(body, "usage")
		return resp, u, nil
	case "responses":
		return ParseResponsesResponse(body, model)
	case "gemini":
		return ParseGeminiResponse(body, model)
	default:
		// openai passthrough: parse only to extract usage if present.
		var resp any
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, protocol.Usage{}, nil
		}
		u := protocol.Usage{}
		if m, ok := resp.(map[string]any); ok {
			if um, ok := m["usage"].(map[string]any); ok {
				u = usageFromChatUsage(um)
			}
		}
		return resp, u, nil
	}
}

// usageFromChatUsage reads a canonical chat usage object into protocol.Usage.
// Cached and CacheWrite are subsets of Input, and Reasoning is a subset of
// Output; both report distinct counters in the details objects.
func usageFromChatUsage(um map[string]any) protocol.Usage {
	u := protocol.Usage{
		Input:    usageInt(um, "prompt_tokens"),
		Output:   usageInt(um, "completion_tokens"),
		RawUsage: copyMap(um),
	}
	if d, ok := um["prompt_tokens_details"].(map[string]any); ok {
		u.Cached = usageInt(d, "cached_tokens")
		u.CacheWrite = usageInt(d, "cache_write_tokens")
	}
	if d, ok := um["completion_tokens_details"].(map[string]any); ok {
		u.Reasoning = usageInt(d, "reasoning_tokens")
	}
	return u
}

// Switchable reports whether an error class triggers endpoint failover.
func Switchable(class protocol.ErrorClass) bool {
	switch class {
	case protocol.ClassNetwork, protocol.ClassTimeout, protocol.ClassRate,
		protocol.ClassOverload, protocol.ClassModelNotFound:
		return true
	}
	return false
}
