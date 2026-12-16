package engine

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/auth"
	"github.com/FishNoNoNo/Easy-Gateway/internal/jsengine"
	"github.com/FishNoNoNo/Easy-Gateway/internal/keypool"
	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
	"github.com/FishNoNoNo/Easy-Gateway/internal/retry"
	"github.com/FishNoNoNo/Easy-Gateway/internal/router"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// testAuth builds an applier with no store, enough for declarative auth.
func testAuth() *auth.Applier { return auth.New(nil, nil, nil, nil) }

// buildProvider compiles a JS adapter source and wraps it in a LoadedProvider.
func buildProvider(t *testing.T, id, src string, withPool bool) *provider.LoadedProvider {
	t.Helper()
	cs, problems, err := jsengine.Compile(id, id+".js", src, 256<<10)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if len(problems) > 0 {
		t.Fatalf("hooks: %v", problems)
	}
	spec, verrs := provider.ParseSpec(cs.SpecJSON)
	if len(verrs) > 0 {
		t.Fatalf("spec: %v", verrs)
	}
	lp := &provider.LoadedProvider{Spec: spec, HasHooks: cs.AnyHooks()}
	if withPool && cs.AnyHooks() {
		cfg := jsengine.DefaultConfig(2)
		cfg.Log = testLogger()
		pool, err := jsengine.NewPool(id, id+".js", cfg, src, cs)
		if err != nil {
			t.Fatalf("pool: %v", err)
		}
		t.Cleanup(pool.Close)
		lp.Pool = pool
	}
	return lp
}

// setup builds an Engine wired to the given providers. Each provider gets one
// enabled model per ModelSpec, mirroring what the loader writes to the DB.
func setup(t *testing.T, providers map[string]*provider.LoadedProvider) *Engine {
	t.Helper()
	reg := provider.NewRegistry()
	reg.Replace(&provider.Snapshot{Version: 1, Providers: providers})

	provRows := make([]*store.Provider, 0, len(providers))
	modelRows := make([]*store.Model, 0, len(providers))
	for id, lp := range providers {
		// The map key is the plugin id; one provider instance references it.
		provRows = append(provRows, &store.Provider{
			ID: id, DisplayName: id, PluginID: id, Enabled: true, Weight: 100, Priority: 0,
		})
		for _, m := range lp.Spec.Models {
			modelRows = append(modelRows, &store.Model{
				ProviderID: id, ID: m.ID, Kind: string(m.Kind), Enabled: true,
			})
		}
	}
	rt := router.New()
	rt.Replace(provRows, modelRows, providers)

	all := map[string][]*keypool.Key{}
	for id := range providers {
		all[id] = []*keypool.Key{{ID: id + "-k", ProviderID: id, Secret: "sk-test", Weight: 100, Status: "active"}}
	}
	return New(Config{
		Registry: reg, Router: rt, Keys: keypool.NewStatic(all),
		Breaker: retry.NewBreaker(retry.DefaultBreakerConfig()),
		Log:     testLogger(), InstanceID: "test", MaxAttempts: 3,
		UpstreamTO: 5 * time.Second, ClientTO: 10 * time.Second,
		AllowPrivate: true, // tests run against httptest servers on loopback
	})
}

func zeroJSSrc(baseURL string) string {
	return `defineProvider({
  apiVersion: 1, id: 'z', name: 'Z', baseUrl: '` + baseURL + `',
  auth: { type: 'bearer' },
  models: [{ id: 'chat-z', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/chat/completions' }],
    pricing: { inputPerMTok: 1, outputPerMTok: 2 },
    streamUsage: true }]
})`
}

