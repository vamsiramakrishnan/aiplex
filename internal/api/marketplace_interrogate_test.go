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

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolauth"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func setupMarketplaceInterrogateRouter(
	t *testing.T,
	store resources.Store,
	ledger usageledger.Store,
	trustSvc *trust.Service,
	curTenant *string,
	getIdent func() *models.WIFIdentity,
	getAccess func() *models.ResolvedAccess,
) (*ConnectedHandler, *MarketplaceHandler, chi.Router) {
	t.Helper()
	h := NewConnectedHandler(store, nil, func(*http.Request) (string, error) { return *curTenant, nil }, nil, true)
	h.PublicURL = "https://gateway.example"
	h.SkillsPlex = skillsplex.NewService(store)
	h.AgentPlex = agentplex.NewService(store)
	h.Trust = trustSvc
	h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return getAccess(), nil }

	mh := NewMarketplaceHandler(h, ledger)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := context.WithValue(req.Context(), keyRequestID, "req-mkt-interrogate")
			if id := getIdent(); id != nil {
				ctx = context.WithValue(ctx, keyWIFIdentity, id)
				ctx = context.WithValue(ctx, keyWIFAccess, getAccess())
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/v1", func(sub chi.Router) {
		mh.MountAPI(sub)
	})
	return h, mh, r
}

