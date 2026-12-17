package auth

import (
	"context"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// These tests pin the JWKS verifier's contract: what it accepts, in which
// order it refuses, and how it fetches keys.

type contractFixture struct {
	keys    algorithmKeys
	fetches atomic.Int32
	server  *httptest.Server
	v       *JWKSVerifier
}

func newContractFixture(t *testing.T, set func(k algorithmKeys) []map[string]string) *contractFixture {
	t.Helper()
	f := &contractFixture{keys: newAlgorithmKeys(t)}
	if set == nil {
		set = func(k algorithmKeys) []map[string]string {
			return []map[string]string{rsaJWK("rsa", "RS256", &k.rsa.PublicKey), ecJWK("p256", "P-256", "ES256", &k.p256.PublicKey, 32)}
		}
	}
	keys := set(f.keys)
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.fetches.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	t.Cleanup(f.server.Close)
	f.v = mustVerifier(t, f.server.URL, nil)
	return f
}

func (f *contractFixture) rs256(t *testing.T, header, claims map[string]any) string {
	t.Helper()
	input := signingInput(t, header, claims)
	return input + "." + base64.RawURLEncoding.EncodeToString(rsaPKCS1(f.keys.rsa, crypto.SHA256)(t, input))
}

func (f *contractFixture) rs256Payload(t *testing.T, payload string) string {
	t.Helper()
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "rsa"})
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString([]byte(payload))
	return input + "." + base64.RawURLEncoding.EncodeToString(rsaPKCS1(f.keys.rsa, crypto.SHA256)(t, input))
}

func rsaHeader() map[string]any { return map[string]any{"alg": "RS256", "kid": "rsa", "typ": "JWT"} }

func wantRefused(t *testing.T, err error, reason string) {
	t.Helper()
	if err == nil {
		t.Fatal("token accepted")
	}
	if !strings.Contains(err.Error(), reason) {
		t.Fatalf("error %q does not mention %q", err, reason)
	}
}

// The header is checked before any key is fetched: a token without a kid is
// refused even when the key set holds a single key, and so is alg none or an
// oversized token.
func TestJWKSContractHeaderCheckedBeforeFetch(t *testing.T) {
	f := newContractFixture(t, func(k algorithmKeys) []map[string]string {
		return []map[string]string{rsaJWK("rsa", "RS256", &k.rsa.PublicKey)}
	})
	ctx := context.Background()
	noKid := f.rs256(t, map[string]any{"alg": "RS256"}, matrixClaims())
	_, err := f.v.Verify(ctx, noKid)
	wantRefused(t, err, "key ID")
	numericKid := f.rs256(t, map[string]any{"alg": "RS256", "kid": 7}, matrixClaims())
	_, err = f.v.Verify(ctx, numericKid)
	wantRefused(t, err, "key ID")
	none := signingInput(t, map[string]any{"alg": "none", "kid": "rsa"}, matrixClaims()) + "."
	_, err = f.v.Verify(ctx, none)
	wantRefused(t, err, "requires RS256, ES256 or ES384")
	badHeader := "e30x." + strings.Split(none, ".")[1] + ".AA"
	_, err = f.v.Verify(ctx, badHeader)
	wantRefused(t, err, "key ID")
	for _, malformed := range []string{"", "a.b", "a.b.c.d", "...."} {
		_, err = f.v.Verify(ctx, malformed)
		wantRefused(t, err, "invalid JWT format")
	}
	big := f.rs256(t, rsaHeader(), map[string]any{"iss": matrixIssuer, "aud": matrixAudience, "sub": "w", "exp": time.Now().Add(time.Hour).Unix(), "pad": strings.Repeat("a", 64*1024)})
	_, err = f.v.Verify(ctx, big)
	wantRefused(t, err, "exceeds size limit")
	if n := f.fetches.Load(); n != 0 {
		t.Fatalf("header failures fetched the key set %d times", n)
	}
	if _, err := f.v.Verify(ctx, f.rs256(t, rsaHeader(), matrixClaims())); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
}

