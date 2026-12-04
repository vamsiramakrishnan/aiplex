package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestJWKSCachedKeyDoesNotWaitForUnknownKeyRefresh(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	refreshStarted, resumeRefresh := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 2 {
			close(refreshStarted)
			<-resumeRefresh
		}
		fmt.Fprintf(w, `{"keys":[{"kty":"RSA","kid":"test","n":"%s","e":"AQAB"}]}`, base64.RawURLEncoding.EncodeToString(key.N.Bytes()))
	}))
	defer server.Close()
	defer close(resumeRefresh)
	v, err := NewJWKSVerifier(JWKSConfig{Issuer: "issuer", Audience: "resource", JWKSURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	token := signJWT(t, key, map[string]any{"iss": "issuer", "aud": "resource", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix()})
	if _, err := v.Verify(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	// The key set is still valid, but old enough to allow one rotation lookup.
	v.mu.Lock()
	v.refreshed = v.refreshed.Add(-2 * time.Minute)
	v.lastAttempt = v.lastAttempt.Add(-2 * time.Minute)
	v.mu.Unlock()
	go func() { _, _ = v.key(context.Background(), "attacker-chosen-unknown-key") }()
	select {
	case <-refreshStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("unknown key did not start a refresh")
	}
	verified := make(chan error, 1)
	go func() {
		_, err := v.Verify(context.Background(), token)
		verified <- err
	}()
	select {
	case err := <-verified:
		if err != nil {
			t.Fatalf("cached valid token rejected: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("valid cached-key authentication waited for an unrelated network refresh")
	}
}

func TestJWKSShortCacheTTLRefreshesWithoutAnAuthenticationOutage(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	var unavailable atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `{"keys":[{"kty":"RSA","kid":"test","n":"%s","e":"AQAB"}]}`, base64.RawURLEncoding.EncodeToString(key.N.Bytes()))
	}))
	defer server.Close()
	v, err := NewJWKSVerifier(JWKSConfig{Issuer: "issuer", Audience: "resource", JWKSURL: server.URL, CacheTTL: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	token := signJWT(t, key, map[string]any{"iss": "issuer", "aud": "resource", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix()})
	if _, err := v.Verify(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	age := func(d time.Duration) {
		v.mu.Lock()
		v.refreshed = v.refreshed.Add(-d)
		v.lastAttempt = v.lastAttempt.Add(-d)
		v.mu.Unlock()
	}
	age(6 * time.Second)
	if _, err := v.Verify(context.Background(), token); err != nil {
		t.Fatalf("expired short-TTL cache must refresh, not impose a minute-long outage: %v", err)
	}
	if requests.Load() != 2 {
		t.Fatalf("expected a refresh after TTL expiry, got %d requests", requests.Load())
	}
	// A failed refresh still backs off for a full minute, and the expired
	// cached key must not authorize requests during that failure.
	unavailable.Store(true)
	age(6 * time.Second)
	if _, err := v.Verify(context.Background(), token); err == nil {
		t.Fatal("expired key accepted after a failed refresh")
	}
	age(6 * time.Second)
	if _, err := v.Verify(context.Background(), token); err == nil {
		t.Fatal("expired key accepted during refresh cooldown")
	}
	if requests.Load() != 3 {
		t.Fatalf("failed refresh did not retain its full-minute backoff: %d requests", requests.Load())
	}
}
