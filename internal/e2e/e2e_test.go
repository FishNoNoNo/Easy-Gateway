package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/gin-gonic/gin"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/api/admin"
	"github.com/easy-gateway/easy-gateway/internal/api/ingress"
	"github.com/easy-gateway/easy-gateway/internal/auth"
	"github.com/easy-gateway/easy-gateway/internal/billing"
	"github.com/easy-gateway/easy-gateway/internal/engine"
	"github.com/easy-gateway/easy-gateway/internal/jobrunner"
	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/loader"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/retry"
	"github.com/easy-gateway/easy-gateway/internal/router"
	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
	"golang.org/x/crypto/bcrypt"
)

// TestMain provisions a database for the whole package.
//
// It uses SQLite by default; set EG_TEST_DRIVER together with EG_TEST_DSN to
// run against PostgreSQL or MySQL as well.
var (
	testDriver string
	testDSN    string
	testBox    *secure.Box
	testMaster []byte
)

func TestMain(m *testing.M) {
	testDriver = os.Getenv("EG_TEST_DRIVER")
	testDSN = os.Getenv("EG_TEST_DSN")
	if testDSN == "" {
		testDriver = string(store.SQLite)
		dir, err := os.MkdirTemp("", "egw-e2e-*")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		testDSN = filepath.Join(dir, "e2e.db")
		defer os.RemoveAll(dir)
	}
	testMaster = make([]byte, 32)
	_, _ = rand.Read(testMaster)
	testBox, _ = secure.NewBox(testMaster)
	os.Exit(m.Run())
}

func slogDiscard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// harness is a fully wired gateway the test can drive over HTTP.
type harness struct {
	srv       *httptest.Server
	store     *store.Store
	keys      *keypool.Selector
	breaker   *retry.Breaker
	bill      *billing.Service
	providers *provider.Registry
	router    *router.Router
	pepper    string
	gatewayKey string
	userID    string
	// providerIDs maps an adapter id ("z") to the provider row this harness
	// created, which is unique per test on a shared database.
	providerIDs map[string]string
}

