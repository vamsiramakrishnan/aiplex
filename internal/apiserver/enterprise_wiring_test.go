package apiserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestAPIServerEnterpriseWiring_IdentityPlexBrowserPreflightAndEgress(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()

	// Seed an access point with explicit BrowserPolicy (allowing antigravity-web
	// even while CONSOLE_ORIGINS is restricted to console.authz.test).
	apSpec := api.AccessPoint{
		ID:          "web-ap",
		DisplayName: "Web Access Point",
		CallerKinds: []string{api.CallerUser},
		Models: []api.AccessPointModel{
			{Name: "gpt-4o", SurfaceRef: "oai-main", NativeModel: "gpt-4o"},
			{Name: "blocked-model", SurfaceRef: "oai-main", NativeModel: "o3"},
		},
		BrowserPolicy: &api.AccessPointBrowserPolicy{
			AllowedOrigins:   []string{"https://antigravity.example.com"},
			AllowCredentials: false,
			MaxAgeSeconds:    1800,
		},
	}
	apRaw, err := json.Marshal(apSpec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: api.AccessPointKind, ID: "web-ap", Spec: apRaw}, 0); err != nil {
		t.Fatal(err)
	}

	surf := api.ModelConnection{
		Surface: modelapi.Surface{
			ID:       "oai-main",
			Protocol: modelapi.ProtocolOpenAIChat,
			Origin:   "https://api.openai.com",
			Models:   []string{"gpt-4o", "o3"},
			Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI},
		},
		Auth: &toolcredential.Auth{Type: toolcredential.Bearer, SecretRef: "openai-key"},
	}
	surfRaw, err := json.Marshal(surf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: "model-surface", ID: "oai-main", Spec: surfRaw}, 0); err != nil {
		t.Fatal(err)
	}

	pol := accesspolicy.Policy{
		ID:            "web-policy",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-o3",
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Any: true},
				Targets:  accesspolicy.TargetSpec{Models: []string{"o3"}},
			},
		},
	}
	polRaw, err := json.Marshal(pol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: accesspolicy.Kind, ID: pol.ID, Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	srv := newAuthzServerWithResources(t, resStore)

	// 1. Public login discovery works and exposes zero secrets.
	recDisc := httptest.NewRecorder()
	srv.handler.ServeHTTP(recDisc, httptest.NewRequest(http.MethodGet, "/.well-known/aiplex-auth", nil))
	if recDisc.Code != http.StatusOK {
		t.Fatalf("GET /.well-known/aiplex-auth = %d (%s)", recDisc.Code, recDisc.Body.String())
	}
	var disc identityplex.LoginDiscovery
	if err := json.Unmarshal(recDisc.Body.Bytes(), &disc); err != nil {
		t.Fatal(err)
	}
	if disc.Tenant != authzHomeTenant || strings.Contains(recDisc.Body.String(), "client_secret") {
		t.Fatalf("unexpected discovery body: %s", recDisc.Body.String())
	}

	// 2. /api/v1/modules registers IdentityPlex descriptor with full capabilities.
	recMods := httptest.NewRecorder()
	reqMods := authzRequest(http.MethodGet, "/api/v1/modules", string(callerViewer), "")
	srv.handler.ServeHTTP(recMods, reqMods)
	if recMods.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/modules = %d (%s)", recMods.Code, recMods.Body.String())
	}
	if !strings.Contains(recMods.Body.String(), "identity.oauth.delegated") || !strings.Contains(recMods.Body.String(), "identity.login.discovery") {
		t.Fatalf("expected IdentityPlex capabilities in /api/v1/modules, got %s", recMods.Body.String())
	}

	// 3. Root AP BrowserPolicy preflight OPTIONS succeeds for allowlisted origin
	// even when CONSOLE_ORIGINS does not include it; unknown origin gets 403;
	// non-OPTIONS POST still fails closed with 401 when unauthenticated.
	preflightOK := httptest.NewRequest(http.MethodOptions, "/ap/web-ap/v1/chat/completions", nil)
	preflightOK.Header.Set("Origin", "https://antigravity.example.com")
	preflightOK.Header.Set("Access-Control-Request-Method", "POST")
	recPreOK := httptest.NewRecorder()
	srv.handler.ServeHTTP(recPreOK, preflightOK)
	if recPreOK.Code != http.StatusNoContent {
		t.Fatalf("allowlisted AP OPTIONS = %d (%s)", recPreOK.Code, recPreOK.Body.String())
	}
	if got := recPreOK.Header().Get("Access-Control-Allow-Origin"); got != "https://antigravity.example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q", got)
	}

	preflightBad := httptest.NewRequest(http.MethodOptions, "/ap/web-ap/v1/chat/completions", nil)
	preflightBad.Header.Set("Origin", "https://evil.example.com")
	preflightBad.Header.Set("Access-Control-Request-Method", "POST")
	recPreBad := httptest.NewRecorder()
	srv.handler.ServeHTTP(recPreBad, preflightBad)
	if recPreBad.Code != http.StatusForbidden {
		t.Fatalf("disallowed AP OPTIONS = %d, want 403", recPreBad.Code)
	}
	if got := recPreBad.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unexpected Allow-Origin on rejected preflight: %q", got)
	}

	anonPost := httptest.NewRequest(http.MethodPost, "/ap/web-ap/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`))
	anonPost.Header.Set("Origin", "https://antigravity.example.com")
	anonPost.Header.Set("Content-Type", "application/json")
	recAnonPost := httptest.NewRecorder()
	srv.handler.ServeHTTP(recAnonPost, anonPost)
	if recAnonPost.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST with allowed Origin = %d, want 401", recAnonPost.Code)
	}

	// 4. Egress callout evaluate + settle through route_policy & access policy.
	evalReq := authzRequest(http.MethodPost, "/api/v1/egress/evaluate", string(callerViewer), `{
		"proxy_id":"swp-prod-1",
		"access_point_id":"web-ap",
		"wire_format":"openai",
		"destination_host":"api.openai.com",
		"destination_path":"/v1/chat/completions",
		"method":"POST",
		"body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}
	}`)
	recEval := httptest.NewRecorder()
	srv.handler.ServeHTTP(recEval, evalReq)
	if recEval.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/egress/evaluate = %d (%s)", recEval.Code, recEval.Body.String())
	}
	var evalOut struct {
		Decision      string `json:"decision"`
		ReservationID string `json:"reservation_id"`
	}
	if err := json.Unmarshal(recEval.Body.Bytes(), &evalOut); err != nil {
		t.Fatal(err)
	}
	if evalOut.Decision != "allow" || evalOut.ReservationID == "" {
		t.Fatalf("unexpected eval output: %s", recEval.Body.String())
	}

	// Spoofed tenant_id in JSON must fail 400.
	spoofReq := authzRequest(http.MethodPost, "/api/v1/egress/evaluate", string(callerViewer), `{
		"proxy_id":"swp-prod-1",
		"tenant_id":"other-tenant",
		"access_point_id":"web-ap",
		"wire_format":"openai",
		"destination_host":"api.openai.com",
		"destination_path":"/v1/chat/completions",
		"method":"POST",
		"body":{"model":"gpt-4o"}
	}`)
	recSpoof := httptest.NewRecorder()
	srv.handler.ServeHTTP(recSpoof, spoofReq)
	if recSpoof.Code != http.StatusBadRequest {
		t.Fatalf("spoofed tenant_id = %d, want 400 (%s)", recSpoof.Code, recSpoof.Body.String())
	}

	// Denied model o3 returns HTTP 200 with decision=deny and policy_rule=deny-o3.
	denyReq := authzRequest(http.MethodPost, "/api/v1/egress/evaluate", string(callerViewer), `{
		"proxy_id":"swp-prod-1",
		"access_point_id":"web-ap",
		"wire_format":"openai",
		"destination_host":"api.openai.com",
		"destination_path":"/v1/chat/completions",
		"method":"POST",
		"body":{"model":"o3","messages":[{"role":"user","content":"hi"}]}
	}`)
	recDeny := httptest.NewRecorder()
	srv.handler.ServeHTTP(recDeny, denyReq)
	if recDeny.Code != http.StatusOK {
		t.Fatalf("denied model evaluate = %d (%s)", recDeny.Code, recDeny.Body.String())
	}
	var denyOut struct {
		Decision   string `json:"decision"`
		PolicyRule string `json:"policy_rule"`
	}
	if err := json.Unmarshal(recDeny.Body.Bytes(), &denyOut); err != nil {
		t.Fatal(err)
	}
	if denyOut.Decision != "deny" || denyOut.PolicyRule != "deny-o3" {
		t.Fatalf("denied model evaluate output = %s, want decision=deny policy_rule=deny-o3", recDeny.Body.String())
	}

	// Foreign principal cannot settle callerViewer's reservation.
	settleForeign := authzRequest(http.MethodPost, "/api/v1/egress/settle", string(callerDeployer), `{"reservation_id":"`+evalOut.ReservationID+`","http_status":200}`)
	recSettleForeign := httptest.NewRecorder()
	srv.handler.ServeHTTP(recSettleForeign, settleForeign)
	if recSettleForeign.Code != http.StatusForbidden {
		t.Fatalf("foreign settle = %d, want 403 (%s)", recSettleForeign.Code, recSettleForeign.Body.String())
	}

	// Original caller settles and writes an egress_callout record to UsageLedger.
	settleOK := authzRequest(http.MethodPost, "/api/v1/egress/settle", string(callerViewer), `{"reservation_id":"`+evalOut.ReservationID+`","http_status":200,"response_body":{"usage":{"prompt_tokens":10,"completion_tokens":5}}}`)
	recSettleOK := httptest.NewRecorder()
	srv.handler.ServeHTTP(recSettleOK, settleOK)
	if recSettleOK.Code != http.StatusOK {
		t.Fatalf("owner settle = %d (%s)", recSettleOK.Code, recSettleOK.Body.String())
	}
	var settleOut struct {
		Settled        bool   `json:"settled"`
		LedgerRecordID string `json:"ledger_record_id"`
	}
	if err := json.Unmarshal(recSettleOK.Body.Bytes(), &settleOut); err != nil {
		t.Fatal(err)
	}
	if !settleOut.Settled || settleOut.LedgerRecordID == "" {
		t.Fatalf("expected settled=true + ledger record id: %s", recSettleOK.Body.String())
	}
	recUsage := httptest.NewRecorder()
	srv.handler.ServeHTTP(recUsage, authzRequest(http.MethodGet, "/api/v1/usage/records?source=egress_callout", string(callerAdmin), ""))
	if recUsage.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/usage/records?source=egress_callout = %d (%s)", recUsage.Code, recUsage.Body.String())
	}
	var page usageledger.Page
	if err := json.Unmarshal(recUsage.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Records[0].ID != settleOut.LedgerRecordID || page.Records[0].Source != usageledger.SourceEgressCallout {
		t.Fatalf("unexpected egress_callout ledger records: %+v", page.Records)
	}
}

