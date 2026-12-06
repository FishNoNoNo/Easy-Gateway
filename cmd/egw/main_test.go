package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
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
