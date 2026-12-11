package connections

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

func TestSubjectTokenCarrierRedactsAndRoundTrips(t *testing.T) {
	ctx := context.Background()
	if _, ok := SubjectTokenFromContext(ctx); ok {
		t.Fatal("expected empty context to have no SubjectToken")
	}
	secret := "eyJ.secret.caller-jwt"
	exp := time.Now().UTC().Add(10 * time.Minute).Truncate(time.Second)
	st := SubjectToken{PrincipalID: "principal-alice", Token: secret, ExpiresAt: exp}

	if strings.Contains(fmt.Sprintf("%v %#v", st, st), secret) {
		t.Fatal("SubjectToken formatted raw token")
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret) {
		t.Fatal("SubjectToken JSON-serialized raw token")
	}

	ctx = WithSubjectToken(ctx, st)
	got, ok := SubjectTokenFromContext(ctx)
	if !ok || got.PrincipalID != "principal-alice" || got.Token != secret || !got.ExpiresAt.Equal(exp) {
		t.Fatalf("unexpected SubjectToken round-trip: %+v ok=%v", got, ok)
	}
}

func TestRuntimeValidationForNewAdapters(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{
			name: "gcp-sa-impersonation missing email",
			cfg:  Config{Identities: []Identity{{ID: "id1", TenantID: "t1", Type: "gcp-sa-impersonation"}}},
		},
		{
			name: "gcp-sa-impersonation loopback denied without opt-in",
			cfg: Config{Identities: []Identity{{
				ID: "id1", TenantID: "t1", Type: "gcp-sa-impersonation",
				ServiceAccountEmail: "sa@proj.iam.gserviceaccount.com",
				IAMCredentialsURL:   "http://127.0.0.1:8080",
			}}},
		},
		{
			name: "gcp-wif-sts missing audience",
			cfg: Config{Identities: []Identity{{
				ID: "id1", TenantID: "t1", Type: "gcp-wif-sts", SubjectTokenSource: "inbound_jwt",
			}}},
		},
		{
			name: "gcp-wif-sts invalid subject_token_source",
			cfg: Config{Identities: []Identity{{
				ID: "id1", TenantID: "t1", Type: "gcp-wif-sts", Audience: "//iam.googleapis.com/x", SubjectTokenSource: "bogus",
			}}},
		},
		{
			name: "gcp-wif-sts token_env missing env ref",
			cfg: Config{Identities: []Identity{{
				ID: "id1", TenantID: "t1", Type: "gcp-wif-sts", Audience: "//iam.googleapis.com/x", SubjectTokenSource: "token_env",
			}}},
		},
		{
			name: "gcp-wif-sts endpoint outside network allowed origins",
			cfg: Config{
				Network: endpointpolicy.Config{AllowedOrigins: []string{"https://sts.googleapis.com"}},
				Identities: []Identity{{
					ID: "id1", TenantID: "t1", Type: "gcp-wif-sts",
					Audience: "//iam.googleapis.com/x", SubjectTokenSource: "inbound_jwt",
					TokenURL: "https://evil.example.com/token",
				}},
			},
		},
		{
			name: "azure-wif missing client id",
			cfg: Config{Identities: []Identity{{
				ID: "id1", TenantID: "t1", Type: "azure-wif", AzureTenantID: "tenant-guid", SubjectTokenSource: "inbound_jwt",
			}}},
		},
		{
			name: "aws-sts-web-identity missing region",
			cfg: Config{Identities: []Identity{{
				ID: "id1", TenantID: "t1", Type: "aws-sts-web-identity", AWSRoleARN: "arn:aws:iam::123456789012:role/test", SubjectTokenSource: "inbound_jwt",
			}}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.cfg, nil); err == nil {
				t.Fatalf("expected validation failure for %s", tc.name)
			}
		})
	}
}

func testCompactJWT(sub string) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payloadBytes, _ := json.Marshal(map[string]any{"sub": sub})
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sig := base64.RawURLEncoding.EncodeToString([]byte("sig-" + sub))
	return hdr + "." + payload + "." + sig
}

