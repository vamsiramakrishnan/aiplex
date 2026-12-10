package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type failingGetStore struct {
	resources.Store
	failKind string
	err      error
}

func (s failingGetStore) Get(ctx context.Context, tenantID, kind, id string) (resources.Record, error) {
	if kind == s.failKind {
		return resources.Record{}, s.err
	}
	return s.Store.Get(ctx, tenantID, kind, id)
}

func TestMarketplaceHandler_ModelPlanePolicyFilterAndAlertsBridge(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")

	// Save two model surfaces with secret credentials that must NEVER leak.
	for _, spec := range []struct {
		id, provider, protocol string
		models                 []string
	}{
		{"model-allowed", modelapi.ProviderOpenAI, modelapi.ProtocolOpenAIChat, []string{"gpt-4o"}},
		{"model-denied", modelapi.ProviderAnthropic, modelapi.ProtocolAnthropicMessages, []string{"claude-sonnet-4-5"}},
	} {
		raw, _ := json.Marshal(ModelConnection{
			Surface: modelapi.Surface{
				ID:         spec.id,
				Protocol:   spec.protocol,
				Origin:     "https://secret-upstream.internal",
				APIVersion: "v1",
				Location:   "global",
				Models:     spec.models,
				Provider:   &modelapi.Provider{ID: spec.provider},
			},
			IdentityRef: "secret-identity-ref",
			Auth:        &toolcredential.Auth{Type: toolcredential.Bearer, SecretRef: "secret-vault"},
		})
		if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindModelSurface, ID: spec.id, Spec: raw}, 0); err != nil {
			t.Fatal(err)
		}
	}

	// Compiled AccessPolicy denies model-denied by ScopeModelSurface.
	pol := accesspolicy.Policy{
		ID:     "deny-model-surface",
		Mode:   accesspolicy.ModeEnforce,
		Planes: []string{accesspolicy.PlaneModel},
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeModelSurface, ID: "model-denied"},
		Rules: []accesspolicy.Rule{
			{ID: "deny-all", Planes: []string{accesspolicy.PlaneModel}, Effect: accesspolicy.EffectDeny, When: "true"},
		},
	}
	polRaw, _ := json.Marshal(pol)
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: accesspolicy.Kind, ID: pol.ID, Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	// Record a model call so DistinctPrincipals & DistinctWorkforceUsers populate cleanly.
	recSpec, err := fx.store.Get(ctx, "tenant-a", marketplace.KindModelSurface, "model-allowed")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	if err := fx.ledger.Append(ctx, usageledger.Record{
		ID: "m_model_1", TenantID: "tenant-a", StartedAt: now, FinishedAt: now.Add(15 * time.Millisecond),
		LatencyMS: 15, LatencyKnown: true, Plane: usageledger.PlaneLLM, ResourceID: "model-allowed",
		ResourceDigest: agentConnectionDigest(recSpec.Spec), ModelID: "gpt-4o",
		PrincipalID: aliceID, CallerKind: CallerUser, Status: usageledger.StatusOK,
		Source: usageledger.SourceManaged, Requests: 1,
		Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "120", Scale: 6},
	}); err != nil {
		t.Fatal(err)
	}

	fx.setCaller("tenant-a", "alice", "", []models.IAMRole{models.RoleViewer}, nil)
	rec := fx.doGet("/api/v1/marketplace?plane=model")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /marketplace?plane=model = %d %s", rec.Code, rec.Body.String())
	}
	var page marketplace.CatalogPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 || page.Entries[0].ID != "model-allowed" {
		t.Fatalf("expected only model-allowed, got %+v", page.Entries)
	}
	if page.Entries[0].DistinctPrincipals == nil || *page.Entries[0].DistinctPrincipals != 1 ||
		page.Entries[0].DistinctWorkforceUsers == nil || *page.Entries[0].DistinctWorkforceUsers != 1 {
		t.Fatalf("unexpected principal/workforce counts: %+v", page.Entries[0])
	}
	body := rec.Body.String()
	for _, leaked := range []string{"secret-upstream", "secret-identity-ref", "secret-vault"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("secret %q leaked in response: %s", leaked, body)
		}
	}

	// Non-operator analytics denial and include_unadmitted denial route through alerts_bridge.go with sanitization.
	recDenied := fx.doGet("/api/v1/marketplace?include_unadmitted=true")
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for include_unadmitted by viewer, got %d", recDenied.Code)
	}
	evs := fx.alerts.Events()
	if len(evs) == 0 || evs[0].Type != alerts.EventPolicyDenial || evs[0].Title != "Marketplace policy denial" || evs[0].ValidateContentFree() != nil {
		t.Fatalf("expected sanitized bridge policy denial alert, got %+v", evs)
	}

	// Operator analytics supports ?plane=model and includes Cost slice.
	fx.setCaller("tenant-a", "admin-user", "", []models.IAMRole{models.RoleAdmin}, nil)
	anaRec := fx.doGet("/api/v1/marketplace/analytics?plane=model&since=2026-05-01T09:00:00Z&until=2026-05-01T11:00:00Z")
	if anaRec.Code != http.StatusOK {
		t.Fatalf("GET /marketplace/analytics?plane=model = %d %s", anaRec.Code, anaRec.Body.String())
	}
	var report marketplace.AnalyticsReport
	if err := json.Unmarshal(anaRec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Rows) != 1 || report.Rows[0].Plane != marketplace.PlaneModel || report.Rows[0].ResourceKind != marketplace.KindModelSurface {
		t.Fatalf("unexpected model analytics rows: %+v", report.Rows)
	}
	if len(report.Rows[0].Cost) != 1 || report.Rows[0].Cost[0].Amount != "120" {
		t.Fatalf("expected Cost slice with Amount 120, got %+v", report.Rows[0].Cost)
	}
}

