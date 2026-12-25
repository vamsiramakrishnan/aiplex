//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout/extproc"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/structpb"
)

type qualMockOAuthState struct {
	mu           sync.Mutex
	codeToUser   map[string]string
	refreshToken map[string]int
	revokedUsers map[string]bool
	nextSeq      int
}

func startQualMockOAuthServer(t *testing.T) (*httptest.Server, *qualMockOAuthState) {
	t.Helper()
	st := &qualMockOAuthState{
		codeToUser:   map[string]string{},
		refreshToken: map[string]int{},
		revokedUsers: map[string]bool{},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorize":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok")
		case "/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.Form.Get("grant_type") {
			case "authorization_code":
				code := r.Form.Get("code")
				st.mu.Lock()
				user := st.codeToUser[code]
				delete(st.codeToUser, code)
				if user == "" {
					user = "unknown"
				}
				st.nextSeq++
				seq := st.nextSeq
				expiresIn := 3600
				if strings.HasPrefix(code, "short-") {
					// Inside OAuthBroker's refresh lead window so next upstream call refreshes immediately.
					expiresIn = 1
				}
				st.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  fmt.Sprintf("%s-access-%d", user, seq),
					"refresh_token": fmt.Sprintf("%s-refresh-1", user),
					"token_type":    "Bearer",
					"expires_in":    expiresIn,
				})
			case "refresh_token":
				rt := r.Form.Get("refresh_token")
				user, _, _ := strings.Cut(rt, "-refresh-")
				st.mu.Lock()
				revoked := st.revokedUsers[user]
				st.refreshToken[user]++
				seq := st.refreshToken[user] + 100
				st.mu.Unlock()
				if revoked || user == "" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"refresh token revoked"}`)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  fmt.Sprintf("%s-access-refreshed-%d", user, seq),
					"refresh_token": rt,
					"token_type":    "Bearer",
					"expires_in":    3600,
				})
			default:
				http.Error(w, `{"error":"unsupported_grant_type"}`, http.StatusBadRequest)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

func startQualIsolatedStack(t *testing.T, extraOrigins []string, extraEnv []string, opts ...stackOption) *env {
	t.Helper()
	return start(t, append([]stackOption{func(o *devstack.Options) {
		o.Quota = true
		o.ExtraOrigins = append([]string(nil), extraOrigins...)
		o.Env = append([]string(nil), extraEnv...)
	}}, opts...)...)
}

func TestEnterpriseQualificationDelegatedOAuthIsolationAndRefresh(t *testing.T) {
	oauthSrv, oauthState := startQualMockOAuthServer(t)

	var seenMu sync.Mutex
	seenByCaller := map[string][]string{}
	modelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		caller := "unknown"
		if strings.Contains(string(rawBody), "from-alice") || strings.Contains(string(rawBody), "recovered") {
			caller = "alice"
		} else if strings.Contains(string(rawBody), "from-bob") {
			caller = "bob"
		}
		authHdr := r.Header.Get("Authorization")
		seenMu.Lock()
		seenByCaller[caller] = append(seenByCaller[caller], authHdr)
		seenMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14}}`)
	}))
	defer modelSrv.Close()

	connPath := filepath.Join(t.TempDir(), "connections.json")
	if err := os.WriteFile(connPath, mustMarshalJSON(t, map[string]any{
		"network": map[string]any{
			"allow_loopback":  true,
			"allowed_origins": []string{oauthSrv.URL, modelSrv.URL},
		},
		"identities": []map[string]any{
			{
				"id":                "delegated-oauth-id",
				"tenant_id":         devstack.DevTenant,
				"type":              "delegated-oauth",
				"oauth_profile_ref": "corp-ws",
				"allowed_origins":   []string{modelSrv.URL},
			},
		},
	}), 0o600); err != nil {
		t.Fatal(err)
	}

	quotaPath := filepath.Join(filepath.Dir(connPath), "quota.json")
	quotaDoc := buildBAICVertexQuotaDoc(devstack.DevTenant)
	hostDoc := quotaDoc["host"].(map[string]any)
	hostDoc["bindings"] = append(hostDoc["bindings"].([]any), map[string]any{
		"id": "b-oauth-gen", "tenant_id": devstack.DevTenant, "plane": "llmplex", "resource_id": "oauth-genai",
		"operation_id": "models.generateContent", "provider": "google", "billing_account": "qual-proj", "region": "us-central1",
		"model": "gemini-2.5-flash", "profile": "request-count", "funding_account_id": "dev", "meters": map[string]string{"requests": "requests"},
	})
	if err := os.WriteFile(quotaPath, mustMarshalJSON(t, quotaDoc), 0o600); err != nil {
		t.Fatal(err)
	}

	e := startQualIsolatedStack(t,
		[]string{oauthSrv.URL, modelSrv.URL},
		[]string{
			"AIPLEX_CONNECTIONS_FILE=" + connPath,
			"AIPLEX_QUOTA_FILE=" + quotaPath,
			"AIPLEX_TOOL_SECRET_WS_CLIENT_SECRET=ws-secret-value-not-leaked",
		},
		oneProcess, // Development keeps these sessions in memory.
	)

	// Register delegated OAuth profile with strict PKCE.
	profBody := mustMarshalJSONString(t, map[string]any{
		"id":                     "corp-ws",
		"display_name":           "Corporate OAuth",
		"issuer":                 oauthSrv.URL,
		"authorization_endpoint": oauthSrv.URL + "/authorize",
		"token_endpoint":         oauthSrv.URL + "/token",
		"client_id":              "qual-client",
		"client_secret_ref":      "ws-client-secret",
		"scopes":                 []string{"openid", "email"},
		"redirect_uris":          []string{"https://app.example.test/cb"},
		"pkce_required":          true,
		"access_type_offline":    true,
	})
	if r := e.do("PUT", "/api/v1/identity/oauth-profiles/corp-ws", profBody, append(e.auth(), "If-Match", `"0"`)...); r.Status != http.StatusCreated && r.Status != http.StatusOK {
		t.Fatalf("PUT oauth profile = %d %s", r.Status, r.Body)
	}

	// Configure google-genai Vertex surface referencing delegated-oauth-id and access point.
	ops, err := modelapi.SelectOperations("models.generateContent")
	if err != nil {
		t.Fatal(err)
	}
	surfBody := mustMarshalJSONString(t, map[string]any{
		"identity_ref": "delegated-oauth-id",
		"surface": map[string]any{
			"id":          "oauth-genai",
			"protocol":    modelapi.ProtocolGoogleGenAI,
			"origin":      modelSrv.URL,
			"api_version": "v1beta1",
			"project":     "qual-proj",
			"location":    "us-central1",
			"publisher":   "google",
			"models":      []string{"gemini-2.5-flash"},
			"operations":  ops,
		},
	})
	if r := e.do("PUT", "/api/v1/llm/surfaces/oauth-genai", surfBody, e.auth()...); r.Status != http.StatusOK && r.Status != http.StatusCreated {
		t.Fatalf("PUT surface = %d %s", r.Status, r.Body)
	}
	apBody := mustMarshalJSONString(t, map[string]any{
		"id":           "ap-oauth",
		"caller_kinds": []string{"user"},
		"models": []map[string]any{{
			"name":         "gemini-2.5-flash",
			"surface_ref":  "oauth-genai",
			"native_model": "gemini-2.5-flash",
		}},
	})
	if r := e.do("PUT", "/api/v1/access-points/ap-oauth", apBody, e.auth()...); r.Status != http.StatusOK && r.Status != http.StatusCreated {
		t.Fatalf("PUT access-point = %d %s", r.Status, r.Body)
	}

	mintUser := func(sub string) (string, string) {
		tok, err := e.stack.Issuer.Mint(map[string]any{"sub": sub, "email": sub + "@example.test", "groups": []string{"eng"}}, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		pid := auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, sub)
		e.mustCLI("agents", "user-scopes", "set", pid, "--scopes", "llm:model:gemini-2.5-flash,llm:surface:oauth-genai:*")
		return tok, pid
	}
	aliceTok, _ := mintUser("alice")
	bobTok, _ := mintUser("bob")

	completePKCE := func(tok, user, codePrefix string) string {
		r := e.do("POST", "/api/v1/identity/oauth-profiles/corp-ws/authorize", `{"redirect_uri":"https://app.example.test/cb"}`, bearer(tok)...)
		if r.Status != http.StatusOK {
			t.Fatalf("authorize %s = %d %s", user, r.Status, r.Body)
		}
		var start struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal([]byte(r.Body), &start); err != nil {
			t.Fatal(err)
		}
		code := codePrefix + user
		oauthState.mu.Lock()
		oauthState.codeToUser[code] = user
		oauthState.mu.Unlock()
		return start.State
	}

	// Bob cannot steal Alice's pending state.
	aliceState := completePKCE(aliceTok, "alice", "short-")
	if hijack := e.do("POST", "/api/v1/identity/oauth-profiles/corp-ws/callback", mustMarshalJSONString(t, map[string]string{
		"code":  "short-alice",
		"state": aliceState,
	}), bearer(bobTok)...); hijack.Status == http.StatusOK {
		t.Fatalf("cross-user PKCE state hijack unexpectedly succeeded: %s", hijack.Body)
	}
	if cb := e.do("POST", "/api/v1/identity/oauth-profiles/corp-ws/callback", mustMarshalJSONString(t, map[string]string{
		"code":  "short-alice",
		"state": aliceState,
	}), bearer(aliceTok)...); cb.Status != http.StatusOK {
		t.Fatalf("alice callback = %d %s", cb.Status, cb.Body)
	}

	bobState := completePKCE(bobTok, "bob", "long-")
	if cb := e.do("POST", "/api/v1/identity/oauth-profiles/corp-ws/callback", mustMarshalJSONString(t, map[string]string{
		"code":  "long-bob",
		"state": bobState,
	}), bearer(bobTok)...); cb.Status != http.StatusOK {
		t.Fatalf("bob callback = %d %s", cb.Status, cb.Body)
	}

	// Alice's short-lived token (expires_in=1s) must auto-refresh before dispatch; Bob keeps bob-access-*.
	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			r := e.do("POST", "/ap/ap-oauth/v1beta/models/gemini-2.5-flash:generateContent", `{"contents":[{"parts":[{"text":"from-alice"}]}]}`,
				"Authorization", "Bearer "+aliceTok, "Content-Type", "application/json")
			if r.Status != http.StatusOK {
				errs <- fmt.Sprintf("alice[%d]=%d %s", n, r.Status, r.Body)
			}
		}(i)
		go func(n int) {
			defer wg.Done()
			r := e.do("POST", "/ap/ap-oauth/v1beta/models/gemini-2.5-flash:generateContent", `{"contents":[{"parts":[{"text":"from-bob"}]}]}`,
				"Authorization", "Bearer "+bobTok, "Content-Type", "application/json")
			if r.Status != http.StatusOK {
				errs <- fmt.Sprintf("bob[%d]=%d %s", n, r.Status, r.Body)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}

	seenMu.Lock()
	aliceHdrs := append([]string(nil), seenByCaller["alice"]...)
	bobHdrs := append([]string(nil), seenByCaller["bob"]...)
	unknownHdrs := append([]string(nil), seenByCaller["unknown"]...)
	seenMu.Unlock()
	if len(aliceHdrs) != 6 || len(bobHdrs) != 6 || len(unknownHdrs) != 0 {
		t.Fatalf("unexpected call counts: alice=%d bob=%d unknown=%d", len(aliceHdrs), len(bobHdrs), len(unknownHdrs))
	}
	oauthState.mu.Lock()
	aliceRefreshes, bobRefreshes := oauthState.refreshToken["alice"], oauthState.refreshToken["bob"]
	oauthState.mu.Unlock()
	if aliceRefreshes != 1 || bobRefreshes != 0 {
		t.Fatalf("expected only one refresh for Alice, got alice=%d bob=%d", aliceRefreshes, bobRefreshes)
	}
	for _, h := range aliceHdrs {
		if h != aliceHdrs[0] || !strings.HasPrefix(h, "Bearer alice-access-refreshed-") {
			t.Fatal("Alice's concurrent calls must share her refreshed credential")
		}
	}
	for _, h := range bobHdrs {
		if h != bobHdrs[0] || !strings.HasPrefix(h, "Bearer bob-access-") {
			t.Fatal("Bob's concurrent calls must retain his own credential")
		}
	}

	// Revoke Alice's session and assert fail-closed 401 DELEGATED_OAUTH_REQUIRED + WWW-Authenticate, then recover via re-auth.
	if del := e.do("DELETE", "/api/v1/identity/oauth-profiles/corp-ws/session", "", bearer(aliceTok)...); del.Status != http.StatusNoContent && del.Status != http.StatusOK {
		t.Fatalf("DELETE session = %d %s", del.Status, del.Body)
	}
	unauth := e.do("POST", "/ap/ap-oauth/v1beta/models/gemini-2.5-flash:generateContent", `{"contents":[{"parts":[{"text":"after-revoke"}]}]}`,
		"Authorization", "Bearer "+aliceTok, "Content-Type", "application/json")
	www := unauth.Header.Get("WWW-Authenticate")
	if unauth.Status != http.StatusUnauthorized ||
		!strings.Contains(www, `error="delegated_oauth_required"`) ||
		!strings.Contains(www, `oauth_profile_ref="corp-ws"`) ||
		unauth.Header.Get("X-Aiplex-Error-Code") != "DELEGATED_OAUTH_REQUIRED" ||
		!strings.Contains(unauth.Body, "/api/v1/identity/oauth-profiles/corp-ws/authorize") {
		t.Fatalf("expected 401 delegated_oauth_required, got status=%d code=%q www=%q body=%s",
			unauth.Status, unauth.Header.Get("X-Aiplex-Error-Code"), www, unauth.Body)
	}
	notContains(t, unauth.Body+unauth.Header.Get("WWW-Authenticate"), "ws-secret-value-not-leaked", "must not leak client secret on 401")

	aliceState2 := completePKCE(aliceTok, "alice", "long-")
	if cb := e.do("POST", "/api/v1/identity/oauth-profiles/corp-ws/callback", mustMarshalJSONString(t, map[string]string{
		"code":  "long-alice",
		"state": aliceState2,
	}), bearer(aliceTok)...); cb.Status != http.StatusOK {
		t.Fatalf("alice recovery callback = %d %s", cb.Status, cb.Body)
	}
	recovered := e.do("POST", "/ap/ap-oauth/v1beta/models/gemini-2.5-flash:generateContent", `{"contents":[{"parts":[{"text":"recovered"}]}]}`,
		"Authorization", "Bearer "+aliceTok, "Content-Type", "application/json", "X-Qual-Caller", "alice")
	if recovered.Status != http.StatusOK {
		t.Fatalf("alice recovery request = %d %s", recovered.Status, recovered.Body)
	}
	seenMu.Lock()
	defer seenMu.Unlock()
	if len(seenByCaller["unknown"]) != 0 || len(seenByCaller["bob"]) != 6 || len(seenByCaller["alice"]) != 7 {
		t.Fatal("only the reauthorized request should reach the provider")
	}
	if h := seenByCaller["alice"][6]; !strings.HasPrefix(h, "Bearer alice-access-") || strings.Contains(h, "refreshed") {
		t.Fatal("reauthorization did not install a fresh credential")
	}
}

