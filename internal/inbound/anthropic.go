package inbound

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

// anthropicRequest converts a Messages API request into a canonical OpenAI
// chat-completions body:
//
//	system            -> a leading system message
//	tool_use blocks   -> assistant.tool_calls
//	tool_result blks  -> role:"tool" messages
//	image blocks      -> image_url parts
//	thinking blocks   -> dropped (canonical chat has no equivalent)
//
// Fields with no chat-completions counterpart (top_k, metadata, thinking) are
// dropped rather than forwarded, because the upstream is not Anthropic.
func anthropicRequest(in map[string]any) (map[string]any, error) {
	model, _ := in["model"].(string)
	if model == "" {
		return nil, fmt.Errorf("model is required")
	}
	out := map[string]any{"model": model}

	msgs := make([]any, 0, 8)
	if s := systemText(in["system"]); s != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": s})
	}
	list, _ := in["messages"].([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		switch role, _ := m["role"].(string); role {
		case "assistant":
			if msg := anthropicAssistant(m); msg != nil {
				msgs = append(msgs, msg)
			}
		case "user":
			msgs = append(msgs, anthropicUser(m)...)
		default:
			if c := contentToOpenAI(m["content"]); c != nil {
				msgs = append(msgs, map[string]any{"role": role, "content": c})
			}
		}
	}
	if len(msgs) == 0 {
		return nil, fmt.Errorf("messages is required")
	}
	out["messages"] = msgs

	for _, k := range []string{"max_tokens", "temperature", "top_p", "stream"} {
		if v, ok := in[k]; ok {
			out[k] = v
		}
	}
	if v, ok := in["stop_sequences"]; ok {
		out["stop"] = v
	}
	if v, ok := in["tools"]; ok {
		out["tools"] = anthropicTools(v)
	}
	if v, ok := in["tool_choice"]; ok {
		out["tool_choice"] = anthropicToolChoice(v)
	}
	// reasoning_effort is the portable strength control every OpenAI-compatible
	// upstream understands; thinking.budget_tokens is Anthropic's. Map the
	// budget onto an effort tier so a cross-format request keeps the intent
	// instead of silently losing it. An explicit reasoning_effort wins.
	if _, has := out["reasoning_effort"]; !has {
		if e := effortFromThinking(in["thinking"]); e != "" {
			out["reasoning_effort"] = e
		}
	}
	return out, nil
}

// effortFromThinking maps an Anthropic thinking block onto an OpenAI-style
// reasoning effort tier. The tiers are deliberately coarse: they describe the
// intent ("think harder"), not an exact token budget, which cannot be carried
// across protocols faithfully.
func effortFromThinking(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	if t, _ := m["type"].(string); t == "disabled" {
		return ""
	}
	budget := 0
	switch n := m["budget_tokens"].(type) {
	case float64:
		budget = int(n)
	case int:
		budget = n
	case json.Number:
		if i, err := n.Int64(); err == nil {
			budget = int(i)
		}
	}
	switch {
	case budget <= 0:
		return "medium"
	case budget < 4096:
		return "low"
	case budget < 16384:
		return "medium"
	default:
		return "high"
	}
}

