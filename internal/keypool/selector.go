// Package keypool selects provider keys, manages cross-instance concurrency
// leases, cooldowns, and per-key RPM windows.
package keypool

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand"
	"sync"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/notify"
	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/secure"
	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

// ErrExhausted means no key in the pool can serve the request right now.
var ErrExhausted = errors.New("key_pool_exhausted")

// Key is a decrypted provider key ready for use.
type Key struct {
	ID             string
	ProviderID     string
	Label          string
	Secret         string
	Config         map[string]any
	Weight         int
	MaxConcurrency int
	RPMLimit       int
	Status         string
	CooldownUntil  time.Time
	ModelFilter    modelFilter
}

// modelFilter is the parsed model_filter_json.
type modelFilter struct {
	AllowModels []string `json:"allowModels"`
	DenyModels  []string `json:"denyModels"`
	AllowKinds  []string `json:"allowKinds"`
}

func (f modelFilter) allows(modelID string, kind protocol.Kind) bool {
	if len(f.AllowModels) > 0 {
		ok := false
		for _, m := range f.AllowModels {
			if m == modelID {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, m := range f.DenyModels {
		if m == modelID {
			return false
		}
	}
	if len(f.AllowKinds) > 0 {
		ok := false
		for _, k := range f.AllowKinds {
			if k == string(kind) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// Lease is an acquired concurrency slot.
type Lease struct {
	KeyID string
	// Owner is the instance the slot row was written under. A task is created on
	// one instance and may be polled or settled on another, so whoever ends the
	// task must release by this value rather than by its own id.
	Owner string
	// Release returns the slot. Safe to call more than once.
	Release func()
	// Renew extends the DB lease (used by async jobs).
	Renew func(ctx context.Context) error
}

// Selector is the key pool.
type Selector struct {
	store    *store.Store
	box      *secure.Box
	log      *slog.Logger
	bus      *notify.Bus
	instance string
	leaseTTL time.Duration

	mu    sync.RWMutex
	cache map[string][]*Key // providerID -> keys

	rpmMu sync.Mutex
	rpm   map[string]*rpmWindow
	rnd   *rand.Rand
	rndMu sync.Mutex

	// localLease replaces the database lease with an in-process counter. It is
	// only correct for a single gateway process: with several instances the
	// database row is what keeps the pool from overcommitting a key.
	localLease bool
	leaseMu    sync.Mutex
	leaseCount map[string]int

	// static disables cooldown/disable bookkeeping for a fixed key list.
	static bool
}

type rpmWindow struct {
	mu     sync.Mutex
	stamps []time.Time
}

// Config tunes the selector.
type Config struct {
	InstanceID string
	LeaseTTL   time.Duration
	Log        *slog.Logger
	// Bus announces key state changes to other instances. Optional: without
	// it the local cache is still updated in place.
	Bus *notify.Bus
	// LocalLease keeps concurrency accounting in process memory instead of the
	// database. It removes a transaction per request but is only correct when
	// one process serves the gateway; leave it off for multi-instance deploys.
	LocalLease bool
}

// New creates a selector.
func New(st *store.Store, box *secure.Box, cfg Config) *Selector {
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = 150 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Selector{
		store: st, box: box, log: cfg.Log, instance: cfg.InstanceID, bus: cfg.Bus,
		leaseTTL: cfg.LeaseTTL, cache: map[string][]*Key{}, rpm: map[string]*rpmWindow{},
		rnd:        rand.New(rand.NewSource(time.Now().UnixNano())),
		localLease: cfg.LocalLease, leaseCount: map[string]int{},
	}
}

// NewStatic builds a selector backed by a fixed key list; leases are always
// granted.
func NewStatic(keys map[string][]*Key) *Selector {
	s := &Selector{
		cache: keys, rpm: map[string]*rpmWindow{},
		rnd: rand.New(rand.NewSource(1)), instance: "static", static: true,
		localLease: true, leaseCount: map[string]int{},
	}
	return s
}

// Reload refreshes the cache for one provider (or all when providerID is "").
func (s *Selector) Reload(ctx context.Context, providerID string) error {
	if s.store == nil {
		return nil
	}
	rows, err := s.store.ListProviderKeys(ctx, providerID)
	if err != nil {
		return err
	}
	byProvider := map[string][]*Key{}
	for _, r := range rows {
		k, err := s.toKey(r)
		if err != nil {
			s.log.Error("decrypt provider key", "key_id", r.ID, "err", err)
			continue
		}
		byProvider[r.ProviderID] = append(byProvider[r.ProviderID], k)
	}
	s.mu.Lock()
	if providerID == "" {
		s.cache = byProvider
	} else {
		s.cache[providerID] = byProvider[providerID]
	}
	s.mu.Unlock()
	return nil
}

func (s *Selector) toKey(r *store.ProviderKey) (*Key, error) {
	secret, err := s.box.DecryptString(r.SecretEnc)
	if err != nil {
		return nil, err
	}
	k := &Key{
		ID: r.ID, ProviderID: r.ProviderID, Label: r.Label, Secret: secret,
		Weight: r.Weight, MaxConcurrency: r.MaxConcurrency, RPMLimit: r.RPMLimit,
		Status: r.Status,
	}
	if r.CooldownUntil != nil {
		k.CooldownUntil = *r.CooldownUntil
	}
	if len(r.ModelFilter) > 0 {
		_ = json.Unmarshal(r.ModelFilter, &k.ModelFilter)
	}
	return k, nil
}

// SelectReq describes one key selection.
type SelectReq struct {
	ProviderID string
	ModelID    string
	Kind       protocol.Kind
	Exclude    map[string]bool
}

// Acquire picks a key and takes a concurrency lease. It returns
// protocol.ErrExhausted-wrapped GatewayError when the pool is empty.
func (s *Selector) Acquire(ctx context.Context, req SelectReq) (*Key, *Lease, error) {
	// Distinguish "nothing configured" (a setup error) from "everything is
	// cooling or busy" (a capacity error): the first is 503, the second 429.
	if s.totalKeys(req.ProviderID) == 0 {
		return nil, nil, protocol.NewError(protocol.ClassGateway, "no_provider_key",
			"provider "+req.ProviderID+" has no API key configured; add one in the admin UI").
			WithStatus(503).WithScope(protocol.ScopeProvider)
	}

	candidates := s.eligible(req)
	if len(candidates) == 0 {
		return nil, nil, protocol.NewError(protocol.ClassRate, "key_pool_exhausted",
			"every key for provider "+req.ProviderID+" is cooling or disabled").
			WithScope(protocol.ScopeKey)
	}
	// Try candidates in weighted-random order until one grants a lease.
	for len(candidates) > 0 {
		k, rest := s.pick(candidates)
		candidates = rest
		if k.MaxConcurrency > 0 {
			ok, err := s.acquireLease(ctx, k)
			if err != nil {
				return nil, nil, err
			}
			if !ok {
				continue // full; try the next key
			}
		}
		lease := s.makeLease(k)
		return k, lease, nil
	}
	return nil, nil, protocol.NewError(protocol.ClassRate, "key_pool_exhausted",
		"all keys are at max concurrency").WithScope(protocol.ScopeKey)
}

// acquireLease takes one concurrency slot for k. With LocalLease it is an
// in-process counter (O(1), no transaction); otherwise it is the database row
// that coordinates every instance.
func (s *Selector) acquireLease(ctx context.Context, k *Key) (bool, error) {
	if s.localLease {
		s.leaseMu.Lock()
		defer s.leaseMu.Unlock()
		if s.leaseCount[k.ID] >= k.MaxConcurrency {
			return false, nil
		}
		s.leaseCount[k.ID]++
		return true, nil
	}
	return s.store.AcquireLease(ctx, k.ID, s.instance, k.MaxConcurrency, s.leaseTTL)
}

// releaseLocal frees one in-process slot. Safe on a key that never took one.
func (s *Selector) releaseLocal(keyID string) {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	if s.leaseCount[keyID] > 0 {
		s.leaseCount[keyID]--
	}
}

func (s *Selector) makeLease(k *Key) *Lease {
	var once sync.Once
	local := s.localLease
	return &Lease{
		KeyID: k.ID,
		Owner: s.instance,
		Release: func() {
			once.Do(func() {
				if local {
					s.releaseLocal(k.ID)
					return
				}
				if s.store == nil {
					return // static selector: leases are local no-ops
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := s.store.ReleaseLease(ctx, k.ID, s.instance); err != nil {
					s.log.Warn("release key lease", "key_id", k.ID, "err", err)
				}
			})
		},
		Renew: func(ctx context.Context) error {
			if local || s.store == nil {
				return nil // an in-process slot needs no renewal
			}
			return s.store.RenewLease(ctx, k.ID, s.instance, s.leaseTTL)
		},
	}
}

// RenewLease extends a slot taken by an earlier call, addressed by the owner it
// was written under. A task renews the slot it holds from any instance, so it
// cannot use Lease.Renew on the acquiring instance's behalf.
func (s *Selector) RenewLease(ctx context.Context, keyID, owner string) error {
	if s.store == nil || keyID == "" || owner == "" {
		return nil
	}
	return s.store.RenewLease(ctx, keyID, owner, s.leaseTTL)
}

// ReleaseLease returns a slot taken by an earlier call, addressed by the owner
// it was written under. It is the cross-instance counterpart of Lease.Release:
// an instance that never acquired the slot still has to be able to free it when
// it settles the task.
func (s *Selector) ReleaseLease(ctx context.Context, keyID, owner string) error {
	if s.store == nil || keyID == "" || owner == "" {
		return nil
	}
	return s.store.ReleaseLease(ctx, keyID, owner)
}

// totalKeys counts every cached key for a provider, regardless of state.
func (s *Selector) totalKeys(providerID string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.cache[providerID])
}

// eligible returns keys currently usable for the request.
func (s *Selector) eligible(req SelectReq) []*Key {
	s.mu.RLock()
	keys := append([]*Key(nil), s.cache[req.ProviderID]...)
	s.mu.RUnlock()
	now := time.Now()
	out := make([]*Key, 0, len(keys))
	for _, k := range keys {
		if k.Status != "active" {
			continue
		}
		if !k.CooldownUntil.IsZero() && now.Before(k.CooldownUntil) {
			continue
		}
		if req.Exclude != nil && req.Exclude[k.ID] {
			continue
		}
		if !k.ModelFilter.allows(req.ModelID, req.Kind) {
			continue
		}
		if k.RPMLimit > 0 && s.rpmCount(k.ID) >= k.RPMLimit {
			continue
		}
		out = append(out, k)
	}
	return out
}

func (s *Selector) pick(list []*Key) (*Key, []*Key) {
	s.rndMu.Lock()
	defer s.rndMu.Unlock()
	total := 0
	for _, k := range list {
		w := k.Weight
		if w <= 0 {
			w = 1
		}
		total += w
	}
	n := s.rnd.Intn(total)
	for i, k := range list {
		w := k.Weight
		if w <= 0 {
			w = 1
		}
		n -= w
		if n < 0 {
			return k, append(append([]*Key{}, list[:i]...), list[i+1:]...)
		}
	}
	return list[len(list)-1], list[:len(list)-1]
}

// CountRPM records one request against a key's RPM window.
func (s *Selector) CountRPM(keyID string) {
	s.rpmMu.Lock()
	w, ok := s.rpm[keyID]
	if !ok {
		w = &rpmWindow{}
		s.rpm[keyID] = w
	}
	s.rpmMu.Unlock()
	w.mu.Lock()
	w.stamps = append(w.stamps, time.Now())
	w.mu.Unlock()
}

func (s *Selector) rpmCount(keyID string) int {
	s.rpmMu.Lock()
	w, ok := s.rpm[keyID]
	s.rpmMu.Unlock()
	if !ok {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	cutoff := time.Now().Add(-time.Minute)
	i := 0
	for i < len(w.stamps) && w.stamps[i].Before(cutoff) {
		i++
	}
	if i > 0 {
		w.stamps = append(w.stamps[:0], w.stamps[i:]...)
	}
	return len(w.stamps)
}

// Cool applies a cooldown after a retriable failure.
func (s *Selector) Cool(ctx context.Context, keyID string, class protocol.ErrorClass, retryAfter time.Duration, attempt int) {
	until := time.Now().Add(cooldownFor(class, retryAfter, attempt))
	if s.static {
		return
	}
	if s.store != nil {
		if err := s.store.CoolProviderKey(ctx, keyID, until, string(class)); err != nil {
			s.log.Warn("cool key", "key_id", keyID, "err", err)
		}
	}
	s.setLocalCooldown(keyID, until)
	s.announce(keyID)
}

func cooldownFor(class protocol.ErrorClass, retryAfter time.Duration, attempt int) time.Duration {
	if retryAfter > 0 {
		if retryAfter > 15*time.Minute {
			return 15 * time.Minute
		}
		return retryAfter
	}
	base, cap := 30*time.Second, 5*time.Minute
	if class == protocol.ClassRate {
		base, cap = 30*time.Second, 15*time.Minute
	}
	d := base
	for i := 1; i < attempt && i < 10; i++ {
		d *= 2
		if d >= cap {
			return cap
		}
	}
	if d > cap {
		return cap
	}
	return d
}

func (s *Selector) setLocalCooldown(keyID string, until time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, keys := range s.cache {
		for _, k := range keys {
			if k.ID == keyID {
				k.CooldownUntil = until
			}
		}
	}
}

// Disable marks a key disabled (401/403).
func (s *Selector) Disable(ctx context.Context, keyID, reason string) {
	if s.static {
		return
	}
	if s.store != nil {
		if err := s.store.DisableProviderKey(ctx, keyID, reason); err != nil {
			s.log.Warn("disable key", "key_id", keyID, "err", err)
		}
	}
	s.mu.Lock()
	for _, keys := range s.cache {
		for _, k := range keys {
			if k.ID == keyID {
				k.Status = "disabled"
			}
		}
	}
	s.mu.Unlock()
	s.announce(keyID)
}

// AnnounceKeyChange tells other instances that a key's row changed outside the
// request path (created, edited or deleted in the admin UI). The caller has
// already reloaded its own cache.
func (s *Selector) AnnounceKeyChange(keyID string) { s.announce(keyID) }

// announce tells other instances that one key's state changed. The local cache
// was already updated by the caller, so this only affects peers.
func (s *Selector) announce(keyID string) {
	if s.bus == nil || keyID == "" {
		return
	}
	payload, err := json.Marshal(map[string]string{"key_id": keyID})
	if err != nil {
		return
	}
	s.bus.Broadcast(context.Background(), notify.TopicKeyState, string(payload))
}

// MarkSuccess clears local cooldown.
func (s *Selector) MarkSuccess(keyID string) {
	s.setLocalCooldown(keyID, time.Time{})
}

// OnKeyStateNotification applies a NOTIFY payload (or full refresh when the
// payload is empty, which happens after a reconnect).
func (s *Selector) OnKeyStateNotification(ctx context.Context, payload string) {
	if s.store == nil {
		return
	}
	if payload == "" {
		_ = s.Reload(ctx, "")
		return
	}
	var msg struct {
		KeyID string `json:"key_id"`
	}
	if err := json.Unmarshal([]byte(payload), &msg); err != nil || msg.KeyID == "" {
		_ = s.Reload(ctx, "")
		return
	}
	// Refresh every provider's cache rather than parsing the payload.
	s.mu.RLock()
	providerID := ""
	for pid, keys := range s.cache {
		for _, k := range keys {
			if k.ID == msg.KeyID {
				providerID = pid
				break
			}
		}
	}
	s.mu.RUnlock()
	if providerID != "" {
		_ = s.Reload(ctx, providerID)
	} else {
		_ = s.Reload(ctx, "")
	}
}

// KeysFor returns the cached keys of a provider (admin UI).
func (s *Selector) KeysFor(providerID string) []*Key {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]*Key(nil), s.cache[providerID]...)
}
