package ingress

import (
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

func testKey(id, status string) *store.GatewayKey {
	return &store.GatewayKey{ID: id, Status: status}
}

func TestGWKeyCacheHitMissAndTTL(t *testing.T) {
	c := newGWKeyCache(30*time.Second, 8)
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }

	if _, ok := c.get("h1"); ok {
		t.Fatal("empty cache hit")
	}
	k := testKey("k1", "active")
	c.put("h1", k)
	if got, ok := c.get("h1"); !ok || got != k {
		t.Fatal("expected a hit for the stored key")
	}
	now = now.Add(31 * time.Second)
	if _, ok := c.get("h1"); ok {
		t.Fatal("entry outlived its TTL")
	}
}

func TestGWKeyCacheInvalidate(t *testing.T) {
	c := newGWKeyCache(time.Minute, 8)
	c.put("h", testKey("k", "active"))
	c.invalidate("h")
	if _, ok := c.get("h"); ok {
		t.Fatal("invalidated key still cached")
	}
}

func TestGWKeyCacheEvictsWhenFull(t *testing.T) {
	c := newGWKeyCache(time.Minute, 2)
	now := time.Unix(1_700_000_000, 0)
	c.now = func() time.Time { return now }
	c.put("a", testKey("a", "active"))
	c.put("b", testKey("b", "active"))
	now = now.Add(2 * time.Minute) // both expired
	c.put("c", testKey("c", "active"))
	if _, ok := c.get("a"); ok {
		t.Fatal("expired entry not evicted")
	}
	if _, ok := c.get("c"); !ok {
		t.Fatal("new entry lost after eviction")
	}
}
