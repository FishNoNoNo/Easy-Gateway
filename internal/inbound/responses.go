package inbound

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
)

// responsesRequest converts an OpenAI Responses request into a canonical
// chat-completions body. This is what Codex and the newer SDKs send; an
// upstream that only speaks chat (the common case) rejects the raw shape with
// "missing field messages", so the conversion is not optional.
//
// The Responses shape differs in three structural ways:
//   - conversation lives in `input` (a string or a list of items), not
//     `messages`;
//   - system text lives in `instructions`, not a system message;
//   - tool calls and tool results are flat `function_call` /
//     `function_call_output` items rather than an assistant.tool_calls paired
//     with a role:"tool" message.
func responsesRequest(in map[string]any) (map[string]any, error) {
	model, _ := in["model"].(string)
	if model == "" {
		return nil, fmt.Errorf("model is required")
	}
	out := map[string]any{"model": model}

	msgs := make([]any, 0, 8)
	if s, _ := in["instructions"].(string); s != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": s})
	}

	switch input := in["input"].(type) {
	case string:
		msgs = append(msgs, map[string]any{"role": "user", "content": input})
	case []any:
		var pendingCalls []any
		for _, item := range input {
			m, ok := item.(map[string]any)
			if !ok {
				if s, ok := item.(string); ok {
					msgs = append(msgs, map[string]any{"role": "user", "content": s})
				}
				continue
			}
			switch typ, _ := m["type"].(string); typ {
			case "function_call":
				args, _ := m["arguments"].(string)
				if args == "" {
					args = "{}"
				}
				pendingCalls = append(pendingCalls, map[string]any{
					"id":   m["call_id"],
					"type": "function",
					"function": map[string]any{
						"name":      m["name"],
						"arguments": args,
					},
				})
			case "function_call_output":
				// Flush the assistant turn that issued the call before adding
				// its result, so the pair stays adjacent as chat requires.
				msgs = flushCalls(msgs, &pendingCalls)
				msgs = append(msgs, map[string]any{
					"role":         "tool",
					"tool_call_id": m["call_id"],
					"content":      responsesOutputText(m["output"]),
				})
			default:
				msgs = flushCalls(msgs, &pendingCalls)
				role, _ := m["role"].(string)
				if role == "" {
					role = "user"
				}
				msgs = append(msgs, map[string]any{"role": role, "content": responsesContent(m["content"])})
			}
		}
		msgs = flushCalls(msgs, &pendingCalls)
	}

	if len(msgs) == 0 {
		return nil, fmt.Errorf("input is required")
	}
	out["messages"] = msgs

	for _, k := range []string{"temperature", "top_p", "stream"} {
		if v, ok := in[k]; ok {
			out[k] = v
		}
	}
	if v, ok := in["max_output_tokens"]; ok {
		out["max_tokens"] = v
	}
	if v, ok := in["tools"]; ok {
		out["tools"] = responsesTools(v)
	}
	if v, ok := in["tool_choice"]; ok {
		out["tool_choice"] = responsesToolChoice(v)
	}
	return out, nil
}

// flushCalls appends the pending assistant tool-call turn, if any.
func flushCalls(msgs []any, pending *[]any) []any {
	if len(*pending) == 0 {
		return msgs
	}
	msgs = append(msgs, map[string]any{
		"role": "assistant", "content": "", "tool_calls": *pending,
	})
	*pending = nil
	return msgs
}

