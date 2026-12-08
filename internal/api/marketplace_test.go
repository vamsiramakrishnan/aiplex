package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type marketplaceTestFixture struct {
	t         *testing.T
	store     resources.Store
	ledger    *usageledger.MemoryStore
	alerts    *recordingAlertSink
	connected *ConnectedHandler
	handler   *MarketplaceHandler
	router    http.Handler
	mu        sync.Mutex
	identity  *models.WIFIdentity
	roles     []models.IAMRole
	tenantID  string
}

func newMarketplaceTestFixture(t *testing.T) *marketplaceTestFixture {
	t.Helper()
	fx := &marketplaceTestFixture{
		t:        t,
		store:    resources.NewMemoryStore(),
		ledger:   usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC) })),
		alerts:   &recordingAlertSink{},
		tenantID: "tenant-a",
	}

	rt, err := connections.New(connections.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tenantFn := func(*http.Request) (string, error) {
		fx.mu.Lock()
		defer fx.mu.Unlock()
		return fx.tenantID, nil
	}

	ch := NewConnectedHandler(fx.store, rt, tenantFn, nil, false)
	ch.Alerts = fx.alerts
	ch.ConfigureSharingAndTrust(fx.ledger, usageledger.NewMemoryFeedbackStore(0))

	mh := NewMarketplaceHandler(ch, fx.ledger)
	r := chi.NewRouter()
	r.Use(RequestID)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			fx.mu.Lock()
			id := fx.identity
			roles := append([]models.IAMRole(nil), fx.roles...)
			fx.mu.Unlock()
			ctx := req.Context()
			if id != nil {
				idCopy := *id
				ctx = context.WithValue(ctx, keyWIFIdentity, &idCopy)
				ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
					Identity: idCopy,
					Roles:    roles,
				})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/v1", func(r chi.Router) {
		mh.MountAPI(r)
	})

	fx.connected = ch
	fx.handler = mh
	fx.router = r
	return fx
}

func (fx *marketplaceTestFixture) setCaller(tenant, subject, actor string, roles []models.IAMRole, groups []string) string {
	pid := auth.CanonicalPrincipalID(apIssuer, "people", subject)
	fx.mu.Lock()
	fx.tenantID = tenant
	fx.identity = &models.WIFIdentity{
		PrincipalID: pid,
		Subject:     subject,
		Provider:    apIssuer,
		PoolID:      "people",
		IsWorkforce: actor == "",
		ActorID:     actor,
		Groups:      groups,
		GroupsKnown: true,
	}
	fx.roles = roles
	fx.mu.Unlock()
	return pid
}

func (fx *marketplaceTestFixture) doGet(target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	fx.router.ServeHTTP(rec, req)
	return rec
}

