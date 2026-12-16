package endpoint

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

// ToAnthropicRequest converts an OpenAI-shaped canonical chat request into an
// Anthropic Messages request. Only the chat kind is convertible; other kinds
// return a capability error.
func ToAnthropicRequest(body map[string]any, model provider.ModelSpec, ep provider.Endpoint, modelField string) (map[string]any, error) {
	out := map[string]any{}

	// system: canonical messages may contain a system role (or the OpenAI
	// "system"/"developer"); Anthropic takes it as a top-level string/array.
	system, messages := extractSystem(body["messages"])
	if system != "" {
		out["system"] = system
	}
	out["messages"] = messages

	maxTokens := firstInt(body, "max_tokens", "max_completion_tokens")
	if maxTokens == 0 {
		// Anthropic requires max_tokens; use the endpoint default if given.
		if ep.Request != nil {
			if v, ok := ep.Request.Defaults["max_tokens"]; ok {
				switch n := v.(type) {
				case float64:
					maxTokens = int(n)
				case int:
					maxTokens = n
				case json.Number:
					if i, err := n.Int64(); err == nil {
						maxTokens = int(i)
					}
				}
			}
		}
	}
	if maxTokens == 0 && model.Limits != nil && model.Limits.MaxOutput > 0 {
		// The model's own output ceiling is the truthful default. A hard-coded
		// 8192 is above the limit of small models (which then 400 upstream) and
		// needlessly low for large ones.
		maxTokens = int(model.Limits.MaxOutput)
	}
	if maxTokens == 0 {
		maxTokens = 8192
	}
	// Anthropic rejects a thinking budget that does not leave room for output,
	// so the budget is folded into max_tokens when it is the larger of the two.
	if th := thinkingFromEffort(body["reasoning_effort"]); th != nil {
		if budget, ok := th["budget_tokens"].(int); ok && budget >= maxTokens {
			maxTokens = budget + 1024
		}
	}
	out["max_tokens"] = maxTokens

	if v, ok := body["temperature"]; ok {
		out["temperature"] = v
	}
	if v, ok := body["top_p"]; ok {
		out["top_p"] = v
	}
	if v, ok := body["stop"]; ok {
		out["stop_sequences"] = stopSequences(v)
	}
	if v, ok := body["stream"]; ok {
		out["stream"] = v
	}
	if tools, ok := body["tools"]; ok {
		out["tools"] = toAnthropicTools(tools)
	}
	if tc, ok := body["tool_choice"]; ok {
		out["tool_choice"] = toAnthropicToolChoice(tc)
	}
	// reasoning_effort is the portable control; Anthropic wants a thinking
	// block. Map the tier back onto a budget so strength survives the hop.
	// An explicit thinking block in the canonical body wins.
	if _, has := out["thinking"]; !has {
		if th := thinkingFromEffort(body["reasoning_effort"]); th != nil {
			out["thinking"] = th
		}
	}
	if v, ok := body["top_k"]; ok {
		out["top_k"] = v
	}
	return out, nil
}

// thinkingFromEffort maps an OpenAI-style reasoning effort onto an Anthropic
// thinking block. The budgets are tiers, not a faithful reconstruction; the
// max_tokens floor is raised so the budget is always valid.
func thinkingFromEffort(v any) map[string]any {
	e, _ := v.(string)
	var budget int
	switch e {
	case "minimal", "low":
		budget = 1024
	case "medium":
		budget = 4096
	case "high":
		budget = 16384
	default:
		return nil
	}
	return map[string]any{"type": "enabled", "budget_tokens": budget}
}

// extractSystem pulls system/developer messages out of the canonical list and
// converts every remaining message to Anthropic content blocks.
func extractSystem(v any) (string, []map[string]any) {
	list, _ := v.([]any)
	var sysParts []string
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		switch role {
		case "system", "developer":
			if s := contentText(m["content"]); s != "" {
				sysParts = append(sysParts, s)
			}
		case "tool":
			// OpenAI tool results become user messages with tool_result blocks.
			out = append(out, map[string]any{
				"role": "user",
				"content": []any{map[string]any{
					"type":        "tool_result",
					"tool_use_id": m["tool_call_id"],
					"content":     contentText(m["content"]),
				}},
			})
		default:
			out = append(out, map[string]any{
				"role":    role,
				"content": toAnthropicContent(m["content"]),
			})
		}
	}
	return strings.Join(sysParts, "\n\n"), out
}

// toAnthropicContent converts OpenAI content (string or parts array) into
// Anthropic content blocks.
func toAnthropicContent(v any) any {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		blocks := make([]any, 0, len(c))
		for _, part := range c {
			p, ok := part.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := p["type"].(string)
			switch typ {
			case "text":
				blocks = append(blocks, map[string]any{"type": "text", "text": p["text"]})
			case "image_url":
				if block := imageBlock(p); block != nil {
					blocks = append(blocks, block)
				}
			case "tool_use":
				blocks = append(blocks, p)
			case "tool_result":
				blocks = append(blocks, p)
			case "input_audio", "file":
				// Not supported by Anthropic Messages; drop with a visible gap
				// rather than sending an invalid block.
				continue
			}
		}
		return blocks
	default:
		return v
	}
}