func TestGCPWIFSTSInboundJWTIsolationClampingAndChaining(t *testing.T) {
	var stsCalls atomic.Int32
	var iamCalls atomic.Int32

	triggerErrJWT := testCompactJWT("trigger-error")
	aliceJWT := testCompactJWT("alice-1")
	bobJWT := testCompactJWT("bob-1")
	shortJWT := testCompactJWT("short-1")

	var stsServer *httptest.Server
	var iamServer *httptest.Server

	stsServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stsCalls.Add(1)
		if r.Method != http.MethodPost {
			t.Fatalf("unexpected method %s", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("grant_type") != grantTypeTokenExchange ||
			r.Form.Get("requested_token_type") != requestedAccessTokenType ||
			r.Form.Get("audience") != "//iam.googleapis.com/locations/global/workforcePools/corp/providers/idp" {
			t.Fatalf("unexpected STS form: %v", r.Form)
		}
		subjectTok := r.Form.Get("subject_token")
		if subjectTok == triggerErrJWT {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"sts-%s","expires_in":3600}`, subjectTok)
	}))
	defer stsServer.Close()

	iamServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		iamCalls.Add(1)
		if r.Method != http.MethodPost {
			t.Fatalf("unexpected method %s", r.Method)
		}
		expectedPath := "/v1/projects/-/serviceAccounts/team-sa%40proj.iam.gserviceaccount.com:generateAccessToken"
		if r.URL.RawPath != "" && r.URL.RawPath != expectedPath {
			t.Fatalf("unexpected IAM path %q vs %q", r.URL.RawPath, r.URL.Path)
		}
		authz := r.Header.Get("Authorization")
		if !strings.HasPrefix(authz, "Bearer sts-") {
			t.Fatalf("unexpected IAM auth header: %q", authz)
		}
		var body struct {
			Delegates []string `json:"delegates"`
			Scope     []string `json:"scope"`
			Lifetime  string   `json:"lifetime"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.Delegates) != 1 || body.Delegates[0] != "projects/-/serviceAccounts/del@proj.iam.gserviceaccount.com" {
			t.Fatalf("unexpected delegates: %v", body.Delegates)
		}
		if body.Lifetime != "3600s" || len(body.Scope) != 1 || body.Scope[0] != "https://www.googleapis.com/auth/cloud-platform" {
			t.Fatalf("unexpected IAM body: %+v", body)
		}
		exp := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"accessToken":"sa-for-%s","expireTime":"%s"}`, strings.TrimPrefix(authz, "Bearer sts-"), exp)
	}))
	defer iamServer.Close()

	cfg := Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{stsServer.URL, iamServer.URL},
			AllowLoopback:  true,
		},
		Identities: []Identity{
			{
				ID:                  "wif-chained",
				TenantID:            "tenant-a",
				Type:                "gcp-wif-sts",
				Audience:            "//iam.googleapis.com/locations/global/workforcePools/corp/providers/idp",
				SubjectTokenSource:  "inbound_jwt",
				TokenURL:            stsServer.URL + "/v1/token",
				ServiceAccountEmail: "team-sa@proj.iam.gserviceaccount.com",
				Delegates:           []string{"projects/-/serviceAccounts/del@proj.iam.gserviceaccount.com"},
				IAMCredentialsURL:   iamServer.URL,
				AllowedOrigins:      []string{"https://aiplatform.googleapis.com"},
			},
			{
				ID:                 "wif-direct",
				TenantID:           "tenant-a",
				Type:               "gcp-wif-sts",
				Audience:           "//iam.googleapis.com/locations/global/workforcePools/corp/providers/idp",
				SubjectTokenSource: "inbound_jwt",
				TokenURL:           stsServer.URL + "/v1/token",
				AllowedOrigins:     []string{"https://aiplatform.googleapis.com"},
			},
		},
	}

	rt, err := New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Missing SubjectToken fails closed.
	if _, err := rt.Token(context.Background(), "tenant-a", "wif-chained"); err == nil {
		t.Fatal("expected failure without SubjectToken")
	}

	// Non-JWT opaque SubjectToken fails closed locally with 0 STS calls.
	for _, opaque := range []string{
		"aiplex_sk_opaque_secret_123",
		"ory_at_hydra_opaque.token",
		base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"alice"}`)) + ".sig",
	} {
		opaqueCtx := WithSubjectToken(context.Background(), SubjectToken{
			PrincipalID: "principal-opaque",
			Token:       opaque,
			ExpiresAt:   time.Now().UTC().Add(5 * time.Minute),
		})
		if _, err := rt.Token(opaqueCtx, "tenant-a", "wif-direct"); err == nil {
			t.Fatalf("expected opaque/unsigned token %q to be rejected", opaque)
		}
	}
	if stsCalls.Load() != 0 {
		t.Fatalf("expected 0 STS calls for rejected non-JWT tokens, got %d", stsCalls.Load())
	}

	// Expired SubjectToken fails closed.
	expiredCtx := WithSubjectToken(context.Background(), SubjectToken{
		PrincipalID: "principal-expired",
		Token:       testCompactJWT("expired"),
		ExpiresAt:   time.Now().UTC().Add(-time.Second),
	})
	if _, err := rt.Token(expiredCtx, "tenant-a", "wif-chained"); err == nil {
		t.Fatal("expected failure for expired SubjectToken")
	}

	// Upstream error must never leak raw subject token.
	errCtx := WithSubjectToken(context.Background(), SubjectToken{
		PrincipalID: "principal-err",
		Token:       triggerErrJWT,
		ExpiresAt:   time.Now().UTC().Add(5 * time.Minute),
	})
	if _, err := rt.Token(errCtx, "tenant-a", "wif-direct"); err == nil || strings.Contains(err.Error(), triggerErrJWT) {
		t.Fatalf("expected error without token leak, got: %v", err)
	}

	// Alice and Bob tokens must stay isolated in cache.
	aliceCtx := WithSubjectToken(context.Background(), SubjectToken{
		PrincipalID: "principal-alice",
		Token:       aliceJWT,
		ExpiresAt:   time.Now().UTC().Add(5 * time.Minute),
	})
	bobCtx := WithSubjectToken(context.Background(), SubjectToken{
		PrincipalID: "principal-bob",
		Token:       bobJWT,
		ExpiresAt:   time.Now().UTC().Add(5 * time.Minute),
	})

	tokAlice, err := rt.Token(aliceCtx, "tenant-a", "wif-chained")
	if err != nil || tokAlice != "sa-for-"+aliceJWT {
		t.Fatalf("alice token=%q err=%v", tokAlice, err)
	}
	tokAliceCached, err := rt.Token(aliceCtx, "tenant-a", "wif-chained")
	if err != nil || tokAliceCached != tokAlice {
		t.Fatalf("alice cached token=%q err=%v", tokAliceCached, err)
	}
	if stsCalls.Load() != 2 || iamCalls.Load() != 1 { // 1 error call + 1 alice call
		t.Fatalf("expected cache hit for alice, stsCalls=%d iamCalls=%d", stsCalls.Load(), iamCalls.Load())
	}

	tokBob, err := rt.Token(bobCtx, "tenant-a", "wif-chained")
	if err != nil || tokBob != "sa-for-"+bobJWT {
		t.Fatalf("bob token=%q err=%v", tokBob, err)
	}
	if stsCalls.Load() != 3 || iamCalls.Load() != 2 {
		t.Fatalf("expected separate STS/IAM calls for bob, stsCalls=%d iamCalls=%d", stsCalls.Load(), iamCalls.Load())
	}

	// Short caller expiry clamps cached lifetime so expired caller sessions do not reuse upstream 3600s token.
	var clockMu sync.Mutex
	fakeNow := time.Now().UTC()
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	rt.Now = clock
	shortCtx := WithSubjectToken(context.Background(), SubjectToken{
		PrincipalID: "principal-short",
		Token:       shortJWT,
		ExpiresAt:   clock().Add(80 * time.Millisecond),
	})
	tokShort, err := rt.Token(shortCtx, "tenant-a", "wif-direct")
	if err != nil || tokShort != "sts-"+shortJWT {
		t.Fatalf("short token=%q err=%v", tokShort, err)
	}
	clockMu.Lock()
	fakeNow = fakeNow.Add(100 * time.Millisecond)
	clockMu.Unlock()
	if _, err := rt.Token(shortCtx, "tenant-a", "wif-direct"); err == nil {
		t.Fatal("expected clamped caller session expiry to fail after caller expiry elapsed")
	}
}

