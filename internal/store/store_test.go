package store

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMigrationCreatesAllTables(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()
	expected := []string{
		"users", "gateway_keys", "providers", "provider_keys",
		"provider_key_leases", "provider_key_oauth", "models",
		"requests", "async_jobs", "request_payloads",
		"price_overrides", "fx_rates", "settings", "idempotency_keys", "audit_logs",
	}
	// AutoMigrate must have created every model's table; HasTable is the
	// portable check across SQLite, PostgreSQL and MySQL.
	for _, name := range expected {
		if !st.DB.WithContext(ctx).Migrator().HasTable(name) {
			t.Errorf("table %s missing", name)
		}
	}
}

func TestUserAndGatewayKeyLifecycle(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()

	u := &User{ID: "u1", Email: "u1@example.com", PasswordHash: "x", Role: "user", Status: "active", QuotaMicros: 1000}
	if err := st.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetUser(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Email != "u1@example.com" || got.QuotaMicros != 1000 {
		t.Fatalf("unexpected: %+v", got)
	}
	if _, err := st.GetUser(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// Charge within quota.
	ok, err := st.ChargeUser(ctx, "u1", 600)
	if err != nil || !ok {
		t.Fatalf("charge: ok=%v err=%v", ok, err)
	}
	// Over quota is rejected atomically.
	ok, err = st.ChargeUser(ctx, "u1", 600)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("over-quota charge must be refused")
	}
	// Refund always applies.
	if ok, _ := st.ChargeUser(ctx, "u1", -500); !ok {
		t.Fatal("refund must always apply")
	}
	got, _ = st.GetUser(ctx, "u1")
	if got.UsedMicros != 100 {
		t.Fatalf("used=%d want 100", got.UsedMicros)
	}

	// quota_micros = 0 means unlimited, the same rule ChargeGatewayKey uses.
	un := &User{ID: "u0", Email: "u0@example.com", PasswordHash: "x", Role: "user", Status: "active"}
	if err := st.CreateUser(ctx, un); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.ChargeUser(ctx, "u0", 1_000_000_000); err != nil || !ok {
		t.Fatalf("unlimited charge refused: ok=%v err=%v", ok, err)
	}
	got, _ = st.GetUser(ctx, "u0")
	if got.UsedMicros != 1_000_000_000 {
		t.Fatalf("unlimited used=%d want 1000000000", got.UsedMicros)
	}

	// Gateway key.
	k := &GatewayKey{ID: "k1", UserID: "u1", Name: "t", KeyPrefix: "sk-eg-abcdef",
		KeyHash: "hash1", Status: "active", QuotaMicros: 500}
	if err := st.CreateGatewayKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	byHash, err := st.GetGatewayKeyByHash(ctx, "hash1")
	if err != nil || byHash.ID != "k1" {
		t.Fatalf("by hash: %+v %v", byHash, err)
	}
}

func TestRequestPartitionAndUpsert(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	rec := &Request{
		TraceID: "tr1", InstanceID: "i1", UserID: "u1", PublicModel: "m1", Kind: "chat",
		Status: "pending", CreatedAt: now, Currency: "USD", BillingState: "reserved",
	}
	if err := st.InsertRequest(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if rec.ID == 0 {
		t.Fatal("id not assigned")
	}
	rec.Status = "success"
	rec.HTTPStatus = 200
	rec.InputTokens = 42
	if err := st.UpdateRequest(ctx, rec); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetRequest(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "success" || got.InputTokens != 42 {
		t.Fatalf("update lost: %+v", got)
	}
	// The row must be readable back through the model.
	if got.ID != rec.ID {
		t.Fatalf("id roundtrip: %d != %d", got.ID, rec.ID)
	}
}

func TestLeaseAcquireAndLimit(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()
	k := &ProviderKey{ID: "lk1", ProviderID: provID(t, st, ctx, "lp1"), Label: "l",
		SecretEnc: []byte("x"), Weight: 1, MaxConcurrency: 1, Status: "active"}
	if err := st.CreateProviderKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	ok, err := st.AcquireLease(ctx, "lk1", "inst-a", 1, time.Minute)
	if err != nil || !ok {
		t.Fatalf("first lease: ok=%v err=%v", ok, err)
	}
	ok, err = st.AcquireLease(ctx, "lk1", "inst-b", 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("second lease must be refused at max_concurrency=1")
	}
	if err := st.ReleaseLease(ctx, "lk1", "inst-a"); err != nil {
		t.Fatal(err)
	}
	ok, _ = st.AcquireLease(ctx, "lk1", "inst-b", 1, time.Minute)
	if !ok {
		t.Fatal("lease should be available after release")
	}
}

func TestJobClaimAndSettleOnce(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	rec := &Request{TraceID: "tr2", InstanceID: "i1", PublicModel: "v", Kind: "video",
		Status: "pending", CreatedAt: now, Currency: "USD", BillingState: "reserve"}
	if err := st.InsertRequest(ctx, rec); err != nil {
		t.Fatal(err)
	}
	job := &AsyncJob{
		ID: "job1", RequestID: rec.ID, RequestCreated: rec.CreatedAt,
		ProviderID: "p", ModelID: "m", ProviderKeyID: "k", JobID: "up1",
		Status: "queued", NextPollAt: time.Now().Add(-time.Second),
		BillingState: "reserve", Result: []byte("{}"), Error: []byte("{}"),
	}
	if err := st.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	claimed, err := st.ClaimJobs(ctx, "inst-a", 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 1 || claimed[0].ID != "job1" {
		t.Fatalf("claim: %+v", claimed)
	}
	// A second instance must not see it while leased.
	second, err := st.ClaimJobs(ctx, "inst-b", 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 0 {
		t.Fatal("leased job claimed twice")
	}

	// Terminal settlement is idempotent.
	job.Status = "completed"
	job.Progress, job.Duration, job.Size = 100, 12.5, "1024x1024"
	job.Result = []byte(`{"urls":["u"]}`)
	won, err := st.FinishJob(ctx, job, 500)
	if err != nil || !won {
		t.Fatalf("first settle: won=%v err=%v", won, err)
	}
	// The terminal poll's numbers land with the terminal status: Finishing
	// must not keep the previous poll's progress/duration.
	stored, err := st.GetJob(ctx, "job1")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Progress != 100 || stored.Duration != 12.5 || stored.Size != "1024x1024" {
		t.Fatalf("terminal fields not persisted: progress=%d duration=%v size=%q",
			stored.Progress, stored.Duration, stored.Size)
	}
	won, err = st.FinishJob(ctx, job, 500)
	if err != nil {
		t.Fatal(err)
	}
	if won {
		t.Fatal("second settle must not succeed")
	}
}

func TestIdempotencyStoreAndExpiry(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()
	rec := &IdempotencyRecord{
		Key: "idem1", UserID: "u1", RequestID: 1, ResponseJSON: []byte(`{"ok":true}`),
		StatusCode: 200, ExpiresAt: time.Now().Add(time.Minute),
	}
	if err := st.PutIdempotency(ctx, rec); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetIdempotency(ctx, "idem1")
	if err != nil {
		t.Fatal(err)
	}
	// JSONB re-serialises the document, so compare semantically.
	var parsed map[string]any
	if err := json.Unmarshal(got.ResponseJSON, &parsed); err != nil {
		t.Fatal(err)
	}
	if ok, _ := parsed["ok"].(bool); !ok {
		t.Fatalf("body %s", got.ResponseJSON)
	}
	// Duplicate insert must not overwrite.
	rec2 := *rec
	rec2.ResponseJSON = []byte(`{"ok":false}`)
	_ = st.PutIdempotency(ctx, &rec2)
	got, _ = st.GetIdempotency(ctx, "idem1")
	parsed = nil
	_ = json.Unmarshal(got.ResponseJSON, &parsed)
	if ok, _ := parsed["ok"].(bool); !ok {
		t.Fatal("duplicate idempotency insert overwrote the first response")
	}
}

func TestFXAndPriceOverride(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()
	if err := st.PutFXRate(ctx, &FXRate{Base: "USD", Quote: "CNY", Rate: 7.2, Source: "manual", CapturedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	r, err := st.LatestFXRate(ctx, "USD", "CNY")
	if err != nil || r.Rate != 7.2 {
		t.Fatalf("fx: %+v %v", r, err)
	}

	// Overrides are keyed by the provider/model pair now.
	if err := st.PutPriceOverride(ctx, &PriceOverride{
		ProviderID: "p1", ModelID: "m1",
		Pricing: []byte(`{"inputPerMTok":1}`), UpdatedBy: "admin",
	}); err != nil {
		t.Fatal(err)
	}
	ov, err := st.LatestPriceOverride(ctx, "p1", "m1")
	if err != nil || ov.UpdatedBy != "admin" {
		t.Fatalf("override: %+v %v", ov, err)
	}
	if _, err := st.LatestPriceOverride(ctx, "p1", "other"); err != ErrNotFound {
		t.Fatalf("override must be scoped to the model, got %v", err)
	}
}

func TestModelAliasAndVisibility(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()
	provID(t, st, ctx, "aliasprov")
	if err := st.UpsertModel(ctx, &Model{
		ProviderID: "aliasprov", ID: "m1", UpstreamID: "m1", Kind: "chat", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	views, err := st.ListModelViews(ctx, "aliasprov")
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Name != "m1" || views[0].Alias != "" {
		t.Fatalf("initial view wrong: %+v", views)
	}

	if err := st.SetModelAlias(ctx, "aliasprov", "m1", "m2"); err != nil {
		t.Fatal(err)
	}
	views, _ = st.ListModelViews(ctx, "aliasprov")
	if views[0].Name != "m2" {
		t.Fatalf("visible name should follow the alias, got %q", views[0].Name)
	}

	// Clearing the alias restores the ID as the visible name.
	if err := st.SetModelAlias(ctx, "aliasprov", "m1", ""); err != nil {
		t.Fatal(err)
	}
	views, _ = st.ListModelViews(ctx, "aliasprov")
	if views[0].Name != "m1" {
		t.Fatalf("clearing the alias should restore the id, got %q", views[0].Name)
	}
}

// Adding a model that already exists must not clobber operator state: the
// alias, the enabled switch and any price override stay as the operator left
// them.
func TestAddProviderModelKeepsOperatorSettings(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()
	provID(t, st, ctx, "keepprov")

	declared := DeclaredModel{
		ID: "km", UpstreamID: "km-upstream", Kind: "chat",
		Endpoints: []byte(`[{"format":"openai","path":"/v1/chat/completions"}]`),
	}
	inserted, err := st.AddProviderModel(ctx, "keepprov", declared)
	if err != nil || !inserted {
		t.Fatalf("first add: inserted=%v err=%v", inserted, err)
	}

	if err := st.SetModelAlias(ctx, "keepprov", "km", "public-name"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetModelEnabled(ctx, "keepprov", "km", false); err != nil {
		t.Fatal(err)
	}

	// Re-adding the same declared model, e.g. after an adapter reload.
	inserted, err = st.AddProviderModel(ctx, "keepprov", declared)
	if err != nil {
		t.Fatal(err)
	}
	if inserted {
		t.Fatal("re-add must not insert a second row")
	}

	m, err := st.GetModel(ctx, "keepprov", "km")
	if err != nil {
		t.Fatal(err)
	}
	if m.Alias != "public-name" {
		t.Fatalf("alias was reset by re-add: %q", m.Alias)
	}
	if m.Enabled {
		t.Fatal("re-add must not re-enable a model the operator disabled")
	}
	if m.UpstreamID != "km-upstream" {
		t.Fatalf("row shape changed on re-add: %+v", m)
	}
}

// Deleting an added model also drops its price overrides.
func TestDeleteProviderModelRemovesOverrides(t *testing.T) {
	st := requireStore(t)
	ctx := context.Background()
	provID(t, st, ctx, "delprov")
	if _, err := st.AddProviderModel(ctx, "delprov", DeclaredModel{ID: "dm", Kind: "chat"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutPriceOverride(ctx, &PriceOverride{
		ProviderID: "delprov", ModelID: "dm", Pricing: []byte(`{"perRequest":1}`),
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.DeleteProviderModel(ctx, "delprov", "dm"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetModel(ctx, "delprov", "dm"); err != ErrNotFound {
		t.Fatalf("model should be gone, got %v", err)
	}
	if _, err := st.LatestPriceOverride(ctx, "delprov", "dm"); err != ErrNotFound {
		t.Fatalf("override should be gone, got %v", err)
	}
	if err := st.DeleteProviderModel(ctx, "delprov", "dm"); err != ErrNotFound {
		t.Fatalf("second delete: want ErrNotFound, got %v", err)
	}
}

func provID(t *testing.T, st *Store, ctx context.Context, id string) string {
	t.Helper()
	// A provider references a plugin; create the plugin row first.
	if err := st.UpsertPlugin(ctx, &Plugin{ID: id, Name: id, File: id + ".js"}); err != nil {
		t.Fatal(err)
	}
	p := &Provider{ID: id, DisplayName: id, PluginID: id, Enabled: true, ConfigJSON: []byte("{}")}
	if err := st.UpsertProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	return id
}

// freshStore creates an isolated database for tests that assert on totals.
// The shared test database accumulates rows from every test, which makes
// absolute counts meaningless.
func freshStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	// On machines with a nearly full system drive, t.TempDir() may have no
	// room; allow tests to point at another disk.
	if alt := os.Getenv("EG_TEST_TMP"); alt != "" {
		d, err := os.MkdirTemp(alt, "eg-store-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(d) })
		dir = d
	}
	st, err := Open(context.Background(), Config{
		Driver: string(SQLite),
		DSN:    filepath.Join(dir, "isolated.db"),
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// TestOverviewScopesToUser guards the tenant boundary: a non-admin's dashboard
// must never aggregate another user's traffic.
func TestOverviewScopesToUser(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	for _, r := range []struct{ user string; cost int64 }{
		{"u-alice", 100}, {"u-alice", 200}, {"u-bob", 900},
	} {
		rec := &Request{
			TraceID: "scope-" + r.user, InstanceID: "i", UserID: r.user,
			PublicModel: "m", Kind: "chat", Status: "success",
			CreatedAt: now, CostMicros: r.cost, Currency: "USD", BillingState: "settled",
		}
		if err := st.InsertRequest(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}

	alice, err := st.Overview(ctx, now.Add(-time.Hour), "u-alice")
	if err != nil {
		t.Fatal(err)
	}
	if alice.Requests != 2 || alice.CostMicros != 300 {
		t.Fatalf("alice should see only her own 2 requests / 300 micros, got %+v", alice)
	}

	all, err := st.Overview(ctx, now.Add(-time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	if all.Requests != 3 || all.CostMicros != 1200 {
		t.Fatalf("admin view should aggregate everyone, got %+v", all)
	}

	series, err := st.Series(ctx, now.Add(-time.Hour), true, "u-alice")
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, b := range series {
		total += b.Count
	}
	if total != 2 {
		t.Fatalf("alice's series must contain 2 points total, got %d", total)
	}

	models, _ := st.TopModels(ctx, now.Add(-time.Hour), 5, "u-bob")
	if len(models) != 1 || models[0].Count != 1 {
		t.Fatalf("bob should see one model row, got %+v", models)
	}
}

// TestDashboardAggregates covers the richer dashboard roll-ups: cache ratio,
// retry counts, latency histogram, modality and error-scope breakdowns, and
// the tenant ranking.
func TestDashboardAggregates(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	since := now.Add(-time.Hour)

	rows := []*Request{
		{
			TraceID: "a1", InstanceID: "i", UserID: "u-a", PublicModel: "m1", Kind: "chat",
			Status: "success", ProviderID: "p1", CreatedAt: now, CostMicros: 100,
			InputTokens: 1000, OutputTokens: 200, CachedTokens: 600, CacheWriteTokens: 100,
			ReasoningTokens: 50,
			LatencyMs: 150, TTFBMs: 40, Stream: true, Currency: "USD", BillingState: "settled",
		},
		{
			TraceID: "a2", InstanceID: "i", UserID: "u-a", PublicModel: "m1", Kind: "chat",
			Status: "error", ProviderID: "p1", ErrorScope: "upstream", ErrorCode: "429",
			CreatedAt: now, CostMicros: 0, RetryCount: 2, LatencyMs: 1500,
			Currency: "USD", BillingState: "settled",
		},
		{
			TraceID: "b1", InstanceID: "i", UserID: "u-b", PublicModel: "img", Kind: "image",
			Status: "success", ProviderID: "p2", CreatedAt: now, CostMicros: 4000,
			Images: 2, LatencyMs: 8000, Currency: "USD", BillingState: "settled",
		},
	}
	for _, r := range rows {
		if err := st.InsertRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	agg, err := st.Overview(ctx, since, "")
	if err != nil {
		t.Fatal(err)
	}
	if agg.Requests != 3 || agg.Failed != 1 || agg.CachedToken != 600 ||
		agg.CacheWriteToken != 100 || agg.ReasoningToken != 50 {
		t.Fatalf("summary totals wrong: %+v", agg)
	}
	if agg.StreamRequests != 1 || agg.RetriedRequests != 1 || agg.RetryAttempts != 2 {
		t.Fatalf("stream/retry roll-up wrong: %+v", agg)
	}
	if agg.MaxLatency != 8000 || agg.Images != 2 {
		t.Fatalf("latency/image roll-up wrong: %+v", agg)
	}

	hist, err := st.LatencyHistogram(ctx, since, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != len(LatencyBounds)+1 {
		t.Fatalf("histogram should have one bucket per bound plus the tail, got %d", len(hist))
	}
	// 150ms, 1500ms, 8000ms land in the <200, <3000 and <10000 buckets.
	if hist[0].Count != 1 || hist[3].Count != 1 || hist[4].Count != 1 {
		t.Fatalf("histogram buckets wrong: %+v", hist)
	}

	kinds, err := st.KindBreakdown(ctx, since, "")
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string]int64{}
	for _, k := range kinds {
		byKind[k.Kind] = k.Count
	}
	if byKind["chat"] != 2 || byKind["image"] != 1 {
		t.Fatalf("kind breakdown wrong: %+v", kinds)
	}

	scopes, err := st.ErrorScopes(ctx, since, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(scopes) != 1 || scopes[0].Scope != "upstream" || scopes[0].Count != 1 {
		t.Fatalf("error scopes wrong: %+v", scopes)
	}

	providers, err := st.ProviderUsageSince(ctx, since, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(providers) != 2 {
		t.Fatalf("expected two provider rows, got %+v", providers)
	}

	users, err := st.TopUserUsage(ctx, since, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0].UserID != "u-a" || users[0].Count != 2 {
		t.Fatalf("tenant ranking wrong: %+v", users)
	}

	// The bucket breakdown carries the same subsets as the summary, so the
	// dashboard's per-bucket chart and totals agree.
	series, err := st.Series(ctx, since, true, "")
	if err != nil {
		t.Fatal(err)
	}
	var cached, cacheWrite, reasoning, in, out int64
	for _, b := range series {
		in += b.InputTokens
		out += b.OutputTokens
		cached += b.CachedTokens
		cacheWrite += b.CacheWriteTokens
		reasoning += b.ReasoningTokens
	}
	if in != 1000 || out != 200 || cached != 600 || cacheWrite != 100 || reasoning != 50 {
		t.Fatalf("series token breakdown wrong: in=%d out=%d cached=%d write=%d reasoning=%d",
			in, out, cached, cacheWrite, reasoning)
	}

	// A user scope must narrow every roll-up.
	mine, err := st.KindBreakdown(ctx, since, "u-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 1 || mine[0].Kind != "image" {
		t.Fatalf("kind breakdown ignored the user scope: %+v", mine)
	}
}

// TestActivityAndFlows checks the two newer dashboard roll-ups: the weekday×hour
// heatmap and the user→model→provider flows.
func TestActivityAndFlows(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	// A fixed UTC instant: Wednesday 2026-01-07 14:xx UTC.
	at := time.Date(2026, 1, 7, 14, 30, 0, 0, time.UTC)
	rows := []*Request{
		{
			TraceID: "h1", InstanceID: "i", UserID: "u-a", PublicModel: "m1",
			Kind: "chat", ProviderID: "p1", Status: "success",
			CreatedAt: at, CostMicros: 100, InputTokens: 10, OutputTokens: 2,
			Currency: "USD", BillingState: "settled",
		},
		{
			TraceID: "h2", InstanceID: "i", UserID: "u-a", PublicModel: "m1",
			Kind: "chat", ProviderID: "p1", Status: "error",
			CreatedAt: at.Add(5 * time.Minute), CostMicros: 50,
			Currency: "USD", BillingState: "settled",
		},
		{
			TraceID: "h3", InstanceID: "i", UserID: "u-b", PublicModel: "m2",
			Kind: "chat", ProviderID: "p2", Status: "success",
			CreatedAt: at, CostMicros: 400, InputTokens: 30, OutputTokens: 8,
			Currency: "USD", BillingState: "settled",
		},
	}
	for _, r := range rows {
		if err := st.InsertRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	heat, err := st.ActivityHeatmap(ctx, at.Add(-30*24*time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	var wed14, total int64
	for _, c := range heat {
		total += c.Count
		if c.Weekday == int(time.Wednesday) && c.Hour == 14 {
			wed14 += c.Count
			if c.CostMicros != 550 || c.Errors != 1 {
				t.Fatalf("heatmap cell totals wrong: %+v", c)
			}
		}
	}
	if total != 3 || wed14 != 3 {
		t.Fatalf("heatmap grouping wrong: total=%d wed14=%d cells=%+v", total, wed14, heat)
	}
	// A user scope must narrow the heatmap too.
	heatA, _ := st.ActivityHeatmap(ctx, at.Add(-30*24*time.Hour), "u-a")
	var countA int64
	for _, c := range heatA {
		countA += c.Count
	}
	if countA != 2 {
		t.Fatalf("scoped heatmap should count 2, got %d", countA)
	}

	flows, err := st.Flows(ctx, at.Add(-time.Hour), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(flows) != 2 {
		t.Fatalf("expected 2 flow rows, got %+v", flows)
	}
	// Ordered by request count descending: u-a/m1/p1 (2) first.
	if flows[0].UserID != "u-a" || flows[0].PublicModel != "m1" ||
		flows[0].ProviderID != "p1" || flows[0].Count != 2 {
		t.Fatalf("top flow row wrong: %+v", flows[0])
	}
	if flows[1].UserID != "u-b" || flows[1].InputTokens != 30 || flows[1].OutputTokens != 8 {
		t.Fatalf("second flow row wrong: %+v", flows[1])
	}
	// A user scope narrows flows as well.
	flowsB, _ := st.Flows(ctx, at.Add(-time.Hour), "u-b", 10)
	if len(flowsB) != 1 || flowsB[0].UserID != "u-b" {
		t.Fatalf("scoped flows wrong: %+v", flowsB)
	}
}

// TestRequestsPageScopesToUser covers the list endpoint path.
func TestRequestsPageScopesToUser(t *testing.T) {
	st := freshStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		rec := &Request{
			TraceID: "p-scope", InstanceID: "i", UserID: "u-carol",
			PublicModel: "m", Kind: "chat", Status: "success",
			CreatedAt: now, Currency: "USD", BillingState: "settled",
		}
		if err := st.InsertRequest(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	page, err := st.ListRequestsPage(ctx, RequestFilter{UserID: "u-carol", Page: 1, PageSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 {
		t.Fatalf("carol should see her 3 rows, got %d", page.Total)
	}
	other, _ := st.ListRequestsPage(ctx, RequestFilter{UserID: "u-nobody", Page: 1, PageSize: 50})
	if other.Total != 0 {
		t.Fatalf("an unrelated user must see nothing, got %d", other.Total)
	}
}

func TestOpenDerivesDialectFromDriver(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Config{
		Driver: string(SQLite), DSN: filepath.Join(t.TempDir(), "dialect.db"),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if st.Dialect != SQLite {
		t.Fatalf("Dialect = %q, want %q", st.Dialect, SQLite)
	}
	if got := st.DB.Dialector.Name(); got != string(SQLite) {
		t.Fatalf("driver name = %q, want %q", got, SQLite)
	}
}

func TestOpenRejectsUnknownDriver(t *testing.T) {
	_, err := Open(context.Background(), Config{Driver: "oracle", DSN: "x"})
	if err == nil {
		t.Fatal("expected error for unsupported driver")
	}
	if !strings.Contains(err.Error(), "unsupported driver") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestOpenRejectsMissingDriverWithDSN(t *testing.T) {
	_, err := Open(context.Background(), Config{DSN: "data/x.db"})
	if err == nil {
		t.Fatal("expected error when driver is empty but DSN is set")
	}
}

func TestOpenRejectsURLDSNForSQLite(t *testing.T) {
	_, err := Open(context.Background(), Config{Driver: string(SQLite), DSN: "postgres://u:p@db/x"})
	if err == nil {
		t.Fatal("expected error for a URL DSN with driver=sqlite")
	}
	if !strings.Contains(err.Error(), "DSN is a URL") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestOpenDefaultsToSQLite(t *testing.T) {
	// Empty Config picks the default SQLite file; it must not fail on a
	// driver-required check.
	ctx := context.Background()
	dir := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	st, err := Open(ctx, Config{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if st.Dialect != SQLite {
		t.Fatalf("Dialect = %q, want sqlite", st.Dialect)
	}
	if _, err := os.Stat(DefaultSQLiteDSN); err != nil {
		t.Fatalf("default sqlite file not created: %v", err)
	}
}

func TestHasMySQLParam(t *testing.T) {
	cases := []struct {
		dsn, param string
		want       bool
	}{
		{"u:p@tcp(h:3306)/db", "parseTime", false},
		{"u:p@tcp(h:3306)/db?charset=utf8mb4", "parseTime", false},
		{"u:p@tcp(h:3306)/db?charset=utf8mb4&parseTime=true", "parseTime", true},
		// The driver matches names case-sensitively: "parsetime" is not
		// parseTime, so the default must still be appended.
		{"u:p@tcp(h:3306)/db?parsetime=true", "parseTime", false},
		{"u:p@tcp(h:3306)/db?loc=UTC", "loc", true},
		{"u:p@tcp(h:3306)/db?charset=utf8mb4&loc=Asia%2FShanghai", "loc", true},
	}
	for _, c := range cases {
		if got := hasMySQLParam(c.dsn, c.param); got != c.want {
			t.Errorf("hasMySQLParam(%q, %q) = %v, want %v", c.dsn, c.param, got, c.want)
		}
	}
}
