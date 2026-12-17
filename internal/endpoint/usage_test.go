package endpoint

import (
	"testing"

	"github.com/FishNoNoNo/Easy-Gateway/internal/protocol"
	"github.com/FishNoNoNo/Easy-Gateway/internal/provider"
)

func TestParseUsagePathDashScope(t *testing.T) {
	// Qwen3-TTS-Flash: usage.characters is the input text length.
	body := []byte(`{"output":{"finish_reason":"stop","audio":{"url":"https://cdn/a.wav"}},"usage":{"input_tokens":0,"output_tokens":0,"characters":195}}`)
	u := ParseUsagePath(body, &provider.UsagePath{Chars: "usage.characters"})
	if u.Chars != 195 {
		t.Fatalf("chars %d, want 195", u.Chars)
	}
	if u.Input != 0 || u.Output != 0 {
		t.Fatalf("unset paths must stay zero: %+v", u)
	}
}

func TestParseUsagePathSecondsAndNested(t *testing.T) {
	// qwen3-asr-flash (OpenAI-compatible mode): usage.seconds is the audio length.
	body := []byte(`{"id":"c1","usage":{"prompt_tokens":42,"completion_tokens":12,"seconds":3,"prompt_tokens_details":{"audio_tokens":42}}}`)
	u := ParseUsagePath(body, &provider.UsagePath{
		Input:         "usage.prompt_tokens",
		Output:        "usage.completion_tokens",
		AudioDuration: "usage.seconds",
	})
	if u.Input != 42 || u.Output != 12 || u.Duration != 3 {
		t.Fatalf("usage %+v", u)
	}
}

func TestParseUsagePathArrayIndexAndNumericString(t *testing.T) {
	body := []byte(`{"output":{"results":[{"usage":{"chars":"120"}}]}}`)
	u := ParseUsagePath(body, &provider.UsagePath{Chars: "output.results[0].usage.chars"})
	if u.Chars != 120 {
		t.Fatalf("chars %d, want 120", u.Chars)
	}
}

func TestParseUsagePathMissingIsZero(t *testing.T) {
	u := ParseUsagePath([]byte(`{"text":"hi"}`), &provider.UsagePath{Chars: "usage.characters", AudioDuration: "usage.seconds"})
	if !u.IsZero() {
		t.Fatalf("missing paths must yield zero usage: %+v", u)
	}
	if u2 := ParseUsagePath([]byte(`not json`), &provider.UsagePath{Chars: "usage.characters"}); !u2.IsZero() {
		t.Fatalf("bad json must yield zero usage: %+v", u2)
	}
	if u3 := ParseUsagePath([]byte(`{"usage":{"characters":5}}`), nil); !u3.IsZero() {
		t.Fatalf("nil path must yield zero usage: %+v", u3)
	}
}

func TestMergeDeclaredUsageOverridesOnlyNonZero(t *testing.T) {
	dst := protocol.Usage{Input: 10, Output: 4}
	// Only Duration is declared here: it must be written and the parser's
	// token counters preserved.
	MergeDeclaredUsage(&dst, protocol.Usage{Duration: 2.5})
	if dst.Input != 10 || dst.Output != 4 || dst.Duration != 2.5 {
		t.Fatalf("merged usage %+v", dst)
	}
	// A declared counter overrides the format parser's value.
	MergeDeclaredUsage(&dst, protocol.Usage{Input: 99})
	if dst.Input != 99 || dst.Output != 4 {
		t.Fatalf("override usage %+v", dst)
	}
}
