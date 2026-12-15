package processproof

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func keyPair(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return k, base64.StdEncoding.EncodeToString(b)
}

func TestEnrollmentTrustAndLifetime(t *testing.T) {
	k, pin := keyPair(t)
	leaf, devicePin := keyPair(t)
	roots, err := Roots(map[string]string{"one": pin})
	if err != nil {
		t.Fatal(err)
	}
	e := Enrollment{Issuer: "issuer", Audience: "tenant-edge", Tenant: "tenant", Principal: "person", Actor: "actor", DeviceID: "laptop", PublicKey: devicePin}
	now := time.Now().Truncate(time.Second)
	sign := func(_ context.Context, h [32]byte) ([]byte, error) { return ecdsa.SignASN1(rand.Reader, k, h[:]) }
	raw, err := Issue(t.Context(), e, "one", now, time.Minute, sign)
	if err != nil {
		t.Fatal(err)
	}
	for _, offset := range []time.Duration{-time.Second, 0, 59 * time.Second, time.Minute} {
		got, err := VerifyEnrollment(raw, roots, e.Issuer, e.Audience, now.Add(offset))
		valid := offset >= 0 && offset < time.Minute
		if (err == nil) != valid || (valid && got != e) {
			t.Fatalf("offset %v accepted=%v", offset, err == nil)
		}
	}
	for _, bad := range []struct {
		issuer, aud string
		roots       map[string]*ecdsa.PublicKey
	}{
		{"other", e.Audience, roots}, {e.Issuer, "other", roots},
		{e.Issuer, e.Audience, map[string]*ecdsa.PublicKey{"two": &k.PublicKey}},
		{e.Issuer, e.Audience, map[string]*ecdsa.PublicKey{"one": &leaf.PublicKey}},
		{e.Issuer, e.Audience, map[string]*ecdsa.PublicKey{"one": &k.PublicKey, "leaf": &leaf.PublicKey}},
	} {
		if _, err := VerifyEnrollment(raw, bad.roots, bad.issuer, bad.aud, now); err == nil {
			t.Fatal("unexpected trust")
		}
	}
	for _, ttl := range []time.Duration{0, time.Nanosecond, MaxLifetime + time.Second} {
		if _, err := Issue(t.Context(), e, "one", now, ttl, sign); err == nil {
			t.Fatal("unsupported lifetime")
		}
	}
	for _, device := range []*ecdsa.PrivateKey{leaf, k} {
		call, err := DeviceProof(raw, roots, e.Issuer, e.Audience, "vendor", func(_ context.Context, input []byte) ([]byte, error) {
			h := sha256.Sum256(input)
			return ecdsa.SignASN1(rand.Reader, device, h[:])
		})
		if err != nil {
			t.Fatal(err)
		}
		r := ManagedRoute("GET", "/ap/team/a", nil)
		token, err := call(t.Context(), r, Digest(nil))
		if (err == nil) != (device == leaf) {
			t.Fatal("device key binding lost")
		}
		if device == leaf {
			again, err := call(t.Context(), r, Digest(nil))
			if err != nil || again == token {
				t.Fatal("retry reused assertion")
			}
			r.Target = strings.Repeat("x", 4096)
			if _, err := call(t.Context(), r, Digest(nil)); err == nil {
				t.Fatal("oversized proof")
			}
		}
	}
}

func TestEnrollmentRejectsMalformedInputsBeforeSigning(t *testing.T) {
	for _, data := range []string{`{"issuer":"a","issuer":"b"}`, `{}{}`, `{"principal":"bob"}`, `{"issuer":1}`} {
		var e Enrollment
		if DecodeStrict([]byte(data), &e) == nil {
			t.Fatal("ambiguous enrollment")
		}
	}
	if _, err := Issue(t.Context(), Enrollment{}, "kid", time.Now(), time.Hour, func(context.Context, [32]byte) ([]byte, error) {
		t.Fatal("unsigned assignment should fail before contacting signer")
		return nil, errors.New("unreachable")
	}); err == nil {
		t.Fatal("invalid assignment")
	}
}

func TestEgressJSONWireBinding(t *testing.T) {
	r, err := EgressRoute("POST", "example", "/a", Digest(nil), "team", "proxy", []byte(`{ "v": 1e+2, "s": "\u003c" }`))
	if err != nil || r.BodySHA256 != Digest([]byte(`{"v":1e+2,"s":"\u003c"}`)) {
		t.Fatal("changed JSON representation")
	}
	if _, err := EgressRoute("POST", "example", "/a?x=1", "", "team", "proxy", nil); err == nil {
		t.Fatal("unbound query")
	}
}
