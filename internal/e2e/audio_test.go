package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

// ttsAdapter speaks the OpenAI /v1/audio/speech shape: JSON in, binary audio
// out, priced per input character.
const ttsAdapter = `defineProvider({
  apiVersion: 1, id: 'tts', name: 'TTS', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'tts-x', kind: 'speech',
    endpoints: [{ path: '/v1/audio/speech' }],
    caps: { audioOut: true },
    pricing: { currency: 'USD', perChar: 0.001 },
    binaryResponse: true
  }]
})`

// ttsDashScopeAdapter mirrors the native DashScope Qwen-TTS endpoint: JSON in,
// JSON out (an audio URL), and usage.characters reports the billed input length.
const ttsDashScopeAdapter = `defineProvider({
  apiVersion: 1, id: 'ttsds', name: 'TTS-DashScope', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'qwen3-tts-flash', kind: 'speech',
    endpoints: [{ path: '/api/v1/services/aigc/multimodal-generation/generation' }],
    caps: { audioOut: true },
    pricing: { currency: 'USD', perChar: 0.001 },
    usage: { chars: 'usage.characters' }
  }],
  hooks: ['onClientRequest'],
  onClientRequest(ctx) {
    const b = ctx.body;
    return { body: {
      model: ctx.model.upstreamId,
      input: { text: b.input, voice: b.voice || 'Cherry' }
    } };
  }
})`

// asrDashScopeAdapter mirrors DashScope's synchronous ASR endpoint: the audio
// is a data URI in a nested JSON body and usage.seconds is the billed length.
const asrDashScopeAdapter = `defineProvider({
  apiVersion: 1, id: 'asrds', name: 'ASR-DashScope', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'qwen3-asr-flash', kind: 'transcription',
    endpoints: [{ path: '/api/v1/services/aigc/multimodal-generation/generation' }],
    caps: { audioIn: true },
    pricing: { currency: 'USD', perSecond: 1 },
    usage: { audioDuration: 'usage.seconds' }
  }],
  hooks: ['onClientRequest'],
  onClientRequest(ctx) {
    const b = ctx.body;
    const content = [{ audio: b.file }];
    return { body: {
      model: ctx.model.upstreamId,
      input: { messages: [{ role: 'user', content: content }] }
    } };
  }
})`

// asrOpenAIAdapter mirrors the OpenAI /v1/audio/transcriptions shape: multipart
// in, JSON out.
const asrOpenAIAdapter = `defineProvider({
  apiVersion: 1, id: 'asroa', name: 'ASR-OpenAI', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'gpt-4o-transcribe', kind: 'transcription',
    endpoints: [{ path: '/v1/audio/transcriptions' }],
    caps: { audioIn: true },
    pricing: { currency: 'USD', perSecond: 0.0001 },
    multipart: true
  }]
})`

// translateAdapter serves /v1/audio/translations with the same multipart shape.
const translateAdapter = `defineProvider({
  apiVersion: 1, id: 'tr', name: 'TR', baseUrl: '{{UPSTREAM}}',
  auth: { type: 'bearer' },
  models: [{
    id: 'whisper-1', kind: 'translation',
    endpoints: [{ path: '/v1/audio/translations' }],
    caps: { audioIn: true },
    pricing: { currency: 'USD', perSecond: 0.0001 },
    multipart: true
  }]
})`

// settledRow polls until the single request row has settled and returns it.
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

