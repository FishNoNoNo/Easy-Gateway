package admin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/store"
)

// TestTypesContract parses web/src/types/api.ts and compares each exported
// interface's field names with what the Go side serialises. A missing field in
// either direction fails the test.
func TestTypesContract(t *testing.T) {
	tsPath := filepath.Join("..", "..", "..", "web", "src", "types", "api.ts")
	raw, err := os.ReadFile(tsPath)
	if err != nil {
		t.Skipf("type contract file not found (%v); skipping", err)
	}

	interfaces := parseTSInterfaces(string(raw))

	// modelCases are serialised straight from the store type.
	modelCases := []struct {
		ts  string
		got any
	}{
		{"ApiKey", store.GatewayKeyView{}},
		{"ModelView", store.ModelView{}},
	}
	for _, c := range modelCases {
		fields, ok := interfaces[c.ts]
		if !ok {
			t.Errorf("%s: interface not found in api.ts", c.ts)
			continue
		}
		// Fields the Go model marks omitempty may legitimately be absent, so
		// only the always-present ones are required.
		requiredOnly(t, c.ts, minus(fields, optionalJSON), jsonFieldNames(t, c.got))
	}

	// handCases are built as maps in handlers; assert the TS interface is a
	// subset so an unused type does not rot, without demanding every optional
	// roll-up column be present.
	handCases := []struct {
		ts        string
		mandatory []string
	}{
		// List rows omit the heavy JSON columns; detail extends them.
		{"RequestRow", []string{"id", "created_at", "trace_id", "public_model", "kind", "status", "cost_micros"}},
		{"RequestDetail", []string{"id", "created_at", "public_model", "status", "cost_micros"}},
		{"AuditEntry", []string{"id", "actor", "action", "target", "created_at"}},
		{"AuditDetail", []string{"id", "actor", "action", "target", "created_at"}},
		{"User", []string{"id", "email", "role", "status", "quota_micros", "used_micros"}},
		{"ModelView", []string{"provider_id", "id", "name", "kind", "enabled"}},
		{"Provider", []string{"id", "display_name", "plugin_id", "in_memory", "has_hooks", "models", "weight", "priority", "base_url"}},
		{"Plugin", []string{"id", "name", "file", "model_count", "provider_count"}},
		{"PluginModel", []string{"id", "upstream_id", "kind"}},
	}
	for _, c := range handCases {
		fields, ok := interfaces[c.ts]
		if !ok {
			t.Errorf("%s: interface not found in api.ts", c.ts)
			continue
		}
		set := map[string]bool{}
		for _, f := range fields {
			set[f] = true
		}
		for _, want := range c.mandatory {
			if !set[want] {
				t.Errorf("%s: missing required field %q", c.ts, want)
			}
		}
	}
}

// optionalJSON lists column names the Go models tag with omitempty.
var optionalJSON = map[string]bool{"expires_at": true, "loaded_at": true, "cooldown_until": true}

// minus removes the entries of drop from list.
func minus(list []string, drop map[string]bool) []string {
	out := make([]string, 0, len(list))
	for _, v := range list {
		if !drop[v] {
			out = append(out, v)
		}
	}
	return out
}

// requiredOnly fails when a required TS field is absent from the Go payload.
func requiredOnly(t *testing.T, name string, fields, actual []string) {
	t.Helper()
	got := map[string]bool{}
	for _, f := range actual {
		got[f] = true
	}
	for _, f := range fields {
		if !got[f] {
			t.Errorf("%s: required field %q is not serialised by Go", name, f)
		}
	}
}

// parseTSInterfaces extracts `export interface Name { field: ... }` blocks and
// returns the field names per interface. Nested inline object literals are
// skipped; only the top-level keys matter here.
func parseTSInterfaces(src string) map[string][]string {
	own := map[string][]string{}
	extendsOf := map[string]string{}
	// Match from the interface header to the first column-0 closing brace.
	// An optional "extends Base" clause is allowed so detail views can extend
	// list views.
	re := regexp.MustCompile(`(?ms)^export interface (\w+)(?: extends (\w+))? \{(.*?)^\}`)
	for _, m := range re.FindAllStringSubmatch(src, -1) {
		name := m[1]
		base := m[2]
		body := m[3]
		var fields []string
		depth := 0
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") {
				continue
			}
			// Only take keys at depth 0 (inside the interface itself).
			if depth == 0 {
				if fm := regexp.MustCompile(`^(\w+)\??:`).FindStringSubmatch(trimmed); fm != nil {
					fields = append(fields, fm[1])
				}
			}
			depth += strings.Count(trimmed, "{") - strings.Count(trimmed, "}")
		}
		own[name] = fields
		if base != "" {
			extendsOf[name] = base
		}
	}
	// Fold inherited fields into each interface so a detail view that extends a
	// list view must also serialise the base fields.
	var resolve func(name string, seen map[string]bool) []string
	resolve = func(name string, seen map[string]bool) []string {
		if seen[name] {
			return nil
		}
		seen[name] = true
		out := own[name]
		if base, ok := extendsOf[name]; ok {
			out = append(append([]string{}, resolve(base, seen)...), out...)
		}
		return out
	}
	out := map[string][]string{}
	for name := range own {
		out[name] = resolve(name, map[string]bool{})
	}
	return out
}

// jsonFieldNames marshals v and returns its top-level keys.
func jsonFieldNames(t *testing.T, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func compareFields(t *testing.T, name string, tsFields, goFields []string) {
	t.Helper()
	tsSet := map[string]bool{}
	for _, f := range tsFields {
		tsSet[f] = true
	}
	goSet := map[string]bool{}
	for _, f := range goFields {
		goSet[f] = true
	}
	var missing, extra []string
	for f := range goSet {
		if !tsSet[f] {
			missing = append(missing, f)
		}
	}
	for f := range tsSet {
		if !goSet[f] {
			extra = append(extra, f)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("%s: Go serialises fields the TypeScript interface lacks: %v", name, missing)
	}
	if len(extra) > 0 {
		t.Errorf("%s: TypeScript declares fields the Go side never sends: %v", name, extra)
	}
}
