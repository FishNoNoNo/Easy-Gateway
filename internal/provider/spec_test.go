package provider

import (
	"testing"
)

const specJSON = `{
  "apiVersion": 1,
  "id": "anthropic",
  "name": "Anthropic",
  "baseUrl": "https://api.anthropic.com",
  "auth": {"type": "header", "header": "x-api-key"},
  "headers": {"anthropic-version": "2023-06-01"},
  "models": [{
    "id": "claude-sonnet-4-5",
    "kind": "chat",
    "endpoints": [{"format": "anthropic", "path": "/v1/messages"}],
    "caps": {"stream": true, "tools": true, "vision": true},
    "limits": {"context": 200000, "maxOutput": 64000},
    "pricing": {"inputPerMTok": 3, "outputPerMTok": 15}
  }]
}`

func TestParseSpecAnthropic(t *testing.T) {
	s, errs := ParseSpec([]byte(specJSON))
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if s.ID != "anthropic" || s.Auth.Type != "header" {
		t.Fatalf("bad spec: %+v", s)
	}
	if !s.AutoExposeEnabled() || s.Weight() != 100 {
		t.Fatal("defaults wrong")
	}
	if s.Models[0].UpstreamName() != "claude-sonnet-4-5" {
		t.Fatal("upstream name wrong")
	}
}

func TestParseSpecWithoutBaseURL(t *testing.T) {
	// baseUrl is only a default: adapters and operators may leave it unset and
	// let endpoints/hooks/overrides supply the real address.
	raw := `{"apiVersion":1,"id":"x","name":"X",
		"models":[{"id":"m","kind":"chat","endpoints":[{"format":"openai","path":"/v1/x"}],
		"pricing":{"perRequest":1}}]}`
	s, errs := ParseSpec([]byte(raw))
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if s.BaseURL != "" {
		t.Fatalf("baseUrl should stay empty, got %q", s.BaseURL)
	}
}

func TestValidateRejectsAliasesField(t *testing.T) {
	raw := `{"apiVersion":1,"id":"x","name":"X","baseUrl":"https://e.com",
		"models":[{"id":"m","kind":"chat","aliases":["a"],
		"endpoints":[{"format":"openai","path":"/v1/x"}],
		"pricing":{"perRequest":1}}]}`
	_, errs := ParseSpec([]byte(raw))
	if !hasCode(errs, "forbidden_field") {
		t.Fatalf("expected forbidden_field, got %v", errs)
	}
}

func TestValidateEndpointFormat(t *testing.T) {
	s := &Spec{APIVersion: 1, ID: "x", Name: "X", BaseURL: "https://e.com",
		Models: []ModelSpec{{
			ID: "m", Kind: "chat",
			Endpoints: []Endpoint{{Format: "weird", Path: "/v1/x"}},
			Pricing:   &Pricing{},
		}}}
	errs := Validate(s)
	if !hasCode(errs, "invalid_endpoint") {
		t.Fatalf("expected invalid_endpoint, got %v", errs)
	}
}

func TestValidateEndpointFormatOmitted(t *testing.T) {
	// format is a chat-protocol shortcut, not a required field: omitting it
	// means openai passthrough.
	s := &Spec{APIVersion: 1, ID: "x", Name: "X", BaseURL: "https://e.com",
		Models: []ModelSpec{{
			ID: "m", Kind: "image",
			Endpoints: []Endpoint{{Path: "/v1/images/generations"}},
			Pricing:   &Pricing{},
		}}}
	if errs := Validate(s); len(errs) > 0 {
		t.Fatalf("omitted format must validate, got %v", errs)
	}
}

func TestValidateAnthropicFormatOnlyForChat(t *testing.T) {
	// anthropic converts Messages ⇄ chat completions; it has no meaning for a
	// non-chat kind, so reject it at load time rather than at request time.
	s := &Spec{APIVersion: 1, ID: "x", Name: "X", BaseURL: "https://e.com",
		Models: []ModelSpec{{
			ID: "m", Kind: "image",
			Endpoints: []Endpoint{{Format: "anthropic", Path: "/v1/messages"}},
			Pricing:   &Pricing{},
		}}}
	if errs := Validate(s); !hasCode(errs, "invalid_endpoint") {
		t.Fatalf("expected invalid_endpoint, got %v", errs)
	}
}

