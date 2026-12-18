package endpoint

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

// This file owns the "gemini" upstream format: Google's generateContent API as
// a wire the gateway sends to. It is the mirror image of internal/inbound's
// Gemini handling — that one adapts a Gemini *client*, this one adapts a
// Gemini *upstream*. Chat completions is canonical on both sides.
//
// Gemini differs structurally from chat:
//   - the conversation is `contents`, each with role "user"/"model" and parts;
//   - the system prompt is `systemInstruction`;
//   - sampling knobs live under `generationConfig`;
//   - the model is part of the URL, so it is not in the body.
//
// Fields with no Gemini counterpart (logit_bias, user, seedless repetition
// controls, chat-only reasoning objects) are dropped rather than forwarded.

// ToGeminiRequest converts a canonical chat request into a generateContent
// request. The model is not written into the body: the endpoint path carries
// it ({model} placeholder, see ApplyModelPath).
func ToGeminiRequest(body map[string]any, model provider.ModelSpec, rules provider.RequestRules) (map[string]any, error) {
	out := map[string]any{}
	gc := map[string]any{}

	var sysParts []any
	contents := make([]any, 0, 8)

	list, _ := body["messages"].([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		switch role {
		case "system", "developer":
			if s := contentText(m["content"]); s != "" {
				sysParts = append(sysParts, map[string]any{"text": s})
			}
		case "assistant":
			parts := chatAssistantParts(m)
			if len(parts) == 0 {
				continue
			}
			contents = append(contents, map[string]any{"role": "model", "parts": parts})
		case "tool":
			part := map[string]any{
				"functionResponse": map[string]any{
					"name":     m["name"],
					"response": geminiToolResponsePayload(m["content"]),
				},
			}
			if id, ok := m["tool_call_id"].(string); ok && id != "" {
				part["functionResponse"].(map[string]any)["id"] = id
			}
			// Gemini wants function responses in a user turn. Coalesce into the
			// previous user turn when there is one, as consecutive results arrive.
			if n := len(contents); n > 0 && contents[n-1].(map[string]any)["role"] == "user" {
				prev := contents[n-1].(map[string]any)
				prev["parts"] = append(prev["parts"].([]any), part)
			} else {
				contents = append(contents, map[string]any{"role": "user", "parts": []any{part}})
			}
		default:
			parts := chatUserParts(m["content"])
			if len(parts) == 0 {
				continue
			}
			contents = append(contents, map[string]any{"role": "user", "parts": parts})
		}
	}

	if len(contents) > 0 {
		out["contents"] = contents
	}
	if len(sysParts) > 0 {
		out["systemInstruction"] = map[string]any{"parts": sysParts}
	}

	// generationConfig: only keys the client actually set.
	setGC := func(src, dst string) {
		if v, ok := body[src]; ok && v != nil {
			gc[dst] = v
		}
	}
	setGC("temperature", "temperature")
	setGC("top_p", "topP")
	setGC("top_k", "topK")
	setGC("n", "candidateCount")
	if v, ok := body["max_tokens"]; ok && v != nil {
		gc["maxOutputTokens"] = v
	} else if v, ok := body["max_completion_tokens"]; ok && v != nil {
		gc["maxOutputTokens"] = v
	}
	if v, ok := body["stop"]; ok && v != nil {
		if seqs := stopSequences(v); len(seqs) > 0 {
			gc["stopSequences"] = seqs
		}
	}
	if rf, ok := body["response_format"].(map[string]any); ok {
		switch rf["type"] {
		case "json_object":
			gc["responseMimeType"] = "application/json"
		case "json_schema":
			gc["responseMimeType"] = "application/json"
			if js, ok := rf["json_schema"].(map[string]any); ok {
				if schema, ok := js["schema"]; ok {
					gc["responseSchema"] = schema
				}
			}
		}
	}
	if tc := thinkingConfigFromEffort(body["reasoning_effort"], body["thinking"]); tc != nil {
		gc["thinkingConfig"] = tc
	}
	if len(gc) > 0 {
		out["generationConfig"] = gc
	}

	if tools, ok := body["tools"]; ok {
		if gtools := chatToolsToGemini(tools); len(gtools) > 0 {
			out["tools"] = gtools
			if tcfg := chatToolChoiceToGemini(body["tool_choice"]); tcfg != nil {
				out["toolConfig"] = tcfg
			}
		}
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

// chatAssistantParts turns an assistant message into Gemini parts: text, then
// one functionCall part per tool call.
func chatAssistantParts(m map[string]any) []any {
	parts := make([]any, 0, 4)
	if text := contentText(m["content"]); text != "" {
		parts = append(parts, map[string]any{"text": text})
	}
	if tcs, ok := m["tool_calls"].([]any); ok {
		for _, tc := range tcs {
			t, _ := tc.(map[string]any)
			fn, _ := t["function"].(map[string]any)
			if fn == nil {
				continue
			}
			args := map[string]any{}
			if s, ok := fn["arguments"].(string); ok && s != "" {
				if err := json.Unmarshal([]byte(s), &args); err != nil {
					args = map[string]any{"content": s}
				}
			}
			call := map[string]any{"name": fn["name"], "args": args}
			if id, ok := t["id"].(string); ok && id != "" {
				call["id"] = id
			}
			parts = append(parts, map[string]any{"functionCall": call})
		}
	}
	return parts
}

// chatUserParts turns user content (a string or chat parts) into Gemini parts.
func chatUserParts(v any) []any {
	switch c := v.(type) {
	case string:
		if c == "" {
			return nil
		}
		return []any{map[string]any{"text": c}}
	case []any:
		parts := make([]any, 0, len(c))
		for _, item := range c {
			p, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch p["type"] {
			case "text":
				if t, ok := p["text"].(string); ok && t != "" {
					parts = append(parts, map[string]any{"text": t})
				}
			case "image_url":
				if part := chatImageToGeminiPart(p); part != nil {
					parts = append(parts, part)
				}
			case "input_audio":
				if part := chatAudioToGeminiPart(p); part != nil {
					parts = append(parts, part)
				}
			}
		}
		return parts
	}
	return nil
}

// chatImageToGeminiPart converts an image_url part (data: or http) into an
// inlineData part. Gemini is charitably reachable by URL through fileData, but
// an http image must be fetched first; inline base64 is the always-supported
// path, and a remote URL is passed as fileUri, which Gemini accepts for GCS and
// signed URLs the upstream recognises.
func chatImageToGeminiPart(p map[string]any) map[string]any {
	iu, _ := p["image_url"].(map[string]any)
	url, _ := iu["url"].(string)
	if url == "" {
		return nil
	}
	if strings.HasPrefix(url, "data:") {
		i := strings.Index(url, ",")
		if i < 0 {
			return nil
		}
		head := url[:i]
		media := strings.TrimSuffix(strings.TrimPrefix(head, "data:"), ";base64")
		if media == "" {
			media = "image/png"
		}
		return map[string]any{"inlineData": map[string]any{"mimeType": media, "data": url[i+1:]}}
	}
	return map[string]any{"fileData": map[string]any{"fileUri": url, "mimeType": "image/jpeg"}}
}

func chatAudioToGeminiPart(p map[string]any) map[string]any {
	ia, _ := p["input_audio"].(map[string]any)
	data, _ := ia["data"].(string)
	if data == "" {
		return nil
	}
	format, _ := ia["format"].(string)
	mime := "audio/wav"
	if format == "mp3" {
		mime = "audio/mpeg"
	}
	return map[string]any{"inlineData": map[string]any{"mimeType": mime, "data": data}}
}

// geminiToolResponsePayload normalises a tool result into the JSON object
// Gemini expects under functionResponse.response.
func geminiToolResponsePayload(v any) any {
	switch c := v.(type) {
	case string:
		if c == "" {
			return map[string]any{}
		}
		var obj map[string]any
		if json.Unmarshal([]byte(c), &obj) == nil {
			return obj
		}
		var arr []any
		if json.Unmarshal([]byte(c), &arr) == nil {
			return map[string]any{"result": arr}
		}
		return map[string]any{"content": c}
	default:
		if c == nil {
			return map[string]any{}
		}
		return c
	}
}

// chatToolsToGemini converts chat tools into one functionDeclarations tool.
func chatToolsToGemini(v any) []any {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	decls := make([]any, 0, len(list))
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, _ := t["function"].(map[string]any)
		if fn == nil {
			continue
		}
		decl := map[string]any{
			"name":       fn["name"],
			"parameters": cleanGeminiSchema(fn["parameters"]),
		}
		if d, ok := fn["description"]; ok {
			decl["description"] = d
		}
		decls = append(decls, decl)
	}
	if len(decls) == 0 {
		return nil
	}
	return []any{map[string]any{"functionDeclarations": decls}}
}

// cleanGeminiSchema strips JSON-Schema keywords Gemini's subset rejects
// (additionalProperties, $schema, default). An unknown keyword makes the whole
// declaration invalid upstream, so the schema is sanitised on the way out.
func cleanGeminiSchema(v any) any {
	schema, ok := v.(map[string]any)
	if !ok {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return cleanSchemaNode(schema)
}

func cleanSchemaNode(v any) any {
	switch node := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(node))
		for k, val := range node {
			switch k {
			case "additionalProperties", "$schema", "default", "examples", "$id", "$ref":
				continue
			}
			out[k] = cleanSchemaNode(val)
		}
		if _, hasType := out["type"]; !hasType {
			if _, hasProps := out["properties"]; hasProps {
				out["type"] = "object"
			}
		}
		return out
	case []any:
		out := make([]any, 0, len(node))
		for _, item := range node {
			out = append(out, cleanSchemaNode(item))
		}
		return out
	default:
		return v
	}
}

func chatToolChoiceToGemini(v any) map[string]any {
	if v == nil {
		return nil
	}
	switch c := v.(type) {
	case string:
		switch c {
		case "auto":
			return map[string]any{"functionCallingConfig": map[string]any{"mode": "AUTO"}}
		case "required":
			return map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY"}}
		case "none":
			return map[string]any{"functionCallingConfig": map[string]any{"mode": "NONE"}}
		}
	case map[string]any:
		if fn, ok := c["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok && name != "" {
				return map[string]any{"functionCallingConfig": map[string]any{
					"mode": "ANY", "allowedFunctionNames": []any{name},
				}}
			}
		}
	}
	return nil
}

