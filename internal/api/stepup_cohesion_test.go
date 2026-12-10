package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func stepUpQuotaHost(t *testing.T, tenantID string) *QuotaHost {
	t.Helper()
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    tenantID,
		ID:          "stepup-quota-policy",
		Revision:    1,
		EffectiveAt: apQuotaNow.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests": {ID: "requests", Unit: "requests"},
			"calls":    {ID: "calls", Unit: "calls"},
			"usd":      {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
			"tokens":   {ID: "tokens", Unit: "tokens"},
		},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "tenant", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 50}},
	}
	bindings := []QuotaBinding{
		{ID: "skill-bundle", TenantID: tenantID, Plane: usageledger.PlaneSkills, ResourceID: "stepup-skill", OperationID: "skills/bundle", Profile: "request-count", FundingAccountID: "team", Provider: "aiplex-skills", Meters: map[string]string{"requests": "requests"}},
		{ID: "skill-get", TenantID: tenantID, Plane: usageledger.PlaneSkills, ResourceID: "stepup-skill", OperationID: "skills/get", Profile: "request-count", FundingAccountID: "team", Provider: "aiplex-skills", Meters: map[string]string{"requests": "requests"}},
		{ID: "skill-read", TenantID: tenantID, Plane: usageledger.PlaneSkills, ResourceID: "stepup-skill", OperationID: "resources/read", Profile: "request-count", FundingAccountID: "team", Provider: "aiplex-skills", Meters: map[string]string{"requests": "requests"}},
		{ID: "agent-invoke", TenantID: tenantID, Plane: usageledger.PlaneA2A, ResourceID: "stepup-shared", OperationID: "invoke", Profile: "request-count", FundingAccountID: "team", Provider: "aiplex-agent", Meters: map[string]string{"requests": "requests"}},
		{ID: "delegate-query", TenantID: tenantID, Plane: usageledger.PlaneA2A, ResourceID: "delegate-conn", OperationID: "query", Profile: "request-count", FundingAccountID: "team", Provider: string(cloudagents.GoogleRuntime), Meters: map[string]string{"requests": "requests"}},
	}
	q, err := NewQuotaHost(context.Background(), QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}, Bindings: bindings}, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func setupStepUpEnv(t *testing.T, withQuota bool) (*sharingTrustEnv, *elevationAlertSink, http.Handler) {
	t.Helper()
	env := newSharingTrustEnv(t)
	sink := &elevationAlertSink{}
	elevStore := elevation.NewStore(env.store, elevation.WithRequestTTL(5*time.Minute))
	env.h.Elevations = elevStore
	env.h.Alerts = sink
	if withQuota {
		env.h.clock = func() time.Time { return apQuotaNow }
		env.h.Quota = stepUpQuotaHost(t, "tenant-a")
		env.h.AttachBudgets()
		rawBudget, err := json.Marshal(budgets.Budget{
			ID:      "stepup-req-cap",
			Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "100"},
			Window:  budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
			Members: budgets.Members{Groups: []quotaplex.GroupRef{{Source: auth.MembershipSource(apIssuer, "people"), ID: "eng"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.store.Put(context.Background(), resources.Record{
			TenantID: "tenant-a", Kind: BudgetKind, ID: "stepup-req-cap", Spec: rawBudget,
		}, 0); err != nil {
			t.Fatal(err)
		}
		env.h.budgetCache().Invalidate("tenant-a")
		env.h.ResolveAccess = func(_ context.Context, reqID *models.WIFIdentity) (*models.ResolvedAccess, error) {
			env.mu.Lock()
			defer env.mu.Unlock()
			if env.identity == nil {
				return nil, nil
			}
			idCopy := *env.identity
			if reqID != nil && reqID.PrincipalID != "" && reqID.PrincipalID != idCopy.PrincipalID {
				return nil, nil
			}
			return &models.ResolvedAccess{
				Identity: idCopy,
				Roles:    append([]models.IAMRole(nil), env.roles...),
				Scopes:   append([]string(nil), env.scopes...),
			}, nil
		}
	}
	elevH := NewElevationHandler(elevStore, func(*http.Request) (string, error) { return "tenant-a", nil }, sink, "https://gateway.example", false)
	if env.h.clock != nil {
		elevH.Now = env.h.clock
	}

	r := chi.NewRouter()
	r.Use(RequestID)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			env.mu.Lock()
			id := env.identity
			roles := append([]models.IAMRole(nil), env.roles...)
			scopes := append([]string(nil), env.scopes...)
			env.mu.Unlock()
			ctx := req.Context()
			if id != nil {
				idCopy := *id
				ctx = context.WithValue(ctx, keyWIFIdentity, &idCopy)
				ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
					Identity: idCopy, Roles: roles, Scopes: scopes,
				})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	env.h.MountAccessPointEndpoints(r)
	r.Route("/api/v1", func(r chi.Router) {
		elevH.Mount(r)
		env.h.MountAccessPoints(r)
		r.Post("/skills", env.h.CreateSharedSkill)
		r.Put("/skills/{id}/shares", env.h.UpdateSharedSkillShares)
		r.Post("/a2a/shared", env.h.CreateSharedAgent)
		r.Put("/a2a/shared/{id}/shares", env.h.UpdateSharedAgentShares)
	})
	env.router = r
	return env, sink, r
}

func asStepUpQuotaUser(env *sharingTrustEnv, subject string, roles []models.IAMRole, groups []string, scopes ...string) {
	id := &models.WIFIdentity{
		PrincipalID: auth.CanonicalPrincipalID(apIssuer, "people", subject),
		Subject:     subject,
		Provider:    apIssuer,
		PoolID:      "people",
		IsWorkforce: true,
		Groups:      groups,
		GroupsKnown: true,
		VerifiedEvidence: &models.IdentityEvidence{
			Issuer: apIssuer, PoolID: "people", Subject: subject,
			IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(),
			LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: groups,
		},
	}
	env.mu.Lock()
	env.identity = id
	env.roles = roles
	env.scopes = scopes
	env.mu.Unlock()
}

func TestStepUpCohesion_SkillRESTAndMCPSingleConsume(t *testing.T) {
	env, _, _ := setupStepUpEnv(t, true)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})

	asStepUpQuotaUser(env, "owner", []models.IAMRole{models.RoleAdmin}, []string{"eng"}, apAllScopes...)
	wCreate := env.do(http.MethodPost, "/api/v1/skills", `{
		"id":"stepup-skill",
		"name":"stepup-skill",
		"visibility":"tenant",
		"version":"v1",
		"files":[{"path":"SKILL.md","content":"# Sensitive runbook\n"}]
	}`)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create skill = %d %s", wCreate.Code, wCreate.Body.String())
	}

	putTenantAccessPolicy(t, env.store, "tenant-a", accesspolicy.Policy{
		ID:            "skill-approval",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneSkill},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{{
			ID:       "approve-stepup-skill",
			Planes:   []string{accesspolicy.PlaneSkill},
			Effect:   accesspolicy.EffectRequireApproval,
			Subjects: accesspolicy.SubjectSpec{Any: true},
			Targets:  accesspolicy.TargetSpec{Skills: []string{"stepup-skill"}},
			Approval: &accesspolicy.ApprovalSpec{TTLSeconds: 300, MaxUses: 1},
		}},
	})

	asStepUpQuotaUser(env, "alice", nil, []string{"eng"}, apAllScopes...)

	// 1. REST skill bundle fetch returns 403 APPROVAL_REQUIRED with RFC 9470 challenge headers.
	wRestChall := env.do(http.MethodGet, "/ap/team-ap/skills/stepup-skill/bundle", "")
	elevRest := wRestChall.Header().Get(elevationHeaderID)
	if wRestChall.Code != http.StatusForbidden || elevRest == "" || wRestChall.Header().Get("WWW-Authenticate") == "" || !strings.Contains(wRestChall.Body.String(), "APPROVAL_REQUIRED") {
		t.Fatalf("expected 403 APPROVAL_REQUIRED + headers on REST skill bundle, got %d hdr=%v body=%s", wRestChall.Code, wRestChall.Header(), wRestChall.Body.String())
	}

	// Reviewer approves single-use REST grant.
	asStepUpQuotaUser(env, "reviewer", []models.IAMRole{models.RoleAdmin}, []string{"sec"})
	if wApp := env.do(http.MethodPost, "/api/v1/approvals/"+elevRest+"/approve", `{"reason":"ok"}`); wApp.Code != http.StatusOK {
		t.Fatalf("approve REST = %d %s", wApp.Code, wApp.Body.String())
	}

	// Retry REST bundle fetch with quota enabled -> 200 OK (no double-consume between pre-check and Quota.Reauthorize!).
	asStepUpQuotaUser(env, "alice", nil, []string{"eng"}, apAllScopes...)
	wRestOK := env.do(http.MethodGet, "/ap/team-ap/skills/stepup-skill/bundle", "", elevationHeaderID, elevRest)
	if wRestOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on approved REST skill bundle with max_uses=1, got %d body=%s", wRestOK.Code, wRestOK.Body.String())
	}
	// Single-use REST grant cannot be replayed.
	wRestReplay := env.do(http.MethodGet, "/ap/team-ap/skills/stepup-skill/bundle", "", elevationHeaderID, elevRest)
	if wRestReplay.Code != http.StatusForbidden || !strings.Contains(wRestReplay.Body.String(), "APPROVAL_INVALID") {
		t.Fatalf("expected 403 APPROVAL_INVALID on REST replay, got %d body=%s", wRestReplay.Code, wRestReplay.Body.String())
	}

	// Verify ledger recorded ApprovalID for the REST skill bundle pull.
	page, _ := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{Plane: usageledger.PlaneSkills}, Limit: 10})
	if len(page.Records) == 0 || page.Records[0].ApprovalID != elevRest {
		t.Fatalf("expected ApprovalID=%q in skills ledger, got %+v", elevRest, page.Records)
	}

	// 2. MCP skills/list must NOT challenge or issue elevations; MCP skills/get returns APPROVAL_REQUIRED + headers + data.
	wList := env.do(http.MethodPost, "/ap/team-ap/mcp", `{"jsonrpc":"2.0","id":1,"method":"skills/list"}`)
	if wList.Code != http.StatusOK || wList.Header().Get(elevationHeaderID) != "" {
		t.Fatalf("skills/list must not challenge: %d hdr=%v body=%s", wList.Code, wList.Header(), wList.Body.String())
	}

	wMCPChall := env.do(http.MethodPost, "/ap/team-ap/mcp", `{"jsonrpc":"2.0","id":2,"method":"skills/get","params":{"name":"stepup-skill"}}`)
	elevMCP := wMCPChall.Header().Get(elevationHeaderID)
	if elevMCP == "" || wMCPChall.Header().Get("WWW-Authenticate") == "" || wMCPChall.Header().Get(errorcode.Header) != "APPROVAL_REQUIRED" {
		t.Fatalf("expected RFC 9470 challenge headers on MCP skills/get, got hdr=%v body=%s", wMCPChall.Header(), wMCPChall.Body.String())
	}
	var mcpErrResp struct {
		Error *struct {
			Code int            `json:"code"`
			Data map[string]any `json:"data"`
		} `json:"error"`
	}
	_ = json.Unmarshal(wMCPChall.Body.Bytes(), &mcpErrResp)
	if mcpErrResp.Error == nil || mcpErrResp.Error.Code != toolexec.RPCForbidden || mcpErrResp.Error.Data["elevation_id"] != elevMCP {
		t.Fatalf("expected JSON-RPC -32003 + elevation_id in error.data, got %s", wMCPChall.Body.String())
	}

	// Approve MCP skills/get grant and verify single execution succeeds + no replay.
	asStepUpQuotaUser(env, "reviewer", []models.IAMRole{models.RoleAdmin}, []string{"sec"})
	if wApp := env.do(http.MethodPost, "/api/v1/approvals/"+elevMCP+"/approve", `{"reason":"ok"}`); wApp.Code != http.StatusOK {
		t.Fatalf("approve MCP = %d %s", wApp.Code, wApp.Body.String())
	}
	asStepUpQuotaUser(env, "alice", nil, []string{"eng"}, apAllScopes...)
	wMCPOK := env.do(http.MethodPost, "/ap/team-ap/mcp", `{"jsonrpc":"2.0","id":3,"method":"skills/get","params":{"name":"stepup-skill"}}`, elevationHeaderID, elevMCP)
	if wMCPOK.Code != http.StatusOK || strings.Contains(wMCPOK.Body.String(), `"error"`) {
		t.Fatalf("expected MCP skills/get success after approval, got %d body=%s", wMCPOK.Code, wMCPOK.Body.String())
	}
	wMCPReplay := env.do(http.MethodPost, "/ap/team-ap/mcp", `{"jsonrpc":"2.0","id":4,"method":"skills/get","params":{"name":"stepup-skill"}}`, elevationHeaderID, elevMCP)
	if !strings.Contains(wMCPReplay.Body.String(), "APPROVAL_INVALID") && wMCPReplay.Header().Get(errorcode.Header) != "APPROVAL_INVALID" {
		t.Fatalf("expected MCP replay refusal, got hdr=%v body=%s", wMCPReplay.Header(), wMCPReplay.Body.String())
	}
}

