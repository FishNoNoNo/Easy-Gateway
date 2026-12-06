package router

import (
	"math/rand"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

func loadedProvider(id string, models ...provider.ModelSpec) *provider.LoadedProvider {
	return &provider.LoadedProvider{
		Spec: &provider.Spec{APIVersion: 1, ID: id, Name: id, BaseURL: "https://" + id + ".example", Models: models},
	}
}

func chatModel(id string) provider.ModelSpec {
	return provider.ModelSpec{ID: id, Kind: protocol.KindChat,
		Endpoints: []provider.Endpoint{{Format: "openai", Path: "/v1/chat/completions"}},
		Pricing:   &provider.Pricing{}}
}

// prov creates a provider instance whose plugin id equals its own id, which is
// how the test adapters are keyed in the registry.
func prov(id string, weight, priority int) *store.Provider {
	return &store.Provider{
		ID: id, DisplayName: id, PluginID: id,
		Enabled: true, Weight: weight, Priority: priority,
	}
}

func model(providerID, id, alias string) *store.Model {
	return &store.Model{ProviderID: providerID, ID: id, Alias: alias, Kind: "chat", Enabled: true}
}

// build wires one provider's adapter plus the given DB model rows.
func build(t *testing.T, providers []*store.Provider, models []*store.Model, loaded map[string]*provider.LoadedProvider) *Router {
	t.Helper()
	r := New()
	r.Replace(providers, models, loaded)
	return r
}

func TestDeclaredModelIsVisibleUnderItsID(t *testing.T) {
	r := build(t,
		[]*store.Provider{prov("p1", 100, 0)},
		[]*store.Model{model("p1", "m1", "")},
		map[string]*provider.LoadedProvider{"p1": loadedProvider("p1", chatModel("m1"))})

	res, err := r.Resolve("m1")
	if err != nil {
		t.Fatal(err)
	}
	if res.PublicName != "m1" || len(res.Groups) != 1 || len(res.Groups[0]) != 1 {
		t.Fatalf("bad resolution: %+v", res)
	}
	if res.Groups[0][0].ProviderID != "p1" || res.Groups[0][0].ModelID != "m1" {
		t.Fatalf("bad candidate: %+v", res.Groups[0][0])
	}
}

func TestAliasHidesOriginalName(t *testing.T) {
	r := build(t,
		[]*store.Provider{prov("p1", 100, 0)},
		[]*store.Model{model("p1", "m1", "m2")},
		map[string]*provider.LoadedProvider{"p1": loadedProvider("p1", chatModel("m1"))})

	if _, err := r.Resolve("m1"); err == nil {
		t.Fatal("original name must not resolve once an alias is set")
	}
	res, err := r.Resolve("m2")
	if err != nil {
		t.Fatalf("alias should resolve: %v", err)
	}
	if res.Groups[0][0].ModelID != "m1" {
		t.Fatalf("alias must route to the upstream model, got %+v", res.Groups[0][0])
	}
}

func TestSameNameAcrossProvidersIsOneName(t *testing.T) {
	r := build(t,
		[]*store.Provider{prov("p1", 100, 0), prov("p2", 100, 0)},
		[]*store.Model{model("p1", "m1", ""), model("p2", "m1", "")},
		map[string]*provider.LoadedProvider{
			"p1": loadedProvider("p1", chatModel("m1")),
			"p2": loadedProvider("p2", chatModel("m1")),
		})

	if names := r.Names(); len(names) != 1 || names[0] != "m1" {
		t.Fatalf("expected a single visible name, got %v", names)
	}
	res, _ := r.Resolve("m1")
	if len(res.Groups[0]) != 2 {
		t.Fatalf("both providers should be candidates, got %+v", res.Groups[0])
	}
}

// The case the user asked about: A's alias equals B's ID.
func TestAliasMayCollideWithAnotherModelsID(t *testing.T) {
	r := build(t,
		[]*store.Provider{prov("p1", 100, 0), prov("p2", 100, 0)},
		[]*store.Model{
			model("p1", "m1", "m3"), // p1/m1 exposed as m3
			model("p2", "m3", ""),   // p2 already declares m3
		},
		map[string]*provider.LoadedProvider{
			"p1": loadedProvider("p1", chatModel("m1")),
			"p2": loadedProvider("p2", chatModel("m3")),
		})

	res, err := r.Resolve("m3")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Groups[0]) != 2 {
		t.Fatalf("m3 should have two targets, got %+v", res.Groups[0])
	}
	// m1 itself must not be visible.
	if _, err := r.Resolve("m1"); err == nil {
		t.Fatal("m1 must be hidden behind its alias")
	}
}

