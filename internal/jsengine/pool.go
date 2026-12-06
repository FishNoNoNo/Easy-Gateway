// Package jsengine embeds sobek to execute provider adapter hooks.
//
// Invariants enforced here:
//   - Hooks are synchronous; a returned Promise is an error.
//   - No network, no filesystem, no process, no require, no key plaintext
//     unless the spec opted in with exposeSecret.
//   - Every call is interruptible and bounded in output size.
//   - A runtime that timed out or panicked is discarded, never returned to
//     the pool.
package jsengine

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/grafana/sobek"
)

// ErrPoolTimeout is returned when no runtime slot is available in time.
var ErrPoolTimeout = fmt.Errorf("jsengine: no runtime slot available")

// ErrClosed is returned after Pool.Close.
var ErrClosed = fmt.Errorf("jsengine: pool closed")

// Config tunes a pool.
type Config struct {
	Size        int
	HookTimeout time.Duration
	StreamEvent time.Duration
	MaxOutput   int64
	Log         *slog.Logger
}

// DefaultConfig matches appendix C.
func DefaultConfig(size int) Config {
	return Config{
		Size:        size,
		HookTimeout: 50 * time.Millisecond,
		StreamEvent: 5 * time.Millisecond,
		MaxOutput:   8 << 20,
	}
}

// Pool is a fixed-size set of sobek runtimes for one provider version.
type Pool struct {
	cfg      Config
	program  *sobek.Program
	source   string // the adapter source, re-executed per runtime
	id       string
	spec     *CompiledSpec
	slots    chan *slot
	closed   atomic.Bool
	wg       sync.WaitGroup
	acquires atomic.Int64
}

// slot is one runtime plus its per-runtime state.
type slot struct {
	rt     *sobek.Runtime
	sess   *Session
	broken atomic.Bool
}

// NewPool compiles the source once and pre-builds Size runtimes.
func NewPool(id, name string, cfg Config, source string, compiled *CompiledSpec) (*Pool, error) {
	if cfg.Size < 1 {
		cfg.Size = 1
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	program, err := sobek.Compile(name, source, false)
	if err != nil {
		return nil, fmt.Errorf("compile: %w", err)
	}
	p := &Pool{cfg: cfg, program: program, source: source, id: id, spec: compiled,
		slots: make(chan *slot, cfg.Size)}
	for i := 0; i < cfg.Size; i++ {
		s, err := p.newSlot()
		if err != nil {
			p.Close()
			return nil, err
		}
		p.slots <- s
	}
	return p, nil
}

func (p *Pool) newSlot() (*slot, error) {
	sess, err := newSession(p.id, p.cfg, p.program, p.spec)
	if err != nil {
		return nil, err
	}
	sl := &slot{sess: sess}
	sess.slot = sl
	sess.pool = p
	return sl, nil
}

// Size returns the number of slots.
func (p *Pool) Size() int { return p.cfg.Size }

// Close drains and closes every runtime.
func (p *Pool) Close() {
	if p.closed.Swap(true) {
		return
	}
	close(p.slots)
	for s := range p.slots {
		s.sess.Close()
	}
}

// Acquire takes a session, waiting up to timeout.
func (p *Pool) Acquire(ctx context.Context, timeout time.Duration) (*Session, error) {
	if p.closed.Load() {
		return nil, ErrClosed
	}
	if timeout <= 0 {
		timeout = 100 * time.Millisecond
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case s, ok := <-p.slots:
		if !ok {
			return nil, ErrClosed
		}
		if s.broken.Load() {
			// Rebuild a broken slot lazily.
			ns, err := p.newSlot()
			if err != nil {
				return nil, err
			}
			s = ns
		}
		p.acquires.Add(1)
		return s.sess, nil
	case <-timer.C:
		return nil, ErrPoolTimeout
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Release returns a session to the pool. A session that timed out or panicked
// must be returned with broken=true so the slot is rebuilt on next acquire.
func (p *Pool) Release(s *Session, broken bool) {
	if p.closed.Load() {
		s.Close()
		return
	}
	sl := s.slot
	if sl == nil {
		return
	}
	if broken {
		sl.broken.Store(true)
	}
	p.slots <- sl
}

// Acquires reports how many times the pool was used (diagnostics).
func (p *Pool) Acquires() int64 { return p.acquires.Load() }

// NumGoroutines returns the runtime goroutine count (tests).
func NumGoroutines() int { return runtime.NumGoroutine() }

// specGetter is implemented by CompiledSpec to hand a frozen JS object to a
// fresh runtime.
type specGetter interface {
	FrozenObject(rt *sobek.Runtime) (sobek.Value, error)
}
