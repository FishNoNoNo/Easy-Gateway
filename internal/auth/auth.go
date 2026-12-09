// Package auth applies declarative authentication to upstream requests,
// including OAuth2 client-credentials and GCP service-account tokens. Go fetches
// and caches them; JS sees a token only when the adapter sets exposeSecret.
package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/easy-gateway/easy-gateway/internal/provider"
	"github.com/easy-gateway/easy-gateway/internal/secure"
	"github.com/easy-gateway/easy-gateway/internal/store"
)

// Applier injects auth material into an outbound request.
type Applier struct {
	store *store.Store
	box   *secure.Box
	http  *http.Client
	log   Logger

	mu    sync.Mutex
	locks map[string]*sync.Mutex // per-key single-flight for token refresh
}

// Logger is the minimal logging surface.
type Logger interface {
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

// New creates an Applier.
func New(st *store.Store, box *secure.Box, hc *http.Client, log Logger) *Applier {
	if hc == nil {
		hc = http.DefaultClient
	}
	if log == nil {
		log = nopLogger{}
	}
	return &Applier{store: st, box: box, http: hc, log: log, locks: map[string]*sync.Mutex{}}
}

type nopLogger struct{}

func (nopLogger) Warn(string, ...any)  {}
func (nopLogger) Error(string, ...any) {}

// Request is the mutable outbound request.
type Request struct {
	URL     string
	Headers map[string]string
	Query   map[string]string
}

// KeyMaterial is what the applier needs from the selected key.
type KeyMaterial struct {
	ID     string
	Secret string
	Config map[string]any
}

// Apply injects authentication described by spec.Auth.
func (a *Applier) Apply(ctx context.Context, spec *provider.Spec, km KeyMaterial, req *Request) error {
	if spec.Auth == nil || spec.Auth.Type == "none" {
		return nil
	}
	switch spec.Auth.Type {
	case "bearer":
		req.Headers["Authorization"] = "Bearer " + km.Secret
	case "header":
		name := spec.Auth.Header
		if name == "" {
			name = "Authorization"
		}
		tmpl := spec.Auth.Template
		if tmpl == "" {
			tmpl = "{{key}}"
		}
		req.Headers[name] = renderTemplate(tmpl, km.Secret, "")
	case "query":
		name := spec.Auth.Name
		if name == "" {
			return fmt.Errorf("auth.query.name is required")
		}
		tmpl := spec.Auth.Template
		if tmpl == "" {
			tmpl = "{{key}}"
		}
		req.Query[name] = renderTemplate(tmpl, km.Secret, "")
	case "basic":
		user := spec.Auth.User
		if user == "" {
			user = "user"
		}
		req.Headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+km.Secret))
	case "oauth2_client_credentials":
		token, err := a.oauthToken(ctx, spec.Auth, km)
		if err != nil {
			return err
		}
		applyToken(req, spec.Auth, token)
	case "gcp_service_account":
		token, err := a.gcpToken(ctx, spec.Auth, km)
		if err != nil {
			return err
		}
		applyToken(req, spec.Auth, token)
	case "aws_sigv4":
		// Signed by the adapter in beforeRequestUpstream via host primitives.
		return nil
	default:
		return fmt.Errorf("unsupported auth type %q", spec.Auth.Type)
	}
	return nil
}

func applyToken(req *Request, spec *provider.AuthSpec, token string) {
	name := spec.Header
	if name == "" {
		name = "Authorization"
	}
	tmpl := spec.Template
	if tmpl == "" {
		tmpl = "Bearer {{token}}"
	}
	req.Headers[name] = renderTemplate(tmpl, "", token)
}

func renderTemplate(tmpl, key, token string) string {
	out := strings.ReplaceAll(tmpl, "{{key}}", key)
	return strings.ReplaceAll(out, "{{token}}", token)
}

// keyLock returns a per-key mutex so token refresh is single-flight.
func (a *Applier) keyLock(keyID string) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()
	m, ok := a.locks[keyID]
	if !ok {
		m = &sync.Mutex{}
		a.locks[keyID] = m
	}
	return m
}

