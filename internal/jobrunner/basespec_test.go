package jobrunner

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// newPinnedJob builds a job whose snapshot recorded baseURL at creation, backed
// by a provider row that the operator has since pointed somewhere else.
func newPinnedJob(t *testing.T, createdBase, liveBase string) (*Runner, *store.AsyncJob) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{
		Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "pin.db"),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	if err := st.CreateProvider(ctx, &store.Provider{
		ID: "p1", DisplayName: "p1", PluginID: "plug", Enabled: true,
		Weight: 100, BaseURL: liveBase,
	}, nil); err != nil {
		t.Fatal(err)
	}

	spec := &provider.Spec{
		APIVersion: 1, ID: "plug", Name: "plug", BaseURL: "https://adapter.default",
		Models: []provider.ModelSpec{{
			ID: "m1", Kind: "video",
			Endpoints: []provider.Endpoint{{Path: "/v1/videos", Method: "POST"}},
		}},
	}
	reg := provider.NewRegistry()
	reg.Replace(&provider.Snapshot{Providers: map[string]*provider.LoadedProvider{
		"plug": {Spec: spec},
	}})

	job := &store.AsyncJob{
		ID: "job-pin", ProviderID: "p1", PluginID: "plug", ModelID: "m1",
		Status: "in_progress", NextPollAt: time.Now(), CreatedAt: time.Now(),
		Result: []byte("{}"), Error: []byte("{}"),
	}
	if createdBase != "" {
		job.CtxSnapshot = encodeJobSnapshot(&jobSnapshot{
			Snapshot: &jsengine.Snapshot{Kind: "video", Stage: jsengine.StagePoll},
			Endpoint: "default",
			BaseURL:  createdBase,
		})
	} else {
		job.CtxSnapshot = encodeJobSnapshot(&jobSnapshot{
			Snapshot: &jsengine.Snapshot{Kind: "video", Stage: jsengine.StagePoll},
			Endpoint: "default",
		})
	}

	return New(Config{
		Store: st, Registry: reg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		InstanceID: "test",
	}), job
}

// TestJobSpecPinsCreationBaseURL: an operator editing provider.base_url must not
// move a task that is already running. Its upstream task id belongs to the host
// it started on, so the follow-up calls stay there.
func TestJobSpecPinsCreationBaseURL(t *testing.T) {
	r, job := newPinnedJob(t, "https://origin.example", "https://edited.example")
	lp, _ := r.cfg.Registry.Get(job.PluginID)

	spec := r.jobSpec(context.Background(), lp, job)
	if spec.BaseURL != "https://origin.example" {
		t.Fatalf("jobSpec base = %q, want the creation-time URL", spec.BaseURL)
	}
	model, _ := findModel(spec, job.ModelID)

	// The ctx a hook sees must agree with the host the request dials.
	doc := r.workerCtxDoc(job, spec, model)
	if doc.Model.BaseURL != spec.BaseURL || doc.Provider.BaseURL != spec.BaseURL {
		t.Fatalf("ctx projections disagree with the dialled host: model %q provider %q, want %q",
			doc.Model.BaseURL, doc.Provider.BaseURL, spec.BaseURL)
	}
}

// TestJobSpecFallsBackForOlderTasks: a task created before the snapshot carried
// a base URL keeps following the live provider row.
func TestJobSpecFallsBackForOlderTasks(t *testing.T) {
	r, job := newPinnedJob(t, "", "https://edited.example")
	lp, _ := r.cfg.Registry.Get(job.PluginID)

	spec := r.jobSpec(context.Background(), lp, job)
	if spec.BaseURL != "https://edited.example" {
		t.Fatalf("jobSpec base = %q, want the live row", spec.BaseURL)
	}
}