// thinkingConfigFromEffort maps a reasoning effort tier (or an Anthropic-style
// thinking block, when it survived the canonical form) onto Gemini's
// thinkingConfig.
func thinkingConfigFromEffort(effort any, thinking any) map[string]any {
	var budget int
	switch e, _ := effort.(string); e {
	case "minimal", "low":
		budget = 1024
	case "medium":
		budget = 8192
	case "high":
		budget = 24576
	}
	if budget == 0 {
		if m, ok := thinking.(map[string]any); ok {
			switch n := m["budget_tokens"].(type) {
			case float64:
				budget = int(n)
			case json.Number:
				if i, err := n.Int64(); err == nil {
					budget = int(i)
				}
			}
		}
	}
	if budget <= 0 {
		return nil
	}
	return map[string]any{"thinkingBudget": budget, "includeThoughts": true}
}

// ---- response side -------------------------------------------------------

// ParseGeminiResponse converts a GenerateContentResponse into a canonical chat
// completion plus usage. Usage counters use Gemini's names
// (promptTokenCount / candidatesTokenCount), which is why the shared openai
// parser cannot read them.
func ParseGeminiResponse(body []byte, model provider.ModelSpec) (any, protocol.Usage, error) {
	var resp map[string]any
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, protocol.Usage{}, nil
	}
	if e, ok := resp["error"]; ok {
		if m, ok := e.(map[string]any); ok {
			return map[string]any{"error": map[string]any{
				"message": m["message"], "type": "api_error", "code": m["status"],
			}}, usageFromGeminiMetadata(resp["usageMetadata"]), nil
		}
		return map[string]any{"error": e}, protocol.Usage{}, nil
	}

	var text strings.Builder
	var toolCalls []any
	candidates, _ := resp["candidates"].([]any)
	var finish string
	for _, c := range candidates {
		cand, _ := c.(map[string]any)
		if cand == nil {
			continue
		}
		content, _ := cand["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, p := range parts {
			part, _ := p.(map[string]any)
			if part == nil {
				continue
			}
			if thought, _ := part["thought"].(bool); thought {
				continue
			}
			if t, ok := part["text"].(string); ok && t != "" {
				text.WriteString(t)
				continue
			}
			if call, ok := part["functionCall"].(map[string]any); ok {
				args, _ := json.Marshal(call["args"])
				id, _ := call["id"].(string)
				if id == "" {
					id = fmt.Sprintf("call_%d", len(toolCalls))
				}
				toolCalls = append(toolCalls, map[string]any{
					"id": id, "type": "function",
					"function": map[string]any{"name": call["name"], "arguments": string(args)},
				})
			}
		}
		if fr, ok := cand["finishReason"].(string); ok && fr != "" {
			finish = geminiToChatFinishReason(fr)
		}
		if len(toolCalls) > 0 {
			finish = "tool_calls"
		}
	}

	msg := map[string]any{"role": "assistant", "content": text.String()}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	out := map[string]any{
		"id":      orAny(resp["responseId"], "chatcmpl-gemini"),
		"object":  "chat.completion",
		"created": 0,
		"model":   model.UpstreamName(),
		"choices": []any{map[string]any{
			"index": 0, "message": msg, "finish_reason": orDefault(finish, "stop"),
		}},
	}
	usage := usageFromGeminiMetadata(resp["usageMetadata"])
	if um := geminiUsageToChat(resp["usageMetadata"]); um != nil {
		out["usage"] = um
	}
	return out, usage, nil
}