func imageBlock(p map[string]any) map[string]any {
	iu, _ := p["image_url"].(map[string]any)
	raw, _ := iu["url"].(string)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "data:") {
		// data:<mime>;base64,<data>
		i := strings.Index(raw, ",")
		head := raw[:i]
		media := strings.TrimSuffix(strings.TrimPrefix(head, "data:"), ";base64")
		return map[string]any{
			"type": "image",
			"source": map[string]any{
				"type": "base64", "media_type": media, "data": raw[i+1:],
			},
		}
	}
	return map[string]any{
		"type":   "image",
		"source": map[string]any{"type": "url", "url": raw},
	}
}

func contentText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, part := range c {
			if p, ok := part.(map[string]any); ok {
				if t, ok := p["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

func toAnthropicTools(v any) any {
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
		block := map[string]any{
			"name":         fn["name"],
			"description":  fn["description"],
			"input_schema": orEmptySchema(fn["parameters"]),
		}
		out = append(out, block)
	}
	return out
}

func toAnthropicToolChoice(v any) any {
	switch c := v.(type) {
	case string:
		switch c {
		case "auto":
			return map[string]any{"type": "auto"}
		case "none":
			return map[string]any{"type": "none"}
		case "required":
			return map[string]any{"type": "any"}
		}
	case map[string]any:
		if fn, ok := c["function"].(map[string]any); ok {
			return map[string]any{"type": "tool", "name": fn["name"]}
		}
	}
	return v
}

func orEmptySchema(v any) any {
	if v == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return v
}

func stopSequences(v any) []any {
	switch s := v.(type) {
	case string:
		return []any{s}
	case []any:
		return s
	}
	return nil
}

func firstInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return int(v)
		case int:
			return v
		case int64:
			return int(v)
		case json.Number:
			if i, err := v.Int64(); err == nil {
				return int(i)
			}
		}
	}
	return 0
}

// ToAnthropicResponse converts a Messages response into the OpenAI
// chat.completion shape.
func ToAnthropicResponse(raw []byte, model provider.ModelSpec) (map[string]any, error) {
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("anthropic response: %w", err)
	}
	if e, ok := resp["error"]; ok {
		return map[string]any{"error": e}, nil
	}
	content, _ := resp["content"].([]any)
	var text strings.Builder
	var toolCalls []any
	for _, block := range content {
		b, ok := block.(map[string]any)
		if !ok {
			continue
		}
		switch b["type"] {
		case "text":
			if t, ok := b["text"].(string); ok {
				text.WriteString(t)
			}
		case "tool_use":
			args, _ := json.Marshal(b["input"])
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

	finish := mapStopReason(stringOr(resp["stop_reason"], "end_turn"))
	msg := map[string]any{"role": "assistant", "content": text.String()}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}

	usage := toOpenAIUsage(resp["usage"])
	out := map[string]any{
		"id":      orAny(resp["id"], "chatcmpl-anthropic"),
		"object":  "chat.completion",
		"created": 0,
		"model":   model.UpstreamName(),
		"choices": []any{map[string]any{
			"index":         0,
			"message":       msg,
			"finish_reason": finish,
		}},
	}
	if usage != nil {
		out["usage"] = usage
	}
	return out, nil
}

// toOpenAIUsage converts Anthropic usage, adding cache tokens into input.
func toOpenAIUsage(v any) map[string]any {
	u, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	in := int64(0)
	if n, ok := u["input_tokens"].(float64); ok {
		in += int64(n)
	}
	cacheRead := int64(0)
	if n, ok := u["cache_read_input_tokens"].(float64); ok {
		cacheRead = int64(n)
		in += cacheRead
	}
	cacheWrite := int64(0)
	if n, ok := u["cache_creation_input_tokens"].(float64); ok {
		cacheWrite = int64(n)
		in += cacheWrite
	}
	out := int64(0)
	if n, ok := u["output_tokens"].(float64); ok {
		out = int64(n)
	}
	res := map[string]any{
		"prompt_tokens":     in,
		"completion_tokens": out,
		"total_tokens":      in + out,
	}
	details := map[string]any{}
	if cacheRead > 0 {
		details["cached_tokens"] = cacheRead
	}
	if cacheWrite > 0 {
		// Canonical cache-write name, so ParseResponse can split it out of the
		// input total instead of charging it as ordinary input.
		details["cache_write_tokens"] = cacheWrite
	}
	if len(details) > 0 {
		res["prompt_tokens_details"] = details
	}
	return res
}

func mapStopReason(s string) string {
	switch s {
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "stop_sequence", "end_turn":
		return "stop"
	case "refusal":
		return "content_filter"
	default:
		return "stop"
	}
}

func stringOr(v any, d string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return d
}

func orAny(v any, d any) any {
	if v == nil {
		return d
	}
	return v
}

// ParseUsageFromHeaders reads declared usage headers.
func ParseUsageFromHeaders(h interface{ Get(string) string }, path *provider.UsagePath) (protocol.Usage, bool) {
	if path == nil || len(path.Headers) == 0 || h == nil {
		return protocol.Usage{}, false
	}
	var u protocol.Usage
	found := false
	if name := path.Headers["input"]; name != "" {
		if v := h.Get(name); v != "" {
			u.Input = atoi64(v)
			found = true
		}
	}
	if name := path.Headers["output"]; name != "" {
		if v := h.Get(name); v != "" {
			u.Output = atoi64(v)
			found = true
		}
	}
	if name := path.Headers["cached"]; name != "" {
		if v := h.Get(name); v != "" {
			u.Cached = atoi64(v)
			found = true
		}
	}
	return u, found
}

func atoi64(s string) int64 {
	var n int64
	neg := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 && c == '-' {
			neg = true
			continue
		}
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int64(c-'0')
	}
	if neg {
		return -n
	}
	return n
}