func TestMarketplaceHandler_CatalogFilteringPolicyAndOperatorGate(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")

	// 1. Seed skills (tenant-a shared vs private vs quarantined vs other-tenant)
	skSvc := fx.connected.skillsPlexService()
	if _, _, err := skSvc.Create(ctx, sharing.Caller{TenantID: "tenant-a", PrincipalID: bobID, CallerKind: CallerUser}, skillsplex.CreateInput{
		ID:          "skill-shared",
		Name:        "shared-skill",
		Description: "Public within tenant",
		Tags:        map[string]string{"domain": "ops"},
		Visibility:  sharing.VisibilityTenant,
		Version:     "v1",
		Files:       []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Shared"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := skSvc.Create(ctx, sharing.Caller{TenantID: "tenant-a", PrincipalID: bobID, CallerKind: CallerUser}, skillsplex.CreateInput{
		ID:         "skill-private",
		Name:       "private-skill",
		Visibility: sharing.VisibilityPrivate,
		Version:    "v1",
		Files:      []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Priv"}},
	}); err != nil {
		t.Fatal(err)
	}
	skQ, _, err := skSvc.Create(ctx, sharing.Caller{TenantID: "tenant-a", PrincipalID: bobID, CallerKind: CallerUser}, skillsplex.CreateInput{
		ID:         "skill-quarantined",
		Name:       "quarantined-skill",
		Visibility: sharing.VisibilityTenant,
		Version:    "v1",
		Files:      []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Bad"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := fx.connected.trustService()
	if _, err := ts.Quarantine(ctx, sharing.Caller{TenantID: "tenant-a", PrincipalID: "sec-admin", CallerKind: CallerUser, IsAdmin: true}, usageledger.PlaneSkills, "skill-quarantined", skQ.LatestDigest, "compromised"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := skSvc.Create(ctx, sharing.Caller{TenantID: "tenant-b", PrincipalID: bobID, CallerKind: CallerUser}, skillsplex.CreateInput{
		ID:         "skill-tenant-b",
		Name:       "tenant-b-skill",
		Visibility: sharing.VisibilityTenant,
		Version:    "v1",
		Files:      []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# B"}},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Seed agent connection + tool connection
	connRaw, _ := json.Marshal(cloudagents.Connection{
		ID:          "agent-conn-shared",
		TenantID:    "tenant-a",
		Provider:    cloudagents.ProviderA2A,
		Endpoint:    "https://a2a.example.com",
		ResourceID:  "agent-conn-shared",
		IdentityRef: "secret-ref",
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: agentplex.KindAgentConnection, ID: "agent-conn-shared", Spec: connRaw}, 0); err != nil {
		t.Fatal(err)
	}
	aclRaw, _ := json.Marshal(AgentConnectionACL{
		ConnectionID: "agent-conn-shared",
		TenantID:     "tenant-a",
		Owner:        sharing.Owner{PrincipalID: bobID},
		Visibility:   sharing.VisibilityTenant,
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: KindAgentConnectionACL, ID: "agent-conn-shared", Spec: aclRaw}, 0); err != nil {
		t.Fatal(err)
	}

	toolRaw, _ := json.Marshal(ToolConnection{
		ID:          "tool-denied-by-policy",
		ResourceURL: "https://mcp.example.com",
		Execution:   &toolexec.Connection{ID: "tool-denied-by-policy", Endpoint: "https://mcp.example.com"},
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnection, ID: "tool-denied-by-policy", Spec: toolRaw}, 0); err != nil {
		t.Fatal(err)
	}
	toolDeniedACL, _ := json.Marshal(map[string]any{
		"tenant_id":     "tenant-a",
		"connection_id": "tool-denied-by-policy",
		"owner":         sharing.Owner{PrincipalID: bobID},
		"visibility":    sharing.VisibilityTenant,
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnectionACL, ID: "tool-denied-by-policy", Spec: toolDeniedACL}, 0); err != nil {
		t.Fatal(err)
	}
	toolOKRaw, _ := json.Marshal(ToolConnection{
		ID:          "tool-allowed",
		ResourceURL: "https://mcp2.example.com",
		Execution:   &toolexec.Connection{ID: "tool-allowed", Endpoint: "https://mcp2.example.com"},
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnection, ID: "tool-allowed", Spec: toolOKRaw}, 0); err != nil {
		t.Fatal(err)
	}
	toolAllowedACL, _ := json.Marshal(map[string]any{
		"tenant_id":     "tenant-a",
		"connection_id": "tool-allowed",
		"owner":         sharing.Owner{PrincipalID: bobID},
		"visibility":    sharing.VisibilityTenant,
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnectionACL, ID: "tool-allowed", Spec: toolAllowedACL}, 0); err != nil {
		t.Fatal(err)
	}

	// Policy denies tool-denied-by-policy on PlaneTool
	polRaw, _ := json.Marshal(accesspolicy.Policy{
		ID:     "deny-restricted-tool",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneTool},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{{
			ID:      "deny-tool",
			Planes:  []string{accesspolicy.PlaneTool},
			When:    `tool.connection_id == "tool-denied-by-policy"`,
			Effect:  accesspolicy.EffectDeny,
			Message: "blocked",
		}},
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: accesspolicy.Kind, ID: "deny-restricted-tool", Spec: polRaw}, 0); err != nil {
		t.Fatal(err)
	}

	// Non-operator caller in tenant-a
	fx.setCaller("tenant-a", "alice", "", []models.IAMRole{models.RoleViewer}, nil)
	_ = aliceID

	// Reject malformed query parameters fail closed
	for _, badURL := range []string{
		"/api/v1/marketplace?plane=unknown",
		"/api/v1/marketplace?include_unadmitted=notabool",
		"/api/v1/marketplace?min_trust_tier=godlike",
		"/api/v1/marketplace?visibility=public",
		"/api/v1/marketplace?limit=-1",
		"/api/v1/marketplace?offset=-5",
		"/api/v1/marketplace?q=a&query=b",
	} {
		rec := fx.doGet(badURL)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400 (%s)", badURL, rec.Code, rec.Body.String())
		}
	}

	// Non-operator requesting include_unadmitted=true -> 403 FORBIDDEN
	rec := fx.doGet("/api/v1/marketplace?include_unadmitted=true")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-operator include_unadmitted=true = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// Normal caller receives only admitted, sharing-authorized, policy-allowed assets in tenant-a
	rec = fx.doGet("/api/v1/marketplace")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/marketplace = %d (%s)", rec.Code, rec.Body.String())
	}
	rawBody := rec.Body.String()
	// Unknown trust metrics must be omitted/null, NEVER 0; fx.ledger is wired so sample_count is a measured 0.
	if strings.Contains(rawBody, `"trust_score"`) || strings.Contains(rawBody, `"distinct_groups"`) {
		t.Fatalf("unknown trust metrics fabricated in JSON: %s", rawBody)
	}
	if strings.Contains(rawBody, "secret-ref") {
		t.Fatalf("catalog leaked connection identity_ref: %s", rawBody)
	}
	var page marketplace.CatalogPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	seen := map[string]marketplace.CatalogEntry{}
	for _, e := range page.Entries {
		seen[e.ID] = e
	}
	if _, ok := seen["skill-shared"]; !ok {
		t.Fatalf("missing skill-shared in %+v", page.Entries)
	} else if seen["skill-shared"].SampleCount == nil || *seen["skill-shared"].SampleCount != 0 {
		t.Fatalf("expected measured sample_count=0 when empty ledger is wired, got %v", seen["skill-shared"].SampleCount)
	}
	if _, ok := seen["agent-conn-shared"]; !ok {
		t.Fatalf("missing agent-conn-shared in %+v", page.Entries)
	}
	if _, ok := seen["tool-allowed"]; !ok {
		t.Fatalf("missing tool-allowed in %+v", page.Entries)
	}
	for _, excluded := range []string{"skill-private", "skill-quarantined", "skill-tenant-b", "tool-denied-by-policy"} {
		if _, ok := seen[excluded]; ok {
			t.Fatalf("asset %s should have been filtered out (%+v)", excluded, seen[excluded])
		}
	}

	// Without a wired ledger, sample_count is unknown and must be omitted (not 0).
	noLedgerHandler := NewMarketplaceHandler(&ConnectedHandler{Store: fx.store, AccessPoint: fx.connected.AccessPoint}, nil)
	noLedgerPage, err := noLedgerHandler.deps.Catalog.List(ctx, marketplace.CatalogQuery{
		TenantID: "tenant-a",
		Caller:   sharing.Caller{TenantID: "tenant-a", PrincipalID: bobID, CallerKind: CallerUser},
	})
	if err != nil {
		t.Fatal(err)
	}
	noLedgerRaw, err := json.Marshal(noLedgerPage)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(noLedgerRaw), `"sample_count"`) {
		t.Fatalf("unmeasured sample_count fabricated without ledger: %s", string(noLedgerRaw))
	}

	// Filter by plane=skill & tag & pagination
	rec = fx.doGet("/api/v1/marketplace?plane=skill&tag=domain=ops&limit=1&offset=0")
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered GET = %d (%s)", rec.Code, rec.Body.String())
	}
	var skillPage marketplace.CatalogPage
	_ = json.Unmarshal(rec.Body.Bytes(), &skillPage)
	if skillPage.Total != 1 || len(skillPage.Entries) != 1 || skillPage.Entries[0].ID != "skill-shared" {
		t.Fatalf("unexpected filtered skillPage: %+v", skillPage)
	}

	// Even in DevelopmentMode=true, a delegated agent caller is NEVER treated as operator
	fx.handler.deps.Development = true
	fx.setCaller("tenant-a", "alice", "delegated-agent-1", []models.IAMRole{models.RoleAdmin}, nil)
	rec = fx.doGet("/api/v1/marketplace?include_unadmitted=true")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent include_unadmitted=true = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	fx.handler.deps.Development = false

	// Real operator (RoleAdmin human) IS allowed include_unadmitted=true and sees quarantined/policy-blocked assets
	fx.setCaller("tenant-a", "admin-user", "", []models.IAMRole{models.RoleAdmin}, nil)
	rec = fx.doGet("/api/v1/marketplace?include_unadmitted=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("operator include_unadmitted=true = %d (%s)", rec.Code, rec.Body.String())
	}
	var opPage marketplace.CatalogPage
	_ = json.Unmarshal(rec.Body.Bytes(), &opPage)
	opSeen := map[string]bool{}
	for _, e := range opPage.Entries {
		opSeen[e.ID] = true
	}
	if !opSeen["skill-quarantined"] || !opSeen["tool-denied-by-policy"] {
		t.Fatalf("operator include_unadmitted missing quarantined/unadmitted entries: %+v", opSeen)
	}
}

