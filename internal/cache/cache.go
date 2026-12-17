// Package cache provides a small optional cache for expensive dashboard
// aggregations. It has two implementations:
//
//	memory  per-process, bounded by entry count (the default)
//	redis   shared across instances, used when EG_REDIS_URL is configured
//
// The cache is never required for correctness: a miss (or any Redis error)
// simply falls through to the database.
package cache

import (
	"context"
	"sync"
	"time"
)

// Cache stores opaque byte values under a string key with a TTL.
type Cache interface {
	// Get returns the value and whether the key was present and live.
	Get(ctx context.Context, key string) ([]byte, bool)
	// Set stores a copy of value for ttl. A non-positive ttl stores nothing.
	Set(ctx context.Context, key string, value []byte, ttl time.Duration)
}

type entry struct {
	value  []byte
	expiry time.Time
}

// Memory is a bounded, mutex-guarded in-process cache with lazy expiry.
type Memory struct {
	mu    sync.Mutex
	items map[string]entry
	max   int
	// now is swappable in tests.
	now func() time.Time
}

// NewMemory returns an in-memory cache holding at most max entries.
func NewMemory(max int) *Memory {
	if max < 1 {
		max = 1
	}
	return &Memory{
		items: make(map[string]entry, max),
		max:   max,
		now:   time.Now,
	}
}

func (m *Memory) Get(_ context.Context, key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.items[key]
	if !ok {
		return nil, false
	}
	if !m.now().Before(e.expiry) {
		delete(m.items, key)
		return nil, false
	}
	return append([]byte(nil), e.value...), true
}

func (m *Memory) Set(_ context.Context, key string, value []byte, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if _, exists := m.items[key]; !exists && len(m.items) >= m.max {
		m.makeRoom(now)
	}
	m.items[key] = entry{value: append([]byte(nil), value...), expiry: now.Add(ttl)}
}

// makeRoom drops expired entries first, then evicts the soonest-expiring live
// entries until there is a free slot. The caller holds m.mu.
func (m *Memory) makeRoom(now time.Time) {
	for k, e := range m.items {
		if !now.Before(e.expiry) {
			delete(m.items, k)
		}
	}
	for len(m.items) >= m.max {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, e := range m.items {
			if first || e.expiry.Before(oldest) {
				oldestKey, oldest, first = k, e.expiry, false
			}
		}
		if first {
			return
		}
		delete(m.items, oldestKey)
	}
}