// systemText flattens the Messages `system` field: a string or text blocks.
func systemText(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case []any:
		var b strings.Builder
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

func anthropicAssistant(m map[string]any) map[string]any {
	var text strings.Builder
	var toolCalls []any
	switch c := m["content"].(type) {
	case string:
		text.WriteString(c)
	case []any:
		for _, item := range c {
			b, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch b["type"] {
			case "text":
				if t, ok := b["text"].(string); ok {
					text.WriteString(t)
				}
			case "tool_use":
				args, err := json.Marshal(b["input"])
				if err != nil || len(args) == 0 {
					args = []byte("{}")
				}
				toolCalls = append(toolCalls, map[string]any{
					"id":   b["id"],
					"type": "function",
					"function": map[string]any{
						"name":      b["name"],
						"arguments": string(args),
					},
				})
			}
		}
	}
	if text.Len() == 0 && len(toolCalls) == 0 {
		// Nothing survives the conversion (e.g. a thinking-only turn). Emitting
		// an empty message would break strict upstreams.
		return nil
	}
	msg := map[string]any{"role": "assistant", "content": text.String()}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	return msg
}

func anthropicUser(m map[string]any) []any {
	switch c := m["content"].(type) {
	case string:
		return []any{map[string]any{"role": "user", "content": c}}
	case []any:
		var out []any
		var rest []any
		for _, item := range c {
			b, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if b["type"] == "tool_result" {
				// OpenAI wants tool results as their own role, immediately after
				// the assistant turn that requested them.
				out = append(out, map[string]any{
					"role":         "tool",
					"tool_call_id": b["tool_use_id"],
					"content":      blocksText(b["content"]),
				})
				continue
			}
			if p := openAIPart(b); p != nil {
				rest = append(rest, p)
			}
		}
		if len(rest) > 0 {
			out = append(out, map[string]any{"role": "user", "content": rest})
		}
		return out
	}
	return nil
}

// blocksText flattens tool_result content: a string, or text blocks.
func blocksText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

// contentToOpenAI converts a generic content value (string or blocks).
func contentToOpenAI(v any) any {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		parts := make([]any, 0, len(c))
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				if p := openAIPart(m); p != nil {
					parts = append(parts, p)
				}
			}
		}
		if len(parts) == 1 {
			if t, ok := parts[0].(map[string]any); ok && t["type"] == "text" {
				return t["text"]
			}
		}
		return parts
	}
	return nil
}

// openAIPart converts one Anthropic content block into a chat content part.
func openAIPart(b map[string]any) map[string]any {
	switch b["type"] {
	case "text":
		return map[string]any{"type": "text", "text": b["text"]}
	case "image":
		if u := imageURL(b); u != "" {
			return map[string]any{"type": "image_url", "image_url": map[string]any{"url": u}}
		}
	}
	return nil
}

// imageURL renders an Anthropic image source as a URL chat can carry.
func imageURL(b map[string]any) string {
	src, _ := b["source"].(map[string]any)
	if src == nil {
		return ""
	}
	switch src["type"] {
	case "base64":
		media, _ := src["media_type"].(string)
		data, _ := src["data"].(string)
		if data == "" {
			return ""
		}
		if media == "" {
			media = "image/png"
		}
		return "data:" + media + ";base64," + data
	case "url":
		u, _ := src["url"].(string)
		return u
	}
	return ""
}

func anthropicTools(v any) any {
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
		// Server-side tools (computer_use, web_search) have no chat analog.
		if typ, _ := t["type"].(string); typ != "" && typ != "custom" {
			continue
		}
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t["name"],
				"description": t["description"],
				"parameters":  orEmptySchema(t["input_schema"]),
			},
		})
	}
	return out
}

func anthropicToolChoice(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	switch m["type"] {
	case "auto":
		return "auto"
	case "any":
		return "required"
	case "none":
		return "none"
	case "tool":
		return map[string]any{"type": "function", "function": map[string]any{"name": m["name"]}}
	}
	return v
}

func orEmptySchema(v any) any {
	if v == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return v
}

// ---- response side -------------------------------------------------------

// toAnthropicResponse converts a canonical chat completion into a Messages
// object. An upstream error object is reshaped into Anthropic's error envelope.
func toAnthropicResponse(resp map[string]any, model string) ([]byte, error) {
	if e, ok := resp["error"]; ok {
		typ, msg := errMessage(e)
		return json.Marshal(map[string]any{
			"type":  "error",
			"error": map[string]any{"type": knownAnthropicError(typ), "message": msg},
		})
	}

	msg := firstMessage(resp)
	blocks := make([]any, 0, 4)
	if text := messageText(msg); text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, tc := range toolCallsOf(msg) {
		blocks = append(blocks, toolUseBlock(tc))
	}

	out := map[string]any{
		"id":            newID("msg_"),
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       blocks,
		"stop_reason":   anthropicStopReason(finishReason(resp)),
		"stop_sequence": nil,
		"usage":         anthropicUsage(resp["usage"]),
	}
	return json.Marshal(out)
}

