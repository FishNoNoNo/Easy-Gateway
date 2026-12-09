package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// TestExampleReserveDemo loads examples/providers/reserve-demo.js as-is and
// drives both entry points, so the example cannot drift from the runtime.
func TestExampleReserveDemo(t *testing.T) {
	srcBytes, err := os.ReadFile("../../examples/providers/reserve-demo.js")
	if err != nil {
		t.Fatal(err)
	}
	// Drop the editor-only directive and retarget the base URL.
	src := string(srcBytes)
	src = strings.ReplaceAll(src, "/// <reference path=\"./easy-gateway.d.ts\" />", "")
	src = strings.ReplaceAll(src, "https://api.example.com", "{{UPSTREAM}}")

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/images/generations":
			_, _ = w.Write([]byte(`{"data":[{"url":"https://cdn/i.png"}]}`))
		case r.Method == "POST" && r.URL.Path == "/v1/videos/generations":
			_, _ = w.Write([]byte(`{"data":[{"task_id":"t1"}]}`))
		case r.Method == "GET" && r.URL.Path == "/v1/tasks/t1":
			_, _ = w.Write([]byte(`{"status":"completed","progress":100,"duration":10,"result":{"videos":["https://cdn/v.mp4"]}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"reserve-demo": src}, up.URL)
	if err := h.store.PutFXRate(context.Background(), &store.FXRate{
		Base: "USD", Quote: "CNY", Rate: 7.2, Source: "manual", CapturedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h.bill.InvalidatePriceCache()

	// --- image: reserve and settle at the declared perImage price -------------
	resp, body := h.post(t, "/v1/images/generations", `{"model":"demo-image","prompt":"cat","size":"2k","n":2}`)
	if resp.StatusCode != 200 {
		t.Fatalf("image status %d %s", resp.StatusCode, body)
	}
	var imgTask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &imgTask); err != nil || imgTask.ID == "" {
		t.Fatalf("image create did not answer with a task: %s", body)
	}
	// The image upstream is synchronous, so its one call runs in the worker; the
	// hold taken at create is adjusted when that call settles.
	h.waitJob(t, imgTask.ID, 5*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && h.usedMicros(t) != 4166 {
		time.Sleep(20 * time.Millisecond)
	}
	// 0.015 CNY/7.2 = 2083.33 micro per image, rounded per unit then × 2 = 4166.
	if got := h.usedMicros(t); got != 4166 {
		t.Fatalf("image charged %d, want 4166", got)
	}

	// --- video: reserve at 1080p, settle at 720p -----------------------------
	resp, body = h.post(t, "/v1/videos", `{"model":"demo-video","prompt":"waves","duration":10,"resolution":"720p"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("video status %d %s", resp.StatusCode, body)
	}
	// The video settles asynchronously. beforeSettle quotes 0.07 CNY × 10 =
	// 700000 CNY-micros; 700000/7.2 = 97222 micro-USD, on top of the image's 4166.
	videoDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(videoDeadline) {
		if h.usedMicros(t) == 4166+97222 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := h.usedMicros(t); got != 4166+97222 {
		t.Fatalf("after video charged %d, want %d", got, 4166+97222)
	}

	// The row records that the quote was folded in at 7.2 CNY/USD.
	rows := waitRequestRows(t, h)
	for _, r := range rows {
		if r.Kind != string(protocol.KindVideo) {
			continue
		}
		if r.PricingFXRate == nil || *r.PricingFXRate != 7.2 {
			v := -1.0
			if r.PricingFXRate != nil {
				v = *r.PricingFXRate
			}
			t.Fatalf("video pricing_fx_rate %v, want 7.2 (row %+v)", v, r)
		}
		t.Logf("video row settled at %d micro-USD", r.CostMicros)
	}
}

// waitRequestRows polls until every request row has been settled.
func waitRequestRows(t *testing.T, h *harness) []*store.Request {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows := h.requestRows(t)
		done := len(rows) == 2
		for _, r := range rows {
			if r.BillingState != "settled" {
				done = false
			}
		}
		if done {
			return rows
		}
		time.Sleep(20 * time.Millisecond)
	}
	rows := h.requestRows(t)
	t.Fatalf("request rows never settled: %d rows", len(rows))
	return nil
}
