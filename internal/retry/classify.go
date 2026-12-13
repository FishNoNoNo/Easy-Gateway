// Package retry classifies upstream failures and computes retry decisions. It
// owns no IO; the engine asks for a classification and decides the action.
package retry

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
)

// Action is the next step the engine should take.
type Action int

const (
	// ActionReturn sends the error to the client.
	ActionReturn Action = iota
	// ActionRetrySameKey retries on the same key (e.g. an adapter error).
	ActionRetrySameKey
	// ActionRetryOtherKey switches keys inside the same target.
	ActionRetryOtherKey
	// ActionNextEndpoint fails over to the next endpoint of the same model.
	ActionNextEndpoint
	// ActionNextTarget moves to the next routing target.
	ActionNextTarget
)

func (a Action) String() string {
	switch a {
	case ActionReturn:
		return "return"
	case ActionRetrySameKey:
		return "retry_same_key"
	case ActionRetryOtherKey:
		return "retry_other_key"
	case ActionNextEndpoint:
		return "next_endpoint"
	case ActionNextTarget:
		return "next_target"
	}
	return "unknown"
}

// HookMapping is the output of the adapter's onError hook.
type HookMapping struct {
	Class     string
	Code      string
	Retriable *bool
	Scope     string
}

// Decision is the classification plus the recommended action.
type Decision struct {
	Err    *protocol.GatewayError
	Action Action
	Delay  time.Duration
}

// Classify maps an HTTP status, a transport error and an optional onError
// mapping to a GatewayError and an action. onError wins over the status table.
//
// raw is the upstream body as it arrived. It is not parsed here; it rides on
// the error so the caller can store exactly what the upstream said, whether or
// not this classifier understood the shape.
func Classify(status int, header http.Header, body any, raw []byte, transportErr error, mapping *HookMapping) Decision {
	if mapping != nil {
		if d, ok := fromMapping(status, header, body, transportErr, mapping); ok {
			d.Err.RawBody = raw
			d.Err.RetryAfter = d.Delay
			return d
		}
	}
	if transportErr != nil {
		return fromTransport(transportErr)
	}
	d := fromStatus(status, header, body)
	d.Err.RawBody = raw
	d.Err.RetryAfter = d.Delay
	return d
}

func fromMapping(status int, header http.Header, body any, transportErr error, m *HookMapping) (Decision, bool) {
	class := protocol.ErrorClass(m.Class)
	if class == "" {
		return Decision{}, false
	}
	ge := protocol.NewError(class, orDefault(m.Code, "upstream_error"), errorMessage(body))
	if m.Scope != "" {
		ge.WithScope(protocol.Scope(m.Scope))
	}
	ge = ge.WithUpstream(&protocol.UpstreamError{Status: status, Code: m.Code, Body: body})
	if m.Retriable != nil {
		ge.Retriable = *m.Retriable
	}
	action := actionForClass(ge)
	if action != ActionReturn && !ge.Retriable {
		action = ActionReturn
	}
	return Decision{Err: ge, Action: action, Delay: retryAfter(header)}, true
}

func fromTransport(err error) Decision {
	var netErr net.Error
	class := protocol.ClassNetwork
	code := "upstream_network"
	if errors.As(err, &netErr) && netErr.Timeout() {
		class = protocol.ClassTimeout
		code = "upstream_timeout"
	}
	if errors.Is(err, contextCanceled) {
		class = protocol.ClassClient
		code = "client_canceled"
	}
	ge := protocol.NewError(class, code, err.Error())
	return Decision{Err: ge, Action: actionForClass(ge)}
}

func fromStatus(status int, header http.Header, body any) Decision {
	var class protocol.ErrorClass
	var code string
	switch {
	case status >= 200 && status < 300:
		// Business failure detected by the adapter's businessError rule.
		class, code = protocol.ClassUpstream, "business_error"
	case status == http.StatusTooManyRequests:
		class, code = protocol.ClassRate, "rate_limited"
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		class, code = protocol.ClassAuth, "upstream_auth"
	case status == http.StatusNotFound:
		class, code = protocol.ClassModelNotFound, "model_not_found"
	case status == http.StatusRequestTimeout:
		class, code = protocol.ClassNetwork, "upstream_request_timeout"
	case status == 400 || status == 422:
		class, code = protocol.ClassInvalidRequest, "invalid_request"
	case status == 500 || status == 502 || status == 503 || status == 529:
		class, code = protocol.ClassOverload, "upstream_overload"
	case status >= 500:
		class, code = protocol.ClassUpstream, "upstream_error"
	case status == 402:
		// The upstream refused the request for a billing reason (no balance,
		// quota exhausted). It is the client's request that cannot be served as
		// asked, not a gateway fault, so 4xx is the honest answer.
		class, code = protocol.ClassClient, "upstream_payment_required"
	case status >= 400 && status < 500:
		class, code = protocol.ClassClient, "upstream_rejected"
	default:
		class, code = protocol.ClassClient, "upstream_rejected"
	}
	ge := protocol.NewError(class, code, errorMessage(body))
	ge = ge.WithUpstream(&protocol.UpstreamError{Status: status, Code: code, Body: body})
	return Decision{Err: ge, Action: actionForClass(ge), Delay: retryAfter(header)}
}

