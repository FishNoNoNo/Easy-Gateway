package retry

import (
	"sync"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
)

// Trips reports whether a failure is evidence about the endpoint's health, as
// opposed to the request, the credential, the key pool or the adapter. Only
// such failures move a circuit breaker: a client's 400 or a rejected key does
// not say whether the host is up, and a pool with every key cooling says the
// keys need time, not that the endpoint is broken. Letting either count would
// trip the circuit for every other client and keep it tripped after recovery.
func Trips(ge *protocol.GatewayError) bool {
	if ge == nil {
		return false
	}
	if ge.Code == "key_pool_exhausted" || ge.Code == "quota_exceeded" {
		return false
	}
	switch ge.Class {
	case protocol.ClassNetwork, protocol.ClassTimeout, protocol.ClassRate,
		protocol.ClassOverload, protocol.ClassUpstream:
		return true
	}
	return false
}

// BreakerState is the circuit state of one endpoint.
type BreakerState int

const (
	StateClosed BreakerState = iota
	StateOpen
	StateHalfOpen
)

func (s BreakerState) String() string {
	switch s {
	case StateOpen:
		return "open"
	case StateHalfOpen:
		return "half-open"
	default:
		return "closed"
	}
}

// BreakerConfig tunes the circuit breaker.
type BreakerConfig struct {
	// ConsecutiveFailures opens the circuit after this many failures in a row.
	ConsecutiveFailures int
	// FailureRate opens when the window failure ratio exceeds this (0..1).
	FailureRate float64
	// MinSamples is the minimum number of calls in the window before the rate
	// is considered.
	MinSamples int
	// Window is the rolling window length.
	Window time.Duration
	// OpenDuration is how long to stay open before half-opening.
	OpenDuration time.Duration
	// ProbeTimeout is how long one half-open probe may run before its slot is
	// handed back. A probe that never answers would otherwise leave the circuit
	// half-open, probing, and refusing every request until a restart.
	ProbeTimeout time.Duration
}

// DefaultBreakerConfig returns the standard thresholds.
func DefaultBreakerConfig() BreakerConfig {
	return BreakerConfig{
		ConsecutiveFailures: 5,
		FailureRate:         0.5,
		MinSamples:          10,
		Window:              30 * time.Second,
		OpenDuration:        30 * time.Second,
		ProbeTimeout:        2 * time.Minute,
	}
}

type breakerKey struct {
	providerID string
	modelID    string
	endpoint   string
}

type breakerData struct {
	state        BreakerState
	openedAt     time.Time
	consecFails  int
	samples      []callSample
	probing      bool
	// probedAt is when the in-flight half-open probe was admitted. A probe that
	// neither succeeds nor fails within ProbeTimeout is treated as lost, so one
	// stuck request cannot close the circuit for everyone else.
	probedAt time.Time
}

type callSample struct {
	at time.Time
	ok bool
}

// Breaker is a process-local circuit breaker registry, one circuit per
// (provider, model, endpoint).
type Breaker struct {
	cfg BreakerConfig
	mu  sync.Mutex
	m   map[breakerKey]*breakerData
	now func() time.Time
}

// NewBreaker creates a breaker registry.
func NewBreaker(cfg BreakerConfig) *Breaker {
	if cfg.ConsecutiveFailures <= 0 {
		cfg = DefaultBreakerConfig()
	}
	return &Breaker{cfg: cfg, m: map[breakerKey]*breakerData{}, now: time.Now}
}

// Allow reports whether a request may be sent to the endpoint. When the
// circuit is open and OpenDuration has elapsed it half-opens and lets exactly
// one probe through.
func (b *Breaker) Allow(providerID, modelID, endpoint string) bool {
	k := breakerKey{providerID, modelID, endpoint}
	b.mu.Lock()
	defer b.mu.Unlock()
	d, ok := b.m[k]
	if !ok {
		return true
	}
	now := b.now()
	switch d.state {
	case StateClosed:
		return true
	case StateOpen:
		if now.Sub(d.openedAt) >= b.cfg.OpenDuration {
			d.state = StateHalfOpen
			d.probing = true
			d.probedAt = now
			return true
		}
		return false
	case StateHalfOpen:
		if d.probing {
			// A probe that never reported back is not allowed to wedge the
			// circuit: after ProbeTimeout the slot is handed to the next caller.
			if b.cfg.ProbeTimeout <= 0 || now.Sub(d.probedAt) < b.cfg.ProbeTimeout {
				return false
			}
		}
		d.probing = true
		d.probedAt = now
		return true
	}
	return true
}

