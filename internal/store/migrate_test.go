package store

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
	"gorm.io/gorm"
)

// TestMigrationsMatchModels is the guard against schema drift.
//
// It applies the migration files to a fresh SQLite database, then compares the
// resulting tables and columns with what GORM's AutoMigrate would create from
// the Go models. Any model field added without a matching migration fails here
// rather than at deploy time.
func TestMigrationsMatchModels(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "migrated.db")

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
	if err := goose.UpContext(context.Background(), db, "migrations/sqlite"); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	// Second database, built purely from the Go models.
	modelPath := filepath.Join(dir, "automigrated.db")
	st, err := Open(context.Background(), Config{Driver: string(SQLite), DSN: modelPath, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	migrated := inspectSchema(t, db)
	fromModels := inspectTableMap(t, st)

	// Compare only tables that the models know about; migration bookkeeping
	// tables (goose_db_version) are expected to be extra.
	var missingTables, missingCols []string
	for table, modelCols := range fromModels {
		gotCols, ok := migrated[table]
		if !ok {
			missingTables = append(missingTables, table)
			continue
		}
		got := toSet(gotCols)
		for _, c := range modelCols {
			if !got[c] {
				missingCols = append(missingCols, table+"."+c)
			}
		}
	}
	sort.Strings(missingTables)
	sort.Strings(missingCols)
	if len(missingTables) > 0 {
		t.Errorf("migration is missing tables: %v", missingTables)
	}
	if len(missingCols) > 0 {
		t.Errorf("migration is missing columns: %v", missingCols)
	}
}

// inspectSchema returns table -> column names for a raw database/sql handle.
func inspectSchema(t *testing.T, db *sql.DB) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()

	for _, table := range tables {
		cols, err := db.Query("SELECT name FROM pragma_table_info(?)", table)
		if err != nil {
			t.Fatal(err)
		}
		for cols.Next() {
			var c string
			if err := cols.Scan(&c); err != nil {
				t.Fatal(err)
			}
			out[table] = append(out[table], c)
		}
		cols.Close()
	}
	return out
}

// inspectTableMap returns table -> column names as declared by the Go models.
// It parses the struct tags directly so a field added to a model without a
// matching migration is caught here, before any database is touched.
func inspectTableMap(t *testing.T, st *Store) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, m := range allModels() {
		stmt := &gorm.Statement{DB: st.DB}
		if err := stmt.Parse(m); err != nil {
			t.Fatalf("%T: %v", m, err)
		}
		cols := make([]string, 0, len(stmt.Schema.Fields))
		for _, f := range stmt.Schema.Fields {
			cols = append(cols, f.DBName)
		}
		out[stmt.Schema.Table] = cols
	}
	return out
}

// toSet converts a slice to a set.
func toSet(list []string) map[string]bool {
	m := make(map[string]bool, len(list))
	for _, v := range list {
		m[strings.ToLower(v)] = true
	}
	return m
}
