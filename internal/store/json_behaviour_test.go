package store

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
)

// TestRawMessageBehaviour documents the stdlib semantics the JSON columns rely on.
func TestRawMessageBehaviour(t *testing.T) {
	// nil marshals to null.
	b, err := json.Marshal(json.RawMessage(nil))
	if err != nil || string(b) != "null" {
		t.Fatalf("nil -> %s (%v)", b, err)
	}

	// A stored document is emitted verbatim.
	b, err = json.Marshal(json.RawMessage(`{"a":1}`))
	if err != nil || string(b) != `{"a":1}` {
		t.Fatalf("document -> %s (%v)", b, err)
	}

	// Invalid stored bytes are an error, not silent corruption.
	if _, err := json.Marshal(json.RawMessage("not json")); err == nil {
		t.Fatal("invalid stored bytes should surface as an error")
	}

	// []byte and json.RawMessage are one type; no conversion is needed.
	var raw []byte = json.RawMessage(`{"x":1}`)
	var rm json.RawMessage = raw
	if string(rm) != `{"x":1}` {
		t.Fatalf("assignability broken: %q", rm)
	}
}

// TestJSONColumnsRoundTripThroughSQLite proves GORM writes and reads the document
// unchanged, and that serving the row yields an object rather than base64.
func TestJSONColumnsRoundTripThroughSQLite(t *testing.T) {
	st, err := Open(context.Background(), Config{
		Driver: string(SQLite),
		DSN:    filepath.Join(t.TempDir(), "j.db"),
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	rec := &Request{
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond), TraceID: "jt-1",
		InstanceID: "i", PublicModel: "m", Kind: "chat", Status: "success",
		PriceSnapshot: json.RawMessage(`{"pricing":{"input":3},"currency":"USD"}`),
		Units:         json.RawMessage(`{"pages":3}`),
	}
	if err := st.InsertRequest(context.Background(), rec); err != nil {
		t.Fatal(err)
	}

	got, err := st.GetRequest(context.Background(), rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.PriceSnapshot) != `{"pricing":{"input":3},"currency":"USD"}` {
		t.Fatalf("snapshot round trip lost: %q", got.PriceSnapshot)
	}

	served, _ := json.Marshal(got)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(served, &m)
	var snap map[string]any
	if err := json.Unmarshal(m["price_snapshot"], &snap); err != nil {
		t.Fatalf("served price_snapshot is not an object: %s (%v)", m["price_snapshot"], err)
	}
	if snap["currency"] != "USD" {
		t.Fatalf("served snapshot: %v", snap)
	}
}

// TestProviderKeyModelFilterRoundTrip is the regression test for the
// "unsupported Scan, storing driver.Value type string into type
// *json.RawMessage" error ListProviderKeys raised on PostgreSQL. It runs on
// whatever the package's test database is (SQLite by default, PostgreSQL with
// EG_TEST_DRIVER=postgres), and covers both writes and reads of a JSON column:
// the struct Create path and the struct Updates path.
func TestProviderKeyModelFilterRoundTrip(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()

	providerID := "json_rt_provider"
	keyID := "json_rt_key"
	cleanup := func() {
		_ = st.DB.WithContext(ctx).Where("id = ?", keyID).Delete(&ProviderKey{})
		_ = st.DB.WithContext(ctx).Where("id = ?", providerID).Delete(&Provider{})
	}
	cleanup()
	t.Cleanup(cleanup)

	if err := st.DB.WithContext(ctx).Create(&Provider{
		ID: providerID, DisplayName: providerID, PluginID: "json_rt_plugin",
		Enabled: true, Weight: 100, CreatedAt: time.Now().UTC(),
	}).Error; err != nil {
		t.Fatal(err)
	}

	filter := json.RawMessage(`{"allowModels":["m1"]}`)
	k := &ProviderKey{
		ID: keyID, ProviderID: providerID, Label: "rt", SecretEnc: []byte("x"),
		Weight: 1, Status: "active", ModelFilter: filter, CreatedAt: time.Now().UTC(),
	}
	if err := st.CreateProviderKey(ctx, k); err != nil {
		t.Fatalf("create: %v", err)
	}

	// The exact call that failed on PostgreSQL.
	rows, err := st.ListProviderKeys(ctx, providerID)
	if err != nil {
		t.Fatalf("ListProviderKeys: %v", err)
	}
	if len(rows) != 1 || string(rows[0].ModelFilter) != string(filter) {
		t.Fatalf("round trip lost: %+v", rows)
	}

	// Update through the struct path and read it back again.
	rows[0].ModelFilter = json.RawMessage(`{"denyModels":["m2"]}`)
	if err := st.UpdateProviderKeyState(ctx, rows[0]); err != nil {
		t.Fatalf("update: %v", err)
	}
	rows, err = st.ListProviderKeys(ctx, providerID)
	if err != nil {
		t.Fatalf("ListProviderKeys after update: %v", err)
	}
	if string(rows[0].ModelFilter) != `{"denyModels":["m2"]}` {
		t.Fatalf("update lost: %q", rows[0].ModelFilter)
	}
}

// TestUpdatesNormaliseTimesToUTC guards the UTC callback in utc.go.
//
// The callback exists for SQLite, which stores timestamps as text and compares
// them as text, so a stored offset silently misorders rows. PostgreSQL's
// timestamptz stores an absolute instant instead and returns it in the session
// time zone, so the assertion only applies to SQLite.
//
// Updates carries values in Statement.Dest, which is a struct for
// UpdateJobProgress/FinishJob/UpdateRequest and a map for CoolProviderKey;
// both forms must be normalised.
func TestUpdatesNormaliseTimesToUTC(t *testing.T) {
	st := requireStore(t)
	if st.Dialect != SQLite {
		t.Skip("text timestamps are a SQLite concern; timestamptz stores an instant")
	}
	ctx := context.Background()
	now := time.Now().UTC()
	plus8 := time.FixedZone("UTC+8", 8*3600)

	providerID, keyID, jobID := "utc_provider", "utc_key", "utc_job"
	cleanup := func() {
		_ = st.DB.WithContext(ctx).Where("id = ?", jobID).Delete(&AsyncJob{})
		_ = st.DB.WithContext(ctx).Where("id = ?", keyID).Delete(&ProviderKey{})
		_ = st.DB.WithContext(ctx).Where("id = ?", providerID).Delete(&Provider{})
	}
	cleanup()
	t.Cleanup(cleanup)

	if err := st.DB.WithContext(ctx).Create(&Provider{
		ID: providerID, DisplayName: providerID, PluginID: "utc_plugin",
		Enabled: true, Weight: 100, CreatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.CreateProviderKey(ctx, &ProviderKey{
		ID: keyID, ProviderID: providerID, SecretEnc: []byte("x"),
		Weight: 1, Status: "active", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	rec := &Request{
		CreatedAt: now, TraceID: "utc-1", InstanceID: "i", PublicModel: "m",
		Kind: "video", Status: "pending", Currency: "USD", BillingState: "reserve",
	}
	if err := st.InsertRequest(ctx, rec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = st.DB.WithContext(ctx).Where("id = ?", rec.ID).Delete(&Request{})
	})
	job := &AsyncJob{
		ID: jobID, RequestID: rec.ID, RequestCreated: now, ProviderID: providerID,
		ModelID: "m", ProviderKeyID: keyID, JobID: "up", Status: "queued",
		NextPollAt: now, CreatedAt: now,
	}
	if err := st.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	// Struct update path: UpdateJobProgress.
	job.NextPollAt = time.Now().In(plus8).Add(30 * time.Second)
	if err := st.UpdateJobProgress(ctx, job); err != nil {
		t.Fatal(err)
	}
	assertStoredUTCText(t, st, "async_jobs", "next_poll_at", "id", jobID)

	// Struct update path: FinishJob.
	if _, err := st.FinishJob(ctx, jobID, "succeeded", 0, []byte(`{}`), []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	assertStoredUTCText(t, st, "async_jobs", "finished_at", "id", jobID)

	// Map update path: CoolProviderKey.
	if err := st.CoolProviderKey(ctx, keyID, time.Now().In(plus8).Add(time.Hour), "x"); err != nil {
		t.Fatal(err)
	}
	assertStoredUTCText(t, st, "provider_keys", "cooldown_until", "id", keyID)

	// Struct update path: UpdateRequest carries FinishedAt.
	rec.FinishedAt = ptrTime(time.Now().In(plus8))
	rec.Status = "success"
	if err := st.UpdateRequest(ctx, rec); err != nil {
		t.Fatal(err)
	}
	assertStoredUTCText(t, st, "requests", "finished_at", "id", rec.ID)
}

// assertStoredUTCText reads one column and fails when the stored text carries a
// non-UTC offset. SQLite compares timestamps as text, so an offset would
// silently misorder rows.
func assertStoredUTCText(t *testing.T, st *Store, table, column, whereCol string, whereVal any) {
	t.Helper()
	var s string
	if err := st.DB.Raw("SELECT "+column+" FROM "+table+" WHERE "+whereCol+" = ?", whereVal).Row().Scan(&s); err != nil {
		t.Fatalf("%s.%s: %v", table, column, err)
	}
	if s == "" {
		t.Fatalf("%s.%s is empty", table, column)
	}
	// UTC text ends in "Z"; a non-UTC offset ends in +hh:mm or -hh:mm.
	if len(s) >= 6 {
		tail := s[len(s)-6:]
		if tail[0] == '+' || (tail[0] == '-' && tail[3] == ':') {
			t.Fatalf("%s.%s stored with offset: %q", table, column, s)
		}
	}
}
