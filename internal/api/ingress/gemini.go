package ingress

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/FishNoNoNo/Easy-Gateway/internal/engine"
	"github.com/FishNoNoNo/Easy-Gateway/internal/inbound"
	"github.com/FishNoNoNo/Easy-Gateway/internal/logx"
	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

// This file owns the Gemini client surface. Unlike the other formats the model
// is carried in the URL, not the body:
//
//	POST /v1beta/models/{model}:generateContent
//	POST /v1beta/models/{model}:streamGenerateContent?alt=sse
//	POST /v1beta/models/{model}:countTokens
//	POST /v1beta/models/{model}:embedContent
//
// The path is parsed here, converted into the canonical chat body, and handed
// to the shared engine path. A ":streamGenerateContent" action implies a
// stream; the caller may still force it with a body field.

// handleGemini is the entry point for every /v1beta/models/{model}:{action}
// request.
func (s *Server) handleGemini(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
	action, model := parseGeminiPath(c.Param("path"))
	if model == "" {
		writeErrorFor(c, protocol.NewError(protocol.ClassInvalidRequest,
			"missing_model", "the path must name /models/{model}:{action}"), inbound.Gemini)
		return
	}
	streamURL := action == "streamGenerateContent"
	if v := c.Query("alt"); v == "sse" && action == "generateContent" {
		// Some SDKs ask for SSE on the non-stream action with alt=sse.
		streamURL = true
	}

	switch action {
	case "countTokens":
		s.handleGeminiCountTokens(c, model)
		return
	case "generateContent", "streamGenerateContent":
		// handled below
	default:
		writeErrorFor(c, protocol.NewError(protocol.ClassCapability,
			"unsupported_action", fmt.Sprintf("unsupported Gemini action %q", action)), inbound.Gemini)
		return
	}

	auth, ge := s.authenticate(c)
	if ge != nil {
		writeErrorFor(c, ge, inbound.Gemini)
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		writeErrorFor(c, protocol.NewError(protocol.ClassInvalidRequest, "body_read", err.Error()), inbound.Gemini)
		return
	}
	converted, cerr := inbound.ConvertRequestModel(body, inbound.Gemini, model)
	if cerr != nil {
		writeErrorFor(c, protocol.NewError(protocol.ClassInvalidRequest, "invalid_request", cerr.Error()), inbound.Gemini)
		return
	}
	var probe struct {
		Stream bool `json:"stream"`
	}
	_ = json.Unmarshal(converted, &probe)
	stream := streamURL || probe.Stream

	req := &protocol.CanonicalRequest{
		Model: model, Kind: protocol.KindChat, Stream: stream,
		ClientFormat: string(inbound.Gemini), ClientBody: append([]byte(nil), body...),
		Method: c.Request.Method, Path: c.Request.URL.Path,
		Headers: c.Request.Header.Clone(), Query: c.Request.URL.Query(),
	}
	req.SetRawBody(converted)
	s.dispatch(c, auth, req, inbound.Gemini, stream)
}

// dispatch is the shared tail of every synchronous path: run the engine, then
// convert the answer (or stream) into the client's format. It is what
// handleGemini needs and run() does for the body-carried formats.
func (s *Server) dispatch(c *gin.Context, auth *Auth, req *protocol.CanonicalRequest, f inbound.Format, stream bool) {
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
	var inputHint int64
	if f == inbound.Anthropic {
		inputHint = inbound.EstimateTokens(req.RawBody)
	}

	res, err := s.Engine.Do(ctx, engine.Request{
		TraceID: traceID, UserID: auth.UserID, GatewayKeyID: auth.KeyID,
		Req: req, Stream: stream, Deadline: deadline,
		IdemKey:      c.Request.Header.Get("Idempotency-Key"),
		DisableRetry: c.Request.Header.Get("X-EG-Retry") == "false",
	})
	if err != nil {
		writeErrorFor(c, protocol.AsGateway(err, "request_failed"), f)
		return
	}
	convert := f.NeedsConversion() && res.NativeClientFormat == ""
	if res.Stream != nil {
		if convert {
			res.Stream = inbound.ConvertStream(res.Stream, f, req.Model, inputHint)
		}
		writeStream(c, res)
		return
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
}

// handleGeminiCountTokens answers the local token estimate, like the Anthropic
// count_tokens route: no upstream call is spent on a count.
func (s *Server) handleGeminiCountTokens(c *gin.Context, model string) {
	if _, ge := s.authenticate(c); ge != nil {
		writeErrorFor(c, ge, inbound.Gemini)
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		writeErrorFor(c, protocol.NewError(protocol.ClassInvalidRequest, "body_read", err.Error()), inbound.Gemini)
		return
	}
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		writeErrorFor(c, protocol.NewError(protocol.ClassInvalidRequest, "invalid_json", "request body must be JSON"), inbound.Gemini)
		return
	}
	writeJSON(c, 200, map[string]any{"totalTokens": inbound.EstimateGeminiTokens(in)})
	_ = model
}

// parseGeminiPath splits "models/{model}:{action}" (the catch-all param carries
// its leading slash) into the action and model. A path without an action is
// treated as generateContent when it names a model, so a bare models/{model}
// POST still works.
func parseGeminiPath(p string) (action, model string) {
	p = strings.TrimPrefix(p, "/")
	if rest, ok := strings.CutPrefix(p, "models/"); ok {
		p = rest
	}
	if i := strings.LastIndex(p, ":"); i >= 0 {
		return p[i+1:], p[:i]
	}
	return "generateContent", p
}

// handleGeminiModels is GET /v1beta/models: the Gemini model list, in
// Google's shape (models[].name, supportedGenerationMethods).
func (s *Server) handleGeminiModels(c *gin.Context) {
	if _, ge := s.authenticate(c); ge != nil {
		writeErrorFor(c, ge, inbound.Gemini)
		return
	}
	models := make([]any, 0, 16)
	for _, res := range s.Router.AllResolutions() {
		if res.Kind != protocol.KindChat {
			continue
		}
		models = append(models, map[string]any{
			"name":                       "models/" + res.PublicName,
			"displayName":                res.PublicName,
			"supportedGenerationMethods": []any{"generateContent", "streamGenerateContent", "countTokens"},
		})
	}
	writeJSON(c, 200, map[string]any{"models": models})
}
