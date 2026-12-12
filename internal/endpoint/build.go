// Package endpoint converts canonical requests to upstream wire formats and
// back. It performs no IO: every function here is pure.
package endpoint

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
)

// UpstreamRequest is the fully assembled request handed to the HTTP client.
type UpstreamRequest struct {
	URL     string
	Method  string
	Headers map[string]string
	Query   map[string]string
	Body    []byte // serialised; nil for bodyless requests
}

// BuildUpstream assembles the outbound request for one endpoint.
//
// For format=openai the body is byte-passthrough: only the model field is
// replaced and request.defaults/remove are applied. For format=anthropic the
// canonical OpenAI-shaped body is converted by Go.
func BuildUpstream(req *protocol.CanonicalRequest, spec *provider.Spec, model provider.ModelSpec, ep provider.Endpoint) (*UpstreamRequest, error) {
	body, err := req.Body()
	if err != nil {
		return nil, protocol.NewError(protocol.ClassInvalidRequest, "invalid_json", "request body is not valid JSON")
	}
	// format matching the client: the client's own bytes are already in that
	// shape, so send them instead of round-tripping through the canonical form.
	// The round trip is not merely wasteful — it drops fields the canonical
	// shape has no slot for (store, reasoning, thinking blocks, cache_control).
	directBody, direct := req.ClientWireBody(ep.FormatOrDefault())
	if direct {
		body = directBody
	}

	out := &UpstreamRequest{
		URL:     joinPath(spec.BaseURL, ep.Path),
		Method:  orDefault(ep.Method, http.MethodPost),
		Headers: map[string]string{},
		Query:   map[string]string{},
	}

	// Merge headers: provider -> model -> endpoint.
	for k, v := range spec.Headers {
		out.Headers[k] = v
	}
	for k, v := range model.Headers {
		out.Headers[k] = v
	}
	for k, v := range ep.Headers {
		out.Headers[k] = v
	}

	rules := mergeRequestRules(model.Request, ep.Request)
	modelField := orDefault(rules.ModelField, "model")

	// An omitted format means openai passthrough, so non-chat endpoints
	// (image/video/embedding/audio) need not declare it at all.
	switch ep.FormatOrDefault() {
	case "openai":
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, protocol.NewError(protocol.ClassInvalidRequest, "invalid_body", err.Error())
		}
		out.Body = applyRules(raw, body, rules, modelField, model.UpstreamName())
		out.Body = applyStreamUsage(out.Body, body, req.Stream, EffectiveBool(model.StreamUsage, ep.StreamUsage))
	case "anthropic":
		if direct {
			// Already a Messages body: only the model field and the declared
			// rules apply, exactly as for an openai passthrough.
			b, err := applyDirect(body, rules, model.UpstreamName(), modelField, "anthropic")
			if err != nil {
				return nil, err
			}
			out.Body = b
			break
		}
		converted, err := ToAnthropicRequest(body, providerModel(spec, model), ep, modelField)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(converted)
		if err != nil {
			return nil, protocol.NewError(protocol.ClassAdapter, "anthropic_encode", err.Error())
		}
		out.Body = applyRules(raw, converted, rules, modelField, model.UpstreamName())
	case "responses":
		if direct {
			b, err := applyDirect(body, rules, model.UpstreamName(), modelField, "responses")
			if err != nil {
				return nil, err
			}
			out.Body = b
			break
		}
		converted, err := ToResponsesRequest(body, providerModel(spec, model))
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(converted)
		if err != nil {
			return nil, protocol.NewError(protocol.ClassAdapter, "responses_encode", err.Error())
		}
		out.Body = applyRules(raw, converted, rules, modelField, model.UpstreamName())
	default:
		return nil, protocol.NewError(protocol.ClassAdapter, "invalid_endpoint", "unknown format "+ep.Format)
	}
	return out, nil
}

// applyDirect rewrites the model field of a body that is already in the target
// wire shape and applies the declared request rules. The upstream speaks the
// same protocol, so its model field is the protocol's own; rules.ModelField
// still wins when an adapter declares one.
func applyDirect(body map[string]any, r provider.RequestRules, modelName, modelField, format string) ([]byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, format+"_encode", err.Error())
	}
	return applyRules(raw, body, r, orDefault(modelField, "model"), modelName), nil
}

