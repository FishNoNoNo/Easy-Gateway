package e2e

import (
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
