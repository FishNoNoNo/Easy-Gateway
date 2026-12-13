package config

import (
	"os"
	"testing"
	"time"
)

func TestPoolSizeClamp(t *testing.T) {
	cases := map[int]int{1: 4, 2: 8, 8: 32, 16: 64, 64: 64}
	for procs, want := range cases {
		if got := PoolSize(procs); got != want {
			t.Errorf("PoolSize(%d)=%d want %d", procs, got, want)
		}
	}
}

func TestLoadDefaultsAndValidate(t *testing.T) {
	t.Setenv("EG_DB_DRIVER", "postgres")
	t.Setenv("EG_DB_DSN", "postgres://localhost/x")
	t.Setenv("EG_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxAttempts != 3 || c.JobWorkers != 8 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if len(c.MasterKey) != 32 {
		t.Fatalf("master key len %d", len(c.MasterKey))
	}
	// The stream bounds are configurable; the streaming fix depends on both
	// being plumbed from the environment.
	if c.StreamIdle != 120*time.Second || c.HeartbeatInterval != 15*time.Second {
		t.Fatalf("stream defaults: idle=%v heartbeat=%v", c.StreamIdle, c.HeartbeatInterval)
	}
}

func TestLoadStreamTimeouts(t *testing.T) {
	t.Setenv("EG_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("EG_STREAM_IDLE_TIMEOUT_MS", "45000")
	t.Setenv("EG_HEARTBEAT_INTERVAL_MS", "5000")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.StreamIdle != 45*time.Second || c.HeartbeatInterval != 5*time.Second {
		t.Fatalf("idle=%v heartbeat=%v", c.StreamIdle, c.HeartbeatInterval)
	}
}

func TestLoadRejectsMissingMasterKey(t *testing.T) {
	os.Unsetenv("EG_MASTER_KEY")
	// If a master.key happens to exist in the working dir, skip.
	if _, err := os.Stat("master.key"); err == nil {
		t.Skip("master.key present")
	}
	if _, err := Load(); err == nil {
		t.Fatal("expected validation failure")
	}
}

func TestValidateBadLogLevel(t *testing.T) {
	c := Default()
	c.DBDriver = "postgres"
	c.DBDSN = "postgres://x"
	c.MasterKey = make([]byte, 32)
	c.LogLevel = "verbose"
	if err := c.Validate(); err == nil {
		t.Fatal("expected error")
	}
}
