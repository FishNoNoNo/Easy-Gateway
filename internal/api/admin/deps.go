package admin

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
)

// Middleware that runs before handlers, validates the request and stores what
// the handler needs in the gin context:
//
//	r.GET("/providers", s.Admin(), s.handleProviders)
//
// A handler then reads the session with CurrentSession(c) instead of receiving
// it as an argument, so the same handler can be mounted behind different
// middleware chains.

const ctxSessionKey = "eg.admin.session"

// Authenticated verifies the access token and stores the session. There is no
// server-side session state: the token's signature is the whole check.
func (s *Server) Authenticated() gin.HandlerFunc {
	return func(c *gin.Context) {
		sess, err := s.currentSession(c)
		if err != nil {
			writeJSON(c, http.StatusUnauthorized, map[string]string{
				"error": "not authenticated", "code": "token_invalid",
			})
			c.Abort()
			return
		}
		c.Set(ctxSessionKey, sess)
		c.Next()
	}
}

// currentSession reads and verifies the access token cookie.
func (s *Server) currentSession(c *gin.Context) (*Session, error) {
	raw, err := c.Cookie(AccessCookie)
	if err != nil || raw == "" {
		return nil, fmt.Errorf("no access token")
	}
	return VerifyAccess(s.Tokens, raw)
}

// Admin requires an authenticated administrator. Use it for every route that
// changes shared infrastructure or another account.
func (s *Server) Admin() gin.HandlerFunc {
	return func(c *gin.Context) {
		sess, err := s.currentSession(c)
		if err != nil {
			writeJSON(c, http.StatusUnauthorized, map[string]string{
				"error": "not authenticated", "code": "token_invalid",
			})
			c.Abort()
			return
		}
		if sess.Role != RoleAdmin {
			writeJSON(c, http.StatusForbidden, map[string]string{
				"error": "需要管理员权限",
				"code":  "forbidden",
			})
			c.Abort()
			return
		}
		c.Set(ctxSessionKey, sess)
		c.Next()
	}
}

// RequireCSRF rejects unsafe methods that lack the custom header. It must be
// mounted after Authenticated/Admin because it compares against the session.
func (s *Server) RequireCSRF() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		// The access token lives in an HttpOnly cookie, so JS cannot read it to
		// double-submit. Instead require a custom header: a cross-site form post
		// cannot set it, and SameSite=Lax already blocks cross-site cookies.
		if c.GetHeader("X-Requested-With") != "egw" {
			writeJSON(c, http.StatusForbidden, map[string]string{"error": "missing CSRF header"})
			c.Abort()
			return
		}
		c.Next()
	}
}

// LocalOnly rejects requests from addresses outside the configured allow list.
func (s *Server) LocalOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !s.ipAllowed(c.Request) {
			writeJSON(c, http.StatusForbidden, map[string]string{"error": "ip not allowed"})
			c.Abort()
			return
		}
		c.Next()
	}
}

// CurrentSession returns the session stored by Authenticated/Admin, or nil.
// Handlers on a guarded route can treat it as always present.
func CurrentSession(c *gin.Context) *Session {
	v, ok := c.Get(ctxSessionKey)
	if !ok {
		return nil
	}
	sess, _ := v.(*Session)
	return sess
}
