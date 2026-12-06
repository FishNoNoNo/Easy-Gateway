package provider

import "testing"

func TestRegistryGetReplace(t *testing.T) {
	r := NewRegistry()
	if _, ok := r.Get("x"); ok {
		t.Fatal("empty registry should miss")
	}
	r.Replace(&Snapshot{Version: 1, Providers: map[string]*LoadedProvider{
		"x": {Spec: &Spec{ID: "x"}, HasHooks: false},
	}})
	p, ok := r.Get("x")
	if !ok || p.Spec.ID != "x" {
		t.Fatal("replace did not take effect")
	}
	if r.Snapshot().Version != 1 {
		t.Fatal("version not stored")
	}
}

func TestHasHooksFromSpec(t *testing.T) {
	if HasHooks(&Spec{}) {
		t.Fatal("no hooks declared")
	}
	if !HasHooks(&Spec{Hooks: []string{"beforeRequest"}}) {
		t.Fatal("declared hook must be detected")
	}
}