// responsesContent converts Responses content (string or part list) to chat
// content parts.
func responsesContent(v any) any {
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
			case "input_text", "output_text", "text":
				parts = append(parts, map[string]any{"type": "text", "text": m["text"]})
			case "input_image":
				url, _ := m["image_url"].(string)
				if url == "" {
					if u, ok := m["image_url"].(map[string]any); ok {
						url, _ = u["url"].(string)
					}
				}
				if url != "" {
					parts = append(parts, map[string]any{
						"type": "image_url", "image_url": map[string]any{"url": url},
					})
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

// responsesOutputText flattens a function_call_output payload.
func responsesOutputText(v any) string {
	switch o := v.(type) {
	case string:
		return o
	case []any:
		var b strings.Builder
		for _, item := range o {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	default:
		if v == nil {
			return ""
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func responsesTools(v any) any {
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
		// Responses declares tools as {type:"function", name, parameters};
		// chat wants them nested under "function".
		if typ, _ := t["type"].(string); typ != "" && typ != "function" {
			continue
		}
		if fn, ok := t["function"].(map[string]any); ok {
			out = append(out, map[string]any{"type": "function", "function": fn})
			continue
		}
		out = append(out, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        t["name"],
				"description": t["description"],
				"parameters":  orEmptySchema(t["parameters"]),
			},
		})
	}
	return out
}

func responsesToolChoice(v any) any {
	switch c := v.(type) {
	case string:
		return c
	case map[string]any:
		if c["type"] == "function" {
			return map[string]any{"type": "function", "function": map[string]any{"name": c["name"]}}
		}
	}
	return v
}

// ---- response side -------------------------------------------------------

// toResponsesResponse converts a canonical chat completion into a Responses
// object.
func toResponsesResponse(resp map[string]any, model string) ([]byte, error) {
	if e, ok := resp["error"]; ok {
		typ, msg := errMessage(e)
		return json.Marshal(map[string]any{
			"error": map[string]any{"type": typ, "code": typ, "message": msg, "param": nil},
		})
	}

	msg := firstMessage(resp)
	output := make([]any, 0, 4)
	text := messageText(msg)
	if text != "" {
		output = append(output, outputTextItem(text))
	}
	if msg != nil {
		if tcs, ok := msg["tool_calls"].([]any); ok {
			for _, tc := range tcs {
				t, _ := tc.(map[string]any)
				fn, _ := t["function"].(map[string]any)
				args, _ := fn["arguments"].(string)
				if args == "" {
					args = "{}"
				}
				output = append(output, map[string]any{
					"type": "function_call", "id": newID("fc_"),
					"call_id": t["id"], "name": fn["name"],
					"arguments": args, "status": "completed",
				})
			}
		}
	}
	if len(output) == 0 {
		output = append(output, outputTextItem(""))
	}

	u, _ := resp["usage"].(map[string]any)
	in := intOf(u["prompt_tokens"])
	outTok := intOf(u["completion_tokens"])
	out := map[string]any{
		"id":         newID("resp_"),
		"object":     "response",
		"created_at": nowUnix(),
		"model":      model,
		"status":     "completed",
		"output":     output,
		"usage": map[string]any{
			"input_tokens": in, "output_tokens": outTok, "total_tokens": in + outTok,
		},
	}
	return json.Marshal(out)
}

// outputTextItem is one assistant message item in a Responses output list.
func outputTextItem(text string) map[string]any {
	return outputTextItemWithID(newID("msg_"), text)
}

// outputTextItemWithID pins the item id so the streaming delta events and the
// item every client correlates on are the same object.
func outputTextItemWithID(id, text string) map[string]any {
	return map[string]any{
		"type": "message", "id": id, "status": "completed",
		"role": "assistant",
		"content": []any{map[string]any{
			"type": "output_text", "text": text, "annotations": []any{},
		}},
	}
}

// ---- streaming -----------------------------------------------------------

// respStream turns canonical chat chunks into Responses SSE events.
type respStream struct {
	model   string
	respID  string
	itemID  string
	seq     int
	started bool
	textBuf strings.Builder
	// items accumulates the finished output items, so response.completed
	// carries the same list a non-streaming caller would have received.
	items []any
	// tools tracks an open function_call so its streamed argument fragments
	// are merged into one completed item.
	tools  map[int]*respTool
	inTok  int64
	outTok int64
}

// respTool is one in-flight function_call.
type respTool struct {
	id     string
	callID string
	name   string
	args   strings.Builder
	index  int
}

func convertResponsesStream(in <-chan protocol.StreamEvent, model string) <-chan protocol.StreamEvent {
	out := make(chan protocol.StreamEvent, 16)
	go func() {
		defer close(out)
		s := &respStream{
			model: model, respID: newID("resp_"), itemID: newID("msg_"),
			tools: map[int]*respTool{},
		}
		s.emit(out, "response.created", map[string]any{
			"response": responseDoc(s, "in_progress"),
		})
		s.emit(out, "response.in_progress", map[string]any{
			"response": responseDoc(s, "in_progress"),
		})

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
				s.error(out, typ, msg)
				continue
			}
			if u, ok := chunk["usage"].(map[string]any); ok {
				s.inTok = intOf(u["prompt_tokens"])
				s.outTok = intOf(u["completion_tokens"])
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
		}

		s.closeText(out)
		s.closeTools(out)
		s.emit(out, "response.completed", map[string]any{"response": responseDoc(s, "completed")})
	}()
	return out
}

// responseDoc is the response object carried by lifecycle events.
func responseDoc(s *respStream, status string) map[string]any {
	// output must always be a list: a null here fails a client that decodes it
	// into a slice, and an empty stream can leave items nil.
	output := []any{}
	if status == "completed" && len(s.items) > 0 {
		output = s.items
	}
	return map[string]any{
		"id": s.respID, "object": "response", "created_at": nowUnix(),
		"model": s.model, "status": status, "output": output,
		"usage": map[string]any{
			"input_tokens": s.inTok, "output_tokens": s.outTok,
			"total_tokens": s.inTok + s.outTok,
		},
	}
}

func (s *respStream) emit(out chan<- protocol.StreamEvent, name string, extras map[string]any) {
	s.seq++
	m := map[string]any{"type": name, "sequence_number": s.seq}
	for k, v := range extras {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	out <- protocol.StreamEvent{Event: name, Data: b}
}

func (s *respStream) text(out chan<- protocol.StreamEvent, t string) {
	if !s.started {
		s.started = true
		s.emit(out, "response.output_item.added", map[string]any{
			"output_index": 0, "item": outputTextItemWithID(s.itemID, ""),
		})
		s.emit(out, "response.content_part.added", map[string]any{
			"item_id": s.itemID, "output_index": 0, "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
		})
	}
	s.textBuf.WriteString(t)
	s.emit(out, "response.output_text.delta", map[string]any{
		"item_id": s.itemID, "output_index": 0, "content_index": 0, "delta": t,
	})
}

func (s *respStream) closeText(out chan<- protocol.StreamEvent) {
	if !s.started {
		return
	}
	text := s.textBuf.String()
	s.emit(out, "response.output_text.done", map[string]any{
		"item_id": s.itemID, "output_index": 0, "content_index": 0, "text": text,
	})
	s.emit(out, "response.content_part.done", map[string]any{
		"item_id": s.itemID, "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}},
	})
	item := outputTextItemWithID(s.itemID, text)
	s.emit(out, "response.output_item.done", map[string]any{
		"output_index": 0, "item": item,
	})
	s.items = append(s.items, item)
}

func (s *respStream) toolCall(out chan<- protocol.StreamEvent, v any) {
	tc, _ := v.(map[string]any)
	if tc == nil {
		return
	}
	idx := intAt(tc, "index")
	fn, _ := tc["function"].(map[string]any)
	t, seen := s.tools[idx]
	if !seen {
		t = &respTool{
			id: newID("fc_"), callID: stringOf(tc["id"]),
			name: stringOf(fn["name"]), index: idx + 1,
		}
		s.tools[idx] = t
		s.emit(out, "response.output_item.added", map[string]any{
			"output_index": t.index,
			"item": map[string]any{
				"type": "function_call", "id": t.id,
				"call_id": t.callID, "name": t.name, "arguments": "",
				"status": "in_progress",
			},
		})
	}
	if args, ok := fn["arguments"].(string); ok && args != "" {
		t.args.WriteString(args)
		s.emit(out, "response.function_call_arguments.delta", map[string]any{
			"item_id": t.id, "output_index": t.index, "delta": args,
		})
	}
}

// closeTools emits the completed function_call items in index order.
func (s *respStream) closeTools(out chan<- protocol.StreamEvent) {
	idxs := make([]int, 0, len(s.tools))
	for i := range s.tools {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	for _, i := range idxs {
		t := s.tools[i]
		item := map[string]any{
			"type": "function_call", "id": t.id, "call_id": t.callID,
			"name": t.name, "arguments": t.args.String(), "status": "completed",
		}
		s.emit(out, "response.function_call_arguments.done", map[string]any{
			"item_id": t.id, "output_index": t.index, "arguments": t.args.String(),
		})
		s.emit(out, "response.output_item.done", map[string]any{
			"output_index": t.index, "item": item,
		})
		s.items = append(s.items, item)
	}
}

func (s *respStream) error(out chan<- protocol.StreamEvent, typ, msg string) {
	s.seq++
	payload, _ := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": typ, "code": typ, "message": msg, "param": nil},
	})
	out <- protocol.StreamEvent{Event: "error", Data: payload}
}
