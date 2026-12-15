package jsengine

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

func logger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func readExample(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "examples", "providers", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func TestCompileAnthropicIsZeroJS(t *testing.T) {
	src := readExample(t, "anthropic.js")
	if !strings.Contains(src, "defineProvider") {
		t.Skip("example missing")
	}
	cs, problems, err := Compile("anthropic", "anthropic.js", src, 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if cs.AnyHooks() {
		t.Fatal("anthropic.js must be a zero-JS adapter")
	}
	if cs.BaseURL != "https://api.anthropic.com" {
		t.Fatalf("baseUrl %q", cs.BaseURL)
	}
}

func TestCompileOpenAIHasHooks(t *testing.T) {
	src := readExample(t, "openai.js")
	cs, problems, err := Compile("openai", "openai.js", src, 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if !cs.AnyHooks() || !cs.Hooks["beforeRequestUpstream"] {
		t.Fatalf("openai.js should declare beforeRequest: %+v", cs.Hooks)
	}
	if !cs.Effective("beforeRequestUpstream") {
		t.Fatal("beforeRequest must be effective")
	}
	if cs.Effective("beforeResponseClient") {
		t.Fatal("afterResponse is not declared and must not run")
	}
}

func TestCompileRejectsMissingDefineProvider(t *testing.T) {
	_, _, err := Compile("x", "x.js", "var a = 1", 256<<10)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCompileInfiniteLoopTimesOut(t *testing.T) {
	start := time.Now()
	_, _, err := Compile("x", "x.js", "while(true){}", 256<<10)
	if err == nil {
		t.Fatal("expected timeout")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("load timeout took too long: %v", time.Since(start))
	}
}

func TestPoolAcquireReleaseAndSession(t *testing.T) {
	src := `
defineProvider({
  apiVersion: 1, id: 't', name: 'T', baseUrl: 'https://e.com',
  models: [{id:'m', kind:'chat', endpoints:[{format:'openai', path:'/v1/x'}], pricing:{perRequest:0}}],
  hooks: ['beforeRequestUpstream'],
  beforeRequestUpstream(ctx) { ctx.request.url = 'https://e.com/changed'; return { headers: {'x-a':'b'} } },
})
`
	cs, problems, err := Compile("t", "t.js", src, 256<<10)
	if err != nil || len(problems) > 0 {
		t.Fatalf("compile: %v %v", err, problems)
	}
	cfg := DefaultConfig(2)
	cfg.Log = logger()
	p, err := NewPool("t", "t.js", cfg, src, cs)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	s, err := p.Acquire(ctx, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	doc := &CtxDoc{
		TraceID: "t1", Kind: "chat",
		Provider: ProviderDoc{ID: "t", BaseURL: "https://e.com"},
		Model:    ModelDoc{UpstreamID: "m", PublicName: "m", Kind: "chat"},
		Request:  RequestDoc{URL: "https://e.com/v1/x", BaseURL: "https://e.com", Method: "POST", Headers: map[string]string{}},
		Body:     map[string]any{"model": "m"},
	}
	if err := InitSession(s, doc); err != nil {
		t.Fatal(err)
	}
	ret, err := s.Call("beforeRequestUpstream")
	if err != nil {
		t.Fatal(err)
	}
	rb, err := ReadCtx(s)
	if err != nil {
		t.Fatal(err)
	}
	ApplyOutbound(rb.Request, ret, "https://e.com")
	if rb.Request.URL != "https://e.com/changed" {
		t.Fatalf("url not read back: %q", rb.Request.URL)
	}
	if rb.Request.Headers["x-a"] != "b" {
		t.Fatalf("returned headers not applied: %v", rb.Request.Headers)
	}
	s.Release()
	// Second acquire must succeed after release.
	s2, err := p.Acquire(ctx, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	s2.Release()
}

func TestHookBareReturnIsIgnoredAndCtxWins(t *testing.T) {
	src := `
defineProvider({
  apiVersion: 1, id: 't', name: 'T', baseUrl: 'https://e.com',
  models: [{id:'m', kind:'chat', endpoints:[{format:'openai', path:'/v1/x'}], pricing:{perRequest:0}}],
  beforeRequestUpstream(ctx) { ctx.request.method = 'GET'; return undefined },
})
`
	cs, _, err := Compile("t", "t.js", src, 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig(1)
	cfg.Log = logger()
	p, err := NewPool("t", "t.js", cfg, src, cs)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	s, _ := p.Acquire(context.Background(), time.Second)
	defer s.Release()
	_ = InitSession(s, &CtxDoc{Request: RequestDoc{Method: "POST", Headers: map[string]string{}}})
	ret, err := s.Call("beforeRequestUpstream")
	if err != nil {
		t.Fatal(err)
	}
	if ret != nil {
		t.Fatalf("undefined must export to nil, got %#v", ret)
	}
	rb, _ := ReadCtx(s)
	if rb.Request.Method != "GET" {
		t.Fatalf("in-place mutation lost: %q", rb.Request.Method)
	}
}

func TestHookTimeoutBreaksSession(t *testing.T) {
	src := `
defineProvider({
  apiVersion: 1, id: 't', name: 'T', baseUrl: 'https://e.com',
  models: [{id:'m', kind:'chat', endpoints:[{format:'openai', path:'/v1/x'}], pricing:{perRequest:0}}],
  beforeRequestUpstream(ctx) { while(true){} },
})
`
	cs, _, err := Compile("t", "t.js", src, 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig(1)
	cfg.HookTimeout = 20 * time.Millisecond
	cfg.Log = logger()
	p, err := NewPool("t", "t.js", cfg, src, cs)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	s, _ := p.Acquire(context.Background(), time.Second)
	_ = InitSession(s, &CtxDoc{Request: RequestDoc{Headers: map[string]string{}}})
	_, err = s.Call("beforeRequestUpstream")
	if err == nil {
		t.Fatal("expected timeout")
	}
	ge := protocol.AsGateway(err, "x")
	if ge.Code != "adapter_timeout" {
		t.Fatalf("code %q", ge.Code)
	}
	if !s.Broken() {
		t.Fatal("session must be marked broken")
	}
	s.Release()
	// Pool must rebuild the broken slot, not hand it out again.
	s2, err := p.Acquire(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	s2.Release()
}

func TestGWErrorCarriesCode(t *testing.T) {
	src := `
defineProvider({
  apiVersion: 1, id: 't', name: 'T', baseUrl: 'https://e.com',
  models: [{id:'m', kind:'chat', endpoints:[{format:'openai', path:'/v1/x'}], pricing:{perRequest:0}}],
  beforeRequestUpstream(ctx) { throw gw.error('custom_code', 'boom') },
})
`
	cs, _, err := Compile("t", "t.js", src, 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig(1)
	cfg.Log = logger()
	p, _ := NewPool("t", "t.js", cfg, src, cs)
	defer p.Close()
	s, _ := p.Acquire(context.Background(), time.Second)
	defer s.Release()
	_ = InitSession(s, &CtxDoc{Request: RequestDoc{Headers: map[string]string{}}})
	_, err = s.Call("beforeRequestUpstream")
	if err == nil {
		t.Fatal("expected error")
	}
	ge := protocol.AsGateway(err, "x")
	if ge.Code != "custom_code" {
		t.Fatalf("code %q", ge.Code)
	}
}

func TestRunSelftestFromExamples(t *testing.T) {
	for _, name := range []string{"kling.js", "openai.js", "deepseek.js", "anthropic.js"} {
		src := readExample(t, name)
		id := strings.TrimSuffix(name, ".js")
		cs, problems, err := Compile(id, name, src, 256<<10)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(problems) > 0 {
			t.Fatalf("%s: %v", name, problems)
		}
		if !cs.Has("selftest") {
			continue // some adapters have none
		}
		cfg := DefaultConfig(1)
		cfg.Log = logger()
		p, err := NewPool(id, name, cfg, src, cs)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		s, err := p.Acquire(context.Background(), time.Second)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := InitSession(s, &CtxDoc{Request: RequestDoc{Headers: map[string]string{}}}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		res, err := s.Call("selftest")
		if err != nil {
			t.Fatalf("%s selftest failed: %v", name, err)
		}
		if m, ok := res.(map[string]any); ok {
			if okv, _ := m["ok"].(bool); !okv {
				t.Fatalf("%s selftest returned not ok: %v", name, res)
			}
		}
		s.Release()
		p.Close()
	}
}

func TestOnWebhookReadsCallbackAndSettles(t *testing.T) {
	src := `
defineProvider({
  apiVersion: 1, id: 'w', name: 'W', baseUrl: 'https://e.com',
  models: [{id:'m', kind:'video', pricing:{perSecond:0.1}}],
  hooks: ['onUpstreamCallback'],
  onUpstreamCallback(ctx) {
    const w = ctx.callback
    return {
      status: w.body.status === 'done' ? 'completed' : 'failed',
      urls: w.body.urls,
      duration: w.body.duration,
      raw: { rest: w.rest, q: w.query.q, sig: w.headers['X-Signature'], text: w.text },
    }
  },
})
`
	cs, problems, err := Compile("w", "w.js", src, 256<<10)
	if err != nil || len(problems) > 0 {
		t.Fatalf("compile: %v %v", err, problems)
	}
	if !cs.Has("onUpstreamCallback") {
		t.Fatal("onUpstreamCallback not discovered")
	}
	cfg := DefaultConfig(2)
	cfg.Log = logger()
	p, err := NewPool("w", "w.js", cfg, src, cs)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	s, err := p.Acquire(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Release()
	doc := &CtxDoc{
		TraceID: "j1", Kind: "video",
		Async: &AsyncDoc{JobID: "up-1", Status: protocol.JobQueued},
		Body:  map[string]any{"prompt": "waves"},
		State: map[string]any{"kept": true},
		Webhook: &WebhookDoc{
			Body:    map[string]any{"status": "done", "urls": []any{"https://cdn/a.mp4"}, "duration": 4.0},
			Text:    `{"status":"done"}`,
			Headers: map[string]string{"X-Signature": "sig"},
			Query:   map[string]string{"q": "1"},
			Rest:    "kling/done",
		},
	}
	if err := InitSession(s, doc); err != nil {
		t.Fatal(err)
	}
	ret, ge := CallHook(s, "https://e.com", "onUpstreamCallback")
	if ge != nil {
		t.Fatalf("onUpstreamCallback: %v", ge.Message)
	}
	rb, err := ReadCtx(s)
	if err != nil {
		t.Fatal(err)
	}
	if rb.Async == nil || rb.Async.Status != protocol.JobCompleted {
		t.Fatalf("status not merged: %+v", rb.Async)
	}
	if len(rb.Async.URLs) != 1 || rb.Async.URLs[0] != "https://cdn/a.mp4" {
		t.Fatalf("urls: %v", rb.Async.URLs)
	}
	if rb.Async.Duration == nil || *rb.Async.Duration != 4 {
		t.Fatalf("duration: %v", rb.Async.Duration)
	}
	m, ok := ret.(map[string]any)
	if !ok {
		t.Fatalf("return %T", ret)
	}
	raw, _ := m["raw"].(map[string]any)
	if raw["rest"] != "kling/done" || raw["q"] != "1" || raw["sig"] != "sig" {
		t.Fatalf("ctx.callback fields not visible: %v", raw)
	}
	if rb.State["kept"] != true {
		t.Fatal("ctx.state snapshot not visible to onWebhook")
	}
}

func poolTestSource(id string) string {
	return `
defineProvider({
  apiVersion: 1, id: '` + id + `', name: '` + id + `', baseUrl: 'https://e.com',
  models: [{id:'m', kind:'chat', endpoints:[{format:'openai', path:'/v1/x'}], pricing:{perRequest:0}}],
  hooks: ['beforeRequestUpstream'],
  beforeRequestUpstream(ctx) { return {} },
})
`
}

func poolTestConfig(size int) Config {
	cfg := DefaultConfig(size)
	cfg.Log = logger()
	return cfg
}

// A pool closed while a session is checked out must not disturb that session:
// a hot reload retires the old pool without cutting a live request. The slot
// is closed on release, and the pool refuses new acquires.
func TestPoolCloseWithActiveSession(t *testing.T) {
	src := poolTestSource("t")
	cs, _, err := Compile("t", "t.js", src, 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewPool("t", "t.js", poolTestConfig(2), src, cs)
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.Acquire(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := InitSession(s, &CtxDoc{Request: RequestDoc{Headers: map[string]string{}}}); err != nil {
		t.Fatal(err)
	}
	p.Close()
	if !p.Closed() {
		t.Fatal("pool must report closed")
	}
	// The checked-out session still works after Close.
	if _, err := s.Call("beforeRequestUpstream"); err != nil {
		t.Fatalf("active session broken by Close: %v", err)
	}
	s.Release()
	if s.rt != nil {
		t.Fatal("released session must be closed when the pool is closed")
	}
	if _, err := p.Acquire(context.Background(), 50*time.Millisecond); err != ErrClosed {
		t.Fatalf("Acquire after Close: %v, want ErrClosed", err)
	}
	// Close is idempotent.
	p.Close()
}

// Handing back the last session into a closed pool closes it and drains the
// idle slots; nothing may panic.
func TestPoolReleaseAfterCloseDrainsIdleSlots(t *testing.T) {
	src := poolTestSource("t")
	cs, _, err := Compile("t", "t.js", src, 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	p, err := NewPool("t", "t.js", poolTestConfig(2), src, cs)
	if err != nil {
		t.Fatal(err)
	}
	s1, _ := p.Acquire(context.Background(), time.Second)
	s2, _ := p.Acquire(context.Background(), time.Second)
	p.Close()
	// Both sessions were checked out when Close ran; releasing them in turn
	// must close each and leave no runtime behind.
	s1.Release()
	s2.Release()
	if s1.rt != nil || s2.rt != nil {
		t.Fatal("sessions must be closed on release after Close")
	}
	if len(p.slots) != 0 {
		t.Fatalf("idle slots left behind: %d", len(p.slots))
	}
}

func TestPoolConcurrentAcquireReleaseClose(t *testing.T) {
	src := poolTestSource("t")
	cs, _, err := Compile("t", "t.js", src, 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 20; round++ {
		p, err := NewPool("t", "t.js", poolTestConfig(4), src, cs)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		done := make(chan struct{})
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-done:
						return
					default:
					}
					s, err := p.Acquire(context.Background(), 5*time.Millisecond)
					if err != nil {
						continue
					}
					_ = InitSession(s, &CtxDoc{Request: RequestDoc{Headers: map[string]string{}}})
					_, _ = s.Call("beforeRequestUpstream")
					s.Release()
				}
			}()
		}
		p.Close()
		close(done)
		wg.Wait()
	}
}
