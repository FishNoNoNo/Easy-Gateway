package inbound

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

// This file owns the Gemini client format: the generateContent API as spoken by
// the official Google SDKs. The canonical shape is OpenAI chat on both sides,
// as for every other client format.
//
// Gemini differs structurally from chat:
//   - the conversation is `contents`, each with a role ("user"/"model") and a
//     list of `parts` (text, inlineData, functionCall, functionResponse);
//   - the system prompt is a separate `systemInstruction`;
//   - sampling knobs live under `generationConfig`;
//   - the model is in the URL (/v1beta/models/{model}:generateContent), not in
//     the body, which is why the caller passes it in.
//
// Parts with no chat counterpart (executableCode, codeExecutionResult, thought
// signatures) are dropped, the same way inbound anthropic drops thinking
// blocks.

// geminiRequest converts a generateContent request into the canonical chat
// body. model is the id from the URL.
func geminiRequest(in map[string]any, model string) (map[string]any, error) {
	if model == "" {
		return nil, fmt.Errorf("model is required")
	}
	out := map[string]any{"model": model}
	if _, ok := in["stream"]; !ok {
		// The caller sets this from the URL action; default to a single answer.
		out["stream"] = false
	} else {
		out["stream"] = in["stream"]
	}

	msgs := make([]any, 0, 8)
	if si, ok := in["systemInstruction"].(map[string]any); ok {
		if s := geminiText(si["parts"]); s != "" {
			msgs = append(msgs, map[string]any{"role": "system", "content": s})
		}
	}

	tracker := newGeminiCallTracker()
	contents, _ := in["contents"].([]any)
	for _, item := range contents {
		c, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := c["role"].(string)
		parts, _ := c["parts"].([]any)
		if role == "model" || role == "assistant" {
			msg := geminiAssistantMessage(parts, tracker)
			if msg != nil {
				msgs = append(msgs, msg)
			}
			continue
		}
		// user, function, or anything else: tool results first (they answer the
		// model's calls), then the user-visible content.
		msgs = append(msgs, geminiUserMessages(parts, tracker)...)
	}

	if len(msgs) == 0 {
		return nil, fmt.Errorf("contents is required")
	}
	out["messages"] = msgs

	if gc, ok := in["generationConfig"].(map[string]any); ok {
		for src, dst := range map[string]string{
			"temperature": "temperature", "topP": "top_p", "topK": "top_k",
			"maxOutputTokens": "max_tokens", "candidateCount": "n",
		} {
			if v, ok := gc[src]; ok {
				out[dst] = v
			}
		}
		if v, ok := gc["stopSequences"]; ok {
			out["stop"] = v
		}
		if mime, _ := gc["responseMimeType"].(string); mime == "application/json" {
			rf := map[string]any{"type": "json_object"}
			if schema, ok := gc["responseSchema"]; ok {
				rf = map[string]any{
					"type":        "json_schema",
					"json_schema": map[string]any{"name": "response", "schema": schema},
				}
			}
			out["response_format"] = rf
		}
		if tc, ok := gc["thinkingConfig"].(map[string]any); ok {
			if e := effortFromGeminiThinking(tc); e != "" {
				out["reasoning_effort"] = e
			}
		}
	}
	if v, ok := in["tools"]; ok {
		if tools := geminiToolsToChat(v); tools != nil {
			out["tools"] = tools
		}
	}
	if tc, ok := in["toolConfig"].(map[string]any); ok {
		if choice := geminiToolChoice(tc); choice != nil {
			out["tool_choice"] = choice
		}
	}
	return out, nil
}

// geminiAssistantMessage turns a model turn into an assistant message. A turn
// with neither text nor calls is dropped: chat rejects an empty assistant turn.
func geminiAssistantMessage(parts []any, tracker *geminiCallTracker) map[string]any {
	var texts []string
	var media []any
	var toolCalls []any
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if pm == nil {
			continue
		}
		if thought, _ := pm["thought"].(bool); thought {
			continue // reasoning has no canonical chat slot
		}
		if t, ok := pm["text"].(string); ok && t != "" {
			texts = append(texts, t)
			continue
		}
		if call, ok := pm["functionCall"].(map[string]any); ok {
			name, _ := call["name"].(string)
			id, _ := call["id"].(string)
			if id == "" {
				id = tracker.nextID()
			}
			args := call["args"]
			if args == nil {
				args = map[string]any{}
			}
			raw, _ := json.Marshal(args)
			toolCalls = append(toolCalls, map[string]any{
				"id": id, "type": "function",
				"function": map[string]any{"name": name, "arguments": string(raw)},
			})
			tracker.record(name, id)
			continue
		}
		if part := geminiMediaPart(pm); part != nil {
			media = append(media, part)
		}
	}
	if len(texts) == 0 && len(media) == 0 && len(toolCalls) == 0 {
		return nil
	}
	msg := map[string]any{"role": "assistant", "content": joinChatContent(texts, media)}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	return msg
}

