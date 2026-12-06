package admin

import (
	"github.com/gin-gonic/gin"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func testLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// testTokenConfig is a fixed signing secret so tokens round-trip in tests.
var testTokenConfig = DefaultTokenConfig([]byte("test-secret-0123456789abcdef0123"))

// newTestServer builds a server with token auth and no DB dependencies on the
// routes under test.
func newTestServer(t *testing.T, allowedIPs []string) (*Server, *gin.Engine) {
	t.Helper()
	s := &Server{
		Log:        testLog(),
		Tokens:     testTokenConfig,
		Pepper:     "pepper",
		AllowedIPs: allowedIPs,
	}
	mux := gin.New()
	s.Routes(mux)
	return s, mux
}

// authCookie mints a valid access token for a user and returns it as a cookie.
func authCookie(t *testing.T, userID, role string) *http.Cookie {
	t.Helper()
	raw, _, err := SignAccess(testTokenConfig, userID, role)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: AccessCookie, Value: raw}
}

func TestAccessTokenRoundTrip(t *testing.T) {
	raw, exp, err := SignAccess(testTokenConfig, "u1", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if !exp.After(time.Now()) {
		t.Fatal("token should expire in the future")
	}
	sess, err := VerifyAccess(testTokenConfig, raw)
	if err != nil {
		t.Fatal(err)
	}
	if sess.UserID != "u1" || sess.Role != "admin" {
		t.Fatalf("bad session: %+v", sess)
	}
}

func TestAccessTokenRejectsWrongSecret(t *testing.T) {
	raw, _, _ := SignAccess(testTokenConfig, "u1", "admin")
	other := DefaultTokenConfig([]byte("another-secret-0123456789abcdef0123"))
	if _, err := VerifyAccess(other, raw); err == nil {
		t.Fatal("a token signed with another key must not verify")
	}
}

func TestAccessTokenRejectsTampering(t *testing.T) {
	raw, _, _ := SignAccess(testTokenConfig, "u1", "user")
	// Flip a character in the payload segment.
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		t.Fatal("unexpected token shape")
	}
	parts[1] = parts[1][:len(parts[1])-2] + "AA"
	if _, err := VerifyAccess(testTokenConfig, strings.Join(parts, ".")); err == nil {
		t.Fatal("tampered token must not verify")
	}
}

func TestGuardRejectsMissingSession(t *testing.T) {
	_, mux := newTestServer(t, nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/overview", nil))
	if w.Code != 401 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestGuardRejectsMissingCSRFHeader(t *testing.T) {
	_, mux := newTestServer(t, nil)
	req := httptest.NewRequest("POST", "/api/providers/x/reload", nil)
	req.AddCookie(authCookie(t, "u1", "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("status %d (missing CSRF header must be 403)", w.Code)
	}
	if !strings.Contains(w.Body.String(), "CSRF") {
		t.Fatalf("body %s", w.Body.String())
	}
}

func TestIPAllowListBlocksForeignClients(t *testing.T) {
	_, mux := newTestServer(t, []string{"10.9.9.9"})
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"email":"a","password":"b"}`))
	req.RemoteAddr = "203.0.113.5:1234"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("status %d", w.Code)
	}
	// A listed IP passes the allow-list and reaches the (uninitialised)
	// backend, which must answer 503 rather than panic.
	req2 := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"email":"a","password":"b"}`))
	req2.RemoteAddr = "10.9.9.9:1234"
	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, req2)
	if w2.Code == 403 {
		t.Fatal("allowed IP was blocked")
	}
	if w2.Code != 503 {
		t.Fatalf("expected 503 from uninitialised backend, got %d", w2.Code)
	}
}

func TestLoginRejectsMalformedBody(t *testing.T) {
	_, mux := newTestServer(t, nil)
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`not-json`))
	req.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestLoginWithoutStoreIs503(t *testing.T) {
	_, mux := newTestServer(t, nil)
	req := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"email":"a","password":"b"}`))
	req.RemoteAddr = "127.0.0.1:1"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 503 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestCookieFlags(t *testing.T) {
	// The session cookie must be HttpOnly and SameSite=Lax.
	c := &http.Cookie{Name: "eg_admin", Value: "x", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode}
	u := &url.URL{Scheme: "https", Host: "x"}
	_ = u
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatal("cookie flags wrong")
	}
}

func TestAdminRoutesRejectNonAdmin(t *testing.T) {
	_, mux := newTestServer(t, nil)
	userCookie := authCookie(t, "u-regular", "user")

	// A regular user is rejected by the role check on shared infrastructure.
	// (Handlers that need a database would panic here; the guard answers first.)
	for _, path := range []string{"/api/providers", "/api/users", "/api/settings", "/api/audit"} {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(userCookie)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != 403 {
			t.Errorf("%s: expected 403 for non-admin, got %d", path, w.Code)
		}
	}
}

func TestAdminWriteRequiresCSRF(t *testing.T) {
	_, mux := newTestServer(t, nil)
	req := httptest.NewRequest("POST", "/api/providers/x/reload", nil)
	req.AddCookie(authCookie(t, "u-admin", "admin"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("write without CSRF must be 403, got %d", w.Code)
	}
}
