package ingress

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/engine"
	"github.com/easy-gateway/easy-gateway/internal/logx"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
)

// This file owns the ordinary one-request-one-answer endpoints: chat,
// embeddings, audio (speech/transcription/translation), moderations, rerank and
// responses. They all share one path: decode the canonical request, hand it to
// the engine, write the answer.

// handleSingle is the entry guard for a synchronous endpoint.
func (s *Server) handleSingle(kind protocol.Kind, limit int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		if ge := s.run(c, kind); ge != nil {
			writeError(c, ge)
		}
	}
}

// handleChat is POST /v1/chat/completions.
func (s *Server) handleChat(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
	if ge := s.run(c, protocol.KindChat); ge != nil {
		writeError(c, ge)
	}
}

// decodeCanonical reads the client body into the canonical request.
func decodeCanonical(c *gin.Context, kind protocol.Kind) (*protocol.CanonicalRequest, *protocol.GatewayError) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return nil, protocol.NewError(protocol.ClassInvalidRequest, "body_read", err.Error())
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
		Method: c.Request.Method, Path: c.Request.URL.Path,
		Headers: c.Request.Header.Clone(), Query: c.Request.URL.Query(),
	}
	req.SetRawBody(body)
	return req, nil
}

// run authenticates and dispatches one synchronous request.
func (s *Server) run(c *gin.Context, kind protocol.Kind) *protocol.GatewayError {
	auth, ge := s.authenticate(c)
	if ge != nil {
		return ge
	}
	req, ge := decodeCanonical(c, kind)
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
	res, err := s.Engine.Do(ctx, engine.Request{
		TraceID: traceID, UserID: auth.UserID, GatewayKeyID: auth.KeyID,
		Req: req, Stream: req.Stream, Deadline: deadline,
		IdemKey:      c.Request.Header.Get("Idempotency-Key"),
		DisableRetry: c.Request.Header.Get("X-EG-Retry") == "false",
	})
	if err != nil {
		return protocol.AsGateway(err, "request_failed")
	}
	if res.Stream != nil {
		writeStream(c, res)
		return nil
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