func TestDoZeroJSPassthrough(t *testing.T) {
	var gotAuth, gotModel string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"model":"chat-z"`) {
			gotModel = "chat-z"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"index":0,"message":{"content":"hi"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer up.Close()

	lp := buildProvider(t, "z", zeroJSSrc(up.URL), false)
	t.Setenv("EG_ALLOW_PRIVATE_UPSTREAM", "1")
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})
	eng.cfg.Auth = testAuth()

	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat}
	req.SetRawBody([]byte(`{"model":"whatever","messages":[{"role":"user","content":"hi"}]}`))
	res, err := eng.Do(context.Background(), Request{TraceID: "t1", Req: req})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if res.Status != 200 || len(res.Body) == 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if gotAuth != "Bearer sk-test" {
		t.Fatalf("auth not injected: %q", gotAuth)
	}
	if gotModel != "chat-z" {
		t.Fatalf("model not replaced upstream: %q", gotModel)
	}
}

func TestDoUnknownModel(t *testing.T) {
	eng := setup(t, map[string]*provider.LoadedProvider{})
	req := &protocol.CanonicalRequest{Model: "nope", Kind: protocol.KindChat}
	req.SetRawBody([]byte(`{"model":"nope"}`))
	_, err := eng.Do(context.Background(), Request{Req: req})
	if err == nil {
		t.Fatal("expected error")
	}
	ge := protocol.AsGateway(err, "x")
	if ge.Class != protocol.ClassModelNotFound {
		t.Fatalf("class %s", ge.Class)
	}
}

func TestDoKindMismatch(t *testing.T) {
	lp := buildProvider(t, "z", zeroJSSrc("https://e.com"), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})
	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindImage}
	req.SetRawBody([]byte(`{"model":"chat-z"}`))
	_, err := eng.Do(context.Background(), Request{Req: req})
	ge := protocol.AsGateway(err, "x")
	if ge.Class != protocol.ClassCapability {
		t.Fatalf("expected capability error, got %v", ge)
	}
}

func TestDoRetriesOn500(t *testing.T) {
	var hits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits < 3 {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer up.Close()

	lp := buildProvider(t, "z", zeroJSSrc(up.URL), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})
	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat}
	req.SetRawBody([]byte(`{"model":"chat-z","messages":[]}`))
	res, err := eng.Do(context.Background(), Request{Req: req})
	if err != nil {
		t.Fatalf("expected eventual success: %v", err)
	}
	if res.Status != 200 {
		t.Fatalf("status %d", res.Status)
	}
	if hits < 3 {
		t.Fatalf("expected retries, hits=%d", hits)
	}
}

func TestDoInvalidRequestNotRetried(t *testing.T) {
	var hits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"message":"bad params"}}`))
	}))
	defer up.Close()

	lp := buildProvider(t, "z", zeroJSSrc(up.URL), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})
	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat}
	req.SetRawBody([]byte(`{"model":"chat-z"}`))
	_, err := eng.Do(context.Background(), Request{Req: req})
	if err == nil {
		t.Fatal("expected error")
	}
	if hits != 1 {
		t.Fatalf("400 must not be retried, hits=%d", hits)
	}
}

