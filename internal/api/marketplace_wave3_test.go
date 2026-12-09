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
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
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
