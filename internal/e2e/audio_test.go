package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

// audioSpeechAdapter is a DashScope-style speech model. Its request side is
// reshaped by a hook; its response side returns a free-form result.
const audioSpeechAdapter = `defineProvider({
  apiVersion: 1, id: 'as', name: 'AS', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'speech-x', kind: 'speech',
    endpoints: [{ path: '/api/v1/services/aigc/multimodal-generation/generation' }],
    caps: { audioOut: true },
    pricing: { currency: 'USD', perChar: 0.001 },
    usage: { chars: 'usage.characters' }
  }],
  hooks: ['onClientRequest', 'beforeResponseClient'],
  onClientRequest(ctx) {
    const b = ctx.body;
    return { body: {
      model: ctx.model.upstreamId,
      input: { text: b.input, voice: b.voice || 'Cherry' }
    } };
  },
  beforeResponseClient(ctx) {
    const r = ctx.response.json;
    return { audio: { url: r.output.audio.url, mime: 'audio/wav' } };
  }
})`

// audioAsrAdapter is a transcription model that reads the audio URL from the
// convention's audio_urls array and maps the upstream text into result.
const audioAsrAdapter = `defineProvider({
  apiVersion: 1, id: 'aa', name: 'AA', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'asr-x', kind: 'transcription',
    endpoints: [{ path: '/api/v1/services/aigc/multimodal-generation/generation' }],
    caps: { audioIn: true },
    pricing: { currency: 'USD', perSecond: 1 },
    usage: { audioDuration: 'usage.seconds' }
  }],
  hooks: ['onClientRequest', 'beforeResponseClient'],
  onClientRequest(ctx) {
    const b = ctx.body;
    const audio = (b.audio_urls || [])[0];
    if (!audio) throw new Error('missing audio_urls');
    return { body: {
      model: ctx.model.upstreamId,
      input: { messages: [{ role: 'user', content: [{ audio: audio }] }] }
    } };
  },
  beforeResponseClient(ctx) {
    const r = ctx.response.json;
    const content = r.output.choices[0].message.content;
    const text = typeof content === 'string' ? content : content.map((p) => p.text || '').join('');
    return { text: text, segments: null };
  }
})`

// audioPlainAdapter returns an upstream JSON untouched (no hooks). The gateway
// must still wrap it in the envelope and pass the upstream JSON through result.
const audioPlainAdapter = `defineProvider({
  apiVersion: 1, id: 'ap', name: 'AP', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'speech-p', kind: 'speech',
    endpoints: [{ path: '/v1/audio/raw' }],
    pricing: { currency: 'USD', perChar: 0.01 }
  }]
})`