// usageFromGeminiMetadata reads Gemini's usage counters into canonical usage.
// Cached content and thoughts are reported as subsets, matching the canonical
// contract (Cached is part of Input, Reasoning part of Output).
func usageFromGeminiMetadata(v any) protocol.Usage {
	u, ok := v.(map[string]any)
	if !ok {
		return protocol.Usage{}
	}
	var out protocol.Usage
	out.RawUsage = copyMap(u)
	out.Input = usageInt(u, "promptTokenCount")
	out.Output = usageInt(u, "candidatesTokenCount") + usageInt(u, "thoughtsTokenCount")
	out.Cached = usageInt(u, "cachedContentTokenCount")
	out.Reasoning = usageInt(u, "thoughtsTokenCount")
	return out
}

// geminiUsageToChat renders Gemini usage in the canonical chat shape.
func geminiUsageToChat(v any) map[string]any {
	u, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	in := usageInt(u, "promptTokenCount")
	out := usageInt(u, "candidatesTokenCount")
	cached := usageInt(u, "cachedContentTokenCount")
	reasoning := usageInt(u, "thoughtsTokenCount")
	res := map[string]any{
		"prompt_tokens": in, "completion_tokens": out + reasoning, "total_tokens": in + out + reasoning,
	}
	if cached > 0 {
		res["prompt_tokens_details"] = map[string]any{"cached_tokens": cached}
	}
	if reasoning > 0 {
		res["completion_tokens_details"] = map[string]any{"reasoning_tokens": reasoning}
	}
	return res
}