func TestMarketplaceHandler_StoreErrorPropagatesInPolicyFacts(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	owner := sharing.Caller{TenantID: "tenant-a", PrincipalID: "p-owner", IsAdmin: true}
	alice := sharing.Caller{TenantID: "tenant-a", PrincipalID: "p-alice", CallerKind: sharing.CallerUser}
	skillsSvc := skillsplex.NewService(fx.store)
	if _, _, err := skillsSvc.Create(ctx, owner, skillsplex.CreateInput{
		ID: "sk-1", Name: "sk-1", Version: "v1", Visibility: sharing.VisibilityTenant,
		Files: []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# SK"}},
	}); err != nil {
		t.Fatal(err)
	}
	agentsSvc := agentplex.NewService(fx.store)
	if _, _, err := agentsSvc.Create(ctx, owner, agentplex.CreateInput{
		ID: "ag-shared", Version: "v1", Visibility: sharing.VisibilityTenant,
		Spec: agentplex.AgentSpec{Name: "ag-shared", Description: "shared agent", Model: "gpt-4o"},
	}); err != nil {
		t.Fatal(err)
	}
	rawConn, _ := json.Marshal(map[string]any{
		"id":         "ag-conn",
		"tenant_id":  "tenant-a",
		"name":       "ag-conn",
		"provider":   "bedrock",
		"visibility": sharing.VisibilityTenant,
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: agentplex.KindAgentConnection, ID: "ag-conn", Spec: rawConn}, 0); err != nil {
		t.Fatal(err)
	}
	rawModel, _ := json.Marshal(ModelConnection{Surface: modelapi.Surface{ID: "ms-1", Protocol: modelapi.ProtocolOpenAIChat, Models: []string{"gpt-4o"}, Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI}}})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindModelSurface, ID: "ms-1", Spec: rawModel}, 0); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("db get failed")
	pol := &accesspolicy.CompiledPolicy{}

	// Catalog has its own good store so listing succeeds and invokes policyFilter -> loadSkillFacts / loadAgentFacts / loadModelFacts fail closed!
	for _, kind := range []string{skillsplex.KindSkill, marketplace.KindModelSurface, agentplex.KindSharedAgent, agentplex.KindAgentConnection} {
		t.Run("fail_"+kind, func(t *testing.T) {
			mh := NewMarketplaceHandlerWithDeps(MarketplaceDeps{
				Store: failingGetStore{Store: fx.store, failKind: kind, err: boom},
				Catalog: marketplace.NewCatalogService(
					fx.store,
					marketplace.WithSkillsService(skillsSvc),
					marketplace.WithAgentsService(agentsSvc),
				),
				ResolveTenant: func(http.ResponseWriter, *http.Request) (string, bool) { return "tenant-a", true },
				SharingCaller: func(*http.Request, string) (sharing.Caller, error) { return alice, nil },
				CompiledAccessPolicies: func(context.Context, string) ([]*accesspolicy.CompiledPolicy, error) {
					return []*accesspolicy.CompiledPolicy{pol}, nil
				},
			})
			req := httptest.NewRequest(http.MethodGet, "/api/v1/marketplace", nil)
			rec := httptest.NewRecorder()
			mh.GetMarketplace(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("expected 500 fail closed when %s Get fails, got %d %s", kind, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestMarketplaceHandler_SkillAnalyticsCorroboratesMCPAndA2A(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	appendRec := func(r usageledger.Record) {
		t.Helper()
		if err := fx.ledger.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	traceMCP := "11111111111111111111111111111111"
	traceA2A := "22222222222222222222222222222222"
	appendRec(usageledger.Record{
		ID: "mcp_parent", TenantID: "tenant-a", StartedAt: now.Add(-10 * time.Minute), FinishedAt: now.Add(-10*time.Minute + 25*time.Millisecond),
		LatencyMS: 25, LatencyKnown: true, Plane: usageledger.PlaneMCP, ResourceID: "docs-mcp", ToolName: "read_doc",
		PrincipalID: "u-mcp", TraceID: traceMCP, CallerSpanID: "aaaa111111111111", SpanID: "aaaa111111111111",
		Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
	})
	appendRec(usageledger.Record{
		ID: "a2a_parent", TenantID: "tenant-a", StartedAt: now.Add(time.Minute), FinishedAt: now.Add(time.Minute + 30*time.Millisecond),
		LatencyMS: 30, LatencyKnown: true, Plane: usageledger.PlaneA2A, ResourceID: "helper-agent",
		RequestID: "req-a2a-parent", PrincipalID: "u-a2a", TraceID: traceA2A,
		Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
	})
	for _, ver := range []struct {
		v, d string
		mins int
	}{
		{"v1", "sha256:aaaa", 1},
		{"v2", "sha256:bbbb", 2},
	} {
		appendRec(usageledger.Record{
			ID: "sk_http_" + ver.v, TenantID: "tenant-a", StartedAt: now.Add(time.Duration(ver.mins) * time.Minute), FinishedAt: now.Add(time.Duration(ver.mins)*time.Minute + 10*time.Millisecond),
			LatencyMS: 10, LatencyKnown: true, Plane: usageledger.PlaneSkills, ResourceID: "skill-x",
			ResourceVersion: ver.v, ResourceDigest: ver.d, PrincipalID: "u-mcp",
			Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
		})
	}
	appendRec(usageledger.Record{
		ID: "rep_http_mcp", TenantID: "tenant-a", StartedAt: now.Add(time.Minute), FinishedAt: now.Add(time.Minute),
		Plane: usageledger.PlaneSkills, ResourceID: "skill-x", SkillName: "skill-x",
		ResourceVersion: "v1", ResourceDigest: "sha256:aaaa",
		PrincipalID: "u-mcp", TraceID: traceMCP, SpanID: "bbbb222222222222",
		Status: usageledger.StatusOK, Source: usageledger.SourceReported, Requests: 1,
		Cost:               usageledger.UnknownCost(),
		ReportedAttributes: map[string]string{"skill_event": "skill_activated", "trigger": "explicit"},
	})
	appendRec(usageledger.Record{
		ID: "rep_http_a2a", TenantID: "tenant-a", StartedAt: now.Add(2 * time.Minute), FinishedAt: now.Add(2 * time.Minute),
		Plane: usageledger.PlaneSkills, ResourceID: "skill-x", SkillName: "skill-x",
		ResourceVersion: "v1", ResourceDigest: "sha256:aaaa",
		PrincipalID: "u-a2a", ParentRequestID: "req-a2a-parent",
		Status: usageledger.StatusOK, Source: usageledger.SourceReported, Requests: 1,
		Cost:               usageledger.UnknownCost(),
		ReportedAttributes: map[string]string{"skill_event": "skill_activated", "trigger": "proactive"},
	})

	fx.setCaller("tenant-a", "admin-user", "", []models.IAMRole{models.RoleAdmin}, nil)
	rec := fx.doGet("/api/v1/marketplace/analytics?plane=skill&include_reported=true&since=2026-05-01T09:30:00Z&until=2026-05-01T11:00:00Z")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /marketplace/analytics?plane=skill = %d %s", rec.Code, rec.Body.String())
	}
	var full marketplace.AnalyticsReport
	if err := json.Unmarshal(rec.Body.Bytes(), &full); err != nil {
		t.Fatal(err)
	}
	if len(full.Rows) != 2 || len(full.Deltas) != 1 {
		t.Fatalf("expected 2 skill rows & 1 delta, got %d rows / %d deltas", len(full.Rows), len(full.Deltas))
	}
	v1 := full.Rows[0]
	if v1.ReportedUniquePrincipals == nil || *v1.ReportedUniquePrincipals != 2 {
		t.Fatalf("ReportedUniquePrincipals = %v, want 2", v1.ReportedUniquePrincipals)
	}
	if v1.Activations == nil || v1.Activations.CorroboratedActivations != 2 || v1.Activations.CorroboratedTraces != 2 {
		t.Fatalf("expected MCP+A2A corroborated skill activations, got %+v", v1.Activations)
	}

	// Paginated ?limit=1 filters out Deltas for excluded rows.
	recLimited := fx.doGet("/api/v1/marketplace/analytics?plane=skill&include_reported=true&limit=1&since=2026-05-01T09:30:00Z&until=2026-05-01T11:00:00Z")
	if recLimited.Code != http.StatusOK {
		t.Fatalf("GET /marketplace/analytics?limit=1 = %d %s", recLimited.Code, recLimited.Body.String())
	}
	var limited marketplace.AnalyticsReport
	if err := json.Unmarshal(recLimited.Body.Bytes(), &limited); err != nil {
		t.Fatal(err)
	}
	if len(limited.Rows) != 1 || len(limited.Deltas) != 0 {
		t.Fatalf("expected 1 row & 0 deltas when paginated, got %d rows / %d deltas", len(limited.Rows), len(limited.Deltas))
	}
}

func TestAlertsBridge_MarketplacePolicyDenialSanitizesAndDelivers(t *testing.T) {
	deliveredCh := make(chan alerts.Event, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev alerts.Event
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			t.Errorf("decode webhook payload: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		deliveredCh <- ev
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	disp := alerts.NewDispatcher(func(context.Context, string) ([]alerts.WebhookSpec, error) {
		return []alerts.WebhookSpec{{
			ID:      "mp-hook",
			Enabled: true,
			Format:  alerts.FormatGeneric,
			URL:     srv.URL,
			Events:  []string{alerts.EventPolicyDenial},
		}}, nil
	}, nil, true)
	defer disp.Close()

	sink := alerts.NewDeduplicatingSink(disp, time.Minute)
	mh := NewMarketplaceHandlerWithDeps(MarketplaceDeps{
		Alerts: sink,
		Now:    func() time.Time { return time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC) },
	})
	mh.emitAlert(context.Background(), "acme\n", alerts.EventPolicyDenial, "marketplace", "analytics", "operator_required\r\n")

	var ev alerts.Event
	select {
	case ev = <-deliveredCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for delivered alert")
	}
	if ev.TenantID != "acme" || ev.Type != alerts.EventPolicyDenial || ev.Title != "Marketplace policy denial" || strings.ContainsAny(ev.Reason, "\r\n") {
		t.Fatalf("unexpected sanitized alert payload: %+v", ev)
	}
}

func decodeMarketplaceEntryIDs(t *testing.T, rec *httptest.ResponseRecorder) ([]string, map[string]marketplace.CatalogEntry) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET marketplace returned %d: %s", rec.Code, rec.Body.String())
	}
	var page marketplace.CatalogPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode marketplace page: %v (%s)", err, rec.Body.String())
	}
	ids := make([]string, 0, len(page.Entries))
	byID := make(map[string]marketplace.CatalogEntry, len(page.Entries))
	for _, entry := range page.Entries {
		ids = append(ids, entry.ID)
		byID[entry.ID] = entry
	}
	return ids, byID
}

func TestMarketplaceHandler_ToolPlanePolicyNameAndTrustFacts(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	aliceID := fx.setCaller("tenant-a", "alice", "", nil, []string{"eng"})
	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	adminCaller := sharing.Caller{TenantID: "tenant-a", PrincipalID: aliceID, CallerKind: CallerUser, IsAdmin: true}

	seedTool := func(spec map[string]any) {
		id := spec["id"].(string)
		raw, _ := json.Marshal(spec)
		if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnection, ID: id, Spec: raw}, 0); err != nil {
			t.Fatal(err)
		}
		aclRaw, _ := json.Marshal(map[string]any{
			"tenant_id":     "tenant-a",
			"connection_id": id,
			"owner":         sharing.Owner{PrincipalID: bobID},
			"visibility":    sharing.VisibilityTenant,
		})
		if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnectionACL, ID: id, Spec: aclRaw}, 0); err != nil {
			t.Fatal(err)
		}
	}

	seedTool(map[string]any{
		"id":           "tool-safe",
		"name":         "Safe Search Tools",
		"resource_url": "https://safe.example",
		"client":       map[string]any{"id": "c-safe"},
		"execution":    map[string]any{"id": "tool-safe", "endpoint": "https://safe.example"},
	})
	seedTool(map[string]any{
		"id":           "tool-restricted",
		"resource_url": "https://restricted.example",
		"client":       map[string]any{"id": "c-restricted"},
		"execution":    map[string]any{"id": "tool-restricted", "endpoint": "https://restricted.example"},
		"provenance":   map[string]any{"name": "Restricted Shell Tools", "version": "1.0.0"},
	})
	seedTool(map[string]any{
		"id":           "tool-unverified",
		"name":         "Unverified Search Tools",
		"resource_url": "https://unverified.example",
		"client":       map[string]any{"id": "c-unverified"},
		"execution":    map[string]any{"id": "tool-unverified", "endpoint": "https://unverified.example"},
	})

	_, before := decodeMarketplaceEntryIDs(t, fx.doGet("/api/v1/marketplace?plane=tool"))
	ts := fx.connected.trustService()
	if _, err := ts.Attest(ctx, adminCaller, usageledger.PlaneMCP, "tool-safe", before["tool-safe"].LatestDigest, "audited"); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.Attest(ctx, adminCaller, usageledger.PlaneMCP, "tool-restricted", before["tool-restricted"].LatestDigest, "audited"); err != nil {
		t.Fatal(err)
	}

	pol := accesspolicy.Policy{
		ID:     "tool-facts-policy",
		Mode:   accesspolicy.ModeEnforce,
		Planes: []string{accesspolicy.PlaneTool},
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Rules: []accesspolicy.Rule{
			{ID: "deny-restricted-name", Planes: []string{accesspolicy.PlaneTool}, Effect: accesspolicy.EffectDeny, When: `tool.name == "Restricted Shell Tools"`},
			{ID: "deny-unverified", Planes: []string{accesspolicy.PlaneTool}, Effect: accesspolicy.EffectDeny, When: `trust.tier == "unverified" || trust.quarantined`},
		},
	}
	polRaw, _ := json.Marshal(pol)
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: accesspolicy.Kind, ID: pol.ID, Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	ids, _ := decodeMarketplaceEntryIDs(t, fx.doGet("/api/v1/marketplace?plane=tool"))
	if len(ids) != 1 || ids[0] != "tool-safe" {
		t.Fatalf("expected only [tool-safe] after name+trust filtering, got %v", ids)
	}

	// Quarantine tool-safe and verify default catalog excludes it while policy filter sees trust.quarantined.
	if _, err := ts.Quarantine(ctx, adminCaller, usageledger.PlaneMCP, "tool-safe", before["tool-safe"].LatestDigest, "incident"); err != nil {
		t.Fatal(err)
	}
	idsAfterQuarantine, _ := decodeMarketplaceEntryIDs(t, fx.doGet("/api/v1/marketplace?plane=tool"))
	if len(idsAfterQuarantine) != 0 {
		t.Fatalf("expected quarantined tool-safe to be excluded from default catalog, got %v", idsAfterQuarantine)
	}
	compiled, cErr := fx.connected.compiledAccessPolicies(ctx, "tenant-a")
	if cErr != nil {
		t.Fatal(cErr)
	}
	policyFilter := fx.handler.buildCatalogPolicyFilter(
		"tenant-a",
		http.MethodGet,
		"/api/v1/marketplace",
		"req-quarantine-check",
		sharing.Caller{TenantID: "tenant-a", PrincipalID: aliceID, CallerKind: CallerUser, Groups: []string{"eng"}, GroupsKnown: true},
		accesspolicy.Caller{Principal: aliceID, Kind: "user", Groups: []string{"eng"}, GroupsKnown: true},
		compiled,
		time.Now().UTC(),
	)
	allowedQuarantined, fErr := policyFilter(ctx, marketplace.PlaneTool, "tool-safe", marketplace.KindToolConnection)
	if fErr != nil {
		t.Fatalf("unexpected policy filter error: %v", fErr)
	}
	if allowedQuarantined {
		t.Fatalf("expected quarantined tool-safe to be denied by trust.quarantined policy rule")
	}
}