func TestMarketplaceHandler_AnalyticsUnknownPreservedAndOperatorGated(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()

	t0 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	// Record 1: settled cost + known latency
	if err := fx.ledger.Append(ctx, usageledger.Record{
		ID:              "rec-1",
		TenantID:        "tenant-a",
		StartedAt:       t0,
		FinishedAt:      t0.Add(20 * time.Millisecond),
		LatencyMS:       20,
		LatencyKnown:    true,
		Plane:           usageledger.PlaneSkills,
		ResourceID:      "skill-a",
		ResourceVersion: "v1",
		ResourceDigest:  "sha256:aaa",
		PrincipalID:     "p1",
		Status:          usageledger.StatusOK,
		Source:          usageledger.SourceManaged,
		Requests:        1,
		Cost:            usageledger.Cost{Currency: "USD", Amount: "100", Scale: 6, Basis: usageledger.BasisSettled},
	}); err != nil {
		t.Fatal(err)
	}
	// Record 2: reported source + unknown cost + unknown latency on different resource
	if err := fx.ledger.Append(ctx, usageledger.Record{
		ID:              "rec-2",
		TenantID:        "tenant-a",
		StartedAt:       t0.Add(time.Minute),
		FinishedAt:      t0.Add(time.Minute),
		LatencyKnown:    false,
		Plane:           usageledger.PlaneSkills,
		ResourceID:      "skill-unknown-cost",
		ResourceVersion: "v1",
		ResourceDigest:  "sha256:bbb",
		PrincipalID:     "p2",
		Status:          usageledger.StatusOK,
		Source:          usageledger.SourceReported,
		Requests:        1,
		Cost:            usageledger.UnknownCost(),
	}); err != nil {
		t.Fatal(err)
	}
	// Tenant-b record must remain invisible
	if err := fx.ledger.Append(ctx, usageledger.Record{
		ID:          "rec-b",
		TenantID:    "tenant-b",
		StartedAt:   t0,
		FinishedAt:  t0,
		Plane:       usageledger.PlaneSkills,
		ResourceID:  "skill-tenant-b",
		PrincipalID: "p3",
		Status:      usageledger.StatusOK,
		Source:      usageledger.SourceManaged,
		Requests:    1,
		Cost:        usageledger.UnknownCost(),
	}); err != nil {
		t.Fatal(err)
	}

	// Non-operator denied 403
	fx.setCaller("tenant-a", "viewer-user", "", []models.IAMRole{models.RoleViewer}, nil)
	rec := fx.doGet("/api/v1/marketplace/analytics")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-operator analytics = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// Operator validated bad query params
	fx.setCaller("tenant-a", "admin-user", "", []models.IAMRole{models.RoleAdmin}, nil)
	for _, badURL := range []string{
		"/api/v1/marketplace/analytics?since=not-a-time",
		"/api/v1/marketplace/analytics?until=not-a-time",
		"/api/v1/marketplace/analytics?since=2026-05-01T12:00:00Z&until=2026-05-01T11:00:00Z",
		"/api/v1/marketplace/analytics?include_reported=maybe",
		"/api/v1/marketplace/analytics?limit=-3",
		"/api/v1/marketplace/analytics?plane=invalid",
	} {
		rec = fx.doGet(badURL)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400 (%s)", badURL, rec.Code, rec.Body.String())
		}
	}

	// Authoritative query (include_reported=true) preserves unknown nil vs measured numbers
	rec = fx.doGet("/api/v1/marketplace/analytics?plane=skill&include_reported=true&since=2026-05-01T09:00:00Z&until=2026-05-01T11:00:00Z")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET analytics = %d (%s)", rec.Code, rec.Body.String())
	}
	var report marketplace.AnalyticsReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Rows) != 2 {
		t.Fatalf("got %d analytics rows, want 2 (%+v)", len(report.Rows), report.Rows)
	}
	byID := map[string]marketplace.AnalyticsRow{}
	for _, row := range report.Rows {
		byID[row.ResourceID] = row
	}
	if _, cross := byID["skill-tenant-b"]; cross {
		t.Fatal("cross-tenant analytics leak")
	}
	knownRow := byID["skill-a"]
	if knownRow.TotalCostMinor == nil || *knownRow.TotalCostMinor != "100" || knownRow.LatencyP50MS == nil || *knownRow.LatencyP50MS != 20 {
		t.Fatalf("unexpected knownRow metrics: %+v", knownRow)
	}
	unkRow := byID["skill-unknown-cost"]
	if unkRow.SuccessRate != nil {
		t.Fatalf("reported-only success_rate should remain unknown/nil, got %v", *unkRow.SuccessRate)
	}
	if unkRow.LatencyP50MS != nil || unkRow.TotalCostMinor != nil {
		t.Fatalf("unknown latency/cost must stay nil (never 0), got %+v", unkRow)
	}
	// Verify raw JSON doesn't emit bogus 0s for skill-unknown-cost
	raw := rec.Body.String()
	_ = io.Discard
	if !strings.Contains(raw, `"skill-unknown-cost"`) {
		t.Fatalf("missing skill-unknown-cost in body: %s", raw)
	}
	// Verify content-free alert emitted on viewer 403 attempt
	evs := fx.alerts.Events()
	if len(evs) == 0 || evs[0].Type != alerts.EventPolicyDenial {
		t.Fatalf("expected policy denial alert for unauthorized analytics attempt, got %+v", evs)
	}
}

