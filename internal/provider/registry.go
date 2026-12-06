package provider

import (
	"sync/atomic"
	"time"
)

// LoadedProvider is one successfully loaded adapter ready to serve requests.
type LoadedProvider struct {
	Spec       *Spec
	HasHooks   bool   // false means the zero-JS fast path
	Checksum   string
	SourcePath string
	Version    int64
	LoadedAt   time.Time

	// Pool is the runtime pool, typed as any to avoid importing jsengine.
	Pool Pool
	// Program is the compiled script, reused across runtimes.
	Program any
}

// Pool is the minimal interface engine needs from a JS runtime pool.
type Pool interface {
	Close()
	Size() int
}

// Snapshot is an immutable view of all loaded providers.
type Snapshot struct {
	Version   int64
	Providers map[string]*LoadedProvider
}

// Registry holds the current snapshot and swaps it atomically.
type Registry struct {
	cur atomic.Pointer[Snapshot]
}

// NewRegistry creates an empty registry.
func NewRegistry() *Registry {
	r := &Registry{}
	r.cur.Store(&Snapshot{Providers: map[string]*LoadedProvider{}})
	return r
}

// Get returns a loaded provider by id.
func (r *Registry) Get(id string) (*LoadedProvider, bool) {
	s := r.cur.Load()
	p, ok := s.Providers[id]
	return p, ok
}

// Snapshot returns the current immutable snapshot.
func (r *Registry) Snapshot() *Snapshot { return r.cur.Load() }

// Replace atomically installs a new snapshot.
func (r *Registry) Replace(s *Snapshot) {
	if s.Providers == nil {
		s.Providers = map[string]*LoadedProvider{}
	}
	r.cur.Store(s)
}
