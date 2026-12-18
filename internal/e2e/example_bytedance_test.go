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

// TestExampleByteDanceAudioAdapter loads examples/providers/bytedance-audio.js
// as-is and drives Seed-Audio 1.5 through it: multimodal references become
// content[] items, the response maps into the free result slot, and usage
// milliseconds become the declared per-second duration.
func TestExampleByteDanceAudioAdapter(t *testing.T) {
	srcBytes, err := os.ReadFile("../../examples/providers/bytedance-audio.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(srcBytes)
	src = strings.ReplaceAll(src, "/// <reference path=\"./easy-gateway.d.ts\" />", "")
	src = strings.ReplaceAll(src, "https://ark.cn-beijing.volces.com", "{{UPSTREAM}}")

	var seenBody map[string]any
	var seenPath, seenAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
		  "id": "request-1",
		  "model": "doubao-seed-audio-1-5-261128",
		  "content": {
		    "audios": [
		      {"url": "https://tos.example.com/out.wav", "type": "speaker", "description": "旁白"},
		      {"url": "https://tos.example.com/out-bgm.wav", "type": "bgm"}
		    ],
		    "video_url": "https://tos.example.com/out.mp4",
		    "subtitles": [
		      {"format": "srt", "url": "https://tos.example.com/out.srt"},
		      {"format": "jsonl", "url": "https://tos.example.com/out.jsonl"}
		    ]
		  },
		  "output_format": "wav",
		  "audio_config": {"sample_rate": 44100},
		  "created": 1779348818,
		  "usage": {"duration_ms": 5000, "final_duration_ms": 5000}
		}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"bytedance-audio": src}, up.URL)
	if err := h.store.PutFXRate(context.Background(), &store.FXRate{
		Base: "USD", Quote: "CNY", Rate: 7.2, Source: "manual", CapturedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h.bill.InvalidatePriceCache()

	resp, body := h.post(t, "/v1/audio/speech", `{
	  "model": "doubao-seed-audio-1-5-261128",
	  "input": "旁白说道：“带走的不是时间，是家。”",
	  "audio_urls": ["https://tos.example.com/ref.wav"],
	  "video_urls": ["https://tos.example.com/ref.mp4"],
	  "format": "wav",
	  "include": ["video_url", "subtitles.srt", "subtitles.jsonl"],
	  "watermark": true
	}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if seenPath != "/api/v3/contents/generations" {
		t.Fatalf("upstream path %q", seenPath)
	}
	if seenAuth != "Bearer sk-upstream" {
		t.Fatalf("upstream auth %q", seenAuth)
	}
	if seenBody["model"] != "doubao-seed-audio-1-5-261128" {
		t.Fatalf("upstream model %v", seenBody["model"])
	}
	content, _ := seenBody["content"].([]any)
	// text + one reference_audio + one reference_video
	if len(content) != 3 {
		t.Fatalf("content %v, want 3 items", content)
	}
	text := content[0].(map[string]any)
	if text["type"] != "text" || text["text"] != "旁白说道：“带走的不是时间，是家。”" {
		t.Fatalf("text item %v", text)
	}
	audioRef := content[1].(map[string]any)
	if audioRef["type"] != "audio_url" || audioRef["role"] != "reference_audio" {
		t.Fatalf("audio ref %v", audioRef)
	}
	if got := audioRef["audio_url"].(map[string]any)["url"]; got != "https://tos.example.com/ref.wav" {
		t.Fatalf("audio ref url %v", got)
	}
	videoRef := content[2].(map[string]any)
	if videoRef["type"] != "video_url" || videoRef["role"] != "reference_video" {
		t.Fatalf("video ref %v", videoRef)
	}
	if seenBody["output_format"] != "wav" || seenBody["watermark"] != true {
		t.Fatalf("output options %v", seenBody)
	}

	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("response not JSON: %s", body)
	}
	if out["object"] != "speech" || out["model"] != "doubao-seed-audio-1-5-261128" {
		t.Fatalf("envelope identity %v / %v", out["object"], out["model"])
	}
	result, _ := out["result"].(map[string]any)
	audio, _ := result["audio"].(map[string]any)
	if audio["url"] != "https://tos.example.com/out.wav" {
		t.Fatalf("result audio %v", result)
	}
	if audios, _ := result["audios"].([]any); len(audios) != 2 {
		t.Fatalf("result audios %v", result)
	}
	if v, _ := result["video"].(map[string]any); v["url"] != "https://tos.example.com/out.mp4" {
		t.Fatalf("result video %v", result)
	}
	if subs, _ := result["subtitles"].([]any); len(subs) != 2 {
		t.Fatalf("result subtitles %v", result)
	}
	// usage duration_ms -> seconds in canonical usage
	usage, _ := out["usage"].(map[string]any)
	if usage["duration"].(float64) != 5 {
		t.Fatalf("usage duration %v, want 5", usage["duration"])
	}

	row := settledRow(t, h)
	if row.Kind != "speech" || row.Status != "success" || row.BillingState != "settled" {
		t.Fatalf("row state: %+v", row)
	}
	if row.Duration != 5 {
		t.Fatalf("row duration %v, want 5", row.Duration)
	}
	// 0.016667 CNY/s → 16667 micro-CNY/s; folded unit-wise at 7.2 → 2315 µUSD/s × 5 = 11575.
	if row.CostMicros != 11575 {
		t.Fatalf("cost %d, want 11575", row.CostMicros)
	}
	if got := h.usedMicros(t); got != 11575 {
		t.Fatalf("user used %d, want 11575", got)
	}
}

// TestExampleByteDanceAudioImageReference: image_urls maps to an image_url
// content item with role reference_image.
func TestExampleByteDanceAudioImageReference(t *testing.T) {
	var seenBody map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":{"audios":[{"url":"https://tos.example.com/a.wav"}]},"output_format":"wav","usage":{"duration_ms":1000}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"bytedance-audio": srcByDay(t)}, up.URL)
	resp, body := h.post(t, "/v1/audio/speech",
		`{"model":"doubao-seed-audio-1-5-261128","input":"你好","image_urls":["https://tos.example.com/p.png"]}`)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	content, _ := seenBody["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content %v", content)
	}
	img := content[1].(map[string]any)
	if img["type"] != "image_url" || img["role"] != "reference_image" {
		t.Fatalf("image ref %v", img)
	}
	if got := img["image_url"].(map[string]any)["url"]; got != "https://tos.example.com/p.png" {
		t.Fatalf("image ref url %v", got)
	}
}

func srcByDay(t *testing.T) string {
	t.Helper()
	srcBytes, err := os.ReadFile("../../examples/providers/bytedance-audio.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(srcBytes)
	src = strings.ReplaceAll(src, "/// <reference path=\"./easy-gateway.d.ts\" />", "")
	return strings.ReplaceAll(src, "https://ark.cn-beijing.volces.com", "{{UPSTREAM}}")
}
