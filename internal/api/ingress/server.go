// Package ingress implements the OpenAI-compatible client-facing API.
package ingress

import (
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/engine"
	"github.com/easy-gateway/easy-gateway/internal/jobrunner"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/logx"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/router"
	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// Server is the ingress HTTP surface.
type Server struct {
	Engine   *engine.Engine
	Runner   *jobrunner.Runner
	Router   *router.Router
	Registry *provider.Registry
	Store    *store.Store
	Keys     *keypool.Selector
	Log      *slog.Logger
	Pepper   string
	// TestKeySecret authenticates the admin server's playground calls.
	TestKeySecret []byte
	Limits        Limits
}

// Limits holds body size caps.
type Limits struct {
	JSON      int64
	Multipart int64
}

// Routes mounts every public endpoint.
func (s *Server) Routes(r *gin.Engine) {
	v1 := r.Group("/v1")

	v1.POST("/chat/completions", s.handleChat)
	v1.POST("/responses", s.handleRawKind(protocol.KindChat, "/v1/responses"))
	v1.POST("/embeddings", s.handleJSON(protocol.KindEmbedding))
	v1.POST("/images/generations", s.handleJSON(protocol.KindImage))
	v1.POST("/images/edits", s.handleMultipart(protocol.KindImage))
	v1.POST("/audio/speech", s.handleJSON(protocol.KindSpeech))
	v1.POST("/audio/transcriptions", s.handleMultipart(protocol.KindTranscription))
	v1.POST("/audio/translations", s.handleMultipart(protocol.KindTranslation))
	v1.POST("/videos", s.handleVideoCreate)
	v1.GET("/videos/:id", s.handleVideoGet)
	v1.GET("/videos/:id/content", s.handleVideoContent)
	v1.POST("/moderations", s.handleJSON(protocol.KindModeration))
	v1.POST("/rerank", s.handleJSON(protocol.KindRerank))
	v1.GET("/models", s.handleModels)
	// Catch-all: model names may contain slashes.
	v1.GET("/models/*model", s.handleModel)
	v1.POST("/raw/:provider/*rest", s.handleRaw)

	// Upstream callbacks. Both routes are needed because *rest requires a
	// trailing slash.
	r.Any("/webhook/:token", s.handleWebhook)
	r.Any("/webhook/:token/*rest", s.handleWebhook)
}

// Auth is the resolved caller identity.
type Auth struct {
	UserID string
	KeyID  string
}

func (s *Server) authenticate(c *gin.Context) (*Auth, *protocol.GatewayError) {
	token, ok := secure.SplitBearer(c.Request.Header.Get("Authorization"))
	if !ok {
		return nil, protocol.NewError(protocol.ClassAuth, "missing_api_key", "missing bearer token").WithStatus(401)
	}
	hash := secure.HashGatewayKey(s.Pepper, token)
	k, err := s.Store.GetGatewayKeyByHash(c.Request.Context(), hash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, protocol.NewError(protocol.ClassAuth, "invalid_api_key", "invalid API key").WithStatus(401)
		}
		return nil, protocol.NewError(protocol.ClassGateway, "auth_error", err.Error())
	}
	if k.Status != "active" {
		return nil, protocol.NewError(protocol.ClassAuth, "key_disabled", "API key is disabled").WithStatus(403)
	}
	if k.ExpiresAt != nil && time.Now().After(*k.ExpiresAt) {
		return nil, protocol.NewError(protocol.ClassAuth, "key_expired", "API key has expired").WithStatus(401)
	}
	// A test key requires the admin server's proof header.
	if k.Purpose == store.KeyPurposePlayground {
		presented := c.Request.Header.Get(secure.TestKeyHeader)
		expected := secure.TestKeyProof(s.TestKeySecret, k.ID)
		if len(s.TestKeySecret) == 0 || !hmac.Equal([]byte(presented), []byte(expected)) {
			return nil, protocol.NewError(protocol.ClassAuth, "test_key_restricted",
				"test keys may only be used by the admin playground").WithStatus(403)
		}
		c.Request.Header.Del(secure.TestKeyHeader)
	}
	return &Auth{UserID: k.UserID, KeyID: k.ID}, nil
}

func (s *Server) handleChat(c *gin.Context) {
	s.handleJSON(protocol.KindChat)(c)
}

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

func (s *Server) handleJSON(kind protocol.Kind) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
		if ge := s.run(c, kind, false); ge != nil {
			writeError(c, ge)
		}
	}
}

func (s *Server) handleRawKind(kind protocol.Kind, path string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON)
		if ge := s.run(c, kind, false); ge != nil {
			writeError(c, ge)
		}
	}
}

func (s *Server) handleMultipart(kind protocol.Kind) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.Multipart)
		if ge := s.run(c, kind, false); ge != nil {
			writeError(c, ge)
		}
	}
}

// run authenticates and dispatches one request.
func (s *Server) run(c *gin.Context, kind protocol.Kind, forceStream bool) *protocol.GatewayError {
	auth, ge := s.authenticate(c)
	if ge != nil {
		return ge
	}
	req, ge := decodeCanonical(c, kind)
	if ge != nil {
		return ge
	}
	req.Stream = req.Stream || forceStream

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

// writeStream flushes SSE frames as they arrive.
func writeStream(c *gin.Context, res engine.Result) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(res.Status)
	c.Writer.Flush()
	for ev := range res.Stream {
		if ev.Event != "" {
			_, _ = fmt.Fprintf(c.Writer, "event: %s\n", ev.Event)
		}
		if len(ev.Data) > 0 {
			_, _ = fmt.Fprintf(c.Writer, "data: %s\n\n", ev.Data)
		} else {
			_, _ = io.WriteString(c.Writer, "\n")
		}
		c.Writer.Flush()
	}
}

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
			if c := res.Groups[0][0]; c.Spec != nil {
				for _, m := range c.Spec.Models {
					if m.ID == c.ModelID && m.Caps != nil {
						entry.Caps = capsMap(m.Caps)
					}
				}
			}
		}
		list.Data = append(list.Data, entry)
	}
	writeJSON(c, 200, list)
}

func (s *Server) handleModel(c *gin.Context) {
	if _, ge := s.authenticate(c); ge != nil {
		writeError(c, ge)
		return
	}
	// The catch-all param carries its leading slash.
	name := strings.TrimPrefix(c.Param("model"), "/")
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

// handleRaw is the escape hatch for unabstracted endpoints.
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
	body, _ := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, s.Limits.JSON))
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

func writeJSON(c *gin.Context, status int, v any) {
	c.Header("Content-Type", "application/json")
	c.Status(status)
	_ = json.NewEncoder(c.Writer).Encode(v)
}

func writeError(c *gin.Context, ge *protocol.GatewayError) {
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
	writeJSON(c, status, protocol.ErrorBody{Error: protocol.ErrorDetail{
		Message: ge.Message, Type: protocol.ErrorTypeFor(ge.Class), Code: ge.Code,
	}})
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

func newTraceID() string {
	return fmt.Sprintf("%d-%s", time.Now().UnixNano()/1000, randSuffix())
}

func atoi(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

func randSuffix() string {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 8)
	for i := range b {
		// UnixNano can be negative and the offset can overflow; mask the value
		// before using it as an index.
		n := uint64(time.Now().UnixNano() + int64(i)*7919)
		b[i] = chars[n%uint64(len(chars))]
	}
	return string(b)
}
