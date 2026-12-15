package loader

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/FishNoNoNo/Easy-Gateway/internal/jsengine"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

func testLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func writeAdapter(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const adapterTemplate = `defineProvider({
  apiVersion: 1, id: '%s', name: '%s', baseUrl: 'https://e.com',
  auth: { type: 'bearer' },
  models: [{ id: 'm-%s', kind: 'chat',
    endpoints: [{ format: 'openai', path: '/v1/chat/completions' }],
    pricing: { perRequest: 1 } }]
})`

func TestLoadAllWithoutStore(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "alpha.js", sprintf(adapterTemplate, "alpha", "Alpha", "a"))
	writeAdapter(t, dir, "beta.js", sprintf(adapterTemplate, "beta", "Beta", "b"))

	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("alpha"); !ok {
		t.Fatal("alpha not loaded")
	}
	if _, ok := reg.Get("beta"); !ok {
		t.Fatal("beta not loaded")
	}
	if len(reg.Snapshot().Providers) != 2 {
		t.Fatalf("got %d providers", len(reg.Snapshot().Providers))
	}
}

func TestLoadAllRejectsIDMismatch(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "wrong.js", sprintf(adapterTemplate, "other", "Other", "o"))
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("wrong"); ok {
		t.Fatal("mismatched id must not load")
	}
}

func TestLoadAllSkipsBrokenFileKeepsOthers(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "good.js", sprintf(adapterTemplate, "good", "Good", "g"))
	writeAdapter(t, dir, "bad.js", "this is not javascript {{{")
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("good"); !ok {
		t.Fatal("good adapter must still load")
	}
	if _, ok := reg.Get("bad"); ok {
		t.Fatal("bad adapter must not load")
	}
}

func TestLoadAllUnchangedFileIsReused(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "a.js", sprintf(adapterTemplate, "a", "A", "a"))
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, _ := reg.Get("a")
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	second, _ := reg.Get("a")
	if first != second {
		t.Fatal("unchanged file should reuse the loaded provider")
	}
}

func TestLoadAllRemovedFileIsDropped(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "a.js", sprintf(adapterTemplate, "a", "A", "a"))
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "a.js")); err != nil {
		t.Fatal(err)
	}
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("a"); ok {
		t.Fatal("removed adapter must be dropped")
	}
}

func TestHookMismatchRejected(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "h.js", `defineProvider({
  apiVersion: 1, id: 'h', name: 'H', baseUrl: 'https://e.com',
  models: [{ id: 'm', kind: 'chat', endpoints: [{format:'openai',path:'/v1/x'}], pricing:{perRequest:1} }],
  hooks: ['beforeRequest'],
  beforeRequest(ctx) {},
  afterResponse(ctx) {}
})`)
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("h"); ok {
		t.Fatal("declared/implemented mismatch must fail the load")
	}
}

func TestSelftestFailureIsWarnOnly(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "s.js", `defineProvider({
  apiVersion: 1, id: 's', name: 'S', baseUrl: 'https://e.com',
  models: [{ id: 'm', kind: 'chat', endpoints: [{format:'openai',path:'/v1/x'}], pricing:{perRequest:1} }],
  hooks: [],
  selftest() { throw new Error('boom') }
})`)
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A failing selftest is logged but does not block loading.
	if _, ok := reg.Get("s"); !ok {
		t.Fatal("adapter should load despite selftest failure")
	}
}

// A changed adapter file must retire the old provider's JS pool: otherwise
// every reload leaks the old pool's runtimes.
func TestReloadClosesOldPool(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "a.js", sprintf(adapterTemplate, "a", "A", "a"))
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, _ := reg.Get("a")
	oldPool, ok := first.Pool.(*jsengine.Pool)
	if !ok {
		t.Fatal("provider has no JS pool")
	}
	if oldPool.Closed() {
		t.Fatal("fresh pool must be open")
	}

	writeAdapter(t, dir, "a.js", sprintf(adapterTemplate, "a", "A", "a2"))
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	second, _ := reg.Get("a")
	if second == first {
		t.Fatal("changed file must produce a new provider")
	}
	if !oldPool.Closed() {
		t.Fatal("old pool must be closed after reload")
	}
	newPool, _ := second.Pool.(*jsengine.Pool)
	if newPool == nil || newPool.Closed() {
		t.Fatal("new pool must be open")
	}
}

// Removing an adapter file must close its pool as well.
func TestRemovedProviderClosesPool(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "a.js", sprintf(adapterTemplate, "a", "A", "a"))
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	lp, _ := reg.Get("a")
	pool := lp.Pool.(*jsengine.Pool)
	if err := os.Remove(filepath.Join(dir, "a.js")); err != nil {
		t.Fatal(err)
	}
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !pool.Closed() {
		t.Fatal("pool of removed provider must be closed")
	}
}

// An unchanged file reuses the same provider and must keep its pool open.
func TestUnchangedReloadKeepsPoolOpen(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "a.js", sprintf(adapterTemplate, "a", "A", "a"))
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	lp, _ := reg.Get("a")
	pool := lp.Pool.(*jsengine.Pool)
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pool.Closed() {
		t.Fatal("unchanged provider's pool must stay open")
	}
}
