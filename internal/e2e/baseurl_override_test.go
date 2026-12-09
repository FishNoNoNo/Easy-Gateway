package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// noBaseURLAdapter declares no baseUrl and returns relative paths.
const noBaseURLAdapter = `defineProvider({
  apiVersion: 1, id: 'bx', name: 'BX',
  auth: { type: 'bearer' },
  asyncDefaults: { intervalMs: 20, maxIntervalMs: 50, timeoutMs: 20000 },
  models: [{ id: 'bx-a', kind: 'video', pricing: { currency: 'USD', perSecond: 0.1 } }],
  hooks: ['onClientRequest', 'beforeRequestUpstream', 'afterRequestUpstream'],
  onClientRequest(ctx) {
    ctx.async.enabled = true
    ctx.body = { prompt: (ctx.body || {}).prompt }
  },
  beforeRequestUpstream(ctx) {
    if (ctx.stage === 'poll') {
      return { method: 'GET', path: '/v1/videos/' + encodeURIComponent(ctx.async.jobId) }
    }
    return { method: 'POST', path: '/v1/videos', body: ctx.body }
  },
  afterRequestUpstream(ctx) {
    const d = ctx.response.json || {}
    if (ctx.stage === 'create') {
      return { jobId: d.task_id, status: 'queued' }
    }
    if (d.status === 'done') {
      return { status: 'completed', urls: ['https://cdn/v.mp4'], duration: 5, settle: true }
    }
    return { status: 'in_progress', progress: d.progress }
  }
})`

// TestAsyncBaseURLOverride checks that the provider's operator-set base_url is
// applied by the async create and poll stages.
func TestAsyncBaseURLOverride(t *testing.T) {
	var creates, polls int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/videos":
			creates++
			_, _ = w.Write([]byte(`{"task_id":"b1"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/videos/b1":
			polls++
			if polls < 2 {
				_, _ = w.Write([]byte(`{"status":"running","progress":50}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"done"}`))
		default:
			t.Errorf("unexpected upstream call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer up.Close()

	h := newHarness(t, map[string]string{"bx": noBaseURLAdapter}, up.URL)
	pid := h.providerIDs["bx"]
	base := up.URL
	if err := h.store.UpdateProviderSettings(context.Background(), pid, nil, nil, &base, nil); err != nil {
		t.Fatal(err)
	}

	resp, body := h.post(t, "/v1/videos", `{"model":"bx-a","prompt":"waves"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("create %d %s", resp.StatusCode, body)
	}
	var created map[string]any
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("no job id: %s", body)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		row, err := h.store.GetJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == "completed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	row, err := h.store.GetJob(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "completed" {
		t.Fatalf("job status %q error %s", row.Status, row.Error)
	}
	if creates != 1 {
		t.Fatalf("creates %d, want 1", creates)
	}
	if polls < 2 {
		t.Fatalf("polls %d, want >=2", polls)
	}
}
