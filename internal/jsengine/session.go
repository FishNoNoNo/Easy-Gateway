package jsengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/grafana/sobek"
)

// Session wraps one sobek runtime and a reusable ctx object. A session is
// never shared between goroutines: acquire one per request (or per stream).
type Session struct {
	pool   *Pool
	slot   *slot
	rt     *sobek.Runtime
	spec   *CompiledSpec
	hooks  map[string]sobek.Callable
	base   *sobek.Object // frozen spec object
	broken bool

	lastErr *protocol.GatewayError
}

const ctxPreload = `
var __ctx = {};
var __uncaught = null;
function __mkCtx() { return __ctx; }
`

func newSession(id string, cfg Config, program *sobek.Program, spec *CompiledSpec) (*Session, error) {
	rt := sobek.New()
	s := &Session{rt: rt, spec: spec, hooks: map[string]sobek.Callable{}}

	// Host API.
	host := newHost(id, cfg.Log)
	if err := host.bind(rt, s); err != nil {
		return nil, err
	}

	// defineProvider / module shims. During the real request runtime we do not
	// re-capture the spec; we only need the hook function references.
	var defined bool
	_ = rt.Set("defineProvider", func(call sobek.FunctionCall) sobek.Value {
		defined = true
		if len(call.Arguments) == 0 {
			return sobek.Undefined()
		}
		obj := call.Arguments[0].ToObject(rt)
		for _, h := range knownHooks {
			v := obj.Get(h)
			if v == nil || sobek.IsUndefined(v) {
				continue
			}
			if fn, ok := sobek.AssertFunction(v); ok {
				s.hooks[h] = fn
			}
		}
		return sobek.Undefined()
	})
	_ = rt.Set("module", rt.NewObject())
	if _, err := rt.RunString(ctxPreload); err != nil {
		return nil, err
	}
	if _, err := rt.RunProgram(program); err != nil {
		return nil, fmt.Errorf("run adapter: %w", err)
	}
	if !defined {
		return nil, errors.New("adapter did not call defineProvider")
	}
	_ = rt.Set("__ctx", rt.NewObject())
	return s, nil
}

// Has reports whether the hook is available on this adapter.
func (s *Session) Has(hook string) bool { return s.spec.Effective(hook) && s.hooks[hook] != nil }

// initJSON sets the reusable ctx object from a JSON document.
func (s *Session) initJSON(doc []byte) error {
	var v any
	if err := json.Unmarshal(doc, &v); err != nil {
		return err
	}
	obj := s.rt.ToValue(v).ToObject(s.rt)
	return s.rt.Set("__ctx", obj)
}

// CtxValue returns the live ctx object.
func (s *Session) CtxValue() *sobek.Object {
	v := s.rt.GlobalObject().Get("__ctx")
	if v == nil || sobek.IsUndefined(v) {
		return nil
	}
	return v.ToObject(s.rt)
}

// CtxJSON exports the current ctx as JSON (used after hooks to read back
// mutations).
func (s *Session) CtxJSON() ([]byte, error) {
	obj := s.CtxValue()
	if obj == nil {
		return nil, errors.New("ctx missing")
	}
	return json.Marshal(obj.Export())
}

// RequestJSON reads back ctx.request as portable JSON.
func (s *Session) RequestJSON() ([]byte, error) {
	obj := s.CtxValue()
	if obj == nil {
		return nil, errors.New("ctx missing")
	}
	r := obj.Get("request")
	if r == nil || sobek.IsUndefined(r) || sobek.IsNull(r) {
		return nil, nil
	}
	return json.Marshal(r.Export())
}

