package ingress

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/engine"
	"github.com/easy-gateway/easy-gateway/internal/inbound"
	"github.com/easy-gateway/easy-gateway/internal/logx"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
)

// This file owns the ordinary one-request-one-answer endpoints: chat,
// embeddings, audio (speech/transcription/translation), moderations, rerank and
// responses. They all share one path: decode the client body, convert it to the
// canonical chat shape the engine routes, hand it to the engine, convert the
// answer back to the client's wire format, write it.
//
// A client format is only a presentation layer: routing, hooks and billing all
// run on the canonical (OpenAI chat) form.

// handleSingle is the entry guard for a synchronous endpoint in the canonical
// OpenAI shape.
func (s *Server) handleSingle(kind protocol.Kind, limit int64) gin.HandlerFunc {
	return s.handleSingleAs(kind, limit, inbound.OpenAI)
}

// handleSingleAs is the entry guard for a synchronous endpoint in a specific
// client format.
func (s *Server) handleSingleAs(kind protocol.Kind, limit int64, f inbound.Format) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		if ge := s.run(c, kind, f); ge != nil {
			writeErrorFor(c, ge, f)
		}
	}
}

// handleChat is POST /v1/chat/completions.
func (s *Server) handleChat(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
	if ge := s.run(c, protocol.KindChat, inbound.OpenAI); ge != nil {
		writeError(c, ge)
	}
}

// handleResponses is POST /v1/responses: the OpenAI Responses API used by Codex.
// The request is converted to chat and the answer back to Responses.
func (s *Server) handleResponses(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
	if ge := s.run(c, protocol.KindChat, inbound.Responses); ge != nil {
		writeErrorFor(c, ge, inbound.Responses)
	}
}

// handleMessages is POST /v1/messages: the Anthropic Messages API used by the
// official Anthropic SDKs and Claude Code.
func (s *Server) handleMessages(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
	if ge := s.run(c, protocol.KindChat, inbound.Anthropic); ge != nil {
		writeErrorFor(c, ge, inbound.Anthropic)
	}
}

// handleCountTokens is POST /v1/messages/count_tokens. Tokens are estimated
// locally: the gateway has no tokenizer and does not spend an upstream call on
// a count.
func (s *Server) handleCountTokens(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
	if _, ge := s.authenticate(c); ge != nil {
		writeErrorFor(c, ge, inbound.Anthropic)
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		writeErrorFor(c, protocol.NewError(protocol.ClassInvalidRequest, "body_read", err.Error()), inbound.Anthropic)
		return
	}
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		writeErrorFor(c, protocol.NewError(protocol.ClassInvalidRequest, "invalid_json", "request body must be JSON"), inbound.Anthropic)
		return
	}
	writeJSON(c, 200, map[string]any{"input_tokens": inbound.EstimateAnthropicTokens(in)})
}

// decodeCanonical reads the client body into the canonical request. A non-openai
// format is converted first, so the engine and adapters only ever see the
// canonical chat body.
func decodeCanonical(c *gin.Context, kind protocol.Kind, f inbound.Format) (*protocol.CanonicalRequest, *protocol.GatewayError) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, protocol.NewError(protocol.ClassInvalidRequest, "body_read", err.Error())
	}
	// Keep the client's own bytes before conversion: an endpoint that speaks
	// the same protocol sends them directly, preserving fields the canonical
	// shape would drop.
	var clientBody []byte
	if f.NeedsConversion() {
		clientBody = append([]byte(nil), body...)
		converted, cerr := inbound.ConvertRequest(body, f)
		if cerr != nil {
			return nil, protocol.NewError(protocol.ClassInvalidRequest, "invalid_request", cerr.Error())
		}
		body = converted
	}
	var probe struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil, protocol.NewError(protocol.ClassInvalidRequest, "invalid_json", "request body must be JSON")
	}
	if probe.Model == "" {
		return nil, protocol.NewError(protocol.ClassInvalidRequest, "missing_model", "model is required")
	}
	req := &protocol.CanonicalRequest{
		Model: probe.Model, Kind: kind, Stream: probe.Stream,
		ClientFormat: string(f), ClientBody: clientBody,
		Method: c.Request.Method, Path: c.Request.URL.Path,
		Headers: c.Request.Header.Clone(), Query: c.Request.URL.Query(),
	}
	req.SetRawBody(body)
	return req, nil
}