func newHarness(t *testing.T, adapters map[string]string, upstreamURL string) *harness {
	t.Helper()
	ctx := context.Background()
	log := slogDiscard()
	dsn := testDSN
	driver := testDriver
	if os.Getenv("EG_TEST_DSN") == "" {
		// Each test gets its own SQLite file: concurrent writers to one SQLite
		// database serialise badly, and isolation makes failures readable.
		dsn = filepath.Join(t.TempDir(), "e2e.db")
	}
	st, err := store.Open(ctx, store.Config{Driver: driver, DSN: dsn, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	dir := t.TempDir()
	for id, src := range adapters {
		if err := os.WriteFile(filepath.Join(dir, id+".js"), []byte(strings.ReplaceAll(src, "{{UPSTREAM}}", upstreamURL)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := provider.NewRegistry()
	ld := loader.New(loader.Config{Dir: dir, Registry: reg, Store: st, Log: log, PoolSize: 2})
	if err := ld.LoadAll(ctx); err != nil {
		t.Fatal(err)
	}

	// The loader only records plugins. A provider instance must be created for
	// each adapter before it can serve traffic.
	//
	// On a shared database (EG_TEST_DSN) every test would insert the same
	// provider id and collide, so each harness gets its own provider row and
	// removes it again when the test ends.
	adapterProviders := make(map[string]string, len(adapters))
	for id := range adapters {
		pid := id + "-" + randHex(6)
		adapterProviders[id] = pid
		p := &store.Provider{
			ID: pid, DisplayName: id, PluginID: id, Enabled: true,
			Weight: 100, Priority: 0, ConfigJSON: []byte("{}"),
		}
		if err := st.CreateProvider(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.DeleteProvider(context.Background(), pid) })
		lp, ok := reg.Get(id)
		if !ok {
			t.Fatalf("plugin %s not loaded", id)
		}
		for _, m := range lp.Spec.Models {
			e, _ := json.Marshal(m.Endpoints)
			c, _ := json.Marshal(m.Caps)
			pr, _ := json.Marshal(m.Pricing)
			raw, _ := json.Marshal(m)
			// The harness mirrors what the admin API does: models are added
			// explicitly, never materialised from the adapter automatically.
			if _, err := st.AddProviderModel(ctx, pid, store.DeclaredModel{
				ID: m.ID, UpstreamID: m.UpstreamName(), Kind: string(m.Kind),
				Endpoints: e, Caps: c, Pricing: pr, Raw: raw,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	rt := router.New()
	admin.BuildRouter(ctx, st, reg, rt)

	// A deterministic master key per test run keeps encryption consistent.
	if _, err := secure.NewBox(testMaster); err != nil {
		t.Fatal(err)
	}
	keys := keypool.New(st, testBox, keypool.Config{InstanceID: "e2e", Log: log})
	bill, err := billing.NewService(st, log, filepath.Join(t.TempDir(), "wal"))
	if err != nil {
		t.Fatal(err)
	}
	hc := &http.Client{Timeout: 10 * time.Second}
	applier := auth.New(st, testBox, hc, discardLogger{})
	// One breaker shared by the engine and the runner: the harness drives it
	// directly when a test needs a half-open circuit.
	breaker := retry.NewBreaker(retry.DefaultBreakerConfig())
	// The callback base is fixed before the server URL exists; the handler only
	// uses the path, so a placeholder host is enough.
	callbackBase := "http://gateway.test"
	runner := jobrunner.New(jobrunner.Config{
		Store: st, Registry: reg, Keys: keys, Breaker: breaker,
		Billing: bill, Auth: applier, HTTP: hc, Log: log, InstanceID: "e2e", Workers: 1,
		AllowPrivate: true, CallbackBase: callbackBase,
		WebhookSecret: secure.NewHMAC(testMaster),
	})
	eng := engine.New(engine.Config{
		Registry: reg, Router: rt, Keys: keys, Breaker: breaker,
		Billing: bill, Store: st, Auth: applier, HTTP: hc, Log: log,
		InstanceID: "e2e", MaxAttempts: 3, UpstreamTO: 5 * time.Second, ClientTO: 10 * time.Second,
		AllowPrivate: true,
	})
	go runner.Run(context.Background())
	isrv := &ingress.Server{
		Engine: eng, Runner: runner, Router: rt, Registry: reg, Store: st, Keys: keys,
		Log: log, Pepper: "e2e-pepper",
		Limits: ingress.Limits{JSON: 4 << 20, Multipart: 8 << 20},
	}
	mux := gin.New()
	isrv.Routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// Seed a user, a gateway key, and upstream keys for every provider.
	userID := "u-" + randHex(6)
	hash, _ := bcryptHash("pw")
	if err := st.CreateUser(ctx, &store.User{
		ID: userID, Email: userID + "@example.com", PasswordHash: hash,
		Role: "user", Status: "active", QuotaMicros: 10_000_000,
	}); err != nil {
		t.Fatal(err)
	}
	minted, err := secure.MintGatewayKey("e2e-pepper")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateGatewayKey(ctx, &store.GatewayKey{
		ID: "gk-" + randHex(6), UserID: userID, Name: "e2e",
		KeyPrefix: minted.Prefix, KeyHash: minted.Hash, Status: "active",
		QuotaMicros: 10_000_000,
	}); err != nil {
		t.Fatal(err)
	}
	for id, pid := range adapterProviders {
		enc, err := testBox.EncryptString("sk-upstream")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.CreateProviderKey(ctx, &store.ProviderKey{
			ID: "pk-" + id + "-" + randHex(4), ProviderID: pid, Label: "test",
			SecretEnc: enc, Weight: 100, Status: "active",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := keys.Reload(ctx, ""); err != nil {
		t.Fatal(err)
	}

	return &harness{
		srv: srv, store: st, keys: keys, bill: bill, breaker: breaker,
		providers: reg, router: rt,
		pepper: "e2e-pepper", gatewayKey: minted.Plaintext, userID: userID,
		providerIDs: adapterProviders,
	}
}

func (h *harness) post(t *testing.T, path, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest("POST", h.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.gatewayKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (h *harness) get(t *testing.T, path string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest("GET", h.srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.gatewayKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (h *harness) usedMicros(t *testing.T) int64 {
	t.Helper()
	u, err := h.store.GetUser(context.Background(), h.userID)
	if err != nil {
		t.Fatal(err)
	}
	return u.UsedMicros
}

func (h *harness) requestRows(t *testing.T) []*store.Request {
	t.Helper()
	rows, err := h.store.ListRequests(context.Background(), store.RequestFilter{PageSize: 50, UserID: h.userID})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// --- tests ---

const zeroJSAdapter = `defineProvider({
  apiVersion: 1, id: 'z', name: 'Z', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'chat-z', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
    pricing: { inputPerMTok: 3, outputPerMTok: 15 }
  }]
})`

func TestEndToEndChatAndBilling(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-upstream" {
			t.Errorf("upstream auth %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"c1","object":"chat.completion","model":"chat-z",
			"choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1000,"completion_tokens":500,"prompt_tokens_details":{"cached_tokens":200}}
		}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"z": zeroJSAdapter}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"chat-z","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"hello"`) {
		t.Fatalf("body %s", body)
	}

	// Pricing: normal input 800*3 + cached 200*0 (no cached price) + output 500*15.
	want := int64(800*3 + 500*15)
	if got := h.usedMicros(t); got != want {
		t.Fatalf("used micros %d want %d", got, want)
	}

	rows := h.requestRows(t)
	if len(rows) != 1 {
		t.Fatalf("expected 1 request row, got %d", len(rows))
	}
	row := rows[0]
	if row.Status != "success" || row.BillingState != "settled" {
		t.Fatalf("row state: %+v", row)
	}
	if row.InputTokens != 1000 || row.OutputTokens != 500 || row.CachedTokens != 200 {
		t.Fatalf("usage: %+v", row)
	}
	if row.CostMicros != want {
		t.Fatalf("cost %d want %d", row.CostMicros, want)
	}
}

func TestEndToEndBillingCNY(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1000000,"completion_tokens":0}}`))
	}))
	defer up.Close()

	// CNY price of 7 per Mtok at 7 CNY/USD == 1 micro-USD per token.
	src := `defineProvider({
	  apiVersion: 1, id: 'z', name: 'Z', baseUrl: '{{UPSTREAM}}',
	  auth: { type: 'bearer' },
	  models: [{ id: 'chat-z', kind: 'chat',
	    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
	    pricing: { currency: 'CNY', inputPerMTok: 7 } }]
	})`
	h := newHarness(t, map[string]string{"z": src}, up.URL)
	if err := h.store.PutFXRate(context.Background(), &store.FXRate{
		Base: "USD", Quote: "CNY", Rate: 7, Source: "manual", CapturedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h.bill.InvalidatePriceCache()

	resp, body := h.post(t, "/v1/chat/completions", `{"model":"chat-z","messages":[]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	// 1,000,000 tokens * 1 micro-USD = 1,000,000 micros.
	if got := h.usedMicros(t); got != 1_000_000 {
		t.Fatalf("cny cost %d want 1000000", got)
	}
}

func TestEndToEndStreaming(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for _, f := range []string{
			`data: {"choices":[{"delta":{"content":"a"}}]}`,
			`data: {"choices":[{"delta":{"content":"b"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
			`data: [DONE]`,
		} {
			_, _ = io.WriteString(w, f+"\n\n")
			fl.Flush()
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"z": zeroJSAdapter}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions",
		`{"model":"chat-z","stream":true,"messages":[]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type %q", ct)
	}
	s := string(body)
	if !strings.Contains(s, `"content":"a"`) || !strings.Contains(s, "[DONE]") {
		t.Fatalf("stream body %s", s)
	}
}

func TestEndToEndUpstreamErrorIsRecorded(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"message":"bad request"}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"z": zeroJSAdapter}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"chat-z","messages":[]}`)
	if resp.StatusCode != 400 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 {
		t.Fatalf("rows %d", len(rows))
	}
	if rows[0].Status != "error" || rows[0].ErrorCode == "" {
		t.Fatalf("error not recorded: %+v", rows[0])
	}
	// The upstream body is kept verbatim, not just the extracted message.
	if rows[0].ErrorBody != `{"error":{"message":"bad request"}}` {
		t.Fatalf("error_body = %q", rows[0].ErrorBody)
	}
	if h.usedMicros(t) != 0 {
		t.Fatalf("failed request must not charge: %d", h.usedMicros(t))
	}
}

// TestEndToEndUnparseableUpstreamErrorKeepsBody: a shape the gateway cannot read
// still lands in the record byte for byte, and the client still gets an
// envelope rather than the upstream's page.
func TestEndToEndUnparseableUpstreamErrorKeepsBody(t *testing.T) {
	const page = `<html><head><title>502 Bad Gateway</title></head><body>nginx</body></html>`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(502)
		_, _ = w.Write([]byte(page))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"z": zeroJSAdapter}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"chat-z","messages":[]}`)
	if resp.StatusCode != 502 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "nginx") {
		t.Fatalf("upstream body leaked to the client: %s", body)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 {
		t.Fatalf("rows %d", len(rows))
	}
	if rows[0].ErrorBody != page {
		t.Fatalf("error_body = %q, want the raw upstream page", rows[0].ErrorBody)
	}
	if rows[0].ErrorMsg != "" {
		t.Fatalf("an unparseable body must not invent a message: %q", rows[0].ErrorMsg)
	}
}

// TestEndToEndBusinessErrorKeepsBody: a 200 whose body is a business failure is
// recorded with its body too; the message alone loses whatever else it carried.
func TestEndToEndBusinessErrorKeepsBody(t *testing.T) {
	const answer = `{"code":40001,"msg":"content rejected","request_id":"r-9"}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(answer))
	}))
	defer up.Close()

	src := `defineProvider({
	  apiVersion: 1, id: 'z', name: 'Z', baseUrl: '{{UPSTREAM}}',
	  auth: { type: 'bearer' },
	  models: [{ id: 'chat-z', kind: 'chat',
	    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
	    pricing: { perRequest: 1 },
	    businessError: { codePath: 'code', messagePath: 'msg', okValues: [0] } }]
	})`
	h := newHarness(t, map[string]string{"z": src}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"chat-z","messages":[]}`)
	if resp.StatusCode != 502 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	rows := h.requestRows(t)
	if len(rows) != 1 || rows[0].ErrorCode != "business_error" {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].ErrorBody != answer {
		t.Fatalf("error_body = %q", rows[0].ErrorBody)
	}
}

func TestEndToEndHookAdapter(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		// The adapter must have renamed max_tokens -> max_completion_tokens.
		if _, ok := body["max_completion_tokens"]; !ok {
			t.Errorf("hook not applied upstream: %v", body)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer up.Close()

	src := `defineProvider({
	  apiVersion: 1, id: 'z', name: 'Z', baseUrl: '{{UPSTREAM}}',
	  auth: { type: 'bearer' },
	  models: [{ id: 'chat-z', kind: 'chat',
	    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
	    pricing: { perRequest: 1 } }],
	  hooks: ['beforeRequestUpstream'],
	  beforeRequestUpstream(ctx) {
	    const b = ctx.request.body
	    if (b.max_tokens != null) { b.max_completion_tokens = b.max_tokens; delete b.max_tokens }
	  }
	})`
	h := newHarness(t, map[string]string{"z": src}, up.URL)
	resp, body := h.post(t, "/v1/chat/completions", `{"model":"chat-z","max_tokens":32,"messages":[]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	// perRequest: 1 means 1 USD per request = 1,000,000 micro-USD.
	if got := h.usedMicros(t); got != 1_000_000 {
		t.Fatalf("perRequest cost %d", got)
	}
}

// --- helpers ---

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)[:n]
}

func bcryptHash(pw string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	return string(b), err
}

type discardLogger struct{}

func (discardLogger) Warn(string, ...any)  {}
func (discardLogger) Error(string, ...any) {}

func TestEndToEndPriceOverrideBeatsDeclaration(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1000000,"completion_tokens":0}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"z": zeroJSAdapter}, up.URL)
	// The adapter declares 3 USD/Mtok (3 micro-USD/token). Override to 10,
	// keyed by the provider/model pair.
	if err := h.store.PutPriceOverride(context.Background(), &store.PriceOverride{
		ProviderID: h.providerIDs["z"], ModelID: "chat-z",
		Pricing: []byte(`{"inputPerMTok":10}`), UpdatedBy: "e2e",
	}); err != nil {
		t.Fatal(err)
	}
	h.bill.InvalidatePriceCache()

	resp, body := h.post(t, "/v1/chat/completions", `{"model":"chat-z","messages":[]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	// 1M tokens * 10 micro-USD = 10,000,000.
	if got := h.usedMicros(t); got != 10_000_000 {
		t.Fatalf("override cost %d want 10000000", got)
	}
}
