package protocol

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrorClass is the classified cause of a failure. It drives retry behaviour
// and the HTTP status returned to the client.
type ErrorClass string

const (
	ClassClient         ErrorClass = "client"
	ClassAuth           ErrorClass = "auth"
	ClassRate           ErrorClass = "rate"
	ClassOverload       ErrorClass = "overload"
	ClassNetwork        ErrorClass = "network"
	ClassTimeout        ErrorClass = "timeout"
	ClassInvalidRequest ErrorClass = "invalid_request"
	ClassModelNotFound  ErrorClass = "model_not_found"
	ClassContent        ErrorClass = "content"
	ClassAdapter        ErrorClass = "adapter"
	ClassCapability     ErrorClass = "capability"
	ClassUpstream       ErrorClass = "upstream"
	// ClassGateway is for gateway-side faults: pool exhausted, busy, internal.
	ClassGateway ErrorClass = "gateway"
)

// Retriable reports whether the class may be retried by default.
func (c ErrorClass) Retriable() bool {
	switch c {
	case ClassNetwork, ClassTimeout, ClassRate, ClassOverload, ClassUpstream:
		return true
	case ClassAdapter:
		return true // at most one retry; caller enforces the limit
	}
	return false
}

// Scope identifies which layer owns the failure.
type Scope string

const (
	ScopeKey      Scope = "key"
	ScopeTarget   Scope = "target"
	ScopeProvider Scope = "provider"
	ScopeUpstream Scope = "upstream"
	ScopeClient   Scope = "client"
	ScopeGateway  Scope = "gateway"
)

// UpstreamError carries the raw upstream response for logging and for the
// onError hook. It is never returned to a client as-is.
type UpstreamError struct {
	Status  int
	Code    string
	Message string
	Body    any
}

// MaxRecordedBody caps how much of an upstream body a request record keeps.
// Error bodies are small in practice; the cap exists only so a misbehaving
// upstream cannot write an unbounded row.
const MaxRecordedBody = 64 << 10

// RecordBody returns an upstream body in the form a request record stores it:
// the exact bytes, cut at MaxRecordedBody. It never parses or reshapes them, so
// a body the gateway could not interpret is still readable in the record.
//
// The cut is at MaxRecordedBody bytes and may split a multi-byte rune, so the
// result is made valid UTF-8: a text column (Postgres TEXT among them) rejects
// invalid bytes outright, and a gzipped or mislabeled error body must leave a
// trace rather than fail the write that records the failure. A JSON or HTML
// error body is unaffected.
func RecordBody(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if len(raw) > MaxRecordedBody {
		raw = raw[:MaxRecordedBody]
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	// Invalid UTF-8 reaches here only for a binary or mislabeled body; a text
	// column rejects it outright, so it is made storable rather than dropped.
	return strings.ToValidUTF8(string(raw), "�")
}

// GatewayError is the error type that crosses toward the HTTP layer.
type GatewayError struct {
	Class      ErrorClass
	Scope      Scope
	Code       string
	Message    string
	HTTPStatus int
	Retriable  bool
	Upstream   *UpstreamError
	// RawBody is the upstream response body exactly as it arrived. It is kept
	// for the request record only: it never reaches a client, and nothing in the
	// gateway parses it.
	RawBody []byte
	// RetryAfter is the Retry-After the upstream asked for, when it sent one.
	// Key cooldown and the retry loop honour it; zero means the upstream did not
	// say.
	RetryAfter time.Duration
}

func (e *GatewayError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

// NewError builds a GatewayError with a sensible HTTP status derived from the
// class unless one is supplied via the options.
func NewError(class ErrorClass, code, message string) *GatewayError {
	e := &GatewayError{Class: class, Code: code, Message: message, Retriable: class.Retriable()}
	e.HTTPStatus = DefaultHTTPStatus(class)
	return e
}

// WithScope sets the error scope and returns the receiver for chaining.
func (e *GatewayError) WithScope(s Scope) *GatewayError { e.Scope = s; return e }

// WithStatus overrides the HTTP status.
func (e *GatewayError) WithStatus(s int) *GatewayError { e.HTTPStatus = s; return e }

// WithUpstream attaches the raw upstream error.
func (e *GatewayError) WithUpstream(u *UpstreamError) *GatewayError { e.Upstream = u; return e }

// WithRawBody attaches the upstream response body verbatim, for the record.
func (e *GatewayError) WithRawBody(b []byte) *GatewayError { e.RawBody = b; return e }

// WithRetriable overrides the default retriable flag.
func (e *GatewayError) WithRetriable(r bool) *GatewayError { e.Retriable = r; return e }

// WithRetryAfter attaches the upstream's Retry-After.
func (e *GatewayError) WithRetryAfter(d time.Duration) *GatewayError { e.RetryAfter = d; return e }

// DefaultHTTPStatus maps an error class to the status returned to a client.
func DefaultHTTPStatus(c ErrorClass) int {
	switch c {
	case ClassAuth:
		return 401
	case ClassRate:
		return 429
	case ClassInvalidRequest, ClassCapability, ClassContent:
		return 400
	case ClassClient:
		// The upstream rejected this request (4xx). Passing 4xx through keeps
		// the client from reading a gateway fault into an upstream refusal.
		return 422
	case ClassModelNotFound:
		return 404
	case ClassTimeout:
		return 504
	case ClassNetwork, ClassOverload, ClassUpstream:
		return 502
	default:
		return 500
	}
}

// AsGateway extracts a *GatewayError from err, wrapping anything else as an
// adapter-class error so no raw error ever reaches the client.
func AsGateway(err error, fallbackCode string) *GatewayError {
	if err == nil {
		return nil
	}
	var ge *GatewayError
	if errors.As(err, &ge) {
		return ge
	}
	e := NewError(ClassAdapter, fallbackCode, err.Error())
	return e
}