// SetCtxField writes a field on the live ctx object. Values are round-tripped
// through JSON so adapters see the same camelCase shape the .d.ts documents,
// not Go field names.
func (s *Session) SetCtxField(name string, v any) error {
	obj := s.CtxValue()
	if obj == nil {
		return errors.New("ctx missing")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var plain any
	if err := json.Unmarshal(raw, &plain); err != nil {
		return err
	}
	return obj.Set(name, s.rt.ToValue(plain))
}

// Call invokes a hook with optional extra arguments. It returns the exported
// return value (nil when the hook returns undefined).
func (s *Session) Call(hook string, extra ...any) (any, error) {
	fn := s.hooks[hook]
	if fn == nil {
		return nil, fmt.Errorf("hook %s not implemented", hook)
	}
	obj := s.CtxValue()
	if obj == nil {
		return nil, errors.New("ctx missing")
	}
	args := make([]sobek.Value, 0, len(extra)+1)
	args = append(args, obj)
	for _, e := range extra {
		args = append(args, s.rt.ToValue(e))
	}
	return s.callWithTimeout(fn, args, s.poolTimeout())
}

func (s *Session) poolTimeout() time.Duration {
	if s.pool != nil {
		return s.pool.cfg.HookTimeout
	}
	return 50 * time.Millisecond
}

// CallEvent invokes a stream event hook with its per-event timeout.
func (s *Session) CallEvent(hook string, ev any) (any, error) {
	fn := s.hooks[hook]
	if fn == nil {
		return nil, nil
	}
	obj := s.CtxValue()
	args := []sobek.Value{obj, s.rt.ToValue(ev)}
	d := 5 * time.Millisecond
	if s.pool != nil && s.pool.cfg.StreamEvent > 0 {
		d = s.pool.cfg.StreamEvent
	}
	return s.callWithTimeout(fn, args, d)
}

// callWithTimeout runs fn under an interrupt timer and recovers panics. A
// timeout or panic marks the session broken. The call stays on the caller's
// goroutine because a sobek Runtime is not goroutine-safe; Interrupt is.
func (s *Session) callWithTimeout(fn sobek.Callable, args []sobek.Value, timeout time.Duration) (res any, err error) {
	var timedOut atomic.Bool
	timer := time.AfterFunc(timeout, func() {
		timedOut.Store(true)
		s.rt.Interrupt("hook timeout")
	})
	defer func() {
		timer.Stop()
		s.rt.ClearInterrupt()
		if r := recover(); r != nil {
			s.broken = true
			res, err = nil, protocol.NewError(protocol.ClassAdapter, "adapter_panic",
				fmt.Sprintf("hook panic: %v", r))
		}
	}()

	v, callErr := fn(sobek.Undefined(), args...)
	if timedOut.Load() {
		s.broken = true
		ge := protocol.NewError(protocol.ClassAdapter, "adapter_timeout", "hook exceeded "+timeout.String())
		s.lastErr = ge
		return nil, ge
	}
	if callErr != nil {
		s.broken = true
		ge := s.translateThrown(callErr)
		s.lastErr = ge
		return nil, ge
	}
	if v == nil || sobek.IsUndefined(v) || sobek.IsNull(v) {
		return nil, nil
	}
	exp := v.Export()
	if b, err := json.Marshal(exp); err == nil && int64(len(b)) > s.maxOutput() {
		s.broken = true
		ge := protocol.NewError(protocol.ClassAdapter, "adapter_output_too_large", "hook output exceeds limit")
		return nil, ge
	}
	return exp, nil
}

func (s *Session) maxOutput() int64 {
	if s.pool != nil && s.pool.cfg.MaxOutput > 0 {
		return s.pool.cfg.MaxOutput
	}
	return 8 << 20
}

// translateThrown converts a JS exception into a GatewayError, preserving the
// code passed to gw.error().
func (s *Session) translateThrown(err error) *protocol.GatewayError {
	var exc *sobek.Exception
	if errors.As(err, &exc) {
		if obj, ok := exc.Value().(*sobek.Object); ok {
			code := ""
			if v := obj.Get("code"); v != nil && !sobek.IsUndefined(v) {
				code = v.String()
			}
			msg := ""
			if v := obj.Get("message"); v != nil && !sobek.IsUndefined(v) {
				msg = v.String()
			}
			if code != "" {
				return protocol.NewError(protocol.ClassAdapter, code, msg).WithScope(protocol.ScopeTarget)
			}
			return protocol.NewError(protocol.ClassAdapter, "adapter_error", orString(msg, exc.Error()))
		}
		return protocol.NewError(protocol.ClassAdapter, "adapter_error", exc.Error())
	}
	return protocol.NewError(protocol.ClassAdapter, "adapter_error", err.Error())
}

// Broken reports whether the session must not be reused.
func (s *Session) Broken() bool { return s.broken }

// Close releases the runtime.
func (s *Session) Close() {
	if s.rt != nil {
		s.rt.Interrupt("")
		s.rt = nil
	}
}

// Release returns the session to its pool, rebuilding broken slots.
func (s *Session) Release() {
	if s.pool == nil {
		return
	}
	s.pool.Release(s, s.broken)
}

// SetPool attaches the pool (used by NewPool).
func (s *Session) SetPool(p *Pool) { s.pool = p }

// Spec returns the compiled spec.
func (s *Session) Spec() *CompiledSpec { return s.spec }

// ErrorCode builds a stable code from a hook name.
func ErrorCode(hook string) string { return "adapter_" + hook }

func orString(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