func TestMarketplaceHandler_AgentConnectionPolicyNameOwnerVisibilityFacts(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	aliceID := fx.setCaller("tenant-a", "alice", "", nil, []string{"eng"})
	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	carolID := auth.CanonicalPrincipalID(apIssuer, "people", "carol")

	seedConn := func(id, name string, specOwner sharing.Owner, specVis sharing.Visibility, aclOwner sharing.Owner, aclVis sharing.Visibility, writeACL bool) {
		raw, _ := json.Marshal(map[string]any{
			"id":           id,
			"tenant_id":    "tenant-a",
			"name":         name,
			"provider":     "a2a",
			"endpoint":     "https://a2a.example/" + id,
			"resource_id":  id,
			"identity_ref": "sec-" + id,
			"owner":        specOwner,
			"visibility":   specVis,
		})
		if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: agentplex.KindAgentConnection, ID: id, Spec: raw}, 0); err != nil {
			t.Fatal(err)
		}
		if writeACL {
			aclRaw, _ := json.Marshal(AgentConnectionACL{
				ConnectionID: id,
				TenantID:     "tenant-a",
				Owner:        aclOwner,
				Visibility:   aclVis,
			})
			if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindAgentConnectionACL, ID: id, Spec: aclRaw}, 0); err != nil {
				t.Fatal(err)
			}
		}
	}

	seedConn("conn-blocked-name", "Blocked Connection", sharing.Owner{PrincipalID: carolID}, sharing.VisibilityTenant, sharing.Owner{PrincipalID: carolID}, sharing.VisibilityTenant, true)
	seedConn("conn-acl-override", "Override Target", sharing.Owner{PrincipalID: carolID}, sharing.VisibilityShared, sharing.Owner{PrincipalID: bobID}, sharing.VisibilityTenant, true)
	seedConn("conn-private-norm", "Private Helper", sharing.Owner{PrincipalID: aliceID}, "", sharing.Owner{PrincipalID: aliceID}, "", true)
	seedConn("conn-allowed", "Allowed Support Agent", sharing.Owner{PrincipalID: carolID}, sharing.VisibilityTenant, sharing.Owner{PrincipalID: carolID}, sharing.VisibilityTenant, true)

	pol := accesspolicy.Policy{
		ID:     "agent-conn-facts-policy",
		Mode:   accesspolicy.ModeEnforce,
		Planes: []string{accesspolicy.PlaneAgent},
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Rules: []accesspolicy.Rule{
			{ID: "deny-name", Planes: []string{accesspolicy.PlaneAgent}, Effect: accesspolicy.EffectDeny, When: `agent.name == "Blocked Connection"`},
			{ID: "deny-acl-override", Planes: []string{accesspolicy.PlaneAgent}, Effect: accesspolicy.EffectDeny, When: `agent.owner == "` + bobID + `" && agent.visibility == "tenant"`},
			{ID: "deny-private-norm", Planes: []string{accesspolicy.PlaneAgent}, Effect: accesspolicy.EffectDeny, When: `agent.owner == "` + aliceID + `" && agent.visibility == "private"`},
		},
	}
	polRaw, _ := json.Marshal(pol)
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: accesspolicy.Kind, ID: pol.ID, Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	ids, _ := decodeMarketplaceEntryIDs(t, fx.doGet("/api/v1/marketplace?plane=agent"))
	if len(ids) != 1 || ids[0] != "conn-allowed" {
		t.Fatalf("expected only [conn-allowed] after agent-connection facts filtering, got %v", ids)
	}
}

