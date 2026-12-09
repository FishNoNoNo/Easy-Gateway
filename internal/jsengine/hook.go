package jsengine

import "github.com/easy-gateway/easy-gateway/internal/protocol"

// The adapter lifecycle has seven hooks. Every upstream call — whether it is
// the client's own request, a worker poll, or an upstream callback — runs the
// same small set, and the stage carried in ctx.stage tells the adapter where
// it is.
const (
	// HookClientRequest runs when a client request reaches the gateway. It may
	// reshape ctx.body, declare the request async, and set ctx.reserve.
	HookClientRequest = "onClientRequest"
	// HookBeforeUpstream runs before a request is sent upstream. Its return
	// value is merged into ctx.request.
	HookBeforeUpstream = "beforeRequestUpstream"
	// HookAfterUpstream runs once the upstream answered. Its return value is
	// merged into ctx.async; settle asks Go to settle now.
	HookAfterUpstream = "afterRequestUpstream"
	// HookBeforeResponse runs before the gateway answers the client. Its return
	// value becomes (or is merged into) the client response body.
	HookBeforeResponse = "beforeResponseClient"
	// HookUpstreamCallback runs when an upstream calls the gateway back.
	HookUpstreamCallback = "onUpstreamCallback"
	// HookBeforeSettle runs before a task is priced.
	HookBeforeSettle = "beforeSettle"
	// HookOnError maps an upstream failure to a gateway error.
	HookOnError = "onError"
	// HookSelftest is a load-time diagnostic, not a lifecycle hook.
	HookSelftest = "selftest"
)

// LifecycleHooks is the closed set an adapter may implement. selftest is
// listed separately because it never runs on a request.
var LifecycleHooks = []string{
	HookClientRequest,
	HookBeforeUpstream,
	HookAfterUpstream,
	HookBeforeResponse,
	HookUpstreamCallback,
	HookBeforeSettle,
	HookOnError,
}

// Stages tell an adapter which of the three paths it is on. They are the only
// phase distinction left; there is no beforeCreate/beforePoll split.
const (
	// StageCreate is the first upstream call of a task, issued by the worker.
	StageCreate = "create"
	// StageSync is a request the gateway answers in one upstream call.
	StageSync = "sync"
	// StageQuery answers a client read from the task table; no upstream call.
	StageQuery = "query"
	// StagePoll is a worker poll of an existing task.
	StagePoll = "poll"
	// StageContent resolves a task artifact for the client.
	StageContent = "content"
	// StageCallback is an upstream callback.
	StageCallback = "callback"
	// StageSettle is the final pricing pass.
	StageSettle = "settle"
)

// CallHook runs one adapter hook and folds its effect back into ctx. The
// caller names the hook; merging depends on what the hook is allowed to
// return (see the per-hook comments above).
//
// A hook the adapter does not implement is a no-op. The raw return value is
// handed back for hooks whose result the caller needs (response body, quote,
// error mapping, settle flag).
func CallHook(sess *Session, baseURL, name string) (any, *protocol.GatewayError) {
	if sess == nil || !sess.Has(name) {
		return nil, nil
	}
	ret, err := sess.Call(name)
	if err != nil {
		return nil, protocol.AsGateway(err, "adapter_"+name)
	}

	rb, err := ReadCtx(sess)
	if err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
	}
	switch name {
	case HookClientRequest:
		// The hook may return { body } or write ctx.body in place; either way
		// Go reads the canonical body back from ctx.
		if m, ok := ret.(map[string]any); ok {
			if b, exists := m["body"]; exists {
				rb.Body = b
			}
		}
		_ = sess.SetCtxField("body", rb.Body)
	case HookBeforeUpstream:
		ApplyOutbound(rb.Request, ret, baseURL)
		_ = sess.SetCtxField("request", rb.Request)
	case HookAfterUpstream, HookUpstreamCallback:
		a := rb.Async
		if a == nil {
			a = &AsyncDoc{}
		}
		ApplyAsync(a, ret)
		if u := UsageOf(ret); u != nil {
			_ = sess.SetCtxField("usage", u)
		}
		_ = sess.SetCtxField("async", a)
	}
	if rb.Stop {
		if rb.Error != nil {
			return nil, HookErrorToProtocol(rb.Error)
		}
		return nil, protocol.NewError(protocol.ClassAdapter, "adapter_stopped", "adapter requested stop")
	}
	if rb.Error != nil {
		return nil, HookErrorToProtocol(rb.Error)
	}
	return ret, nil
}

// SettleRequested reports whether an afterRequestUpstream or
// onUpstreamCallback return value asked Go to settle now. A task that reaches
// a terminal status is always settled; this flag is for adapters that finish a
// task without a terminal status.
func SettleRequested(ret any) bool {
	m, ok := ret.(map[string]any)
	if !ok {
		return false
	}
	v, _ := m["settle"].(bool)
	return v
}

// UsageOf reads a usage object out of a hook return value.
func UsageOf(ret any) map[string]any {
	m, ok := ret.(map[string]any)
	if !ok {
		return nil
	}
	u, _ := m["usage"].(map[string]any)
	return u
}

// ContentOf reads a content target out of a beforeResponseClient return value.
func ContentOf(ret any) *ContentDoc {
	m, ok := ret.(map[string]any)
	if !ok {
		return nil
	}
	url, _ := m["url"].(string)
	if url == "" {
		return nil
	}
	c := &ContentDoc{URL: url}
	if h, ok := m["headers"].(map[string]any); ok {
		c.Headers = map[string]string{}
		for k, v := range h {
			c.Headers[k] = toString(v)
		}
	}
	c.Filename, _ = m["filename"].(string)
	c.ContentType, _ = m["contentType"].(string)
	c.Binary, _ = m["binary"].(bool)
	return c
}

func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
