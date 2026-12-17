package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// FuzzJWKSVerify feeds arbitrary token strings to a verifier that accepts all
// four algorithms. It must never panic, and it may accept a token only when
// the token's signing input is one this test signed: no mutation of a signed
// token, and no unsigned input, is ever accepted.
func FuzzJWKSVerify(f *testing.F) {
	var k algorithmKeys
	var err error
	must := func(e error) {
		if e != nil {
			f.Fatal(e)
		}
	}
	k.p256, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	k.p384, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	must(err)
	k.p521, err = ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	must(err)
	k.rsa, err = rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	k.rsaSmall, err = rsa.GenerateKey(rand.Reader, 1024)
	must(err)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	must(err)
	set := append(matrixJWKS(k), okpJWK("ed", "Ed25519", "EdDSA", pub))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": set})
	}))
	defer server.Close()
	v, err := NewJWKSVerifier(JWKSConfig{Issuer: matrixIssuer, Audience: matrixAudience, JWKSURL: server.URL, Algorithms: allAlgorithms, CacheTTL: 24 * time.Hour})
	must(err)

	claims, _ := json.Marshal(map[string]any{"iss": matrixIssuer, "aud": matrixAudience, "sub": "workload", "exp": time.Now().Add(24 * time.Hour).Unix()})
	signed := map[string]bool{}
	sign := func(alg, kid string, sig func(input []byte) ([]byte, error)) string {
		header, _ := json.Marshal(map[string]any{"alg": alg, "kid": kid, "typ": "JWT"})
		input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
		s, err := sig([]byte(input))
		must(err)
		signed[input] = true
		return input + "." + base64.RawURLEncoding.EncodeToString(s)
	}
	ecRaw := func(key *ecdsa.PrivateKey, digest func([]byte) []byte, size int) func([]byte) ([]byte, error) {
		return func(input []byte) ([]byte, error) {
			r, s, err := ecdsa.Sign(rand.Reader, key, digest(input))
			out := make([]byte, 2*size)
			if err == nil {
				r.FillBytes(out[:size])
				s.FillBytes(out[size:])
			}
			return out, err
		}
	}
	sha256Of := func(b []byte) []byte { d := sha256.Sum256(b); return d[:] }
	sha384Of := func(b []byte) []byte { d := sha512.Sum384(b); return d[:] }
	for _, token := range []string{
		sign("RS256", "rsa", func(in []byte) ([]byte, error) {
			return rsa.SignPKCS1v15(rand.Reader, k.rsa, crypto.SHA256, sha256Of(in))
		}),
		sign("ES256", "p256", ecRaw(k.p256, sha256Of, 32)),
		sign("ES384", "p384", ecRaw(k.p384, sha384Of, 48)),
		sign("EdDSA", "ed", func(in []byte) ([]byte, error) { return ed25519.Sign(priv, in), nil }),
		sign("ES384", "p256", ecRaw(k.p256, sha384Of, 48)),
		sign("HS256", "rsa", func(in []byte) ([]byte, error) {
			mac := hmac.New(sha256.New, k.rsa.N.Bytes())
			mac.Write(in)
			return mac.Sum(nil), nil
		}),
		"eyJhbGciOiJub25lIiwia2lkIjoicnNhIn0.e30.", "", ".", "..", "a.b.c",
	} {
		f.Add(token)
	}
	f.Fuzz(func(t *testing.T, token string) {
		got, err := v.Verify(context.Background(), token)
		if err != nil {
			return
		}
		if !signed[token[:strings.LastIndexByte(token, '.')]] {
			t.Fatalf("accepted a token this test never signed: %q", token)
		}
		if got["iss"] != matrixIssuer || got["sub"] != "workload" {
			t.Fatalf("accepted token has unexpected claims: %v", got)
		}
	})
}