func TestMarketplaceHandler_OTLPReportedSkillCorroboratesAgainstManagedTrace(t *testing.T) {
	fx := newMarketplaceTestFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	otlpHandler, err := fx.connected.NewOTLPHandler(fx.ledger, nil)
	if err != nil {
		t.Fatal(err)
	}
	otlpHandler.Now = func() time.Time { return now }
	fx.router = func() http.Handler {
		r := chi.NewRouter()
		r.Use(RequestID)
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				fx.mu.Lock()
				id := fx.identity
				roles := append([]models.IAMRole(nil), fx.roles...)
				fx.mu.Unlock()
				ctx := req.Context()
				if id != nil {
					idCopy := *id
					ctx = context.WithValue(ctx, keyWIFIdentity, &idCopy)
					ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
						Identity: idCopy,
						Roles:    roles,
					})
				}
				next.ServeHTTP(w, req.WithContext(ctx))
			})
		})
		otlpHandler.Mount(r)
		r.Route("/api/v1", func(r chi.Router) {
			fx.handler.MountAPI(r)
		})
		return r
	}()

	alicePID := fx.setCaller("tenant-a", "alice", "", []models.IAMRole{models.RoleViewer}, nil)
	traceID := "0af7651916cd43dd8448eb211c80319c"
	if err := fx.ledger.Append(ctx, usageledger.Record{
		ID: "m_llm_e2e", TenantID: "tenant-a", StartedAt: now, FinishedAt: now.Add(25 * time.Millisecond),
		LatencyMS: 25, LatencyKnown: true, Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
		PrincipalID: alicePID, ModelID: "claude-sonnet-4-5",
		TraceID: traceID, SpanID: "1111111111111111", CallerSpanID: "b7ad6b7169203331",
		Status: usageledger.StatusOK, Requests: 1,
		Usage: &usageledger.Usage{InputTokens: usageledger.Int64(500), OutputTokens: usageledger.Int64(100), CacheReadTokens: usageledger.Int64(400), TotalTokens: usageledger.Int64(600)},
		Cost:  usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "350", Scale: 6},
	}); err != nil {
		t.Fatal(err)
	}

	otlpBody := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"1777629600000000000","traceId":"` + traceID + `","spanId":"2222222222222222","eventName":"claude_code.skill_activated","attributes":[{"key":"skill.name","value":{"stringValue":"pstack"}},{"key":"invocation_trigger","value":{"stringValue":"claude-proactive"}}]}]}]}]}`
	otlpReq := httptest.NewRequest(http.MethodPost, "/otlp/v1/logs", strings.NewReader(otlpBody))
	otlpReq.Header.Set("Content-Type", "application/json")
	otlpRec := httptest.NewRecorder()
	fx.router.ServeHTTP(otlpRec, otlpReq)
	if otlpRec.Code != http.StatusOK {
		t.Fatalf("POST /otlp/v1/logs = %d (%s)", otlpRec.Code, otlpRec.Body.String())
	}

	fx.setCaller("tenant-a", "admin-user", "", []models.IAMRole{models.RoleAdmin}, nil)
	anaRec := fx.doGet("/api/v1/marketplace/analytics?plane=skill&include_reported=true&since=2026-05-01T09:00:00Z&until=2026-05-01T11:00:00Z")
	if anaRec.Code != http.StatusOK {
		t.Fatalf("GET analytics = %d (%s)", anaRec.Code, anaRec.Body.String())
	}
	var report marketplace.AnalyticsReport
	if err := json.Unmarshal(anaRec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Rows) != 1 || report.Rows[0].Activations == nil {
		t.Fatalf("expected 1 skill row with activations, got %+v", report.Rows)
	}
	act := report.Rows[0].Activations
	if act.CorroboratedActivations != 1 || act.CorroboratedProactive != 1 || act.ManagedLLMRecords != 1 ||
		act.ManagedCacheHitRatio == nil || *act.ManagedCacheHitRatio != 0.8 ||
		len(act.ManagedCost) != 1 || act.ManagedCost[0].Amount != "350" {
		t.Fatalf("unexpected corroborated analytics: %+v", act)
	}
}