// TestEndToEndSpeechEnvelopeAndBilling: the speech route always answers in
// the canonical envelope ({id, object, model, created_at, result, usage}); the
// adapter puts whatever it wants in result. perChar is billed from the input
// text length (runes) when the upstream reports no usage.
func TestEndToEndSpeechEnvelopeAndBilling(t *testing.T) {
	var seenBody map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
		  "output": {"audio": {"url": "https://oss.example.com/a.wav?sig=1"}},
		  "usage": {"characters": 195}
		}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"as": audioSpeechAdapter}, up.URL)
	resp, body := h.post(t, "/v1/audio/speech",
		`{"model":"speech-x","input":"你好世界","voice":"Cherry","audio_urls":["https://x/ref.wav"]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	// The hook reshaped the request; audio_urls is passed through as the
	// convention's media field (the adapter ignores it here).
	if seenBody["model"] != "speech-x" {
		t.Fatalf("upstream model %v", seenBody["model"])
	}
	in, _ := seenBody["input"].(map[string]any)
	if in["text"] != "你好世界" || in["voice"] != "Cherry" {
		t.Fatalf("upstream input %v", in)
	}

	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("response not JSON: %s", body)
	}
	for _, k := range []string{"id", "object", "model", "created_at", "result", "usage"} {
		if _, ok := out[k]; !ok {
			t.Fatalf("envelope missing %q: %s", k, body)
		}
	}
	if out["object"] != "speech" || out["model"] != "speech-x" {
		t.Fatalf("envelope identity %v / %v", out["object"], out["model"])
	}
	result, _ := out["result"].(map[string]any)
	audio, _ := result["audio"].(map[string]any)
	if audio["url"] != "https://oss.example.com/a.wav?sig=1" || audio["mime"] != "audio/wav" {
		t.Fatalf("result %v", result)
	}
	// Envelope fields are Go's; the upstream's own output is not leaked.
	if _, leaked := out["output"]; leaked {
		t.Fatalf("upstream body leaked into envelope: %s", body)
	}

	row := settledRow(t, h)
	if row.Kind != "speech" || row.Status != "success" || row.BillingState != "settled" {
		t.Fatalf("row state: %+v", row)
	}
	if row.Chars != 195 {
		t.Fatalf("chars %d, want the upstream-reported 195", row.Chars)
	}
	// 195 chars × 0.001 USD = 195000 micro-USD.
	if row.CostMicros != 195000 {
		t.Fatalf("cost %d, want 195000", row.CostMicros)
	}
}

// TestEndToEndSpeechJSONPassthroughResult: an adapter with no hooks returns its
// upstream JSON unchanged; the gateway puts that JSON in result and still adds
// the envelope fields.
func TestEndToEndSpeechJSONPassthroughResult(t *testing.T) {
	const upstream = `{"audio_url":"https://cdn/x.wav","duration":1.5}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(upstream))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"ap": audioPlainAdapter}, up.URL)
	resp, body := h.post(t, "/v1/audio/speech", `{"model":"speech-p","input":"hi"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	result, _ := out["result"].(map[string]any)
	if result["audio_url"] != "https://cdn/x.wav" {
		t.Fatalf("result is not the upstream JSON: %s", body)
	}
	if out["object"] != "speech" || out["model"] != "speech-p" || out["id"] == "" {
		t.Fatalf("envelope fields missing: %s", body)
	}
}

// TestEndToEndTranscriptionConvention: the transcription route takes the
// convention's audio_urls array, returns the envelope with the adapter's free
// result, and bills declared usage.seconds.
func TestEndToEndTranscriptionConvention(t *testing.T) {
	var seenBody map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
		  "output": {"choices": [{"finish_reason": "stop", "message": {
		    "role": "assistant", "content": [{"text": "欢迎使用阿里云。"}]
		  }}]},
		  "usage": {"seconds": 2.5}
		}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"aa": audioAsrAdapter}, up.URL)
	resp, body := h.post(t, "/v1/audio/transcriptions",
		`{"model":"asr-x","audio_urls":["data:audio/wav;base64,UklGRg=="],"language":"zh"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	// The adapter read the first audio URL from audio_urls.
	if got := audioFromAsrBody(seenBody); got != "data:audio/wav;base64,UklGRg==" {
		t.Fatalf("upstream audio %q", got)
	}
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	if out["object"] != "transcription" || out["model"] != "asr-x" {
		t.Fatalf("envelope identity: %s", body)
	}
	result, _ := out["result"].(map[string]any)
	if result["text"] != "欢迎使用阿里云。" {
		t.Fatalf("result %v", result)
	}
	row := settledRow(t, h)
	if row.Kind != "transcription" || row.Status != "success" {
		t.Fatalf("row state: %+v", row)
	}
	if row.Duration != 2.5 {
		t.Fatalf("duration %v, want 2.5", row.Duration)
	}
	// 2.5 s × 1 USD = 2,500,000 micro-USD.
	if row.CostMicros != 2_500_000 {
		t.Fatalf("cost %d, want 2500000", row.CostMicros)
	}
}

// TestEndToEndAudioKindMismatch: an audio route only serves its own kind.
func TestEndToEndAudioKindMismatch(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("upstream must not be called on a kind mismatch")
		w.WriteHeader(500)
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"as": audioSpeechAdapter}, up.URL)
	resp, body := h.post(t, "/v1/audio/transcriptions", `{"model":"speech-x","audio_urls":["https://x/a.wav"]}`)
	if resp.StatusCode != 400 {
		t.Fatalf("status %d body %s, want 400 kind_mismatch", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "kind_mismatch") {
		t.Fatalf("body %s, want kind_mismatch", body)
	}
}

func audioFromAsrBody(body map[string]any) string {
	if body == nil {
		return ""
	}
	in, _ := body["input"].(map[string]any)
	msgs, _ := in["messages"].([]any)
	if len(msgs) == 0 {
		return ""
	}
	msg, _ := msgs[0].(map[string]any)
	content, _ := msg["content"].([]any)
	if len(content) == 0 {
		return ""
	}
	block, _ := content[0].(map[string]any)
	s, _ := block["audio"].(string)
	return s
}

func settledRow(t *testing.T, h *harness) *store.Request {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows := h.requestRows(t)
		if len(rows) == 1 && rows[0].BillingState == "settled" {
			return rows[0]
		}
		time.Sleep(20 * time.Millisecond)
	}
	rows := h.requestRows(t)
	if len(rows) == 0 {
		t.Fatal("no request row")
	}
	t.Fatalf("request row never settled: %+v", rows[0])
	return nil
}