type baicVertexCapture struct {
	backend string
	ua      string
	apiCli  string
	marker  string
}

func TestEnterpriseQualificationBAICPoolSpilloverSelfServiceTopUpAndFinOps(t *testing.T) {
	var capMu sync.Mutex
	var captures []baicVertexCapture
	record := func(backend string, r *http.Request) {
		path, auth := "/v1beta/projects/qual-proj/locations/global:generateContent", "Bearer baic-secret-1"
		if backend == "vertex-payg" {
			path, auth = "/v1beta1/projects/qual-proj/locations/us-central1/publishers/google/models/gemini-2.5-pro:generateContent", "Bearer vertex-secret-1"
		}
		if r.Method != http.MethodPost || r.URL.Path != path || r.Header.Get("Authorization") != auth {
			t.Errorf("%s received the wrong method, path (%s) or credential", backend, r.URL.Path)
		}
		var body struct {
			Contents []struct {
				Parts []struct{ Text string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Contents) != 1 || len(body.Contents[0].Parts) != 1 {
			t.Errorf("%s: missing synthetic request marker", backend)
			return
		}
		capMu.Lock()
		captures = append(captures, baicVertexCapture{
			backend: backend,
			ua:      r.Header.Get("User-Agent"),
			apiCli:  r.Header.Get("X-Goog-Api-Client"),
			marker:  body.Contents[0].Parts[0].Text,
		})
		capMu.Unlock()
	}

	baicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("baic-primary", r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"response":{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"from-baic"}]}}],"modelVersion":"gemini-2.5-pro-001","usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14}}}`)
	}))
	defer baicSrv.Close()

	vertexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("vertex-payg", r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"from-vertex"}]}}],"modelVersion":"gemini-2.5-pro-001","usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14}}`)
	}))
	defer vertexSrv.Close()

	dir := t.TempDir()
	connPath := filepath.Join(dir, "connections.json")
	if err := os.WriteFile(connPath, mustMarshalJSON(t, map[string]any{
		"network": map[string]any{"allow_loopback": true, "allowed_origins": []string{baicSrv.URL, vertexSrv.URL}},
		"identities": []map[string]any{
			{"id": "baic-cred", "tenant_id": devstack.DevTenant, "type": "bearer-env", "token_env": "QUAL_BAIC_TOKEN", "allowed_origins": []string{baicSrv.URL}},
			{"id": "vertex-cred", "tenant_id": devstack.DevTenant, "type": "bearer-env", "token_env": "QUAL_VERTEX_TOKEN", "allowed_origins": []string{vertexSrv.URL}},
		},
	}), 0o600); err != nil {
		t.Fatal(err)
	}

	quotaPath := filepath.Join(dir, "quota.json")
	quotaDoc := buildBAICVertexQuotaDoc(devstack.DevTenant)
	if err := os.WriteFile(quotaPath, mustMarshalJSON(t, quotaDoc), 0o600); err != nil {
		t.Fatal(err)
	}

	saltHex := make([]byte, 32)
	_, _ = rand.Read(saltHex)
	e := start(t, func(o *devstack.Options) {
		o.Quota = true
		o.ExtraOrigins = []string{baicSrv.URL, vertexSrv.URL}
		o.Env = []string{
			"AIPLEX_STORAGE_BACKEND=sqlite", "AIPLEX_SQLITE_PATH=" + filepath.Join(dir, "spillover.db"),
			"AIPLEX_CONNECTIONS_FILE=" + connPath,
			"AIPLEX_QUOTA_FILE=" + quotaPath,
			"QUAL_BAIC_TOKEN=baic-secret-1",
			"QUAL_VERTEX_TOKEN=vertex-secret-1",
			"AIPLEX_SELF_SERVICE_TOPUP_URL=https://portal.example.test/me/budgets",
			"AIPLEX_USAGE_MASK_SALT=" + fmt.Sprintf("%x", saltHex),
		}
	})

	// Register surfaces and AP.
	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	genaiOps, err := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	if err != nil {
		t.Fatal(err)
	}
	putSurface := func(id string, spec map[string]any) {
		r := e.do("PUT", "/api/v1/llm/surfaces/"+id, mustMarshalJSONString(t, spec), e.auth()...)
		if r.Status != http.StatusOK && r.Status != http.StatusCreated {
			t.Fatalf("PUT surface %s = %d %s", id, r.Status, r.Body)
		}
	}
	putSurface("baic-primary", map[string]any{
		"identity_ref": "baic-cred",
		"surface": map[string]any{
			"id": "baic-primary", "protocol": modelapi.ProtocolBusinessAICode, "origin": baicSrv.URL,
			"api_version": "v1beta", "project": "qual-proj", "location": "global",
			"models": []string{"gemini-2.5-pro"}, "operations": baicOps,
			"business_ai_code": map[string]any{
				"user_tier":     "gcp-ge-standard-tier",
				"billing_mode":  modelapi.BusinessAICodeBillingModeIncludedPool,
				"allow_overage": false,
			},
		},
	})
	putSurface("vertex-payg", map[string]any{
		"identity_ref": "vertex-cred",
		"surface": map[string]any{
			"id": "vertex-payg", "protocol": modelapi.ProtocolGoogleGenAI, "origin": vertexSrv.URL,
			"api_version": "v1beta1", "project": "qual-proj", "location": "us-central1", "publisher": "google",
			"models": []string{"gemini-2.5-pro"}, "operations": genaiOps,
			"model_capabilities": map[string]any{
				"gemini-2.5-pro": map[string]any{"input_token_limit": 2000000, "output_token_limit": 65536, "thinking_supported": true, "default_tier": "pro"},
			},
		},
	})

	apBody := mustMarshalJSONString(t, map[string]any{
		"id":           "ap-enterprise",
		"caller_kinds": []string{"user"},
		"models": []map[string]any{{
			"name": "gemini-2.5-pro",
			"backends": []map[string]any{
				{"surface_ref": "baic-primary", "native_model": "gemini-2.5-pro", "priority": 1},
				{"surface_ref": "vertex-payg", "native_model": "gemini-2.5-pro", "priority": 2},
			},
			"routing": map[string]any{
				"strategy": "priority",
				"retry":    map[string]any{"max_attempts": 1},
				"fallback": map[string]any{"on_quota_denied": "next_backend"},
			},
		}},
	})
	if r := e.do("PUT", "/api/v1/access-points/ap-enterprise", apBody, e.auth()...); r.Status != http.StatusOK && r.Status != http.StatusCreated {
		t.Fatalf("PUT ap-enterprise = %d %s", r.Status, r.Body)
	}

	// Put 20% contract discount on vertex-payg ($0.001 gross -> $0.0008 net).
	now := time.Now().UTC()
	discBody := mustMarshalJSONString(t, map[string]any{
		"id":             "vertex-20pct",
		"surface_id":     "vertex-payg",
		"discount_pct":   "20",
		"effective_from": now.Add(-time.Hour).Format(time.RFC3339),
		"effective_to":   now.Add(24 * time.Hour).Format(time.RFC3339),
	})
	if r := e.do("PUT", "/api/v1/usage/discounts/vertex-20pct", discBody, append(e.auth(), "If-Match", `"0"`)...); r.Status != http.StatusOK && r.Status != http.StatusCreated {
		t.Fatalf("PUT discount = %d %s", r.Status, r.Body)
	}

	// Put two budgets for group eng: pool-1p (1 request on baic-primary) and payg-1p ($0.0008 net on vertex-payg).
	putBudget := func(id string, b map[string]any) {
		r := e.do("PUT", "/api/v1/budgets/"+id, mustMarshalJSONString(t, b), append(e.auth(), "If-Match", `"0"`)...)
		if r.Status != http.StatusOK && r.Status != http.StatusCreated {
			t.Fatalf("PUT budget %s = %d %s", id, r.Status, r.Body)
		}
	}
	putBudget("pool-1p", map[string]any{
		"id": "pool-1p", "partition": "per_principal",
		"limit":   map[string]any{"unit": "requests", "amount": "1"},
		"window":  map[string]any{"kind": "tumbling", "hours": 24, "anchor": now.Add(-time.Hour).Format(time.RFC3339)},
		"members": map[string]any{"groups": []map[string]string{{"source": auth.MembershipSource(e.stack.IssuerURL, devstack.DevPoolID), "id": "eng"}}, "surfaces": []string{"baic-primary"}},
	})
	putBudget("payg-1p", map[string]any{
		"id": "payg-1p", "partition": "per_principal", "on_unknown_cost": "deny", "metering_basis": "net",
		"limit":   map[string]any{"unit": "cost", "currency": "USD", "amount": "0.0008"},
		"window":  map[string]any{"kind": "tumbling", "hours": 24, "anchor": now.Add(-time.Hour).Format(time.RFC3339)},
		"members": map[string]any{"groups": []map[string]string{{"source": auth.MembershipSource(e.stack.IssuerURL, devstack.DevPoolID), "id": "eng"}}, "surfaces": []string{"vertex-payg"}},
	})

	aliceTok, err := e.stack.Issuer.Mint(map[string]any{"sub": "alice", "email": "alice@example.test", "groups": []string{"eng"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	alicePID := auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, "alice")
	e.mustCLI("agents", "user-scopes", "set", alicePID, "--scopes", "llm:model:gemini-2.5-pro,llm:surface:baic-primary:*,llm:surface:vertex-payg:*")

	// Also mint finops_viewer caller via role binding (pinned to devstack federated issuer/pool).
	rbBody := mustMarshalJSONString(t, map[string]any{
		"id": "finops-viewers", "group": "finops", "role": "finops_viewer",
		"provider": e.stack.IssuerURL, "pool_id": devstack.DevPoolID,
	})
	if r := e.do("POST", "/api/v1/iam/role-bindings", rbBody, e.auth()...); r.Status != http.StatusCreated && r.Status != http.StatusOK {
		t.Fatalf("POST finops role binding = %d %s", r.Status, r.Body)
	}
	finopsTok, err := e.stack.Issuer.Mint(map[string]any{"sub": "carol-finops", "email": "carol@example.test", "groups": []string{"finops"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	requests := make(map[string]string)
	invoke := func(marker string) httpResp {
		r := e.do("POST", "/ap/ap-enterprise/v1beta/models/gemini-2.5-pro:generateContent",
			fmt.Sprintf(`{"contents":[{"parts":[{"text":%q}]}]}`, marker),
			"Authorization", "Bearer "+aliceTok, "X-Client-Request-Id", marker,
			"User-Agent", "Antigravity-IDE/1.9.0", "X-Goog-Api-Client", "antigravity-sdk/1.9.0")
		id := r.Header.Get("X-Aiplex-Request-Id")
		if id == "" || requests[id] != "" {
			t.Fatalf("%s: missing or repeated server request ID", marker)
		}
		requests[id] = marker
		return r
	}

	// 1) First request hits BAIC pool and forwards headers.
	if r := invoke("pool"); r.Status != http.StatusOK {
		t.Fatalf("call 1 (BAIC pool) = %d %s", r.Status, r.Body)
	}
	// 2) Second request exhausts pool-1p -> spills over to vertex-payg ($0.0008 net fits payg-1p!).
	if r := invoke("spillover"); r.Status != http.StatusOK {
		t.Fatalf("call 2 (Vertex spillover net $0.0008) = %d %s", r.Status, r.Body)
	}
	// 3) Third request exhausts payg-1p -> 429 with Retry-After and self_service_topup_url deep-link.
	r429 := invoke("exhausted")
	if r429.Status != http.StatusTooManyRequests || r429.Header.Get("Retry-After") == "" ||
		r429.Header.Get("X-Aiplex-Error-Code") != "QUOTA_BUDGET_EXHAUSTED" || r429.Header.Get("X-Aiplex-Attempts") != "0" {
		t.Fatalf("call 3 expected 429 w/ Retry-After, got %d hdr=%+v body=%s", r429.Status, r429.Header, r429.Body)
	}
	topUpURL := r429.Header.Get("X-Aiplex-Top-Up-URL")
	if !strings.Contains(topUpURL, "request_topup=1") || !strings.Contains(topUpURL, "budget_id=payg-1p") || !strings.Contains(r429.Body, "request_topup=1") {
		t.Fatalf("expected top-up deep-link on 429, got hdr=%q body=%s", topUpURL, r429.Body)
	}

	capMu.Lock()
	gotCaps := append([]baicVertexCapture(nil), captures...)
	capMu.Unlock()
	if len(gotCaps) != 2 || gotCaps[0].backend != "baic-primary" || gotCaps[1].backend != "vertex-payg" {
		t.Fatalf("unexpected backend routing sequence: %+v", gotCaps)
	}
	if gotCaps[0].ua != "Antigravity-IDE/1.9.0" || gotCaps[0].apiCli != "antigravity-sdk/1.9.0" {
		t.Fatalf("BAIC headers not forwarded cleanly: %+v", gotCaps[0])
	}

	// 4) Developer requests top-up via CLI, cannot self-approve, admin approves via CLI -> request 4 succeeds.
	reqOut := e.cliEnv([]string{"AIPLEX_URL=" + e.stack.APIURL, "AIPLEX_TOKEN=" + aliceTok},
		"me", "top-up-request", "--budget", "payg-1p", "--amount", "0.002", "--justification", "Qual burst", "-o", "json")
	if reqOut.Code != 0 {
		t.Fatalf("me top-up-request failed: %s", reqOut)
	}
	var createdTopUp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(reqOut.Out), &createdTopUp); err != nil || createdTopUp.ID == "" {
		t.Fatalf("decode created top-up request %v: %s", err, reqOut.Out)
	}
	if selfApprove := e.do("POST", "/api/v1/top-up-requests/"+createdTopUp.ID+"/decide", `{"decision":"approve"}`, bearer(aliceTok)...); selfApprove.Status != http.StatusForbidden {
		t.Fatalf("self-approval expected 403, got %d %s", selfApprove.Status, selfApprove.Body)
	}
	e.mustCLI("top-ups", "approve", createdTopUp.ID, "--amount", "0.002", "--note", "Approved for qual")
	if r := invoke("topup"); r.Status != http.StatusOK {
		t.Fatalf("call 4 after approved top-up = %d %s", r.Status, r.Body)
	}

	capMu.Lock()
	gotCaps = append([]baicVertexCapture(nil), captures...)
	capMu.Unlock()
	checkEnterpriseStatement(t, e, alicePID, requests, gotCaps)

	// 5) Seed licensed seats (Alice + zero-usage Bob) and export masked FinOps CSV as finops_viewer.
	bobPID := auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, "bob-unused")
	seatsPayload := mustMarshalJSONString(t, map[string]any{"seats": []map[string]any{
		{"principal_id": alicePID, "display_name": "Alice", "groups": []string{"eng"}, "active": true},
		{"principal_id": bobPID, "display_name": "Bob", "groups": []string{"eng"}, "active": true},
	}})
	if sr := e.do("PUT", "/api/v1/usage/licensed-seats", seatsPayload, e.auth()...); sr.Status != http.StatusOK {
		t.Fatalf("PUT licensed seats = %d %s", sr.Status, sr.Body)
	}
	csvResp := e.do("GET", "/api/v1/usage/export?format=csv&group_by=principal_id&include_zero_usage_seats=true", "", bearer(finopsTok)...)
	if csvResp.Status != http.StatusOK {
		t.Fatalf("finops export = %d %s", csvResp.Status, csvResp.Body)
	}
	notContains(t, csvResp.Body, alicePID, "masked finops export must not expose raw alice principal_id")
	notContains(t, csvResp.Body, bobPID, "masked finops export must not expose raw unused bob principal_id")
	contains(t, csvResp.Body, "finops_", "masked finops export should contain finops_ pseudonyms")
	checkEnterpriseExport(t, csvResp)
}

func TestEnterpriseQualificationExtProcAll6WiresAndDisconnectSafety(t *testing.T) {
	dir := t.TempDir()
	salt := "qual-extproc-salt-min-32-bytes-01"
	e := start(t, func(o *devstack.Options) {
		o.Quota = true
		o.QuotaTariff = true
		o.Env = []string{
			"AIPLEX_SELF_SERVICE_TOPUP_URL=https://portal.example.test/me/budgets",
			"AIPLEX_USAGE_MASK_SALT=" + salt,
			"AIPLEX_DIR=" + dir,
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}

	aliceTok, err := e.stack.Issuer.Mint(map[string]any{"sub": "alice-ep", "email": "alice-ep@example.test", "groups": []string{"extproc-eng"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	alicePID := auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, "alice-ep")

	httpClient, err := extproc.NewHTTPClient(extproc.HTTPClientConfig{
		BaseURL: e.stack.APIURL,
		TokenProvider: func(context.Context, extproc.CallerIdentity) (string, string, error) {
			return "Authorization", "Bearer " + aliceTok, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := extproc.DefaultConfig()
	cfg.IdentityHeader = "x-corp-jwt"
	srv, err := extproc.NewServer(httpClient, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer()
	extprocv3.RegisterExternalProcessorServer(grpcSrv, srv)
	go func() { _ = grpcSrv.Serve(ln) }()
	t.Cleanup(grpcSrv.Stop)

	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := extprocv3.NewExternalProcessorClient(conn)

	meta := qualExtAuthzMeta(map[string]any{"principal_id": alicePID, "tenant_id": devstack.DevTenant, "groups": []any{"extproc-eng"}})
	// One request for each wire, one for the stream that breaks off, and one more.
	e.mustCLI("budgets", "create", "extproc-cap", "--unit", "requests", "--amount", "8", "--window", "day", "--group", "extproc-eng")
	wires := []struct {
		name, host, path, reqBody string
		sse                       []string
	}{
		{"openai", "api.openai.com", "/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`, []string{"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":5,\"total_tokens\":15}}}\n\n"}},
		{"anthropic", "api.anthropic.com", "/v1/messages", `{"model":"claude-sonnet-4-6","stream":true,"messages":[{"role":"user","content":"hi"}]}`, []string{"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":20,\"output_tokens\":1}}}\n\n", "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":8}}\n\n"}},
		{"genai", "generativelanguage.googleapis.com", "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", `{"contents":[{"parts":[{"text":"hi"}]}]}`, []string{"data: {\"usageMetadata\":{\"promptTokenCount\":12,\"candidatesTokenCount\":4,\"totalTokenCount\":16}}\n\n"}},
		{"businessaicode", "businessaicode.googleapis.com", "/v1beta/projects/p/locations/global:streamGenerateContent?alt=sse", `{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}`, []string{"data: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":14,\"candidatesTokenCount\":6,\"totalTokenCount\":20}}}\n\n"}},
		{"cloudcode_pa", "cloudcode-pa.googleapis.com", "/v1internal:streamGenerateContent?alt=sse", `{"model":"gemini-2.5-pro","request":{"contents":[]}}`, []string{"data: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":16,\"candidatesTokenCount\":7,\"totalTokenCount\":23}}}\n\n"}},
		{"antigravity_web", "daily-cloudcode-pa.sandbox.googleapis.com", "/v1internal:streamGenerateContent?alt=sse", `{"model":"gemini-2.5-flash","request":{"contents":[]}}`, []string{"data: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":18,\"candidatesTokenCount\":5,\"totalTokenCount\":23}}}\n\n"}},
	}
	for _, tc := range wires {
		t.Run(tc.name, func(t *testing.T) {
			sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer scancel()
			st, err := client.Process(sctx)
			if err != nil {
				t.Fatal(err)
			}
			sendExtProcHeadersAndBody(t, st, meta, tc.host, tc.path, tc.reqBody)
			if err := st.Send(&extprocv3.ProcessingRequest{
				Request: &extprocv3.ProcessingRequest_ResponseHeaders{
					ResponseHeaders: &extprocv3.HttpHeaders{Headers: makeExtHeaders(":status", "200", "content-type", "text/event-stream")},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Recv(); err != nil {
				t.Fatal(err)
			}
			for idx, chunk := range tc.sse {
				eos := idx == len(tc.sse)-1
				if err := st.Send(&extprocv3.ProcessingRequest{
					Request: &extprocv3.ProcessingRequest_ResponseBody{
						ResponseBody: &extprocv3.HttpBody{Body: []byte(chunk), EndOfStream: eos},
					},
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := st.Recv(); err != nil {
					t.Fatal(err)
				}
			}
			_ = st.CloseSend()
		})
	}

	// Mid-stream EOF without terminal usage settles usage_unknown=true.
	discCtx, discCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer discCancel()
	dst, err := client.Process(discCtx)
	if err != nil {
		t.Fatal(err)
	}
	sendExtProcHeadersAndBody(t, dst, meta, "api.openai.com", "/v1/responses", `{"model":"gpt-4o","stream":true,"input":"disconnect"}`)
	_ = dst.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_ResponseHeaders{
			ResponseHeaders: &extprocv3.HttpHeaders{Headers: makeExtHeaders(":status", "200", "content-type", "text/event-stream")},
		},
	})
	_, _ = dst.Recv()
	_ = dst.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_ResponseBody{
			ResponseBody: &extprocv3.HttpBody{Body: []byte("data: {\"type\":\"response.output_text.delta\"}\n\n"), EndOfStream: false},
		},
	})
	_, _ = dst.Recv()
	_ = dst.CloseSend()
	_, _ = dst.Recv()

	// Wait until all 7 egress_callout records settle, including at least one unknown usage record.
	eventually(t, 10*time.Second, func() error {
		r := e.do("GET", "/api/v1/usage/records?source=egress_callout&limit=50", "", e.auth()...)
		if r.Status != http.StatusOK {
			return fmt.Errorf("usage list=%d", r.Status)
		}
		var page usageledger.Page
		if err := json.Unmarshal([]byte(r.Body), &page); err != nil {
			return err
		}
		if len(page.Records) < 7 {
			return fmt.Errorf("waiting for 7 egress records, got %d", len(page.Records))
		}
		sawUnknown := false
		for _, rec := range page.Records {
			if rec.Usage == nil {
				sawUnknown = true
			}
		}
		if !sawUnknown {
			return fmt.Errorf("expected mid-stream disconnect to record unknown usage (Usage == nil)")
		}
		return nil
	})

	// Exhaust the budget and assert immediate 429 with X-Aiplex-Top-Up-Url.
	for _, expectDeny := range []bool{false, true} {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		st, err := client.Process(cctx)
		if err != nil {
			ccancel()
			t.Fatal(err)
		}
		_ = st.Send(&extprocv3.ProcessingRequest{
			MetadataContext: meta,
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{Headers: makeExtHeaders(":authority", "api.openai.com", ":path", "/v1/chat/completions", ":method", "POST", "x-corp-jwt", "secret")},
			},
		})
		_, _ = st.Recv()
		_ = st.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_RequestBody{
				RequestBody: &extprocv3.HttpBody{Body: []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`), EndOfStream: true},
			},
		})
		resp, rerr := st.Recv()
		ccancel()
		if rerr != nil {
			t.Fatal(rerr)
		}
		imm := resp.GetImmediateResponse()
		if !expectDeny {
			if imm != nil {
				t.Fatalf("the last call that the budget allows was denied: %+v", imm)
			}
			continue
		}
		if imm == nil || imm.Status == nil || imm.Status.Code != typev3.StatusCode_TooManyRequests {
			t.Fatalf("the next call expected ImmediateResponse 429, got %+v", imm)
		}
		if !strings.Contains(string(imm.Body), "request_topup=1") || !strings.Contains(string(imm.Body), "budget_id=extproc-cap") {
			t.Fatalf("429 immediate body missing self_service_topup_url deep-link: %s", string(imm.Body))
		}
	}
}

func TestEnterpriseQualificationScaleAndBulkOverrides(t *testing.T) {
	e, caller := budgetEnv(t)
	e.mustCLI("budgets", "create", "bulk-cap", "--unit", "requests", "--amount", "1", "--window", "day", "--partition", "per_principal", "--group", "eng")

	const totalItems = 20000
	items := make([]map[string]any, totalItems)
	principals := make([]string, totalItems)
	for i := 0; i < totalItems; i++ {
		pid := auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, fmt.Sprintf("bulk-user-%05d", i))
		principals[i] = pid
		items[i] = map[string]any{"principal_id": pid, "amount": "5"}
	}

	dryReq := mustMarshalJSONString(t, map[string]any{
		"idempotency_key":    "qual-dry-20k",
		"dry_run":            true,
		"mode":               "top_up",
		"unit":               "requests",
		"expires_in_seconds": 3600,
		"items":              items,
	})
	dryResp := e.post("/api/v1/budgets/bulk-cap/adjustments:bulk", dryReq)
	if dryResp.Status != http.StatusOK {
		t.Fatalf("bulk dry-run = %d %s", dryResp.Status, dryResp.Body)
	}
	if valid, _ := dryResp.JSON(t)["valid"].(float64); int(valid) != totalItems {
		t.Fatalf("bulk dry-run valid=%v, want %d", dryResp.JSON(t)["valid"], totalItems)
	}

	applyReq := mustMarshalJSONString(t, map[string]any{
		"idempotency_key":    "qual-apply-20k",
		"dry_run":            false,
		"mode":               "top_up",
		"unit":               "requests",
		"expires_in_seconds": 3600,
		"items":              items,
	})
	applyResp := e.post("/api/v1/budgets/bulk-cap/adjustments:bulk", applyReq)
	if applyResp.Status != http.StatusOK {
		t.Fatalf("bulk apply 20k = %d %s", applyResp.Status, applyResp.Body)
	}
	parsed := applyResp.JSON(t)
	if int(parsed["applied"].(float64)) != totalItems || int(parsed["failed"].(float64)) != 0 {
		t.Fatalf("bulk apply counts mismatch: applied=%v failed=%v", parsed["applied"], parsed["failed"])
	}

	replayResp := e.post("/api/v1/budgets/bulk-cap/adjustments:bulk", applyReq)
	if replayResp.Status != http.StatusOK || replayResp.JSON(t)["replayed"] != true {
		t.Fatalf("expected idempotent replay, got %d %s", replayResp.Status, replayResp.Body)
	}

	// Verify one of the 20,000 principals reflects top-up on /api/v1/me/budgets and executes >1 request.
	sampleTok := caller("bulk-user-19999", "eng")
	meResp := e.do("GET", "/api/v1/me/budgets", "", bearer(sampleTok)...)
	if meResp.Status != http.StatusOK || !strings.Contains(meResp.Body, "bulk-cap") {
		t.Fatalf("GET /me/budgets = %d %s", meResp.Status, meResp.Body)
	}
	for i := 0; i < 3; i++ {
		if r := e.chat(sampleTok, "mock-gpt"); r.Status != http.StatusOK {
			t.Fatalf("post-bulk call %d failed: %d %s", i+1, r.Status, r.Body)
		}
	}
}

func buildBAICVertexQuotaDoc(tenant string) map[string]any {
	tokenMeters := map[string]string{"requests": "requests"}
	return map[string]any{
		"version": "v1",
		"host": map[string]any{
			"max_membership_age": int64(24 * 60 * 60 * 1e9),
			"tenants": []any{map[string]any{
				"activate": true,
				"policy": map[string]any{
					"version": "v1", "tenant_id": tenant, "id": "qual-policy", "revision": 1, "effective_at": "2026-01-01T00:00:00Z",
					"meters": map[string]any{
						"requests": map[string]any{"id": "requests", "unit": "requests", "billable": true},
						"usd":      map[string]any{"id": "usd", "unit": "money", "currency": "USD", "scale": 6},
					},
					"accounts":    []any{map[string]any{"id": "dev", "priority": 1, "tenant_wide": true}},
					"concurrency": []any{map[string]any{"id": "conc", "scope": map[string]any{"kind": "tenant"}, "match": map[string]any{}, "limit": 64}},
					"price_books": []any{
						map[string]any{"id": "pb-baic", "revision": 1, "match": map[string]any{"plane": "llmplex", "resource_id": "baic-primary"}, "prices": []any{map[string]any{"meter_id": "requests", "money_meter_id": "usd", "numerator": 1000, "denominator": 1}}},
						map[string]any{"id": "pb-vertex", "revision": 1, "match": map[string]any{"plane": "llmplex", "resource_id": "vertex-payg"}, "prices": []any{map[string]any{"meter_id": "requests", "money_meter_id": "usd", "numerator": 1000, "denominator": 1}}},
					},
				},
			}},
			"bindings": []any{
				map[string]any{"id": "b-baic-gen", "tenant_id": tenant, "plane": "llmplex", "resource_id": "baic-primary", "operation_id": modelapi.BusinessAICodeGenerateOperation, "provider": modelapi.ProviderBusinessAICode, "billing_account": "qual-proj", "region": "global", "model": "gemini-2.5-pro", "profile": "request-count", "funding_account_id": "dev", "meters": tokenMeters},
				map[string]any{"id": "b-vertex-gen", "tenant_id": tenant, "plane": "llmplex", "resource_id": "vertex-payg", "operation_id": "models.generateContent", "provider": "google", "billing_account": "qual-proj", "region": "us-central1", "model": "gemini-2.5-pro", "profile": "request-count", "funding_account_id": "dev", "meters": tokenMeters},
			},
		},
	}
}

func sendExtProcHeadersAndBody(t *testing.T, st extprocv3.ExternalProcessor_ProcessClient, meta *corev3.Metadata, host, path, body string) {
	t.Helper()
	if err := st.Send(&extprocv3.ProcessingRequest{
		MetadataContext: meta,
		Request: &extprocv3.ProcessingRequest_RequestHeaders{
			RequestHeaders: &extprocv3.HttpHeaders{Headers: makeExtHeaders(":authority", host, ":path", path, ":method", "POST", "x-corp-jwt", "secret")},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Recv(); err != nil {
		t.Fatal(err)
	}
	if err := st.Send(&extprocv3.ProcessingRequest{
		Request: &extprocv3.ProcessingRequest_RequestBody{
			RequestBody: &extprocv3.HttpBody{Body: []byte(body), EndOfStream: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	rb, err := st.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if rb.GetImmediateResponse() != nil {
		t.Fatalf("unexpected ImmediateResponse: %+v", rb.GetImmediateResponse())
	}
}

func makeExtHeaders(kv ...string) *corev3.HeaderMap {
	hdrs := make([]*corev3.HeaderValue, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		hdrs = append(hdrs, &corev3.HeaderValue{Key: kv[i], RawValue: []byte(kv[i+1])})
	}
	return &corev3.HeaderMap{Headers: hdrs}
}

func qualExtAuthzMeta(fields map[string]any) *corev3.Metadata {
	st, err := structpb.NewStruct(fields)
	if err != nil {
		panic(err)
	}
	return &corev3.Metadata{FilterMetadata: map[string]*structpb.Struct{"envoy.filters.http.ext_authz": st}}
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mustMarshalJSONString(t *testing.T, v any) string {
	t.Helper()
	return string(mustMarshalJSON(t, v))
}