func geminiToChatFinishReason(g string) string {
	switch g {
	case "MAX_TOKENS", "CONTINUATION":
		return "length"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "OTHER":
		return "content_filter"
	case "STOP":
		return "stop"
	}
	return "stop"
}

// GeminiSSE converts a generateContent SSE stream into canonical chat chunks.
// Gemini streams the same GenerateContentResponse object repeatedly, each with
// an incremental part, so the converter forwards text deltas and merges
// function calls.
type GeminiSSE struct {
	model    string
	usage    protocol.Usage
	reason   string
	finished bool
	sawTool  bool
	tools    map[int]int // gemini occurrence index -> chat tool index
	nextTool int
}

// NewGeminiSSE creates a Gemini stream converter.
func NewGeminiSSE(model string) *GeminiSSE {
	return &GeminiSSE{model: model, tools: map[int]int{}}
}

// Handle processes one Gemini SSE event.
func (s *GeminiSSE) Handle(event string, data []byte) (out [][]byte, done bool, err error) {
	var ev map[string]any
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, false, fmt.Errorf("gemini sse: %w", err)
	}
	if e, ok := ev["error"]; ok {
		s.finished = true
		payload, _ := json.Marshal(map[string]any{"error": e})
		return [][]byte{payload}, true, nil
	}
	if u := usageFromGeminiMetadata(ev["usageMetadata"]); !u.IsZero() {
		s.usage = u
	}
	var outs [][]byte
	candidates, _ := ev["candidates"].([]any)
	for _, c := range candidates {
		cand, _ := c.(map[string]any)
		if cand == nil {
			continue
		}
		if content, ok := cand["content"].(map[string]any); ok {
			parts, _ := content["parts"].([]any)
			for _, p := range parts {
				part, _ := p.(map[string]any)
				if part == nil {
					continue
				}
				if thought, _ := part["thought"].(bool); thought {
					continue
				}
				if t, ok := part["text"].(string); ok && t != "" {
					outs = append(outs, mustJSON(s.chunk(map[string]any{"content": t}, nil)))
				}
				if call, ok := part["functionCall"].(map[string]any); ok {
					outs = append(outs, mustJSON(s.toolChunk(call)))
				}
			}
		}
		if fr, ok := cand["finishReason"].(string); ok && fr != "" {
			s.reason = geminiToChatFinishReason(fr)
		}
	}
	return outs, false, nil
}

