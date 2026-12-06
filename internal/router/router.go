// Package router resolves a client-visible model name to candidate
// provider/model pairs. A model's visible name is its Alias when set, otherwise
// its ID; several providers may declare the same name, in which case requests
// are split by weight and priority.
package router

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// Candidate is one provider/model pair that can serve a visible name.
type Candidate struct {
	ProviderID string
	// PluginID is the adapter file backing the provider; the engine uses it to
	// look up the compiled spec.
	PluginID string
	ModelID  string
	// Name is the client-visible name this candidate was registered under.
	Name     string
	Weight   int    // provider weight
	Priority int    // provider priority
	BaseURL  string // provider base_url override; empty means adapter default
	Spec     *provider.Spec
	Model    provider.ModelSpec
}

// Resolution is the resolved target set for one visible name. Candidates are
// grouped by ascending priority; within a group, selection is weighted.
type Resolution struct {
	PublicName string
	Kind       protocol.Kind
	Groups     [][]Candidate
}

// Router holds an immutable routing snapshot.
type Router struct {
	cur atomic.Pointer[routingSnapshot]
	mu  sync.Mutex // guards rebuilds
}

// routingSnapshot maps lowercase visible names to resolutions.
type routingSnapshot struct {
	byName  map[string]*Resolution
	version int64
	builtAt time.Time
}

// New creates an empty router.
func New() *Router {
	r := &Router{}
	r.cur.Store(&routingSnapshot{byName: map[string]*Resolution{}})
	return r
}

// Replace rebuilds the snapshot from provider rows, declared models and loaded
// adapters. Disabled models, disabled providers and rows without a loaded
// adapter are skipped.
func (r *Router) Replace(providers []*store.Provider, models []*store.Model, loaded map[string]*provider.LoadedProvider) {
	providerByID := make(map[string]*store.Provider, len(providers))
	for _, p := range providers {
		providerByID[p.ID] = p
	}

	// Group candidates by their client-visible (lower-cased) name.
	byName := map[string][]target{}
	kindByName := map[string]protocol.Kind{}
	displayName := map[string]string{}

	for _, m := range models {
		if !m.Enabled {
			continue
		}
		p := providerByID[m.ProviderID]
		if p == nil || !p.Enabled {
			continue
		}
		lp, ok := loaded[p.PluginID]
		if !ok || lp.Spec == nil {
			continue
		}
		model, found := findModel(lp.Spec, m.ID)
		if !found {
			continue
		}
		name := m.Name()
		if name == "" {
			continue
		}
		key := strings.ToLower(name)

		// Two providers disagreeing on a name's kind: keep the first.
		if k, seen := kindByName[key]; seen && k != protocol.Kind(m.Kind) {
			continue
		}
		kindByName[key] = protocol.Kind(m.Kind)
		displayName[key] = name

		byName[key] = append(byName[key], target{
			cand: Candidate{
				ProviderID: m.ProviderID, PluginID: p.PluginID, ModelID: m.ID, Name: name,
				Weight: p.Weight, Priority: p.Priority, BaseURL: p.BaseURL,
				Spec: lp.Spec, Model: model,
			},
			kind: protocol.Kind(m.Kind),
		})
	}

	out := make(map[string]*Resolution, len(byName))
	for key, targets := range byName {
		groups := groupByPriority(targets)
		if len(groups) == 0 {
			continue
		}
		out[key] = &Resolution{
			PublicName: displayName[key],
			Kind:       kindByName[key],
			Groups:     groups,
		}
	}
	r.cur.Store(&routingSnapshot{byName: out, version: time.Now().UnixNano(), builtAt: time.Now()})
}

// target pairs a candidate with the kind it was declared under.
type target struct {
	cand Candidate
	kind protocol.Kind
}

// groupByPriority buckets candidates by provider priority, ascending.
func groupByPriority(targets []target) [][]Candidate {
	byPriority := map[int][]Candidate{}
	for _, t := range targets {
		byPriority[t.cand.Priority] = append(byPriority[t.cand.Priority], t.cand)
	}
	priorities := make([]int, 0, len(byPriority))
	for p := range byPriority {
		priorities = append(priorities, p)
	}
	sort.Ints(priorities)
	groups := make([][]Candidate, 0, len(priorities))
	for _, p := range priorities {
		groups = append(groups, byPriority[p])
	}
	return groups
}

func findModel(spec *provider.Spec, id string) (provider.ModelSpec, bool) {
	for _, m := range spec.Models {
		if m.ID == id {
			return m, true
		}
	}
	return provider.ModelSpec{}, false
}

// Resolve looks up a visible model name. Matching is case-insensitive.
func (r *Router) Resolve(name string) (*Resolution, error) {
	s := r.cur.Load()
	res, ok := s.byName[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return nil, protocol.NewError(protocol.ClassModelNotFound, "model_not_found", "unknown model: "+name)
	}
	return res, nil
}

// Names returns every visible name, sorted.
func (r *Router) Names() []string {
	s := r.cur.Load()
	out := make([]string, 0, len(s.byName))
	for n := range s.byName {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// AllResolutions returns every distinct visible name, sorted by name.
func (r *Router) AllResolutions() []*Resolution {
	s := r.cur.Load()
	out := make([]*Resolution, 0, len(s.byName))
	for _, res := range s.byName {
		out = append(out, res)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PublicName < out[j].PublicName })
	return out
}

// Pick chooses a candidate from one priority group by weight, skipping
// candidates rejected by healthy. Weight 0 means fallback-only.
func Pick(group []Candidate, healthy func(Candidate) bool, rnd *rand.Rand) (Candidate, bool) {
	eligible := make([]Candidate, 0, len(group))
	var zero []Candidate
	for _, c := range group {
		if healthy != nil && !healthy(c) {
			continue
		}
		if c.Weight <= 0 {
			zero = append(zero, c)
			continue
		}
		eligible = append(eligible, c)
	}
	if len(eligible) == 0 {
		if len(zero) > 0 {
			return zero[rnd.Intn(len(zero))], true
		}
		return Candidate{}, false
	}
	total := 0
	for _, c := range eligible {
		total += c.Weight
	}
	n := rnd.Intn(total)
	for _, c := range eligible {
		n -= c.Weight
		if n < 0 {
			return c, true
		}
	}
	return eligible[len(eligible)-1], true
}

// Version returns the snapshot build time (diagnostics).
func (r *Router) Version() time.Time { return r.cur.Load().builtAt }

// Describe renders the snapshot for the admin UI.
func (r *Router) Describe() []map[string]any {
	s := r.cur.Load()
	out := make([]map[string]any, 0, len(s.byName))
	for _, res := range s.byName {
		targets := make([]string, 0, 4)
		for _, g := range res.Groups {
			for _, c := range g {
				targets = append(targets, fmt.Sprintf("%s/%s:w%d:p%d", c.ProviderID, c.ModelID, c.Weight, c.Priority))
			}
		}
		out = append(out, map[string]any{
			"name": res.PublicName, "kind": res.Kind, "targets": targets,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["name"].(string) < out[j]["name"].(string)
	})
	return out
}
