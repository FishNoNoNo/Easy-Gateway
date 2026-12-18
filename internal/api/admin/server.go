// Package admin implements the session-authenticated management API.
package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/billing"
	"github.com/FishNoNoNo/Easy-Gateway/internal/cache"
	"github.com/FishNoNoNo/Easy-Gateway/internal/keypool"
	"github.com/FishNoNoNo/Easy-Gateway/internal/loader"
	"github.com/FishNoNoNo/Easy-Gateway/internal/notify"
	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
	"github.com/FishNoNoNo/Easy-Gateway/internal/retry"
	"github.com/FishNoNoNo/Easy-Gateway/internal/router"
	"github.com/FishNoNoNo/Easy-Gateway/internal/secure"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

// Server is the admin HTTP surface.
type Server struct {
	Store    *store.Store
	Registry *provider.Registry
	Router   *router.Router
	Loader   *loader.Loader
	Keys     *keypool.Selector
	Breaker  *retry.Breaker
	Billing  *billing.Service
	Box      *secure.Box
	Log      *slog.Logger
	Bus      *notify.Bus
	Pepper   string
	// TestKeySecret authenticates playground calls to /v1.
	TestKeySecret []byte
	// SelfURL is the base URL the playground uses to reach this process's own
	// /v1 surface. It must point at an address the gateway listens on directly
	// (loopback or the container's own host), never at the public host: an edge
	// that terminates TLS typically 301-redirects plain http to https, and the
	// client would replay the POST as a GET.
	SelfURL    string
	AllowedIPs []string
	// Tokens holds the signing secret and the access/refresh lifetimes.
	Tokens TokenConfig
	// StatsCache stores expensive overview aggregates for StatsCacheTTL.
	// Nil (or a zero TTL) disables caching and reads the database every time.
	StatsCache    cache.Cache
	StatsCacheTTL time.Duration
}

// Routes mounts /api. Each route declares its own guards.
func (s *Server) Routes(r *gin.Engine) {
	g := r.Group("/api")

	// The only unauthenticated route; it still honours the IP allow list.
	g.POST("/login", s.LocalOnly(), s.handleLogin)
	g.POST("/session/refresh", s.handleRefresh)
	g.POST("/logout", s.handleLogout)
	// Public deployment facts for the landing page. No tenant data, no keys.
	g.GET("/public/info", s.handlePublicInfo)

	// Any signed-in user; handlers scope what a non-admin may see.
	user := g.Group("", s.Authenticated())
	user.GET("/profile", s.handleProfile)
	user.POST("/profile/password", s.RequireCSRF(), s.handleChangePassword)
	user.GET("/overview", s.handleOverview)
	user.GET("/playground/models", s.handlePlaygroundModels)
	user.POST("/playground/proxy", s.handlePlaygroundProxy)
	user.POST("/playground/stream", s.handlePlaygroundStream)
	user.GET("/playground/videos/:id", s.handlePlaygroundVideoGet)
	user.GET("/playground/images/:id", s.handlePlaygroundImageGet)
	user.GET("/models", s.handleModels)
	user.GET("/gateway-keys", s.handleGatewayKeys)
	user.POST("/gateway-keys", s.RequireCSRF(), s.handleCreateGatewayKey)
	user.PATCH("/gateway-keys/:id", s.RequireCSRF(), s.handlePatchGatewayKey)
	user.DELETE("/gateway-keys/:id", s.RequireCSRF(), s.handleDeleteGatewayKey)
	user.GET("/requests", s.handleRequests)
	user.GET("/requests/:id", s.handleRequest)
	user.GET("/requests/export", s.handleExportRequests)
	user.GET("/fx", s.handleFX)

	// Administrators only.
	admin := g.Group("", s.Admin())
	admin.GET("/providers", s.handleProviders)
	admin.POST("/providers", s.RequireCSRF(), s.handleCreateProvider)
	admin.GET("/providers/:id", s.handleProvider)
	admin.PATCH("/providers/:id", s.RequireCSRF(), s.handlePatchProvider)
	admin.DELETE("/providers/:id", s.RequireCSRF(), s.handleDeleteProvider)
	admin.POST("/providers/:id/reload", s.RequireCSRF(), s.handleReload)
	admin.POST("/providers/:id/test", s.RequireCSRF(), s.handleTestProvider)
	admin.GET("/plugins", s.handlePlugins)
	admin.GET("/plugins/:id/models", s.handlePluginModels)
	admin.PATCH("/models", s.RequireCSRF(), s.handlePatchModel)
	admin.GET("/providers/:id/models", s.handleProviderModels)
	admin.POST("/providers/:id/models", s.RequireCSRF(), s.handleAddProviderModels)
	admin.DELETE("/providers/:id/models", s.RequireCSRF(), s.handleDeleteProviderModel)
	admin.GET("/provider-keys", s.handleProviderKeys)
	admin.POST("/provider-keys", s.RequireCSRF(), s.handleCreateProviderKey)
	admin.PATCH("/provider-keys/:id", s.RequireCSRF(), s.handlePatchProviderKey)
	admin.POST("/provider-keys/:id/reset", s.RequireCSRF(), s.handleResetProviderKey)
	admin.DELETE("/provider-keys/:id", s.RequireCSRF(), s.handleDeleteProviderKey)
	admin.GET("/users", s.handleUsers)
	admin.GET("/users/:id", s.handleUserDetail)
	admin.POST("/users", s.RequireCSRF(), s.handleCreateUser)
	admin.PATCH("/users/:id", s.RequireCSRF(), s.handlePatchUser)
	admin.GET("/breaks", s.handleBreakers)
	admin.POST("/breaks/reset", s.RequireCSRF(), s.handleResetBreaker)
	admin.POST("/breaks/reset-matching", s.RequireCSRF(), s.handleResetBreakers)
	admin.GET("/settings", s.handleSettings)
	admin.PATCH("/settings", s.RequireCSRF(), s.handlePatchSettings)
	admin.GET("/audit", s.handleAudit)
	admin.GET("/audit/:id", s.handleAuditEntry)
	admin.POST("/fx", s.RequireCSRF(), s.handlePutFX)
}

// Role tiers used by the admin API.
//
//	admin   full access, including provider/plugin/user administration
//	user    read-only access to their own usage
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
)

func (s *Server) ipAllowed(r *http.Request) bool {
	if len(s.AllowedIPs) == 0 {
		return true
	}
	host := r.RemoteAddr
	if i := strings.LastIndex(host, ":"); i > 0 {
		host = host[:i]
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	for _, a := range s.AllowedIPs {
		if a == host || a == "*" {
			return true
		}
	}
	return false
}

// ---- sessions ----

// Cookie names. Both tokens are HttpOnly; the refresh token is scoped to the
// refresh endpoint.
const (
	AccessCookie  = "eg_at"
	RefreshCookie = "eg_rt"
)

// ---- login / refresh / logout ----

// tokenResponse tells the client when to refresh.
type tokenResponse struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
	// ExpiresIn is the access token lifetime in seconds.
	ExpiresIn int `json:"expires_in"`
}

func (s *Server) handleLogin(c *gin.Context) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	if s.Store == nil {
		writeJSON(c, 503, map[string]string{"error": "admin backend not initialised"})
		return
	}
	u, err := s.Store.GetUserByEmail(c.Request.Context(), strings.ToLower(strings.TrimSpace(body.Email)))
	if err != nil {
		writeJSON(c, 401, map[string]string{"error": "invalid credentials"})
		return
	}
	if u.Status != "active" || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(body.Password)) != nil {
		writeJSON(c, 401, map[string]string{"error": "invalid credentials"})
		return
	}
	if err := s.issueTokens(c, u.ID, u.Role, NewFamilyID()); err != nil {
		writeJSON(c, 500, map[string]string{"error": "could not issue tokens"})
		return
	}
	writeJSON(c, 200, tokenResponse{UserID: u.ID, Role: u.Role, ExpiresIn: int(s.Tokens.AccessTTL / time.Second)})
}