// TestDoRejectedRequestDoesNotTripBreaker: a client error says nothing about
// the endpoint's health. Five of them used to open the circuit for everyone,
// which then refused every later request with "no available target".
func TestDoRejectedRequestDoesNotTripBreaker(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"message":"bad params"}}`))
	}))
	defer up.Close()

	lp := buildProvider(t, "z", zeroJSSrc(up.URL), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})
	for i := 0; i < 10; i++ {
		req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat}
		req.SetRawBody([]byte(`{"model":"chat-z"}`))
		_, _ = eng.Do(context.Background(), Request{Req: req})
	}
	if state, _ := eng.cfg.Breaker.State("z", "chat-z", "openai:/chat/completions"); state != retry.StateClosed {
		t.Fatalf("breaker state %s, want closed after client errors", state)
	}
}

// TestDoBreakerClosesAfterRecovery: once an endpoint recovers, the first
// successful half-open probe must close the circuit. Failures were recorded but
// successes were not, so the circuit was stuck.
func TestDoBreakerClosesAfterRecovery(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"message":"overloaded"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer up.Close()

	lp := buildProvider(t, "z", zeroJSSrc(up.URL), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})
	for i := 0; i < 5; i++ {
		req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat}
		req.SetRawBody([]byte(`{"model":"chat-z","messages":[]}`))
		_, _ = eng.Do(context.Background(), Request{Req: req})
	}
	if state, _ := eng.cfg.Breaker.State("z", "chat-z", "openai:/chat/completions"); state != retry.StateOpen {
		t.Fatalf("breaker state %s, want open after overloads", state)
	}
	// Force the circuit to half-open without waiting out OpenDuration.
	eng.cfg.Breaker.Reset("z", "chat-z", "openai:/chat/completions")
	fail.Store(false)
	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat}
	req.SetRawBody([]byte(`{"model":"chat-z","messages":[]}`))
	if _, err := eng.Do(context.Background(), Request{Req: req}); err != nil {
		t.Fatalf("recovered endpoint failed: %v", err)
	}
	if state, _ := eng.cfg.Breaker.State("z", "chat-z", "openai:/chat/completions"); state != retry.StateClosed {
		t.Fatalf("breaker state %s, want closed after a success", state)
	}
}

func TestDoHookRewritesRequest(t *testing.T) {
	var gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer up.Close()

	src := `defineProvider({
  apiVersion: 1, id: 'h', name: 'H', baseUrl: '` + up.URL + `',
  auth: { type: 'bearer' },
  models: [{ id: 'chat-h', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
    pricing: { perRequest: 1 } }],
  hooks: ['beforeRequestUpstream'],
  beforeRequestUpstream(ctx) { return { path: '/rewritten' } }
})`
	lp := buildProvider(t, "h", src, true)
	eng := setup(t, map[string]*provider.LoadedProvider{"h": lp})

	req := &protocol.CanonicalRequest{Model: "chat-h", Kind: protocol.KindChat}
	req.SetRawBody([]byte(`{"model":"chat-h"}`))
	if _, err := eng.Do(context.Background(), Request{Req: req}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/rewritten" {
		t.Fatalf("hook did not rewrite path: %q", gotPath)
	}
}

func TestDoBusinessErrorDetected(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// HTTP 200 but a failure code.
		_, _ = w.Write([]byte(`{"code":40001,"message":"bad prompt"}`))
	}))
	defer up.Close()

	src := `defineProvider({
  apiVersion: 1, id: 'b', name: 'B', baseUrl: '` + up.URL + `',
  auth: { type: 'bearer' },
  models: [{ id: 'vid', kind: 'video',
    endpoints: [{ format: 'openai', path: '/v1/videos' }],
    pricing: { perSecond: 1 },
    businessError: { codePath: 'code', okValues: [0], messagePath: 'message' } }]
})`
	lp := buildProvider(t, "b", src, false)
	eng := setup(t, map[string]*provider.LoadedProvider{"b": lp})
	req := &protocol.CanonicalRequest{Model: "vid", Kind: protocol.KindVideo}
	req.SetRawBody([]byte(`{"model":"vid","prompt":"x"}`))
	_, err := eng.Do(context.Background(), Request{Req: req})
	ge := protocol.AsGateway(err, "x")
	if ge == nil || ge.Code != "business_error" {
		t.Fatalf("business error not detected: %v", err)
	}
}

func TestDoStreamPassthrough(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for _, chunk := range []string{
			`data: {"choices":[{"delta":{"content":"a"}}]}`,
			`data: {"choices":[{"delta":{"content":"b"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
			`data: [DONE]`,
		} {
			_, _ = io.WriteString(w, chunk+"\n\n")
			fl.Flush()
		}
	}))
	defer up.Close()

	lp := buildProvider(t, "z", zeroJSSrc(up.URL), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})

	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat, Stream: true}
	req.SetRawBody([]byte(`{"model":"chat-z","stream":true,"messages":[]}`))
	res, err := eng.Do(context.Background(), Request{TraceID: "s1", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if res.Stream == nil {
		t.Fatal("expected a stream")
	}
	var frames []string
	for ev := range res.Stream {
		frames = append(frames, string(ev.Data))
	}
	if len(frames) < 3 {
		t.Fatalf("frames: %v", frames)
	}
	if frames[len(frames)-1] != "[DONE]" {
		t.Fatalf("last frame %q", frames[len(frames)-1])
	}
}

func TestDoMultiEndpointFailover(t *testing.T) {
	var primary, secondary int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary":
			primary++
			w.WriteHeader(503)
		case "/secondary":
			secondary++
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	src := `defineProvider({
  apiVersion: 1, id: 'm', name: 'M', baseUrl: '` + up.URL + `',
  auth: { type: 'bearer' },
  models: [{ id: 'chat-m', kind: 'chat',
    endpoints: [
      { format: 'openai', path: '/primary' },
      { format: 'openai', path: '/secondary' }
    ],
    pricing: { perRequest: 1 } }]
})`
	lp := buildProvider(t, "m", src, false)
	eng := setup(t, map[string]*provider.LoadedProvider{"m": lp})
	req := &protocol.CanonicalRequest{Model: "chat-m", Kind: protocol.KindChat}
	req.SetRawBody([]byte(`{"model":"chat-m"}`))
	res, err := eng.Do(context.Background(), Request{Req: req})
	if err != nil {
		t.Fatalf("expected failover success: %v", err)
	}
	if res.Status != 200 || secondary == 0 {
		t.Fatalf("primary=%d secondary=%d", primary, secondary)
	}
}

func TestDisableRetryStopsAtFirstFailure(t *testing.T) {
	var hits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(503)
	}))
	defer up.Close()

	lp := buildProvider(t, "z", zeroJSSrc(up.URL), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})
	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat}
	req.SetRawBody([]byte(`{"model":"chat-z"}`))
	_, _ = eng.Do(context.Background(), Request{Req: req, DisableRetry: true})
	if hits != 1 {
		t.Fatalf("X-EG-Retry: false must allow exactly one attempt, got %d", hits)
	}
}

