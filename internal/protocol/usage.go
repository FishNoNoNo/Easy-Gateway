package protocol

// Usage is the canonical usage record:
//
//	Input is the total number of context tokens the upstream counted.
//	Cached and CacheWrite are subsets of Input, not extra tokens.
//
// Adapters whose upstream reports them separately (Anthropic) add them into
// Input in their afterUsage hook.
type Usage struct {
	Input      int64
	Output     int64
	Cached     int64
	CacheWrite int64
	Reasoning  int64
	Images     int64
	// ImageSize is the requested size key used to look up perImage pricing,
	// e.g. "1024x1024" or "1024x1024/hd".
	ImageSize string
	Duration   float64
	Chars     int64
	// PerRequest is set to 1 when pricing.perRequest should be applied.
	PerRequest int64
	Units      map[string]float64
	// RawUsage is the upstream's usage object as it was reported, kept
	// unmodified so fields outside the canonical shape are not lost. It is
	// exposed on ctx.usage.rawUsage to beforeSettle; Go never prices from it.
	RawUsage map[string]any `json:"rawUsage,omitempty"`
}

// IsZero reports whether no usage dimension was recorded.
func (u Usage) IsZero() bool {
	return u.Input == 0 && u.Output == 0 && u.Cached == 0 && u.CacheWrite == 0 &&
		u.Reasoning == 0 && u.Images == 0 && u.Duration == 0 && u.Chars == 0 &&
		len(u.Units) == 0 && len(u.RawUsage) == 0
}

// Add merges o into u.
func (u *Usage) Add(o Usage) {
	u.Input += o.Input
	u.Output += o.Output
	u.Cached += o.Cached
	u.CacheWrite += o.CacheWrite
	u.Reasoning += o.Reasoning
	u.Images += o.Images
	u.PerRequest += o.PerRequest
	u.Duration += o.Duration
	u.Chars += o.Chars
	if len(o.Units) > 0 {
		if u.Units == nil {
			u.Units = make(map[string]float64, len(o.Units))
		}
		for k, v := range o.Units {
			u.Units[k] += v
		}
	}
	if len(o.RawUsage) > 0 {
		if u.RawUsage == nil {
			u.RawUsage = make(map[string]any, len(o.RawUsage))
		}
		for k, v := range o.RawUsage {
			u.RawUsage[k] = v
		}
	}
}

// StreamEvent is one canonical output frame for a streaming response.
type StreamEvent struct {
	// Event is the SSE event name. Empty means the default "message".
	Event string
	// Data is the raw payload written after "data: ".
	Data []byte
	// Comment is written as an SSE comment line (": text") instead of a data
	// field. Keep-alives use it: a comment is legal between any two frames and
	// every client skips it, whereas a data field would be handed to the
	// client's JSON decoder and fail the stream.
	Comment string
}