func seedMarketplaceTenantAssets(t *testing.T, store resources.Store, ledger usageledger.Store, tenant, prefix, ownerPrincipal string, ts time.Time) {
	t.Helper()
	ctx := context.Background()
	adminCaller := sharing.Caller{TenantID: tenant, PrincipalID: ownerPrincipal, CallerKind: sharing.CallerUser, IsAdmin: true}

	skSvc := skillsplex.NewService(store)
	if _, _, err := skSvc.Create(ctx, adminCaller, skillsplex.CreateInput{
		ID:          prefix + "-skill",
		Name:        prefix + "-skill",
		Description: "skill for " + tenant,
		Version:     "v1",
		Files:       []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Skill\nSafe content\n"}},
		Owner:       sharing.Owner{PrincipalID: ownerPrincipal},
		Visibility:  sharing.VisibilityTenant,
	}); err != nil {
		t.Fatalf("create skill %s: %v", prefix, err)
	}

	agSvc := agentplex.NewService(store)
	if _, _, err := agSvc.Create(ctx, adminCaller, agentplex.CreateInput{
		ID:      prefix + "-shared-agent",
		Version: "v1",
		Spec: agentplex.AgentSpec{
			Name:        prefix + " Shared Agent",
			Description: "agent for " + tenant,
			Model:       "claude-sonnet-4-6",
		},
		Owner:      sharing.Owner{PrincipalID: ownerPrincipal},
		Visibility: sharing.VisibilityTenant,
	}); err != nil {
		t.Fatalf("create shared agent %s: %v", prefix, err)
	}

	tc := ToolConnection{
		ID:          prefix + "-tool",
		ResourceURL: "https://mcp.example/" + prefix,
		Client: toolauth.ClientProfile{
			ID:   "oauth-client-" + prefix,
			Name: "Client " + prefix,
		},
		Auth: &toolcredential.Auth{
			Type:      toolcredential.Bearer,
			SecretRef: "secret-auth-ref-" + prefix,
		},
		Execution: &toolexec.Connection{
			ID:              prefix + "-tool",
			Endpoint:        "https://mcp.example/" + prefix,
			IdentityRef:     "secret-tool-id-ref-" + prefix,
			AllowedTools:    []string{"search"},
			ProtocolVersion: "2025-06-18",
			Mode:            toolexec.StatelessJSON,
		},
	}
	tcRaw, _ := json.Marshal(tc)
	if _, err := store.Put(ctx, resources.Record{TenantID: tenant, Kind: marketplace.KindToolConnection, ID: tc.ID, Spec: tcRaw}, 0); err != nil {
		t.Fatal(err)
	}
	tcACL, _ := json.Marshal(AgentConnectionACL{
		ConnectionID: tc.ID,
		TenantID:     tenant,
		Owner:        sharing.Owner{PrincipalID: ownerPrincipal},
		Visibility:   sharing.VisibilityTenant,
	})
	if _, err := store.Put(ctx, resources.Record{TenantID: tenant, Kind: marketplace.KindToolConnectionACL, ID: tc.ID, Spec: tcACL}, 0); err != nil {
		t.Fatal(err)
	}

	ac := cloudagents.Connection{
		ID:                   prefix + "-agent-conn",
		TenantID:             tenant,
		Provider:             cloudagents.ProviderA2A,
		Endpoint:             "https://agents.example/" + prefix,
		ResourceID:           "res-" + prefix,
		IdentityRef:          "secret-agent-id-ref-" + prefix,
		GovernanceBindingRef: "arn:aws:iam::999999999999:role/secret-" + prefix,
		NetworkProfileRef:    "secret-vpc-net-" + prefix,
		GovernanceMode:       "invocation",
	}
	acRaw, _ := json.Marshal(ac)
	if _, err := store.Put(ctx, resources.Record{TenantID: tenant, Kind: agentplex.KindAgentConnection, ID: ac.ID, Spec: acRaw}, 0); err != nil {
		t.Fatal(err)
	}
	acACL, _ := json.Marshal(AgentConnectionACL{
		ConnectionID: ac.ID,
		TenantID:     tenant,
		Owner:        sharing.Owner{PrincipalID: ownerPrincipal},
		Visibility:   sharing.VisibilityTenant,
	})
	if _, err := store.Put(ctx, resources.Record{TenantID: tenant, Kind: marketplace.KindAgentConnectionACL, ID: ac.ID, Spec: acACL}, 0); err != nil {
		t.Fatal(err)
	}

	if ledger != nil {
		if err := ledger.Append(ctx, usageledger.Record{
			ID:           "rec-" + prefix,
			TenantID:     tenant,
			StartedAt:    ts,
			FinishedAt:   ts.Add(25 * time.Millisecond),
			LatencyMS:    25,
			LatencyKnown: true,
			Plane:        usageledger.PlaneSkills,
			ResourceID:   prefix + "-skill",
			SkillName:    prefix + "-skill",
			PrincipalID:  ownerPrincipal,
			CallerGroups: []string{"eng"},
			Status:       usageledger.StatusOK,
			Source:       usageledger.SourceManaged,
			Requests:     1,
			Cost:         usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "500", Scale: 6},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMarketplaceInterrogateCrossTenantFailClosedPolicyAndZeroSecretRefs(t *testing.T) {
	store := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	ts := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	alicePrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	bobPrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	seedMarketplaceTenantAssets(t, store, ledger, "tenant-a", "ta", alicePrincipal, ts)
	seedMarketplaceTenantAssets(t, store, ledger, "tenant-b", "tb", bobPrincipal, ts)

	// Add a private Bob tool with a malformed ACL in tenant-a -> must fail closed for Alice.
	bobPrivTC := ToolConnection{
		ID:          "bob-corrupt-acl-tool",
		ResourceURL: "https://mcp.example/bob",
		Execution: &toolexec.Connection{
			ID:              "bob-corrupt-acl-tool",
			Endpoint:        "https://mcp.example/bob",
			IdentityRef:     "secret-bob-id-ref",
			AllowedTools:    []string{"run"},
			ProtocolVersion: "2025-06-18",
			Mode:            toolexec.StatelessJSON,
		},
	}
	bobRaw, _ := json.Marshal(bobPrivTC)
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnection, ID: bobPrivTC.ID, Spec: bobRaw}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "tenant-a", Kind: marketplace.KindToolConnectionACL, ID: bobPrivTC.ID, Spec: json.RawMessage(`{"owner":123}`)}, 0); err != nil {
		t.Fatal(err)
	}

	curTenant := "tenant-a"
	aliceID := apUser("alice", "eng")
	aliceID.PrincipalID = alicePrincipal
	aliceAcc := &models.ResolvedAccess{Identity: *aliceID, Roles: nil}

	// Nil ledger trust service first: checks sample_count omission when ledger is nil.
	_, _, rNilLedger := setupMarketplaceInterrogateRouter(t, store, ledger, trust.NewService(nil, store), &curTenant, func() *models.WIFIdentity { return aliceID }, func() *models.ResolvedAccess { return aliceAcc })

	req := httptest.NewRequest(http.MethodGet, "/api/v1/marketplace?tenant_id=tenant-b", nil)
	req.Header.Set("X-Tenant-Id", "tenant-b")
	w := httptest.NewRecorder()
	rNilLedger.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/marketplace failed (%d): %s", w.Code, w.Body.String())
	}

	rawBody := w.Body.String()
	// Cross-tenant assets and malformed-ACL private assets must NEVER appear.
	for _, forbidden := range []string{
		"tb-skill",
		"tb-shared-agent",
		"tb-tool",
		"tb-agent-conn",
		"bob-corrupt-acl-tool",
		"identity_ref",
		"secret_ref",
		"client_secret",
		"governance_binding_ref",
		"network_profile_ref",
		"secret-tool-id-ref-ta",
		"secret-auth-ref-ta",
		"secret-oauth-client-ta",
		"secret-agent-id-ref-ta",
		"secret-vpc-net-ta",
		"arn:aws:iam",
	} {
		if strings.Contains(rawBody, forbidden) {
			t.Fatalf("marketplace JSON leaked forbidden asset/secret %q: %s", forbidden, rawBody)
		}
	}

	var page marketplace.CatalogPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode CatalogPage failed: %v", err)
	}
	if len(page.Entries) != 4 {
		t.Fatalf("expected 4 tenant-a entries, got %d (%+v)", len(page.Entries), page.Entries)
	}

	// Nil ledger must omit sample_count in raw JSON for zero-sample assets (e.g. ta-shared-agent).
	var rawPage struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rawPage); err != nil {
		t.Fatal(err)
	}
	foundNilSample := false
	for _, entry := range rawPage.Entries {
		if entry["id"] == "ta-shared-agent" {
			foundNilSample = true
			if _, exists := entry["sample_count"]; exists {
				t.Fatalf("nil ledger must omit sample_count, got %+v", entry)
			}
		}
	}
	if !foundNilSample {
		t.Fatalf("expected ta-shared-agent in entries: %s", rawBody)
	}

	// Wired empty ledger must return sample_count: 0 (known zero samples, distinct from nil ledger unknown).
	_, _, rEmptyLedger := setupMarketplaceInterrogateRouter(t, store, ledger, trust.NewService(usageledger.NewMemoryStore(), store), &curTenant, func() *models.WIFIdentity { return aliceID }, func() *models.ResolvedAccess { return aliceAcc })
	wEmpty := httptest.NewRecorder()
	rEmptyLedger.ServeHTTP(wEmpty, httptest.NewRequest(http.MethodGet, "/api/v1/marketplace", nil))
	if wEmpty.Code != http.StatusOK {
		t.Fatalf("empty ledger GET failed (%d): %s", wEmpty.Code, wEmpty.Body.String())
	}
	var rawEmptyPage struct {
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(wEmpty.Body.Bytes(), &rawEmptyPage); err != nil {
		t.Fatal(err)
	}
	foundZeroSample := false
	for _, entry := range rawEmptyPage.Entries {
		if entry["id"] == "ta-shared-agent" {
			foundZeroSample = true
			v, exists := entry["sample_count"]
			if !exists || v != float64(0) {
				t.Fatalf("wired empty ledger expected sample_count=0, got exists=%v val=%v (%+v)", exists, v, entry)
			}
		}
	}
	if !foundZeroSample {
		t.Fatalf("expected ta-shared-agent with empty ledger: %s", wEmpty.Body.String())
	}

	// Non-admin caller must be denied 403 on /api/v1/marketplace/analytics.
	wAnForbidden := httptest.NewRecorder()
	rEmptyLedger.ServeHTTP(wAnForbidden, httptest.NewRequest(http.MethodGet, "/api/v1/marketplace/analytics", nil))
	if wAnForbidden.Code != http.StatusForbidden {
		t.Fatalf("non-admin analytics expected 403, got %d: %s", wAnForbidden.Code, wAnForbidden.Body.String())
	}

	// Operator caller on analytics endpoint still never sees tenant-b records even with ?tenant_id=tenant-b.
	aliceAcc = &models.ResolvedAccess{Identity: *aliceID, Roles: []models.IAMRole{models.RoleAdmin}}
	wAn := httptest.NewRecorder()
	reqAn := httptest.NewRequest(http.MethodGet, "/api/v1/marketplace/analytics?tenant_id=tenant-b", nil)
	reqAn.Header.Set("X-Tenant-Id", "tenant-b")
	rEmptyLedger.ServeHTTP(wAn, reqAn)
	if wAn.Code != http.StatusOK {
		t.Fatalf("GET analytics failed (%d): %s", wAn.Code, wAn.Body.String())
	}
	if strings.Contains(wAn.Body.String(), "tb-skill") {
		t.Fatalf("analytics leaked tenant-b data: %s", wAn.Body.String())
	}

	// Corrupt AccessPolicy in resources.Store must fail closed with 503 (never fallback open).
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "tenant-a", Kind: accesspolicy.Kind, ID: "bad-pol", Spec: json.RawMessage(`{"mode":"bogus"}`)}, 0); err != nil {
		t.Fatal(err)
	}
	wCorrupt := httptest.NewRecorder()
	rEmptyLedger.ServeHTTP(wCorrupt, httptest.NewRequest(http.MethodGet, "/api/v1/marketplace", nil))
	if wCorrupt.Code != http.StatusServiceUnavailable {
		t.Fatalf("corrupt access policy expected 503 fail-closed, got %d: %s", wCorrupt.Code, wCorrupt.Body.String())
	}

	// Direct CatalogService with erroring PolicyFilter also fails closed cleanly.
	svc := marketplace.NewCatalogService(store)
	policyErr := errors.New("policy backend unreachable")
	if pageErr, err := svc.List(context.Background(), marketplace.CatalogQuery{
		TenantID: "tenant-a",
		Caller:   sharing.Caller{TenantID: "tenant-a", PrincipalID: alicePrincipal, CallerKind: sharing.CallerUser},
		PolicyFilter: func(context.Context, string, string, string) (bool, error) {
			return true, policyErr
		},
	}); !errors.Is(err, policyErr) || len(pageErr.Entries) != 0 {
		t.Fatalf("erroring PolicyFilter must fail closed with no entries: got page=%+v err=%v", pageErr, err)
	}
}

