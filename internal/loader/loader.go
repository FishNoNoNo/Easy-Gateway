// Package loader owns the hot-reload pipeline: watch providers/, compile,
// validate, swap the registry and sync the database.
package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/jsengine"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
	"github.com/fsnotify/fsnotify"
)

// Config tunes the loader.
type Config struct {
	Dir         string
	Registry    *provider.Registry
	Store       *store.Store
	Log         *slog.Logger
	PoolSize    int
	MaxFileSize int
	HookTimeout time.Duration
	StreamEvent time.Duration
	InstanceID  string
	// OnReload runs after every successful LoadAll, once the registry holds the
	// new adapters. Adapter files are local state, so this is deliberately not
	// broadcast to other instances: each one watches its own directory.
	OnReload func()
}

// Loader loads and watches adapter files.
type Loader struct {
	cfg Config

	mu       sync.Mutex
	reloadMu sync.Mutex // serializes LoadAll
	lastHash map[string]string
	versions map[string]int64
}

// New creates a Loader.
func New(cfg Config) *Loader {
	if cfg.MaxFileSize <= 0 {
		cfg.MaxFileSize = 256 << 10
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Loader{cfg: cfg, lastHash: map[string]string{}, versions: map[string]int64{}}
}

// LoadAll scans the directory and loads every .js file. A failure is recorded
// per provider and does not stop the others.
func (l *Loader) LoadAll(ctx context.Context) error {
	l.reloadMu.Lock()
	defer l.reloadMu.Unlock()

	entries, err := os.ReadDir(l.cfg.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			l.cfg.Log.Warn("providers directory missing", "dir", l.cfg.Dir)
			return nil
		}
		return err
	}
	// Start from the current snapshot so a removed file disables its provider.
	prev := l.cfg.Registry.Snapshot()
	loaded := map[string]*provider.LoadedProvider{}
	for id, lp := range prev.Providers {
		loaded[id] = lp
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".js") {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			l.cfg.Log.Warn("refusing symlinked adapter", "file", e.Name())
			continue
		}
		path := filepath.Join(l.cfg.Dir, e.Name())
		id := strings.TrimSuffix(e.Name(), ".js")
		lp, err := l.loadOne(ctx, path, id)
		if err != nil {
			l.cfg.Log.Error("adapter load failed", "provider", id, "err", err)
			// Keep the previous version if we had one.
			if _, ok := loaded[id]; !ok {
				l.recordFailure(ctx, id, path, err)
			}
			continue
		}
		loaded[id] = lp
	}
	// Files that disappeared: drop from the registry.
	present := map[string]bool{}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".js") && !e.IsDir() {
			present[strings.TrimSuffix(e.Name(), ".js")] = true
		}
	}
	for id := range loaded {
		if !present[id] {
			delete(loaded, id)
		}
	}
	l.cfg.Registry.Replace(&provider.Snapshot{Version: time.Now().UnixNano(), Providers: loaded})
	// Retire the pools of adapters that were replaced or removed. Closing a
	// pool does not interrupt requests still holding a session; their slots
	// are closed as they are released.
	l.closeRetired(prev, loaded)
	// Record which plugin files vanished, so the admin UI can show a stale row
	// instead of silently dropping a provider's backing template.
	keep := make([]string, 0, len(loaded))
	for id := range loaded {
		keep = append(keep, id)
	}
	if err := l.DisablePluginsExcept(ctx, keep); err != nil {
		l.cfg.Log.Warn("mark removed plugins", "err", err)
	}

	if err := l.syncDatabase(ctx, loaded); err != nil {
		l.cfg.Log.Warn("sync providers to database", "err", err)
	}
	// The registry now describes a different set of models, so anything derived
	// from it (the router snapshot) has to be rebuilt before requests see it.
	if l.cfg.OnReload != nil {
		l.cfg.OnReload()
	}
	return nil
}

// closeRetired closes the JS pools of providers that a reload replaced or
// dropped from the registry. A pool whose LoadedProvider pointer is still in
// the new snapshot is left alone; closing is safe while sessions are checked
// out because Pool.Close defers closing active slots until release.
func (l *Loader) closeRetired(prev *provider.Snapshot, next map[string]*provider.LoadedProvider) {
	if prev == nil {
		return
	}
	for id, old := range prev.Providers {
		if old == nil {
			continue
		}
		if cur, ok := next[id]; ok && cur == old {
			continue
		}
		if p, ok := old.Pool.(*jsengine.Pool); ok && p != nil {
			p.Close()
			l.cfg.Log.Info("adapter retired", "provider", id)
		}
	}
}

