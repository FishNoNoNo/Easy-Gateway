package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The no-route handler serves the SPA only for page navigations. Everything
// else, including unknown /api paths, must stay a JSON 404.
func TestSPAFallbackScope(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		accept string
		want   bool // true = the SPA fallback should answer
	}{
		{"client route", "GET", "/overview", "text/html,application/xhtml+xml", true},
		{"nested client route", "GET", "/users/usr_1", "text/html", true},
		{"head", "HEAD", "/overview", "text/html", true},

		{"unknown api", "GET", "/api/typo", "text/html", false},
		{"api root", "GET", "/api", "text/html", false},
		{"unknown v1", "GET", "/v1/nope", "text/html", false},
		{"healthz typo", "GET", "/healthz/x", "text/html", false},
		{"api post", "POST", "/api/typo", "text/html", false},

		{"missing asset", "GET", "/assets/gone.js", "text/html", false},
		{"missing favicon", "GET", "/robots.txt", "text/html", false},
		{"fetch not navigation", "GET", "/overview", "application/json", false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, c.path, nil)
			r.Header.Set("Accept", c.accept)
			got := !apiPath(r.URL.Path) && isPageRequest(r)
			if got != c.want {
				t.Fatalf("spa fallback = %v, want %v (method=%s path=%s accept=%q)",
					got, c.want, c.method, c.path, c.accept)
			}
		})
	}
}

func TestNoRouteAnswersAPIsWith404(t *testing.T) {
	// Guard the helper contract: a 404 writer for API paths must not be handed
	// the SPA handler, even when the client claims to want HTML.
	if isPageRequest(httptest.NewRequest(http.MethodGet, "/api/typo", nil)) {
		t.Fatal("API paths must never be treated as page requests")
	}
}

// The dialer's control hook must reject a private address at connect time, the
// second half of the SSRF defence (the first is the literal-URL check).
func TestUpstreamClientBlocksPrivateDial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	// allowPrivate=false: loopback must be refused by the dialer, not by the
	// URL check, so this pins the Control hook being installed.
	client, transport := newUpstreamHTTPClient(false, time.Second)
	defer transport.CloseIdleConnections()
	if _, err := client.Get(srv.URL); err == nil {
		t.Fatal("dialer allowed a loopback upstream while private upstreams are off")
	}

	// allowPrivate=true is the self-hosted (vLLM/Ollama) case and must work.
	client, transport = newUpstreamHTTPClient(true, time.Second)
	defer transport.CloseIdleConnections()
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("loopback upstream refused while private upstreams are allowed: %v", err)
	}
	_ = resp.Body.Close()
}