// The payload must be exactly one JSON object; numbers stay json.Number.
func TestJWKSContractPayload(t *testing.T) {
	f := newContractFixture(t, nil)
	ctx := context.Background()
	exp := time.Now().Add(time.Hour).Unix()
	good := `{"iss":"` + matrixIssuer + `","aud":"` + matrixAudience + `","sub":"w","exp":` + jsonInt(exp) + `,"n":12345678901234567890}`
	claims, err := f.v.VerifySignature(ctx, f.rs256Payload(t, good))
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := claims["n"].(json.Number); !ok || n.String() != "12345678901234567890" {
		t.Fatalf("number not kept as json.Number: %#v", claims["n"])
	}
	for name, payload := range map[string]string{
		"trailing object":  good + `{"sub":"admin"}`,
		"trailing garbage": good + `x`,
		"array":            `[1]`,
		"not JSON":         `{`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.v.VerifySignature(ctx, f.rs256Payload(t, payload)); err == nil {
				t.Fatal("payload accepted")
			}
		})
	}
}

func jsonInt(v int64) string { b, _ := json.Marshal(v); return string(b) }

// Claim checks: exact issuer, audience string or list, non-blank subject,
// integer exp required and in the future, integer nbf (when present) not in
// the future, no leeway, and iat is not checked.
func TestJWKSContractClaims(t *testing.T) {
	f := newContractFixture(t, nil)
	now := time.Now()
	base := func(edit func(map[string]any)) map[string]any {
		c := matrixClaims()
		edit(c)
		return c
	}
	for _, tc := range []struct {
		name   string
		claims map[string]any
		reason string // empty means accepted
	}{
		{"valid", matrixClaims(), ""},
		{"audience list", base(func(c map[string]any) { c["aud"] = []string{"other", matrixAudience} }), ""},
		{"future iat is not checked", base(func(c map[string]any) { c["iat"] = now.Add(time.Hour).Unix() }), ""},
		{"nbf now", base(func(c map[string]any) { c["nbf"] = now.Unix() }), ""},
		{"wrong issuer", base(func(c map[string]any) { c["iss"] = matrixIssuer + "/" }), "untrusted JWT issuer"},
		{"wrong issuer case", base(func(c map[string]any) { c["iss"] = strings.ToUpper(matrixIssuer) }), "untrusted JWT issuer"},
		{"wrong audience", base(func(c map[string]any) { c["aud"] = "other" }), "invalid JWT audience"},
		{"wrong audience list", base(func(c map[string]any) { c["aud"] = []string{"a", "b"} }), "invalid JWT audience"},
		{"missing subject", base(func(c map[string]any) { delete(c, "sub") }), "JWT subject is required"},
		{"blank subject", base(func(c map[string]any) { c["sub"] = "  " }), "JWT subject is required"},
		{"numeric subject", base(func(c map[string]any) { c["sub"] = 5 }), "JWT subject is required"},
		{"wrong issuer and expired", base(func(c map[string]any) { c["iss"] = "evil"; c["exp"] = now.Add(-time.Hour).Unix() }), "untrusted JWT issuer"},
		{"expired", base(func(c map[string]any) { c["exp"] = now.Add(-time.Second).Unix() }), "expired or has no valid expiry"},
		{"exp now", base(func(c map[string]any) { c["exp"] = now.Unix() }), "expired or has no valid expiry"},
		{"missing exp", base(func(c map[string]any) { delete(c, "exp") }), "expired or has no valid expiry"},
		{"string exp", base(func(c map[string]any) { c["exp"] = jsonInt(now.Add(time.Hour).Unix()) }), "expired or has no valid expiry"},
		{"fractional exp", base(func(c map[string]any) { c["exp"] = float64(now.Add(time.Hour).Unix()) + 0.5 }), "expired or has no valid expiry"},
		{"huge exp", base(func(c map[string]any) { c["exp"] = 1e300 }), "expired or has no valid expiry"},
		{"future nbf", base(func(c map[string]any) { c["nbf"] = now.Add(time.Minute).Unix() }), "JWT is not yet valid"},
		{"string nbf", base(func(c map[string]any) { c["nbf"] = "0" }), "JWT is not yet valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims, err := f.v.Verify(context.Background(), f.rs256(t, rsaHeader(), tc.claims))
			if tc.reason == "" {
				if err != nil || claims["sub"] == nil {
					t.Fatalf("valid token rejected: %v", err)
				}
				return
			}
			wantRefused(t, err, tc.reason)
		})
	}
}

