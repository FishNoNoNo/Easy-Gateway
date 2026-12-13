package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

// Service resolves prices, records snapshots, and drives reserve/settle.
type Service struct {
	store *store.Store
	log   *slog.Logger
	wal   *WAL

	mu         sync.RWMutex
	fxCache    map[string]fxEntry
	priceCache map[string]priceEntry
}

type fxEntry struct {
	rate     float64
	captured time.Time
}

type priceEntry struct {
	snapshot *Snapshot
	expires  time.Time
	// adapterPricing is the adapter-declared price the snapshot was built from.
	// A cached snapshot is only reusable while the adapter still declares the
	// same price: a hot-reloaded adapter with a new price must not serve the old
	// rate until the TTL expires.
	adapterPricing *provider.Pricing
}

// NewService constructs a billing service.
func NewService(st *store.Store, log *slog.Logger, walDir string) (*Service, error) {
	w, err := OpenWAL(walDir, log)
	if err != nil {
		return nil, err
	}
	return &Service{
		store:      st,
		log:        log,
		wal:        w,
		fxCache:    map[string]fxEntry{},
		priceCache: map[string]priceEntry{},
	}, nil
}

// WAL exposes the write-ahead log for the replayer goroutine.
func (s *Service) WAL() *WAL { return s.wal }

// ResolveInput is what the engine knows when it needs a price. A price override
// is keyed by the provider/model pair.
type ResolveInput struct {
	ProviderID  string
	ModelID     string
	SpecPricing *provider.Pricing
	Display     string // USD | CNY; empty means USD
}

// Resolve builds a price snapshot: operator override > adapter declaration >
// zero.
//
// The result is cached briefly — overrides and the adapter price alike — so the
// three Resolve calls one request makes (pricing doc, currency, settle) and the
// steady stream of requests to the same model share one query.
func (s *Service) Resolve(ctx context.Context, in ResolveInput) (*Snapshot, error) {
	// Normalise before touching the cache: the stored snapshot always carries
	// the resolved display currency, so an empty request must compare equal to
	// "USD" or every call misses.
	display := in.Display
	if display == "" {
		display = "USD"
	}
	cacheKey := in.ProviderID + "/" + in.ModelID
	if v, ok := s.cachedSnapshot(cacheKey, in.SpecPricing, display); ok {
		return v, nil
	}

	var pricingJSON []byte
	var p *provider.Pricing
	var currency string

	ov, err := s.store.LatestPriceOverride(ctx, in.ProviderID, in.ModelID)
	switch {
	case err == nil:
		p = &provider.Pricing{}
		if e := json.Unmarshal(ov.Pricing, p); e != nil {
			return nil, fmt.Errorf("override pricing: %w", e)
		}
		pricingJSON = ov.Pricing
		currency = p.Currency
	case errors.Is(err, store.ErrNotFound):
		p = in.SpecPricing
		if p == nil {
			p = &provider.Pricing{}
		}
		pricingJSON, _ = json.Marshal(p)
		currency = p.Currency
	default:
		return nil, err
	}
	if currency == "" {
		currency = "USD"
	}

	// fx_rates stores 1 base = Rate quote. "currency per USD" is what converts
	// an amount written in `currency` into USD: for CNY that is the USD->CNY
	// rate; for anything else it is the inverse of currency->USD.
	//
	// A missing rate is not fatal here. Pricing and ctx.pricing use the model's
	// own currency, so a rate is only needed when settlement folds the amount
	// into the USD ledger; failing this early used to zero out the charge
	// silently. The conversion call reports the missing rate instead.
	var pfRate float64 = 1
	if currency != "USD" {
		pfRate = 0
		if curPerUSD, err := s.fxRate(ctx, "USD", currency); err == nil && curPerUSD > 0 {
			pfRate = curPerUSD
		} else if usdPerCur, err2 := s.fxRate(ctx, currency, "USD"); err2 == nil && usdPerCur > 0 {
			pfRate = 1 / usdPerCur
		}
	}
	display = in.Display
	if display == "" {
		display = "USD"
	}
	var dispRate float64
	if display != "USD" {
		dispRate, err = s.fxRate(ctx, "USD", display)
		if err != nil {
			return nil, err
		}
	}

	snap := &Snapshot{
		ProviderID:    in.ProviderID,
		ModelID:       in.ModelID,
		PricingJSON:   pricingJSON,
		Pricing:       ConvertPricing(p, pfRate),
		PricingFXRate: pfRate,
		Currency:      currency,
		FXRate:        dispRate,
		Display:       display,
		CapturedAt:    time.Now().UnixMilli(),
	}
	s.storeSnapshot(cacheKey, snap, in.SpecPricing)
	return snap, nil
}

