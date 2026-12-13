package ingress

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/FishNoNoNo/Easy-Gateway/internal/engine"
	"github.com/FishNoNoNo/Easy-Gateway/internal/inbound"
	"github.com/FishNoNoNo/Easy-Gateway/internal/logx"
	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

// This file owns the two routes that do not follow the canonical decode: the
// raw escape hatch and the model catalogue helpers they need. All other
// endpoints live in single.go (request/response) and tasks.go (image/video).

// handleRaw is POST /v1/raw/{provider}/{rest}: an escape hatch for endpoints the
// gateway does not abstract.
func (s *Server) handleRaw(c *gin.Context) {
	auth, ge := s.authenticate(c)
	if ge != nil {
		writeError(c, ge)
		return
	}
	providerID := c.Param("provider")
	rest := c.Param("rest")
	lp, ok := s.Registry.Get(providerID)
	if !ok {
		writeError(c, protocol.NewError(protocol.ClassModelNotFound, "provider_not_found", providerID))
		return
	}
	// Only raw models are reachable through this route.
	allowed := false
	for _, m := range lp.Spec.Models {
		if m.Kind == protocol.KindRaw {
			allowed = true
			break
		}
	}
	if !allowed {
		writeError(c, protocol.NewError(protocol.ClassCapability, "raw_not_allowed",
			"provider declares no raw model"))
		return
	}
	body, _ := io.ReadAll(io.LimitReader(c.Request.Body, s.Limits.JSON))
	req := &protocol.CanonicalRequest{
		Model: providerID + "/" + rest, Kind: protocol.KindRaw,
		Method: c.Request.Method, Path: c.Request.URL.Path,
		Headers: c.Request.Header.Clone(), Query: c.Request.URL.Query(),
	}
	req.SetRawBody(body)
	traceID := newTraceID()
	res, err := s.Engine.Do(logx.WithTraceID(c.Request.Context(), traceID), engine.Request{
		TraceID: traceID, UserID: auth.UserID, GatewayKeyID: auth.KeyID, Req: req,
	})
	if err != nil {
		writeError(c, protocol.AsGateway(err, "raw_failed"))
		return
	}
	c.Status(res.Status)
	_, _ = c.Writer.Write(res.Body)
}

// writeStream flushes SSE frames as they arrive. A comment frame is written as
// an SSE comment so keep-alives stay out of the client's data path.
//
// Multi-line data must be re-split into one "data:" line per line: a bare
// newline inside a frame would end the field, and the client would receive a
// truncated payload (an unterminated JSON object). The split runs on the byte
// slice, so the frame is not copied into a string first.
func writeStream(c *gin.Context, res engine.Result) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(res.Status)
	c.Writer.Flush()
	w := c.Writer
	buf := make([]byte, 0, 256)
	for ev := range res.Stream {
		buf = buf[:0]
		if ev.Comment != "" {
			buf = append(buf, ": "...)
			buf = append(buf, ev.Comment...)
			buf = append(buf, '\n', '\n')
			_, _ = w.Write(buf)
			w.Flush()
			continue
		}
		if ev.Event != "" {
			buf = append(buf, "event: "...)
			buf = append(buf, ev.Event...)
			buf = append(buf, '\n')
		}
		if len(ev.Data) > 0 {
			rest := ev.Data
			for {
				i := bytes.IndexByte(rest, '\n')
				if i < 0 {
					buf = append(buf, "data: "...)
					buf = append(buf, rest...)
					buf = append(buf, '\n')
					break
				}
				buf = append(buf, "data: "...)
				buf = append(buf, rest[:i]...)
				buf = append(buf, '\n')
				rest = rest[i+1:]
			}
		}
		buf = append(buf, '\n')
		_, _ = w.Write(buf)
		w.Flush()
	}
}

func writeJSON(c *gin.Context, status int, v any) {
	c.Header("Content-Type", "application/json")
	c.Status(status)
	_ = json.NewEncoder(c.Writer).Encode(v)
}

func writeError(c *gin.Context, ge *protocol.GatewayError) {
	writeErrorFor(c, ge, inbound.OpenAI)
}

// writeErrorFor renders an error in the client's wire format. The status is
// unchanged; only the envelope differs, because an Anthropic or Responses client
// decodes a different error shape and would treat an OpenAI envelope as a
// malformed answer rather than an error.
func writeErrorFor(c *gin.Context, ge *protocol.GatewayError, f inbound.Format) {
	if ge == nil {
		ge = protocol.NewError(protocol.ClassGateway, "internal", "internal error")
	}
	status := ge.HTTPStatus
	if status == 0 {
		status = protocol.DefaultHTTPStatus(ge.Class)
	}
	if status == 429 || ge.Class == protocol.ClassRate {
		c.Header("Retry-After", "1")
	}
	switch f {
	case inbound.Anthropic:
		writeJSON(c, status, map[string]any{
			"type": "error",
			"error": map[string]any{
				"type": inbound.AnthropicErrorType(ge.Class), "message": ge.Message,
			},
		})
	case inbound.Responses:
		writeJSON(c, status, map[string]any{
			"error": map[string]any{
				"type": protocol.ErrorTypeFor(ge.Class), "code": ge.Code,
				"message": ge.Message, "param": nil,
			},
		})
	case inbound.Gemini:
		// Gemini SDKs decode {"error":{code,message,status}} and key off the
		// canonical Google RPC status, not the HTTP status text.
		writeJSON(c, status, map[string]any{
			"error": map[string]any{
				"code": status, "message": ge.Message,
				"status": inbound.GeminiStatus(ge.Class),
			},
		})
	default:
		writeJSON(c, status, protocol.ErrorBody{Error: protocol.ErrorDetail{
			Message: ge.Message, Type: protocol.ErrorTypeFor(ge.Class), Code: ge.Code,
		}})
	}
}

func capsMap(c *provider.Caps) map[string]bool {
	m := map[string]bool{}
	if c.Stream {
		m["stream"] = true
	}
	if c.Tools {
		m["tools"] = true
	}
	if c.Vision {
		m["vision"] = true
	}
	if c.AudioIn {
		m["audioIn"] = true
	}
	if c.AudioOut {
		m["audioOut"] = true
	}
	if c.JSON {
		m["json"] = true
	}
	if c.Reasoning {
		m["reasoning"] = true
	}
	return m
}

func trimSlash(s string) string { return strings.TrimPrefix(s, "/") }