func actionForClass(ge *protocol.GatewayError) Action {
	switch ge.Class {
	case protocol.ClassAuth:
		return ActionReturn
	case protocol.ClassInvalidRequest, protocol.ClassClient, protocol.ClassContent, protocol.ClassCapability:
		return ActionReturn
	case protocol.ClassModelNotFound:
		return ActionNextTarget
	case protocol.ClassNetwork, protocol.ClassTimeout:
		return ActionNextEndpoint
	case protocol.ClassRate:
		if ge.Scope == protocol.ScopeKey {
			return ActionRetryOtherKey
		}
		return ActionNextEndpoint
	case protocol.ClassOverload:
		return ActionRetryOtherKey
	case protocol.ClassAdapter:
		return ActionRetrySameKey
	case protocol.ClassUpstream:
		if ge.Retriable {
			return ActionNextEndpoint
		}
		return ActionReturn
	default:
		return ActionReturn
	}
}

// retryAfter parses the Retry-After header, if present.
func retryAfter(h http.Header) time.Duration {
	if h == nil {
		return 0
	}
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := time.ParseDuration(v + "s"); err == nil {
		return secs
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func errorMessage(body any) string {
	switch b := body.(type) {
	case string:
		return truncate(b, 512)
	case map[string]any:
		if e, ok := b["error"].(map[string]any); ok {
			if m, ok := e["message"].(string); ok {
				return truncate(m, 512)
			}
		}
		if m, ok := b["message"].(string); ok {
			return truncate(m, 512)
		}
		if m, ok := b["msg"].(string); ok {
			return truncate(m, 512)
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// contextCanceled is the context error under a shorter name.
var contextCanceled = context.Canceled

// IsClientCanceled reports whether a transport error was caused by the client
// going away (as opposed to an upstream timeout).
func IsClientCanceled(err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	return strings.Contains(err.Error(), "context canceled")
}

// Backoff computes the same-key delay: base * 2^attempt, capped, ±25% jitter.
func Backoff(attempt int, base, cap time.Duration, jitter float64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := base
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= cap {
			d = cap
			break
		}
	}
	if d > cap {
		d = cap
	}
	// jitter in [1-j, 1+j]
	f := 1 + (jitter * (2*randF() - 1))
	out := time.Duration(float64(d) * f)
	if out < 0 {
		return 0
	}
	return out
}

// randF returns a float in [0,1).
func randF() float64 { return rand.Float64() }

// Budget tracks attempts and a deadline for one client request.
type Budget struct {
	MaxAttempts int
	Deadline    time.Time
	attempts    int
}

// NewBudget creates a budget. A zero deadline means no deadline.
func NewBudget(maxAttempts int, deadline time.Time) *Budget {
	return &Budget{MaxAttempts: maxAttempts, Deadline: deadline}
}

// CanAttempt reports whether another attempt is allowed right now.
func (b *Budget) CanAttempt() bool {
	if b.attempts >= b.MaxAttempts {
		return false
	}
	if !b.Deadline.IsZero() && time.Now().After(b.Deadline) {
		return false
	}
	return true
}

// Take consumes one attempt and returns its 1-based index.
func (b *Budget) Take() int { b.attempts++; return b.attempts }

// Attempts returns how many attempts were taken.
func (b *Budget) Attempts() int { return b.attempts }

// Remaining returns the time left before the deadline, or a large value.
func (b *Budget) Remaining() time.Duration {
	if b.Deadline.IsZero() {
		return 24 * time.Hour
	}
	return time.Until(b.Deadline)
}

// String is for logs.
func (b *Budget) String() string {
	return fmt.Sprintf("budget(%d/%d)", b.attempts, b.MaxAttempts)
}