func TestMarketplaceHandler_MemoryPlanePolicyTrustFacts(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	aliceID := fx.setCaller("tenant-a", "alice", "", nil, []string{"eng"})
	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	adminCaller := sharing.Caller{TenantID: "tenant-a", PrincipalID: aliceID, CallerKind: CallerUser, IsAdmin: true}
	bobCaller := sharing.Caller{TenantID: "tenant-a", PrincipalID: bobID, CallerKind: CallerUser}

	memSvc := memplex.NewService(fx.store)
	for _, id := range []string{"ns-verified", "ns-unverified"} {
		if _, err := memSvc.CreateNamespace(ctx, bobCaller, memplex.NamespaceSpec{
			ID:          id,
			DisplayName: id,
			Visibility:  sharing.VisibilityTenant,
		}); err != nil {
			t.Fatal(err)
		}
	}

	_, before := decodeMarketplaceEntryIDs(t, fx.doGet("/api/v1/marketplace?plane=memory"))
	if _, err := fx.connected.trustService().Attest(ctx, adminCaller, usageledger.PlaneMemory, "ns-verified", before["ns-verified"].LatestDigest, "trusted mem"); err != nil {
		t.Fatal(err)
	}

	pol := accesspolicy.Policy{
		ID:     "memory-trust-policy",
		Mode:   accesspolicy.ModeEnforce,
		Planes: []string{accesspolicy.PlaneMemory},
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Rules: []accesspolicy.Rule{
			{ID: "deny-unverified-mem", Planes: []string{accesspolicy.PlaneMemory}, Effect: accesspolicy.EffectDeny, When: `trust.tier == "` + trust.TierUnverified + `"`},
		},
	}
	polRaw, _ := json.Marshal(pol)
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: accesspolicy.Kind, ID: pol.ID, Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	ids, _ := decodeMarketplaceEntryIDs(t, fx.doGet("/api/v1/marketplace?plane=memory"))
	if len(ids) != 1 || ids[0] != "ns-verified" {
		t.Fatalf("expected only [ns-verified] after memory trust filtering, got %v", ids)
	}
}

