package jobrunner

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/keypool"
	"github.com/easy-gateway/easy-gateway/internal/protocol"
	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// leaseFixture is a store with one provider and one key that allows exactly one
// concurrent holder, plus a selector that acquires as `creator`.
type leaseFixture struct {
	store  *store.Store
	keys   *keypool.Selector
	keyID  string
	provID string
}

func newLeaseFixture(t *testing.T) *leaseFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, store.Config{
		Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "lease.db"),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	box, err := secure.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	provID := "prov"
	if err := st.CreateProvider(ctx, &store.Provider{
		ID: provID, DisplayName: "prov", PluginID: "plug", Enabled: true, Weight: 100,
	}, nil); err != nil {
		t.Fatal(err)
	}
	enc, err := box.EncryptString("sk-test")
	if err != nil {
		t.Fatal(err)
	}
	keyID := "key-1"
	if err := st.CreateProviderKey(ctx, &store.ProviderKey{
		ID: keyID, ProviderID: provID, Label: "test", SecretEnc: enc,
		Weight: 100, MaxConcurrency: 1, Status: "active",
	}); err != nil {
		t.Fatal(err)
	}

	keys := keypool.New(st, box, keypool.Config{
		InstanceID: "creator",
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		LeaseTTL:   150 * time.Millisecond,
	})
	if err := keys.Reload(ctx, ""); err != nil {
		t.Fatal(err)
	}
	return &leaseFixture{store: st, keys: keys, keyID: keyID, provID: provID}
}

// TestSettleReleasesLeaseByRecordedOwner: a task created on one instance and
// settled on another must still free the key's concurrency slot. The lease row
// is keyed by the creating instance, so releasing under the settler's own id
// would match nothing and leak the slot until it expired.
func TestSettleReleasesLeaseByRecordedOwner(t *testing.T) {
	f := newLeaseFixture(t)
	ctx := context.Background()

	key, lease, err := f.keys.Acquire(ctx, keypool.SelectReq{ProviderID: f.provID, ModelID: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if lease.Owner != "creator" {
		t.Fatalf("lease owner = %q, want creator", lease.Owner)
	}

	// The row must still be open: FinishJob only claims a job that has not been
	// settled yet, which is how the real terminal poll hands it over.
	job := &store.AsyncJob{
		ID: "job-1", ProviderID: f.provID, PluginID: "plug", ModelID: "m",
		ProviderKeyID: key.ID, KeyLeaseOwner: "creator",
		Status: "in_progress", BillingState: "reserve",
		NextPollAt: time.Now(), CreatedAt: time.Now(),
		Result: []byte("{}"), Error: []byte("{}"),
	}
	if err := f.store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	job.Status = string(protocol.JobCompleted)

	// A different instance settles: its id appears nowhere in the lease row.
	r := New(Config{
		Store: f.store, Registry: provider.NewRegistry(), Keys: f.keys,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		InstanceID: "settler",
	})
	r.settleTerminal(ctx, job, nil, provider.ModelSpec{}, nil)

	if n := leaseRows(t, f.store, key.ID); n != 0 {
		t.Fatalf("lease row still held after settle on another instance: %d", n)
	}
}

// TestHeartbeatRenewsKeyLease: a task outlives the key slot's TTL, so the
// worker's heartbeat has to extend the slot it holds — under the recorded
// owner, since the task may run on an instance that never acquired it.
func TestHeartbeatRenewsKeyLease(t *testing.T) {
	f := newLeaseFixture(t)
	ctx := context.Background()

	key, _, err := f.keys.Acquire(ctx, keypool.SelectReq{ProviderID: f.provID, ModelID: "m"})
	if err != nil {
		t.Fatal(err)
	}
	// Let the slot lapse on its TTL before the heartbeat runs.
	time.Sleep(200 * time.Millisecond)
	if expiry := leaseExpiry(t, f.store, key.ID, "creator"); expiry.After(time.Now()) {
		t.Fatalf("lease should have lapsed, expires at %v", expiry)
	}

	job := &store.AsyncJob{
		ID: "job-2", ProviderID: f.provID, ModelID: "m",
		ProviderKeyID: key.ID, KeyLeaseOwner: "creator", Status: "in_progress",
		NextPollAt: time.Now(), CreatedAt: time.Now(),
		Result: []byte("{}"), Error: []byte("{}"),
	}
	if err := f.store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	r := New(Config{
		Store: f.store, Registry: provider.NewRegistry(), Keys: f.keys,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		InstanceID: "worker", Heartbeat: 5 * time.Millisecond,
	})
	hbCtx, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	r.heartbeat(hbCtx, job)

	if expiry := leaseExpiry(t, f.store, key.ID, "creator"); !expiry.After(time.Now()) {
		t.Fatalf("lease not renewed, still expires at %v", expiry)
	}
}

func leaseRows(t *testing.T, st *store.Store, keyID string) int64 {
	t.Helper()
	var n int64
	if err := st.DB.Model(&store.ProviderKeyLease{}).Where("key_id = ?", keyID).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func leaseExpiry(t *testing.T, st *store.Store, keyID, owner string) time.Time {
	t.Helper()
	var row store.ProviderKeyLease
	if err := st.DB.Where("key_id = ? AND instance_id = ?", keyID, owner).First(&row).Error; err != nil {
		t.Fatalf("lease row: %v", err)
	}
	return row.ExpiresAt
}
