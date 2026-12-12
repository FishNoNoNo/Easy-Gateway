// Package billing turns declared prices plus usage into integer micro-USD.
// Spec prices are written in the declared currency per unit; ResolvedPricing is
// micro-USD per unit, so conversion happens once, here.
package billing

import (
	"math"
	"sort"
	"strings"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
)

// ResolvedPricing is the post-conversion price table. Per-token prices are
// micro-USD per token and stay fractional: a price below 0.5 micro-USD/token
// (under $0.50 per million tokens) would round to zero as an integer, and most
// cheap models sit there. Per-unit prices (image, second, char, request) are
// whole micro-USD and stay integers.
type ResolvedPricing struct {
	InputPerMTok       float64
	OutputPerMTok      float64
	CachedInputPerMTok float64
	CacheWritePerMTok  float64
	ReasoningPerMTok   float64
	PerImage           map[string]int64
	PerSecond          int64
	PerChar            int64
	PerRequest         int64
	PerUnit            *PerUnitPrice
	RefundOnFailure    bool
}

// PerUnitPrice is one custom dimension.
type PerUnitPrice struct {
	Name       string
	Price      int64
	UsageField string
}

// IsZero reports whether every dimension is unset.
func (p *ResolvedPricing) IsZero() bool {
	return p == nil || (p.InputPerMTok == 0 && p.OutputPerMTok == 0 &&
		p.CachedInputPerMTok == 0 && p.CacheWritePerMTok == 0 &&
		p.ReasoningPerMTok == 0 && len(p.PerImage) == 0 && p.PerSecond == 0 &&
		p.PerChar == 0 && p.PerRequest == 0 && p.PerUnit == nil)
}

// ImagePrice resolves the per-image price for a size key: exact match, then
// the bare size before '/'. Unknown sizes fall back to the cheapest tier.
func (p *ResolvedPricing) ImagePrice(size string) int64 {
	if p == nil || len(p.PerImage) == 0 {
		return 0
	}
	if v, ok := p.PerImage[size]; ok {
		return v
	}
	if i := strings.IndexByte(size, '/'); i > 0 {
		if v, ok := p.PerImage[size[:i]]; ok {
			return v
		}
	}
	keys := make([]string, 0, len(p.PerImage))
	for k := range p.PerImage {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	cheapest := p.PerImage[keys[0]]
	for _, k := range keys[1:] {
		if v := p.PerImage[k]; v < cheapest {
			cheapest = v
		}
	}
	return cheapest
}

// Compute returns the cost in micro-USD plus a per-dimension breakdown.
// normalInput = input - cached - cacheWrite, clamped to zero.
func Compute(p *ResolvedPricing, u protocol.Usage) (int64, map[string]int64) {
	if p == nil {
		return 0, nil
	}
	breakdown := map[string]int64{}
	add := func(name string, v int64) {
		if v != 0 {
			breakdown[name] += v
		}
	}
	// Per-token prices are fractional micro-USD, so each dimension is rounded
	// once after multiplying; the sum of the rounded dimensions is the charge.
	addTok := func(name string, tokens int64, price float64) {
		if tokens != 0 && price != 0 {
			add(name, RoundMicros(float64(tokens)*price))
		}
	}

	normal := u.Input - u.Cached - u.CacheWrite
	if normal < 0 {
		normal = 0
	}
	// Prices are micro-USD per token (USD/1M token numerically equal).
	addTok("input", normal, p.InputPerMTok)
	addTok("cached", u.Cached, p.CachedInputPerMTok)
	addTok("cache_write", u.CacheWrite, p.CacheWritePerMTok)
	addTok("output", u.Output, p.OutputPerMTok)
	addTok("reasoning", u.Reasoning, p.ReasoningPerMTok)
	add("images", u.Images*p.ImagePrice(u.ImageSize))
	add("duration", int64(math.Round(u.Duration*float64(p.PerSecond))))
	add("chars", u.Chars*p.PerChar)
	if u.PerRequest != 0 {
		add("request", u.PerRequest*p.PerRequest)
	}
	if p.PerUnit != nil {
		if v, ok := u.Units[p.PerUnit.UsageField]; ok {
			add("unit:"+p.PerUnit.Name, int64(math.Round(v*float64(p.PerUnit.Price))))
		}
	}

	var total int64
	for _, v := range breakdown {
		total += v
	}
	return total, breakdown
}

// Snapshot is the immutable price record attached to a request.
type Snapshot struct {
	ProviderID  string
	ModelID     string
	PricingJSON []byte // original price as written, for the DB
	Pricing       *ResolvedPricing
	PricingFXRate float64 // declared-currency-per-USD rate used for conversion
	Currency      string  // declared currency
	FXRate        float64 // USD->display currency rate, 0 when USD
	Display       string  // display currency chosen by the user
	CapturedAt    int64
}

// RoundMicros rounds a float to the nearest integer micro-USD.
func RoundMicros(v float64) int64 { return int64(math.Round(v)) }