// Keys are loaded only with a kid, for signing, and within the RSA limits.
func TestJWKSContractKeyLoading(t *testing.T) {
	f := newContractFixture(t, func(k algorithmKeys) []map[string]string {
		noKid := rsaJWK("", "RS256", &k.rsa.PublicKey)
		delete(noKid, "kid")
		enc := rsaJWK("rsa-enc", "RS256", &k.rsa.PublicKey)
		enc["use"] = "enc"
		evenE := rsaJWK("rsa-even-e", "RS256", &k.rsa.PublicKey)
		evenE["e"] = "AQAA"
		noUse := rsaJWK("rsa-no-use", "", &k.rsa.PublicKey)
		delete(noUse, "use")
		return []map[string]string{noKid, enc, evenE, noUse}
	})
	ctx := context.Background()
	for kid, reason := range map[string]string{"rsa-enc": "unknown JWT signing key", "rsa-even-e": "unknown JWT signing key", "rsa-no-use": ""} {
		_, err := f.v.Verify(ctx, f.rs256(t, map[string]any{"alg": "RS256", "kid": kid}, matrixClaims()))
		if reason == "" {
			if err != nil {
				t.Fatalf("%s: %v", kid, err)
			}
			continue
		}
		wantRefused(t, err, reason)
	}
}

// Fetch failures are refused, and redirects are never followed.
func TestJWKSContractEndpointFailures(t *testing.T) {
	keys := newAlgorithmKeys(t)
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{rsaJWK("rsa", "RS256", &keys.rsa.PublicKey)}})
	}))
	t.Cleanup(other.Close)
	valid := func() string {
		input := signingInput(t, rsaHeader(), matrixClaims())
		return input + "." + base64.RawURLEncoding.EncodeToString(rsaPKCS1(keys.rsa, crypto.SHA256)(t, input))
	}()
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		reason  string
	}{
		"unavailable": {func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, "JWKS returned HTTP 503"},
		"redirect":    {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) }, "JWKS returned HTTP 302"},
		"not JSON":    {func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) }, "invalid JWKS document"},
		"oversized": {func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"keys":[],"pad":"` + strings.Repeat("a", 1<<20) + `"}`))
		}, "invalid JWKS response size"},
		"empty": {func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"keys":[]}`)) }, "no supported signing keys"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			t.Cleanup(server.Close)
			_, err := mustVerifier(t, server.URL, nil).Verify(context.Background(), valid)
			wantRefused(t, err, tc.reason)
		})
	}
	if elsewhere.Load() != 0 {
		t.Fatal("verifier followed a redirect")
	}
}

// A JWKS response of exactly the limit is read; one byte more is refused.
func TestJWKSContractResponseLimitBoundary(t *testing.T) {
	keys := newAlgorithmKeys(t)
	set, _ := json.Marshal(map[string]any{"keys": []map[string]string{rsaJWK("rsa", "RS256", &keys.rsa.PublicKey)}})
	for _, tc := range []struct {
		size int
		ok   bool
	}{{1 << 20, true}, {1<<20 + 1, false}} {
		body := append(append([]byte{}, set...), []byte(strings.Repeat(" ", tc.size-len(set)))...)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(body) }))
		input := signingInput(t, rsaHeader(), matrixClaims())
		token := input + "." + base64.RawURLEncoding.EncodeToString(rsaPKCS1(keys.rsa, crypto.SHA256)(t, input))
		_, err := mustVerifier(t, server.URL, nil).Verify(context.Background(), token)
		server.Close()
		if tc.ok != (err == nil) {
			t.Fatalf("size %d: ok=%v err=%v", tc.size, tc.ok, err)
		}
	}
}

