package jsengine

import (
	"context"
	"testing"
	"time"
)

// Headers are read and written case-insensitively, and rawHeaders follows the
// same rule.
func TestHeaderMapsAreCaseInsensitive(t *testing.T) {
	src := `
defineProvider({
  apiVersion: 1, id: 't', name: 'T', baseUrl: 'https://e.com',
  models: [{id:'m', kind:'chat', endpoints:[{format:'openai', path:'/v1/x'}]}],
  hooks: ['onClientRequest'],
  onClientRequest(ctx) {
    // read with a lower-case spelling, write with a lower-case spelling
    ctx.request.headers['x-opencode-session'] = ctx.rawHeaders['x-session-id']
    ctx.request.headers['x-lower'] = ctx.request.headers['x-session-id']
    delete ctx.request.headers['X-drop']
    ctx.request.headers['X-Session-Id'] = 'updated'
  },
})`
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
	defer s.Release()

	doc := &CtxDoc{
		Kind:       "chat",
		Provider:   ProviderDoc{ID: "t", BaseURL: "https://e.com"},
		Model:      ModelDoc{UpstreamID: "m", PublicName: "m", Kind: "chat"},
		RawHeaders: map[string]string{"X-Session-Id": "sess"},
		Request: RequestDoc{URL: "https://e.com/v1/x", Method: "POST",
			Headers: map[string]string{"X-Session-Id": "sess", "X-Drop": "gone"}},
		Body: map[string]any{"model": "m"},
	}
	if err := InitSession(s, doc); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Call("onClientRequest"); err != nil {
		t.Fatal(err)
	}
	rb, err := ReadCtx(s)
	if err != nil {
		t.Fatal(err)
	}
	h := rb.Request.Headers
	if got := h["x-opencode-session"]; got != "sess" {
		t.Fatalf("rawHeaders lower-case read failed: %q (all %v)", got, h)
	}
	if got := h["x-lower"]; got != "sess" {
		t.Fatalf("request.headers lower-case read failed: %q", got)
	}
	if _, ok := h["X-Drop"]; ok {
		t.Fatalf("lower-case delete did not remove the header: %v", h)
	}
	if got := h["X-Session-Id"]; got != "updated" {
		t.Fatalf("write did not update the existing spelling: %v", h)
	}
	if _, ok := h["X-Session-Id"]; ok && len(h) > 0 {
		// exactly one spelling of the session header may exist
		n := 0
		for k := range h {
			if len(k) >= 11 && (k == "X-Session-Id" || k == "x-session-id") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("session header duplicated: %v", h)
		}
	}
}