func TestStepUpCohesion_SharedAgentDelegateAndQuotaSingleConsume(t *testing.T) {
	env, _, _ := setupStepUpEnv(t, true)
	_ = seedNativeAgentConnection(t, env, "delegate-conn")
	aclRaw, _ := json.Marshal(AgentConnectionACL{
		ConnectionID: "delegate-conn",
		TenantID:     "tenant-a",
		Owner:        sharing.Owner{PrincipalID: auth.CanonicalPrincipalID(apIssuer, "people", "owner")},
		Visibility:   sharing.VisibilityTenant,
	})
	if _, err := env.store.Put(context.Background(), resources.Record{TenantID: "tenant-a", Kind: KindAgentConnectionACL, ID: "delegate-conn", Spec: aclRaw}, 0); err != nil {
		t.Fatal(err)
	}

	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
		Agents:      []AccessPointAgent{{Name: "delegate-conn", ConnectionRef: "delegate-conn"}},
	})

	asStepUpQuotaUser(env, "owner", []models.IAMRole{models.RoleAdmin}, []string{"eng"}, apAllScopes...)
	wAg := env.do(http.MethodPost, "/api/v1/a2a/shared", `{
		"id":"stepup-shared",
		"name":"Step-Up Shared Agent",
		"visibility":"tenant",
		"version":"v1",
		"spec":{
			"name":"Step-Up Shared Agent",
			"instructions":"Delegate safely",
			"delegate_connection_id":"delegate-conn"
		}
	}`)
	if wAg.Code != http.StatusCreated {
		t.Fatalf("create shared agent = %d %s", wAg.Code, wAg.Body.String())
	}

	putTenantAccessPolicy(t, env.store, "tenant-a", accesspolicy.Policy{
		ID:            "agent-approval",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneAgent},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{{
			ID:       "approve-shared",
			Planes:   []string{accesspolicy.PlaneAgent},
			Effect:   accesspolicy.EffectRequireApproval,
			Subjects: accesspolicy.SubjectSpec{Any: true},
			Targets:  accesspolicy.TargetSpec{Agents: []string{"stepup-shared"}},
			Approval: &accesspolicy.ApprovalSpec{TTLSeconds: 300, MaxUses: 1},
		}},
	})

	asStepUpQuotaUser(env, "alice", nil, []string{"eng"}, apAllScopes...)
	invokeBody := `{"input":"run check","operation":"query"}`
	wChall := env.do(http.MethodPost, "/ap/team-ap/agents/stepup-shared/invoke", invokeBody)
	elevID := wChall.Header().Get(elevationHeaderID)
	if wChall.Code != http.StatusForbidden || elevID == "" || wChall.Header().Get("WWW-Authenticate") == "" || !strings.Contains(wChall.Body.String(), "APPROVAL_REQUIRED") {
		t.Fatalf("expected 403 APPROVAL_REQUIRED + headers on shared agent, got %d hdr=%v body=%s", wChall.Code, wChall.Header(), wChall.Body.String())
	}

	asStepUpQuotaUser(env, "reviewer", []models.IAMRole{models.RoleAdmin}, []string{"sec"})
	if wApp := env.do(http.MethodPost, "/api/v1/approvals/"+elevID+"/approve", `{"reason":"ok"}`); wApp.Code != http.StatusOK {
		t.Fatalf("approve agent = %d %s", wApp.Code, wApp.Body.String())
	}

	// Retry once: rawBody != delegateForwardBody AND Quota.Reauthorize both run in one request.
	// max_uses=1 MUST allow this request and NOT double-consume!
	asStepUpQuotaUser(env, "alice", nil, []string{"eng"}, apAllScopes...)
	wOK := env.do(http.MethodPost, "/ap/team-ap/agents/stepup-shared/invoke", invokeBody, elevationHeaderID, elevID)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on approved shared agent with max_uses=1, got %d body=%s", wOK.Code, wOK.Body.String())
	}

	// Second request with the same single-use grant must fail.
	wReplay := env.do(http.MethodPost, "/ap/team-ap/agents/stepup-shared/invoke", invokeBody, elevationHeaderID, elevID)
	if wReplay.Code != http.StatusForbidden || !strings.Contains(wReplay.Body.String(), "APPROVAL_INVALID") {
		t.Fatalf("expected 403 APPROVAL_INVALID on replay, got %d body=%s", wReplay.Code, wReplay.Body.String())
	}

	page, _ := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{
		Filter: usageledger.Filter{Plane: usageledger.PlaneA2A},
		Limit:  10,
	})
	var foundApproval bool
	for _, rec := range page.Records {
		if rec.ResourceID == "stepup-shared" && rec.ApprovalID == elevID {
			foundApproval = true
			break
		}
	}
	if !foundApproval {
		t.Fatalf("expected ApprovalID=%q in A2A ledger for stepup-shared, got %+v", elevID, page.Records)
	}
}