// run authenticates and dispatches one synchronous request.
func (s *Server) run(c *gin.Context, kind protocol.Kind, f inbound.Format) *protocol.GatewayError {
	auth, ge := s.authenticate(c)
	if ge != nil {
		return ge
	}
	req, ge := decodeCanonical(c, kind, f)
	if ge != nil {
		return ge
	}
	traceID := c.Request.Header.Get("X-Request-Id")
	if traceID == "" {
		traceID = newTraceID()
	}
	c.Header("X-Request-Id", traceID)
	ctx := logx.WithTraceID(c.Request.Context(), traceID)

	deadline := time.Now().Add(s.Engine.ClientTimeout())
	if v := c.Request.Header.Get("X-EG-Deadline-Ms"); v != "" {
		if ms := atoi(v); ms > 0 {
			deadline = time.Now().Add(time.Duration(ms) * time.Millisecond)
		}
	}
	// Anthropic's message_start must carry input_tokens before any upstream
	// usage frame arrives; estimate from the canonical body as the hint. Only
	// the Anthropic converter reads it, so skip the work otherwise.
	var inputHint int64
	if f == inbound.Anthropic {
		inputHint = inbound.EstimateTokens(req.RawBody)
	}

	res, err := s.Engine.Do(ctx, engine.Request{
		TraceID: traceID, UserID: auth.UserID, GatewayKeyID: auth.KeyID,
		Req: req, Stream: req.Stream, Deadline: deadline,
		IdemKey:      c.Request.Header.Get("Idempotency-Key"),
		DisableRetry: c.Request.Header.Get("X-EG-Retry") == "false",
	})
	if err != nil {
		return protocol.AsGateway(err, "request_failed")
	}
	// A same-format answer is already in the client's wire format; converting it
	// again would re-render (and lose) what the upstream sent.
	convert := f.NeedsConversion() && res.NativeClientFormat == ""
	if res.Stream != nil {
		if convert {
			res.Stream = inbound.ConvertStream(res.Stream, f, req.Model, inputHint)
		}
		writeStream(c, res)
		return nil
	}
	if convert {
		if converted, cerr := inbound.ConvertResponse(res.Body, f, req.Model); cerr == nil {
			res.Body = converted
		}
	}
	for k, v := range res.Header {
		if len(v) > 0 {
			c.Header(k, v[0])
		}
	}
	if c.Writer.Header().Get("Content-Type") == "" {
		c.Header("Content-Type", "application/json")
	}
	c.Status(res.Status)
	_, _ = c.Writer.Write(res.Body)
	return nil
}

// handleModels is GET /v1/models.
func (s *Server) handleModels(c *gin.Context) {
	if _, ge := s.authenticate(c); ge != nil {
		writeError(c, ge)
		return
	}
	list := protocol.ModelList{Object: "list"}
	for _, res := range s.Router.AllResolutions() {
		entry := protocol.ModelListEntry{
			ID: res.PublicName, Object: "model", OwnedBy: "easy-gateway",
			Kind: string(res.Kind), Caps: map[string]bool{},
		}
		if len(res.Groups) > 0 && len(res.Groups[0]) > 0 {
			if cand := res.Groups[0][0]; cand.Spec != nil {
				for _, m := range cand.Spec.Models {
					if m.ID == cand.ModelID && m.Caps != nil {
						entry.Caps = capsMap(m.Caps)
					}
				}
			}
		}
		list.Data = append(list.Data, entry)
	}
	writeJSON(c, 200, list)
}

// handleModel is GET /v1/models/{model}.
func (s *Server) handleModel(c *gin.Context) {
	if _, ge := s.authenticate(c); ge != nil {
		writeError(c, ge)
		return
	}
	// The catch-all param carries its leading slash.
	name := trimSlash(c.Param("model"))
	if name == "" {
		writeError(c, protocol.NewError(protocol.ClassModelNotFound, "model_not_found", "model is required"))
		return
	}
	res, err := s.Router.Resolve(name)
	if err != nil {
		writeError(c, protocol.AsGateway(err, "model_not_found"))
		return
	}
	entry := protocol.ModelListEntry{ID: res.PublicName, Object: "model", OwnedBy: "easy-gateway", Kind: string(res.Kind)}
	writeJSON(c, 200, entry)
}