func (l *Loader) loadOne(ctx context.Context, path, id string) (*provider.LoadedProvider, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(src) > l.cfg.MaxFileSize {
		return nil, fmt.Errorf("file exceeds %d bytes", l.cfg.MaxFileSize)
	}
	sum := sha256.Sum256(src)
	checksum := hex.EncodeToString(sum[:])

	l.mu.Lock()
	prev := l.lastHash[id]
	l.mu.Unlock()
	if prev == checksum {
		if lp, ok := l.cfg.Registry.Get(id); ok {
			return lp, nil // unchanged
		}
	}

	compiled, problems, err := jsengine.Compile(id, path, string(src), l.cfg.MaxFileSize)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("hook declaration mismatch: %s", strings.Join(problems, "; "))
	}
	spec, verrs := provider.ParseSpec(compiled.SpecJSON)
	if len(verrs) > 0 {
		return nil, fmt.Errorf("spec validation: %v", verrs)
	}
	if spec.ID != id {
		return nil, fmt.Errorf("spec id %q does not match filename %q", spec.ID, id)
	}
	// The whitelist must only contain known hooks.
	for _, h := range spec.Hooks {
		if !provider.KnownHookNames[h] {
			return nil, fmt.Errorf("unknown_hook: %s", h)
		}
	}

	cfg := jsengine.DefaultConfig(l.cfg.PoolSize)
	if l.cfg.HookTimeout > 0 {
		cfg.HookTimeout = l.cfg.HookTimeout
	}
	if l.cfg.StreamEvent > 0 {
		cfg.StreamEvent = l.cfg.StreamEvent
	}
	cfg.Log = l.cfg.Log
	pool, err := jsengine.NewPool(id, path, cfg, string(src), compiled)
	if err != nil {
		return nil, err
	}

	l.mu.Lock()
	l.lastHash[id] = checksum
	l.versions[id]++
	version := l.versions[id]
	l.mu.Unlock()

	lp := &provider.LoadedProvider{
		Spec: spec, HasHooks: compiled.AnyHooks(),
		Checksum: checksum, SourcePath: path, Version: version,
		LoadedAt: time.Now(), Pool: pool,
	}
	if lp.HasHooks {
		if err := runSelftest(ctx, lp); err != nil {
			l.cfg.Log.Warn("adapter selftest failed", "provider", id, "err", err)
		}
	}
	l.cfg.Log.Info("adapter loaded", "provider", id, "models", len(spec.Models),
		"hooks", len(spec.Hooks), "has_hooks", lp.HasHooks, "version", version)
	return lp, nil
}

func runSelftest(ctx context.Context, lp *provider.LoadedProvider) error {
	p, ok := lp.Pool.(*jsengine.Pool)
	if !ok {
		return nil
	}
	sess, err := p.Acquire(ctx, 500*time.Millisecond)
	if err != nil {
		return err
	}
	defer sess.Release()
	if !sess.Has("selftest") {
		return nil
	}
	if err := jsengine.InitSession(sess, &jsengine.CtxDoc{Request: jsengine.RequestDoc{Headers: map[string]string{}}}); err != nil {
		return err
	}
	ret, err := sess.Call("selftest")
	if err != nil {
		return err
	}
	if m, ok := ret.(map[string]any); ok {
		if okv, exists := m["ok"].(bool); exists && !okv {
			return fmt.Errorf("selftest returned ok=false: %v", m)
		}
	}
	return nil
}

func (l *Loader) recordFailure(ctx context.Context, id, path string, err error) {
	if l.cfg.Store == nil {
		return
	}
	msg := err.Error()
	if len(msg) > 4000 {
		msg = msg[:4000]
	}
	_ = l.cfg.Store.UpsertPlugin(ctx, &store.Plugin{
		ID: id, Name: id, File: filepath.Base(path), LoadError: msg,
	})
}

// syncDatabase records what each adapter file declares. It does not create
// providers; those are created by an operator from a plugin.
func (l *Loader) syncDatabase(ctx context.Context, loaded map[string]*provider.LoadedProvider) error {
	if l.cfg.Store == nil {
		return nil
	}
	for id, lp := range loaded {
		now := time.Now()
		modelsJSON, _ := json.Marshal(lp.Spec.Models)
		if err := l.cfg.Store.UpsertPlugin(ctx, &store.Plugin{
			ID: id, Name: lp.Spec.Name, File: filepath.Base(lp.SourcePath),
			Version: int(lp.Version), Checksum: lp.Checksum, BaseURL: lp.Spec.BaseURL,
			HasHooks: lp.HasHooks, ModelCount: len(lp.Spec.Models), ModelsJSON: modelsJSON,
			LoadedAt: &now,
		}); err != nil {
			return err
		}
	}
	return nil
}

// DisablePluginsExcept marks plugin rows not present on disk as gone, keeping
// the row so the operator can see what disappeared.
func (l *Loader) DisablePluginsExcept(ctx context.Context, keep []string) error {
	if l.cfg.Store == nil {
		return nil
	}
	return l.cfg.Store.DisablePluginsExcept(ctx, keep)
}

// Watch runs a debounced fsnotify loop until ctx is cancelled.
func (l *Loader) Watch(ctx context.Context) error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer w.Close()
	if err := w.Add(l.cfg.Dir); err != nil {
		return err
	}
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			if ev.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Remove|fsnotify.Rename) == 0 {
				continue
			}
			if !strings.HasSuffix(ev.Name, ".js") {
				continue
			}
			debounce.Reset(300 * time.Millisecond)
		case err, ok := <-w.Errors:
			if !ok {
				return nil
			}
			l.cfg.Log.Warn("fsnotify error", "err", err)
		case <-debounce.C:
			if err := l.LoadAll(ctx); err != nil {
				l.cfg.Log.Error("reload adapters", "err", err)
			}
		}
	}
}
