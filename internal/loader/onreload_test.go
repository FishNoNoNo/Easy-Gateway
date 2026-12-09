package loader

import (
	"context"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/provider"
)

// OnReload must fire after LoadAll: it is the hook the router rebuild hangs
// off, and missing it is how the fsnotify path served a stale routing table.
func TestOnReloadFiresAfterLoadAll(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "r.js", sprintf(adapterTemplate, "r", "R", "r"))

	reg := provider.NewRegistry()
	calls := 0
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1,
		OnReload: func() { calls++ }})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("r"); !ok {
		t.Fatal("adapter did not load")
	}
	if calls != 1 {
		t.Fatalf("OnReload calls = %d, want 1", calls)
	}

	// A second pass reloads nothing new but must still refresh derived state.
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("OnReload calls = %d, want 2", calls)
	}
}

// A loader without the hook still loads; the callback is optional.
func TestLoadAllWithoutOnReload(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "r.js", sprintf(adapterTemplate, "r", "R", "r"))
	reg := provider.NewRegistry()
	l := New(Config{Dir: dir, Registry: reg, Log: testLog(), PoolSize: 1})
	if err := l.LoadAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("r"); !ok {
		t.Fatal("adapter did not load")
	}
}
