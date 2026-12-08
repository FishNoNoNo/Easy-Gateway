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

// ResolvedPricing is the post-conversion price table. All values are micro-USD
// per unit, rounded to integers.
type ResolvedPricing struct {
	InputPerMTok       int64
	OutputPerMTok      int64
	CachedInputPerMTok int64
	CacheWritePerMTok  int64
	ReasoningPerMTok   int64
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

	normal := u.Input - u.Cached - u.CacheWrite
	if normal < 0 {
		normal = 0
	}
	// Prices are micro-USD per token (USD/1M token numerically equal).
	add("input", normal*p.InputPerMTok)
	add("cached", u.Cached*p.CachedInputPerMTok)
	add("cache_write", u.CacheWrite*p.CacheWritePerMTok)
	add("output", u.Output*p.OutputPerMTok)
	add("reasoning", u.Reasoning*p.ReasoningPerMTok)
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