func hasOverride(ov *store.PriceOverride) bool { return ov != nil }

// cachedSnapshot returns a cached price snapshot when it is still fresh, was
// built from the same adapter price, and answers the same display currency.
// Caching the no-override case matters more than the override one: it is the
// common path, and without it every request pays a price_overrides SELECT.
func (s *Service) cachedSnapshot(key string, specPricing *provider.Pricing, display string) (*Snapshot, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.priceCache[key]
	if !ok || time.Now().After(e.expires) {
		return nil, false
	}
	if e.snapshot.Display != display {
		return nil, false
	}
	if !samePricing(e.adapterPricing, specPricing) {
		return nil, false
	}
	return e.snapshot, true
}

func (s *Service) storeSnapshot(key string, snap *Snapshot, specPricing *provider.Pricing) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.priceCache[key] = priceEntry{
		snapshot: snap, expires: time.Now().Add(time.Minute),
		adapterPricing: specPricing,
	}
}

// samePricing reports whether two adapter price declarations are equal. A
// pointer match is the common case (the spec is immutable until reload); a
// reloaded spec with the same price must not invalidate the cache.
func samePricing(a, b *provider.Pricing) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return string(ab) == string(bb)
}

func (s *Service) fxRate(ctx context.Context, base, quote string) (float64, error) {
	if base == quote {
		return 1, nil
	}
	key := base + "/" + quote
	s.mu.RLock()
	e, ok := s.fxCache[key]
	s.mu.RUnlock()
	if ok && time.Since(e.captured) < time.Minute {
		return e.rate, nil
	}
	r, err := s.store.LatestFXRate(ctx, base, quote)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			if base == "USD" || quote == "USD" {
				return 1, nil
			}
			return 0, fmt.Errorf("no fx rate for %s", key)
		}
		return 0, err
	}
	s.mu.Lock()
	s.fxCache[key] = fxEntry{rate: r.Rate, captured: time.Now()}
	s.mu.Unlock()
	return r.Rate, nil
}

// InvalidatePriceCache drops the override cache (admin price change).
func (s *Service) InvalidatePriceCache() {
	s.mu.Lock()
	s.priceCache = map[string]priceEntry{}
	s.fxCache = map[string]fxEntry{}
	s.mu.Unlock()
}

// SettleInput describes one settlement.
type SettleInput struct {
	Request *store.Request
	UserID  string
	KeyID   string // gateway key
	Delta   int64  // actual - reserved; signed
	Actual  int64
}

// Settle applies the delta to the user's and key's used_micros and marks the
// request settled. It is idempotent at the caller via billing_state.
func (s *Service) Settle(ctx context.Context, in SettleInput) error {
	if in.Delta != 0 {
		ok, err := s.store.ChargeUser(ctx, in.UserID, in.Delta)
		if err != nil {
			s.wal.Append(walRecord{Kind: "charge_user", UserID: in.UserID, Micros: in.Delta, At: time.Now().UnixMilli()})
			return err
		}
		if !ok {
			// Overdraft: record it, do not block the response.
			in.Request.ErrorScope = string(protocol.ScopeClient)
			s.log.Warn("quota overdraft on settle", "user_id", in.UserID, "delta", in.Delta)
		}
		if in.KeyID != "" {
			if _, err := s.store.ChargeGatewayKey(ctx, in.KeyID, in.Delta); err != nil {
				s.wal.Append(walRecord{Kind: "charge_key", KeyID: in.KeyID, Micros: in.Delta, At: time.Now().UnixMilli()})
				return err
			}
		}
	}
	in.Request.CostMicros = in.Actual
	in.Request.BillingState = "settled"
	return nil
}