// geminiUserMessages splits a user turn into its tool results and its
// user-visible content.
func geminiUserMessages(parts []any, tracker *geminiCallTracker) []any {
	var texts []string
	var media []any
	var out []any
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if pm == nil {
			continue
		}
		if fr, ok := pm["functionResponse"].(map[string]any); ok {
			name, _ := fr["name"].(string)
			id, _ := fr["id"].(string)
			if id == "" {
				id = tracker.match(name)
			}
			out = append(out, map[string]any{
				"role": "tool", "tool_call_id": id,
				"content": geminiFunctionResponseText(fr["response"]),
			})
			continue
		}
		if t, ok := pm["text"].(string); ok && t != "" {
			texts = append(texts, t)
			continue
		}
		if part := geminiMediaPart(pm); part != nil {
			media = append(media, part)
		}
	}
	if len(texts) > 0 || len(media) > 0 {
		out = append(out, map[string]any{"role": "user", "content": joinChatContent(texts, media)})
	}
	return out
}

// geminiText flattens a parts list to its text.
func geminiText(v any) string {
	parts, _ := v.([]any)
	var b strings.Builder
	for _, p := range parts {
		pm, _ := p.(map[string]any)
		if pm == nil {
			continue
		}
		if t, ok := pm["text"].(string); ok {
			b.WriteString(t)
		}
	}
	return b.String()
}

// geminiMediaPart converts inlineData/fileData into a chat content part.
// Images become image_url parts; audio becomes input_audio; anything else is
// dropped, because chat has no part for it.
func geminiMediaPart(pm map[string]any) map[string]any {
	if inline, ok := pm["inlineData"].(map[string]any); ok {
		mime, _ := inline["mimeType"].(string)
		data, _ := inline["data"].(string)
		if data == "" {
			return nil
		}
		switch {
		case strings.HasPrefix(mime, "image/"):
			return map[string]any{"type": "image_url", "image_url": map[string]any{
				"url": "data:" + mime + ";base64," + data,
			}}
		case mime == "audio/wav" || mime == "audio/x-wav" || mime == "audio/wave":
			return map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": data, "format": "wav"}}
		case mime == "audio/mp3" || mime == "audio/mpeg":
			return map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": data, "format": "mp3"}}
		}
		return nil
	}
	if file, ok := pm["fileData"].(map[string]any); ok {
		uri, _ := file["fileUri"].(string)
		mime, _ := file["mimeType"].(string)
		if uri == "" {
			return nil
		}
		if strings.HasPrefix(mime, "image/") || mime == "" {
			return map[string]any{"type": "image_url", "image_url": map[string]any{"url": uri}}
		}
	}
	return nil
}

// joinChatContent collapses plain text to a string and keeps parts otherwise.
func joinChatContent(texts []string, media []any) any {
	if len(media) == 0 {
		return strings.Join(texts, "\n")
	}
	parts := make([]any, 0, len(texts)+len(media))
	for _, t := range texts {
		parts = append(parts, map[string]any{"type": "text", "text": t})
	}
	parts = append(parts, media...)
	return parts
}

// geminiFunctionResponseText renders a function response payload as the tool
// message content. A plain string is passed through; anything else is JSON.
func geminiFunctionResponseText(v any) string {
	switch r := v.(type) {
	case nil:
		return ""
	case string:
		return r
	default:
		b, err := json.Marshal(r)
		if err != nil {
			return stringOf(r)
		}
		return string(b)
	}
}

// geminiToolsToChat converts functionDeclarations into chat tools.
func geminiToolsToChat(v any) any {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		decls, _ := t["functionDeclarations"].([]any)
		for _, d := range decls {
			fn, ok := d.(map[string]any)
			if !ok {
				continue
			}
			out = append(out, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        fn["name"],
					"description": fn["description"],
					"parameters":  orEmptySchema(fn["parameters"]),
				},
			})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// geminiToolChoice maps toolConfig.functionCallingConfig onto chat tool_choice.