// Concurrent lookups share one fetch: a cold cache is fetched once for 100
// concurrent requests, and 100 concurrent unknown kids against a cache old
// enough to allow a rotation lookup cause at most one more fetch.
func TestJWKSContractRefreshStorm(t *testing.T) {
	f := newContractFixture(t, nil)
	token := f.rs256(t, rsaHeader(), matrixClaims())
	run := func(fn func(i int) error) []error {
		errs := make([]error, 100)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = fn(i)
			}()
		}
		close(start)
		wg.Wait()
		return errs
	}
	for i, err := range run(func(int) error { _, err := f.v.Verify(context.Background(), token); return err }) {
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if n := f.fetches.Load(); n != 1 {
		t.Fatalf("cold cache fetched %d times for 100 concurrent requests", n)
	}
	f.v.mu.Lock()
	f.v.refreshed = f.v.refreshed.Add(-2 * time.Minute)
	f.v.lastAttempt = f.v.lastAttempt.Add(-2 * time.Minute)
	f.v.mu.Unlock()
	for _, err := range run(func(i int) error { _, err := f.v.key(context.Background(), "unknown-"+jsonInt(int64(i))); return err }) {
		wantRefused(t, err, "")
	}
	if n := f.fetches.Load(); n > 2 {
		t.Fatalf("100 unknown kids caused %d refreshes", n-1)
	}
	if _, err := f.v.Verify(context.Background(), token); err != nil {
		t.Fatalf("known key refused after unknown-kid storm: %v", err)
	}
}

func TestJWKSContractConstructor(t *testing.T) {
	ok := JWKSConfig{Issuer: "i", Audience: "a", JWKSURL: "https://keys.example/jwks"}
	for name, edit := range map[string]func(*JWKSConfig){
		"no issuer":       func(c *JWKSConfig) { c.Issuer = "" },
		"no audience":     func(c *JWKSConfig) { c.Audience = "" },
		"plain http":      func(c *JWKSConfig) { c.JWKSURL = "http://keys.example/jwks" },
		"userinfo":        func(c *JWKSConfig) { c.JWKSURL = "https://u:p@keys.example/jwks" },
		"fragment":        func(c *JWKSConfig) { c.JWKSURL = "https://keys.example/jwks#x" },
		"no host":         func(c *JWKSConfig) { c.JWKSURL = "https:///jwks" },
		"TTL too short":   func(c *JWKSConfig) { c.CacheTTL = time.Millisecond },
		"TTL too long":    func(c *JWKSConfig) { c.CacheTTL = 25 * time.Hour },
		"HS256 allowed":   func(c *JWKSConfig) { c.Algorithms = []string{"HS256"} },
		"none allowed":    func(c *JWKSConfig) { c.Algorithms = []string{"none"} },
		"RS384 allowed":   func(c *JWKSConfig) { c.Algorithms = []string{"RS384"} },
		"PS256 allowed":   func(c *JWKSConfig) { c.Algorithms = []string{"PS256"} },
		"ES512 allowed":   func(c *JWKSConfig) { c.Algorithms = []string{"ES512"} },
		"duplicate algs":  func(c *JWKSConfig) { c.Algorithms = []string{"RS256", "RS256"} },
		"empty algorithm": func(c *JWKSConfig) { c.Algorithms = []string{""} },
	} {
		cfg := ok
		edit(&cfg)
		if _, err := NewJWKSVerifier(cfg); err == nil {
			t.Errorf("%s: configuration accepted", name)
		}
	}
	for _, endpoint := range []string{"http://localhost:1/jwks", "http://127.0.0.1:1/jwks", "http://[::1]:1/jwks"} {
		cfg := ok
		cfg.JWKSURL = endpoint
		if _, err := NewJWKSVerifier(cfg); err != nil {
			t.Errorf("%s: loopback HTTP refused: %v", endpoint, err)
		}
	}
	slow := ok
	slow.HTTPClient = &http.Client{Timeout: time.Hour}
	v, err := NewJWKSVerifier(slow)
	if err != nil {
		t.Fatal(err)
	}
	if v.cfg.HTTPClient.Timeout > 10*time.Second || v.cfg.HTTPClient.CheckRedirect == nil {
		t.Fatalf("HTTP client not bounded: timeout %v", v.cfg.HTTPClient.Timeout)
	}
	if slow.HTTPClient.CheckRedirect != nil {
		t.Fatal("caller's HTTP client was modified")
	}
}