func TestValidateResponsesFormatOnlyForChat(t *testing.T) {
	// responses converts the Responses API ⇄ chat completions; like anthropic
	// it has no meaning for a non-chat kind.
	ok := &Spec{APIVersion: 1, ID: "x", Name: "X", BaseURL: "https://e.com",
		Models: []ModelSpec{{
			ID: "m", Kind: "chat",
			Endpoints: []Endpoint{{Format: "responses", Path: "/v1/responses"}},
			Pricing:   &Pricing{},
		}}}
	if errs := Validate(ok); len(errs) > 0 {
		t.Fatalf("responses on chat must validate, got %v", errs)
	}
	bad := &Spec{APIVersion: 1, ID: "x", Name: "X", BaseURL: "https://e.com",
		Models: []ModelSpec{{
			ID: "m", Kind: "image",
			Endpoints: []Endpoint{{Format: "responses", Path: "/v1/responses"}},
			Pricing:   &Pricing{},
		}}}
	if errs := Validate(bad); !hasCode(errs, "invalid_endpoint") {
		t.Fatalf("expected invalid_endpoint, got %v", errs)
	}
}

func TestValidateEndpointPath(t *testing.T) {
	s := &Spec{APIVersion: 1, ID: "x", Name: "X", BaseURL: "https://e.com",
		Models: []ModelSpec{{
			ID: "m", Kind: "chat",
			Endpoints: []Endpoint{{Format: "openai", Path: "v1/x"}},
			Pricing:   &Pricing{},
		}}}
	if errs := Validate(s); !hasCode(errs, "invalid_endpoint_path") {
		t.Fatalf("expected invalid_endpoint_path, got %v", errs)
	}
}

func TestValidateUnknownHook(t *testing.T) {
	s := &Spec{APIVersion: 1, ID: "x", Name: "X", BaseURL: "https://e.com",
		Hooks:  []string{"afterPol"},
		Models: []ModelSpec{{ID: "m", Kind: "chat", Endpoints: []Endpoint{{Format: "openai", Path: "/v1/x"}}, Pricing: &Pricing{}}}}
	if errs := Validate(s); !hasCode(errs, "unknown_hook") {
		t.Fatalf("expected unknown_hook, got %v", errs)
	}
}

func TestValidateHeaderRulesConflict(t *testing.T) {
	s := &Spec{APIVersion: 1, ID: "x", Name: "X", BaseURL: "https://e.com",
		HeaderRules: &HeaderRules{Request: &HeaderFilter{Allow: []string{"x-*"}, Deny: []string{"y"}}},
		Models:      []ModelSpec{{ID: "m", Kind: "chat", Endpoints: []Endpoint{{Format: "openai", Path: "/v1/x"}}, Pricing: &Pricing{}}}}
	if errs := Validate(s); !hasCode(errs, "header_rules_conflict") {
		t.Fatalf("expected header_rules_conflict, got %v", errs)
	}
}

func TestValidateMissingPricing(t *testing.T) {
	s := &Spec{APIVersion: 1, ID: "x", Name: "X", BaseURL: "https://e.com",
		Models: []ModelSpec{{ID: "m", Kind: "chat", Endpoints: []Endpoint{{Format: "openai", Path: "/v1/x"}}}}}
	if errs := Validate(s); !hasCode(errs, "missing_pricing") {
		t.Fatalf("expected missing_pricing, got %v", errs)
	}
	s.Hooks = []string{"beforeSettle"}
	if errs := Validate(s); hasCode(errs, "missing_pricing") {
		t.Fatal("beforeSettle should satisfy pricing")
	}
}

func TestMatchHeader(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"x-*", "x-request-id", true},
		{"x-*", "X-Tenant", true},
		{"x-*", "authorization", false},
		{"*", "anything", true},
		{"anthropic-beta", "Anthropic-Beta", true},
	}
	for _, c := range cases {
		if got := MatchHeader(c.pattern, c.name); got != c.want {
			t.Errorf("MatchHeader(%q,%q)=%v want %v", c.pattern, c.name, got, c.want)
		}
	}
}

func TestFilterHeadersAllowDeny(t *testing.T) {
	in := map[string]string{"X-Tenant": "a", "Authorization": "b", "Other": "c"}
	got := FilterHeaders(&HeaderFilter{Allow: []string{"x-*"}}, in)
	if len(got) != 1 || got["X-Tenant"] != "a" {
		t.Fatalf("allow wrong: %v", got)
	}
	got = FilterHeaders(&HeaderFilter{Deny: []string{"auth*"}}, in)
	if _, ok := got["Authorization"]; ok || len(got) != 2 {
		t.Fatalf("deny wrong: %v", got)
	}
	if FilterHeaders(nil, in) == nil || len(FilterHeaders(nil, in)) != 3 {
		t.Fatal("nil filter must pass through")
	}
}

func hasCode(errs []ValidationError, code string) bool {
	for _, e := range errs {
		if e.Code == code {
			return true
		}
	}
	return false
}