func TestGCPSAImpersonationWithTokenEnvAndCaching(t *testing.T) {
	var calls atomic.Int32
	iamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer base-operator-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		exp := time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"accessToken":"impersonated-1","expireTime":"%s"}`, exp)
	}))
	defer iamServer.Close()

	t.Setenv("TEST_BASE_GCP_TOKEN", "base-operator-token")
	rt, err := New(Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{iamServer.URL},
			AllowLoopback:  true,
		},
		Identities: []Identity{{
			ID:                  "imp",
			TenantID:            "t1",
			Type:                "gcp-sa-impersonation",
			ServiceAccountEmail: "runner@proj.iam.gserviceaccount.com",
			TokenEnv:            "TEST_BASE_GCP_TOKEN",
			IAMCredentialsURL:   iamServer.URL,
			AllowedOrigins:      []string{"https://aiplatform.googleapis.com"},
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	tok1, err := rt.Token(context.Background(), "t1", "imp")
	if err != nil || tok1 != "impersonated-1" {
		t.Fatalf("tok1=%q err=%v", tok1, err)
	}
	tok2, err := rt.Token(context.Background(), "t1", "imp")
	if err != nil || tok2 != "impersonated-1" {
		t.Fatalf("tok2=%q err=%v", tok2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected cached impersonation token, got %d calls", calls.Load())
	}
}

func TestAzureWIFAndAWSSTSWebIdentity(t *testing.T) {
	var azureCalls atomic.Int32
	azureServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		azureCalls.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("grant_type") != "client_credentials" ||
			r.Form.Get("client_id") != "client-123" ||
			r.Form.Get("client_assertion_type") != clientAssertionTypeJWT ||
			r.Form.Get("scope") != defaultAzureScope ||
			r.Form.Get("client_assertion") == "" {
			t.Fatalf("unexpected Azure form: %v", r.Form)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"az-tok-%s","expires_in":1800}`, r.Form.Get("client_assertion"))
	}))
	defer azureServer.Close()

	callerOIDCJWT := testCompactJWT("caller-oidc")
	var awsCalls atomic.Int32
	awsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		awsCalls.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("Action") != "AssumeRoleWithWebIdentity" ||
			r.Form.Get("Version") != "2011-06-15" ||
			r.Form.Get("RoleArn") != "arn:aws:iam::123456789012:role/bedrock" ||
			r.Form.Get("WebIdentityToken") != callerOIDCJWT {
			t.Fatalf("unexpected AWS STS form: %v", r.Form)
		}
		exp := time.Now().UTC().Add(15 * time.Minute).Format(time.RFC3339)
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>AKIA_TEST</AccessKeyId><SecretAccessKey>SECRET_TEST</SecretAccessKey><SessionToken>SESS_TEST</SessionToken><Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`, exp)
	}))
	defer awsServer.Close()

	t.Setenv("TEST_ENV_ASSERTION", "env-jwt-assertion")

	rt, err := New(Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{azureServer.URL, awsServer.URL},
			AllowLoopback:  true,
		},
		Identities: []Identity{
			{
				ID:                 "az-wif",
				TenantID:           "t1",
				Type:               "azure-wif",
				AzureTenantID:      "tenant-guid",
				AzureClientID:      "client-123",
				SubjectTokenSource: "token_env",
				TokenEnv:           "TEST_ENV_ASSERTION",
				TokenURL:           azureServer.URL + "/oauth2/v2.0/token",
				AllowedOrigins:     []string{"https://example.openai.azure.com"},
			},
			{
				ID:                 "aws-wif",
				TenantID:           "t1",
				Type:               "aws-sts-web-identity",
				AWSRoleARN:         "arn:aws:iam::123456789012:role/bedrock",
				AWSRegion:          "us-west-2",
				SubjectTokenSource: "inbound_jwt",
				TokenURL:           awsServer.URL + "/",
				AllowedOrigins:     []string{"https://bedrock-runtime.us-west-2.amazonaws.com"},
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	azTok, err := rt.Token(context.Background(), "t1", "az-wif")
	if err != nil || azTok != "az-tok-env-jwt-assertion" {
		t.Fatalf("azTok=%q err=%v", azTok, err)
	}
	azTok2, err := rt.Token(context.Background(), "t1", "az-wif")
	if err != nil || azTok2 != azTok || azureCalls.Load() != 1 {
		t.Fatalf("expected cached azure token, calls=%d err=%v", azureCalls.Load(), err)
	}

	// Token() must reject aws-sts-web-identity as a non-bearer adapter.
	if _, err := rt.Token(context.Background(), "t1", "aws-wif"); err == nil {
		t.Fatal("expected Token() to reject aws-sts-web-identity")
	}

	callerExp := time.Now().UTC().Add(5 * time.Minute).Truncate(time.Second)
	awsCtx := WithSubjectToken(context.Background(), SubjectToken{
		PrincipalID: "principal-alice",
		Token:       callerOIDCJWT,
		ExpiresAt:   callerExp,
	})
	creds, region, err := rt.AWSCredentials(awsCtx, "t1", "aws-wif")
	if err != nil {
		t.Fatalf("AWSCredentials error: %v", err)
	}
	if creds.AccessKeyID != "AKIA_TEST" || creds.SecretAccessKey != "SECRET_TEST" || creds.SessionToken != "SESS_TEST" || region != "us-west-2" {
		t.Fatalf("unexpected AWS creds=%+v region=%q", creds, region)
	}
	if !creds.Expires.Equal(callerExp) {
		t.Fatalf("expected AWS credential expiry clamped to %v, got %v", callerExp, creds.Expires)
	}
	if _, _, err := rt.AWSCredentials(awsCtx, "t1", "aws-wif"); err != nil || awsCalls.Load() != 1 {
		t.Fatalf("expected cached AWS creds, calls=%d err=%v", awsCalls.Load(), err)
	}
}

func TestBoundedTokenCacheEvictsOldestAtCapacity(t *testing.T) {
	c := newBoundedTokenCache[string](3)
	now := time.Now().UTC()
	exp := now.Add(10 * time.Minute)
	c.put("k1", "v1", exp, exp, now)
	c.put("k2", "v2", exp, exp, now)
	c.put("k3", "v3", exp, exp, now)
	c.put("k4", "v4", exp, exp, now)
	if c.len() != 3 {
		t.Fatalf("expected cache len 3, got %d", c.len())
	}
	if _, ok := c.get("k1", now); ok {
		t.Fatal("expected oldest entry k1 to be evicted")
	}
	if v, ok := c.get("k4", now); !ok || v != "v4" {
		t.Fatalf("expected k4 present, got %q ok=%v", v, ok)
	}
}

func TestConnectionsSTSSecurityHardening(t *testing.T) {
	// F-06: Reject invalid AWSRegion, AzureTenantID, ServiceAccountEmail, and unsafe TokenURL/IAMCredentialsURL.
	badConfigs := []struct {
		name string
		cfg  Config
	}{
		{
			name: "invalid aws_region authority injection",
			cfg: Config{Identities: []Identity{{
				ID: "aws1", TenantID: "t1", Type: "aws-sts-web-identity",
				AWSRoleARN: "arn:aws:iam::123456789012:role/test", AWSRegion: "us-east-1.evil.com#",
				SubjectTokenSource: "inbound_jwt",
			}}},
		},
		{
			name: "invalid azure_tenant_id dotdot",
			cfg: Config{Identities: []Identity{{
				ID: "az1", TenantID: "t1", Type: "azure-wif",
				AzureTenantID: "..", AzureClientID: "cid", SubjectTokenSource: "inbound_jwt",
			}}},
		},
		{
			name: "invalid service_account_email dotdot",
			cfg: Config{Identities: []Identity{{
				ID: "imp1", TenantID: "t1", Type: "gcp-sa-impersonation",
				ServiceAccountEmail: "..", TokenEnv: "TEST_ENV",
			}}},
		},
		{
			name: "token_url query string",
			cfg: Config{Identities: []Identity{{
				ID: "gcp1", TenantID: "t1", Type: "gcp-wif-sts",
				Audience: "//iam.googleapis.com/x", SubjectTokenSource: "inbound_jwt",
				TokenURL: "https://sts.googleapis.com/v1/token?client_secret=1",
			}}},
		},
		{
			name: "token_url ipv6 zone id",
			cfg: Config{
				Network: endpointpolicy.Config{AllowLoopback: true},
				Identities: []Identity{{
					ID: "gcp2", TenantID: "t1", Type: "gcp-wif-sts",
					Audience: "//iam.googleapis.com/x", SubjectTokenSource: "inbound_jwt",
					TokenURL: "https://[fe80::1%25eth0]/token",
				}},
			},
		},
		{
			name: "token_url metadata ip",
			cfg: Config{Identities: []Identity{{
				ID: "gcp3", TenantID: "t1", Type: "gcp-wif-sts",
				Audience: "//iam.googleapis.com/x", SubjectTokenSource: "inbound_jwt",
				TokenURL: "https://169.254.169.254/sts",
			}}},
		},
	}
	for _, tc := range badConfigs {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.cfg, nil); err == nil {
				t.Fatalf("expected New() to reject %s", tc.name)
			}
		})
	}

	// F-06: Runtime.httpClient() when AllowedOrigins is empty must ignore HTTPS_PROXY/HTTP_PROXY and block metadata/loopback when disallowed.
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxySrv.Close()
	t.Setenv("HTTP_PROXY", proxySrv.URL)
	t.Setenv("HTTPS_PROXY", proxySrv.URL)

	var iamCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := iamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, ":generateAccessToken") {
			exp := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
			fmt.Fprintf(w, `{"accessToken":"impersonated-%d","expireTime":%q}`, n, exp)
			return
		}
		fmt.Fprintf(w, `{"access_token":"sts-%d","expires_in":3600}`, n)
	}))
	defer srv.Close()

	// Without AllowLoopback, httpClient() DialContext refuses dialing loopback even if HTTPS URL resolves to 127.0.0.1.
	rtNoLoopback, err := New(Config{
		Identities: []Identity{{
			ID: "gcp-https-loopback", TenantID: "t1", Type: "gcp-wif-sts",
			Audience: "//iam.googleapis.com/x", SubjectTokenSource: "inbound_jwt",
			TokenURL: "https://" + strings.TrimPrefix(srv.URL, "http://") + "/sts",
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctxValid := WithSubjectToken(context.Background(), SubjectToken{
		PrincipalID: "p-alice", Token: testCompactJWT("alice-loopback"), ExpiresAt: time.Now().UTC().Add(5 * time.Minute),
	})
	if _, err := rtNoLoopback.Token(ctxValid, "t1", "gcp-https-loopback"); err == nil {
		t.Fatal("expected httpClient without AllowLoopback to block loopback dial")
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("httpClient used ambient proxy (%d hits)", proxyHits.Load())
	}

	// With AllowLoopback=true and empty AllowedOrigins, loopback server works without hitting ambient HTTP_PROXY.
	rtLoopback, err := New(Config{
		Network: endpointpolicy.Config{AllowLoopback: true},
		Identities: []Identity{
			{
				ID: "wif", TenantID: "t1", Type: "gcp-wif-sts",
				Audience: "//iam.googleapis.com/x", SubjectTokenSource: "inbound_jwt",
				TokenURL: srv.URL + "/sts",
			},
			{
				ID: "imp", TenantID: "t1", Type: "gcp-sa-impersonation",
				ServiceAccountEmail: "sa@proj.iam.gserviceaccount.com",
				TokenEnv:            "TEST_IMP_ROTATE_TOKEN",
				IAMCredentialsURL:   srv.URL,
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// F-07: inbound_jwt with zero ExpiresAt must fail closed.
	ctxZeroExp := WithSubjectToken(context.Background(), SubjectToken{
		PrincipalID: "p-zero", Token: testCompactJWT("zero-exp"), ExpiresAt: time.Time{},
	})
	if _, err := rtLoopback.Token(ctxZeroExp, "t1", "wif"); err == nil || !strings.Contains(err.Error(), "verified expiry") {
		t.Fatalf("expected zero-ExpiresAt inbound_jwt to fail closed, got: %v", err)
	}

	// F-07: Rotating TokenEnv for gcp-sa-impersonation must miss old cache entry and re-exchange.
	t.Setenv("TEST_IMP_ROTATE_TOKEN", "base-token-v1")
	imp1, err := rtLoopback.Token(context.Background(), "t1", "imp")
	if err != nil {
		t.Fatalf("imp v1 failed: %v", err)
	}
	t.Setenv("TEST_IMP_ROTATE_TOKEN", "base-token-v2")
	imp2, err := rtLoopback.Token(context.Background(), "t1", "imp")
	if err != nil {
		t.Fatalf("imp v2 failed: %v", err)
	}
	if imp1 == imp2 {
		t.Fatalf("expected new impersonated token after TokenEnv rotation, got identical %q", imp1)
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("httpClient used ambient proxy (%d hits)", proxyHits.Load())
	}
}

func TestConfigurableTokenLifetimeBaseScopesAndTokenCache(t *testing.T) {
	// Reject invalid token_lifetime, base_scopes, and negative token_cache bounds.
	for _, bad := range []Config{
		{Identities: []Identity{{ID: "i1", TenantID: "t1", Type: "bearer-env", TokenEnv: "E", TokenLifetime: "0s"}}},
		{Identities: []Identity{{ID: "i1", TenantID: "t1", Type: "bearer-env", TokenEnv: "E", TokenLifetime: "43201s"}}},
		{Identities: []Identity{{ID: "i1", TenantID: "t1", Type: "bearer-env", TokenEnv: "E", TokenLifetime: "1h"}}},
		{Identities: []Identity{{ID: "i1", TenantID: "t1", Type: "bearer-env", TokenEnv: "E", BaseScopes: []string{"bad scope"}}}},
		{TokenCache: TokenCacheConfig{MaxEntries: -1}},
		{TokenCache: TokenCacheConfig{RefreshLead: -time.Second}},
		{TokenCache: TokenCacheConfig{MaxResponseBytes: -1}},
	} {
		if _, err := New(bad, nil); err == nil {
			t.Fatalf("expected invalid config %+v to fail validation", bad)
		}
	}

	var gotSTSScope, gotIAMLifetime, gotAWSDur string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v1/token"):
			_ = r.ParseForm()
			gotSTSScope = r.Form.Get("scope")
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"access_token":"sts-base","expires_in":1800}`)
		case strings.HasSuffix(r.URL.Path, ":generateAccessToken"):
			var body struct {
				Lifetime string `json:"lifetime"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotIAMLifetime = body.Lifetime
			exp := time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"accessToken":"sa-short","expireTime":%q}`, exp)
		case r.URL.Path == "/aws-sts":
			_ = r.ParseForm()
			gotAWSDur = r.Form.Get("DurationSeconds")
			exp := time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>AKIA_GOV</AccessKeyId><SecretAccessKey>SEC</SecretAccessKey><SessionToken>TOK</SessionToken><Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`, exp)
		}
	}))
	defer srv.Close()

	rt, err := New(Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{srv.URL},
			AllowLoopback:  true,
		},
		TokenCache: TokenCacheConfig{
			MaxEntries:       16,
			RefreshLead:      10 * time.Second,
			MaxResponseBytes: 8192,
		},
		Identities: []Identity{
			{
				ID:                  "wif-custom",
				TenantID:            "t1",
				Type:                "gcp-wif-sts",
				Audience:            "//iam.googleapis.com/locations/global/workforcePools/p/providers/idp",
				SubjectTokenSource:  "inbound_jwt",
				TokenURL:            srv.URL + "/v1/token",
				IAMCredentialsURL:   srv.URL,
				ServiceAccountEmail: "sa@proj.iam.gserviceaccount.com",
				BaseScopes:          []string{"https://www.googleapis.com/auth/iam"},
				Scopes:              []string{"https://www.googleapis.com/auth/aiplatform"},
				TokenLifetime:       "1800s",
				AllowedOrigins:      []string{"https://aiplatform-psc.p.googleapis.com"},
			},
			{
				ID:                 "aws-iso",
				TenantID:           "t1",
				Type:               "aws-sts-web-identity",
				AWSRoleARN:         "arn:aws-iso:iam::123456789012:role/bedrock",
				AWSRegion:          "us-iso-east-1",
				SubjectTokenSource: "inbound_jwt",
				TokenURL:           srv.URL + "/aws-sts",
				TokenLifetime:      "1800s",
				AllowedOrigins:     []string{"https://bedrock-runtime.us-iso-east-1.c2s.ic.gov"},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := WithSubjectToken(context.Background(), SubjectToken{
		PrincipalID: "p-alice",
		Token:       testCompactJWT("alice-custom"),
		ExpiresAt:   time.Now().UTC().Add(10 * time.Minute),
	})
	tok, err := rt.Token(ctx, "t1", "wif-custom")
	if err != nil || tok != "sa-short" {
		t.Fatalf("Token wif-custom = %q, %v", tok, err)
	}
	if gotSTSScope != "https://www.googleapis.com/auth/iam" || gotIAMLifetime != "1800s" {
		t.Fatalf("got STS scope=%q IAM lifetime=%q", gotSTSScope, gotIAMLifetime)
	}

	if _, _, err := rt.AWSCredentials(ctx, "t1", "aws-iso"); err != nil || gotAWSDur != "1800" {
		t.Fatalf("AWSCredentials aws-iso err=%v DurationSeconds=%q", err, gotAWSDur)
	}
}