// Reserve atomically holds micros for a user and, when keyID is set, for the
// gateway key too. It returns false when either quota would be exceeded.
func (s *Service) Reserve(ctx context.Context, userID, keyID string, micros int64) (bool, error) {
	if micros <= 0 {
		return true, nil
	}
	ok, err := s.store.ChargeUser(ctx, userID, micros)
	if err != nil || !ok {
		return ok, err
	}
	if keyID == "" {
		return true, nil
	}
	ok, err = s.store.ChargeGatewayKey(ctx, keyID, micros)
	if err != nil || !ok {
		// Undo the user hold so the reservation is all-or-nothing.
		if _, rerr := s.store.ChargeUser(ctx, userID, -micros); rerr != nil {
			s.wal.Append(walRecord{Kind: "charge_user", UserID: userID, Micros: -micros, At: time.Now().UnixMilli()})
		}
		if err != nil {
			return false, err
		}
		return false, nil
	}
	return true, nil
}

// Refund returns reserved micros.
func (s *Service) Refund(ctx context.Context, userID, keyID string, micros int64) error {
	if micros <= 0 {
		return nil
	}
	if _, err := s.store.ChargeUser(ctx, userID, -micros); err != nil {
		s.wal.Append(walRecord{Kind: "charge_user", UserID: userID, Micros: -micros, At: time.Now().UnixMilli()})
		return err
	}
	if keyID != "" {
		if _, err := s.store.ChargeGatewayKey(ctx, keyID, -micros); err != nil {
			s.wal.Append(walRecord{Kind: "charge_key", KeyID: keyID, Micros: -micros, At: time.Now().UnixMilli()})
			return err
		}
	}
	return nil
}

// ---- WAL: local queue for settlements that failed because the DB was down.

// walRecord is one pending charge.
type walRecord struct {
	Kind   string `json:"kind"` // charge_user | charge_key
	UserID string `json:"user_id,omitempty"`
	KeyID  string `json:"key_id,omitempty"`
	Micros int64  `json:"micros"`
	At     int64  `json:"at"`
}

// WAL is an append-only JSON-lines queue, rotated daily.
type WAL struct {
	dir string
	log *slog.Logger
	mu  sync.Mutex
	f   *os.File
	day string
}

// OpenWAL opens (creating if needed) the WAL directory.
func OpenWAL(dir string, log *slog.Logger) (*WAL, error) {
	if dir == "" {
		dir = "billing.wal"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &WAL{dir: dir, log: log}, nil
}

// Append writes a record. Failures are logged, not propagated: losing a WAL
// line is less harmful than failing the user's response.
func (w *WAL) Append(rec walRecord) {
	w.mu.Lock()
	defer w.mu.Unlock()
	day := time.Now().UTC().Format("20060102")
	if w.f == nil || w.day != day {
		if w.f != nil {
			w.f.Close()
		}
		f, err := os.OpenFile(filepath.Join(w.dir, "wal-"+day+".jsonl"),
			os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			w.log.Error("open billing WAL", "err", err)
			return
		}
		w.f, w.day = f, day
	}
	b, _ := json.Marshal(rec)
	if _, err := w.f.Write(append(b, '\n')); err != nil {
		w.log.Error("append billing WAL", "err", err)
	}
}

// Replay drains every WAL file, re-applying charges. Records younger than
// maxAge are replayed; older ones are discarded.
func (w *WAL) Replay(ctx context.Context, st *store.Store, maxAge time.Duration) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return 0, err
	}
	total := 0
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".jsonl" {
			continue
		}
		path := filepath.Join(w.dir, e.Name())
		ok, err := w.replayFile(ctx, st, path, cutoff)
		if err != nil {
			return total, err
		}
		total += ok
		if ok == len(readNonEmpty(path)) {
			_ = os.Remove(path)
		}
	}
	return total, nil
}

