package config

import "testing"

func TestNotifyChoice(t *testing.T) {
	cases := []struct {
		name     string
		backend  string
		redisURL string
		dbDriver string
		dbDSN    string
		want     string
	}{
		{name: "auto with redis wins", backend: "auto", redisURL: "redis://x", dbDriver: "postgres", dbDSN: "postgres://x", want: "redis"},
		{name: "auto with postgres", backend: "auto", dbDriver: "postgres", dbDSN: "postgres://x", want: "postgres"},
		{name: "auto with sqlite polls", backend: "auto", dbDriver: "sqlite", dbDSN: "data/x.db", want: "poll"},
		{name: "auto with nothing polls", backend: "auto", want: "poll"},
		{name: "empty backend is auto", backend: "", redisURL: "redis://x", want: "redis"},
		{name: "explicit off", backend: "off", redisURL: "redis://x", want: "off"},
		{name: "explicit poll ignores redis", backend: "poll", redisURL: "redis://x", want: "poll"},
		{name: "explicit redis", backend: "redis", redisURL: "redis://x", dbDriver: "sqlite", want: "redis"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Default()
			c.NotifyBackend = tc.backend
			c.RedisURL = tc.redisURL
			c.DBDriver = tc.dbDriver
			c.DBDSN = tc.dbDSN
			if got := c.NotifyChoice(); got != tc.want {
				t.Fatalf("NotifyChoice() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidateNotifyBackend(t *testing.T) {
	base := func() Config {
		c := Default()
		c.MasterKey = make([]byte, 32)
		return c
	}

	c := base()
	c.NotifyBackend = "kafka"
	if err := c.Validate(); err == nil {
		t.Fatal("unknown backend must be rejected")
	}

	c = base()
	c.NotifyBackend = "redis"
	if err := c.Validate(); err == nil {
		t.Fatal("redis backend without EG_REDIS_URL must be rejected")
	}

	c = base()
	c.NotifyBackend = "postgres"
	c.DBDriver = "sqlite"
	if err := c.Validate(); err == nil {
		t.Fatal("postgres backend with a non-postgres database must be rejected")
	}

	c = base()
	c.NotifyBackend = "auto"
	if err := c.Validate(); err != nil {
		t.Fatalf("auto is always valid: %v", err)
	}
}
