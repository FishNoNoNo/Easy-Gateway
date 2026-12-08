package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

// TestRenameSecondsToDurationUpgrade applies the schema up to 0004, writes a row
// with a non-zero seconds value, then upgrades to the latest and checks the
// value moved to `duration` instead of being dropped.
func TestRenameSecondsToDurationUpgrade(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "upgrade.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	goose.SetBaseFS(sqliteMigrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// Stop before the rename migration.
	if err := goose.UpToContext(ctx, db, "migrations/sqlite", 4); err != nil {
		t.Fatalf("apply to 0004: %v", err)
	}

	if _, err := db.ExecContext(ctx,
		`INSERT INTO requests (trace_id, instance_id, user_id, status, public_model, kind, created_at, seconds)
		 VALUES ('t1', 'i1', 'u1', 'success', 'm1', 'video', CURRENT_TIMESTAMP, 12.5)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO async_jobs (id, request_id, request_created, provider_id, model_id,
		   provider_key_id, job_id, status, seconds, next_poll_at, created_at)
		 VALUES ('j1', 1, CURRENT_TIMESTAMP, 'p1', 'm1', 'k1', 'up1', 'completed', 8, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}

	// Upgrade the rest of the way.
	if err := goose.UpContext(ctx, db, "migrations/sqlite"); err != nil {
		t.Fatalf("upgrade to latest: %v", err)
	}

	var reqDuration float64
	if err := db.QueryRowContext(ctx, `SELECT duration FROM requests WHERE trace_id='t1'`).Scan(&reqDuration); err != nil {
		t.Fatalf("requests.duration: %v", err)
	}
	if reqDuration != 12.5 {
		t.Fatalf("requests.duration = %v, want 12.5", reqDuration)
	}
	var jobDuration float64
	if err := db.QueryRowContext(ctx, `SELECT duration FROM async_jobs WHERE id='j1'`).Scan(&jobDuration); err != nil {
		t.Fatalf("async_jobs.duration: %v", err)
	}
	if jobDuration != 8 {
		t.Fatalf("async_jobs.duration = %v, want 8", jobDuration)
	}
}

// TestRenameSecondsToDurationDown rolls the rename back and checks the data
// survives in the other direction.
func TestRenameSecondsToDurationDown(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "down.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	goose.SetBaseFS(sqliteMigrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := goose.UpContext(ctx, db, "migrations/sqlite"); err != nil {
		t.Fatalf("apply all: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO requests (trace_id, instance_id, user_id, status, public_model, kind, created_at, duration)
		 VALUES ('t2', 'i1', 'u1', 'success', 'm1', 'video', CURRENT_TIMESTAMP, 3.25)`); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownToContext(ctx, db, "migrations/sqlite", 4); err != nil {
		t.Fatalf("down to 0004: %v", err)
	}
	var seconds float64
	if err := db.QueryRowContext(ctx, `SELECT seconds FROM requests WHERE trace_id='t2'`).Scan(&seconds); err != nil {
		t.Fatalf("requests.seconds after down: %v", err)
	}
	if seconds != 3.25 {
		t.Fatalf("requests.seconds = %v, want 3.25", seconds)
	}
}
