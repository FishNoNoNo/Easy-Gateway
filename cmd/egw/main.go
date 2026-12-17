// Command egw is the easy gateway binary: a single-process AI gateway with
// hot-pluggable JS provider adapters.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/api/admin"
	"github.com/FishNoNoNo/Easy-Gateway/internal/api/ingress"
	"github.com/FishNoNoNo/Easy-Gateway/internal/auth"
	"github.com/FishNoNoNo/Easy-Gateway/internal/billing"
	"github.com/FishNoNoNo/Easy-Gateway/internal/cache"
	"github.com/FishNoNoNo/Easy-Gateway/internal/config"
	"github.com/FishNoNoNo/Easy-Gateway/internal/engine"
	"github.com/FishNoNoNo/Easy-Gateway/internal/jobrunner"
	"github.com/FishNoNoNo/Easy-Gateway/internal/keypool"
	"github.com/FishNoNoNo/Easy-Gateway/internal/loader"
	"github.com/FishNoNoNo/Easy-Gateway/internal/logx"
	"github.com/FishNoNoNo/Easy-Gateway/internal/notify"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
	"github.com/FishNoNoNo/Easy-Gateway/internal/retry"
	"github.com/FishNoNoNo/Easy-Gateway/internal/router"
	"github.com/FishNoNoNo/Easy-Gateway/internal/secure"
	"github.com/FishNoNoNo/Easy-Gateway/internal/ssrf"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
	"github.com/FishNoNoNo/Easy-Gateway/internal/ui"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

// newUpstreamHTTPClient builds the outbound client. SSRF is checked twice — once
// against the literal URL before the call, and again in the dialer on the
// address it actually connected to. The second check is what defeats DNS
// rebinding: a name that passed the first check can still resolve to a private
// address.
func newUpstreamHTTPClient(allowPrivate bool, headerTO time.Duration) (*http.Client, *http.Transport) {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   ssrf.Control(allowPrivate),
	}
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         dialer.DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        200,
		MaxIdleConnsPerHost: 100,
		// Cap total connections per host so one upstream cannot exhaust the
		// process's sockets while another starves.
		MaxConnsPerHost:       200,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		// An upstream that accepts the connection but never answers must not park
		// a goroutine forever. This bounds only the wait for response headers;
		// streaming after the headers arrive is unaffected.
		ResponseHeaderTimeout: headerTO,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &http.Client{Transport: transport}, transport
}

