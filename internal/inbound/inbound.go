// Package inbound converts client wire formats (Anthropic Messages, OpenAI
// Responses) into the canonical OpenAI-chat body the engine routes, and turns
// the engine's canonical answer back into the client's format. It performs no
// IO: every function here is pure.
//
// The canonical body is always OpenAI chat completions, which is also the shape
// adapters see as ctx.body. An inbound format therefore only changes what
// arrives and what leaves; routing, hooks, retries and billing all keep working
// on the canonical form.
package inbound

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

// Format is a client-facing wire format.
type Format string

const (
	// OpenAI is the canonical chat-completions shape; it needs no conversion.
	OpenAI Format = "openai"
	// Anthropic is the Messages API used by the official SDKs and Claude Code.
	Anthropic Format = "anthropic"
	// Responses is OpenAI's Responses API used by Codex and newer SDKs.
	Responses Format = "responses"
	// Gemini is Google's generateContent API. Because the model lives in the
	// request URL, not the body, it is passed into the converter separately.
	Gemini Format = "gemini"
)

// NeedsConversion reports whether f differs from the canonical shape.
func (f Format) NeedsConversion() bool { return f != "" && f != OpenAI }

// ConvertRequest turns a client body into the canonical OpenAI chat body the
// engine expects. A body that is already canonical, or an unparseable one, is
// returned unchanged so the engine's own validation reports the problem.
//
// Formats that carry the model in the URL (Gemini) need ConvertRequestModel
// instead; this form reports an error for them rather than silently inventing
// a model.
func ConvertRequest(raw []byte, f Format) ([]byte, error) {
	return ConvertRequestModel(raw, f, "")
}

// ConvertRequestModel is ConvertRequest with the model id the client addressed
// in its URL. Only Gemini uses it; every other format reads the model from the
// body and ignores the argument.
func ConvertRequestModel(raw []byte, f Format, model string) ([]byte, error) {
	if !f.NeedsConversion() {
		return raw, nil
	}
	var in map[string]any
	if err := json.Unmarshal(raw, &in); err != nil {
		return raw, nil
	}
	var out map[string]any
	var err error
	switch f {
	case Anthropic:
		out, err = anthropicRequest(in)
	case Responses:
		out, err = responsesRequest(in)
	case Gemini:
		out, err = geminiRequest(in, model)
	default:
		return raw, nil
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

// ConvertResponse rewrites an engine answer into the client's wire format.
// Non-JSON bodies (audio bytes) and answers already in the target shape are
// returned untouched.
func ConvertResponse(raw []byte, f Format, model string) ([]byte, error) {
	if !f.NeedsConversion() || len(raw) == 0 {
		return raw, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return raw, nil
	}
	switch f {
	case Anthropic:
		return toAnthropicResponse(doc, model)
	case Responses:
		return toResponsesResponse(doc, model)
	case Gemini:
		return toGeminiResponse(doc, model)
	}
	return raw, nil
}

// ConvertStream rewrites an engine stream of canonical frames (OpenAI chat
// chunks) into the client's wire format. The returned channel closes when in
// closes. inputHint is a local input-token estimate, used only until the
// upstream reports usage (Anthropic's message_start carries input_tokens).
func ConvertStream(in <-chan protocol.StreamEvent, f Format, model string, inputHint int64) <-chan protocol.StreamEvent {
	switch f {
	case Anthropic:
		return convertAnthropicStream(in, model, inputHint)
	case Responses:
		return convertResponsesStream(in, model)
	case Gemini:
		return convertGeminiStream(in, model)
	}
	return in
}

// AnthropicErrorType maps a gateway error class to the Anthropic error `type`.
func AnthropicErrorType(c protocol.ErrorClass) string {
	switch c {
	case protocol.ClassAuth:
		return "authentication_error"
	case protocol.ClassRate:
		return "rate_limit_error"
	case protocol.ClassOverload:
		return "overloaded_error"
	case protocol.ClassModelNotFound:
		return "not_found_error"
	case protocol.ClassInvalidRequest, protocol.ClassCapability, protocol.ClassContent,
		protocol.ClassClient:
		return "invalid_request_error"
	default:
		return "api_error"
	}
}

// EstimateTokens returns a rough input-token count for a canonical chat body.
// It is a local heuristic (ASCII ≈ 4 chars/token, other runes 1:1), used to
// seed Anthropic's message_start before the upstream reports real usage.
func EstimateTokens(raw []byte) int64 {
	if len(raw) == 0 {
		return 0
	}
	n := tokensForText(string(raw))
	if n < 1 {
		n = 1
	}
	return n
}

// EstimateAnthropicTokens returns a rough token count for a Messages request.
// It is a local heuristic (ASCII ≈ 4 chars/token, other runes 1:1) used for
// /v1/messages/count_tokens, not a model tokenizer.
func EstimateAnthropicTokens(in map[string]any) int64 {
	var b strings.Builder
	switch s := in["system"].(type) {
	case string:
		b.WriteString(s)
	case []any:
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
	}
	if raw, err := json.Marshal(in["messages"]); err == nil {
		b.Write(raw)
	}
	if raw, err := json.Marshal(in["tools"]); err == nil {
		b.Write(raw)
	}
	n := tokensForText(b.String())
	if n < 1 {
		n = 1
	}
	return n
}

func tokensForText(s string) int64 {
	var ascii, other int64
	for _, r := range s {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return (ascii+3)/4 + other
}

// newID mints a wire id with the given prefix (msg_, resp_, fc_).
func newID(prefix string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func nowUnix() int64 { return time.Now().Unix() }

func intOf(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int:
		return int64(n)
	case int64:
		return n
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}

func intAt(m map[string]any, key string) int { return int(intOf(m[key])) }

func nestedInt(m map[string]any, obj, key string) int64 {
	m2, ok := m[obj].(map[string]any)
	if !ok {
		return 0
	}
	return intOf(m2[key])
}

func stringOf(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case nil:
		return ""
	default:
		b, err := json.Marshal(s)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

// errMessage pulls a type and message out of an upstream error object, falling
// back to the raw value when it is not an object.
func errMessage(v any) (string, string) {
	m, ok := v.(map[string]any)
	if !ok {
		return "api_error", stringOf(v)
	}
	typ, _ := m["type"].(string)
	if typ == "" {
		typ, _ = m["code"].(string)
	}
	msg, _ := m["message"].(string)
	if msg == "" {
		msg = stringOf(v)
	}
	if typ == "" {
		typ = "api_error"
	}
	return typ, msg
}

// knownAnthropicError keeps the error `type` inside Anthropic's enum.
func knownAnthropicError(typ string) string {
	switch typ {
	case "invalid_request_error", "authentication_error", "permission_error",
		"not_found_error", "rate_limit_error", "api_error", "overloaded_error":
		return typ
	}
	switch typ {
	case "rate_limit_exceeded":
		return "rate_limit_error"
	case "insufficient_quota":
		return "permission_error"
	}
	return "api_error"
}
