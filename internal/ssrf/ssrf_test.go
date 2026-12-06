package ssrf

import "testing"

func TestCheckURL(t *testing.T) {
	cases := []struct {
		url     string
		blocked bool
	}{
		{"https://api.openai.com/v1", false},
		{"http://127.0.0.1:4327/x", true},
		{"http://localhost/x", true},
		{"http://10.0.0.1/x", true},
		{"http://192.168.1.1/x", true},
		{"http://169.254.169.254/latest/meta-data", true},
		{"ftp://example.com/x", true},
		{"https://[::1]/x", true},
	}
	for _, c := range cases {
		err := CheckURL(c.url, false)
		if c.blocked && err == nil {
			t.Errorf("%s should be blocked", c.url)
		}
		if !c.blocked && err != nil {
			t.Errorf("%s should pass: %v", c.url, err)
		}
	}
}

func TestCheckURLAllowsPrivateWhenConfigured(t *testing.T) {
	if err := CheckURL("http://127.0.0.1/x", true); err != nil {
		t.Fatalf("allowPrivate should permit loopback: %v", err)
	}
}

func TestControlRejectsPrivateIP(t *testing.T) {
	c := Control(false)
	if err := c("tcp", "10.1.2.3:443", nil); err == nil {
		t.Fatal("private dial must be blocked")
	}
	if err := c("tcp", "93.184.216.34:443", nil); err != nil {
		t.Fatalf("public dial blocked: %v", err)
	}
}