func (a *Applier) oauthToken(ctx context.Context, spec *provider.AuthSpec, km KeyMaterial) (string, error) {
	if tok, ok := a.cachedToken(ctx, km.ID); ok {
		return tok, nil
	}
	lock := a.keyLock(km.ID)
	lock.Lock()
	defer lock.Unlock()
	// Double-check after taking the lock.
	if tok, ok := a.cachedToken(ctx, km.ID); ok {
		return tok, nil
	}

	clientID := strConfig(km.Config, "client_id", "clientId")
	clientSecret := strConfig(km.Config, "client_secret", "clientSecret")
	if clientID == "" || clientSecret == "" {
		return "", fmt.Errorf("oauth2 key %s: client_id/client_secret missing in key config", km.ID)
	}
	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	if spec.Scope != "" {
		form.Set("scope", spec.Scope)
	}
	if spec.Audience != "" {
		form.Set("audience", spec.Audience)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, spec.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(clientID, clientSecret)

	resp, err := a.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("oauth2 token request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("oauth2 token endpoint returned %d: %s", resp.StatusCode, truncate(string(body), 200))
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Scope       string `json:"scope"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", fmt.Errorf("oauth2 token response: %w", err)
	}
	if tr.AccessToken == "" {
		return "", fmt.Errorf("oauth2 token response missing access_token")
	}
	exp := time.Now().Add(time.Duration(orInt(tr.ExpiresIn, 3600)) * time.Second)
	a.cacheToken(ctx, km.ID, tr.AccessToken, exp, tr.Scope)
	return tr.AccessToken, nil
}

func (a *Applier) gcpToken(ctx context.Context, spec *provider.AuthSpec, km KeyMaterial) (string, error) {
	if tok, ok := a.cachedToken(ctx, km.ID); ok {
		return tok, nil
	}
	lock := a.keyLock(km.ID)
	lock.Lock()
	defer lock.Unlock()
	if tok, ok := a.cachedToken(ctx, km.ID); ok {
		return tok, nil
	}

	saJSON := strConfig(km.Config, "service_account_json", "serviceAccountJson", "json")
	if saJSON == "" {
		// A key may hold the raw JSON itself.
		saJSON = km.Secret
	}
	var sa struct {
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		TokenURI    string `json:"token_uri"`
	}
	if err := json.Unmarshal([]byte(saJSON), &sa); err != nil {
		return "", fmt.Errorf("gcp service account json: %w", err)
	}
	if sa.PrivateKey == "" || sa.ClientEmail == "" {
		return "", fmt.Errorf("gcp service account missing client_email/private_key")
	}
	tokenURI := sa.TokenURI
	if tokenURI == "" {
		tokenURI = "https://oauth2.googleapis.com/token"
	}
	assertion, err := signJWT(sa.ClientEmail, sa.PrivateKey, tokenURI, spec.Scope, spec.Audience)
	if err != nil {
		return "", err
	}

	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := a.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("gcp token request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("gcp token endpoint returned %d: %s", resp.StatusCode, truncate(string(body), 200))
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", fmt.Errorf("gcp token response: %w", err)
	}
	if tr.AccessToken == "" {
		return "", fmt.Errorf("gcp token response missing access_token")
	}
	exp := time.Now().Add(time.Duration(orInt(tr.ExpiresIn, 3600)) * time.Second)
	a.cacheToken(ctx, km.ID, tr.AccessToken, exp, spec.Scope)
	return tr.AccessToken, nil
}

// signJWT builds an RS256 JWT for a service account.
func signJWT(email, pemKey, audience, scope, explicitAud string) (string, error) {
	block, _ := pem.Decode([]byte(pemKey))
	if block == nil {
		return "", fmt.Errorf("gcp private_key is not PEM")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		// Some service accounts use PKCS#1.
		k1, err1 := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err1 != nil {
			return "", fmt.Errorf("gcp private_key parse: %w", err)
		}
		key = k1
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return "", fmt.Errorf("gcp private_key is not RSA")
	}
	now := time.Now()
	aud := explicitAud
	if aud == "" {
		aud = audience
	}
	claims := map[string]any{
		"iss":   email,
		"scope": scope,
		"aud":   aud,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	}
	return signRS256(claims, rsaKey)
}

func signRS256(claims map[string]any, key *rsa.PrivateKey) (string, error) {
	header := map[string]any{"alg": "RS256", "typ": "JWT"}
	hb, _ := json.Marshal(header)
	cb, _ := json.Marshal(claims)
	signing := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// cachedToken reads a non-expiring token from the DB.
func (a *Applier) cachedToken(ctx context.Context, keyID string) (string, bool) {
	if a.store == nil {
		return "", false
	}
	enc, exp, _, err := a.store.GetOAuthToken(ctx, keyID)
	if err != nil {
		return "", false
	}
	// Refresh 60s before expiry.
	if time.Now().Add(time.Minute).After(exp) {
		return "", false
	}
	tok, err := a.box.DecryptString(enc)
	if err != nil {
		return "", false
	}
	return tok, true
}

func (a *Applier) cacheToken(ctx context.Context, keyID, token string, exp time.Time, scope string) {
	if a.store == nil {
		return
	}
	enc, err := a.box.EncryptString(token)
	if err != nil {
		a.log.Warn("cache token encrypt failed", "err", err)
		return
	}
	if err := a.store.PutOAuthToken(ctx, keyID, enc, exp, scope); err != nil {
		a.log.Warn("cache token write failed", "err", err)
	}
}

func strConfig(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

func orInt(v, d int) int {
	if v <= 0 {
		return d
	}
	return v
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
