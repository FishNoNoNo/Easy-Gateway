package jobrunner

import (
	"encoding/json"
	"testing"

	"github.com/easy-gateway/easy-gateway/internal/jsengine"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// TestJobKindComesFromSnapshot: object comes from the snapshot kind.
func TestJobKindComesFromSnapshot(t *testing.T) {
	snap, _ := json.Marshal(&jsengine.Snapshot{Kind: "video"})
	job := &store.AsyncJob{
		ID: "j1", PluginID: "gone-provider", ModelID: "gone-model",
		CtxSnapshot: snap, PublicModel: "wan-video",
	}
	r := &Runner{} // no registry: the snapshot alone must answer
	if got := r.jobKind(job); got != "video" {
		t.Fatalf("jobKind = %q, want video from the snapshot", got)
	}
	if body := r.canonicalTask(job, ""); body["object"] != "video" {
		t.Fatalf("object = %v, want video", body["object"])
	}
}

// TestCanonicalTaskShape pins the task object shape.
func TestCanonicalTaskShape(t *testing.T) {
	snap, _ := json.Marshal(&jsengine.Snapshot{Kind: "image"})
	job := &store.AsyncJob{
		ID: "j2", CtxSnapshot: snap, PublicModel: "img-a", Status: "completed",
		Result: json.RawMessage(`{"urls":["https://cdn/a.png","https://cdn/b.png"]}`),
	}
	body := (&Runner{}).canonicalTask(job, "img-a")
	if body["object"] != "image" {
		t.Fatalf("object = %v, want image", body["object"])
	}
	if _, legacy := body["url"]; legacy {
		t.Fatalf("legacy singular url must not be emitted: %v", body)
	}
	urls, _ := body["result"].([]string)
	if len(urls) != 2 {
		t.Fatalf("result = %v, want both artifacts", body["result"])
	}
	if body["model"] != "img-a" {
		t.Fatalf("model = %v, want img-a", body["model"])
	}
}
