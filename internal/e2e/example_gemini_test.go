package e2e

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// TestExampleGeminiAdapter loads examples/providers/gemini.js as-is and drives
// one request through it, so the example cannot drift from the runtime.
func TestExampleGeminiAdapter(t *testing.T) {
	srcBytes, err := os.ReadFile("../../examples/providers/gemini.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(srcBytes)
	src = strings.ReplaceAll(src, "/// <reference path=\"./easy-gateway.d.ts\" />", "")
	src = strings.ReplaceAll(src, "https://generativelanguage.googleapis.com", "{{UPSTREAM}}")

	var sawKey, sawPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawKey = r.Header.Get("x-goog-api-key")
		sawPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"gemini": src}, up.URL)
	resp, body := postInbound(t, h, "/v1/chat/completions",
		`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{"Authorization": "Bearer " + h.gatewayKey, "Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if sawKey != "sk-upstream" {
		t.Fatalf("auth header %q", sawKey)
	}
	if !strings.Contains(sawPath, "gemini-2.5-flash:generateContent") {
		t.Fatalf("model placeholder not substituted: %q", sawPath)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	choices, _ := out["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("no choices in %s", body)
	}
	choice := choices[0].(map[string]any)
	if choice["message"].(map[string]any)["content"] != "ok" {
		t.Fatalf("answer %s", body)
	}
}
