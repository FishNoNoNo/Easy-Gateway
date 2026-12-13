package keypool

import (
	"context"
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

func TestCooldownFor(t *testing.T) {
	if d := cooldownFor(protocol.ClassRate, 2*time.Minute, 1); d != 2*time.Minute {
		t.Fatalf("retry-after must win: %v", d)
	}
	if d := cooldownFor(protocol.ClassRate, 0, 1); d != 30*time.Second {
		t.Fatalf("rate base: %v", d)
	}
	// attempt 5: 30s * 2^4 = 8m, still under the 15m cap.
	if d := cooldownFor(protocol.ClassRate, 0, 5); d != 8*time.Minute {
		t.Fatalf("rate growth: %v", d)
	}
	if d := cooldownFor(protocol.ClassRate, 0, 12); d != 15*time.Minute {
		t.Fatalf("rate cap: %v", d)
	}
	if d := cooldownFor(protocol.ClassOverload, 0, 1); d != 30*time.Second {
		t.Fatalf("overload base: %v", d)
	}
}

func TestModelFilter(t *testing.T) {
	f := modelFilter{AllowModels: []string{"m1"}}
	if !f.allows("m1", protocol.KindChat) {
		t.Fatal("m1 should be allowed")
	}
	if f.allows("m2", protocol.KindChat) {
		t.Fatal("m2 should be denied")
	}
	f = modelFilter{DenyModels: []string{"m2"}}
	if f.allows("m2", protocol.KindChat) {
		t.Fatal("denied model passed")
	}
	f = modelFilter{AllowKinds: []string{"video"}}
	if f.allows("m1", protocol.KindChat) {
		t.Fatal("kind filter not applied")
	}
	if !f.allows("m1", protocol.KindVideo) {
		t.Fatal("video should pass")
	}
}

func TestEligibleFiltersStatusCooldownExclude(t *testing.T) {
	s := &Selector{cache: map[string][]*Key{
		"p": {
			{ID: "a", ProviderID: "p", Status: "active", Weight: 1},
			{ID: "b", ProviderID: "p", Status: "active", Weight: 1, CooldownUntil: time.Now().Add(time.Minute)},
			{ID: "c", ProviderID: "p", Status: "disabled", Weight: 1},
			{ID: "d", ProviderID: "p", Status: "active", Weight: 1},
		},
	}, rpm: map[string]*rpmWindow{}, rnd: randForTest()}
	got := s.eligible(SelectReq{ProviderID: "p", Exclude: map[string]bool{"d": true}})
	if len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("eligible wrong: %+v", got)
	}
}

func TestRPMWindow(t *testing.T) {
	s := &Selector{rpm: map[string]*rpmWindow{}}
	for i := 0; i < 5; i++ {
		s.CountRPM("k")
	}
	if n := s.rpmCount("k"); n != 5 {
		t.Fatalf("rpm %d", n)
	}
	// Expire all stamps.
	w := s.rpm["k"]
	w.mu.Lock()
	for i := range w.stamps {
		w.stamps[i] = time.Now().Add(-2 * time.Minute)
	}
	w.mu.Unlock()
	if n := s.rpmCount("k"); n != 0 {
		t.Fatalf("expired stamps counted: %d", n)
	}
}

func TestPickPopsCandidate(t *testing.T) {
	s := &Selector{rnd: randForTest()}
	list := []*Key{{ID: "a", Weight: 1}, {ID: "b", Weight: 1}, {ID: "c", Weight: 1}}
	seen := map[string]bool{}
	for len(list) > 0 {
		k, rest := s.pick(list)
		if seen[k.ID] {
			t.Fatalf("duplicate pick %s", k.ID)
		}
		seen[k.ID] = true
		if len(rest) != len(list)-1 {
			t.Fatal("pick must remove exactly one")
		}
		list = rest
	}
	if len(seen) != 3 {
		t.Fatal("not all keys picked")
	}
}

func TestAcquireNoKeysConfigured(t *testing.T) {
	s := &Selector{
		cache: map[string][]*Key{"p": {}},
		rpm:   map[string]*rpmWindow{}, rnd: randForTest(),
	}
	_, _, err := s.Acquire(context.Background(), SelectReq{ProviderID: "p"})
	ge := protocol.AsGateway(err, "x")
	if ge == nil || ge.Code != "no_provider_key" || ge.HTTPStatus != 503 {
		t.Fatalf("expected no_provider_key/503, got %+v", ge)
	}
}

func TestAcquireWhenAllKeysCooling(t *testing.T) {
	s := &Selector{
		cache: map[string][]*Key{"p": {
			{ID: "a", ProviderID: "p", Status: "active", Weight: 1, CooldownUntil: time.Now().Add(time.Minute)},
		}},
		rpm: map[string]*rpmWindow{}, rnd: randForTest(),
	}
	_, _, err := s.Acquire(context.Background(), SelectReq{ProviderID: "p"})
	ge := protocol.AsGateway(err, "x")
	if ge == nil || ge.Code != "key_pool_exhausted" {
		t.Fatalf("expected key_pool_exhausted, got %+v", ge)
	}
}

func TestLocalLeaseCountsAndFrees(t *testing.T) {
	s := &Selector{
		cache:      map[string][]*Key{"p": {{ID: "k", ProviderID: "p", Status: "active", Weight: 1, MaxConcurrency: 2}}},
		rpm:        map[string]*rpmWindow{},
		rnd:        randForTest(),
		localLease: true,
		leaseCount: map[string]int{},
		instance:   "test",
	}
	ctx := context.Background()
	_, l1, err := s.Acquire(ctx, SelectReq{ProviderID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	_, l2, err := s.Acquire(ctx, SelectReq{ProviderID: "p"})
	if err != nil {
		t.Fatal(err)
	}
	// Both slots are taken; a third request must be refused without a database
	// round trip.
	if _, _, err := s.Acquire(ctx, SelectReq{ProviderID: "p"}); err == nil {
		t.Fatal("overcommitted a local lease")
	}
	l1.Release()
	// Releasing is idempotent and frees exactly one slot.
	l1.Release()
	if _, l3, err := s.Acquire(ctx, SelectReq{ProviderID: "p"}); err != nil {
		t.Fatalf("released slot not reusable: %v", err)
	} else {
		l3.Release()
	}
	l2.Release()
	if s.leaseCount["k"] != 0 {
		t.Fatalf("lease count leaked: %d", s.leaseCount["k"])
	}
}
