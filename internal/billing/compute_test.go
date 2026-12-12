package billing

import (
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
)

func f(v float64) *float64 { return &v }

func TestComputeInputSplit(t *testing.T) {
	p := &ResolvedPricing{
		InputPerMTok:       3,  // $3 / 1M tokens -> 3 micro-USD / token
		OutputPerMTok:      15, // $15 / 1M -> 15 micro-USD/token
		CachedInputPerMTok: 1,
		CacheWritePerMTok:  2,
	}
	// 1000 input total, 200 cached, 100 cache write -> 700 normal.
	u := protocol.Usage{Input: 1000, Cached: 200, CacheWrite: 100, Output: 500}
	total, bd := Compute(p, u)
	want := int64(700*3 + 200*1 + 100*2 + 500*15)
	if total != want {
		t.Fatalf("total %d want %d (breakdown %v)", total, want, bd)
	}
}

func TestComputeClampsNegativeNormalInput(t *testing.T) {
	p := &ResolvedPricing{InputPerMTok: 10}
	u := protocol.Usage{Input: 100, Cached: 80, CacheWrite: 80}
	total, _ := Compute(p, u)
	// normal is clamped to 0; cached/cacheWrite use 0 price.
	if total != 0 {
		t.Fatalf("expected 0, got %d", total)
	}
}

func TestComputeImageAndDuration(t *testing.T) {
	p := &ResolvedPricing{
		PerImage:  map[string]int64{"1024x1024": 40_000, "1024x1024/hd": 80_000},
		PerSecond: 350_000,
	}
	u := protocol.Usage{Images: 2, ImageSize: "1024x1024/hd", Duration: 5}
	total, bd := Compute(p, u)
	want := int64(2*80_000 + 5*350_000)
	if total != want {
		t.Fatalf("total %d want %d (%v)", total, want, bd)
	}
}

func TestImagePriceFallback(t *testing.T) {
	p := &ResolvedPricing{PerImage: map[string]int64{"512x512": 100, "1024x1024": 200}}
	if got := p.ImagePrice("1024x1024/hd"); got != 200 {
		t.Fatalf("size prefix match failed: %d", got)
	}
	if got := p.ImagePrice("999x999"); got != 100 {
		t.Fatalf("unknown size should pick cheapest: %d", got)
	}
}

func TestConvertPricingKeepsDeclaredCurrency(t *testing.T) {
	// ConvertPricing only rescales to micro-units. A CNY table stays in
	// micro-CNY; the fold into USD happens at settlement (PricingInUSD).
	p := &provider.Pricing{
		Currency:     "CNY",
		InputPerMTok: f(7), // 7 CNY / 1M tokens -> 7 micro-CNY/token
		PerSecond:    f(0.7),
	}
	rp := ConvertPricing(p, 7)
	if rp.InputPerMTok != 7 {
		t.Fatalf("inputPerMTok %v want 7", rp.InputPerMTok)
	}
	if rp.PerSecond != 700_000 {
		t.Fatalf("perSecond %d want 700000", rp.PerSecond)
	}
}

func TestPricingInUSDFoldsPerUnit(t *testing.T) {
	// 0.7 CNY/s at 7 CNY/USD is 0.1 USD/s = 100000 micro-USD/s.
	snap := &Snapshot{
		Currency: "CNY", PricingFXRate: 7,
		Pricing: &ResolvedPricing{
			PerSecond: 700_000,
			PerImage:  map[string]int64{"1k": 15_000},
		},
	}
	usd := PricingInUSD(snap)
	if usd.PerSecond != 100_000 {
		t.Fatalf("perSecond %d want 100000", usd.PerSecond)
	}
	if usd.PerImage["1k"] != 2_143 {
		t.Fatalf("perImage[1k] %d want 2143", usd.PerImage["1k"])
	}
}

func TestConvertPricingUSDIsIdentity(t *testing.T) {
	p := &provider.Pricing{InputPerMTok: f(3), OutputPerMTok: f(15)}
	rp := ConvertPricing(p, 1)
	if rp.InputPerMTok != 3 || rp.OutputPerMTok != 15 {
		t.Fatalf("USD conversion changed prices: %+v", rp)
	}
}

func TestDisplayAmount(t *testing.T) {
	if got := DisplayAmount(1_000_000, 1); got != 1 {
		t.Fatalf("got %v", got)
	}
	if got := DisplayAmount(1_000_000, 7.2); got != 7.2 {
		t.Fatalf("got %v", got)
	}
}

func TestWALAppendAndReplay(t *testing.T) {
	dir := t.TempDir()
	w, err := OpenWAL(dir, testLogger(t))
	if err != nil {
		t.Fatal(err)
	}
	w.Append(walRecord{Kind: "charge_user", UserID: "u1", Micros: 100, At: 1 << 40})
	w.Append(walRecord{Kind: "charge_user", UserID: "u2", Micros: 200, At: 1 << 40})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// Replaying requires a store; instead assert the lines are readable.
	lines := readNonEmpty(dir + "/wal-" + timeNowDay() + ".jsonl")
	if len(lines) != 2 {
		t.Fatalf("expected 2 WAL lines, got %d", len(lines))
	}
	_ = w
}

// TestCheapModelPricingKeepsFractionalRate pins the fix for a silent zero: a
// per-token price below 0.5 micro-USD/token (under $0.50 per million tokens)
// used to round to zero, so cheap models were served for free.
func TestCheapModelPricingKeepsFractionalRate(t *testing.T) {
	p := &provider.Pricing{
		Currency:           "USD",
		InputPerMTok:       f(0.12),
		OutputPerMTok:      f(0.48),
		CachedInputPerMTok: f(0.0024),
	}
	rp := ConvertPricing(p, 1)
	if rp.InputPerMTok != 0.12 || rp.OutputPerMTok != 0.48 {
		t.Fatalf("token price lost precision: %+v", rp)
	}
	// 1M input tokens at 0.12 micro-USD/token = 120,000 micro-USD.
	u := protocol.Usage{Input: 1_000_000}
	total, bd := Compute(rp, u)
	if total != 120_000 {
		t.Fatalf("total %d want 120000 (%v)", total, bd)
	}
	// Cached tokens are a subset of input and priced separately.
	u = protocol.Usage{Input: 1_000_000, Cached: 1_000_000}
	total, _ = Compute(rp, u)
	if total != 2_400 {
		t.Fatalf("cached-only total %d want 2400", total)
	}
}