// handleRefresh rotates a refresh token into a new access/refresh pair. A
// presented token is marked used; presenting it again is treated as theft and
// revokes the whole family.
func (s *Server) handleRefresh(c *gin.Context) {
	raw, err := c.Cookie(RefreshCookie)
	if err != nil || raw == "" {
		writeJSON(c, 401, map[string]string{"error": "no refresh token", "code": "no_refresh_token"})
		return
	}
	row, err := s.Store.ConsumeRefreshToken(c.Request.Context(), HashRefreshToken(raw))
	if err != nil {
		// A reused token means it leaked: revoke the whole chain.
		if errors.Is(err, store.ErrRefreshReused) {
			if leaked, lerr := s.Store.FindRefreshToken(c.Request.Context(), HashRefreshToken(raw)); lerr == nil {
				_ = s.Store.RevokeRefreshFamily(c.Request.Context(), leaked.Family)
			}
		}
		s.clearCookies(c)
		writeJSON(c, 401, map[string]string{"error": "refresh token invalid", "code": "refresh_invalid"})
		return
	}
	u, err := s.Store.GetUser(c.Request.Context(), row.UserID)
	if err != nil || u.Status != "active" {
		_ = s.Store.RevokeRefreshFamily(c.Request.Context(), row.Family)
		s.clearCookies(c)
		writeJSON(c, 401, map[string]string{"error": "user unavailable", "code": "user_disabled"})
		return
	}
	if err := s.issueTokens(c, u.ID, u.Role, row.Family); err != nil {
		writeJSON(c, 500, map[string]string{"error": "could not issue tokens"})
		return
	}
	writeJSON(c, 200, tokenResponse{UserID: u.ID, Role: u.Role, ExpiresIn: int(s.Tokens.AccessTTL / time.Second)})
}

func (s *Server) handleLogout(c *gin.Context) {
	if raw, err := c.Cookie(RefreshCookie); err == nil && raw != "" {
		if row, err := s.Store.ConsumeRefreshToken(c.Request.Context(), HashRefreshToken(raw)); err == nil {
			_ = s.Store.RevokeRefreshFamily(c.Request.Context(), row.Family)
		}
	}
	s.clearCookies(c)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

// issueTokens signs an access token and mints a refresh token in one family.
func (s *Server) issueTokens(c *gin.Context, userID, role, family string) error {
	at, exp, err := SignAccess(s.Tokens, userID, role)
	if err != nil {
		return err
	}
	rt, hash, err := NewRefreshToken()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if err := s.Store.CreateRefreshToken(c.Request.Context(), &store.AdminRefreshToken{
		ID: newID("rt"), UserID: userID, TokenHash: hash, Family: family,
		ExpiresAt: now.Add(s.Tokens.RefreshTTL), CreatedAt: now,
	}); err != nil {
		return err
	}
	s.setCookie(c, AccessCookie, at, int(time.Until(exp)/time.Second))
	// Scoped to the refresh endpoint, not sent with ordinary API calls.
	s.setCookiePath(c, RefreshCookie, rt, int(s.Tokens.RefreshTTL/time.Second), "/api/session")
	return nil
}

func (s *Server) setCookie(c *gin.Context, name, value string, maxAge int) {
	s.setCookiePath(c, name, value, maxAge, "/")
}

func (s *Server) setCookiePath(c *gin.Context, name, value string, maxAge int, path string) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name: name, Value: value, Path: path, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: c.Request.TLS != nil,
		MaxAge: maxAge,
	})
}

func (s *Server) clearCookies(c *gin.Context) {
	http.SetCookie(c.Writer, &http.Cookie{Name: AccessCookie, Value: "", Path: "/", MaxAge: -1})
	http.SetCookie(c.Writer, &http.Cookie{Name: RefreshCookie, Value: "", Path: "/api/session", MaxAge: -1})
}

func (s *Server) audit(c *gin.Context, sess *Session, action, target string, detail any) {
	b, _ := json.Marshal(detail)
	_ = s.Store.CreateAudit(c.Request.Context(), sess.UserID, action, target, b)
}

// ---- reads ----

func (s *Server) handleOverview(c *gin.Context) {
	sess := CurrentSession(c)
	// range selects the window and bucket size.
	rangeKey := c.Request.URL.Query().Get("range")
	window := 24 * time.Hour
	byHour := true
	switch rangeKey {
	case "7d":
		window, byHour = 7*24*time.Hour, false
	case "30d":
		window, byHour = 30*24*time.Hour, false
	default:
		rangeKey = "24h"
	}
	now := time.Now().UTC()
	since := now.Add(-window)

	// Non-admins see only their own usage.
	uid := scopeUserID(sess, c.Request.URL.Query().Get("user_id"))
	ctx := c.Request.Context()
	// The roll-ups below are the expensive part: several full scans of the
	// request window. They depend only on (range, scope, role), so the whole
	// aggregate block is cached and breakers (in-process state) stay live.
	// A cache miss or Redis error falls through to the database.
	cacheKey := fmt.Sprintf("eg:overview:v1:%s:%s:%s", rangeKey, uid, sess.Role)
	if cached, ok := s.overviewCacheGet(ctx, cacheKey); ok {
		// Per-request fields are filled on the cached copy: they are not part
		// of the aggregate and must never be served stale across instances.
		for k, v := range map[string]any{
			"breakers": breakersFor(sess, s.Breaker),
			"routing":  routingFor(sess, s.Router),
		} {
			if b, err := json.Marshal(v); err == nil {
				cached[k] = b
			}
		}
		writeJSON(c, 200, cached)
		return
	}
	agg, err := s.Store.Overview(ctx, since, uid)
	if err != nil {
		writeErr(c, err)
		return
	}
	series, _ := s.Store.Series(ctx, since, byHour, uid)
	topModels, _ := s.Store.TopModels(ctx, since, 8, uid)
	fails, _ := s.Store.TopFailures(ctx, since, 5, uid)
	kinds, _ := s.Store.KindBreakdown(ctx, since, uid)
	scopes, _ := s.Store.ErrorScopes(ctx, since, uid)
	latency, _ := s.Store.LatencyHistogram(ctx, since, uid)
	// Activity heatmap is always the last 30 days so it has every weekday and
	// hour regardless of the selected range.
	heatmap, _ := s.Store.ActivityHeatmap(ctx, now.Add(-30*24*time.Hour), uid)
	// Provider shares describe the deployment's routing: admins only.
	var providers []store.ProviderUsage
	if sess.Role == RoleAdmin {
		providers, _ = s.Store.ProviderUsageSince(ctx, since, uid)
	}
	// Tenant ranking is only meaningful across everyone.
	var users []store.UserUsage
	if sess.Role == RoleAdmin && uid == "" {
		users, _ = s.Store.TopUserUsage(ctx, since, 8)
	}
	// Flows power the user → model → provider sankey. A scoped view (a single
	// user or the global view) still uses the same three dimensions; the UI
	// collapses the user layer when the scope already pins one account.
	var flows []store.FlowRow
	if sess.Role == RoleAdmin {
		flows, _ = s.Store.Flows(ctx, since, uid, 24)
	}
	// Encode empty results as [] rather than null.
	if series == nil {
		series = []store.Bucket{}
	}
	if topModels == nil {
		topModels = []store.ModelUsage{}
	}
	if fails == nil {
		fails = []map[string]any{}
	}
	if kinds == nil {
		kinds = []store.KindUsage{}
	}
	if scopes == nil {
		scopes = []store.ErrorScopeUsage{}
	}
	if latency == nil {
		latency = []store.LatencyBucket{}
	}
	if heatmap == nil {
		heatmap = []store.ActivityCell{}
	}
	if providers == nil {
		providers = []store.ProviderUsage{}
	}
	if users == nil {
		users = []store.UserUsage{}
	}
	if flows == nil {
		flows = []store.FlowRow{}
	}

	successRate := 0.0
	if agg.Requests > 0 {
		successRate = float64(agg.Success) / float64(agg.Requests)
	}
	throughput := 0.0
	if secs := window.Seconds(); secs > 0 {
		throughput = float64(agg.Requests) / secs
	}
	// Cache hit rate is the cached share of the input context.
	cacheHitRate := 0.0
	if agg.InputToken > 0 {
		cacheHitRate = float64(agg.CachedToken) / float64(agg.InputToken)
	}
	// Error rate is its own number so the card never has to derive it.
	errorRate := 0.0
	if agg.Requests > 0 {
		errorRate = float64(agg.Failed) / float64(agg.Requests)
	}

	payload := map[string]any{
		"range": rangeKey,
		"summary": map[string]any{
			"requests": agg.Requests, "success": agg.Success, "failed": agg.Failed,
			"pending": agg.Pending,
			"cost_micros": agg.CostMicros,
			"avg_latency_ms": agg.AvgLatency, "max_latency_ms": agg.MaxLatency,
			"avg_ttfb_ms":  agg.AvgTTFB,
			"input_tokens": agg.InputToken, "output_tokens": agg.OutputToken,
			"cached_tokens": agg.CachedToken, "cache_write_tokens": agg.CacheWriteToken,
			"reasoning_tokens": agg.ReasoningToken,
			"stream_requests": agg.StreamRequests,
			"retried_requests": agg.RetriedRequests, "retry_attempts": agg.RetryAttempts,
			"images":         agg.Images,
			"media_seconds":  agg.MediaSeconds,
			"chars":          agg.Chars,
			"estimated_usage": agg.EstimatedUsage,
			"success_rate": successRate, "error_rate": errorRate,
			"cache_hit_rate": cacheHitRate,
			"throughput_rps": throughput,
		},
		"series": series, "top_models": topModels, "top_failures": fails,
		"kinds": kinds, "error_scopes": scopes, "latency": latency,
		"heatmap":    heatmap,
		"providers":  providers, "top_users": users,
		"flows": flows,
		// Breakers and routing describe the whole deployment: admins only.
		"breakers": breakersFor(sess, s.Breaker),
		"routing":  routingFor(sess, s.Router),
	}
	s.overviewCacheSet(c.Request.Context(), cacheKey, payload)
	writeJSON(c, 200, payload)
}

