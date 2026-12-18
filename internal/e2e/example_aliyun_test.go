package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/FishNoNoNo/Easy-Gateway/internal/store"
)

// TestExampleAliyunAudioAdapter loads examples/providers/aliyun-audio.js as-is
// and drives the different Aliyun audio models through it: each model's
// request/response shape differs, so they are dispatched by upstreamId.
func TestExampleAliyunAudioAdapter(t *testing.T) {
	srcBytes, err := os.ReadFile("../../examples/providers/aliyun-audio.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(srcBytes)
	src = strings.ReplaceAll(src, "/// <reference path=\"./easy-gateway.d.ts\" />", "")
	src = strings.ReplaceAll(src, "https://dashscope.aliyuncs.com", "{{UPSTREAM}}")

	// captured upstream request bodies by model
	bodies := map[string]map[string]any{}
	paths := map[string]string{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		model, _ := body["model"].(string)
		bodies[model] = body
		paths[model] = r.URL.Path
		if got := r.Header.Get("Authorization"); got != "Bearer sk-upstream" {
			t.Errorf("upstream auth %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch model {
		case "qwen3-tts-flash":
			// multimodal-generation TTS: output.audio.url + usage.characters
			_, _ = w.Write([]byte(`{
			  "status_code": 200, "request_id": "r1", "code": "", "message": "",
			  "output": {"text": null, "finish_reason": "stop", "choices": null,
			    "audio": {"data": "", "url": "https://oss.example.com/a.wav?sig=1", "id": "audio_1", "expires_at": 1}},
			  "usage": {"input_tokens": 0, "output_tokens": 0, "characters": 195}
			}`))
		case "qwen-audio-3.1-tts-flash":
			// SpeechSynthesizer TTS: same output.audio.url shape.
			_, _ = w.Write([]byte(`{
			  "output": {"audio": {"url": "https://oss.example.com/b.wav?sig=2"}},
			  "request_id": "r2"
			}`))
		case "qwen3-asr-flash":
			// multimodal-generation ASR: output.choices[].message.content + usage.seconds
			_, _ = w.Write([]byte(`{
			  "output": {"choices": [{"finish_reason": "stop", "message": {
			    "annotations": [], "role": "assistant",
			    "content": [{"text": "欢迎使用阿里云。"}]
			  }}]},
			  "usage": {"input_tokens_details": {"text_tokens": 0},
			            "output_tokens_details": {"text_tokens": 6}, "seconds": 3},
			  "request_id": "r3"
			}`))
		case "qwen-audio-3.0-asr-flash":
			// qwen-audio ASR: nested output + output.sentence + usage.duration
			_, _ = w.Write([]byte(`{
			  "usage": {"duration": 2},
			  "output": {
			    "sentence": {"begin_time": 1000, "channel_id": 0, "end_time": 2400,
			      "sentence_end": true, "sentence_id": 1, "text": "喂你好。",
			      "words": [{"begin_time": 1000, "end_time": 1560, "fixed": true,
			        "punctuation": "", "text": "喂"},
			        {"begin_time": 1560, "end_time": 2400, "fixed": true,
			         "punctuation": "。", "text": "你好"}]},
			    "text": "喂你好。", "usage": {"duration": 2},
			    "request_id": "r4"
			  },
			  "request_id": "r4"
			}`))
		default:
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown model"}}`))
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"aliyun-audio": src}, up.URL)
	// The adapter prices in CNY; without a rate the charge cannot fold to USD.
	if err := h.store.PutFXRate(context.Background(), &store.FXRate{
		Base: "USD", Quote: "CNY", Rate: 7.2, Source: "manual", CapturedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h.bill.InvalidatePriceCache()

	// ---- qwen3-tts-flash: multimodal-generation shape ----
	resp, body := h.post(t, "/v1/audio/speech",
		`{"model":"qwen3-tts-flash","input":"你好，欢迎使用阿里云百炼。","voice":"Cherry"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("tts status %d %s", resp.StatusCode, body)
	}
	req := bodies["qwen3-tts-flash"]
	returned := bodyOfResult(t, body, "speech", "qwen3-tts-flash")
	if got := returned["audio"].(map[string]any)["url"]; got != "https://oss.example.com/a.wav?sig=1" {
		t.Fatalf("tts result %v", returned)
	}
	if paths["qwen3-tts-flash"] != "/api/v1/services/aigc/multimodal-generation/generation" {
		t.Fatalf("tts path %q", paths["qwen3-tts-flash"])
	}
	in, _ := req["input"].(map[string]any)
	if in["text"] != "你好，欢迎使用阿里云百炼。" || in["voice"] != "Cherry" {
		t.Fatalf("tts upstream input %v", req)
	}

	// ---- qwen-audio-3.1-tts-flash: SpeechSynthesizer endpoint ----
	resp, body = h.post(t, "/v1/audio/speech",
		`{"model":"qwen-audio-3.1-tts-flash","input":"你好","voice":"longanhuan_v3.1","format":"wav"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("tts2 status %d %s", resp.StatusCode, body)
	}
	if paths["qwen-audio-3.1-tts-flash"] != "/api/v1/services/audio/tts/SpeechSynthesizer" {
		t.Fatalf("tts2 path %q", paths["qwen-audio-3.1-tts-flash"])
	}
	in2, _ := bodies["qwen-audio-3.1-tts-flash"]["input"].(map[string]any)
	if in2["format"] != "wav" || in2["voice"] != "longanhuan_v3.1" {
		t.Fatalf("tts2 upstream input %v", bodies["qwen-audio-3.1-tts-flash"])
	}
	if got := bodyOfResult(t, body, "speech", "qwen-audio-3.1-tts-flash")["audio"].(map[string]any)["url"]; got != "https://oss.example.com/b.wav?sig=2" {
		t.Fatalf("tts2 result %v", body)
	}

	// ---- qwen3-asr-flash: content[].audio, asr_options.language ----
	const audioURL = "data:audio/wav;base64,UklGRg=="
	resp, body = h.post(t, "/v1/audio/transcriptions",
		`{"model":"qwen3-asr-flash","audio_urls":["`+audioURL+`"],"language":"zh"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("asr status %d %s", resp.StatusCode, body)
	}
	asrReq := bodies["qwen3-asr-flash"]
	if got := audioFromAsrBody(asrReq); got != audioURL {
		t.Fatalf("asr upstream audio %q, want %q", got, audioURL)
	}
	params, _ := asrReq["parameters"].(map[string]any)
	if opts, _ := params["asr_options"].(map[string]any); opts["language"] != "zh" {
		t.Fatalf("asr_options not mapped: %v", asrReq)
	}
	if got := bodyOfResult(t, body, "transcription", "qwen3-asr-flash")["text"]; got != "欢迎使用阿里云。" {
		t.Fatalf("asr result %v", body)
	}

	// ---- qwen-audio-3.0-asr-flash: input_audio + output.text/sentence ----
	const audioURL2 = "data:audio/wav;base64,UklGRg=="
	resp, body = h.post(t, "/v1/audio/transcriptions",
		`{"model":"qwen-audio-3.0-asr-flash","audio_urls":["`+audioURL2+`"],"format":"wav"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("qwen-audio asr status %d %s", resp.StatusCode, body)
	}
	qReq := bodies["qwen-audio-3.0-asr-flash"]
	content := inputAudioFromAsrBody(qReq)
	if content["type"] != "input_audio" {
		t.Fatalf("qwen-audio content not input_audio: %v", qReq)
	}
	if ia, _ := content["input_audio"].(map[string]any); ia["data"] != audioURL2 {
		t.Fatalf("qwen-audio input_audio %v", qReq)
	}
	if params, _ := qReq["parameters"].(map[string]any); params["format"] != "wav" {
		t.Fatalf("qwen-audio format not mapped: %v", qReq)
	}
	r4 := bodyOfResult(t, body, "transcription", "qwen-audio-3.0-asr-flash")
	if r4["text"] != "喂你好。" {
		t.Fatalf("qwen-audio text %v", r4)
	}
	segs, _ := r4["segments"].([]any)
	if len(segs) != 1 {
		t.Fatalf("qwen-audio segments %v", r4)
	}
	seg, _ := segs[0].(map[string]any)
	if seg["start_ms"].(float64) != 1000 || seg["end_ms"].(float64) != 2400 || seg["text"] != "喂你好。" {
		t.Fatalf("segment %v", seg)
	}

	// ---- Billing: each model settles with its own declared usage path ----
	rows := settledRowsN(t, h, 4)
	byModel := map[string]*store.Request{}
	for _, r := range rows {
		byModel[string(r.Kind)+"/"+r.PublicModel] = r
	}
	speech := byModel["speech/qwen3-tts-flash"]
	if speech == nil {
		t.Fatalf("no qwen3-tts-flash row: %+v", rows)
	}
	if speech.Chars != 195 {
		t.Fatalf("qwen3-tts-flash chars %d, want 195", speech.Chars)
	}
	// 195 × 0.00008 CNY = 15600 micro-CNY; folded unit-wise at 7.2 → 11 × 195.
	if speech.CostMicros != 2145 {
		t.Fatalf("qwen3-tts-flash cost %d, want 2145", speech.CostMicros)
	}

	transcr := byModel["transcription/qwen3-asr-flash"]
	if transcr == nil || transcr.Duration != 3 {
		t.Fatalf("qwen3-asr-flash row %+v", transcr)
	}
	// 3 s × 0.00022 CNY = 660 micro-CNY; folded at 7.2 → 31 × 3 = 93.
	if transcr.CostMicros != 93 {
		t.Fatalf("qwen3-asr-flash cost %d, want 93", transcr.CostMicros)
	}

	qa := byModel["transcription/qwen-audio-3.0-asr-flash"]
	if qa == nil || qa.Duration != 2 {
		t.Fatalf("qwen-audio-3.0-asr-flash row %+v", qa)
	}
	// 2 s × 0.00022 CNY = 440 micro-CNY; folded at 7.2 → 31 × 2 = 62.
	if qa.CostMicros != 62 {
		t.Fatalf("qwen-audio-3.0-asr-flash cost %d, want 62", qa.CostMicros)
	}

	// ---- Switching the model switches the endpoint, not the route ----
	if paths["qwen3-asr-flash"] != "/api/v1/services/aigc/multimodal-generation/generation" {
		t.Fatalf("asr path %q", paths["qwen3-asr-flash"])
	}
	if paths["qwen-audio-3.0-asr-flash"] != "/api/v1/services/aigc/multimodal-generation/generation" {
		t.Fatalf("qwen-audio asr path %q", paths["qwen-audio-3.0-asr-flash"])
	}
}

// bodyOfResult asserts the envelope's identity fields and returns result.
func bodyOfResult(t *testing.T, body []byte, object, model string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("response not JSON: %s", body)
	}
	if out["object"] != object || out["model"] != model {
		t.Fatalf("envelope identity %v / %v: %s", out["object"], out["model"], body)
	}
	if id, _ := out["id"].(string); id == "" {
		t.Fatalf("envelope missing id: %s", body)
	}
	result, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("envelope result not an object: %s", body)
	}
	return result
}

// inputAudioFromAsrBody returns the first content block of the first message.
func inputAudioFromAsrBody(body map[string]any) map[string]any {
	in, _ := body["input"].(map[string]any)
	msgs, _ := in["messages"].([]any)
	if len(msgs) == 0 {
		return nil
	}
	msg, _ := msgs[0].(map[string]any)
	content, _ := msg["content"].([]any)
	if len(content) == 0 {
		return nil
	}
	block, _ := content[0].(map[string]any)
	return block
}

// settledRowsN polls until n request rows have settled.
func settledRowsN(t *testing.T, h *harness, n int) []*store.Request {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows := h.requestRows(t)
		if len(rows) == n {
			settled := true
			for _, r := range rows {
				if r.BillingState != "settled" {
					settled = false
				}
			}
			if settled {
				return rows
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("rows never settled: got %d, want %d: %+v", len(h.requestRows(t)), n, h.requestRows(t))
	return nil
}
