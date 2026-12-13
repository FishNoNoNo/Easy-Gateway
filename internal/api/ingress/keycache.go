package ingress

import (
	"sync"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

// gwKeyCache is a tiny LRU-ish cache of authenticated gateway keys, keyed by the
// SHA-256 of the presented token. Authentication is on every request, and it
// used to be one `SELECT ... WHERE key_hash = ?` per request; with a busy
// gateway that is the single cheapest database round trip to remove.
//
// Correctness rules:
//   - A hit returns the cached row, so a status/expiry change lands within
//     the TTL (30s) rather than immediately. Key management is not a hot path,
//     and a revoked key stops working within that window.
//   - A miss is not cached: a wrong token must keep costing a lookup so a
//     disable/expiry is seen at once rather than after a full TTL.
//   - Only the row needed for the checks is kept; the plaintext token is never
//     stored.
type gwKeyCache struct {
	mu      sync.Mutex
	entries map[string]gwKeyEntry
	// ttl is the freshness window; now is injectable for tests.
	ttl time.Duration
	now func() time.Time
	// max bounds the cache; when full, expired entries are dropped. If none
	// expired the whole map is cleared (a safety valve, not a hot path).
	max int
}

type gwKeyEntry struct {
	key     *store.GatewayKey
	expires time.Time
}

func newGWKeyCache(ttl time.Duration, max int) *gwKeyCache {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if max <= 0 {
		max = 4096
	}
	return &gwKeyCache{entries: map[string]gwKeyEntry{}, ttl: ttl, now: time.Now, max: max}
}

func (c *gwKeyCache) get(hash string) (*store.GatewayKey, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[hash]
	if !ok || c.now().After(e.expires) {
		return nil, false
	}
	return e.key, true
}

func (c *gwKeyCache) put(hash string, k *store.GatewayKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= c.max {
		now := c.now()
		for h, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, h)
			}
		}
		if len(c.entries) >= c.max {
			c.entries = map[string]gwKeyEntry{}
		}
	}
	c.entries[hash] = gwKeyEntry{key: k, expires: c.now().Add(c.ttl)}
}

// invalidate drops one key. It is called when a key's state changes, so the
// next request re-reads it rather than trusting a stale row.
func (c *gwKeyCache) invalidate(hash string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, hash)
}

// reset empties the cache (tests, config reload).
func (c *gwKeyCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[string]gwKeyEntry{}
}