func readNonEmpty(path string) [][]byte {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out [][]byte
	for _, line := range splitLines(b) {
		if len(line) > 0 {
			out = append(out, line)
		}
	}
	return out
}

func (w *WAL) replayFile(ctx context.Context, st *store.Store, path string, cutoff time.Time) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, line := range splitLines(b) {
		if len(line) == 0 {
			continue
		}
		var rec walRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.At < cutoff.UnixMilli() {
			n++
			continue // expired; drop
		}
		switch rec.Kind {
		case "charge_user":
			if _, err := st.ChargeUser(ctx, rec.UserID, rec.Micros); err != nil {
				return n, err
			}
		case "charge_key":
			if _, err := st.ChargeGatewayKey(ctx, rec.KeyID, rec.Micros); err != nil {
				return n, err
			}
		}
		n++
	}
	return n, nil
}

func splitLines(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i := 0; i < len(b); i++ {
		if b[i] == '\n' {
			out = append(out, b[start:i])
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

// Close flushes and closes the WAL file.
func (w *WAL) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f != nil {
		err := w.f.Close()
		w.f = nil
		return err
	}
	return nil
}

// RunReplayer periodically drains the WAL.
func (s *Service) RunReplayer(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := s.wal.Replay(ctx, s.store, 24*time.Hour); err != nil {
				s.log.Warn("billing WAL replay failed", "err", err)
			} else if n > 0 {
				s.log.Info("billing WAL replayed", "records", n)
			}
		}
	}
}

// ConvertPricing turns declared prices into micro-units of the price's own
// declared currency. A CNY price of 0.7 per second becomes 700000 (百万分之一元),
// not micro-USD: the model's currency is the unit of the whole model, and
// ctx.pricing / ctx.reserve / beforeSettle all speak it. Conversion to USD
// happens once, at settlement (ComputeAsUSD).
//
// currencyPerUSD is now unused and kept only to avoid churn at call sites.
func ConvertPricing(p *provider.Pricing, currencyPerUSD float64) *ResolvedPricing {
	if p == nil {
		return &ResolvedPricing{RefundOnFailure: true}
	}
	if currencyPerUSD <= 0 {
		currencyPerUSD = 1
	}
	// perMTok prices are per million tokens, micro-per-token numerically equals
	// per-million, so the value passes through untouched. Token prices stay
	// fractional: rounding them to integers would zero out every model priced
	// below $0.50/Mtok.
	toMicro := func(v *float64) float64 {
		if v == nil {
			return 0
		}
		return *v
	}
	toPerUnit := func(v *float64) int64 {
		if v == nil {
			return 0
		}
		return RoundMicros(*v * 1e6)
	}
	rp := &ResolvedPricing{
		InputPerMTok:       toMicro(p.InputPerMTok),
		OutputPerMTok:      toMicro(p.OutputPerMTok),
		CachedInputPerMTok: toMicro(p.CachedInputPerMTok),
		CacheWritePerMTok:  toMicro(p.CacheWritePerMTok),
		ReasoningPerMTok:   toMicro(p.ReasoningPerMTok),
		PerSecond:          toPerUnit(p.PerSecond),
		PerChar:            toPerUnit(p.PerChar),
		PerRequest:         toPerUnit(p.PerRequest),
		RefundOnFailure:    true,
	}
	if p.RefundOnFailure != nil {
		rp.RefundOnFailure = *p.RefundOnFailure
	}
	if len(p.PerImage) > 0 {
		rp.PerImage = make(map[string]int64, len(p.PerImage))
		for k, v := range p.PerImage {
			rp.PerImage[k] = RoundMicros(v * 1e6)
		}
	}
	if p.PerUnit != nil {
		rp.PerUnit = &PerUnitPrice{
			Name:       p.PerUnit.Name,
			Price:      RoundMicros(p.PerUnit.Price * 1e6),
			UsageField: p.PerUnit.UsageField,
		}
	}
	return rp
}

