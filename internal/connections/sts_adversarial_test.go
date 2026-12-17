package connections_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/upstream"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

func makeCompactJWTForTest(t *testing.T, alg string, exp time.Time) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]any{"alg": alg, "typ": "JWT"})
	payBytes, _ := json.Marshal(map[string]any{"sub": "principal-1", "exp": exp.Unix()})
	return base64.RawURLEncoding.EncodeToString(hdrBytes) + "." +
		base64.RawURLEncoding.EncodeToString(payBytes) + "." +
		base64.RawURLEncoding.EncodeToString([]byte("signature"))
}

// TestSTSExchangeRejectsOverflowingAndOutOfRangeExpiresIn verifies S4-10:
// exchangeGCPSTS and azureWIFToken bound expires_in to [1, 31557600] seconds
// (1 year) before multiplying time.Duration(expSec) * time.Second so huge
// expires_in values never overflow int64 time.Duration.
func TestSTSExchangeRejectsOverflowingAndOutOfRangeExpiresIn(t *testing.T) {
	var rawExpiresIn atomic.Value
	var stsCalls atomic.Int64
	sts := &upstream.Fake{}
	sts.Handle("/", func(*http.Request, []byte) upstream.Reply {
		n := stsCalls.Add(1)
		return upstream.Reply{Body: fmt.Appendf(nil, `{"access_token":"sts-tok-%d","expires_in":%s}`, n, rawExpiresIn.Load().(string))}
	})
	stsSrv := upstream.Start(t, sts)

	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{stsSrv.URL},
			AllowLoopback:  true,
		},
		Identities: []connections.Identity{
			{
				ID:                 "gcp-sts",
				TenantID:           "tenant-1",
				Type:               "gcp-wif-sts",
				Audience:           "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/p/providers/pr",
				SubjectTokenSource: "inbound_jwt",
				TokenURL:           stsSrv.URL + "/v1/token",
				AllowedOrigins:     []string{stsSrv.URL},
			},
			{
				ID:                 "az-sts",
				TenantID:           "tenant-1",
				Type:               "azure-wif",
				AzureTenantID:      "00000000-0000-0000-0000-000000000001",
				AzureClientID:      "00000000-0000-0000-0000-000000000002",
				SubjectTokenSource: "inbound_jwt",
				TokenURL:           stsSrv.URL + "/oauth2/v2.0/token",
				AllowedOrigins:     []string{stsSrv.URL},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("connections.New: %v", err)
	}

	callerExp := time.Now().UTC().Add(30 * time.Minute)
	ctx := connections.WithSubjectToken(context.Background(), connections.SubjectToken{
		PrincipalID: "principal-1",
		Token:       makeCompactJWTForTest(t, "RS256", callerExp),
		ExpiresAt:   callerExp,
	})

	for _, idRef := range []string{"gcp-sts", "az-sts"} {
		for _, badExp := range []string{
			"18446744075",         // int64 * 1e9 wraparound to +1.29s
			"31557601",            // 1 second above 1-year cap
			"9223372036854775807", // math.MaxInt64
			`"18446744075"`,       // string-encoded overflow
			"1e20",                // float overflow
			"0",                   // non-positive
			"-3600",               // negative
		} {
			rawExpiresIn.Store(badExp)
			if tok, err := rt.Token(ctx, "tenant-1", idRef); err == nil {
				t.Fatalf("%s accepted out-of-range expires_in=%s -> tok=%q", idRef, badExp, tok)
			}
		}

		// Max allowed 1-year expires_in (31557600s) succeeds and hits the token cache on second call.
		rawExpiresIn.Store("31557600")
		before := stsCalls.Load()
		tok1, err := rt.Token(ctx, "tenant-1", idRef)
		if err != nil {
			t.Fatalf("%s rejected valid 1-year expires_in=31557600: %v", idRef, err)
		}
		tok2, err := rt.Token(ctx, "tenant-1", idRef)
		if err != nil || tok2 != tok1 || stsCalls.Load() != before+1 {
			t.Fatalf("%s expected cached token reuse on second call: tok1=%q tok2=%q err=%v calls=%d",
				idRef, tok1, tok2, err, stsCalls.Load()-before)
		}
	}
}

func TestSafe_STSRejectsOpaqueJWTsAlgNoneAndMetadataEndpoints(t *testing.T) {
	for _, metaURL := range []string{
		"https://169.254.169.254/v1/token",
		"https://100.100.100.200/v1/token",
		"https://168.63.129.16/v1/token",
	} {
		_, err := connections.New(connections.Config{
			Identities: []connections.Identity{{
				ID: "sts", TenantID: "t1", Type: "gcp-wif-sts",
				Audience: "//iam.googleapis.com/x", SubjectTokenSource: "inbound_jwt",
				TokenURL: metaURL,
			}},
		}, nil)
		if err == nil {
			t.Fatalf("expected metadata endpoint %q to be rejected", metaURL)
		}
	}
	if _, err := connections.New(connections.Config{TokenCache: connections.TokenCacheConfig{MaxEntries: -1}}, nil); err == nil {
		t.Fatal("expected negative TokenCache.MaxEntries to fail closed")
	}

	if connections.IsCompactSignedJWT("aiplex_sk_opaque_secret") {
		t.Fatal("opaque key accepted as compact signed JWT")
	}
	if connections.IsCompactSignedJWT(makeCompactJWTForTest(t, "none", time.Now().Add(time.Hour))) {
		t.Fatal("alg=none JWT accepted as compact signed JWT")
	}
}