func TestMarketplaceHandler_StoreAndTrustErrorsFailClosedInPolicyFacts(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	aliceID := fx.setCaller("tenant-a", "alice", "", nil, []string{"eng"})
	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	bobCaller := sharing.Caller{TenantID: "tenant-a", PrincipalID: bobID, CallerKind: CallerUser}

	toolRaw, _ := json.Marshal(map[string]any{
		"id":           "tool-err",
		"resource_url": "https://mcp.example",
		"client":       map[string]any{"id": "c-err"},
		"execution":    map[string]any{"id": "tool-err", "endpoint": "https://mcp.example"},
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnection, ID: "tool-err", Spec: toolRaw}, 0); err != nil {
		t.Fatal(err)
	}
	toolACL, _ := json.Marshal(map[string]any{"tenant_id": "tenant-a", "connection_id": "tool-err", "owner": sharing.Owner{PrincipalID: bobID}, "visibility": sharing.VisibilityTenant})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnectionACL, ID: "tool-err", Spec: toolACL}, 0); err != nil {
		t.Fatal(err)
	}

	agentRaw, _ := json.Marshal(map[string]any{
		"id":           "agent-err",
		"tenant_id":    "tenant-a",
		"provider":     "a2a",
		"endpoint":     "https://a2a.example",
		"resource_id":  "agent-err",
		"identity_ref": "sec",
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: agentplex.KindAgentConnection, ID: "agent-err", Spec: agentRaw}, 0); err != nil {
		t.Fatal(err)
	}
	agentACL, _ := json.Marshal(AgentConnectionACL{ConnectionID: "agent-err", TenantID: "tenant-a", Owner: sharing.Owner{PrincipalID: bobID}, Visibility: sharing.VisibilityTenant})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindAgentConnectionACL, ID: "agent-err", Spec: agentACL}, 0); err != nil {
		t.Fatal(err)
	}

	memSvc := memplex.NewService(fx.store)
	if _, err := memSvc.CreateNamespace(ctx, bobCaller, memplex.NamespaceSpec{ID: "mem-err", Visibility: sharing.VisibilityTenant}); err != nil {
		t.Fatal(err)
	}

	pol := accesspolicy.Policy{
		ID:            "trigger-all-planes",
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectDeny,
		Planes:        []string{accesspolicy.PlaneTool, accesspolicy.PlaneAgent, accesspolicy.PlaneMemory},
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Rules: []accesspolicy.Rule{
			{ID: "allow-all", Planes: []string{accesspolicy.PlaneTool, accesspolicy.PlaneAgent, accesspolicy.PlaneMemory}, Effect: accesspolicy.EffectAllow, When: "true"},
		},
	}
	polRaw, _ := json.Marshal(pol)
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: accesspolicy.Kind, ID: pol.ID, Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	callWithDeps := func(deps MarketplaceDeps, target string) int {
		h := NewMarketplaceHandlerWithDeps(deps)
		req := httptest.NewRequest(http.MethodGet, target, nil)
		id := models.WIFIdentity{PrincipalID: aliceID, Subject: "alice", Provider: apIssuer, PoolID: "people", IsWorkforce: true, Groups: []string{"eng"}, GroupsKnown: true}
		rctx := context.WithValue(req.Context(), keyWIFIdentity, &id)
		rctx = context.WithValue(rctx, keyWIFAccess, &models.ResolvedAccess{Identity: id})
		rec := httptest.NewRecorder()
		h.GetMarketplace(rec, req.WithContext(rctx))
		return rec.Code
	}

	for _, tc := range []struct {
		name     string
		failKind string
		target   string
	}{
		{name: "tool connection store error", failKind: marketplace.KindToolConnection, target: "/api/v1/marketplace?plane=tool"},
		{name: "tool ACL store error", failKind: marketplace.KindToolConnectionACL, target: "/api/v1/marketplace?plane=tool"},
		{name: "agent ACL store error", failKind: marketplace.KindAgentConnectionACL, target: "/api/v1/marketplace?plane=agent"},
	} {
		deps := fx.handler.deps
		deps.Store = failingGetStore{Store: fx.store, failKind: tc.failKind, err: errors.New("backend down")}
		if code := callWithDeps(deps, tc.target); code != http.StatusInternalServerError {
			t.Fatalf("%s: expected 500 fail-closed, got %d", tc.name, code)
		}
	}

	depsToolTrust := fx.handler.deps
	depsToolTrust.EvaluateToolTrust = func(context.Context, string, string, string, sharing.Owner) (trust.Summary, error) {
		return trust.Summary{}, errors.New("trust down")
	}
	if code := callWithDeps(depsToolTrust, "/api/v1/marketplace?plane=tool"); code != http.StatusInternalServerError {
		t.Fatalf("tool trust error: expected 500 fail-closed, got %d", code)
	}

	depsMemTrust := fx.handler.deps
	depsMemTrust.EvaluateMemoryTrust = func(context.Context, string, *memplex.NamespaceSpec, string) (trust.Summary, error) {
		return trust.Summary{}, errors.New("trust down")
	}
	if code := callWithDeps(depsMemTrust, "/api/v1/marketplace?plane=memory"); code != http.StatusInternalServerError {
		t.Fatalf("memory trust error: expected 500 fail-closed, got %d", code)
	}
}