func geminiToolChoice(tc map[string]any) any {
	fcc, _ := tc["functionCallingConfig"].(map[string]any)
	if fcc == nil {
		return nil
	}
	mode, _ := fcc["mode"].(string)
	switch mode {
	case "NONE":
		return "none"
	case "ANY":
		if names, ok := fcc["allowedFunctionNames"].([]any); ok && len(names) == 1 {
			if n, ok := names[0].(string); ok && n != "" {
				return map[string]any{"type": "function", "function": map[string]any{"name": n}}
			}
		}
		return "required"
	case "AUTO":
		return "auto"
	}
	return nil
}

// effortFromGeminiThinking maps thinkingConfig onto a reasoning effort tier.
func effortFromGeminiThinking(tc map[string]any) string {
	if level, ok := tc["thinkingLevel"].(string); ok {
		switch strings.ToLower(level) {
		case "low":
			return "low"
		case "medium":
			return "medium"
		case "high":
			return "high"
		}
	}
	budget := intOf(tc["thinkingBudget"])
	switch {
	case budget == 0:
		return "" // 0 disables thinking
	case budget < 0:
		return "medium" // -1 is Gemini's dynamic budget
	case budget < 4096:
		return "low"
	case budget < 16384:
		return "medium"
	default:
		return "high"
	}
}

// geminiCallTracker correlates function responses to the calls that produced
// them. Newer payloads carry an id on both sides; older ones only carry a name,
// so responses are matched against the pending call with that name.
type geminiCallTracker struct {
	pending []geminiPendingCall
	next    int
}

type geminiPendingCall struct {
	id   string
	name string
}

func newGeminiCallTracker() *geminiCallTracker { return &geminiCallTracker{} }

func (t *geminiCallTracker) nextID() string {
	t.next++
	return fmt.Sprintf("call_%d", t.next)
}

func (t *geminiCallTracker) record(name, id string) {
	t.pending = append(t.pending, geminiPendingCall{id: id, name: name})
}

func (t *geminiCallTracker) match(name string) string {
	for i, call := range t.pending {
		if name != "" && call.name != name {
			continue
		}
		t.pending = append(t.pending[:i], t.pending[i+1:]...)
		return call.id
	}
	return t.nextID()
}

// ---- response side -------------------------------------------------------

// toGeminiResponse converts a canonical chat completion into a
// GenerateContentResponse. An upstream error object is reshaped into Gemini's
// error envelope.
func toGeminiResponse(resp map[string]any, model string) ([]byte, error) {
	if e, ok := resp["error"]; ok {
		return geminiErrorEnvelope(e, 500)
	}
	out := map[string]any{"modelVersion": model}
	candidates := make([]any, 0, 2)
	choices, _ := resp["choices"].([]any)
	for _, c := range choices {
		choice, _ := c.(map[string]any)
		if choice == nil {
			continue
		}
		msg, _ := choice["message"].(map[string]any)
		parts := make([]any, 0, 2)
		if text := messageText(msg); text != "" {
			parts = append(parts, map[string]any{"text": text})
		}
		toolCalls := toolCallsOf(msg)
		for _, tc := range toolCalls {
			if p := chatToolCallToGeminiPart(tc); p != nil {
				parts = append(parts, p)
			}
		}
		if len(parts) == 0 {
			parts = append(parts, map[string]any{"text": ""})
		}
		cand := map[string]any{
			"content": map[string]any{"role": "model", "parts": parts},
			"index":   intOf(choice["index"]),
		}
		if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
			cand["finishReason"] = geminiFinishReason(fr, len(toolCalls) > 0)
		}
		candidates = append(candidates, cand)
	}
	out["candidates"] = candidates
	if u := geminiUsageMetadata(resp["usage"]); u != nil {
		out["usageMetadata"] = u
	}
	return json.Marshal(out)
}

// chatToolCallToGeminiPart renders a chat tool call as a functionCall part.
func chatToolCallToGeminiPart(v any) map[string]any {
	tc, _ := v.(map[string]any)
	if tc == nil {
		return nil
	}
	fn, _ := tc["function"].(map[string]any)
	if fn == nil {
		return nil
	}
	args := map[string]any{}
	if s, ok := fn["arguments"].(string); ok && s != "" {
		if err := json.Unmarshal([]byte(s), &args); err != nil {
			args = map[string]any{"content": s}
		}
	}
	call := map[string]any{"name": fn["name"], "args": args}
	if id, ok := tc["id"].(string); ok && id != "" {
		call["id"] = id
	}
	return map[string]any{"functionCall": call}
}