func firstMessage(resp map[string]any) map[string]any {
	choices, _ := resp["choices"].([]any)
	if len(choices) == 0 {
		return nil
	}
	choice, _ := choices[0].(map[string]any)
	msg, _ := choice["message"].(map[string]any)
	return msg
}

func finishReason(resp map[string]any) string {
	choices, _ := resp["choices"].([]any)
	if len(choices) == 0 {
		return ""
	}
	choice, _ := choices[0].(map[string]any)
	fr, _ := choice["finish_reason"].(string)
	return fr
}

func messageText(msg map[string]any) string {
	if msg == nil {
		return ""
	}
	switch c := msg["content"].(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

func toolCallsOf(msg map[string]any) []any {
	if msg == nil {
		return nil
	}
	tcs, _ := msg["tool_calls"].([]any)
	return tcs
}

func toolUseBlock(tc any) map[string]any {
	t, _ := tc.(map[string]any)
	fn, _ := t["function"].(map[string]any)
	var input any = map[string]any{}
	if args, ok := fn["arguments"].(string); ok && args != "" {
		if err := json.Unmarshal([]byte(args), &input); err != nil {
			input = map[string]any{}
		}
	}
	return map[string]any{
		"type":  "tool_use",
		"id":    t["id"],
		"name":  fn["name"],
		"input": input,
	}
}

// anthropicUsage converts canonical usage into Messages usage. Anthropic
// reports cached tokens separately from input_tokens, so they are subtracted.
func anthropicUsage(v any) map[string]any {
	u, _ := v.(map[string]any)
	prompt := intOf(u["prompt_tokens"])
	completion := intOf(u["completion_tokens"])
	cached := nestedInt(u, "prompt_tokens_details", "cached_tokens")
	cacheWrite := nestedInt(u, "prompt_tokens_details", "cache_write_tokens")
	input := prompt - cached - cacheWrite
	if input < 0 {
		input = 0
	}
	out := map[string]any{"input_tokens": input, "output_tokens": completion}
	if cached > 0 {
		out["cache_read_input_tokens"] = cached
	}
	if cacheWrite > 0 {
		out["cache_creation_input_tokens"] = cacheWrite
	}
	return out
}

func anthropicStopReason(finish string) string {
	switch finish {
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	case "content_filter":
		return "refusal"
	default:
		return "end_turn"
	}
}

// ---- streaming -----------------------------------------------------------

// anthStream turns canonical chat chunks into Messages SSE events.
type anthStream struct {
	model    string
	id       string
	input      int64
	output     int64
	cached     int64
	cacheWrite int64
	hasUsage   bool

	block    int // index of the block currently open, -1 when none
	kind     string
	toolBlks map[int]int // openai tool index -> anthropic block index
}

// convertAnthropicStream rewrites canonical chunks as Messages events.
// inputHint is a local token estimate used until the upstream reports usage.
func convertAnthropicStream(in <-chan protocol.StreamEvent, model string, inputHint int64) <-chan protocol.StreamEvent {
	out := make(chan protocol.StreamEvent, 16)
	go func() {
		defer close(out)
		s := &anthStream{
			model: model, id: newID("msg_"), input: inputHint,
			block: -1, toolBlks: map[int]int{},
		}
		s.emit(out, "message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id": s.id, "type": "message", "role": "assistant", "model": model,
				"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
				"usage": map[string]any{"input_tokens": s.input, "output_tokens": 0},
			},
		})

		finish := ""
		for ev := range in {
			if ev.Comment != "" {
				out <- ev
				continue
			}
			data := strings.TrimSpace(string(ev.Data))
			if data == "" {
				continue
			}
			if data == "[DONE]" {
				break
			}
			var chunk map[string]any
			if json.Unmarshal([]byte(data), &chunk) != nil {
				continue
			}
			if e, ok := chunk["error"]; ok {
				typ, msg := errMessage(e)
				s.emit(out, "error", map[string]any{
					"type":  "error",
					"error": map[string]any{"type": knownAnthropicError(typ), "message": msg},
				})
				continue
			}
			if u, ok := chunk["usage"].(map[string]any); ok {
				s.recordUsage(u)
			}
			choices, _ := chunk["choices"].([]any)
			if len(choices) == 0 {
				continue
			}
			choice, _ := choices[0].(map[string]any)
			if delta, ok := choice["delta"].(map[string]any); ok {
				if t, ok := delta["content"].(string); ok && t != "" {
					s.text(out, t)
				}
				if tcs, ok := delta["tool_calls"].([]any); ok {
					for _, tc := range tcs {
						s.toolCall(out, tc)
					}
				}
			}
			if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
				finish = fr
			}
		}

		s.closeBlock(out)
		usage := map[string]any{"output_tokens": s.output}
		if s.hasUsage {
			usage["input_tokens"] = s.input
			if s.cached > 0 {
				usage["cache_read_input_tokens"] = s.cached
			}
		}
		s.emit(out, "message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": anthropicStopReason(finish), "stop_sequence": nil},
			"usage": usage,
		})
		s.emit(out, "message_stop", map[string]any{"type": "message_stop"})
	}()
	return out
}