func TestPriorityGroupsAndProviderWeight(t *testing.T) {
	r := build(t,
		[]*store.Provider{prov("primary", 100, 0), prov("backup", 100, 1)},
		[]*store.Model{model("primary", "m", ""), model("backup", "m", "")},
		map[string]*provider.LoadedProvider{
			"primary": loadedProvider("primary", chatModel("m")),
			"backup":  loadedProvider("backup", chatModel("m")),
		})

	res, _ := r.Resolve("m")
	if len(res.Groups) != 2 {
		t.Fatalf("expected two priority groups, got %d", len(res.Groups))
	}
	if res.Groups[0][0].ProviderID != "primary" {
		t.Fatalf("lower priority value must come first, got %+v", res.Groups[0])
	}
}

func TestProviderWeightSplitsTraffic(t *testing.T) {
	group := []Candidate{{ProviderID: "a", Weight: 9}, {ProviderID: "b", Weight: 1}}
	rnd := rand.New(rand.NewSource(42))
	counts := map[string]int{}
	for i := 0; i < 20000; i++ {
		c, ok := Pick(group, nil, rnd)
		if !ok {
			t.Fatal("no candidate")
		}
		counts[c.ProviderID]++
	}
	if counts["a"] < 17000 || counts["b"] > 3000 {
		t.Fatalf("weighted split looks wrong: %v", counts)
	}
}

func TestDisabledModelAndProviderAreSkipped(t *testing.T) {
	p2 := prov("p2", 100, 0)
	p2.Enabled = false
	r := build(t,
		[]*store.Provider{prov("p1", 100, 0), p2},
		[]*store.Model{
			model("p1", "off", ""),
			model("p2", "gone", ""),
		},
		map[string]*provider.LoadedProvider{
			"p1": loadedProvider("p1", chatModel("off")),
			"p2": loadedProvider("p2", chatModel("gone")),
		})
	// Disable p1's model explicitly.
	r.Replace(
		[]*store.Provider{prov("p1", 100, 0), p2},
		[]*store.Model{
			{ProviderID: "p1", ID: "off", Kind: "chat", Enabled: false},
			model("p2", "gone", ""),
		},
		map[string]*provider.LoadedProvider{
			"p1": loadedProvider("p1", chatModel("off")),
			"p2": loadedProvider("p2", chatModel("gone")),
		})
	if names := r.Names(); len(names) != 0 {
		t.Fatalf("disabled model and disabled provider must both be hidden, got %v", names)
	}
}

func TestNameMatchIsCaseInsensitive(t *testing.T) {
	r := build(t,
		[]*store.Provider{prov("p1", 100, 0)},
		[]*store.Model{model("p1", "GPT-4o", "")},
		map[string]*provider.LoadedProvider{"p1": loadedProvider("p1", chatModel("GPT-4o"))})

	res, err := r.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("lookup should be case-insensitive: %v", err)
	}
	if res.PublicName != "GPT-4o" {
		t.Fatalf("display name should keep original case, got %q", res.PublicName)
	}
}

func TestCandidateCarriesBaseURLOverride(t *testing.T) {
	p := prov("p1", 100, 0)
	p.BaseURL = "https://mirror.example"
	r := build(t,
		[]*store.Provider{p},
		[]*store.Model{model("p1", "m1", "")},
		map[string]*provider.LoadedProvider{"p1": loadedProvider("p1", chatModel("m1"))})

	res, _ := r.Resolve("m1")
	if res.Groups[0][0].BaseURL != "https://mirror.example" {
		t.Fatalf("base url override not propagated: %+v", res.Groups[0][0])
	}
}
