package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

func processVerifierFixture(t *testing.T) (*BAICProcessVerifier, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "verifier.json")
	cfg := map[string]any{
		"issuer":             "https://process.example",
		"audience":           "aiplex-test",
		"public_key":         base64.StdEncoding.EncodeToString(der),
		"antigravity_signer": "test-signer",
		"antigravity_builds": []string{strings.Repeat("f", 64)},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBAICProcessVerifier(path, "https://process.example"); err == nil {
		t.Fatal("verifier accepted the ordinary identity issuer")
	}
	verifier, err := LoadBAICProcessVerifier(path, apIssuer)
	if err != nil {
		t.Fatal(err)
	}
	return verifier, key
}

func newProcessClaims(t *testing.T, principal string, now time.Time, route processRoute) processClaims {
	t.Helper()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	return processClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: "https://process.example", Audience: jwt.ClaimStrings{"aiplex-test"}, Subject: principal,
			IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(processAssertionTTL)),
			ID: base64.RawURLEncoding.EncodeToString(nonce[:]),
		},
		Tenant: "tenant", App: "antigravity", Signer: "test-signer", Build: strings.Repeat("f", 64),
		Route: route,
	}
}

func signProcessClaims(t *testing.T, key *ecdsa.PrivateKey, claims processClaims) string {
	t.Helper()
	jws := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	jws.Header["typ"] = processAssertionType
	assertion, err := jws.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return assertion
}