func TestAPIServerEnterpriseWiring_TenantIsolationOnOAuthProfiles(t *testing.T) {
	srv := newAuthzServerWithOptions(t, resources.NewMemoryStore(), serverOptions{}, func(cfg *config.Config) {
		cfg.DevelopmentMode = true
	})

	putBody := `{"id":"google-ws","preset":"google-workspace","client_id":"cid-1","redirect_uris":["http://127.0.0.1:8787/callback"],"pkce_required":true}`
	recPut := httptest.NewRecorder()
	reqPut := authzRequest(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", string(callerAdmin), putBody)
	reqPut.Header.Set("If-Match", `"0"`)
	srv.handler.ServeHTTP(recPut, reqPut)
	if recPut.Code != http.StatusCreated {
		t.Fatalf("PUT oauth-profile = %d (%s)", recPut.Code, recPut.Body.String())
	}

	recGetForeign := httptest.NewRecorder()
	srv.handler.ServeHTTP(recGetForeign, authzRequest(http.MethodGet, "/api/v1/identity/oauth-profiles/google-ws", string(callerForeign), ""))
	if recGetForeign.Code != http.StatusNotFound {
		t.Fatalf("foreign tenant GET oauth-profile = %d, want 404 (%s)", recGetForeign.Code, recGetForeign.Body.String())
	}
}

func TestAPIServerEnterpriseWiring_DurablePendingStatesAndEgressReservationsAcrossRestart(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()

	// Seed AP + model surface + allow policy for egress evaluate/settle.
	apRaw, err := json.Marshal(api.AccessPoint{
		ID:          "web-ap",
		CallerKinds: []string{api.CallerUser},
		Models:      []api.AccessPointModel{{Name: "gpt-4o", SurfaceRef: "oai-main", NativeModel: "gpt-4o"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: api.AccessPointKind, ID: "web-ap", Spec: apRaw}, 0); err != nil {
		t.Fatal(err)
	}
	surfRaw, err := json.Marshal(api.ModelConnection{
		Surface: modelapi.Surface{
			ID:       "oai-main",
			Protocol: modelapi.ProtocolOpenAIChat,
			Origin:   "https://api.openai.com",
			Models:   []string{"gpt-4o"},
			Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI},
		},
		Auth: &toolcredential.Auth{Type: toolcredential.Bearer, SecretRef: "openai-key"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: "model-surface", ID: "oai-main", Spec: surfRaw}, 0); err != nil {
		t.Fatal(err)
	}
	polRaw, err := json.Marshal(accesspolicy.Policy{
		ID:            "allow-viewer",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectDeny,
		Rules: []accesspolicy.Rule{{
			ID:       "allow-gpt4o",
			Planes:   []string{accesspolicy.PlaneModel},
			Effect:   accesspolicy.EffectAllow,
			Subjects: accesspolicy.SubjectSpec{Any: true},
			Targets:  accesspolicy.TargetSpec{Models: []string{"gpt-4o"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: accesspolicy.Kind, ID: "allow-viewer", Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	// Instance 1 creates OAuth pending state and an egress reservation.
	quotaStore := quotaplex.NewMemoryStore()
	quotaPath := quotaStartupFile(t, quotaStartupSpec(time.Now()))
	srv1 := newAuthzServerWithStores(t, resStore, quotaStore, serverOptions{}, func(cfg *config.Config) {
		cfg.DevelopmentMode = true
		cfg.QuotaFile = quotaPath
	})

	putBody := `{"id":"google-ws","preset":"google-workspace","client_id":"cid-1","redirect_uris":["http://127.0.0.1:8787/callback"],"pkce_required":true}`
	recPut := httptest.NewRecorder()
	reqPut := authzRequest(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", string(callerAdmin), putBody)
	reqPut.Header.Set("If-Match", `"0"`)
	srv1.handler.ServeHTTP(recPut, reqPut)
	if recPut.Code != http.StatusCreated {
		t.Fatalf("PUT oauth-profile = %d (%s)", recPut.Code, recPut.Body.String())
	}

	recAuthz := httptest.NewRecorder()
	srv1.handler.ServeHTTP(recAuthz, authzRequest(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/authorize", string(callerViewer), `{"redirect_uri":"http://127.0.0.1:8787/callback"}`))
	if recAuthz.Code != http.StatusOK {
		t.Fatalf("POST authorize = %d (%s)", recAuthz.Code, recAuthz.Body.String())
	}
	var startOut identityplex.OAuthAuthorizationStart
	if err := json.Unmarshal(recAuthz.Body.Bytes(), &startOut); err != nil {
		t.Fatal(err)
	}
	if startOut.State == "" {
		t.Fatal("expected non-empty OAuth pending state")
	}
	pendingRecs, err := resStore.List(ctx, identityplex.PendingStatePlatformTenant, identityplex.KindPendingState)
	if err != nil || len(pendingRecs) != 1 {
		t.Fatalf("expected 1 durable pending-state record in resStore, got %d (err=%v)", len(pendingRecs), err)
	}

	recEval := httptest.NewRecorder()
	srv1.handler.ServeHTTP(recEval, authzRequest(http.MethodPost, "/api/v1/egress/evaluate", string(callerViewer), `{
		"proxy_id":"swp-prod-1",
		"access_point_id":"web-ap",
		"wire_format":"openai",
		"destination_host":"api.openai.com",
		"destination_path":"/v1/chat/completions",
		"method":"POST",
		"body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}
	}`))
	if recEval.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/egress/evaluate = %d (%s)", recEval.Code, recEval.Body.String())
	}
	var evalOut struct {
		Decision      string `json:"decision"`
		ReservationID string `json:"reservation_id"`
	}
	if err := json.Unmarshal(recEval.Body.Bytes(), &evalOut); err != nil || evalOut.Decision != "allow" || evalOut.ReservationID == "" {
		t.Fatalf("unexpected evaluate response: %s (err=%v)", recEval.Body.String(), err)
	}
	if _, err := resStore.Get(ctx, authzHomeTenant, egresscallout.KindReservation, evalOut.ReservationID); err != nil {
		t.Fatalf("expected durable reservation record in resStore: %v", err)
	}

	// Instance 2 (fresh server, shared resourceStore + quotaStore) proves pending-state & reservation durability.
	srv2 := newAuthzServerWithStores(t, resStore, quotaStore, serverOptions{}, func(cfg *config.Config) {
		cfg.DevelopmentMode = true
		cfg.QuotaFile = quotaPath
	})

	// Bogus state fails with INVALID_OAUTH_STATE; srv1's state is loaded from durable ResourcePendingStateStore.
	recBogusCB := httptest.NewRecorder()
	srv2.handler.ServeHTTP(recBogusCB, authzRequest(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/callback", string(callerViewer), `{"code":"abc","state":"bogus-state"}`))
	if recBogusCB.Code != http.StatusBadRequest || !strings.Contains(recBogusCB.Body.String(), "INVALID_OAUTH_STATE") {
		t.Fatalf("bogus callback = %d (%s), want 400 INVALID_OAUTH_STATE", recBogusCB.Code, recBogusCB.Body.String())
	}

	recRealCB := httptest.NewRecorder()
	srv2.handler.ServeHTTP(recRealCB, authzRequest(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/callback", string(callerViewer), `{"code":"abc","state":"`+startOut.State+`"}`))
	if strings.Contains(recRealCB.Body.String(), "INVALID_OAUTH_STATE") {
		t.Fatalf("srv2 failed to locate durable pending state from srv1: %d (%s)", recRealCB.Code, recRealCB.Body.String())
	}

	recSettle := httptest.NewRecorder()
	srv2.handler.ServeHTTP(recSettle, authzRequest(http.MethodPost, "/api/v1/egress/settle", string(callerViewer), `{"reservation_id":"`+evalOut.ReservationID+`","http_status":200}`))
	if recSettle.Code != http.StatusOK {
		t.Fatalf("srv2 POST /api/v1/egress/settle = %d (%s), want 200", recSettle.Code, recSettle.Body.String())
	}
}

func TestAPIServerEnterpriseWiring_MarketplaceCatalogAndAnalyticsRoundtrip(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()

	// Production RBAC mode (DevelopmentMode: false) so RouteOperator and non-operator checks enforce strictly.
	srv := newAuthzServerWithOptions(t, resStore, serverOptions{}, func(cfg *config.Config) {
		cfg.DevelopmentMode = false
	})

	// Resolve admin principal ID cleanly from whoami.
	recWho := httptest.NewRecorder()
	srv.handler.ServeHTTP(recWho, authzRequest(http.MethodGet, "/api/v1/iam/whoami", string(callerAdmin), ""))
	if recWho.Code != http.StatusOK {
		t.Fatalf("whoami admin = %d (%s)", recWho.Code, recWho.Body.String())
	}
	var who struct {
		Identity struct {
			PrincipalID string `json:"principal_id"`
		} `json:"identity"`
	}
	_ = json.Unmarshal(recWho.Body.Bytes(), &who)
	if who.Identity.PrincipalID == "" {
		t.Fatal("missing admin principal_id from whoami")
	}

	// Create tenant-shared skill and quarantined skill via real HTTP APIs.
	skBody := func(id, vis string) string {
		return `{"id":"` + id + `","name":"` + id + `","visibility":"` + vis + `","version":"v1","files":[{"path":"SKILL.md","content":"# ` + id + `"}]}`
	}
	for _, sk := range []struct {
		id  string
		vis string
	}{
		{"skill-ent-visible", "tenant"},
		{"skill-ent-private", "private"},
		{"skill-ent-quarantined", "tenant"},
	} {
		rec := httptest.NewRecorder()
		srv.handler.ServeHTTP(rec, authzRequest(http.MethodPost, "/api/v1/skills", string(callerAdmin), skBody(sk.id, sk.vis)))
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/v1/skills %s = %d (%s)", sk.id, rec.Code, rec.Body.String())
		}
	}
	recQ := httptest.NewRecorder()
	srv.handler.ServeHTTP(recQ, authzRequest(http.MethodPost, "/api/v1/skills/skill-ent-quarantined/quarantine", string(callerAdmin), `{"reason":"security review"}`))
	if recQ.Code != http.StatusOK {
		t.Fatalf("POST quarantine = %d (%s)", recQ.Code, recQ.Body.String())
	}

	// Seed shared tool connection.
	toolRaw, _ := json.Marshal(api.ToolConnection{
		ID:          "tool-ent-1",
		ResourceURL: "https://mcp.example.com",
		Execution:   &toolexec.Connection{ID: "tool-ent-1", Endpoint: "https://mcp.example.com"},
	})
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: marketplace.KindToolConnection, ID: "tool-ent-1", Spec: toolRaw}, 0); err != nil {
		t.Fatal(err)
	}
	aclRaw, _ := json.Marshal(map[string]any{
		"tenant_id":     authzHomeTenant,
		"connection_id": "tool-ent-1",
		"owner":         sharing.Owner{PrincipalID: who.Identity.PrincipalID},
		"visibility":    sharing.VisibilityTenant,
	})
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: marketplace.KindToolConnectionACL, ID: "tool-ent-1", Spec: aclRaw}, 0); err != nil {
		t.Fatal(err)
	}

	// Unauthenticated -> 401
	recAnon := httptest.NewRecorder()
	srv.handler.ServeHTTP(recAnon, authzRequest(http.MethodGet, "/api/v1/marketplace", string(callerAnonymous), ""))
	if recAnon.Code != http.StatusUnauthorized {
		t.Fatalf("anon GET /api/v1/marketplace = %d, want 401", recAnon.Code)
	}

	// Viewer -> 200 with admitted items only, unknown trust metrics omitted/null
	recView := httptest.NewRecorder()
	srv.handler.ServeHTTP(recView, authzRequest(http.MethodGet, "/api/v1/marketplace", string(callerViewer), ""))
	if recView.Code != http.StatusOK {
		t.Fatalf("viewer GET /api/v1/marketplace = %d (%s)", recView.Code, recView.Body.String())
	}
	if strings.Contains(recView.Body.String(), `"trust_score":0`) {
		t.Fatalf("unknown trust_score serialized as 0: %s", recView.Body.String())
	}
	var page marketplace.CatalogPage
	_ = json.Unmarshal(recView.Body.Bytes(), &page)
	found := map[string]bool{}
	for _, e := range page.Entries {
		found[e.ID] = true
	}
	if !found["skill-ent-visible"] || !found["tool-ent-1"] {
		t.Fatalf("viewer catalog missing expected assets: %+v", found)
	}
	if found["skill-ent-private"] || found["skill-ent-quarantined"] {
		t.Fatalf("viewer catalog exposed private/quarantined assets: %+v", found)
	}

	// Viewer cannot pass include_unadmitted=true -> 403
	recViewInc := httptest.NewRecorder()
	srv.handler.ServeHTTP(recViewInc, authzRequest(http.MethodGet, "/api/v1/marketplace?include_unadmitted=true", string(callerViewer), ""))
	if recViewInc.Code != http.StatusForbidden {
		t.Fatalf("viewer include_unadmitted=true = %d, want 403 (%s)", recViewInc.Code, recViewInc.Body.String())
	}

	// Admin CAN pass include_unadmitted=true -> sees quarantined
	recAdminInc := httptest.NewRecorder()
	srv.handler.ServeHTTP(recAdminInc, authzRequest(http.MethodGet, "/api/v1/marketplace?include_unadmitted=true", string(callerAdmin), ""))
	if recAdminInc.Code != http.StatusOK {
		t.Fatalf("admin include_unadmitted=true = %d (%s)", recAdminInc.Code, recAdminInc.Body.String())
	}
	if !strings.Contains(recAdminInc.Body.String(), "skill-ent-quarantined") {
		t.Fatalf("admin catalog include_unadmitted missing quarantined skill: %s", recAdminInc.Body.String())
	}

	// Analytics: viewer -> 403 (RouteOperator), admin -> 200
	recAnaView := httptest.NewRecorder()
	srv.handler.ServeHTTP(recAnaView, authzRequest(http.MethodGet, "/api/v1/marketplace/analytics", string(callerViewer), ""))
	if recAnaView.Code != http.StatusForbidden {
		t.Fatalf("viewer GET /api/v1/marketplace/analytics = %d, want 403", recAnaView.Code)
	}
	recAnaAdmin := httptest.NewRecorder()
	srv.handler.ServeHTTP(recAnaAdmin, authzRequest(http.MethodGet, "/api/v1/marketplace/analytics", string(callerAdmin), ""))
	if recAnaAdmin.Code != http.StatusOK {
		t.Fatalf("admin GET /api/v1/marketplace/analytics = %d (%s)", recAnaAdmin.Code, recAnaAdmin.Body.String())
	}
	var report marketplace.AnalyticsReport
	if err := json.Unmarshal(recAnaAdmin.Body.Bytes(), &report); err != nil {
		t.Fatalf("invalid analytics JSON: %v", err)
	}
}

func TestAPIServerEnterpriseWiring_A2AGatewayCardAndDurableTaskStore(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()

	var upstreamCalls atomic.Int64
	mockA2A := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				ID string `json:"id"`
			} `json:"params"`
		}
		_ = json.Unmarshal(raw, &req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"id":     req.Params.ID,
				"status": map[string]any{"state": "completed"},
			},
		})
	}))
	t.Cleanup(mockA2A.Close)

	t.Setenv("ENT_A2A_TOKEN", "enterprise-a2a-secret")
	connCfgRaw, err := json.Marshal(connections.Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{mockA2A.URL},
			AllowLoopback:  true,
		},
		Identities: []connections.Identity{{
			ID:             "a2a-cred",
			TenantID:       authzHomeTenant,
			Type:           "bearer-env",
			TokenEnv:       "ENT_A2A_TOKEN",
			AllowedOrigins: []string{mockA2A.URL},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	connCfgPath := filepath.Join(t.TempDir(), "connections.json")
	if err := os.WriteFile(connCfgPath, connCfgRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	qSpec := quotaStartupSpec(time.Now())
	qSpec.Host.Bindings = append(qSpec.Host.Bindings,
		api.QuotaBinding{ID: "a2a-send", TenantID: authzHomeTenant, Plane: "a2aplex", ResourceID: "conn-ent-a2a", OperationID: "send", Profile: "request-count", Provider: "a2a", Meters: map[string]string{"requests": "requests"}},
		api.QuotaBinding{ID: "a2a-get", TenantID: authzHomeTenant, Plane: "a2aplex", ResourceID: "conn-ent-a2a", OperationID: "get", Profile: "request-count", Provider: "a2a", Meters: map[string]string{"requests": "requests"}},
	)
	quotaPath := quotaStartupFile(t, qSpec)

	srv1 := newAuthzServerWithOptions(t, resStore, serverOptions{}, func(cfg *config.Config) {
		cfg.DevelopmentMode = true
		cfg.ConnectionsFile = connCfgPath
		cfg.QuotaFile = quotaPath
		cfg.PublicURL = "https://aiplex.enterprise.test"
	})

	// Admin whoami for sharing ownership.
	recWho := httptest.NewRecorder()
	srv1.handler.ServeHTTP(recWho, authzRequest(http.MethodGet, "/api/v1/iam/whoami", string(callerAdmin), ""))
	if recWho.Code != http.StatusOK {
		t.Fatalf("whoami admin = %d (%s)", recWho.Code, recWho.Body.String())
	}
	var who struct {
		Identity struct {
			PrincipalID string `json:"principal_id"`
		} `json:"identity"`
	}
	_ = json.Unmarshal(recWho.Body.Bytes(), &who)
	if who.Identity.PrincipalID == "" {
		t.Fatal("missing admin principal_id from whoami")
	}

	connRaw, _ := json.Marshal(cloudagents.Connection{
		ID:             "conn-ent-a2a",
		TenantID:       authzHomeTenant,
		Provider:       cloudagents.ProviderA2A,
		Endpoint:       mockA2A.URL,
		ResourceID:     "conn-ent-a2a",
		IdentityRef:    "a2a-cred",
		GovernanceMode: "invocation",
	})
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: agentplex.KindAgentConnection, ID: "conn-ent-a2a", Spec: connRaw}, 0); err != nil {
		t.Fatal(err)
	}
	aclRaw, _ := json.Marshal(api.AgentConnectionACL{
		ConnectionID: "conn-ent-a2a",
		TenantID:     authzHomeTenant,
		Owner:        sharing.Owner{PrincipalID: who.Identity.PrincipalID},
		Visibility:   sharing.VisibilityTenant,
	})
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: api.KindAgentConnectionACL, ID: "conn-ent-a2a", Spec: aclRaw}, 0); err != nil {
		t.Fatal(err)
	}
	groupSrc := auth.MembershipSource(authzIssuer, "people")
	apRaw, _ := json.Marshal(api.AccessPoint{
		ID:          "ap-a2a",
		CallerKinds: []string{api.CallerUser},
		Subjects: api.AccessPointSubjects{Groups: []quotaplex.GroupRef{
			{Source: groupSrc, ID: "viewers"},
			{Source: groupSrc, ID: "admins"},
			{Source: groupSrc, ID: "deployers"},
		}},
		Agents: []api.AccessPointAgent{{Name: "alpha", ConnectionRef: "conn-ent-a2a"}},
	})
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: api.AccessPointKind, ID: "ap-a2a", Spec: apRaw}, 0); err != nil {
		t.Fatal(err)
	}

	// AgentCard checks: anon on prod server -> 401, no-role (not in AP subjects) -> 403, viewer -> 200 zero secrets
	prodSrv := newAuthzServer(t)
	recAnonCard := httptest.NewRecorder()
	prodSrv.handler.ServeHTTP(recAnonCard, authzRequest(http.MethodGet, "/ap/ap-a2a/.well-known/agent.json", string(callerAnonymous), ""))
	if recAnonCard.Code != http.StatusUnauthorized {
		t.Fatalf("anon agent.json = %d, want 401", recAnonCard.Code)
	}
	recNoRoleCard := httptest.NewRecorder()
	srv1.handler.ServeHTTP(recNoRoleCard, authzRequest(http.MethodGet, "/ap/ap-a2a/.well-known/agent.json", string(callerNoRole), ""))
	if recNoRoleCard.Code != http.StatusForbidden {
		t.Fatalf("no-role agent.json = %d, want 403", recNoRoleCard.Code)
	}
	recCard := httptest.NewRecorder()
	srv1.handler.ServeHTTP(recCard, authzRequest(http.MethodGet, "/ap/ap-a2a/.well-known/agent.json", string(callerViewer), ""))
	if recCard.Code != http.StatusOK {
		t.Fatalf("viewer agent.json = %d (%s)", recCard.Code, recCard.Body.String())
	}
	if strings.Contains(recCard.Body.String(), "enterprise-a2a-secret") || strings.Contains(recCard.Body.String(), "a2a-cred") {
		t.Fatalf("AgentCard leaked credential details: %s", recCard.Body.String())
	}
	card, err := a2aprotocol.ParseAgentCard(recCard.Body.Bytes())
	if err != nil {
		t.Fatalf("ParseAgentCard failed: %v (%s)", err, recCard.Body.String())
	}
	if card.URL != "https://aiplex.enterprise.test/ap/ap-a2a/a2a" || len(card.Skills) != 1 || card.Skills[0].ID != "alpha" {
		t.Fatalf("unexpected AgentCard: %+v", card)
	}

	// Admin executes tasks/send -> binds durable task-ent-1 in ResourceTaskStore & records PlaneA2A usage
	recSend := httptest.NewRecorder()
	srv1.handler.ServeHTTP(recSend, authzRequest(http.MethodPost, "/ap/ap-a2a/a2a/alpha", string(callerAdmin), `{"jsonrpc":"2.0","id":"rpc-1","method":"tasks/send","params":{"id":"task-ent-1","message":{"role":"user","parts":[{"text":"ping"}]}}}`))
	if recSend.Code != http.StatusOK {
		t.Fatalf("admin POST /ap/ap-a2a/a2a/alpha = %d (%s)", recSend.Code, recSend.Body.String())
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstreamCalls = %d, want 1", upstreamCalls.Load())
	}

	// Start srv2 sharing resStore: proves TaskOwnershipStore durability across server restart.
	srv2 := newAuthzServerWithOptions(t, resStore, serverOptions{}, func(cfg *config.Config) {
		cfg.DevelopmentMode = true
		cfg.ConnectionsFile = connCfgPath
		cfg.QuotaFile = quotaPath
		cfg.PublicURL = "https://aiplex.enterprise.test"
	})

	// Deployer tries to hijack admin's task-ent-1 -> 403 TASK_FORBIDDEN before hitting upstream
	recSteal := httptest.NewRecorder()
	srv2.handler.ServeHTTP(recSteal, authzRequest(http.MethodPost, "/ap/ap-a2a/a2a/alpha", string(callerDeployer), `{"jsonrpc":"2.0","id":"rpc-2","method":"tasks/get","params":{"id":"task-ent-1"}}`))
	if recSteal.Code != http.StatusForbidden || !strings.Contains(recSteal.Body.String(), "TASK_FORBIDDEN") {
		t.Fatalf("cross-principal tasks/get on srv2 = %d (%s), want 403 TASK_FORBIDDEN", recSteal.Code, recSteal.Body.String())
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstream called on forbidden task steal! calls=%d", upstreamCalls.Load())
	}

	// Original owner Admin reads tasks/get on srv2 -> 200 OK
	recOwnerGet := httptest.NewRecorder()
	srv2.handler.ServeHTTP(recOwnerGet, authzRequest(http.MethodPost, "/ap/ap-a2a/a2a/alpha", string(callerAdmin), `{"jsonrpc":"2.0","id":"rpc-3","method":"tasks/get","params":{"id":"task-ent-1"}}`))
	if recOwnerGet.Code != http.StatusOK {
		t.Fatalf("owner tasks/get on srv2 = %d (%s)", recOwnerGet.Code, recOwnerGet.Body.String())
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("upstreamCalls after owner tasks/get = %d, want 2", upstreamCalls.Load())
	}

	// Verify PlaneA2A ledger record exists on srv1
	recUsage := httptest.NewRecorder()
	srv1.handler.ServeHTTP(recUsage, authzRequest(http.MethodGet, "/api/v1/usage/records?plane=a2aplex", string(callerAdmin), ""))
	if recUsage.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/usage/records?plane=a2aplex = %d (%s)", recUsage.Code, recUsage.Body.String())
	}
	var usagePage usageledger.Page
	_ = json.Unmarshal(recUsage.Body.Bytes(), &usagePage)
	if len(usagePage.Records) == 0 {
		t.Fatalf("expected >= 1 a2aplex usage record on srv1, got 0 (%s)", recUsage.Body.String())
	}
}