// ComputeInCurrency applies a price table that is written in the model's own
// currency. The result is in that currency's micro-units, which is what
// ctx.reserve and beforeSettle quotes carry.
func ComputeInCurrency(p *ResolvedPricing, u protocol.Usage) int64 {
	total, _ := Compute(p, u)
	return total
}

// PricingInUSD folds a model-currency price table into micro-USD per unit.
// Converting unit by unit (not the total) keeps the charge consistent with the
// per-unit prices ctx.pricing showed the adapter.
func PricingInUSD(s *Snapshot) *ResolvedPricing {
	if s == nil || s.Pricing == nil {
		return nil
	}
	if s.Currency == "" || s.Currency == "USD" || s.PricingFXRate <= 0 {
		return s.Pricing
	}
	r := s.PricingFXRate
	fold := func(v int64) int64 { return RoundMicros(float64(v) / r) }
	foldTok := func(v float64) float64 { return v / r }
	out := &ResolvedPricing{
		InputPerMTok:       foldTok(s.Pricing.InputPerMTok),
		OutputPerMTok:      foldTok(s.Pricing.OutputPerMTok),
		CachedInputPerMTok: foldTok(s.Pricing.CachedInputPerMTok),
		CacheWritePerMTok:  foldTok(s.Pricing.CacheWritePerMTok),
		ReasoningPerMTok:   foldTok(s.Pricing.ReasoningPerMTok),
		PerSecond:          fold(s.Pricing.PerSecond),
		PerChar:            fold(s.Pricing.PerChar),
		PerRequest:         fold(s.Pricing.PerRequest),
		RefundOnFailure:    s.Pricing.RefundOnFailure,
	}
	if s.Pricing.PerImage != nil {
		out.PerImage = make(map[string]int64, len(s.Pricing.PerImage))
		for k, v := range s.Pricing.PerImage {
			out.PerImage[k] = fold(v)
		}
	}
	if s.Pricing.PerUnit != nil {
		out.PerUnit = &PerUnitPrice{
			Name:       s.Pricing.PerUnit.Name,
			Price:      fold(s.Pricing.PerUnit.Price),
			UsageField: s.Pricing.PerUnit.UsageField,
		}
	}
	return out
}

// ToUSD converts an amount written in `currency` (micro-units of that
// currency) into micro-USD. It is the single fold point: ctx.pricing, ctx.reserve
// and beforeSettle quotes are all in the model's currency, so every one of them
// lands here before touching the USD ledger.
//
// It returns the rate it applied (currency-per-USD, 1 for USD) so the caller
// can record it on the request row as pricing_fx_rate.
func (s *Service) ToUSD(ctx context.Context, currency string, micros int64, fallbackRate float64) (int64, float64, error) {
	if micros == 0 {
		return 0, 1, nil
	}
	if currency == "" || currency == "USD" {
		return micros, 1, nil
	}
	// The snapshot already resolved the rate at pricing time; reuse it so the
	// price a request was quoted at is the price it settles at.
	curPerUSD := fallbackRate
	if curPerUSD <= 0 {
		var err error
		curPerUSD, err = s.fxRate(ctx, "USD", currency)
		if err != nil || curPerUSD <= 0 {
			usdPerCur, err2 := s.fxRate(ctx, currency, "USD")
			if err2 != nil || usdPerCur <= 0 {
				return 0, 0, fmt.Errorf("no fx rate for %s->USD", currency)
			}
			curPerUSD = 1 / usdPerCur
		}
	}
	return RoundMicros(float64(micros) / curPerUSD), curPerUSD, nil
}

// QuoteMicroUSD is ToUSD without a snapshot rate. Kept for callers that have
// no price snapshot in hand.
func (s *Service) QuoteMicroUSD(ctx context.Context, currency string, micros int64) (int64, float64, error) {
	return s.ToUSD(ctx, currency, micros, 0)
}

// DisplayAmount converts micro-USD to a display-currency amount.
func DisplayAmount(micros int64, fxRate float64) float64 {
	v := float64(micros) / 1e6
	if fxRate > 0 {
		v *= fxRate
	}
	return math.Round(v*1e6) / 1e6
}