// geminiUsageMetadata renders canonical usage in Gemini's field names.
func geminiUsageMetadata(v any) map[string]any {
	u, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	prompt := intOf(u["prompt_tokens"])
	completion := intOf(u["completion_tokens"])
	cached := nestedInt(u, "prompt_tokens_details", "cached_tokens")
	reasoning := nestedInt(u, "completion_tokens_details", "reasoning_tokens")
	out := map[string]any{
		"promptTokenCount":     prompt,
		"candidatesTokenCount": completion,
		"totalTokenCount":      prompt + completion,
	}
	if cached > 0 {
		out["cachedContentTokenCount"] = cached
	}
	if reasoning > 0 {
		out["thoughtsTokenCount"] = reasoning
	}
	return out
}

func geminiFinishReason(chat string, hasToolCalls bool) string {
	if hasToolCalls {
		return "STOP"
	}
	switch chat {
	case "length":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	case "stop", "tool_calls", "":
		return "STOP"
	}
	return "OTHER"
}

// geminiErrorEnvelope renders an error in Gemini's wire shape.
func geminiErrorEnvelope(e any, status int) ([]byte, error) {
	typ, msg := errMessage(e)
	return json.Marshal(map[string]any{
		"error": map[string]any{
			"code":    status,
			"message": msg,
			"status":  geminiStatusForType(typ, status),
		},
	})
}

// GeminiStatus maps a gateway error class to a canonical Google RPC status.
func GeminiStatus(c protocol.ErrorClass) string {
	switch c {
	case protocol.ClassAuth:
		return "UNAUTHENTICATED"
	case protocol.ClassRate, protocol.ClassOverload:
		return "RESOURCE_EXHAUSTED"
	case protocol.ClassInvalidRequest, protocol.ClassCapability, protocol.ClassContent, protocol.ClassClient:
		return "INVALID_ARGUMENT"
	case protocol.ClassModelNotFound:
		return "NOT_FOUND"
	case protocol.ClassTimeout:
		return "DEADLINE_EXCEEDED"
	default:
		return "INTERNAL"
	}
}

func geminiStatusForType(typ string, status int) string {
	switch typ {
	case "authentication_error":
		return "UNAUTHENTICATED"
	case "permission_error":
		return "PERMISSION_DENIED"
	case "rate_limit_error":
		return "RESOURCE_EXHAUSTED"
	case "not_found_error":
		return "NOT_FOUND"
	case "invalid_request_error":
		return "INVALID_ARGUMENT"
	case "overloaded_error":
		return "UNAVAILABLE"
	}
	switch status {
	case 400:
		return "INVALID_ARGUMENT"
	case 401:
		return "UNAUTHENTICATED"
	case 403:
		return "PERMISSION_DENIED"
	case 404:
		return "NOT_FOUND"
	case 429:
		return "RESOURCE_EXHAUSTED"
	case 504:
		return "DEADLINE_EXCEEDED"
	case 503:
		return "UNAVAILABLE"
	}
	return "INTERNAL"
}

// ---- streaming -----------------------------------------------------------

// geminiStream rewrites canonical chat chunks as GenerateContentResponse
// events. Text deltas are forwarded; a function call is buffered and emitted
// whole, because Gemini has no argument-delta concept.
type geminiStream struct {
	model    string
	input    int64
	output   int64
	reason   string
	toolBy   map[int]*geminiStreamTool
	toolSeen map[int]bool
	finished bool
	started  bool
}

type geminiStreamTool struct {
	id   string
	name string
	args strings.Builder
}