// TestStreamPersistsUsageAndTTFB guards the bug where a streamed request wrote
// its row before any token arrived, leaving TTFB and cost at zero forever.
func TestStreamPersistsUsageAndTTFB(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// streamUsage: true must reach the upstream as stream_options.include_usage,
		// otherwise an OpenAI-shaped upstream sends no usage frame at all.
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"include_usage":true`) {
			t.Errorf("stream_options.include_usage not injected: %s", body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"a"}}]}`+"\n\n")
		fl.Flush()
		time.Sleep(10 * time.Millisecond)
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"b"}}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`+"\n\n")
		fl.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	defer up.Close()

	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "stream.db"),
		Log:    testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	lp := buildProvider(t, "z", zeroJSSrc(up.URL), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})
	// Wire a real store so finalize persists.
	eng.cfg.Store = st
	eng.cfg.Billing = nil

	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat, Stream: true}
	req.SetRawBody([]byte(`{"model":"chat-z","stream":true,"messages":[]}`))
	res, err := eng.Do(context.Background(), Request{TraceID: "stream-persist", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	for range res.Stream {
	}

	// The row is written after the channel closes, so the client can see EOF
	// without waiting for the database. Poll briefly for the write.
	row := waitRequestRow(t, st, "stream-persist")
	if row.InputTokens != 11 || row.OutputTokens != 7 {
		t.Fatalf("stream usage not persisted: in=%d out=%d", row.InputTokens, row.OutputTokens)
	}
	// TTFB is measured in whole milliseconds from the request start. On a
	// loopback upstream the whole exchange can finish inside one millisecond, so
	// zero is a legitimate value here; TestStreamTTFBReflectsUpstreamDelay pins
	// the measurement itself against a delayed upstream.
	if row.TTFBMs < 0 {
		t.Fatalf("TTFB must not be negative: %d", row.TTFBMs)
	}
	if row.Status != "success" {
		t.Fatalf("status %q", row.Status)
	}
}

// waitRequestRow polls until the async stream bookkeeping has landed.
func waitRequestRow(t *testing.T, st *store.Store, traceID string) *store.Request {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := st.ListRequests(context.Background(), store.RequestFilter{TraceID: traceID, PageSize: 10})
		if err == nil && len(rows) == 1 {
			return rows[0]
		}
		if err == nil && len(rows) > 1 {
			t.Fatalf("expected one row, got %d", len(rows))
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("row %s not persisted", traceID)
	return nil
}

// TestStreamTTFBReflectsUpstreamDelay pins the metric to the real start of the
// request. A timer begun after the response headers arrive always reads zero,
// because the first frame is normally already buffered by then.
func TestStreamTTFBReflectsUpstreamDelay(t *testing.T) {
	const delay = 40 * time.Millisecond
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		time.Sleep(delay) // headers go out with the first frame
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"a"}}]}`+"\n\n")
		fl.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	defer up.Close()

	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "ttfb.db"), Log: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": buildProvider(t, "z", zeroJSSrc(up.URL), false)})
	eng.cfg.Store = st
	eng.cfg.Billing = nil

	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat, Stream: true}
	req.SetRawBody([]byte(`{"model":"chat-z","stream":true,"messages":[]}`))
	res, err := eng.Do(context.Background(), Request{TraceID: "ttfb", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	for range res.Stream {
	}
	row := waitRequestRow(t, st, "ttfb")
	if int64(row.TTFBMs) < int64(delay.Milliseconds()) {
		t.Fatalf("TTFB %dms should be at least the upstream's %dms", row.TTFBMs, delay.Milliseconds())
	}
}

// TestStreamClientCancelIsRecorded guards the gap where Do() skips persistence
// for a handed-off stream and the loop used to return without writing: a client
// that disconnects mid-stream left no row at all.
func TestStreamClientCancelIsRecorded(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"a"}}]}`+"\n\n")
		fl.Flush()
		<-r.Context().Done() // hold the stream open until the gateway gives up
	}))
	defer up.Close()

	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "cancel.db"), Log: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": buildProvider(t, "z", zeroJSSrc(up.URL), false)})
	eng.cfg.Store = st
	eng.cfg.Billing = nil

	ctx, cancel := context.WithCancel(context.Background())
	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat, Stream: true}
	req.SetRawBody([]byte(`{"model":"chat-z","stream":true,"messages":[]}`))
	res, err := eng.Do(ctx, Request{TraceID: "cancel", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	<-res.Stream // consume one frame, then hang up like a browser tab
	cancel()

	row := waitRequestRow(t, st, "cancel")
	if row.Status != "canceled" {
		t.Fatalf("status %q, want canceled", row.Status)
	}
	if row.ErrorCode != "client_disconnected" {
		t.Fatalf("error_code %q", row.ErrorCode)
	}
}

// TestStreamIdleTimeoutEndsStream: a generation that stops producing tokens
// must not hang the client forever. The idle timer closes the stream, records
// the interruption, and does not report success.
func TestStreamIdleTimeoutEndsStream(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"a"}}]}`+"\n\n")
		fl.Flush()
		<-release // never send another frame
	}))
	defer up.Close()
	defer close(release)

	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "idle.db"), Log: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": buildProvider(t, "z", zeroJSSrc(up.URL), false)})
	eng.cfg.Store = st
	eng.cfg.Billing = nil
	eng.cfg.StreamIdle = 40 * time.Millisecond

	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat, Stream: true}
	req.SetRawBody([]byte(`{"model":"chat-z","stream":true,"messages":[]}`))
	start := time.Now()
	res, err := eng.Do(context.Background(), Request{TraceID: "idle", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	sawError := false
	for ev := range res.Stream {
		if ev.Event == "error" {
			sawError = true
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("idle stream took %v to end", elapsed)
	}
	if !sawError {
		t.Fatal("idle stream must emit an error frame")
	}
	row := waitRequestRow(t, st, "idle")
	if row.Status != "error" || row.ErrorCode != "upstream_stream_idle" {
		t.Fatalf("status=%q code=%q", row.Status, row.ErrorCode)
	}
}

// TestNonSSEStreamAnswerIsWrapped: an upstream that ignores `stream` and
// answers with one JSON document must still produce a well-formed chunk stream
// rather than an empty one.
func TestNonSSEStreamAnswerIsWrapped(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"up",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":4,"completion_tokens":2}}`))
	}))
	defer up.Close()

	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "wrap.db"), Log: testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": buildProvider(t, "z", zeroJSSrc(up.URL), false)})
	eng.cfg.Store = st
	eng.cfg.Billing = nil

	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat, Stream: true}
	req.SetRawBody([]byte(`{"model":"chat-z","stream":true,"messages":[]}`))
	res, err := eng.Do(context.Background(), Request{TraceID: "wrap", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	var frames []string
	for ev := range res.Stream {
		frames = append(frames, string(ev.Data))
	}
	if len(frames) != 2 || frames[1] != "[DONE]" {
		t.Fatalf("frames: %v", frames)
	}
	if !strings.Contains(frames[0], `"chat.completion.chunk"`) ||
		!strings.Contains(frames[0], `"content":"hi"`) {
		t.Fatalf("chunk not rendered: %s", frames[0])
	}
	// The synthetic stream is complete, so Do persists its row and its usage.
	row := waitRequestRow(t, st, "wrap")
	if row.InputTokens != 4 || row.OutputTokens != 2 {
		t.Fatalf("usage not persisted: in=%d out=%d", row.InputTokens, row.OutputTokens)
	}
}

// TestOverlongStreamLongerThanUpstreamTimeout: a stream that keeps producing
// tokens must not be cut at UpstreamTO. The old code handed the same
// WithTimeout context to the stream loop, so anything past it died mid-answer.
func TestOverlongStreamLongerThanUpstreamTimeout(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for i := 0; i < 6; i++ {
			_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"a"}}]}`+"\n\n")
			fl.Flush()
			time.Sleep(30 * time.Millisecond)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	defer up.Close()

	eng := setup(t, map[string]*provider.LoadedProvider{"z": buildProvider(t, "z", zeroJSSrc(up.URL), false)})
	eng.cfg.UpstreamTO = 50 * time.Millisecond // shorter than the whole stream
	eng.cfg.StreamIdle = 5 * time.Second

	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat, Stream: true}
	req.SetRawBody([]byte(`{"model":"chat-z","stream":true,"messages":[]}`))
	res, err := eng.Do(context.Background(), Request{TraceID: "long", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	n, sawDone := 0, false
	for ev := range res.Stream {
		if ev.Event == "error" {
			t.Fatalf("stream failed with %s", ev.Data)
		}
		if string(ev.Data) == "[DONE]" {
			sawDone = true
		}
		n++
	}
	if !sawDone || n < 6 {
		t.Fatalf("stream truncated by the upstream timeout: %d frames, done=%v", n, sawDone)
	}
}

// TestStreamKeepAliveIsComment: while the upstream is silent the loop must emit
// a comment frame, not a data payload the client would try to parse as JSON.
func TestStreamKeepAliveIsComment(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"a"}}]}`+"\n\n")
		fl.Flush()
		time.Sleep(80 * time.Millisecond) // idle long enough for a heartbeat
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	defer up.Close()

	eng := setup(t, map[string]*provider.LoadedProvider{"z": buildProvider(t, "z", zeroJSSrc(up.URL), false)})
	eng.cfg.Heartbeat = 20 * time.Millisecond

	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat, Stream: true}
	req.SetRawBody([]byte(`{"model":"chat-z","stream":true,"messages":[]}`))
	res, err := eng.Do(context.Background(), Request{TraceID: "keepalive", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	sawComment := false
	for ev := range res.Stream {
		if ev.Comment == "ping" {
			sawComment = true
			if len(ev.Data) != 0 || ev.Event != "" {
				t.Fatalf("keep-alive carries data %q / event %q", ev.Data, ev.Event)
			}
		}
	}
	if !sawComment {
		t.Fatal("no keep-alive frame while the upstream was idle")
	}
}

// completionToChunk must keep every candidate: a completion from a request with
// n > 1 carries more than one choice, and rewriting them into a single-element
// list silently dropped all but the first.
func TestCompletionToChunkKeepsAllChoices(t *testing.T) {
	body := []byte(`{"id":"x","object":"chat.completion","model":"m","choices":[
	  {"index":0,"message":{"role":"assistant","content":"a"},"finish_reason":"stop"},
	  {"index":1,"message":{"role":"assistant","content":"b"},"finish_reason":"length"}
	],"usage":{"prompt_tokens":1,"completion_tokens":2}}`)
	out := completionToChunk(body)
	if out == nil {
		t.Fatal("completion not converted")
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["object"] != "chat.completion.chunk" {
		t.Fatalf("object %v", doc["object"])
	}
	choices := doc["choices"].([]any)
	if len(choices) != 2 {
		t.Fatalf("choices lost: %v", doc["choices"])
	}
	first := choices[0].(map[string]any)
	second := choices[1].(map[string]any)
	if first["delta"].(map[string]any)["content"] != "a" ||
		second["delta"].(map[string]any)["content"] != "b" {
		t.Fatalf("deltas: %v / %v", first["delta"], second["delta"])
	}
	if second["index"].(float64) != 1 || second["finish_reason"] != "length" {
		t.Fatalf("second choice lost its index/finish: %v", second)
	}
}

// A non-completion body is left alone for the caller to emit verbatim.
func TestCompletionToChunkIgnoresNonCompletion(t *testing.T) {
	if out := completionToChunk([]byte(`{"choices":[{"delta":{"content":"x"}}]}`)); out != nil {
		t.Fatalf("a chunk body must not be rewritten: %s", out)
	}
	if out := completionToChunk([]byte(`not json`)); out != nil {
		t.Fatalf("invalid JSON must yield nil, got %s", out)
	}
}

// A completion with no choices still has to produce one decodable chunk.
func TestCompletionToChunkEmptyChoices(t *testing.T) {
	out := completionToChunk([]byte(`{"object":"chat.completion","choices":[]}`))
	if out == nil {
		t.Fatal("empty completion must still yield a chunk")
	}
	var doc map[string]any
	_ = json.Unmarshal(out, &doc)
	if len(doc["choices"].([]any)) != 1 {
		t.Fatalf("choices %v", doc["choices"])
	}
}

// TestUpstreamErrorReleasesJSSession: an adapter with hooks but no onError
// used to leak its pool slot on every non-2xx answer. With a pool of 2, a
// handful of failures exhausted every slot and every later request failed with
// "jsengine: no runtime slot available" until the process was restarted.
func TestUpstreamErrorReleasesJSSession(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"message":"bad params"}}`))
	}))
	defer up.Close()

	src := `defineProvider({
  apiVersion: 1, id: 'h', name: 'H', baseUrl: '` + up.URL + `',
  auth: { type: 'bearer' },
  models: [{ id: 'chat-h', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
    pricing: { perRequest: 1 } }],
  hooks: ['beforeRequestUpstream'],
  beforeRequestUpstream(ctx) { return {} }
})`
	lp := buildProvider(t, "h", src, true)
	eng := setup(t, map[string]*provider.LoadedProvider{"h": lp})

	for i := 0; i < 6; i++ {
		req := &protocol.CanonicalRequest{Model: "chat-h", Kind: protocol.KindChat}
		req.SetRawBody([]byte(`{"model":"chat-h"}`))
		_, err := eng.Do(context.Background(), Request{Req: req})
		if err == nil {
			t.Fatalf("attempt %d: expected upstream error", i)
		}
		ge := protocol.AsGateway(err, "x")
		if strings.Contains(ge.Message, "no runtime slot") {
			t.Fatalf("attempt %d leaked the JS session: %v", i, ge)
		}
	}
}

// TestStreamReasoningAndCachePersisted: reasoning tokens, cache reads and cache
// writes reported on the trailing usage frame must reach the request row.
func TestStreamReasoningAndCachePersisted(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"a"}}],"usage":{"prompt_tokens":100,"completion_tokens":60,"prompt_tokens_details":{"cached_tokens":20,"cache_write_tokens":10},"completion_tokens_details":{"reasoning_tokens":15}}}`+"\n\n")
		fl.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	defer up.Close()

	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "stream-reasoning.db"),
		Log:    testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	lp := buildProvider(t, "z", zeroJSSrc(up.URL), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"z": lp})
	eng.cfg.Store = st
	eng.cfg.Billing = nil

	req := &protocol.CanonicalRequest{Model: "chat-z", Kind: protocol.KindChat, Stream: true}
	req.SetRawBody([]byte(`{"model":"chat-z","stream":true,"messages":[]}`))
	res, err := eng.Do(context.Background(), Request{TraceID: "stream-reasoning", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	for range res.Stream {
	}
	row := waitRequestRow(t, st, "stream-reasoning")
	if row.InputTokens != 100 || row.OutputTokens != 60 || row.CachedTokens != 20 ||
		row.CacheWriteTokens != 10 || row.ReasoningTokens != 15 {
		t.Fatalf("usage not persisted: %+v", row)
	}
}

// anthropicSameFormatSrc declares a single anthropic endpoint so an Anthropic
// client's request is passed through natively and its stream is tapped by the
// usage scanner rather than the converter.
func anthropicSameFormatSrc(baseURL string) string {
	return `defineProvider({
  apiVersion: 1, id: 'a', name: 'A', baseUrl: '` + baseURL + `',
  auth: { type: 'bearer' },
  models: [{ id: 'chat-a', kind: 'chat',
    endpoints: [{ format: 'anthropic', path: '/v1/messages' }],
    pricing: { inputPerMTok: 1, outputPerMTok: 2 } }]
})`
}

// TestSameFormatAnthropicStreamKeepsInputUsage: message_start carries the input
// and cache counters, message_delta carries only output_tokens. The scanner
// must not let the later partial frame erase the earlier totals.
func TestSameFormatAnthropicStreamKeepsInputUsage(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":5,\"cache_creation_input_tokens\":2,\"output_tokens\":1}}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n")
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":9}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer up.Close()

	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "anthropic-stream.db"),
		Log:    testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	lp := buildProvider(t, "a", anthropicSameFormatSrc(up.URL), false)
	eng := setup(t, map[string]*provider.LoadedProvider{"a": lp})
	eng.cfg.Store = st
	eng.cfg.Billing = nil

	raw := []byte(`{"model":"chat-a","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	req := &protocol.CanonicalRequest{Model: "chat-a", Kind: protocol.KindChat, Stream: true, ClientFormat: "anthropic"}
	req.SetRawBody(raw)
	req.ClientBody = raw
	res, err := eng.Do(context.Background(), Request{TraceID: "anthropic-stream", Req: req, Stream: true})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	for range res.Stream {
	}
	row := waitRequestRow(t, st, "anthropic-stream")
	if row.InputTokens != 17 || row.OutputTokens != 9 || row.CachedTokens != 5 || row.CacheWriteTokens != 2 {
		t.Fatalf("usage: in=%d out=%d cached=%d write=%d", row.InputTokens, row.OutputTokens, row.CachedTokens, row.CacheWriteTokens)
	}
}
