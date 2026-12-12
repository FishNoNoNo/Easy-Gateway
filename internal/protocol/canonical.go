package protocol

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"sync"
)

// CanonicalRequest is the ingress form of every request. The gateway's public
// wire shape is OpenAI's, so OpenAI-compatible upstreams can be served from
// RawBody without parsing anything.
type CanonicalRequest struct {
	Model  string
	Kind   Kind
	Stream bool
	// ClientFormat is the wire protocol the client spoke: "openai",
	// "anthropic" or "responses". RawBody has already been converted to the
	// canonical OpenAI chat shape by the time the engine sees it; this field
	// records where it came from, so routing can prefer an endpoint that
	// speaks the same protocol and hooks can branch on it.
	ClientFormat string
	// ClientBody is the request exactly as the client sent it, before the
	// inbound conversion. It is empty when the client already spoke the
	// canonical shape (or the body did not need conversion). An endpoint whose
	// format equals ClientFormat sends these bytes directly, so fields the
	// canonical shape has no slot for survive the trip.
	ClientBody []byte
	// Method and Path are the inbound public request line. They are not used
	// to route; they exist so adapters can tell which client call they are
	// answering (create vs. status vs. content) from ctx.client.
	Method  string
	Path    string
	RawBody []byte
	Headers http.Header
	Query   url.Values

	once sync.Once
	body map[string]any
	err  error
}

// SetRawBody records the request body and resets any cached parse.
func (r *CanonicalRequest) SetRawBody(b []byte) {
	r.RawBody = b
	r.once = sync.Once{}
	r.body = nil
	r.err = nil
}

// ClientWireBody returns the body to send to an endpoint that speaks f.
//
// When the endpoint's format matches the client's, the client's own bytes are
// returned: they are already in that wire shape, and re-deriving them through
// the canonical form would drop fields it has no slot for. Otherwise the
// canonical RawBody is returned and the caller converts as usual.
func (r *CanonicalRequest) ClientWireBody(f string) (map[string]any, bool) {
	if f == "" || f == "openai" || r.ClientFormat != f || len(r.ClientBody) == 0 {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(r.ClientBody))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	return m, true
}

// Body returns the parsed request body, parsing it once on first use. A body
// that is not a JSON object yields an empty map.
func (r *CanonicalRequest) Body() (map[string]any, error) {
	r.once.Do(func() {
		r.body = map[string]any{}
		if len(bytes.TrimSpace(r.RawBody)) == 0 {
			return
		}
		dec := json.NewDecoder(bytes.NewReader(r.RawBody))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			r.err = err
			return
		}
		if m, ok := v.(map[string]any); ok {
			r.body = m
		}
	})
	return r.body, r.err
}

// ModelListEntry is one element of GET /v1/models.
type ModelListEntry struct {
	ID      string          `json:"id"`
	Object  string          `json:"object"`
	Created int64           `json:"created"`
	OwnedBy string          `json:"owned_by"`
	Kind    string          `json:"kind,omitempty"`
	Caps    map[string]bool `json:"caps,omitempty"`
}

// ModelList is the GET /v1/models response.
type ModelList struct {
	Object string           `json:"object"`
	Data   []ModelListEntry `json:"data"`
}

// ErrorBody is the OpenAI-compatible error envelope.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail is the inner error object.
type ErrorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
}

// ErrorTypeFor maps a class to the OpenAI error `type` string.
func ErrorTypeFor(c ErrorClass) string {
	switch c {
	case ClassAuth:
		return "authentication_error"
	case ClassRate:
		return "rate_limit_error"
	case ClassInvalidRequest, ClassModelNotFound, ClassCapability, ClassContent, ClassClient:
		return "invalid_request_error"
	case ClassAdapter, ClassGateway:
		return "gateway_error"
	default:
		return "api_error"
	}
}