// applyRules sets the model field, merges defaults (existing keys win), and
// deletes removed keys.
func applyRules(raw []byte, obj map[string]any, r provider.RequestRules, modelField, modelName string) []byte {
	if obj == nil {
		return raw
	}
	changed := false
	if modelField != "" {
		obj[modelField] = modelName
		changed = true
	}
	for k, v := range r.Defaults {
		if _, exists := obj[k]; !exists {
			obj[k] = v
			changed = true
		}
	}
	for _, k := range r.Remove {
		if _, exists := obj[k]; exists {
			delete(obj, k)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return b
}

// applyStreamUsage injects stream_options.include_usage when the adapter asks
// for usage on a streamed request. Upstreams that speak the OpenAI wire format
// only send a usage frame when asked; without it a passthrough stream reports
// no tokens and would bill zero. The user's own stream_options win.
func applyStreamUsage(raw []byte, obj map[string]any, stream, wanted bool) []byte {
	if !stream || !wanted || obj == nil {
		return raw
	}
	opts, _ := obj["stream_options"].(map[string]any)
	if opts == nil {
		opts = map[string]any{}
		obj["stream_options"] = opts
	}
	if _, exists := opts["include_usage"]; exists {
		return raw
	}
	opts["include_usage"] = true
	b, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return b
}

func mergeRequestRules(model, ep *provider.RequestRules) provider.RequestRules {
	var out provider.RequestRules
	if model != nil {
		out = *model
	}
	if ep != nil {
		if ep.ModelField != "" {
			out.ModelField = ep.ModelField
		}
		if len(ep.Defaults) > 0 {
			merged := map[string]any{}
			for k, v := range out.Defaults {
				merged[k] = v
			}
			for k, v := range ep.Defaults {
				merged[k] = v
			}
			out.Defaults = merged
		}
		if len(ep.Remove) > 0 {
			out.Remove = append(append([]string{}, out.Remove...), ep.Remove...)
		}
	}
	return out
}

func providerModel(spec *provider.Spec, m provider.ModelSpec) provider.ModelSpec {
	if m.UpstreamID == "" {
		m.UpstreamID = m.ID
	}
	return m
}

func joinPath(base, path string) string {
	base = strings.TrimRight(base, "/")
	if path == "" {
		return base
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return base + path
}

// EffectiveUsagePath resolves the usage path for an endpoint.
func EffectiveUsagePath(model provider.ModelSpec, ep provider.Endpoint) *provider.UsagePath {
	if ep.Usage != nil {
		return ep.Usage
	}
	return model.Usage
}

// EffectiveStreamFormat resolves the stream format (default sse).
func EffectiveStreamFormat(model provider.ModelSpec, ep provider.Endpoint) string {
	if ep.StreamFormat != "" {
		return ep.StreamFormat
	}
	return "sse"
}

// EndpointsForClient orders a model's endpoints so the ones whose format
// matches the client's wire protocol are tried first. A matching endpoint needs
// no conversion at all, which is both the cheapest path and the lossless one
// (a convert round trip drops fields the canonical shape has no slot for).
//
// Endpoints that do not match keep their declared relative order behind the
// matching ones, so the existing failover chain is preserved. An empty or
// unknown client format leaves the declaration order untouched.
func EndpointsForClient(model provider.ModelSpec, clientFormat string) []provider.Endpoint {
	eps := model.EffectiveEndpoints()
	if len(eps) < 2 || clientFormat == "" {
		return eps
	}
	matches := make([]provider.Endpoint, 0, len(eps))
	rest := make([]provider.Endpoint, 0, len(eps))
	for _, ep := range eps {
		if ep.FormatOrDefault() == clientFormat {
			matches = append(matches, ep)
		} else {
			rest = append(rest, ep)
		}
	}
	if len(matches) == 0 {
		return eps
	}
	return append(matches, rest...)
}

// EffectiveBool resolves a *bool override chain.
func EffectiveBool(modelVal, epVal *bool) bool {
	if epVal != nil {
		return *epVal
	}
	if modelVal != nil {
		return *modelVal
	}
	return false
}

// BusinessErrorOf returns the model's business error rule.
func BusinessErrorOf(model provider.ModelSpec, ep provider.Endpoint) *provider.BusinessError {
	return model.BusinessError
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