func convertGeminiStream(in <-chan protocol.StreamEvent, model string) <-chan protocol.StreamEvent {
	out := make(chan protocol.StreamEvent, 16)
	go func() {
		defer close(out)
		s := &geminiStream{model: model, toolBy: map[int]*geminiStreamTool{}, toolSeen: map[int]bool{}}
		for ev := range in {
			if ev.Comment != "" {
				out <- ev
				continue
			}
			data := strings.TrimSpace(string(ev.Data))
			if data == "" || data == "[DONE]" {
				continue
			}
			var chunk map[string]any
			if json.Unmarshal([]byte(data), &chunk) != nil {
				continue
			}
			if e, ok := chunk["error"]; ok {
				payload, _ := geminiErrorEnvelope(e, 500)
				out <- protocol.StreamEvent{Data: payload}
				return
			}
			if u, ok := chunk["usage"].(map[string]any); ok {
				s.input = intOf(u["prompt_tokens"])
				s.output = intOf(u["completion_tokens"])
			}
			choices, _ := chunk["choices"].([]any)
			if len(choices) == 0 {
				continue
			}
			choice, _ := choices[0].(map[string]any)
			if delta, ok := choice["delta"].(map[string]any); ok {
				if t, ok := delta["content"].(string); ok && t != "" {
					s.emitText(out, t)
				}
				if tcs, ok := delta["tool_calls"].([]any); ok {
					for _, tc := range tcs {
						s.collectTool(tc)
					}
				}
			}
			if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
				s.reason = fr
			}
		}
		s.emitTools(out)
		s.emitFinal(out)
	}()
	return out
}

func (s *geminiStream) emitText(out chan<- protocol.StreamEvent, text string) {
	s.started = true
	s.emit(out, map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}},
			"index":   0,
		}},
		"modelVersion": s.model,
	})
}

func (s *geminiStream) collectTool(v any) {
	tc, _ := v.(map[string]any)
	if tc == nil {
		return
	}
	idx := int(intOf(tc["index"]))
	t, ok := s.toolBy[idx]
	if !ok {
		t = &geminiStreamTool{}
		s.toolBy[idx] = t
	}
	fn, _ := tc["function"].(map[string]any)
	if fn == nil {
		return
	}
	if id, ok := tc["id"].(string); ok && id != "" {
		t.id = id
	}
	if name, ok := fn["name"].(string); ok && name != "" {
		t.name = name
	}
	if args, ok := fn["arguments"].(string); ok {
		t.args.WriteString(args)
	}
}

// emitTools flushes buffered calls as functionCall parts, in index order so the
// client can pair each with its pending call.
func (s *geminiStream) emitTools(out chan<- protocol.StreamEvent) {
	if len(s.toolBy) == 0 {
		return
	}
	parts := make([]any, 0, len(s.toolBy))
	for i := 0; i < len(s.toolBy); i++ {
		t, ok := s.toolBy[i]
		if !ok || t.name == "" {
			continue
		}
		args := map[string]any{}
		if t.args.Len() > 0 {
			if err := json.Unmarshal([]byte(t.args.String()), &args); err != nil {
				args = map[string]any{"content": t.args.String()}
			}
		}
		call := map[string]any{"name": t.name, "args": args}
		if t.id != "" {
			call["id"] = t.id
		}
		parts = append(parts, map[string]any{"functionCall": call})
	}
	if len(parts) == 0 {
		return
	}
	s.started = true
	s.emit(out, map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": parts},
			"index":   0,
		}},
		"modelVersion": s.model,
	})
}

func (s *geminiStream) emitFinal(out chan<- protocol.StreamEvent) {
	if s.finished {
		return
	}
	s.finished = true
	cand := map[string]any{
		"content":      map[string]any{"role": "model", "parts": []any{}},
		"index":        0,
		"finishReason": geminiFinishReason(s.reason, len(s.toolBy) > 0),
	}
	payload := map[string]any{
		"candidates":   []any{cand},
		"modelVersion": s.model,
	}
	if s.input > 0 || s.output > 0 {
		payload["usageMetadata"] = map[string]any{
			"promptTokenCount":     s.input,
			"candidatesTokenCount": s.output,
			"totalTokenCount":      s.input + s.output,
		}
	}
	s.emit(out, payload)
}

func (s *geminiStream) emit(out chan<- protocol.StreamEvent, payload map[string]any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	out <- protocol.StreamEvent{Data: b}
}

// EstimateGeminiTokens estimates the input size of a generateContent request
// for the countTokens endpoint. It is the same heuristic as the other local
// estimates, not a model tokenizer.
func EstimateGeminiTokens(in map[string]any) int64 {
	var b strings.Builder
	if si, ok := in["systemInstruction"].(map[string]any); ok {
		b.WriteString(geminiText(si["parts"]))
	}
	if raw, err := json.Marshal(in["contents"]); err == nil {
		b.Write(raw)
	}
	if raw, err := json.Marshal(in["tools"]); err == nil {
		b.Write(raw)
	}
	if raw, err := json.Marshal(in["generationConfig"]); err == nil {
		b.Write(raw)
	}
	n := tokensForText(b.String())
	if n < 1 {
		n = 1
	}
	return n
}