// toolChunk renders one functionCall as a complete chat tool-call delta.
func (s *GeminiSSE) toolChunk(call map[string]any) map[string]any {
	s.sawTool = true
	idx := s.nextTool
	s.nextTool++
	args, _ := json.Marshal(call["args"])
	id, _ := call["id"].(string)
	if id == "" {
		id = fmt.Sprintf("call_%d", idx)
	}
	return s.chunk(map[string]any{
		"tool_calls": []any{map[string]any{
			"index": idx, "id": id, "type": "function",
			"function": map[string]any{"name": call["name"], "arguments": string(args)},
		}},
	}, nil)
}

// Finalize completes a stream whose upstream ended without a terminal chunk:
// it emits the finish reason (tool_calls when a call was seen) and [DONE].
func (s *GeminiSSE) Finalize() [][]byte {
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
	if !s.usage.IsZero() {
		chunk["usage"] = map[string]any{
			"prompt_tokens":     s.usage.Input,
			"completion_tokens": s.usage.Output,
			"total_tokens":      s.usage.Input + s.usage.Output,
		}
	}
	return [][]byte{mustJSON(chunk), []byte("[DONE]")}
}

// Usage returns the accumulated usage.
func (s *GeminiSSE) Usage() protocol.Usage { return s.usage }

func (s *GeminiSSE) chunk(delta map[string]any, finish *string) map[string]any {
	c := map[string]any{
		"id": "chatcmpl-gemini", "object": "chat.completion.chunk",
		"created": nowUnix(), "model": s.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta}},
	}
	if finish != nil {
		c["choices"].([]any)[0].(map[string]any)["finish_reason"] = *finish
	}
	return c
}