// postMultipart sends a multipart/form-data request the way OpenAI audio
// clients do: scalar fields plus a file part.
func postMultipart(t *testing.T, h *harness, path string, fields map[string]string, fileField, filename, fileType string, data []byte) (*http.Response, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if fileField != "" {
		hdr := make(map[string][]string)
		hdr["Content-Disposition"] = []string{
			`form-data; name="` + fileField + `"; filename="` + filename + `"`,
		}
		hdr["Content-Type"] = []string{fileType}
		part, err := mw.CreatePart(hdr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(data)
	}
	_ = mw.Close()
	req, err := http.NewRequest("POST", h.srv.URL+path, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.gatewayKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// TestEndToEndSpeechBinaryPerCharBilling: a speech model returns raw audio
// bytes untouched, and perChar billing charges the input text length even when
// the upstream reports no usage at all.
func TestEndToEndSpeechBinaryPerCharBilling(t *testing.T) {
	const audio = "ID3-fake-mp3-bytes-0123456789"
	var seenBody map[string]any
	var seenPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte(audio))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"tts": ttsAdapter}, up.URL)
	// "你好世界" is 4 runes (12 UTF-8 bytes): per-char billing must count runes.
	resp, body := h.post(t, "/v1/audio/speech", `{"model":"tts-x","input":"你好世界","voice":"alloy"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if string(body) != audio {
		t.Fatalf("audio bytes modified: %q", body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/mpeg" {
		t.Fatalf("content-type %q, want audio/mpeg", ct)
	}
	if seenPath != "/v1/audio/speech" {
		t.Fatalf("upstream path %q", seenPath)
	}
	if seenBody["model"] != "tts-x" || seenBody["input"] != "你好世界" {
		t.Fatalf("upstream body %v", seenBody)
	}
	// 4 runes × 0.001 USD = 4000 micro-USD (not 12 bytes × ...).
	row := settledRow(t, h)
	if row.Kind != "speech" || row.Status != "success" || row.BillingState != "settled" {
		t.Fatalf("row state: %+v", row)
	}
	if row.Chars != 4 {
		t.Fatalf("chars %d, want 4", row.Chars)
	}
	if row.CostMicros != 4000 {
		t.Fatalf("cost %d, want 4000 (4 runes × 0.001 USD)", row.CostMicros)
	}
	if got := h.usedMicros(t); got != 4000 {
		t.Fatalf("user used %d, want 4000", got)
	}
}

// TestEndToEndSpeechDashScopeDeclaredUsage: the native DashScope TTS answers
// JSON with usage.characters. The declared usage path bills the reported count,
// not the request length, through a hook that reshapes the request.
func TestEndToEndSpeechDashScopeDeclaredUsage(t *testing.T) {
	var seenBody map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		if r.URL.Path != "/api/v1/services/aigc/multimodal-generation/generation" {
			t.Errorf("upstream path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
		  "output":{"finish_reason":"stop","audio":{"url":"https://cdn/a.wav","id":"audio_1"}},
		  "usage":{"input_tokens":0,"output_tokens":0,"characters":195}
		}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"ttsds": ttsDashScopeAdapter}, up.URL)
	resp, body := h.post(t, "/v1/audio/speech", `{"model":"qwen3-tts-flash","input":"短文本","voice":"Cherry"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	// The hook reshaped the request into the DashScope body.
	in, _ := seenBody["input"].(map[string]any)
	if seenBody["model"] != "qwen3-tts-flash" || in["text"] != "短文本" || in["voice"] != "Cherry" {
		t.Fatalf("upstream body %v", seenBody)
	}
	if !strings.Contains(string(body), `"audio":{"url":"https://cdn/a.wav"`) {
		t.Fatalf("upstream JSON not passed through: %s", body)
	}
	row := settledRow(t, h)
	if row.Chars != 195 {
		t.Fatalf("chars %d, want the upstream-reported 195", row.Chars)
	}
	// 195 chars × 0.001 USD = 195000 micro-USD.
	if row.CostMicros != 195000 {
		t.Fatalf("cost %d, want 195000", row.CostMicros)
	}
}

// TestEndToEndTranscriptionMultipartToJSON: an OpenAI-style multipart upload is
// decoded into the canonical JSON body (the file becomes a data URI), handed to
// a hook that speaks DashScope's JSON shape, and billed by declared
// usage.seconds.
func TestEndToEndTranscriptionMultipartToJSON(t *testing.T) {
	const wav = "RIFF-fake-wav-bytes"
	var seenBody map[string]any
	var seenCT string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCT = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
		  "output":{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":[{"text":"欢迎使用阿里云。"}]}}]},
		  "usage":{"seconds":2.5}
		}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"asrds": asrDashScopeAdapter}, up.URL)
	resp, body := postMultipart(t, h, "/v1/audio/transcriptions",
		map[string]string{"model": "qwen3-asr-flash"},
		"file", "clip.wav", "audio/wav", []byte(wav))
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"text":"欢迎使用阿里云。"`) {
		t.Fatalf("upstream JSON not passed through: %s", body)
	}
	// The upstream got JSON, and the file arrived as a data URI in the hook's
	// nested body.
	if !strings.HasPrefix(seenCT, "application/json") {
		t.Fatalf("upstream content-type %q, want application/json", seenCT)
	}
	wantURI := "data:audio/wav;base64," + base64.StdEncoding.EncodeToString([]byte(wav))
	gotFile := fileDataURIFromDashScopeBody(seenBody)
	if gotFile != wantURI {
		t.Fatalf("data URI %q, want %q (body %v)", gotFile, wantURI, seenBody)
	}

	row := settledRow(t, h)
	if row.Kind != "transcription" || row.Status != "success" || row.BillingState != "settled" {
		t.Fatalf("row state: %+v", row)
	}
	if row.Duration != 2.5 {
		t.Fatalf("duration %v, want 2.5 from usage.seconds", row.Duration)
	}
	// 2.5 s × 1 USD = 2,500,000 micro-USD.
	if row.CostMicros != 2_500_000 {
		t.Fatalf("cost %d, want 2500000", row.CostMicros)
	}
	if got := h.usedMicros(t); got != 2_500_000 {
		t.Fatalf("user used %d, want 2500000", got)
	}
}

func fileDataURIFromDashScopeBody(doc map[string]any) string {
	in, _ := doc["input"].(map[string]any)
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

// TestEndToEndTranscriptionMultipartUpstream: with multipart: true the adapter
// expects multipart upstream. The client's multipart upload is re-encoded with
// a fresh boundary and the audio file still arrives as a file part.
func TestEndToEndTranscriptionMultipartUpstream(t *testing.T) {
	const audio = "ID3-fake-upload"
	var (
		seenModel  string
		seenFile   []byte
		seenFileCT string
		seenFileNm string
		clientCT   string
	)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			t.Errorf("upstream path %q", r.URL.Path)
		}
		clientCT = r.Header.Get("Content-Type")
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Errorf("upstream parse multipart: %v", err)
			w.WriteHeader(400)
			return
		}
		seenModel = r.FormValue("model")
		f, fh, err := r.FormFile("file")
		if err != nil {
			t.Errorf("upstream form file: %v", err)
			w.WriteHeader(400)
			return
		}
		defer f.Close()
		seenFile, _ = io.ReadAll(f)
		seenFileCT = fh.Header.Get("Content-Type")
		seenFileNm = fh.Filename
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"你好世界"}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"asroa": asrOpenAIAdapter}, up.URL)
	resp, body := postMultipart(t, h, "/v1/audio/transcriptions",
		map[string]string{"model": "gpt-4o-transcribe", "language": "zh"},
		"file", "utterance.mp3", "audio/mpeg", []byte(audio))
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"text":"你好世界"`) {
		t.Fatalf("response %s", body)
	}
	mediaType, params, err := mime.ParseMediaType(clientCT)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		t.Fatalf("upstream content-type %q (%v)", clientCT, err)
	}
	if seenModel != "gpt-4o-transcribe" {
		t.Fatalf("upstream model field %q", seenModel)
	}
	if string(seenFile) != audio {
		t.Fatalf("upstream file bytes %q, want %q", seenFile, audio)
	}
	if seenFileCT != "audio/mpeg" {
		t.Fatalf("upstream file content-type %q", seenFileCT)
	}
	if !strings.Contains(seenFileNm, "file") {
		t.Fatalf("upstream filename %q", seenFileNm)
	}
	row := settledRow(t, h)
	if row.Kind != "transcription" || row.Status != "success" {
		t.Fatalf("row state: %+v", row)
	}
}