func TestStepUpCohesion_A2AGatewaySingleConsumeAndNoSpuriousPolicyDenialAlert(t *testing.T) {
	fx := newA2ATestFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":"1","result":{"id":"task-1","status":{"state":"completed"}}}`))
	})
	elevStore := elevation.NewStore(fx.store, elevation.WithRequestTTL(5*time.Minute))
	fx.connected.Elevations = elevStore
	fx.connected.Alerts = fx.alerts
	fx.connected.clock = fx.clock
	elevH := NewElevationHandler(elevStore, func(*http.Request) (string, error) { return fx.tenantID, nil }, fx.alerts, "https://a2a.example", false)
	elevH.Now = fx.clock

	// Re-mount Elevations routes alongside existing A2A router.
	r := chi.NewRouter()
	r.Use(RequestID)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			fx.idMu.Lock()
			id := fx.identity
			roles := append([]models.IAMRole(nil), fx.roles...)
			scopes := append([]string(nil), fx.scopes...)
			fx.idMu.Unlock()
			ctx := req.Context()
			if id != nil {
				idCopy := *id
				ctx = context.WithValue(ctx, keyWIFIdentity, &idCopy)
				ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: idCopy, Roles: roles, Scopes: scopes})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	fx.connected.MountAccessPointEndpoints(r, fx.gateway.MountAP)
	r.Route("/api/v1", elevH.Mount)
	fx.router = r

	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	fx.putAgentConn("stepup-a2a", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: aliceID},
		Visibility: sharing.VisibilityTenant,
	})
	fx.putAP(AccessPoint{
		ID:          "ap-a2a",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Principals: []string{aliceID}},
		Agents:      []AccessPointAgent{{Name: "a2a-bot", ConnectionRef: "stepup-a2a"}},
	})

	putTenantAccessPolicy(t, fx.store, fx.tenantID, accesspolicy.Policy{
		ID:            "a2a-stepup",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneAgent},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{{
			ID:       "approve-a2a",
			Planes:   []string{accesspolicy.PlaneAgent},
			Effect:   accesspolicy.EffectRequireApproval,
			Subjects: accesspolicy.SubjectSpec{Any: true},
			Targets:  accesspolicy.TargetSpec{Agents: []string{"stepup-a2a"}},
			Approval: &accesspolicy.ApprovalSpec{TTLSeconds: 300, MaxUses: 1},
		}},
	})

	fx.asUser("alice", "", nil, []string{"eng"}, "a2a:agent:stepup-a2a:*")
	rpcBody := `{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"task-1","message":{"role":"user","parts":[{"text":"hi"}]}}}`
	wChall := fx.do(http.MethodPost, "/ap/ap-a2a/a2a/a2a-bot", rpcBody)
	elevID := wChall.Header().Get(elevationHeaderID)
	if wChall.Code != http.StatusForbidden || elevID == "" || wChall.Header().Get("WWW-Authenticate") == "" || !strings.Contains(wChall.Body.String(), "APPROVAL_REQUIRED") {
		t.Fatalf("expected 403 APPROVAL_REQUIRED + headers on A2A gateway, got %d hdr=%v body=%s", wChall.Code, wChall.Header(), wChall.Body.String())
	}

	// Must emit approval.required ONLY — never a spurious policy.denial alert!
	for _, ev := range fx.alerts.Events() {
		if ev.Type == alerts.EventPolicyDenial {
			t.Fatalf("unexpected EventPolicyDenial emitted on APPROVAL_REQUIRED: %+v", fx.alerts.Events())
		}
	}

	fx.asUser("reviewer", "", []models.IAMRole{models.RoleAdmin}, []string{"sec"})
	reqApp := httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+elevID+"/approve", strings.NewReader(`{"reason":"ok"}`))
	wApp := httptest.NewRecorder()
	fx.router.ServeHTTP(wApp, reqApp)
	if wApp.Code != http.StatusOK {
		t.Fatalf("approve A2A = %d %s", wApp.Code, wApp.Body.String())
	}

	// Retry once with max_uses=1 -> 200 OK (no double-consume between pre-check and AuthorizeFunc!).
	fx.asUser("alice", "", nil, []string{"eng"}, "a2a:agent:stepup-a2a:*")
	reqOK := httptest.NewRequest(http.MethodPost, "/ap/ap-a2a/a2a/a2a-bot", strings.NewReader(rpcBody))
	reqOK.Header.Set("Content-Type", "application/json")
	reqOK.Header.Set(elevationHeaderID, elevID)
	wOK := httptest.NewRecorder()
	fx.router.ServeHTTP(wOK, reqOK)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on approved A2A gateway with max_uses=1, got %d body=%s", wOK.Code, wOK.Body.String())
	}

	// Replay fails cleanly.
	reqRep := httptest.NewRequest(http.MethodPost, "/ap/ap-a2a/a2a/a2a-bot", strings.NewReader(rpcBody))
	reqRep.Header.Set("Content-Type", "application/json")
	reqRep.Header.Set(elevationHeaderID, elevID)
	wRep := httptest.NewRecorder()
	fx.router.ServeHTTP(wRep, reqRep)
	if wRep.Code != http.StatusForbidden || !strings.Contains(wRep.Body.String(), "APPROVAL_INVALID") {
		t.Fatalf("expected 403 APPROVAL_INVALID on A2A replay, got %d body=%s", wRep.Code, wRep.Body.String())
	}
}