func main() {
	resetAdmin := false
	for _, a := range os.Args[1:] {
		switch a {
		case "--reset-admin", "-reset-admin":
			resetAdmin = true
		case "--help", "-h", "-help":
			printUsage()
			return
		default:
			fmt.Fprintf(os.Stderr, "egw: unknown argument %q (try --help)\n", a)
			os.Exit(2)
		}
	}
	if err := run(resetAdmin); err != nil {
		fmt.Fprintf(os.Stderr, "egw: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`easy gateway

Usage:
  egw                    start the gateway
  egw --reset-admin      set a new password for admin@localhost and exit
                         (uses EG_ADMIN_BOOTSTRAP_PASSWORD, or generates one)
  egw --help             show this message

Configuration is read from the environment, optionally seeded by .env.
Set EG_ENV_FILE to use a different file.
`)
}

func run(resetAdmin bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := logx.Setup(cfg.LogLevel)
	log.Info("starting easy gateway", "listen", cfg.Listen, "providers", cfg.ProvidersDir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, store.Config{Driver: cfg.DBDriver, DSN: cfg.DBDSN, Log: log})
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer st.Close()

	box, err := secure.NewBox(cfg.MasterKey)
	if err != nil {
		return err
	}

	// --reset-admin only touches the admin account and exits.
	if resetAdmin {
		return resetAdminPassword(ctx, st, cfg)
	}

	if err := ensureBootstrapAdmin(ctx, st, box, cfg, log); err != nil {
		return err
	}

	// HTTP client: one shared transport. SSRF is checked twice — once against the
	// literal URL before the call, and again in the dialer on the address it
	// actually connected to (see newUpstreamHTTPClient).
	hc, transport := newUpstreamHTTPClient(cfg.AllowPrivateUpstream, cfg.UpstreamTimeout)
	instanceID := newInstanceID()

	registry := provider.NewRegistry()
	rt := router.New()
	bus := notify.New(instanceID, log)
	keys := keypool.New(st, box, keypool.Config{
		InstanceID: instanceID, Log: log, LeaseTTL: cfg.UpstreamTimeout + 30*time.Second,
		Bus: bus, LocalLease: cfg.KeyLeaseLocal,
	})
	breaker := retry.NewBreaker(retry.DefaultBreakerConfig())
	bill, err := billing.NewService(st, log, "billing.wal")
	if err != nil {
		return err
	}
	defer bill.WAL().Close()
	applier := auth.New(st, box, hc, slogAdapter{log})

	ld := loader.New(loader.Config{
		Dir: cfg.ProvidersDir, Registry: registry, Store: st, Log: log,
		PoolSize: cfg.JSPoolSize, HookTimeout: cfg.JSHookTimeout, StreamEvent: cfg.JSStreamEventT,
		InstanceID: instanceID, MaxFileSize: 256 << 10,
		// Adapter files are local: rebuild the router here, do not broadcast.
		OnReload: func() { admin.BuildRouter(ctx, st, registry, rt) },
	})
	if err := ld.LoadAll(ctx); err != nil {
		return fmt.Errorf("load adapters: %w", err)
	}
	if err := keys.Reload(ctx, ""); err != nil {
		return fmt.Errorf("load provider keys: %w", err)
	}
	admin.BuildRouter(ctx, st, registry, rt)

	runner := jobrunner.New(jobrunner.Config{
		Store: st, Registry: registry, Keys: keys, Breaker: breaker,
		Billing: bill, Auth: applier, HTTP: hc, Log: log, InstanceID: instanceID,
		Workers: cfg.JobWorkers, AllowPrivate: cfg.AllowPrivateUpstream,
		CallbackBase:  callbackBase(cfg),
		WebhookSecret: secure.NewHMAC(cfg.MasterKey),
	})

	eng := engine.New(engine.Config{
		Registry: registry, Router: rt, Keys: keys, Breaker: breaker,
		Billing: bill, Store: st, Auth: applier, HTTP: hc, Log: log,
		InstanceID: instanceID, MaxAttempts: cfg.MaxAttempts,
		UpstreamTO: cfg.UpstreamTimeout, StreamIdle: cfg.StreamIdle, ClientTO: cfg.ClientDeadline,
		Heartbeat: cfg.HeartbeatInterval, AllowPrivate: cfg.AllowPrivateUpstream,
	})

	// Background workers.
	go ld.Watch(ctx)
	go bill.RunReplayer(ctx, time.Minute)
	go runner.Run(ctx)
	go periodic(ctx, 10*time.Minute, func() {
		_ = st.DropExpiredPartitions(ctx, cfg.RetentionDays)
		_, _ = st.ExpireStaleJobs(ctx, 2*time.Hour)
		_, _ = st.CleanupExpiredIdempotency(ctx)
	})
	// Change hints: local subscribers always run; the transport decides whether
	// peers hear about it (Redis if configured, else PostgreSQL, else polling).
	bus.Subscribe(notify.TopicKeyState, func(payload string) {
		keys.OnKeyStateNotification(ctx, payload)
	})
	bus.Subscribe(notify.TopicConfig, func(string) {
		// Peer-only path: reload this instance from the store. BuildRouter is the
		// pure rebuild; rebuildRouter would broadcast again.
		_ = keys.Reload(ctx, "")
		admin.BuildRouter(ctx, st, registry, rt)
	})
	cleanupNotify := setupNotifyTransport(cfg, bus, log)
	defer cleanupNotify()
	go bus.Run(ctx)

	// One gin engine serves the client API, the admin API, health and the SPA.
	r := gin.New()
	r.Use(gin.Recovery(), requestLogger(log))

	ingressSrv := &ingress.Server{
		Engine: eng, Runner: runner, Router: rt, Registry: registry,
		Store: st, Keys: keys, Log: log, Pepper: cfg.GatewayKeyPepper,
		TestKeySecret: secure.TestKeySecret(cfg.MasterKey),
		Limits:        ingress.Limits{JSON: cfg.BodyLimitJSON, Multipart: cfg.BodyLimitMultipart},
	}
	ingressSrv.Routes(r)

	// Admin access tokens are signed with a key derived from the master key, so
	// rotating the master key also invalidates existing admin sessions.
	tokenSecret := make([]byte, 32)
	mac := hmac.New(sha256.New, cfg.MasterKey)
	mac.Write([]byte("easy-gateway/admin-access-token"))
	copy(tokenSecret, mac.Sum(nil))

	adminSrv := &admin.Server{
		Store: st, Registry: registry, Router: rt, Loader: ld, Keys: keys,
		Breaker: breaker, Billing: bill, Box: box, Log: log, Bus: bus,
		Pepper:        cfg.GatewayKeyPepper,
		TestKeySecret: secure.TestKeySecret(cfg.MasterKey),
		SelfURL:       selfURL(cfg),
		Tokens:        admin.DefaultTokenConfig(tokenSecret),
	}
	statsCache, closeStatsCache := setupStatsCache(cfg, log)
	defer closeStatsCache()
	adminSrv.StatsCache = statsCache
	adminSrv.StatsCacheTTL = cfg.StatsCacheTTL
	adminSrv.Routes(r)

	r.GET("/healthz", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})
	r.GET("/readyz", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := st.Ping(ctx); err != nil {
			c.String(http.StatusServiceUnavailable, "db unavailable")
			return
		}
		c.String(http.StatusOK, "ready")
	})
	r.GET("/metrics", gin.WrapH(metricsHandler(registry, keys)))

	// The SPA owns the root path; its API lives under /api. gin cannot register
	// a catch-all alongside the concrete /api and /v1 prefixes, so the UI gets a
	// fixed set of routes plus a no-route fallback for client-side routing.
	uiHandler := gin.WrapH(ui.Handler())
	r.GET("/", uiHandler)
	r.GET("/favicon.svg", uiHandler)
	r.GET("/assets/*filepath", uiHandler)
	r.NoRoute(func(c *gin.Context) {
		// Only page navigations fall through to the SPA; unknown API paths must
		// stay machine-readable JSON instead of returning index.html.
		if apiPath(c.Request.URL.Path) || !isPageRequest(c.Request) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
			return
		}
		uiHandler(c)
	})

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	adminBind := cfg.AdminListen
	if adminBind == "" {
		adminBind = cfg.Listen // single-port default
	}

	errc := make(chan error, 2)
	go func() {
		log.Info("ingress listening", "addr", cfg.Listen)
		errc <- srv.ListenAndServe()
	}()
	var adminHTTP *http.Server
	if adminBind != cfg.Listen {
		if !cfg.AdminPublic && !isLoopback(adminBind) {
			log.Warn("admin bound to a non-loopback address", "addr", adminBind)
		}
		adminHTTP = &http.Server{
			Addr: adminBind, Handler: r,
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() {
			log.Info("admin listening", "addr", adminBind)
			errc <- adminHTTP.ListenAndServe()
		}()
	}

	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	if adminHTTP != nil {
		_ = adminHTTP.Shutdown(shutdownCtx)
	}
	transport.CloseIdleConnections()
	log.Info("stopped")
	return nil
}

// setupNotifyTransport installs the cross-instance transport chosen by
// configuration and returns its cleanup. Every transport is optional: if one
// cannot be built the bus keeps working locally and falls back to polling,
// which is correct, only slower to converge.
func setupNotifyTransport(cfg config.Config, bus *notify.Bus, log *slog.Logger) (cleanup func()) {
	switch choice := cfg.NotifyChoice(); choice {
	case "off":
		log.Info("change notifications: local only", "backend", "off")
	case "redis":
		rt, err := notify.NewRedis(cfg.RedisURL, log)
		if err != nil {
			log.Warn("redis notification transport unavailable; falling back to polling",
				"err", err)
			bus.SetTransport(&notify.PollTransport{Interval: cfg.NotifyPollInterval})
			return func() {}
		}
		bus.SetTransport(rt)
		log.Info("change notifications: redis pub/sub")
		return func() { _ = rt.Close() }
	case "postgres":
		pt := notify.NewPostgres(cfg.DBDSN, log)
		bus.SetTransport(pt)
		log.Info("change notifications: postgres listen/notify")
		return func() { _ = pt.Close() }
	default:
		bus.SetTransport(&notify.PollTransport{Interval: cfg.NotifyPollInterval})
		log.Info("change notifications: polling",
			"interval", cfg.NotifyPollInterval.String())
	}
	return func() {}
}

// setupStatsCache builds the overview aggregate cache. A TTL of zero disables
// it (every request aggregates fresh). When a TTL is set it prefers the Redis
// configured for notifications, so every instance shares one cached copy, and
// falls back to per-process memory when Redis is absent or unreachable.
func setupStatsCache(cfg config.Config, log *slog.Logger) (cache.Cache, func()) {
	if cfg.StatsCacheTTL <= 0 {
		return nil, func() {}
	}
	if cfg.RedisURL != "" {
		r, err := cache.NewRedis(cfg.RedisURL, log)
		if err == nil {
			log.Info("stats cache: redis", "ttl", cfg.StatsCacheTTL.String())
			return r, func() { _ = r.Close() }
		}
		log.Warn("stats cache: redis unavailable; using process memory", "err", err)
	}
	log.Info("stats cache: process memory", "ttl", cfg.StatsCacheTTL.String())
	return cache.NewMemory(64), func() {}
}

// ensureBootstrapAdmin creates admin@localhost when no user exists yet.
func ensureBootstrapAdmin(ctx context.Context, st *store.Store, box *secure.Box, cfg config.Config, log *slog.Logger) error {
	users, err := st.ListUsers(ctx)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		return nil
	}
	password := cfg.AdminBootstrap
	generated := false
	if password == "" {
		password = secure.RandomPassword()
		generated = true
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	u := &store.User{
		ID: "usr_admin", Email: "admin@localhost", PasswordHash: string(hash),
		Role: "admin", Status: "active", QuotaMicros: 1 << 50,
	}
	if err := st.CreateUser(ctx, u); err != nil {
		return err
	}
	if _, err := admin.EnsureTestKey(ctx, st, box, cfg.GatewayKeyPepper, u.ID); err != nil {
		log.Warn("create bootstrap admin test key", "err", err)
	}
	if generated {
		// stderr, not the structured logger: the logger redacts fields whose key
		// contains "password", which would hide the one-time password.
		fmt.Fprintf(os.Stderr,
			"\n  easy gateway admin created\n"+
				"  email:    %s\n"+
				"  password: %s\n"+
				"  (shown once; change it after logging in, or set\n"+
				"   EG_ADMIN_BOOTSTRAP_PASSWORD before the first start)\n\n",
			u.Email, password)
		log.Warn("bootstrap admin created; the plaintext password is on stderr", "email", u.Email)
	} else {
		log.Info("bootstrap admin created from EG_ADMIN_BOOTSTRAP_PASSWORD", "email", u.Email)
	}
	return nil
}

// resetAdminPassword sets a new password for admin@localhost.
func resetAdminPassword(ctx context.Context, st *store.Store, cfg config.Config) error {
	u, err := st.GetUserByEmail(ctx, "admin@localhost")
	if err != nil {
		return fmt.Errorf("admin@localhost not found: %w", err)
	}
	password := cfg.AdminBootstrap
	if password == "" {
		password = secure.RandomPassword()
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := st.SetUserPassword(ctx, u.ID, string(hash)); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "\n  admin password reset\n  email:    %s\n  password: %s\n\n", u.Email, password)
	return nil
}

func periodic(ctx context.Context, d time.Duration, fn func()) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn()
		}
	}
}

// requestLogger records one line per request with status and latency.
func requestLogger(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		log.Info("request",
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"ms", time.Since(start).Milliseconds(),
		)
	}
}

func metricsHandler(reg *provider.Registry, keys *keypool.Selector) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte("easy_gateway_providers_loaded " + itoa(countProviders(reg)) + "\n"))
	}
}

func countProviders(reg *provider.Registry) int { return len(reg.Snapshot().Providers) }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := make([]byte, 0, 10)
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func newInstanceID() string {
	host, _ := os.Hostname()
	return host + "-" + fmt.Sprint(os.Getpid())
}

func callbackBase(cfg config.Config) string {
	if base := os.Getenv("EG_CALLBACK_BASE"); base != "" {
		return base
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// selfURL is the base URL the admin playground uses for its own /v1 calls.
//
// It deliberately does not use the inbound Host header: behind a TLS edge that
// host only serves https, and its http listener answers with a 301 to https,
// which the client replays as a GET and the request dies on a 404. The
// playground must talk to this process directly, so it is the listen address,
// with a wildcard bind mapped to loopback.
func selfURL(cfg config.Config) string {
	if base := os.Getenv("EG_SELF_URL"); base != "" {
		return base
	}
	return callbackBase(cfg)
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// apiPath reports whether p belongs to a machine-facing API surface. Those
// paths must answer JSON 404s, never the SPA document.
func apiPath(p string) bool {
	if p == "/api" || strings.HasPrefix(p, "/api/") ||
		p == "/v1" || strings.HasPrefix(p, "/v1/") ||
		p == "/v1beta" || strings.HasPrefix(p, "/v1beta/") {
		return true
	}
	for _, root := range []string{"/healthz", "/readyz", "/metrics"} {
		if p == root || strings.HasPrefix(p, root+"/") {
			return true
		}
	}
	return false
}

// isPageRequest reports whether the browser is navigating to a page rather than
// fetching a subresource. Only the former gets the SPA fallback; a missing .js
// or .css file must 404 instead of silently returning HTML.
func isPageRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		return false
	}
	// A trailing path segment with an extension is a static asset.
	last := r.URL.Path
	if i := strings.LastIndex(last, "/"); i >= 0 {
		last = last[i+1:]
	}
	return !strings.Contains(last, ".")
}

// slogAdapter adapts *slog.Logger to auth.Logger.
type slogAdapter struct{ l *slog.Logger }

func (s slogAdapter) Warn(msg string, args ...any)  { s.l.Warn(msg, args...) }
func (s slogAdapter) Error(msg string, args ...any) { s.l.Error(msg, args...) }