func (s *anthStream) recordUsage(u map[string]any) {
	s.hasUsage = true
	prompt := intOf(u["prompt_tokens"])
	s.output = intOf(u["completion_tokens"])
	s.cached = nestedInt(u, "prompt_tokens_details", "cached_tokens")
	s.cacheWrite = nestedInt(u, "prompt_tokens_details", "cache_write_tokens")
	// Only overwrite the estimate when the upstream actually reported input.
	if prompt > 0 {
		s.input = prompt - s.cached - s.cacheWrite
		if s.input < 0 {
			s.input = 0
		}
	}
}

func (s *anthStream) text(out chan<- protocol.StreamEvent, t string) {
	if s.kind != "text" {
		s.closeBlock(out)
		s.block++
		s.kind = "text"
		s.emit(out, "content_block_start", map[string]any{
			"type": "content_block_start", "index": s.block,
			"content_block": map[string]any{"type": "text", "text": ""},
		})
	}
	s.emit(out, "content_block_delta", map[string]any{
		"type": "content_block_delta", "index": s.block,
		"delta": map[string]any{"type": "text_delta", "text": t},
	})
}

func (s *anthStream) toolCall(out chan<- protocol.StreamEvent, v any) {
	tc, _ := v.(map[string]any)
	if tc == nil {
		return
	}
	oi := intAt(tc, "index")
	fn, _ := tc["function"].(map[string]any)
	idx, ok := s.toolBlks[oi]
	if !ok {
		if s.kind == "text" {
			s.closeBlock(out)
		}
		s.block++
		s.kind = "tool"
		idx = s.block
		s.toolBlks[oi] = idx
		s.emit(out, "content_block_start", map[string]any{
			"type": "content_block_start", "index": idx,
			"content_block": map[string]any{
				"type": "tool_use", "id": tc["id"], "name": fn["name"], "input": map[string]any{},
			},
		})
	}
	if args, ok := fn["arguments"].(string); ok && args != "" {
		s.emit(out, "content_block_delta", map[string]any{
			"type": "content_block_delta", "index": idx,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": args},
		})
	}
}

func (s *anthStream) closeBlock(out chan<- protocol.StreamEvent) {
	if s.block < 0 || s.kind == "" {
		return
	}
	s.emit(out, "content_block_stop", map[string]any{
		"type": "content_block_stop", "index": s.block,
	})
	s.kind = ""
}

func (s *anthStream) emit(out chan<- protocol.StreamEvent, event string, payload map[string]any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	out <- protocol.StreamEvent{Event: event, Data: b}
}
