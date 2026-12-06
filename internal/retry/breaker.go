package retry

import (
	"sync"
	"time"
)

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
}

// DefaultBreakerConfig returns the standard thresholds.
func DefaultBreakerConfig() BreakerConfig {
	return BreakerConfig{
		ConsecutiveFailures: 5,
		FailureRate:         0.5,
		MinSamples:          10,
		Window:              30 * time.Second,
		OpenDuration:        30 * time.Second,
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
			return true
		}
		return false
	case StateHalfOpen:
		if d.probing {
			return false
		}
		d.probing = true
		return true
	}
	return true
}

// Record reports the outcome of a call.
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