func TestMarketplaceHandler_AgentInlineOwnerAndMemoryDefaultsMatchCatalog(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	fx.setCaller("tenant-a", "alice", "", nil, []string{"eng"})
	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")

	// Agent connection with inline owner and NO companion agent-connection-acl.
	connRaw, _ := json.Marshal(map[string]any{
		"id":           "conn-inline-owner",
		"tenant_id":    "tenant-a",
		"name":         "Inline Owner Agent",
		"provider":     "a2a",
		"endpoint":     "https://a2a.example/inline",
		"resource_id":  "conn-inline-owner",
		"identity_ref": "sec-inline",
		"owner":        sharing.Owner{PrincipalID: bobID},
		"visibility":   sharing.VisibilityTenant,
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: agentplex.KindAgentConnection, ID: "conn-inline-owner", Spec: connRaw}, 0); err != nil {
		t.Fatal(err)
	}

	// Record one managed invocation by bob (the inline owner). Because owner is excluded
	// from non-owner principal count, distinct_non_owner_principals MUST be 0 (matching Catalog).
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	if err := fx.ledger.Append(ctx, usageledger.Record{
		ID:             "a2a_inline_1",
		TenantID:       "tenant-a",
		StartedAt:      now,
		FinishedAt:     now.Add(10 * time.Millisecond),
		LatencyMS:      10,
		LatencyKnown:   true,
		Plane:          usageledger.PlaneA2A,
		Source:         usageledger.SourceManaged,
		ResourceID:     "conn-inline-owner",
		ResourceDigest: agentConnectionDigest(connRaw),
		PrincipalID:    bobID,
		CallerKind:     CallerUser,
		Status:         usageledger.StatusOK,
		Requests:       1,
		Cost:           usageledger.UnknownCost(),
	}); err != nil {
		t.Fatal(err)
	}

	// Memory namespace written directly to store without tenant_id or visibility (legacy/raw record).
	rawMem, _ := json.Marshal(map[string]any{
		"id":           "ns-legacy-defaults",
		"display_name": "Legacy Namespace",
		"owner":        sharing.Owner{PrincipalID: bobID},
		"visibility":   sharing.VisibilityTenant,
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: memplex.KindNamespace, ID: "ns-legacy-defaults", Spec: rawMem}, 0); err != nil {
		t.Fatal(err)
	}
	_, memBefore := decodeMarketplaceEntryIDs(t, fx.doGet("/api/v1/marketplace?plane=memory"))
	adminCaller := sharing.Caller{TenantID: "tenant-a", PrincipalID: auth.CanonicalPrincipalID(apIssuer, "people", "alice"), CallerKind: CallerUser, IsAdmin: true}
	if _, err := fx.connected.trustService().Attest(ctx, adminCaller, usageledger.PlaneMemory, "ns-legacy-defaults", memBefore["ns-legacy-defaults"].LatestDigest, "ok"); err != nil {
		t.Fatal(err)
	}

	pol := accesspolicy.Policy{
		ID:            "inline-owner-and-mem-defaults",
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Planes:        []string{accesspolicy.PlaneAgent, accesspolicy.PlaneMemory},
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Rules: []accesspolicy.Rule{
			{
				ID:     "deny-owner-miscounted-as-peer",
				Planes: []string{accesspolicy.PlaneAgent},
				Effect: accesspolicy.EffectDeny,
				When:   `trust.distinct_non_owner_principals > 0`,
			},
			{
				ID:     "deny-unverified-legacy-mem",
				Planes: []string{accesspolicy.PlaneMemory},
				Effect: accesspolicy.EffectDeny,
				When:   `trust.tier == "` + trust.TierUnverified + `"`,
			},
		},
	}
	polRaw, _ := json.Marshal(pol)
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: accesspolicy.Kind, ID: pol.ID, Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	agentIDs, _ := decodeMarketplaceEntryIDs(t, fx.doGet("/api/v1/marketplace?plane=agent"))
	if len(agentIDs) != 1 || agentIDs[0] != "conn-inline-owner" {
		t.Fatalf("expected [conn-inline-owner] with owner excluded from non-owner count, got %v", agentIDs)
	}
	memIDs, _ := decodeMarketplaceEntryIDs(t, fx.doGet("/api/v1/marketplace?plane=memory"))
	if len(memIDs) != 1 || memIDs[0] != "ns-legacy-defaults" {
		t.Fatalf("expected [ns-legacy-defaults] digest/tenant normalization to match attested tier, got %v", memIDs)
	}
}
