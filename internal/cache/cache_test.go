package cache

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestMemoryRoundTripAndExpiry(t *testing.T) {
	now := time.Unix(1000, 0)
	m := NewMemory(8)
	m.now = func() time.Time { return now }
	ctx := context.Background()

	if _, ok := m.Get(ctx, "k"); ok {
		t.Fatal("empty cache must miss")
	}
	m.Set(ctx, "k", []byte("v"), time.Minute)
	got, ok := m.Get(ctx, "k")
	if !ok || string(got) != "v" {
		t.Fatalf("get = %q, %v; want v, true", got, ok)
	}

	now = now.Add(time.Minute)
	if _, ok := m.Get(ctx, "k"); ok {
		t.Fatal("entry must expire at ttl")
	}
}

func TestMemoryEvictsWhenFull(t *testing.T) {
	now := time.Unix(1000, 0)
	m := NewMemory(2)
	m.now = func() time.Time { return now }
	ctx := context.Background()

	m.Set(ctx, "a", []byte("1"), 10*time.Second)
	m.Set(ctx, "b", []byte("2"), time.Minute)
	// Third insert forces eviction of the entry expiring soonest.
	m.Set(ctx, "c", []byte("3"), time.Minute)

	if len(m.items) > 2 {
		t.Fatalf("cache grew past cap: %d entries", len(m.items))
	}
	if _, ok := m.Get(ctx, "a"); ok {
		t.Fatal("soonest-expiring entry should have been evicted")
	}
	if _, ok := m.Get(ctx, "b"); !ok {
		t.Fatal("live entry must survive eviction")
	}
}

func TestMemoryCopiesValues(t *testing.T) {
	ctx := context.Background()
	m := NewMemory(4)
	orig := []byte("abc")
	m.Set(ctx, "k", orig, time.Minute)
	orig[0] = 'z'
	got, _ := m.Get(ctx, "k")
	if string(got) != "abc" {
		t.Fatalf("stored value mutated by caller: %q", got)
	}
	got[0] = 'z'
	again, _ := m.Get(ctx, "k")
	if string(again) != "abc" {
		t.Fatalf("returned value must be a copy: %q", again)
	}
}

func TestMemoryIgnoresNonPositiveTTL(t *testing.T) {
	m := NewMemory(4)
	ctx := context.Background()
	m.Set(ctx, "k", []byte("v"), 0)
	if _, ok := m.Get(ctx, "k"); ok {
		t.Fatalf("ttl 0 must not store (%s)", fmt.Sprint("k"))
	}
}
