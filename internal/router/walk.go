package router

import (
	"math/rand"
	"sync"
)

// Walker enumerates a Resolution's candidates once each: priority groups in
// order, weighted random within a group, skipping candidates the caller
// rejects.
//
// It exists so every entry point routes the same way. The request path
// (engine) and the task path (jobrunner) used to have separate copies of this
// loop, and the task path simply took the first candidate.
//
// A Walker must not be shared between goroutines; create one per request.
type Walker struct {
	groups [][]Candidate
	rnd    *rand.Rand
	// group is the group being walked.
	group int
	// tried keys candidates already returned or vetoed, so Next terminates
	// even when every candidate is unacceptable.
	tried map[string]bool
	// skipGroup makes Next move to the following priority group before picking.
	skipGroup bool
}

// NewWalker walks res in its declared order. A nil res yields an exhausted
// Walker. A nil rnd falls back to a shared, mutex-guarded source.
func NewWalker(res *Resolution, rnd *rand.Rand) *Walker {
	w := &Walker{rnd: rnd, tried: map[string]bool{}}
	if res != nil {
		w.groups = res.Groups
	}
	return w
}

// Next returns the next candidate to try. accept may veto a candidate (a
// provider whose plugin is no longer loaded, say); a vetoed candidate is burned
// like a tried one.
//
// It returns false once every candidate has been offered.
func (w *Walker) Next(accept func(Candidate) bool) (Candidate, bool) {
	for w.group < len(w.groups) {
		if w.skipGroup {
			w.skipGroup = false
			w.group++
			continue
		}
		group := w.groups[w.group]
		remaining := make([]Candidate, 0, len(group))
		for _, c := range group {
			if !w.tried[key(c)] {
				remaining = append(remaining, c)
			}
		}
		cand, ok := pickWeighted(remaining, w.rnd)
		if !ok {
			w.group++
			continue
		}
		w.tried[key(cand)] = true
		if accept != nil && !accept(cand) {
			continue
		}
		return cand, true
	}
	return Candidate{}, false
}

// SkipGroup drops the rest of the current priority group. A target-scoped
// failure means the whole target is unusable, not just this candidate.
func (w *Walker) SkipGroup() { w.skipGroup = true }

// Group reports the zero-based priority group the walker is in.
func (w *Walker) Group() int { return w.group }

func key(c Candidate) string { return c.ProviderID + "/" + c.ModelID }

// Pick chooses one candidate from a priority group by weight, skipping
// candidates rejected by healthy. Weight 0 means fallback-only.
func Pick(group []Candidate, healthy func(Candidate) bool, rnd *rand.Rand) (Candidate, bool) {
	eligible := make([]Candidate, 0, len(group))
	for _, c := range group {
		if healthy != nil && !healthy(c) {
			continue
		}
		eligible = append(eligible, c)
	}
	return pickWeighted(eligible, rnd)
}

// pickWeighted draws one candidate with probability proportional to Weight.
// Weight 0 candidates are fallback-only: they are drawn from only when nothing
// weighted is available, so a zero-weight provider still serves traffic when it
// is all that is left.
func pickWeighted(eligible []Candidate, rnd *rand.Rand) (Candidate, bool) {
	if len(eligible) == 0 {
		return Candidate{}, false
	}
	if rnd == nil {
		sharedOnce.Do(func() { sharedSrc = rand.New(rand.NewSource(rand.Int63())) })
		sharedMu.Lock()
		defer sharedMu.Unlock()
		return drawWeighted(eligible, sharedSrc)
	}
	return drawWeighted(eligible, rnd)
}

func drawWeighted(eligible []Candidate, rnd *rand.Rand) (Candidate, bool) {
	var weighted, zero []Candidate
	total := 0
	for _, c := range eligible {
		if c.Weight <= 0 {
			zero = append(zero, c)
			continue
		}
		weighted = append(weighted, c)
		total += c.Weight
	}
	if total <= 0 {
		return zero[rnd.Intn(len(zero))], true
	}
	n := rnd.Intn(total)
	for _, c := range weighted {
		n -= c.Weight
		if n < 0 {
			return c, true
		}
	}
	return weighted[len(weighted)-1], true
}

// The shared source is the fallback for callers that do not own a *rand.Rand.
// rand.Rand is not goroutine-safe, so pickWeighted holds the lock while it
// draws.
var (
	sharedMu   sync.Mutex
	sharedSrc  *rand.Rand
	sharedOnce sync.Once
)
