package tokencheck

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type verifierFunc func(context.Context, string) (map[string]any, error)

func (f verifierFunc) VerifySignature(ctx context.Context, token string) (map[string]any, error) {
	return f(ctx, token)
}

var order = []string{"shape", "issuer", "signature", "audience", "lifetime", "required"}

func fixedClock() time.Time { return time.Unix(1_700_000_000, 0) }

func TestSkipFromAndDefaults(t *testing.T) {
	ev := New(fixedClock, 0, order)
	if ev.Skew != DefaultSkew || !ev.Now.Equal(fixedClock()) {
		t.Fatalf("clock = %v skew %v", ev.Now, ev.Skew)
	}
	ev.Add("shape", StatusFail, "bad")
	ev.SkipFrom(1, "token could not be parsed")
	if len(ev.Checks) != len(order) || ev.Checks[5].Name != "required" || ev.Checks[5].Status != StatusSkipped {
		t.Fatalf("checks = %+v", ev.Checks)
	}
	if ev.AllPassed() || ev.NoneFailed() {
		t.Fatal("a failed, unverified evaluation must not pass")
	}
}

func TestUnverifiedSignatureFailsClosed(t *testing.T) {
	ref := Target{Noun: "provider", Label: "p1", Issuer: "https://issuer.example", Audience: "aud", JWKSURL: "https://issuer.example/keys", RequiredClaims: map[string]string{"tid": "t1"}}
	for name, resolve := range map[string]func(context.Context) (SignatureVerifier, error){
		"not configured": nil,
		"keys unavailable": func(context.Context) (SignatureVerifier, error) {
			return nil, errors.New("fetch failed")
		},
		"bad signature": func(context.Context) (SignatureVerifier, error) {
			return verifierFunc(func(context.Context, string) (map[string]any, error) { return nil, errors.New("signature invalid") }), nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			ev := New(fixedClock, 0, order)
			ev.Claims = map[string]any{"aud": "aud", "exp": json.Number("1700000600"), "tid": "t1"}
			ev.CheckSignature(context.Background(), "signature", "token", ref, resolve)
			ev.CheckAudience("audience", ref)
			ev.CheckRequiredClaims("required", ref)
			if ev.Verified != nil || ev.NoneFailed() {
				t.Fatal("an unverified signature must leave the evaluation invalid")
			}
			for _, c := range ev.Checks[1:] {
				if !strings.HasSuffix(c.Reason, unverifiedSuffix) {
					t.Fatalf("%s reason %q does not say the claims were not verified", c.Name, c.Reason)
				}
			}
		})
	}
}

func TestVerifiedChecksNameTheTarget(t *testing.T) {
	ref := Target{Noun: "binding", Label: "agent/b1", Issuer: "https://issuer.example", Audience: "aud", JWKSURL: "https://issuer.example/keys", RequiredClaims: map[string]string{"tid": "t1", "repo_id": "42", "env": "prod"}}
	verified := map[string]any{"aud": []any{"other"}, "exp": json.Number("1700000600"), "tid": "t1", "repo_id": json.Number("42"), "env": "dev"}
	ev := New(fixedClock, 0, order)
	ev.CheckIssuer("issuer", "https://issuer.example", "", "agent identity binding", &ref)
	ev.CheckSignature(context.Background(), "signature", "token", ref, func(context.Context) (SignatureVerifier, error) {
		return verifierFunc(func(context.Context, string) (map[string]any, error) { return verified, nil }), nil
	})
	ev.CheckAudience("audience", ref)
	ev.CheckLifetime("lifetime", func(map[string]any, int64) string { return "" })
	ev.CheckRequiredClaims("required", ref)
	want := map[string]struct {
		status Status
		reason string
	}{
		"issuer":    {StatusPass, `issuer "https://issuer.example" matches binding agent/b1`},
		"signature": {StatusPass, "signature verified with a key from https://issuer.example/keys"},
		"audience":  {StatusFail, `token audience ["other"] does not include the binding audience "aud"`},
		"lifetime":  {StatusPass, "token is within its validity window, expires 2023-11-14T22:23:20Z"},
		"required":  {StatusFail, "required claims not satisfied (value differs from the binding: env)"},
	}
	for _, c := range ev.Checks {
		if w := want[c.Name]; c.Status != w.status || c.Reason != w.reason {
			t.Errorf("%s = %s %q, want %s %q", c.Name, c.Status, c.Reason, w.status, w.reason)
		}
	}
	if ev.NoneFailed() {
		t.Fatal("failed checks must make the evaluation invalid")
	}
}

func TestCheckIssuerFailures(t *testing.T) {
	ref := Target{Noun: "provider", Label: "p1", Issuer: "https://issuer.example"}
	for _, tc := range []struct {
		issuer, problem string
		ref             *Target
		want            string
	}{
		{"", "", &ref, "token has no iss claim"},
		{"https://issuer.example", "store unavailable", &ref, "store unavailable"},
		{"https://other.example", "", nil, `no user identity provider in this tenant trusts issuer "https://other.example"`},
		{"https://issuer.example/", "", &ref, `token issuer "https://issuer.example/" does not exactly match the provider issuer "https://issuer.example"`},
	} {
		ev := New(fixedClock, 0, order)
		ev.CheckIssuer("issuer", tc.issuer, tc.problem, "user identity provider", tc.ref)
		if c := ev.Checks[0]; c.Status != StatusFail || c.Reason != tc.want {
			t.Errorf("issuer %q: %s %q, want fail %q", tc.issuer, c.Status, c.Reason, tc.want)
		}
	}
}

func TestEchoAudiencesBoundsOutput(t *testing.T) {
	raw := make([]any, 12)
	for i := range raw {
		raw[i] = strings.Repeat("a", 300)
	}
	got := EchoAudiences(raw)
	if len(got) != 8 || !strings.HasSuffix(got[0], "…") || len(got[0]) != 256+len("…") {
		t.Fatalf("echo = %d entries, first %d bytes", len(got), len(got[0]))
	}
}
