package e2e

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// Drives the real providers/opencode.js through the gateway. It needs the file
// on disk; skip when it is absent (providers/ is gitignored).
func TestEndToEndOpenCodeAdapterFile(t *testing.T) {
	src, err := os.ReadFile("../../providers/opencode.js")
	if err != nil {
		t.Skip("providers/opencode.js not present")
	}
	adapter := strings.ReplaceAll(string(src), "https://opencode.ai/zen/go", "{{UPSTREAM}}")

	var gotSession string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSession = r.Header.Get("X-Opencode-Session")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1000000,"completion_tokens":0}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"opencode": adapter}, up.URL)
	resp, body := postWithHeaders(t, h, `{"model":"deepseek-v4.1-flash","messages":[]}`, map[string]string{
		"X-Session-Id": "sess-real",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if gotSession != "sess-real" {
		t.Fatalf("adapter did not forward the session header: %q", gotSession)
	}
	// 1M input tokens at 0.12 USD/Mtok = 120,000 micros; doubled inside the
	// Beijing peak window (09:00-12:00, 14:00-18:00 on weekdays).
	want := int64(120_000)
	if peakNow() {
		want *= 2
	}
	if got := h.usedMicros(t); got != want {
		t.Fatalf("charged %d micros, want %d (peak=%v)", got, want, peakNow())
	}
}

// TestEndToEndOpenCodeClaudeCodeSession: Claude Code sends its own session
// header and no X-Session-Id. The adapter must still satisfy the upstream's
// session requirement, either by forwarding that header or by minting one.
func TestEndToEndOpenCodeClaudeCodeSession(t *testing.T) {
	src, err := os.ReadFile("../../providers/opencode.js")
	if err != nil {
		t.Skip("providers/opencode.js not present")
	}
	adapter := strings.ReplaceAll(string(src), "https://opencode.ai/zen/go", "{{UPSTREAM}}")

	var gotSession string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSession = r.Header.Get("X-Opencode-Session")
		_, _ = w.Write([]byte(`{"type":"message","id":"m1","role":"assistant","content":[],"usage":{"input_tokens":10,"output_tokens":2}}`))
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"opencode": adapter}, up.URL)
	// The Anthropic client format, as Claude Code calls it.
	resp, body := postMessages(t, h,
		`{"model":"deepseek-v4.1-flash","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		map[string]string{
			"x-claude-code-session-id": "claude-sess-1",
			"anthropic-version":        "2023-06-01",
			"x-api-key":                h.gatewayKey,
		})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %s", resp.StatusCode, body)
	}
	if gotSession == "" {
		t.Fatal("no X-Opencode-Session reached the upstream; opencode answers 400 MissingSessionID")
	}
	if gotSession != "claude-sess-1" {
		t.Fatalf("session %q, want the Claude Code header forwarded", gotSession)
	}
}

// postMessages posts to the Anthropic Messages route with the given headers.
func postMessages(t *testing.T, h *harness, body string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest("POST", h.srv.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// peakNow mirrors the adapter's peak-window rule in the machine's local time,
// which is what the adapter's new Date() sees.
func peakNow() bool {
	now := time.Now()
	d := now.Weekday()
	if d == time.Saturday || d == time.Sunday {
		return false
	}
	h := now.Hour()
	return (h >= 9 && h <= 12) || (h > 14 && h <= 18)
}