func TestStepUpCohesion_AccessPointAgentAliasPolicyNotBypassed(t *testing.T) {
	env, _, _ := setupStepUpEnv(t, false)
	_ = seedNativeAgentConnection(t, env, "conn-backend")
	_ = seedNativeAgentConnection(t, env, "delegate-conn")

	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	for _, id := range []string{"conn-backend", "delegate-conn"} {
		aclRaw, _ := json.Marshal(AgentConnectionACL{
			ConnectionID: id,
			TenantID:     "tenant-a",
			Owner:        sharing.Owner{PrincipalID: bobID},
			Visibility:   sharing.VisibilityTenant,
		})
		if _, err := env.store.Put(context.Background(), resources.Record{TenantID: "tenant-a", Kind: KindAgentConnectionACL, ID: id, Spec: aclRaw}, 0); err != nil {
			t.Fatal(err)
		}
	}

	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Agents: []AccessPointAgent{
			{Name: "aliased-bot", ConnectionRef: "conn-backend"},
			{Name: "aliased-delegate", ConnectionRef: "delegate-conn"},
		},
	})

	asStepUpQuotaUser(env, "bob", []models.IAMRole{models.RoleAdmin}, []string{"eng"}, apAllScopes...)
	wCreate := env.do(http.MethodPost, "/api/v1/a2a/shared", `{
		"id":"aliased-parent",
		"name":"Aliased Parent",
		"visibility":"tenant",
		"version":"v1",
		"spec":{
			"name":"Aliased Parent",
			"instructions":"Delegate via alias",
			"delegate_connection_id":"delegate-conn"
		}
	}`)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create shared agent = %d %s", wCreate.Code, wCreate.Body.String())
	}

	putTenantAccessPolicy(t, env.store, "tenant-a", accesspolicy.Policy{
		ID:            "deny-aliased-agent-names",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneAgent},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-direct-alias",
				Planes:   []string{accesspolicy.PlaneAgent},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Any: true},
				Targets:  accesspolicy.TargetSpec{Agents: []string{"aliased-bot"}},
			},
			{
				ID:       "deny-delegate-alias",
				Planes:   []string{accesspolicy.PlaneAgent},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Any: true},
				Targets:  accesspolicy.TargetSpec{Agents: []string{"aliased-delegate"}},
			},
		},
	})

	asStepUpQuotaUser(env, "alice", nil, []string{"eng"}, apAllScopes...)
	wDirect := env.do(http.MethodPost, "/ap/team-ap/agents/aliased-bot/invoke", `{"input":"hi","operation":"query"}`)
	if wDirect.Code != http.StatusForbidden || !strings.Contains(wDirect.Body.String(), "ACCESS_POLICY_DENIED") {
		t.Fatalf("expected 403 ACCESS_POLICY_DENIED for direct alias target, got %d body=%s", wDirect.Code, wDirect.Body.String())
	}

	wShared := env.do(http.MethodPost, "/ap/team-ap/agents/aliased-parent/invoke", `{"input":"hi","operation":"query"}`)
	if wShared.Code != http.StatusForbidden || !strings.Contains(wShared.Body.String(), "ACCESS_POLICY_DENIED") {
		t.Fatalf("expected 403 ACCESS_POLICY_DENIED for delegate alias target, got %d body=%s", wShared.Code, wShared.Body.String())
	}
}