// liveOverviewKeys are rendered per request and never cached: they reflect
// in-process breaker state and the routing table, not the request table.
var liveOverviewKeys = []string{"breakers", "routing"}

// overviewCacheGet returns the cached aggregate payload as raw JSON fields so
// large integers survive a round trip. It reports false on any miss or error.
func (s *Server) overviewCacheGet(ctx context.Context, key string) (map[string]json.RawMessage, bool) {
	if s.StatsCache == nil || s.StatsCacheTTL <= 0 {
		return nil, false
	}
	b, ok := s.StatsCache.Get(ctx, key)
	if !ok {
		return nil, false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, false
	}
	return m, true
}

// overviewCacheSet stores the aggregate payload with its live fields stripped.
func (s *Server) overviewCacheSet(ctx context.Context, key string, payload map[string]any) {
	if s.StatsCache == nil || s.StatsCacheTTL <= 0 {
		return
	}
	stripped := make(map[string]any, len(payload))
	for k, v := range payload {
		if slices.Contains(liveOverviewKeys, k) {
			continue
		}
		stripped[k] = v
	}
	b, err := json.Marshal(stripped)
	if err != nil {
		return
	}
	s.StatsCache.Set(ctx, key, b, s.StatsCacheTTL)
}

func (s *Server) handleProviders(c *gin.Context) {
	rows, err := s.Store.ListProviders(c.Request.Context())
	if err != nil {
		writeErr(c, err)
		return
	}
	plugins, _ := s.Store.ListPlugins(c.Request.Context())
	pluginByID := make(map[string]*store.Plugin, len(plugins))
	for _, p := range plugins {
		pluginByID[p.ID] = p
	}
	// models is the number the operator added to each provider (rows in the
	// models table), not what the adapter declares.
	views, _ := s.Store.ListModelViews(c.Request.Context(), "")
	counts := map[string]int{}
	for _, v := range views {
		counts[v.ProviderID]++
	}

	out := make([]map[string]any, 0, len(rows))
	for _, p := range rows {
		pl := pluginByID[p.PluginID]
		lp, loaded := s.Registry.Get(p.PluginID)
		hasHooks := false
		if loaded && lp.Spec != nil {
			hasHooks = lp.HasHooks
		}
		item := map[string]any{
			"id": p.ID, "display_name": p.DisplayName,
			"plugin_id": p.PluginID, "enabled": p.Enabled,
			"weight": p.Weight, "priority": p.Priority, "base_url": p.BaseURL,
			"created_at": p.CreatedAt,
			"in_memory":  loaded, "has_hooks": hasHooks,
			"models": counts[p.ID],
		}
		if pl != nil {
			item["plugin_name"] = pl.Name
			item["plugin_file"] = pl.File
			item["plugin_version"] = pl.Version
			item["load_error"] = pl.LoadError
			item["plugin_base_url"] = pl.BaseURL
		}
		out = append(out, item)
	}
	writeJSON(c, 200, out)
}

// handlePlugins lists adapter files known to the server. A plugin is only a
// template; providers reference it explicitly.
func (s *Server) handlePlugins(c *gin.Context) {
	rows, err := s.Store.ListPlugins(c.Request.Context())
	if err != nil {
		writeErr(c, err)
		return
	}
	// How many providers currently reference each plugin.
	providers, _ := s.Store.ListProviders(c.Request.Context())
	used := map[string]int{}
	for _, p := range providers {
		used[p.PluginID]++
	}
	out := make([]pluginView, 0, len(rows))
	for _, p := range rows {
		out = append(out, newPluginView(p, used[p.ID]))
	}
	writeJSON(c, 200, out)
}

// handleCreateProvider creates a provider instance from a plugin.
func (s *Server) handleCreateProvider(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
		PluginID    string `json:"plugin_id"`
		BaseURL     string `json:"base_url"`
		Weight      *int   `json:"weight"`
		Priority    *int   `json:"priority"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	body.ID = strings.TrimSpace(body.ID)
	body.PluginID = strings.TrimSpace(body.PluginID)
	body.BaseURL = strings.TrimSpace(body.BaseURL)
	if body.ID == "" || body.PluginID == "" {
		writeJSON(c, 400, map[string]string{"error": "id and plugin_id are required"})
		return
	}
	if _, err := s.Store.GetPlugin(c.Request.Context(), body.PluginID); err != nil {
		writeJSON(c, 400, map[string]string{"error": "unknown plugin: " + body.PluginID})
		return
	}
	if _, ok := s.Registry.Get(body.PluginID); !ok {
		writeJSON(c, 400, map[string]string{"error": "plugin is not loaded: " + body.PluginID})
		return
	}
	// Without a plugin default the instance must supply a base URL.
	if body.BaseURL == "" {
		if base, known := s.pluginBaseURL(c.Request.Context(), body.PluginID); known && base == "" {
			writeJSON(c, 400, map[string]string{
				"error": "base_url is required: plugin " + body.PluginID + " declares no default baseUrl",
				"code":  "base_url_required",
			})
			return
		}
	}
	weight, priority := 100, 0
	if body.Weight != nil {
		weight = *body.Weight
	}
	if body.Priority != nil {
		priority = *body.Priority
	}
	p := &store.Provider{
		ID: body.ID, DisplayName: orDefault(body.DisplayName, body.ID),
		PluginID: body.PluginID, Enabled: true,
		Weight: weight, Priority: priority, BaseURL: body.BaseURL,
		ConfigJSON: []byte("{}"), CreatedAt: time.Now().UTC(),
	}
	if err := s.Store.CreateProvider(c.Request.Context(), p, nil); err != nil {
		writeErr(c, err)
		return
	}
	// No model rows are created here. The plugin's declared models are only a
	// catalogue; the operator adds the ones this instance should offer.
	s.rebuildRouter(c.Request.Context())
	s.audit(c, sess, "provider.create", p.ID, body)
	writeJSON(c, 200, map[string]string{"id": p.ID})
}

// pluginBaseURL reports the adapter's declared default base URL and whether the
// plugin is known. An unknown plugin means an override cannot be validated, so
// the caller does not block.
func (s *Server) pluginBaseURL(ctx context.Context, pluginID string) (base string, known bool) {
	if lp, ok := s.Registry.Get(pluginID); ok && lp.Spec != nil {
		return strings.TrimSpace(lp.Spec.BaseURL), true
	}
	pl, err := s.Store.GetPlugin(ctx, pluginID)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(pl.BaseURL), true
}

// pluginModelView is one model an adapter file declares.
type pluginModelView struct {
	ID         string              `json:"id"`
	UpstreamID string              `json:"upstream_id"`
	Kind       string              `json:"kind"`
	Caps       map[string]bool     `json:"caps,omitempty"`
	Endpoints  []provider.Endpoint `json:"endpoints,omitempty"`
}

// handlePluginModels returns the models a plugin supports right now. It reads
// the in-memory spec, so an adapter reload is reflected immediately without a
// database round trip.
func (s *Server) handlePluginModels(c *gin.Context) {
	id := c.Param("id")
	lp, ok := s.Registry.Get(id)
	if !ok || lp.Spec == nil {
		writeJSON(c, 404, map[string]string{
			"error": "plugin is not loaded: " + id, "code": "plugin_not_loaded",
		})
		return
	}
	out := make([]pluginModelView, 0, len(lp.Spec.Models))
	for _, m := range lp.Spec.Models {
		v := pluginModelView{
			ID: m.ID, UpstreamID: m.UpstreamName(), Kind: string(m.Kind),
			Endpoints: m.Endpoints,
		}
		if m.Caps != nil {
			v.Caps = map[string]bool{
				"stream": m.Caps.Stream, "tools": m.Caps.Tools, "vision": m.Caps.Vision,
				"audioIn": m.Caps.AudioIn, "audioOut": m.Caps.AudioOut, "json": m.Caps.JSON,
				"reasoning": m.Caps.Reasoning,
			}
		}
		out = append(out, v)
	}
	writeJSON(c, 200, out)
}

// handleAddProviderModels adds models from the plugin's current catalogue to a
// provider. Adding an id that is already present is a no-op, so a retry after a
// partial failure is safe.
func (s *Server) handleAddProviderModels(c *gin.Context) {
	sess := CurrentSession(c)
	id := c.Param("id")
	var body struct {
		ModelIDs []string `json:"model_ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	p, err := s.Store.GetProvider(c.Request.Context(), id)
	if err != nil {
		writeErr(c, err)
		return
	}
	lp, ok := s.Registry.Get(p.PluginID)
	if !ok || lp.Spec == nil {
		writeJSON(c, 400, map[string]string{
			"error": "plugin is not loaded: " + p.PluginID, "code": "plugin_not_loaded",
		})
		return
	}
	declared := make(map[string]provider.ModelSpec, len(lp.Spec.Models))
	for _, m := range lp.Spec.Models {
		declared[m.ID] = m
	}
	// Validate every id before writing anything: a mixed request must not leave
	// half the models added.
	seen := map[string]bool{}
	var unknown []string
	for _, raw := range body.ModelIDs {
		mid := strings.TrimSpace(raw)
		if mid == "" || seen[mid] {
			continue
		}
		seen[mid] = true
		if _, ok := declared[mid]; !ok {
			unknown = append(unknown, mid)
		}
	}
	if len(unknown) > 0 {
		writeJSON(c, 400, map[string]any{
			"error": "models not declared by plugin " + p.PluginID + ": " + strings.Join(unknown, ", "),
			"code":  "unknown_model", "models": unknown,
		})
		return
	}
	added := 0
	for mid := range seen {
		m := declared[mid]
		ok, err := s.Store.AddProviderModel(c.Request.Context(), p.ID, store.DeclaredModel{
			ID: m.ID, UpstreamID: m.UpstreamName(), Kind: string(m.Kind),
			Endpoints: mustJSON(m.Endpoints), Caps: mustJSON(m.Caps),
			Pricing: mustJSON(m.Pricing), Raw: mustJSON(m),
		})
		if err != nil {
			writeErr(c, err)
			return
		}
		if ok {
			added++
		}
	}
	s.rebuildRouter(c.Request.Context())
	s.audit(c, sess, "provider.model.add", p.ID, body)
	writeJSON(c, 200, map[string]int{"added": added})
}