func processBodyDigest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func TestBAICProcessAssertionPinsAndSharedReplay(t *testing.T) {
	verifier, key := processVerifierFixture(t)
	store := resources.NewMemoryStore()
	now := time.Now().Truncate(time.Second)
	route := processRoute{Channel: "managed", Method: "POST", Target: "/ap/ide/route", BodySHA256: processBodyDigest("{}")}
	for name, change := range map[string]func(*processClaims){
		"tenant":    func(c *processClaims) { c.Tenant = "other" },
		"principal": func(c *processClaims) { c.Subject = "bob" },
		"route":     func(c *processClaims) { c.Route.Target += "x" },
		"actor":     func(c *processClaims) { c.Actor = "another-actor" },
		"method":    func(c *processClaims) { c.Route.Method = "GET" },
		"channel":   func(c *processClaims) { c.Route.Channel = "egress" },
		"body":      func(c *processClaims) { c.Route.BodySHA256 = processBodyDigest("{ }") },
		"app":       func(c *processClaims) { c.App = "other" },
		"signer":    func(c *processClaims) { c.Signer = "other" },
		"build":     func(c *processClaims) { c.Build = strings.Repeat("e", 64) },
		"issuer":    func(c *processClaims) { c.Issuer = "ordinary-issuer" },
		"audience":  func(c *processClaims) { c.Audience = jwt.ClaimStrings{"other"} },
		"issued at": func(c *processClaims) { c.IssuedAt = nil },
		"expired":   func(c *processClaims) { c.ExpiresAt = jwt.NewNumericDate(now) },
		"too long":  func(c *processClaims) { c.ExpiresAt = jwt.NewNumericDate(now.Add(time.Minute)) },
	} {
		t.Run(name, func(t *testing.T) {
			claims := newProcessClaims(t, "alice", now, route)
			change(&claims)
			status := verifier.admit(t.Context(), store, now, signProcessClaims(t, key, claims), "tenant", "alice", "", route)
			if status == nil || status.Code != processDenialCode {
				t.Fatalf("expected process denial, got %v", status)
			}
		})
	}
	assertion := signProcessClaims(t, key, newProcessClaims(t, "alice", now, route))
	var wg sync.WaitGroup
	var admitted atomic.Int32
	for range 8 {
		wg.Go(func() {
			// Distinct server verifier instances share one resource store.
			instance := *verifier
			if err := instance.admit(t.Context(), store, now, assertion, "tenant", "alice", "", route); err == nil {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if admitted.Load() != 1 {
		t.Fatalf("admitted %d requests with a single assertion", admitted.Load())
	}
}

func TestBAICProcessManagedRoutes(t *testing.T) {
	f, handler, upstreamCalls := newAdversarialBAICChain(t)
	verifier, key := processVerifierFixture(t)
	f.h.BAICProcess = verifier
	principal := apUser("alice").PrincipalID
	const genAIBody = `{"entitlement":{"userTier":"gcp-ge-enterprise-tier"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/ap/ide/v1beta/models/baic-gemini:generateContent", genAIBody},
		{"GET", "/ap/ide/v1beta:fetchLicenses", ""},
		{"POST", "/api/v1/llm/gateway/baic-global/v1beta/models/gemini-2.5-pro:generateContent", genAIBody},
	} {
		t.Run(tc.path, func(t *testing.T) {
			request := func(assertion string) int {
				w := nativeKeyDo(handler, tc.method, tc.path, tc.body, "Authorization", "Bearer "+nativeKeyToken,
					egresscallout.ProcessAssertionHeader, assertion)
				if w.Code != http.StatusOK && w.Header().Get(errorcode.Header) != processDenialCode {
					t.Fatalf("unexpected managed response: %d %s", w.Code, w.Body)
				}
				return w.Code
			}
			before := upstreamCalls.Load()
			for _, assertion := range []string{"", "antigravity"} {
				if request(assertion) != http.StatusForbidden || upstreamCalls.Load() != before {
					t.Fatal("unverified process reached the managed upstream")
				}
			}
			route := processRoute{Channel: "managed", Method: tc.method, Target: tc.path, BodySHA256: processBodyDigest(tc.body)}
			assertion := signProcessClaims(t, key, newProcessClaims(t, principal, time.Now(), route))
			if request(assertion) != http.StatusOK || upstreamCalls.Load() != before+1 {
				t.Fatal("approved process could not reach the managed upstream")
			}
			if request(assertion) != http.StatusForbidden || upstreamCalls.Load() != before+1 {
				t.Fatal("replayed process proof reached the managed upstream")
			}
		})
	}
}

func TestBAICProcessMixedRouteBeforeBackendSelection(t *testing.T) {
	f, handler, baicCalls := newAdversarialBAICChain(t)
	f.h.BAICProcess, _ = processVerifierFixture(t)
	f.put(AccessPointKind, "mixed", AccessPoint{
		ID: "mixed", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{
			Name: "gemini-mixed",
			Backends: []routing.Backend{
				{SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"},
				{SurfaceRef: "baic-global", NativeModel: "gemini-2.5-pro"},
			},
		}},
	})
	w := nativeKeyDo(handler, "POST", "/ap/mixed/v1beta/models/gemini-mixed:generateContent", nativeGenAIBody,
		"Authorization", "Bearer "+nativeKeyToken)
	if w.Code != http.StatusForbidden || w.Header().Get(errorcode.Header) != processDenialCode ||
		len(f.upstreamCalls()) != 0 || baicCalls.Load() != 0 {
		t.Fatalf("mixed route reached backend selection without proof: %d %s", w.Code, w.Body)
	}
}

func TestBAICProcessEgressBeforeReservation(t *testing.T) {
	f := newEgressAPIFixture(t, false)
	verifier, key := processVerifierFixture(t)
	f.h.BAICProcess = verifier
	const host = "businessaicode.googleapis.com"
	const path = "/v1beta/projects/ge-prod/locations/global:generateContent"
	const body = `{"contents":[{"parts":[{"text":"hi"}]}],"aicode":{"experience":"gemini-2.5-pro"}}`
	req, err := json.Marshal(egresscallout.EvaluateRequest{ProxyID: "p1", DestinationHost: host,
		DestinationPath: path, Method: "POST", WireFormat: egresscallout.WireBusinessAICode, Body: json.RawMessage(body)})
	if err != nil {
		t.Fatal(err)
	}
	store := f.eh.engine().Store()
	if w := nativeKeyDo(f.api, "POST", "/api/v1/egress/evaluate", string(req)); w.Code != http.StatusForbidden ||
		w.Header().Get(errorcode.Header) != processDenialCode || store.Len() != 0 {
		t.Fatalf("unverified egress process passed: %d %s", w.Code, w.Body)
	}
	queryDigest := processBodyDigest("alt=json")
	route := processRoute{Channel: "egress", Method: "POST", Target: "https://" + host + path, Proxy: "p1",
		BodySHA256: processBodyDigest(body), QuerySHA256: queryDigest}
	assertion := signProcessClaims(t, key, newProcessClaims(t, f.identity.PrincipalID, time.Now(), route))
	w := nativeKeyDo(f.api, "POST", "/api/v1/egress/evaluate", string(req), egresscallout.ProcessAssertionHeader, assertion)
	if w.Code != http.StatusForbidden || store.Len() != 0 {
		t.Fatalf("egress request with missing query digest passed: %d %s", w.Code, w.Body)
	}
	w = nativeKeyDo(f.api, "POST", "/api/v1/egress/evaluate", string(req), egresscallout.ProcessAssertionHeader, assertion,
		egresscallout.ProcessQueryDigestHeader, queryDigest)
	if w.Code != http.StatusOK || store.Len() != 1 {
		t.Fatalf("verified egress process did not reserve: %d %s", w.Code, w.Body)
	}
	w = nativeKeyDo(f.api, "POST", "/api/v1/egress/evaluate", string(req), egresscallout.ProcessAssertionHeader, assertion,
		egresscallout.ProcessQueryDigestHeader, queryDigest)
	if w.Code != http.StatusForbidden || store.Len() != 1 {
		t.Fatalf("replayed egress proof reached reservation: %d %s", w.Code, w.Body)
	}
}
