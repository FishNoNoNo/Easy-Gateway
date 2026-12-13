package billing

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

func newTestService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), store.Config{
		Driver: string(store.SQLite),
		DSN:    filepath.Join(t.TempDir(), "billing.db"),
		Log:    testLogger(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	svc, err := NewService(st, testLogger(t), filepath.Join(t.TempDir(), "wal"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.WAL().Close() })
	return svc, st
}

// A model with no operator override is the common case. Its price must be
// cached too, or every request that touches it pays a price_overrides SELECT.
func TestResolveCachesAdapterPrice(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	price := &provider.Pricing{InputPerMTok: f(2), OutputPerMTok: f(8)}

	first, err := svc.Resolve(ctx, ResolveInput{ProviderID: "p", ModelID: "m", SpecPricing: price})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Resolve(ctx, ResolveInput{ProviderID: "p", ModelID: "m", SpecPricing: price})
	if err != nil {
		t.Fatal(err)
	}
	// The cached snapshot is returned as-is rather than rebuilt.
	if first != second {
		// A rebuilt snapshot is only detectable if it differs; the assertion is
		// on the pointer so a genuinely shared entry is proven.
		t.Fatalf("adapter price not cached: first=%p second=%p", first, second)
	}
}

// A hot-reloaded adapter with a new price must not keep serving the old rate
// from the cache.
func TestResolveInvalidatesOnPriceChange(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	oldPrice := &provider.Pricing{InputPerMTok: f(2)}
	if _, err := svc.Resolve(ctx, ResolveInput{ProviderID: "p", ModelID: "m", SpecPricing: oldPrice}); err != nil {
		t.Fatal(err)
	}
	newPrice := &provider.Pricing{InputPerMTok: f(9)}
	snap, err := svc.Resolve(ctx, ResolveInput{ProviderID: "p", ModelID: "m", SpecPricing: newPrice})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Pricing == nil || snap.Pricing.InputPerMTok != 9 {
		t.Fatalf("stale price served after reload: %+v", snap.Pricing)
	}
}

// An operator override stored after the cache was warmed must be seen within
// the short TTL rather than for a full minute plus a request.
func TestResolveOverrideBeatsCachedAdapterPrice(t *testing.T) {
	svc, st := newTestService(t)
	ctx := context.Background()
	price := &provider.Pricing{InputPerMTok: f(1)}
	if _, err := svc.Resolve(ctx, ResolveInput{ProviderID: "p1", ModelID: "m1", SpecPricing: price}); err != nil {
		t.Fatal(err)
	}
	// Store an override, then expire the cache entry to simulate the TTL.
	if err := st.PutPriceOverride(ctx, &store.PriceOverride{
		ProviderID: "p1", ModelID: "m1",
		Pricing: []byte(`{"inputPerMTok":7}`),
	}); err != nil {
		t.Fatal(err)
	}
	svc.mu.Lock()
	for k := range svc.priceCache {
		svc.priceCache[k] = priceEntry{snapshot: nil, expires: time.Now().Add(-time.Second)}
	}
	svc.mu.Unlock()

	snap, err := svc.Resolve(ctx, ResolveInput{ProviderID: "p1", ModelID: "m1", SpecPricing: price})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Pricing == nil || snap.Pricing.InputPerMTok != 7 {
		t.Fatalf("override not applied: %+v", snap.Pricing)
	}
}
