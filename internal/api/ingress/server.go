// Package ingress implements the OpenAI-compatible client-facing API.
package ingress

import (
	"crypto/hmac"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/easy-gateway/easy-gateway/internal/engine"
	"github.com/easy-gateway/easy-gateway/internal/jobrunner"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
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
//
// Two families: single.go serves request/response kinds, tasks.go serves the
// task kinds (image/video) and their read/artifact routes.
func (s *Server) Routes(r *gin.Engine) {
	v1 := r.Group("/v1")

	// Request/response kinds (single.go).
	v1.POST("/chat/completions", s.handleChat)
	v1.POST("/responses", s.handleSingle(protocol.KindChat, s.Limits.JSON))
	v1.POST("/embeddings", s.handleSingle(protocol.KindEmbedding, s.Limits.JSON))
	v1.POST("/audio/speech", s.handleSingle(protocol.KindSpeech, s.Limits.JSON))
	v1.POST("/audio/transcriptions", s.handleSingle(protocol.KindTranscription, s.Limits.Multipart))
	v1.POST("/audio/translations", s.handleSingle(protocol.KindTranslation, s.Limits.Multipart))
	v1.POST("/moderations", s.handleSingle(protocol.KindModeration, s.Limits.JSON))
	v1.POST("/rerank", s.handleSingle(protocol.KindRerank, s.Limits.JSON))

	// Task kinds (tasks.go): image and video share one implementation.
	s.mountTaskRoutes(v1)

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

// newTraceID mints a trace id for a request without one.
func newTraceID() string {
	return fmt.Sprintf("%d-%s", time.Now().UnixNano()/1000, randSuffix())
}

// atoi parses a non-negative decimal integer, returning 0 on any other input.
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
