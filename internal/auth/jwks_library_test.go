package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// These tests cover the golang-jwt and go-jose based verifier beyond the
// contract tests: algorithm confusion with the public key's own encodings,
// keys that publish private material, the RSA size bounds, canonical base64
// and refresh cancellation.

// An HS256 token keyed with any public encoding of the RSA key is refused at
// the header, whatever algorithms the verifier accepts.
func TestJWKSRefusesHMACKeyedWithThePublicKey(t *testing.T) {
	keys := newAlgorithmKeys(t)
	pub, _ := newEd25519(t)
	der, err := x509.MarshalPKIXPublicKey(&keys.rsa.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	jwk, _ := json.Marshal(rsaJWK("rsa", "RS256", &keys.rsa.PublicKey))
	server := jwksServer(t, []map[string]string{rsaJWK("rsa", "RS256", &keys.rsa.PublicKey), okpJWK("ed", "Ed25519", "EdDSA", pub)})
	for _, algorithms := range [][]string{nil, allAlgorithms} {
		v := mustVerifier(t, server.URL, algorithms)
		for name, secret := range map[string][]byte{"DER": der, "PEM": pemBytes, "JWK": jwk, "modulus": keys.rsa.N.Bytes(), "Ed25519": pub} {
			for _, alg := range []string{"HS256", "HS384", "HS512"} {
				hash := map[string]crypto.Hash{"HS256": crypto.SHA256, "HS384": crypto.SHA384, "HS512": crypto.SHA512}[alg]
				input := signingInput(t, map[string]any{"alg": alg, "kid": "rsa", "typ": "JWT"}, matrixClaims())
				token := input + "." + base64.RawURLEncoding.EncodeToString(hmacWith(secret, hash)(t, input))
				if _, err := v.Verify(context.Background(), token); err == nil || !strings.Contains(err.Error(), "JWT requires") {
					t.Fatalf("%s keyed with %s: %v", alg, name, err)
				}
			}
		}
	}
}

// Keys that carry private or symmetric material are not loaded, whatever
// their type: a key set that publishes a private key is not trusted for it.
func TestJWKSDropsKeysWithPrivateMaterial(t *testing.T) {
	keys := newAlgorithmKeys(t)
	ec := ecJWK("ec-private", "P-256", "ES256", &keys.p256.PublicKey, 32)
	ecD, err := keys.p256.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	ec["d"] = base64.RawURLEncoding.EncodeToString(ecD)
	rsaPriv := rsaJWK("rsa-private", "RS256", &keys.rsa.PublicKey)
	rsaPriv["d"] = base64.RawURLEncoding.EncodeToString(keys.rsa.D.Bytes())
	rsaPriv["p"] = base64.RawURLEncoding.EncodeToString(keys.rsa.Primes[0].Bytes())
	rsaPriv["q"] = base64.RawURLEncoding.EncodeToString(keys.rsa.Primes[1].Bytes())
	oct := map[string]string{"kty": "oct", "kid": "oct", "k": base64.RawURLEncoding.EncodeToString(keys.rsa.N.Bytes())}
	server := jwksServer(t, []map[string]string{ec, rsaPriv, oct, rsaJWK("rsa", "RS256", &keys.rsa.PublicKey)})
	v := mustVerifier(t, server.URL, nil)
	for kid, s := range map[string]struct {
		alg  string
		sign signer
	}{
		"ec-private":  {"ES256", ecdsaRaw(keys.p256, crypto.SHA256, 32)},
		"rsa-private": {"RS256", rsaPKCS1(keys.rsa, crypto.SHA256)},
		"oct":         {"RS256", rsaPKCS1(keys.rsa, crypto.SHA256)},
	} {
		input := signingInput(t, map[string]any{"alg": s.alg, "kid": kid}, matrixClaims())
		_, err := v.Verify(context.Background(), input+"."+base64.RawURLEncoding.EncodeToString(s.sign(t, input)))
		wantRefused(t, err, "unknown JWT signing key")
	}
}

// RSA keys are loaded from 2048 to 4096 bits. A modulus outside that range is
// not loaded (unknown key); inside it the key is loaded and the forged
// signature fails.
func TestJWKSRSAKeySizeBounds(t *testing.T) {
	modulus := func(bits int) string {
		n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), uint(bits-1)))
		if err != nil {
			t.Fatal(err)
		}
		n.SetBit(n, bits-1, 1).SetBit(n, 0, 1)
		return base64.RawURLEncoding.EncodeToString(n.Bytes())
	}
	set := []map[string]string{}
	for kid, bits := range map[string]int{"2047": 2047, "2048": 2048, "4096": 4096, "4097": 4097, "8192": 8192} {
		set = append(set, map[string]string{"kty": "RSA", "kid": kid, "n": modulus(bits), "e": "AQAB"})
	}
	v := mustVerifier(t, jwksServer(t, set).URL, nil)
	keys := newAlgorithmKeys(t)
	for kid, reason := range map[string]string{"2047": "unknown JWT signing key", "2048": "invalid JWT signature", "4096": "invalid JWT signature", "4097": "unknown JWT signing key", "8192": "unknown JWT signing key"} {
		input := signingInput(t, map[string]any{"alg": "RS256", "kid": kid}, matrixClaims())
		_, err := v.Verify(context.Background(), input+"."+base64.RawURLEncoding.EncodeToString(rsaPKCS1(keys.rsa, crypto.SHA256)(t, input)))
		wantRefused(t, err, reason)
	}
}

// Segments must be canonical base64url: a signature whose unused trailing
// bits are set decodes to the same bytes but is refused.
func TestJWKSRefusesNonCanonicalBase64(t *testing.T) {
	f := newContractFixture(t, nil)
	token := f.rs256(t, rsaHeader(), matrixClaims())
	if _, err := f.v.Verify(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	// A 256-byte signature ends in a character that carries two bits.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, token[len(token)-1])
	forged := token[:len(token)-1] + string(alphabet[last|1])
	if a, b := strings.Split(token, ".")[2], strings.Split(forged, ".")[2]; a == b {
		t.Fatal("test did not change the signature encoding")
	}
	lenient, err := base64.RawURLEncoding.DecodeString(strings.Split(forged, ".")[2])
	original, _ := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[2])
	if err != nil || string(lenient) != string(original) {
		t.Fatal("the forged encoding does not decode to the same signature; the test proves nothing")
	}
	if _, err := f.v.Verify(context.Background(), forged); err == nil {
		t.Fatal("non-canonical signature encoding accepted")
	}
}

// A caller that gives up stops waiting for the refresh, and the refresh it
// started still completes for everyone else.
func TestJWKSRefreshSurvivesCallerCancellation(t *testing.T) {
	keys := newAlgorithmKeys(t)
	started, release := make(chan struct{}), make(chan struct{})
	var fetches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fetches.Add(1) == 1 {
			close(started)
			<-release
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{rsaJWK("rsa", "RS256", &keys.rsa.PublicKey)}})
	}))
	t.Cleanup(server.Close)
	v := mustVerifier(t, server.URL, nil)
	input := signingInput(t, rsaHeader(), matrixClaims())
	token := input + "." + base64.RawURLEncoding.EncodeToString(rsaPKCS1(keys.rsa, crypto.SHA256)(t, input))

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := v.Verify(ctx, token); first <- err }()
	<-started
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller: %v", err)
	}
	close(release)
	if _, err := v.Verify(context.Background(), token); err != nil {
		t.Fatalf("refresh did not survive the first caller's cancellation: %v", err)
	}
	if n := fetches.Load(); n != 1 {
		t.Fatalf("fetched %d times, want 1", n)
	}
}