// TestEndToEndTranslationMultipart: /v1/audio/translations accepts the same
// multipart upload and routes to a translation model.
func TestEndToEndTranslationMultipart(t *testing.T) {
	var seenModel string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/translations" {
			t.Errorf("upstream path %q", r.URL.Path)
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Errorf("upstream parse multipart: %v", err)
			w.WriteHeader(400)
			return
		}
		seenModel = r.FormValue("model")
		if _, _, err := r.FormFile("file"); err != nil {
			t.Errorf("upstream form file: %v", err)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"Hello world"}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"tr": translateAdapter}, up.URL)
	resp, body := postMultipart(t, h, "/v1/audio/translations",
		map[string]string{"model": "whisper-1"},
		"file", "clip.wav", "audio/wav", []byte("RIFF"))
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, body)
	}
	if seenModel != "whisper-1" {
		t.Fatalf("upstream model %q", seenModel)
	}
	row := settledRow(t, h)
	if row.Kind != "translation" || row.Status != "success" {
		t.Fatalf("row state: %+v", row)
	}
}

// TestEndToEndAudioKindMismatch: an audio route only serves its own kind.
func TestEndToEndAudioKindMismatch(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("upstream must not be called on a kind mismatch")
		w.WriteHeader(500)
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"tts": ttsAdapter, "asrds": asrDashScopeAdapter}, up.URL)
	// A speech model submitted to the transcription route.
	resp, body := postMultipart(t, h, "/v1/audio/transcriptions",
		map[string]string{"model": "tts-x"},
		"file", "a.wav", "audio/wav", []byte("RIFF"))
	if resp.StatusCode != 400 {
		t.Fatalf("status %d body %s, want 400 kind_mismatch", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "kind_mismatch") {
		t.Fatalf("body %s, want kind_mismatch", body)
	}
}
