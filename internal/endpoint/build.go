// Package endpoint converts canonical requests to upstream wire formats and
// back. It performs no IO: every function here is pure.
package endpoint

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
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
// replaced and request.defaults/remove are applied, each as a targeted edit on
// the raw bytes (see patchRaw). For format=anthropic the canonical
// OpenAI-shaped body is converted by Go.
func BuildUpstream(req *protocol.CanonicalRequest, spec *provider.Spec, model provider.ModelSpec, ep provider.Endpoint) (*UpstreamRequest, error) {
	out := &UpstreamRequest{
		URL:     joinPath(spec.BaseURL, ep.Path),
		Method:  orDefault(ep.Method, http.MethodPost),
		Headers: map[string]string{},
		Query:   map[string]string{},
	}
	// Gemini addresses the model in the path (…/models/{model}:generateContent).
	// The endpoint declares {model} as a placeholder so one path serves every
	// model of the provider. The placeholder is replaced with the upstream name
	// — and, because authentication may append a key to the query, the
	// substitution happens before auth runs.
	if strings.Contains(out.URL, "{model}") {
		out.URL = strings.ReplaceAll(out.URL, "{model}", model.UpstreamName())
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
	streamUsage := EffectiveBool(model.StreamUsage, ep.StreamUsage)

	// The two byte-passthrough cases never decode the whole document: the model
	// field, declared defaults, removals and stream_options are applied as
	// targeted edits on the original bytes. This keeps field order and numeric
	// literals, and turns the most common request (OpenAI in, OpenAI out) into
	// a few small splices instead of a full parse + re-encode.
	//
	//   - the endpoint's format matches the client's: send the client's bytes;
	//   - the endpoint speaks openai: send the canonical bytes (identical to the
	//     client's for an OpenAI client) — but only when there is no model
	//     conversion to do first.
	var raw []byte
	switch {
	case ep.FormatOrDefault() == req.ClientFormat && len(req.ClientBody) > 0:
		raw = req.ClientBody
	case ep.FormatOrDefault() == "openai":
		raw = req.RawBody
	}
	if raw != nil {
		patched, err := patchRaw(raw, rules, modelField, model.UpstreamName(), req.Stream, streamUsage)
		if err != nil {
			return nil, err
		}
		out.Body = patched
		return out, nil
	}

	body, err := req.Body()
	if err != nil {
		return nil, protocol.NewError(protocol.ClassInvalidRequest, "invalid_json", "request body is not valid JSON")
	}

	// An omitted format means openai passthrough, so non-chat endpoints
	// (image/video/embedding/audio) need not declare it at all.
	switch ep.FormatOrDefault() {
	case "anthropic":
		converted, err := ToAnthropicRequest(body, providerModel(spec, model), ep, modelField)
		if err != nil {
			return nil, err
		}
		out.Body = marshalPatched(converted, rules, modelField, model.UpstreamName())
	case "responses":
		converted, err := ToResponsesRequest(body, providerModel(spec, model), rules, modelField)
		if err != nil {
			return nil, err
		}
		// The converter already set the model field; only the byte-level patch
		// for defaults/removals remains. Passing the rules again would repeat the
		// set, which is harmless, but its default map would already have been
		// consumed by the converter's own call.
		out.Body = marshalPatched(converted, provider.RequestRules{}, modelField, model.UpstreamName())
	case "openai":
		out.Body = marshalPatched(body, rules, modelField, model.UpstreamName())
	case "gemini":
		converted, err := ToGeminiRequest(body, providerModel(spec, model), rules)
		if err != nil {
			return nil, err
		}
		out.Body = marshalPatched(converted, provider.RequestRules{}, modelField, model.UpstreamName())
	default:
		return nil, protocol.NewError(protocol.ClassAdapter, "invalid_endpoint", "unknown format "+ep.Format)
	}
	return out, nil
}

// EncodeMultipartIfDeclared re-encodes a JSON outbound body as
// multipart/form-data when the model or endpoint declares multipart:true. It
// runs after every hook has shaped the request, because a hook edits the body
// as a JSON object: encoding earlier would turn ctx.request.body into opaque
// bytes. A body that is already multipart (or not a JSON object) is left alone.
func EncodeMultipartIfDeclared(out *UpstreamRequest, model provider.ModelSpec, ep provider.Endpoint) error {
	if !EffectiveBool(model.Multipart, ep.Multipart) || len(out.Body) == 0 {
		return nil
	}
	// The body decides, not the Content-Type header: a client multipart request
	// forwards its own Content-Type (with its own boundary), which describes the
	// client's bytes, not the JSON body a hook may have shaped since. A body
	// that is not a JSON object is assumed to be already-encoded bytes.
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(out.Body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil
	}
	encoded, contentType, err := encodeMultipart(doc)
	if err != nil {
		return protocol.NewError(protocol.ClassAdapter, "multipart_encode", err.Error())
	}
	out.Body = encoded
	for k := range out.Headers {
		if strings.EqualFold(k, "Content-Type") {
			delete(out.Headers, k)
		}
	}
	out.Headers["Content-Type"] = contentType
	return nil
}

// marshalPatched encodes a fully converted body, then applies any remaining
// rules with the same byte-level patch as the passthrough path. The converter
// itself may already have set the model field, so a second set is harmless.
func marshalPatched(obj map[string]any, rules provider.RequestRules, modelField, modelName string) []byte {
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	out, err := patchRaw(raw, rules, modelField, modelName, false, false)
	if err != nil {
		return raw
	}
	return out
}

// patchRaw applies the request rules to a JSON document without decoding it.
// The model field is always replaced; a declared default is written only when
// the key is absent; a declared removal is deleted; and stream_options is
// merged when the adapter asks for usage on a streamed request.
//
// Editing the raw bytes keeps field order and numeric literals exactly as the
// client sent them, so the passthrough stays passthrough. A document that is
// not a JSON object cannot be patched this way and is passed through unchanged;
// the engine's probe has already rejected a body without a model.
func patchRaw(raw []byte, r provider.RequestRules, modelField, modelName string, stream, streamUsage bool) ([]byte, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	doc := gjson.ParseBytes(raw)
	if !doc.IsObject() {
		return raw, nil
	}
	out := raw
	var err error
	set := func(path string, v any) {
		if err != nil {
			return
		}
		out, err = sjson.SetBytes(out, escapeSJSONPath(path), v)
	}
	if modelField != "" {
		set(modelField, modelName)
	}
	if err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "patch_body", err.Error())
	}
	for k, v := range r.Defaults {
		if !doc.Get(escapeGJSONPath(k)).Exists() {
			set(k, v)
		}
	}
	if err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "patch_body", err.Error())
	}
	for _, k := range r.Remove {
		path := escapeGJSONPath(k)
		if !doc.Get(path).Exists() {
			continue
		}
		if err != nil {
			return nil, protocol.NewError(protocol.ClassAdapter, "patch_body", err.Error())
		}
		out, err = sjson.DeleteBytes(out, escapeSJSONPath(k))
	}
	// Upstreams that speak the OpenAI wire format only send a usage frame when
	// asked; without it a passthrough stream reports no tokens and bills zero.
	// The client's own stream_options win.
	if stream && streamUsage {
		if opts := doc.Get("stream_options").Value(); opts == nil {
			if doc.Get("stream_options.include_usage").Exists() {
				return out, err
			}
			set("stream_options", map[string]any{"include_usage": true})
		}
	}
	if err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "patch_body", err.Error())
	}
	return out, nil
}

// escapeSJSONPath escapes the characters sjson treats as path syntax, so a key
// like "a.b" is addressed literally rather than as a nested path.
func escapeSJSONPath(p string) string {
	var b strings.Builder
	b.Grow(len(p) + 8)
	for _, r := range p {
		switch r {
		case '\\', '.', ':', '*', '?', '|', '@', '#', '[', ']', '{', '}', '(', ')':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// escapeGJSONPath is the same escaping for gjson lookups.
func escapeGJSONPath(p string) string { return escapeSJSONPath(p) }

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