// Record reports the outcome of a call. Success is recorded as well as failure:
// without it a half-open circuit whose probe succeeded could never close and
// would refuse every later request until the process restarted.
func (b *Breaker) Record(providerID, modelID, endpoint string, ok bool) {
	k := breakerKey{providerID, modelID, endpoint}
	b.mu.Lock()
	defer b.mu.Unlock()
	d, exists := b.m[k]
	if !exists {
		d = &breakerData{}
		b.m[k] = d
	}
	now := b.now()

	if d.state == StateHalfOpen {
		d.probing = false
		if ok {
			d.state = StateClosed
			d.consecFails = 0
			d.samples = d.samples[:0]
		} else {
			d.state = StateOpen
			d.openedAt = now
		}
		return
	}

	if ok {
		d.consecFails = 0
	} else {
		d.consecFails++
	}
	d.samples = append(d.samples, callSample{at: now, ok: ok})
	cutoff := now.Add(-b.cfg.Window)
	i := 0
	for i < len(d.samples) && d.samples[i].at.Before(cutoff) {
		i++
	}
	if i > 0 {
		d.samples = append(d.samples[:0], d.samples[i:]...)
	}

	if d.state == StateOpen {
		return
	}
	if d.consecFails >= b.cfg.ConsecutiveFailures {
		d.state = StateOpen
		d.openedAt = now
		return
	}
	if len(d.samples) >= b.cfg.MinSamples {
		fails := 0
		for _, s := range d.samples {
			if !s.ok {
				fails++
			}
		}
		if float64(fails)/float64(len(d.samples)) > b.cfg.FailureRate {
			d.state = StateOpen
			d.openedAt = now
		}
	}
}

// State returns the current state and failure ratio, for the admin UI.
func (b *Breaker) State(providerID, modelID, endpoint string) (BreakerState, float64) {
	k := breakerKey{providerID, modelID, endpoint}
	b.mu.Lock()
	defer b.mu.Unlock()
	d, ok := b.m[k]
	if !ok {
		return StateClosed, 0
	}
	if len(d.samples) == 0 {
		return d.state, 0
	}
	fails := 0
	for _, s := range d.samples {
		if !s.ok {
			fails++
		}
	}
	return d.state, float64(fails) / float64(len(d.samples))
}

// Reset clears one endpoint's circuit (or all when endpoint is empty).
func (b *Breaker) Reset(providerID, modelID, endpoint string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if providerID == "" && modelID == "" && endpoint == "" {
		b.m = map[breakerKey]*breakerData{}
		return
	}
	delete(b.m, breakerKey{providerID, modelID, endpoint})
}

// ResetMatching clears every circuit whose provider and model match. An empty
// provider or model matches anything, so the admin UI can reset a whole model
// (every endpoint) rather than one row at a time. It returns how many circuits
// were removed.
func (b *Breaker) ResetMatching(providerID, modelID string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if providerID == "" && modelID == "" {
		n := len(b.m)
		b.m = map[breakerKey]*breakerData{}
		return n
	}
	n := 0
	for k := range b.m {
		if providerID != "" && k.providerID != providerID {
			continue
		}
		if modelID != "" && k.modelID != modelID {
			continue
		}
		delete(b.m, k)
		n++
	}
	return n
}

// Snapshot lists every circuit for the admin UI.
func (b *Breaker) Snapshot() []BreakerInfo {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]BreakerInfo, 0, len(b.m))
	for k, d := range b.m {
		fails := 0
		for _, s := range d.samples {
			if !s.ok {
				fails++
			}
		}
		ratio := 0.0
		if len(d.samples) > 0 {
			ratio = float64(fails) / float64(len(d.samples))
		}
		out = append(out, BreakerInfo{
			ProviderID: k.providerID, ModelID: k.modelID, Endpoint: k.endpoint,
			State: d.state.String(), FailureRate: ratio, ConsecutiveFails: d.consecFails,
		})
	}
	return out
}

// BreakerInfo is one circuit's public view.
type BreakerInfo struct {
	ProviderID       string  `json:"provider_id"`
	ModelID          string  `json:"model_id"`
	Endpoint         string  `json:"endpoint"`
	State            string  `json:"state"`
	FailureRate      float64 `json:"failure_rate"`
	ConsecutiveFails int     `json:"consecutive_fails"`
}