// handleDeleteProviderModel removes one added model from a provider. model_id
// lives in the query string because model ids may contain slashes.
func (s *Server) handleDeleteProviderModel(c *gin.Context) {
	sess := CurrentSession(c)
	id := c.Param("id")
	modelID := strings.TrimSpace(c.Query("model_id"))
	if modelID == "" {
		writeJSON(c, 400, map[string]string{"error": "model_id is required"})
		return
	}
	if err := s.Store.DeleteProviderModel(c.Request.Context(), id, modelID); err != nil {
		writeErr(c, err)
		return
	}
	s.rebuildRouter(c.Request.Context())
	s.audit(c, sess, "provider.model.remove", id+"/"+modelID, nil)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

// mustJSON marshals a spec fragment for storage. Spec values already parsed as
// JSON, so marshalling cannot fail; an empty result becomes "null" so the
// column always holds a valid document.
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil || len(b) == 0 {
		return []byte("null")
	}
	return b
}

// handleDeleteProvider removes a provider instance; the plugin file stays.
func (s *Server) handleDeleteProvider(c *gin.Context) {
	sess := CurrentSession(c)
	id := c.Param("id")
	if err := s.Store.DeleteProvider(c.Request.Context(), id); err != nil {
		writeErr(c, err)
		return
	}
	s.rebuildRouter(c.Request.Context())
	s.audit(c, sess, "provider.delete", id, nil)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

func (s *Server) handleProvider(c *gin.Context) {
	id := c.Param("id")
	row, err := s.Store.GetProvider(c.Request.Context(), id)
	if err != nil {
		writeErr(c, err)
		return
	}
	models, _ := s.Store.ListModels(c.Request.Context(), id)
	keys, _ := s.Store.ListProviderKeys(c.Request.Context(), id)
	writeJSON(c, 200, map[string]any{
		"provider": row, "models": models, "keys": len(keys),
	})
}

// InfoVersion is stamped at build time (`-ldflags "-X .../admin.InfoVersion=…"`);
// an unstamped build reports the development version.
var InfoVersion = "0.2.0-dev"

// handlePublicInfo serves the facts the landing page needs before sign-in:
// what the deployment can do and how much it has done. It returns counts,
// never keys, addresses or per-tenant identities.
func (s *Server) handlePublicInfo(c *gin.Context) {
	ctx := c.Request.Context()

	// Catalogue shape. Providers count what is actually configured; models
	// count distinct client-visible names, because that is what a caller sees.
	providers, _ := s.Store.ListProviders(ctx)
	views, _ := s.Store.ListModelViews(ctx, "")
	enabledProviders := 0
	for _, p := range providers {
		if p.Enabled {
			enabledProviders++
		}
	}
	names := map[string]struct{}{}
	kinds := map[string]struct{}{}
	enabledModels := 0
	for _, v := range views {
		if v.Enabled && v.ProviderOK {
			enabledModels++
			names[strings.ToLower(v.Name)] = struct{}{}
			kinds[v.Kind] = struct{}{}
		}
	}

	// The plugin files on disk are the adapters this deployment can run.
	plugins, _ := s.Store.ListPlugins(ctx)

	// Traffic totals since the epoch: the landing page says "since boot", not
	// "today", so an idle test deployment still reads honestly.
	var totals struct {
		Requests int64 `gorm:"column:requests"`
		Users    int64 `gorm:"column:users"`
		Keys     int64 `gorm:"column:keys"`
	}
	_ = s.Store.DB.WithContext(ctx).Model(&store.Request{}).
		Select("count(*) AS requests, count(DISTINCT user_id) AS users").
		Scan(&totals).Error
	_ = s.Store.DB.WithContext(ctx).Model(&store.GatewayKey{}).
		Where("status = ? AND purpose <> ?", "active", store.KeyPurposePlayground).
		Count(&totals.Keys).Error

	writeJSON(c, 200, map[string]any{
		"version":            InfoVersion,
		"providers":          enabledProviders,
		"provider_total":     len(providers),
		"plugins":            len(plugins),
		"models":             len(names),
		"model_rows":         enabledModels,
		"kinds":              len(kinds),
		"kind_names":         sortedKeys(kinds),
		"users":              totals.Users,
		"active_keys":        totals.Keys,
		"requests_total":     totals.Requests,
		// The public API surface, in the form a client would call it.
		"base_path": "/v1",
		"endpoints": []string{
			"/v1/chat/completions", "/v1/responses", "/v1/messages",
			"/v1/messages/count_tokens", "/v1/embeddings",
			"/v1/audio/speech", "/v1/audio/transcriptions", "/v1/audio/translations",
			"/v1/images", "/v1/videos", "/v1/rerank", "/v1/moderations",
			"/v1/models",
		},
	})
}

// sortedKeys returns the map's keys in a stable order.
func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (s *Server) handleModels(c *gin.Context) {
	rows, err := s.Store.ListModelViews(c.Request.Context(), c.Request.URL.Query().Get("provider_id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	s.hydrateEndpoints(c.Request.Context(), rows)
	writeJSON(c, 200, rows)
}

// hydrateEndpoints fills each row's endpoint list from the loaded adapter,
// which is the list the router actually dials: Replace re-reads a model's
// endpoints out of the plugin spec, so endpoints_json only matters until the
// first reload. Reading the spec here keeps the model page and the breakers in
// agreement - breakers are keyed by endpoint name.
func (s *Server) hydrateEndpoints(ctx context.Context, rows []store.ModelView) {
	if len(rows) == 0 {
		return
	}
	providers, err := s.Store.ListProviders(ctx)
	if err != nil {
		return
	}
	pluginOf := make(map[string]string, len(providers))
	for _, p := range providers {
		pluginOf[p.ID] = p.PluginID
	}
	for i := range rows {
		r := &rows[i]
		lp, ok := s.Registry.Get(pluginOf[r.ProviderID])
		if !ok || lp.Spec == nil {
			continue
		}
		var model *provider.ModelSpec
		for j := range lp.Spec.Models {
			if lp.Spec.Models[j].ID == r.ID {
				model = &lp.Spec.Models[j]
				break
			}
		}
		if model == nil || len(model.Endpoints) == 0 {
			continue
		}
		eps := make([]store.EndpointView, 0, len(model.Endpoints))
		for _, ep := range model.Endpoints {
			eps = append(eps, store.EndpointView{
				Name: ep.Name, Key: ep.NameOrDefault(), Format: ep.Format,
				Path: ep.Path, Method: ep.Method,
			})
		}
		r.Endpoints = eps
	}
}

// handleProviderModels lists one provider's added models. It answers the same
// shape as GET /api/models, but scoped to the resource in the path so the UI
// fetches a drawer's models instead of the whole catalogue.
func (s *Server) handleProviderModels(c *gin.Context) {
	id := c.Param("id")
	rows, err := s.Store.ListModelViews(c.Request.Context(), id)
	if err != nil {
		writeErr(c, err)
		return
	}
	s.hydrateEndpoints(c.Request.Context(), rows)
	writeJSON(c, 200, rows)
}

func (s *Server) handleBreakers(c *gin.Context) {
	writeJSON(c, 200, s.Breaker.Snapshot())
}

// handleAudit lists recent audit entries without their detail documents.
func (s *Server) handleAudit(c *gin.Context) {
	rows, err := s.Store.ListAudit(c.Request.Context(), 200)
	if err != nil {
		writeErr(c, err)
		return
	}
	out := make([]auditRow, 0, len(rows))
	for _, a := range rows {
		out = append(out, newAuditRow(a))
	}
	writeJSON(c, 200, out)
}

// handleAuditEntry returns one audit entry with its detail document decoded.
func (s *Server) handleAuditEntry(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		writeJSON(c, 400, map[string]string{"error": "invalid id"})
		return
	}
	a, err := s.Store.GetAudit(c.Request.Context(), uint(id))
	if err != nil {
		writeErr(c, err)
		return
	}
	writeJSON(c, 200, a)
}

// scopeUserID returns the user a session may read. An administrator passes the
// requested id through; anyone else is pinned to their own id.
func scopeUserID(sess *Session, requested string) string {
	if sess.Role == RoleAdmin {
		return requested
	}
	return sess.UserID
}

func (s *Server) handleRequests(c *gin.Context) {
	sess := CurrentSession(c)
	f := store.RequestFilter{
		UserID:       scopeUserID(sess, c.Request.URL.Query().Get("user_id")),
		GatewayKeyID: c.Request.URL.Query().Get("gateway_key_id"),
		PublicModel:  c.Request.URL.Query().Get("model"),
		ProviderID:   c.Request.URL.Query().Get("provider_id"),
		Status:       c.Request.URL.Query().Get("status"),
		ErrorCode:    c.Request.URL.Query().Get("error_code"),
		TraceID:      c.Request.URL.Query().Get("trace_id"),
		Query:        c.Request.URL.Query().Get("q"),
		Page:         s.queryInt(c, "page"),
		PageSize:     s.queryInt(c, "page_size"),
	}
	f.From = parseTimeParam(c, "from")
	f.To = parseTimeParam(c, "to")
	rows, err := s.Store.ListRequestsPage(c.Request.Context(), f)
	if err != nil {
		writeErr(c, err)
		return
	}
	writeJSON(c, 200, store.Page[requestRow]{
		Items: newRequestRows(rows.Items), Total: rows.Total,
		Page: rows.Page, PageSize: rows.PageSize,
	})
}

// parseTimeParam accepts RFC3339 or Unix milliseconds.
func parseTimeParam(c *gin.Context, key string) *time.Time {
	v := c.Request.URL.Query().Get(key)
	if v == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return &t
	}
	if ms, err := strconv.ParseInt(v, 10, 64); err == nil {
		t := time.UnixMilli(ms).UTC()
		return &t
	}
	return nil
}

func (s *Server) handleRequest(c *gin.Context) {
	id := s.queryIntPath(c, "id")
	if id == 0 {
		writeJSON(c, 400, map[string]string{"error": "invalid id"})
		return
	}
	rec, err := s.Store.GetRequest(c.Request.Context(), id)
	if err != nil {
		writeErr(c, err)
		return
	}
	writeJSON(c, 200, rec)
}

func (s *Server) handleExportRequests(c *gin.Context) {
	sess := CurrentSession(c)
	// Same filters as the list endpoint.
	f := store.RequestFilter{
		UserID:       scopeUserID(sess, c.Request.URL.Query().Get("user_id")),
		GatewayKeyID: c.Request.URL.Query().Get("gateway_key_id"),
		PublicModel:  c.Request.URL.Query().Get("model"),
		ProviderID:   c.Request.URL.Query().Get("provider_id"),
		Status:       c.Request.URL.Query().Get("status"),
		ErrorCode:    c.Request.URL.Query().Get("error_code"),
		Query:        c.Request.URL.Query().Get("q"),
		Page:         1, PageSize: 5000,
	}
	f.From = parseTimeParam(c, "from")
	f.To = parseTimeParam(c, "to")
	rows, err := s.Store.ListRequests(c.Request.Context(), f)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", "attachment; filename=requests.csv")
	_, _ = c.Writer.Write([]byte("\ufeff")) // BOM so Excel reads UTF-8
	_, _ = c.Writer.Write([]byte("id,created_at,trace_id,user_id,model,provider,status,http_status,latency_ms,ttfb_ms,input,output,cached,cache_write,reasoning,cost_micros,error_code,gateway_key_id\n"))
	for _, rec := range rows {
		line := strings.Join([]string{
			i64(rec.ID), rec.CreatedAt.UTC().Format(time.RFC3339), rec.TraceID, rec.UserID,
			rec.PublicModel, rec.ProviderID, rec.Status, i64(int64(rec.HTTPStatus)),
			i64(int64(rec.LatencyMs)), i64(int64(rec.TTFBMs)), i64(rec.InputTokens),
			i64(rec.OutputTokens), i64(rec.CachedTokens), i64(rec.CacheWriteTokens),
			i64(rec.ReasoningTokens), i64(rec.CostMicros), rec.ErrorCode,
			rec.GatewayKeyID,
		}, ",")
		_, _ = c.Writer.Write([]byte(line + "\n"))
	}
	s.audit(c, sess, "requests.export", "", nil)
}

func (s *Server) handleSettings(c *gin.Context) {
	raw, err := s.Store.GetSetting(c.Request.Context(), "global")
	if err != nil {
		writeJSON(c, 200, map[string]any{})
		return
	}
	c.Header("Content-Type", "application/json")
	_, _ = c.Writer.Write(raw)
}

func (s *Server) handleFX(c *gin.Context) {
	base := orDefault(c.Request.URL.Query().Get("base"), "USD")
	quote := orDefault(c.Request.URL.Query().Get("quote"), "CNY")
	rate, err := s.Store.LatestFXRate(c.Request.Context(), base, quote)
	if err != nil {
		writeJSON(c, 404, map[string]string{"error": "no rate"})
		return
	}
	writeJSON(c, 200, rate)
}

// ---- writes ----

func (s *Server) handleReload(c *gin.Context) {
	sess := CurrentSession(c)
	// LoadAll reloads the registry and then runs Loader.OnReload, which rebuilds
	// the router locally. Adapter files live on this machine, so no config
	// broadcast follows.
	if err := s.Loader.LoadAll(c.Request.Context()); err != nil {
		writeErr(c, err)
		return
	}
	s.audit(c, sess, "provider.reload", c.Param("id"), nil)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

func (s *Server) handleTestProvider(c *gin.Context) {
	id := c.Param("id")
	lp, ok := s.Registry.Get(id)
	if !ok {
		writeJSON(c, 404, map[string]string{"error": "provider not loaded"})
		return
	}
	writeJSON(c, 200, map[string]any{
		"provider": id, "base_url": lp.Spec.BaseURL,
		"models": len(lp.Spec.Models), "has_hooks": lp.HasHooks,
		"hooks": lp.Spec.Hooks, "checksum": lp.Checksum,
	})
}

func (s *Server) handlePatchModel(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		ProviderID string          `json:"provider_id"`
		ModelID    string          `json:"model_id"`
		Enabled    *bool           `json:"enabled"`
		Alias      *string         `json:"alias"`
		Pricing    json.RawMessage `json:"pricing"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	pid := strings.TrimSpace(body.ProviderID)
	mid := strings.TrimSpace(body.ModelID)
	if pid == "" || mid == "" {
		writeJSON(c, 400, map[string]string{"error": "provider_id and model_id are required"})
		return
	}

	if body.Enabled != nil {
		if err := s.Store.SetModelEnabled(c.Request.Context(), pid, mid, *body.Enabled); err != nil {
			writeErr(c, err)
			return
		}
	}
	if body.Alias != nil {
		if err := s.Store.SetModelAlias(c.Request.Context(), pid, mid, strings.TrimSpace(*body.Alias)); err != nil {
			writeErr(c, err)
			return
		}
	}
	if len(body.Pricing) > 0 {
		if err := s.Store.PutPriceOverride(c.Request.Context(), &store.PriceOverride{
			ProviderID: pid, ModelID: mid, Pricing: body.Pricing, UpdatedBy: sess.UserID,
		}); err != nil {
			writeErr(c, err)
			return
		}
		s.Billing.InvalidatePriceCache()
	}
	s.rebuildRouter(c.Request.Context())
	s.audit(c, sess, "model.patch", pid+"/"+mid, body)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

// handlePatchProvider edits the operator-controlled provider settings.
func (s *Server) handlePatchProvider(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		Weight   *int    `json:"weight"`
		Priority *int    `json:"priority"`
		BaseURL  *string `json:"base_url"`
		Enabled  *bool   `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	id := c.Param("id")
	if body.BaseURL != nil {
		u := strings.TrimSpace(*body.BaseURL)
		body.BaseURL = &u
		// An override can only be cleared when the adapter has a default.
		if u == "" {
			p, err := s.Store.GetProvider(c.Request.Context(), id)
			if err != nil {
				writeErr(c, err)
				return
			}
			if base, known := s.pluginBaseURL(c.Request.Context(), p.PluginID); known && base == "" {
				writeJSON(c, 400, map[string]string{
					"error": "base_url is required: plugin " + p.PluginID + " declares no default baseUrl",
					"code":  "base_url_required",
				})
				return
			}
		}
	}
	if err := s.Store.UpdateProviderSettings(c.Request.Context(), id,
		body.Weight, body.Priority, body.BaseURL, body.Enabled); err != nil {
		writeErr(c, err)
		return
	}
	s.rebuildRouter(c.Request.Context())
	s.audit(c, sess, "provider.patch", id, body)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

func (s *Server) handleProviderKeys(c *gin.Context) {
	rows, err := s.Store.ListProviderKeys(c.Request.Context(), c.Request.URL.Query().Get("provider_id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, k := range rows {
		out = append(out, map[string]any{
			"id": k.ID, "provider_id": k.ProviderID, "label": k.Label,
			"weight": k.Weight, "max_concurrency": k.MaxConcurrency,
			"rpm_limit": k.RPMLimit, "status": k.Status,
			"cooldown_until": k.CooldownUntil, "last_error": k.LastError,
			"preview": "••••", // never echo the secret
		})
	}
	writeJSON(c, 200, out)
}

func (s *Server) handleCreateProviderKey(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		ProviderID     string         `json:"provider_id"`
		Label          string         `json:"label"`
		Secret         string         `json:"secret"`
		Weight         int            `json:"weight"`
		MaxConcurrency int            `json:"max_concurrency"`
		RPMLimit       int            `json:"rpm_limit"`
		Config         map[string]any `json:"config"`
	}
	if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	if body.ProviderID == "" || body.Secret == "" {
		writeJSON(c, 400, map[string]string{"error": "provider_id and secret are required"})
		return
	}
	enc, err := s.Box.EncryptString(body.Secret)
	if err != nil {
		writeErr(c, err)
		return
	}
	cfgJSON, _ := json.Marshal(body.Config)
	k := &store.ProviderKey{
		ID: newID("pk"), ProviderID: body.ProviderID, Label: body.Label,
		SecretEnc: enc, Weight: orInt(body.Weight, 100),
		MaxConcurrency: body.MaxConcurrency, RPMLimit: body.RPMLimit,
		Status: "active", ModelFilter: cfgJSON,
	}
	if err := s.Store.CreateProviderKey(c.Request.Context(), k); err != nil {
		writeErr(c, err)
		return
	}
	if s.Keys != nil {
		_ = s.Keys.Reload(c.Request.Context(), body.ProviderID)
		s.Keys.AnnounceKeyChange(k.ID)
	}
	s.audit(c, sess, "provider_key.create", k.ID, map[string]any{"provider_id": body.ProviderID})
	writeJSON(c, 200, map[string]string{"id": k.ID})
}

func (s *Server) handlePatchProviderKey(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		Label          *string `json:"label"`
		Weight         *int    `json:"weight"`
		MaxConcurrency *int    `json:"max_concurrency"`
		RPMLimit       *int    `json:"rpm_limit"`
		Status         *string `json:"status"`
	}
	if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	rows, err := s.Store.ListProviderKeys(c.Request.Context(), "")
	if err != nil {
		writeErr(c, err)
		return
	}
	var target *store.ProviderKey
	for _, k := range rows {
		if k.ID == c.Param("id") {
			target = k
			break
		}
	}
	if target == nil {
		writeJSON(c, 404, map[string]string{"error": "key not found"})
		return
	}
	if body.Label != nil {
		target.Label = *body.Label
	}
	if body.Weight != nil {
		target.Weight = *body.Weight
	}
	if body.MaxConcurrency != nil {
		target.MaxConcurrency = *body.MaxConcurrency
	}
	if body.RPMLimit != nil {
		target.RPMLimit = *body.RPMLimit
	}
	if body.Status != nil {
		target.Status = *body.Status
	}
	if err := s.Store.UpdateProviderKeyState(c.Request.Context(), target); err != nil {
		writeErr(c, err)
		return
	}
	if s.Keys != nil {
		_ = s.Keys.Reload(c.Request.Context(), target.ProviderID)
		s.Keys.AnnounceKeyChange(target.ID)
	}
	s.audit(c, sess, "provider_key.patch", target.ID, body)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

func (s *Server) handleResetProviderKey(c *gin.Context) {
	sess := CurrentSession(c)
	id := c.Param("id")
	if err := s.Store.RecoverProviderKey(c.Request.Context(), id); err != nil {
		writeErr(c, err)
		return
	}
	if s.Keys != nil {
		_ = s.Keys.Reload(c.Request.Context(), "")
		s.Keys.AnnounceKeyChange(id)
	}
	s.audit(c, sess, "provider_key.reset", id, nil)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

func (s *Server) handleDeleteProviderKey(c *gin.Context) {
	sess := CurrentSession(c)
	id := c.Param("id")
	if err := s.Store.DeleteProviderKey(c.Request.Context(), id); err != nil {
		writeErr(c, err)
		return
	}
	if s.Keys != nil {
		_ = s.Keys.Reload(c.Request.Context(), "")
		s.Keys.AnnounceKeyChange(id)
	}
	s.audit(c, sess, "provider_key.delete", id, nil)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

func (s *Server) handleUsers(c *gin.Context) {
	page := s.queryInt(c, "page")
	pageSize := s.queryInt(c, "page_size")
	res, err := s.Store.ListUsersPage(c.Request.Context(), store.UserFilter{
		Role: c.Request.URL.Query().Get("role"), Status: c.Request.URL.Query().Get("status"),
		Query: c.Request.URL.Query().Get("q"), Page: page, PageSize: pageSize,
	})
	if err != nil {
		writeErr(c, err)
		return
	}
	// Per-user roll-up: key count and today's usage, joined in one pass.
	sums, _ := s.Store.SummariseUsers(c.Request.Context(), time.Now().UTC().Truncate(24*time.Hour))
	items := make([]map[string]any, 0, len(res.Items))
	for _, u := range res.Items {
		sum := sums[u.ID]
		items = append(items, map[string]any{
			"id": u.ID, "email": u.Email, "role": u.Role, "status": u.Status,
			"quota_micros": u.QuotaMicros, "used_micros": u.UsedMicros,
			"rpm_limit": u.RPMLimit, "created_at": u.CreatedAt,
			"key_count": sum.KeyCount, "today_requests": sum.Requests,
			"today_cost_micros": sum.CostMicros, "last_seen": sum.LastSeen,
		})
	}
	writeJSON(c, 200, map[string]any{
		"items": items, "total": res.Total, "page": res.Page, "page_size": res.PageSize,
	})
}

func (s *Server) handleCreateUser(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		Role        string `json:"role"`
		QuotaMicros int64  `json:"quota_micros"`
		RPMLimit    int    `json:"rpm_limit"`
	}
	if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil || body.Email == "" || body.Password == "" {
		writeJSON(c, 400, map[string]string{"error": "email and password are required"})
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(body.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(c, err)
		return
	}
	u := &store.User{
		ID: newID("usr"), Email: strings.ToLower(body.Email), PasswordHash: string(hash),
		Role: orDefault(body.Role, "user"), Status: "active",
		QuotaMicros: body.QuotaMicros, RPMLimit: body.RPMLimit,
	}
	if err := s.Store.CreateUser(c.Request.Context(), u); err != nil {
		writeErr(c, err)
		return
	}
	// Every account gets its playground test key up front.
	if _, err := EnsureTestKey(c.Request.Context(), s.Store, s.Box, s.Pepper, u.ID); err != nil && s.Log != nil {
		s.Log.Warn("create test key", "user_id", u.ID, "err", err)
	}
	s.audit(c, sess, "user.create", u.ID, map[string]any{"email": u.Email, "role": u.Role})
	writeJSON(c, 200, map[string]string{"id": u.ID})
}

func (s *Server) handlePatchUser(c *gin.Context) {
	sess := CurrentSession(c)
	u, err := s.Store.GetUser(c.Request.Context(), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	var body struct {
		Role        *string `json:"role"`
		Status      *string `json:"status"`
		QuotaMicros *int64  `json:"quota_micros"`
		RPMLimit    *int    `json:"rpm_limit"`
		Password    *string `json:"password"`
	}
	if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	if body.Role != nil {
		u.Role = *body.Role
	}
	if body.Status != nil {
		u.Status = *body.Status
	}
	if body.QuotaMicros != nil {
		u.QuotaMicros = *body.QuotaMicros
	}
	if body.RPMLimit != nil {
		u.RPMLimit = *body.RPMLimit
	}
	if body.Password != nil {
		hash, err := bcrypt.GenerateFromPassword([]byte(*body.Password), bcrypt.DefaultCost)
		if err != nil {
			writeErr(c, err)
			return
		}
		u.PasswordHash = string(hash)
	}
	if err := s.Store.UpdateUser(c.Request.Context(), u); err != nil {
		writeErr(c, err)
		return
	}
	s.audit(c, sess, "user.patch", u.ID, body)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

func (s *Server) handleGatewayKeys(c *gin.Context) {
	// A non-admin may only list their own keys; the queried id is ignored for
	// them, exactly as it is on the request list.
	sess := CurrentSession(c)
	res, err := s.Store.ListGatewayKeysPage(c.Request.Context(),
		scopeUserID(sess, c.Request.URL.Query().Get("user_id")), s.queryInt(c, "page"), s.queryInt(c, "page_size"))
	if err != nil {
		writeErr(c, err)
		return
	}
	writeJSON(c, 200, res)
}

func (s *Server) handleCreateGatewayKey(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		UserID      string `json:"user_id"`
		Name        string `json:"name"`
		RPMLimit    int    `json:"rpm_limit"`
		QuotaMicros int64  `json:"quota_micros"`
	}
	if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil || body.UserID == "" {
		writeJSON(c, 400, map[string]string{"error": "user_id is required"})
		return
	}
	minted, err := secure.MintGatewayKey(s.Pepper)
	if err != nil {
		writeErr(c, err)
		return
	}
	k := &store.GatewayKey{
		ID: newID("gk"), UserID: body.UserID, Name: body.Name,
		KeyPrefix: minted.Prefix, KeyHash: minted.Hash,
		Purpose: store.KeyPurposeAPI, Status: "active",
		RPMLimit: body.RPMLimit, QuotaMicros: body.QuotaMicros,
	}
	if err := s.Store.CreateGatewayKey(c.Request.Context(), k); err != nil {
		writeErr(c, err)
		return
	}
	s.audit(c, sess, "gateway_key.create", k.ID, map[string]any{"user_id": body.UserID})
	// The plaintext is returned exactly once.
	writeJSON(c, 200, map[string]string{"id": k.ID, "key": minted.Plaintext, "prefix": minted.Prefix})
}

func (s *Server) handleDeleteGatewayKey(c *gin.Context) {
	sess := CurrentSession(c)
	id := c.Param("id")
	if err := s.Store.DeleteGatewayKey(c.Request.Context(), id); err != nil {
		writeErr(c, err)
		return
	}
	s.audit(c, sess, "gateway_key.delete", id, nil)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

func (s *Server) handleResetBreaker(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		ProviderID string `json:"provider_id"`
		ModelID    string `json:"model_id"`
		Endpoint   string `json:"endpoint"`
	}
	_ = json.NewDecoder(c.Request.Body).Decode(&body)
	s.Breaker.Reset(body.ProviderID, body.ModelID, body.Endpoint)
	s.audit(c, sess, "breaker.reset", body.ProviderID+"/"+body.ModelID, body)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

// handleResetBreakers clears circuits for a provider or a whole model, which is
// what an operator actually wants: a tripped model shows up as several rows
// (one per endpoint) and resetting them one by one is busywork. The free-form
// fields of the single-circuit route stay available for one specific endpoint.
func (s *Server) handleResetBreakers(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		ProviderID string `json:"provider_id"`
		ModelID    string `json:"model_id"`
	}
	_ = json.NewDecoder(c.Request.Body).Decode(&body)
	if body.ProviderID == "" && body.ModelID == "" {
		writeJSON(c, 400, map[string]string{"error": "provider_id or model_id is required"})
		return
	}
	n := s.Breaker.ResetMatching(body.ProviderID, body.ModelID)
	s.audit(c, sess, "breaker.reset_matching", body.ProviderID+"/"+body.ModelID, body)
	writeJSON(c, 200, map[string]any{"ok": "true", "reset": n})
}

func (s *Server) handlePatchSettings(c *gin.Context) {
	sess := CurrentSession(c)
	body, err := readAll(c)
	if err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	if !json.Valid(body) {
		writeJSON(c, 400, map[string]string{"error": "settings must be JSON"})
		return
	}
	if err := s.Store.PutSetting(c.Request.Context(), "global", body); err != nil {
		writeErr(c, err)
		return
	}
	s.audit(c, sess, "settings.patch", "global", json.RawMessage(body))
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

func (s *Server) handlePutFX(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		Base  string  `json:"base"`
		Quote string  `json:"quote"`
		Rate  float64 `json:"rate"`
	}
	if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil || body.Rate <= 0 {
		writeJSON(c, 400, map[string]string{"error": "base, quote and a positive rate are required"})
		return
	}
	body.Base = orDefault(body.Base, "USD")
	body.Quote = orDefault(body.Quote, "CNY")
	if err := s.Store.PutFXRate(c.Request.Context(), &store.FXRate{
		Base: body.Base, Quote: body.Quote, Rate: body.Rate, Source: "manual", CapturedAt: time.Now().UTC(),
	}); err != nil {
		writeErr(c, err)
		return
	}
	s.Billing.InvalidatePriceCache()
	s.audit(c, sess, "fx.put", body.Base+"/"+body.Quote, body)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

// handlePlaygroundModels lists callable models grouped by kind.
func (s *Server) handlePlaygroundModels(c *gin.Context) {
	type entry struct {
		Name string          `json:"name"`
		Kind string          `json:"kind"`
		Caps map[string]bool `json:"caps"`
	}
	out := make([]entry, 0, 32)
	for _, res := range s.Router.AllResolutions() {
		e := entry{Name: res.PublicName, Kind: string(res.Kind), Caps: map[string]bool{}}
		if len(res.Groups) > 0 && len(res.Groups[0]) > 0 {
			c := res.Groups[0][0]
			for _, m := range c.Spec.Models {
				if m.ID == c.ModelID && m.Caps != nil {
					e.Caps = map[string]bool{
						"stream": m.Caps.Stream, "tools": m.Caps.Tools, "vision": m.Caps.Vision,
						"audioIn": m.Caps.AudioIn, "audioOut": m.Caps.AudioOut, "json": m.Caps.JSON,
						"reasoning": m.Caps.Reasoning,
					}
				}
			}
		}
		out = append(out, e)
	}
	writeJSON(c, 200, out)
}

// playgroundAllow lists the upstream paths the playground may call, so the
// proxy stays a narrow same-origin bridge instead of an open forwarder.
var playgroundAllow = []string{
	"/v1/chat/completions", "/v1/embeddings", "/v1/images",
	"/v1/audio/speech", "/v1/audio/transcriptions", "/v1/audio/translations",
	"/v1/moderations", "/v1/rerank", "/v1/videos",
}

// handlePlaygroundStream forwards the upstream response verbatim (SSE frames or
// audio bytes).
func (s *Server) handlePlaygroundStream(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		Path    string          `json:"path"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 32<<20)).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	allowed := false
	for _, p := range playgroundAllow {
		if p == body.Path {
			allowed = true
			break
		}
	}
	if !allowed {
		writeJSON(c, 400, map[string]string{"error": "path not allowed"})
		return
	}
	keyID, key, err := s.testKey(c.Request.Context(), sess.UserID)
	if err != nil {
		writeErr(c, err)
		return
	}
	target := s.selfCall(c, body.Path)

	req, err := http.NewRequestWithContext(c.Request.Context(), "POST",
		target, bytes.NewReader(body.Payload))
	if err != nil {
		writeJSON(c, 500, map[string]string{"error": err.Error()})
		return
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(secure.TestKeyHeader, secure.TestKeyProof(s.TestKeySecret, keyID))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		writeJSON(c, 502, map[string]string{"error": "gateway unreachable: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	copyProxyHeaders(c, resp)
	c.Status(resp.StatusCode)

	buf := make([]byte, 32*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := c.Writer.Write(buf[:n]); werr != nil {
				return
			}
			c.Writer.Flush()
		}
		if rerr != nil {
			return
		}
	}
}

// handlePlaygroundVideoGet proxies GET /v1/videos/:id.
func (s *Server) handlePlaygroundVideoGet(c *gin.Context) {
	s.proxyPlayground(c, http.MethodGet, "/v1/videos/"+url.PathEscape(c.Param("id")), nil)
}

// handlePlaygroundImageGet proxies GET /v1/images/:id.
func (s *Server) handlePlaygroundImageGet(c *gin.Context) {
	s.proxyPlayground(c, http.MethodGet, "/v1/images/"+url.PathEscape(c.Param("id")), nil)
}

// proxyPlayground calls the gateway's own /v1 surface and copies the response
// back verbatim.
func (s *Server) proxyPlayground(c *gin.Context, method, path string, body []byte) {
	sess := CurrentSession(c)
	keyID, key, err := s.testKey(c.Request.Context(), sess.UserID)
	if err != nil {
		writeErr(c, err)
		return
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), method,
		s.selfCall(c, path), reader)
	if err != nil {
		writeJSON(c, 500, map[string]string{"error": err.Error()})
		return
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(secure.TestKeyHeader, secure.TestKeyProof(s.TestKeySecret, keyID))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		writeJSON(c, 502, map[string]string{"error": "gateway unreachable: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	copyProxyHeaders(c, resp)
	c.Status(resp.StatusCode)
	_, _ = io.Copy(c.Writer, resp.Body)
}

// selfCall is the absolute URL the playground uses to call this process's own
// /v1 surface. It is never derived from the inbound Host header: behind a TLS
// edge that host only answers over https, and its http listener 301-redirects
// to https, which turns the forwarded POST into a GET and yields a confusing
// 404. SelfURL is the address this process actually serves on.
func (s *Server) selfCall(c *gin.Context, path string) string {
	if s.SelfURL != "" {
		return strings.TrimSuffix(s.SelfURL, "/") + path
	}
	// Not configured (tests, embedded use): fall back to the inbound host. This
	// is only correct when that host reaches this process directly.
	return "http://" + c.Request.Host + path
}

// copyProxyHeaders forwards the upstream response headers to the client. Body
// framing headers are dropped: the downstream body is written separately, and
// a stale Content-Length would truncate or overrun it.
func copyProxyHeaders(c *gin.Context, resp *http.Response) {
	for k, vv := range resp.Header {
		if dropProxyHeader(k) {
			continue
		}
		for _, v := range vv {
			c.Writer.Header().Add(k, v)
		}
	}
}

func dropProxyHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Content-Length", "Transfer-Encoding", "Connection":
		return true
	}
	return false
}

// handlePlaygroundProxy forwards one call to the gateway's /v1 surface.
func (s *Server) handlePlaygroundProxy(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		Path    string          `json:"path"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 32<<20)).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	allowed := false
	for _, p := range playgroundAllow {
		if p == body.Path {
			allowed = true
			break
		}
	}
	if !allowed {
		writeJSON(c, 400, map[string]string{"error": "path not allowed"})
		return
	}
	// The proxy calls /v1 with the account's test key.
	keyID, key, err := s.testKey(c.Request.Context(), sess.UserID)
	if err != nil {
		writeErr(c, err)
		return
	}

	target := s.selfCall(c, body.Path)
	req, err := http.NewRequestWithContext(c.Request.Context(), "POST", target, bytes.NewReader(body.Payload))
	if err != nil {
		writeJSON(c, 500, map[string]string{"error": err.Error()})
		return
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(secure.TestKeyHeader, secure.TestKeyProof(s.TestKeySecret, keyID))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		writeJSON(c, 502, map[string]string{"error": "gateway unreachable: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	copyProxyHeaders(c, resp)
	c.Status(resp.StatusCode)
	_, _ = io.Copy(c.Writer, resp.Body)
}

// handleUserDetail returns one user with roll-up numbers and recent activity.
func (s *Server) handleUserDetail(c *gin.Context) {
	id := c.Param("id")
	u, err := s.Store.GetUser(c.Request.Context(), id)
	if err != nil {
		writeErr(c, err)
		return
	}
	since := time.Now().UTC().Truncate(24 * time.Hour)
	sums, _ := s.Store.SummariseUsers(c.Request.Context(), since)
	sum := sums[id]

	keys, _ := s.Store.ListGatewayKeysPage(c.Request.Context(), id, 1, 50)
	recent, _ := s.Store.ListRequestsPage(c.Request.Context(), store.RequestFilter{
		UserID: id, Page: 1, PageSize: 20,
	})

	writeJSON(c, 200, map[string]any{
		"user": map[string]any{
			"id": u.ID, "email": u.Email, "role": u.Role, "status": u.Status,
			"quota_micros": u.QuotaMicros, "used_micros": u.UsedMicros,
			"rpm_limit": u.RPMLimit, "created_at": u.CreatedAt,
		},
		"summary": map[string]any{
			"key_count": sum.KeyCount, "today_requests": sum.Requests,
			"today_cost_micros": sum.CostMicros, "last_seen": sum.LastSeen,
		},
		"keys": keys,
		"requests": store.Page[requestRow]{
			Items: newRequestRows(recent.Items), Total: recent.Total,
			Page: recent.Page, PageSize: recent.PageSize,
		},
	})
}

// handlePatchGatewayKey edits an API key's name, quota, RPM, status or expiry.
func (s *Server) handlePatchGatewayKey(c *gin.Context) {
	sess := CurrentSession(c)
	var body struct {
		Name        *string `json:"name"`
		Status      *string `json:"status"`
		RPMLimit    *int    `json:"rpm_limit"`
		QuotaMicros *int64  `json:"quota_micros"`
		ExpiresAt   *string `json:"expires_at"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)).Decode(&body); err != nil {
		writeJSON(c, 400, map[string]string{"error": "invalid body"})
		return
	}
	var expires *time.Time
	if body.ExpiresAt != nil {
		if *body.ExpiresAt == "" {
			zero := time.Time{}
			expires = &zero
		} else if t, err := time.Parse(time.RFC3339, *body.ExpiresAt); err == nil {
			expires = &t
		} else {
			writeJSON(c, 400, map[string]string{"error": "expires_at must be RFC3339"})
			return
		}
	}
	id := c.Param("id")
	if err := s.Store.UpdateGatewayKeyMeta(c.Request.Context(), id,
		body.Name, body.Status, body.RPMLimit, body.QuotaMicros, expires); err != nil {
		writeErr(c, err)
		return
	}
	s.audit(c, sess, "api_key.patch", id, body)
	writeJSON(c, 200, map[string]string{"ok": "true"})
}

// rebuildRouter refreshes the in-memory routing snapshot after a config write
// and tells other instances to do the same. It must not be reached from the
// notification handler: BuildRouter is the pure half that the handler calls,
// which keeps a config event from re-publishing itself.
func (s *Server) rebuildRouter(ctx context.Context) {
	if s.Router == nil {
		return
	}
	BuildRouter(ctx, s.Store, s.Registry, s.Router)
	if s.Bus != nil {
		s.Bus.Broadcast(ctx, notify.TopicConfig, "")
	}
}

// BuildRouter rebuilds the routing snapshot from the store and the registry.
func BuildRouter(ctx context.Context, st *store.Store, reg *provider.Registry, rt *router.Router) {
	providers, err := st.ListProviders(ctx)
	if err != nil {
		return
	}
	models, err := st.ListModels(ctx, "")
	if err != nil {
		return
	}
	rt.Replace(providers, models, reg.Snapshot().Providers)
}

// ---- helpers ----

func writeJSON(c *gin.Context, status int, v any) {
	c.Header("Content-Type", "application/json")
	c.Status(status)
	_ = json.NewEncoder(c.Writer).Encode(v)
}

func writeErr(c *gin.Context, err error) {
	var ge *protocol.GatewayError
	if errors.As(err, &ge) {
		writeJSON(c, ge.HTTPStatus, map[string]string{"error": ge.Message, "code": ge.Code})
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(c, 404, map[string]string{"error": "not found"})
		return
	}
	writeJSON(c, 500, map[string]string{"error": err.Error()})
}

func (s *Server) queryInt(c *gin.Context, key string) int {
	v, _ := strconv.Atoi(c.Request.URL.Query().Get(key))
	return v
}

func (s *Server) queryInt64(c *gin.Context, key string) int64 {
	v, _ := strconv.ParseInt(c.Request.URL.Query().Get(key), 10, 64)
	return v
}

func (s *Server) queryIntPath(c *gin.Context, key string) int64 {
	v, _ := strconv.ParseInt(c.Param(key), 10, 64)
	return v
}

func i64(v int64) string { return strconv.FormatInt(v, 10) }

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

func orInt(v, d int) int {
	if v <= 0 {
		return d
	}
	return v
}

func newID(prefix string) string {
	buf := make([]byte, 9)
	_, _ = rand.Read(buf)
	return prefix + "_" + base64.RawURLEncoding.EncodeToString(buf)
}

func readAll(c *gin.Context) ([]byte, error) {
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := c.Request.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			return buf, nil
		}
		if len(buf) > 1<<20 {
			return buf, nil
		}
	}
}

// breakersFor hides breaker state from non-admins.
func breakersFor(sess *Session, b *retry.Breaker) any {
	if sess.Role != RoleAdmin {
		return []retry.BreakerInfo{}
	}
	return b.Snapshot()
}

// routingFor hides the routing table from non-admins.
func routingFor(sess *Session, rt *router.Router) any {
	if sess.Role != RoleAdmin {
		return []map[string]any{}
	}
	return rt.Describe()
}
