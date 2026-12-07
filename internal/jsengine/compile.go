package jsengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/grafana/sobek"
)

// CompiledSpec is the parsed adapter spec plus the set of hook names it
// actually implements.
type CompiledSpec struct {
	SpecJSON     []byte
	Hooks        map[string]bool // implemented hooks (functions present)
	Declared     []string        // hooks whitelist from the spec, if any
	ProviderID   string
	BaseURL      string
	ExposeSecret bool
	TimeoutMs    int
}

// Has reports whether the adapter implements a hook.
func (c *CompiledSpec) Has(hook string) bool { return c.Hooks[hook] }

// Effective applies the whitelist rule: when hooks is declared, only listed
// hooks run; otherwise every implemented hook runs. Diagnostics (selftest,
// healthcheck) are always callable when implemented.
func (c *CompiledSpec) Effective(hook string) bool {
	if hook == "selftest" || hook == "healthcheck" {
		return c.Hooks[hook]
	}
	if len(c.Declared) == 0 {
		return c.Hooks[hook]
	}
	for _, h := range c.Declared {
		if h == hook {
			return true
		}
	}
	return false
}

// AnyHooks reports whether the provider goes through JS at all.
func (c *CompiledSpec) AnyHooks() bool {
	for _, d := range c.Declared {
		if c.Hooks[d] {
			return true
		}
	}
	if len(c.Declared) == 0 {
		for _, ok := range c.Hooks {
			if ok {
				return true
			}
		}
	}
	return false
}

// Compile runs the adapter once in a throwaway runtime, capturing the spec and
// the implemented hooks. The spec is captured by a JS expression that strips
// functions before stringifying, since sobek's Export keeps Go wrappers.
func Compile(id, name, source string, maxSize int) (*CompiledSpec, []string, error) {
	if len(source) > maxSize {
		return nil, nil, fmt.Errorf("adapter exceeds %d bytes", maxSize)
	}
	rt := sobek.New()
	defer rt.Interrupt("")

	var called int
	var defineErr error
	_ = rt.Set("defineProvider", func(call sobek.FunctionCall) sobek.Value {
		called++
		if called > 1 {
			defineErr = errors.New("defineProvider called more than once")
			return sobek.Undefined()
		}
		if len(call.Arguments) == 0 {
			defineErr = errors.New("defineProvider called without a spec")
			return sobek.Undefined()
		}
		if err := rt.Set("__spec", call.Arguments[0]); err != nil && defineErr == nil {
			defineErr = err
		}
		return sobek.Undefined()
	})
	_ = rt.Set("module", rt.NewObject())
	_ = rt.Set("__spec", sobek.Null())
	_ = rt.Set("__hookNames", rt.ToValue(knownHooks))

	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("adapter panic: %v", r)
			}
		}()
		_, err := rt.RunString(source)
		done <- err
	}()
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	var runErr error
	select {
	case runErr = <-done:
	case <-timer.C:
		rt.Interrupt("load timeout")
		runErr = errors.New("adapter load timeout (500ms)")
	}
	if runErr != nil {
		return nil, nil, fmt.Errorf("execute: %w", runErr)
	}
	if defineErr != nil {
		return nil, nil, defineErr
	}
	if called != 1 {
		return nil, nil, fmt.Errorf("defineProvider must be called exactly once (called %d)", called)
	}

	probe, err := rt.RunString(probeScript)
	if err != nil {
		return nil, nil, fmt.Errorf("inspect spec: %w", err)
	}
	var info struct {
		Spec         string   `json:"spec"`
		Hooks        []string `json:"hooks"`
		BaseURL      string   `json:"baseUrl"`
		ExposeSecret bool     `json:"exposeSecret"`
		TimeoutMs    int      `json:"timeoutMs"`
	}
	if err := json.Unmarshal([]byte(probe.String()), &info); err != nil {
		return nil, nil, fmt.Errorf("inspect result: %w", err)
	}
	compiled := &CompiledSpec{
		SpecJSON:     []byte(info.Spec),
		Hooks:        map[string]bool{},
		ProviderID:   id,
		BaseURL:      info.BaseURL,
		ExposeSecret: info.ExposeSecret,
		TimeoutMs:    info.TimeoutMs,
	}
	for _, h := range info.Hooks {
		compiled.Hooks[h] = true
	}

	var problems []string
	var declared []string
	var head struct {
		Hooks []string `json:"hooks"`
	}
	if err := json.Unmarshal(compiled.SpecJSON, &head); err == nil {
		declared = head.Hooks
	}
	compiled.Declared = declared
	if len(declared) > 0 {
		seen := map[string]bool{}
		for _, d := range declared {
			seen[d] = true
			if !compiled.Hooks[d] {
				problems = append(problems, "hook_declared_not_implemented: "+d)
			}
		}
		for h := range compiled.Hooks {
			// selftest and healthcheck are diagnostics, not lifecycle hooks:
			// they are never declared in the hooks whitelist.
			if h == "selftest" || h == "healthcheck" {
				continue
			}
			if !seen[h] {
				problems = append(problems, "hook_implemented_not_declared: "+h)
			}
		}
	}
	return compiled, problems, nil
}

// probeScript extracts the spec without function values, plus the list of
// implemented hooks and a few scalar fields.
const probeScript = `(function () {
  if (__spec === null || typeof __spec === 'undefined') {
    throw new Error('defineProvider was not called')
  }
  var names = __hookNames
  var hooks = []
  for (var i = 0; i < names.length; i++) {
    if (typeof __spec[names[i]] === 'function') hooks.push(names[i])
  }
  var json = JSON.stringify(__spec, function (k, v) {
    return typeof v === 'function' ? undefined : v
  })
  return JSON.stringify({
    spec: json,
    hooks: hooks,
    baseUrl: typeof __spec.baseUrl === 'string' ? __spec.baseUrl : '',
    exposeSecret: __spec.exposeSecret === true,
    timeoutMs: typeof __spec.defaultTimeoutMs === 'number' ? __spec.defaultTimeoutMs : 0
  })
})()`

func init() {}

// hookNamesJSON is injected as __hookNames by Compile.
var hookNamesJSON = mustJSON(knownHooks)

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

var knownHooks = []string{
	"onRequestStart", "afterUsage", "onError", "beforeSettle",
	"beforeRequest", "afterRequest", "beforeResponse", "afterResponse",
	"onStreamStart", "onStreamEvent", "onStreamEnd",
	"beforeCreate", "afterCreate", "beforePoll", "afterPoll",
	"beforePoll", "afterPoll", "beforeContent", "afterContent",
	"onWebhook", "selftest", "healthcheck",
}

// quoteString mirrors JS quoting for error messages.
func quoteString(s string) string { return strconv.Quote(s) }
