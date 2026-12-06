package config

import (
	"os"
	"testing"
)

func TestNormalizeDSN(t *testing.T) {
	cases := []struct{ driver, in, want string }{
		{"postgres", "postgresql+asyncpg://postgres:123456@localhost:15432/easy_gateway", "postgres://postgres:123456@localhost:15432/easy_gateway"},
		{"postgres", "postgresql+psycopg://u:p@db:5432/x", "postgres://u:p@db:5432/x"},
		{"postgres", "postgres://u:p@db:5432/x?sslmode=disable", "postgres://u:p@db:5432/x?sslmode=disable"},
		{"postgres", "postgresql://u:p@db/x", "postgres://u:p@db/x"},
		{"postgres", "host=localhost user=postgres", "host=localhost user=postgres"},
		{"postgres", "", ""},
		// Other drivers are passed through verbatim, even with a URL scheme.
		{"mysql", "mysql://u:p@db/x", "mysql://u:p@db/x"},
		{"mysql", "root:123456@tcp(127.0.0.1:3306)/db?parseTime=true", "root:123456@tcp(127.0.0.1:3306)/db?parseTime=true"},
		{"sqlite", "data/gateway.db", "data/gateway.db"},
		{"", "postgresql://u:p@db/x", "postgresql://u:p@db/x"},
	}
	for _, c := range cases {
		if got := NormalizeDSN(c.driver, c.in); got != c.want {
			t.Errorf("NormalizeDSN(%q, %q) = %q, want %q", c.driver, c.in, got, c.want)
		}
	}
}

func TestValidDriver(t *testing.T) {
	for _, d := range []string{"sqlite", "postgres", "mysql", " MySQL ", "POSTGRES"} {
		if !ValidDriver(d) {
			t.Errorf("ValidDriver(%q) = false", d)
		}
	}
	for _, d := range []string{"", "pg", "postgresql", "mssql"} {
		if ValidDriver(d) {
			t.Errorf("ValidDriver(%q) = true", d)
		}
	}
}

func TestValidateRejectsURLDSNForSQLite(t *testing.T) {
	c := Default()
	c.DBDriver = "sqlite"
	c.MasterKey = make([]byte, 32)
	for _, dsn := range []string{
		"postgres://u:p@db/x",
		"mysql://u:p@db/x",
		"postgresql+asyncpg://u:p@db/x",
	} {
		c.DBDSN = dsn
		if err := c.Validate(); err == nil {
			t.Errorf("Validate accepted a URL DSN with driver=sqlite: %q", dsn)
		}
	}
	for _, dsn := range []string{"", "data/gateway.db", "sqlite://data/gateway.db", ":memory:"} {
		c.DBDSN = dsn
		if err := c.Validate(); err != nil {
			t.Errorf("Validate rejected a file-path DSN %q: %v", dsn, err)
		}
	}
}

func TestDATABASE_URLIsReadAndNormalized(t *testing.T) {
	t.Setenv("EG_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("EG_DB_DRIVER", "postgres")
	t.Setenv("DATABASE_URL", "postgresql+asyncpg://postgres:123456@localhost:15432/easy_gateway")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := "postgres://postgres:123456@localhost:15432/easy_gateway"
	if c.DBDSN != want {
		t.Fatalf("DBDSN = %q, want %q", c.DBDSN, want)
	}
}

func TestDATABASE_URLRequiresDriver(t *testing.T) {
	t.Setenv("EG_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("DATABASE_URL", "postgres://u:p@db/x")
	if _, err := Load(); err == nil {
		t.Fatal("expected validation failure without EG_DB_DRIVER")
	}
}

func TestEGDBDSNBeatsDATABASEURL(t *testing.T) {
	t.Setenv("EG_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("EG_DB_DRIVER", "postgres")
	t.Setenv("EG_DB_DSN", "postgres://explicit@db/x")
	t.Setenv("DATABASE_URL", "postgresql+asyncpg://other@db/y")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DBDSN != "postgres://explicit@db/x" {
		t.Fatalf("EG_DB_DSN must win, got %q", c.DBDSN)
	}
}

func TestEnvFileIsLoaded(t *testing.T) {
	dir := t.TempDir()
	p := writeEnv(t, dir, ".env", "EG_ENV_FILE_MARKER=from-dotenv\n")
	t.Setenv("EG_ENV_FILE", p)
	t.Setenv("EG_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("EG_DB_DRIVER", "postgres")
	t.Setenv("DATABASE_URL", "postgres://u:p@db/x")
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	// The marker was set in-process, proving the file was read before config.
	if v := os.Getenv("EG_ENV_FILE_MARKER"); v != "from-dotenv" {
		t.Fatalf("marker = %q", v)
	}
}
