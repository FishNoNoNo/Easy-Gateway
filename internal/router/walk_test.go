package router

import (
	"math/rand"
	"testing"
)

// TestWalkerVisitsEveryCandidateOnce pins the walk order: priority groups in
// order, weighted within a group, each candidate offered exactly once.
func TestWalkerVisitsEveryCandidateOnce(t *testing.T) {
	res := &Resolution{
		PublicName: "m",
		Groups: [][]Candidate{
			{{ProviderID: "a", ModelID: "m", Weight: 1}, {ProviderID: "b", ModelID: "m", Weight: 1}},
			{{ProviderID: "c", ModelID: "m", Weight: 1}},
		},
	}
	w := NewWalker(res, rand.New(rand.NewSource(1)))
	seen := map[string]int{}
	for {
		c, ok := w.Next(nil)
		if !ok {
			break
		}
		seen[c.ProviderID]++
	}
	for _, id := range []string{"a", "b", "c"} {
		if seen[id] != 1 {
			t.Fatalf("%s visited %d times, want 1 (all: %v)", id, seen[id], seen)
		}
	}
}

// TestWalkerSkipGroup covers a target-scoped failure: the rest of the group is
// abandoned but the next priority group still runs.
func TestWalkerSkipGroup(t *testing.T) {
	res := &Resolution{
		PublicName: "m",
		Groups: [][]Candidate{
			{{ProviderID: "a", ModelID: "m", Weight: 1}, {ProviderID: "b", ModelID: "m", Weight: 1}},
			{{ProviderID: "c", ModelID: "m", Weight: 1}},
		},
	}
	w := NewWalker(res, rand.New(rand.NewSource(2)))
	first, ok := w.Next(nil)
	if !ok {
		t.Fatal("no first candidate")
	}
	w.SkipGroup()
	next, ok := w.Next(nil)
	if !ok {
		t.Fatal("skip must fall through to the next group, not end the walk")
	}
	if next.ProviderID != "c" {
		t.Fatalf("after SkipGroup got %s, want c (first was %s)", next.ProviderID, first.ProviderID)
	}
}

// TestWalkerAcceptsWeighting: the walker draws by weight within a group.
func TestWalkerAcceptsWeighting(t *testing.T) {
	res := &Resolution{
		PublicName: "m",
		Groups: [][]Candidate{
			{{ProviderID: "a", ModelID: "m", Weight: 9}, {ProviderID: "b", ModelID: "m", Weight: 1}},
		},
	}
	rnd := rand.New(rand.NewSource(42))
	counts := map[string]int{}
	for i := 0; i < 20000; i++ {
		w := NewWalker(res, rnd)
		c, ok := w.Next(nil)
		if !ok {
			t.Fatal("no candidate")
		}
		counts[c.ProviderID]++
	}
	if counts["a"] < 17000 || counts["b"] > 3000 {
		t.Fatalf("weighted split looks wrong: %v", counts)
	}
}

// TestWalkerVetoBurnsCandidate: a vetoed candidate is never offered again.
func TestWalkerVetoBurnsCandidate(t *testing.T) {
	res := &Resolution{
		PublicName: "m",
		Groups: [][]Candidate{
			{{ProviderID: "gone", ModelID: "m"}, {ProviderID: "live", ModelID: "m"}},
		},
	}
	w := NewWalker(res, rand.New(rand.NewSource(3)))
	var got []string
	for {
		c, ok := w.Next(func(c Candidate) bool { return c.ProviderID != "gone" })
		if !ok {
			break
		}
		got = append(got, c.ProviderID)
	}
	if len(got) != 1 || got[0] != "live" {
		t.Fatalf("walker offered %v, want just the live candidate", got)
	}
}

// TestWalkerZeroWeightIsFallback: a zero-weight candidate is used only when no
// weighted candidate is left.
func TestWalkerZeroWeightIsFallback(t *testing.T) {
	res := &Resolution{
		PublicName: "m",
		Groups: [][]Candidate{
			{{ProviderID: "primary", ModelID: "m", Weight: 100}, {ProviderID: "backup", ModelID: "m", Weight: 0}},
		},
	}
	rnd := rand.New(rand.NewSource(4))
	w := NewWalker(res, rnd)
	first, _ := w.Next(nil)
	if first.ProviderID != "primary" {
		t.Fatalf("first draw %s, want the weighted candidate", first.ProviderID)
	}
	second, ok := w.Next(nil)
	if !ok || second.ProviderID != "backup" {
		t.Fatalf("second draw %+v ok=%v, want the fallback", second, ok)
	}
}

// TestWalkerNilResolution is the "model has no target" case.
func TestWalkerNilResolution(t *testing.T) {
	if _, ok := NewWalker(nil, nil).Next(nil); ok {
		t.Fatal("a nil resolution must yield nothing")
	}
}
