package jobrunner

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// TestRunBoundsConcurrency checks that at most Workers polls run at once.
func TestRunBoundsConcurrency(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{
		Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "jobs.db"),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	const (
		workers = 3
		total   = 9
		pollFor = 200 * time.Millisecond
	)
	var inFlight, maxInFlight, served atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		for {
			m := maxInFlight.Load()
			if n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		defer inFlight.Add(-1)
		time.Sleep(pollFor)
		served.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"in_progress"}`)
	}))
	t.Cleanup(up.Close)

	spec := &provider.Spec{
		APIVersion: 1, ID: "prov", Name: "prov", BaseURL: up.URL,
		Models: []provider.ModelSpec{{
			ID: "m", Kind: "video",
			Endpoints: []provider.Endpoint{{Path: "/poll", Method: "GET"}},
		}},
	}
	reg := provider.NewRegistry()
	reg.Replace(&provider.Snapshot{Providers: map[string]*provider.LoadedProvider{
		"prov": {Spec: spec},
	}})

	r := New(Config{
		Store: st, Registry: reg, HTTP: &http.Client{Timeout: 5 * time.Second},
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		InstanceID: "test", Workers: workers, AllowPrivate: true,
	})

	for i := 0; i < total; i++ {
		id := "job-" + string(rune('a'+i))
		if err := st.CreateJob(ctx, &store.AsyncJob{
			ID: id, ProviderID: "prov", PluginID: "prov", ModelID: "m",
			JobID: "up-" + id, Status: "queued",
			NextPollAt:   time.Now().Add(-time.Second),
			BillingState: "reserve", Result: []byte("{}"), Error: []byte("{}"),
		}); err != nil {
			t.Fatal(err)
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	go r.Run(runCtx)
	t.Cleanup(cancel)

	// Wait for every job to be polled and its progress write to land. Cancelling
	// on the served counter alone would race the last UpdateJobProgress, which
	// runs on the cancelled context.
	var jobs []*store.AsyncJob
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		jobs, err = st.ResumeJobs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if served.Load() >= total && len(jobs) == total {
			settled := 0
			for _, j := range jobs {
				if j.Attempt == 2 {
					settled++
				}
			}
			if settled == total {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()

	if got := served.Load(); got < total {
		t.Fatalf("only %d of %d jobs were polled", got, total)
	}
	if got := maxInFlight.Load(); got > workers {
		t.Fatalf("concurrency %d exceeded the worker count %d", got, workers)
	}

	// Every job must have been advanced out of its initial state exactly once
	// in this window: the poll writes attempt+1, so a second claim would show.
	for _, j := range jobs {
		if j.Attempt != 2 {
			t.Fatalf("job %s attempt = %d, want 2 (claim + poll)", j.ID, j.Attempt)
		}
	}
}