func TestStepUpCohesion_ManagedDelegationAndMultiStepElevation(t *testing.T) {
	env, _, _ := setupStepUpEnv(t, false)
	_ = seedNativeAgentConnection(t, env, "delegate-conn")

	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	aclRaw, _ := json.Marshal(AgentConnectionACL{
		ConnectionID: "delegate-conn",
		TenantID:     "tenant-a",
		Owner:        sharing.Owner{PrincipalID: bobID},
		Visibility:   sharing.VisibilityTenant,
	})
	if _, err := env.store.Put(context.Background(), resources.Record{TenantID: "tenant-a", Kind: KindAgentConnectionACL, ID: "delegate-conn", Spec: aclRaw}, 0); err != nil {
		t.Fatal(err)
	}

	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Agents:      []AccessPointAgent{{Name: "delegate-conn", ConnectionRef: "delegate-conn"}},
	})

	asStepUpQuotaUser(env, "bob", []models.IAMRole{models.RoleAdmin}, []string{"eng"}, apAllScopes...)
	wChildCreate := env.do(http.MethodPost, "/api/v1/a2a/shared", `{
		"id":"child-stepup",
		"name":"Child StepUp",
		"visibility":"tenant",
		"version":"v1",
		"spec":{
			"name":"Child StepUp",
			"instructions":"Child helper",
			"delegate_connection_id":"delegate-conn"
		}
	}`)
	if wChildCreate.Code != http.StatusCreated {
		t.Fatalf("create child agent = %d %s", wChildCreate.Code, wChildCreate.Body.String())
	}
	var childResp SharedAgentView
	_ = json.Unmarshal(wChildCreate.Body.Bytes(), &childResp)

	wParentCreate := env.do(http.MethodPost, "/api/v1/a2a/shared", `{
		"id":"parent-stepup",
		"name":"Parent StepUp",
		"visibility":"tenant",
		"version":"v1",
		"spec":{
			"name":"Parent StepUp",
			"delegation":{
				"children":[{"agent_id":"child-stepup","digest":`+jsonStringLiteral(childResp.LatestDigest)+`}]
			}
		}
	}`)
	if wParentCreate.Code != http.StatusCreated {
		t.Fatalf("create parent agent = %d %s", wParentCreate.Code, wParentCreate.Body.String())
	}

	putTenantAccessPolicy(t, env.store, "tenant-a", accesspolicy.Policy{
		ID:            "multi-step-delegation-approval",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneAgent},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:       "approve-parent",
				Planes:   []string{accesspolicy.PlaneAgent},
				Effect:   accesspolicy.EffectRequireApproval,
				Subjects: accesspolicy.SubjectSpec{Any: true},
				Targets:  accesspolicy.TargetSpec{Agents: []string{"parent-stepup"}},
				Approval: &accesspolicy.ApprovalSpec{TTLSeconds: 300, MaxUses: 1},
			},
			{
				ID:       "approve-child",
				Planes:   []string{accesspolicy.PlaneAgent},
				Effect:   accesspolicy.EffectRequireApproval,
				Subjects: accesspolicy.SubjectSpec{Any: true},
				Targets:  accesspolicy.TargetSpec{Agents: []string{"child-stepup"}},
				Approval: &accesspolicy.ApprovalSpec{TTLSeconds: 300, MaxUses: 1},
			},
		},
	})

	invokeBody := `{"input":"run hierarchy"}`

	// Step 1: First call challenges for parent-stepup.
	asStepUpQuotaUser(env, "alice", nil, []string{"eng"}, apAllScopes...)
	wChall1 := env.do(http.MethodPost, "/ap/team-ap/agents/parent-stepup/invoke", invokeBody)
	elevParent1 := wChall1.Header().Get(elevationHeaderID)
	if wChall1.Code != http.StatusForbidden || elevParent1 == "" {
		t.Fatalf("expected parent APPROVAL_REQUIRED challenge, got %d hdr=%v body=%s", wChall1.Code, wChall1.Header(), wChall1.Body.String())
	}

	asStepUpQuotaUser(env, "reviewer", []models.IAMRole{models.RoleAdmin}, []string{"sec"})
	if wApp := env.do(http.MethodPost, "/api/v1/approvals/"+elevParent1+"/approve", `{"reason":"ok"}`); wApp.Code != http.StatusOK {
		t.Fatalf("approve parent1 = %d %s", wApp.Code, wApp.Body.String())
	}

	// Step 2: Replaying with ONLY elevParent1 must NOT fail with DELEGATION_DENIED or APPROVAL_INVALID;
	// it must advance cleanly to child-stepup and issue an APPROVAL_REQUIRED challenge + WWW-Authenticate header!
	asStepUpQuotaUser(env, "alice", nil, []string{"eng"}, apAllScopes...)
	wChall2 := env.do(http.MethodPost, "/ap/team-ap/agents/parent-stepup/invoke", invokeBody, elevationHeaderID, elevParent1)
	elevChild := wChall2.Header().Get(elevationHeaderID)
	if wChall2.Code != http.StatusForbidden || elevChild == "" || wChall2.Header().Get("WWW-Authenticate") == "" || !strings.Contains(wChall2.Body.String(), "APPROVAL_REQUIRED") {
		t.Fatalf("expected child APPROVAL_REQUIRED challenge with WWW-Authenticate after parent approval, got %d hdr=%v body=%s", wChall2.Code, wChall2.Header(), wChall2.Body.String())
	}

	// Now acquire a fresh parent grant and approve BOTH parent2 + child, then pass comma-separated header.
	wChallParent2 := env.do(http.MethodPost, "/ap/team-ap/agents/parent-stepup/invoke", invokeBody)
	elevParent2 := wChallParent2.Header().Get(elevationHeaderID)
	if elevParent2 == "" {
		t.Fatalf("expected parent2 challenge, got %d %s", wChallParent2.Code, wChallParent2.Body.String())
	}
	asStepUpQuotaUser(env, "reviewer", []models.IAMRole{models.RoleAdmin}, []string{"sec"})
	for _, eid := range []string{elevParent2, elevChild} {
		if wApp := env.do(http.MethodPost, "/api/v1/approvals/"+eid+"/approve", `{"reason":"ok"}`); wApp.Code != http.StatusOK {
			t.Fatalf("approve %s = %d %s", eid, wApp.Code, wApp.Body.String())
		}
	}

	asStepUpQuotaUser(env, "alice", nil, []string{"eng"}, apAllScopes...)
	wOK := env.do(http.MethodPost, "/ap/team-ap/agents/parent-stepup/invoke", invokeBody, elevationHeaderID, elevParent2+", "+elevChild)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200 OK with comma-separated multi-step elevation grants, got %d body=%s", wOK.Code, wOK.Body.String())
	}
}

func jsonStringLiteral(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