func TestMarketplaceInterrogateAnalyticsReportedIsolationBigIntAndMixedCurrency(t *testing.T) {
	store := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	ctx := context.Background()
	ts := time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)

	appendRec := func(r usageledger.Record) {
		t.Helper()
		if err := ledger.Append(ctx, r); err != nil {
			t.Fatalf("ledger append %s: %v", r.ID, err)
		}
	}

	// 1. Resource "big-usd-tool": authoritative SourceManaged + SourceEgressCallout with big.Int > MaxInt64,
	//    plus inflated SourceReported records that must remain strictly in advisory ReportedCount.
	appendRec(usageledger.Record{
		ID: "big-1", TenantID: "tenant-a", StartedAt: ts, FinishedAt: ts.Add(10 * time.Millisecond),
		LatencyMS: 10, LatencyKnown: true, Plane: usageledger.PlaneMCP, ResourceID: "big-usd-tool", ToolName: "search",
		PrincipalID: "alice", CallerGroups: []string{"eng"}, Status: usageledger.StatusOK, Source: usageledger.SourceManaged,
		Requests: 1, Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "9223372036854775807000", Scale: 6},
	})
	appendRec(usageledger.Record{
		ID: "big-2", TenantID: "tenant-a", StartedAt: ts.Add(time.Second), FinishedAt: ts.Add(time.Second + 30*time.Millisecond),
		LatencyMS: 30, LatencyKnown: true, Plane: usageledger.PlaneMCP, ResourceID: "big-usd-tool", ToolName: "search",
		PrincipalID: "bob", CallerGroups: []string{"sec"}, Status: usageledger.StatusOK, Source: usageledger.SourceEgressCallout,
		Requests: 1, Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "12345", Scale: 6},
	})
	// Advisory SourceReported records must NEVER inflate invocations, ok_count, unique_principals, unique_groups, or cost!
	for i := 0; i < 3; i++ {
		appendRec(usageledger.Record{
			ID: "rep-" + string(rune('a'+i)), TenantID: "tenant-a", StartedAt: ts.Add(2 * time.Second), FinishedAt: ts.Add(2*time.Second + time.Millisecond),
			LatencyMS: 1, LatencyKnown: true, Plane: usageledger.PlaneMCP, ResourceID: "big-usd-tool", ToolName: "search",
			PrincipalID: "spoofed-principal-" + string(rune('a'+i)), CallerGroups: []string{"spoofed-grp"},
			Status: usageledger.StatusOK, Source: usageledger.SourceReported,
			Requests: 1, Cost: usageledger.Cost{Basis: usageledger.BasisReported, Currency: "USD", Amount: "999999999999999", Scale: 6},
		})
	}

	// 2. Resource "mixed-curr-tool": authoritative USD + EUR costs -> currency empty and total_cost_minor nil/null.
	appendRec(usageledger.Record{
		ID: "mix-usd", TenantID: "tenant-a", StartedAt: ts, FinishedAt: ts.Add(15 * time.Millisecond),
		LatencyMS: 15, LatencyKnown: true, Plane: usageledger.PlaneMCP, ResourceID: "mixed-curr-tool", ToolName: "calc",
		PrincipalID: "alice", CallerGroups: []string{"eng"}, Status: usageledger.StatusOK, Source: usageledger.SourceManaged,
		Requests: 1, Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "100", Scale: 6},
	})
	appendRec(usageledger.Record{
		ID: "mix-eur", TenantID: "tenant-a", StartedAt: ts.Add(time.Second), FinishedAt: ts.Add(time.Second + 20*time.Millisecond),
		LatencyMS: 20, LatencyKnown: true, Plane: usageledger.PlaneMCP, ResourceID: "mixed-curr-tool", ToolName: "calc",
		PrincipalID: "alice", CallerGroups: []string{"eng"}, Status: usageledger.StatusOK, Source: usageledger.SourceManaged,
		Requests: 1, Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "EUR", Amount: "200", Scale: 6},
	})

	curTenant := "tenant-a"
	aliceID := apUser("alice", "eng")
	aliceID.PrincipalID = auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	aliceAcc := &models.ResolvedAccess{Identity: *aliceID, Roles: []models.IAMRole{models.RoleAdmin}}

	_, _, router := setupMarketplaceInterrogateRouter(t, store, ledger, trust.NewService(ledger, store), &curTenant, func() *models.WIFIdentity { return aliceID }, func() *models.ResolvedAccess { return aliceAcc })

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/marketplace/analytics?include_reported=true", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/marketplace/analytics failed (%d): %s", w.Code, w.Body.String())
	}

	var report marketplace.AnalyticsReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatalf("decode AnalyticsReport: %v", err)
	}
	var rawReport struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rawReport); err != nil {
		t.Fatal(err)
	}

	var bigRow, mixRow *marketplace.AnalyticsRow
	var rawMixRow map[string]any
	for i := range report.Rows {
		r := &report.Rows[i]
		switch r.ResourceID {
		case "big-usd-tool":
			bigRow = r
		case "mixed-curr-tool":
			mixRow = r
			rawMixRow = rawReport.Rows[i]
		}
	}

	if bigRow == nil {
		t.Fatalf("missing big-usd-tool row in %+v", report.Rows)
	}
	if bigRow.Invocations != 2 || bigRow.OKCount != 2 {
		t.Fatalf("SourceReported inflated authoritative counts: invocations=%d ok=%d", bigRow.Invocations, bigRow.OKCount)
	}
	if bigRow.UniquePrincipals != 2 || bigRow.UniqueGroups != 2 {
		t.Fatalf("SourceReported inflated unique principals/groups: principals=%d groups=%d", bigRow.UniquePrincipals, bigRow.UniqueGroups)
	}
	if bigRow.ReportedCount == nil || *bigRow.ReportedCount != 3 {
		t.Fatalf("expected advisory reported_count=3, got %v", bigRow.ReportedCount)
	}
	const wantExactBigSum = "9223372036854775819345"
	if bigRow.Currency != "USD" || bigRow.TotalCostMinor == nil || *bigRow.TotalCostMinor != wantExactBigSum {
		t.Fatalf("big.Int cost wrong: currency=%q total=%v, want %q", bigRow.Currency, bigRow.TotalCostMinor, wantExactBigSum)
	}

	if mixRow == nil {
		t.Fatalf("missing mixed-curr-tool row in %+v", report.Rows)
	}
	if mixRow.TotalCostMinor != nil || mixRow.KnownCostMinor != nil || mixRow.Currency != "" {
		t.Fatalf("mixed currency must keep single cost fields nil/empty rather than adding across currencies: %+v", mixRow)
	}
	if v, hasTotal := rawMixRow["total_cost_minor"]; hasTotal && v != nil {
		t.Fatalf("expected omitted or null total_cost_minor for mixed currencies in JSON, got %v", v)
	}

	// Verify include_reported=false omits reported_count.
	wNoRep := httptest.NewRecorder()
	router.ServeHTTP(wNoRep, httptest.NewRequest(http.MethodGet, "/api/v1/marketplace/analytics", nil))
	if wNoRep.Code != http.StatusOK {
		t.Fatalf("GET analytics without include_reported failed (%d): %s", wNoRep.Code, wNoRep.Body.String())
	}
	if strings.Contains(wNoRep.Body.String(), `"reported_count"`) {
		t.Fatalf("expected reported_count omitted when include_reported is false: %s", wNoRep.Body.String())
	}
}
