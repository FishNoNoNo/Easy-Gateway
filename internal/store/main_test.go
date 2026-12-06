package store

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// testStore is one database shared by the package tests.
//
// Tests run against SQLite by default so no server is required. Set
// EG_TEST_DRIVER and EG_TEST_DSN to exercise PostgreSQL or MySQL instead, e.g.
//
//	EG_TEST_DRIVER=postgres EG_TEST_DSN='postgres://u:p@localhost:5432/egw_test?sslmode=disable' go test ./internal/store
var testStore *Store

func TestMain(m *testing.M) {
	driver := os.Getenv("EG_TEST_DRIVER")
	dsn := os.Getenv("EG_TEST_DSN")
	cleanup := func() {}
	if dsn == "" {
		driver = string(SQLite)
		dir, err := os.MkdirTemp("", "egw-store-*")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		dsn = filepath.Join(dir, "test.db")
		cleanup = func() { _ = os.RemoveAll(dir) }
	}
	ctx := context.Background()
	st, err := Open(ctx, Config{Driver: driver, DSN: dsn, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		fmt.Fprintln(os.Stderr, "open store:", err)
		os.Exit(1)
	}
	testStore = st
	code := m.Run()
	st.Close()
	cleanup()
	os.Exit(code)
}

func requireStore(t *testing.T) *Store {
	t.Helper()
	if testStore == nil {
		t.Skip("no database")
	}
	return testStore
}
