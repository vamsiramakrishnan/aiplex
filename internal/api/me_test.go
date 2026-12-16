package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type meTestAlertSink struct {
	mu     sync.Mutex
	events []alerts.Event
}

func (s *meTestAlertSink) Enqueue(ev alerts.Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return true
}

func (s *meTestAlertSink) Events() []alerts.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]alerts.Event, len(s.events))
	copy(out, s.events)
	return out
}

func putBudgetRecord(t *testing.T, store resources.Store, tenant string, b budgets.Budget) {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), resources.Record{
		TenantID: tenant,
		Kind:     budgets.Kind,
		ID:       b.ID,
		Spec:     raw,
	}, 0); err != nil {
		t.Fatalf("put budget %q: %v", b.ID, err)
	}
}

func putSurfaceRecord(t *testing.T, store resources.Store, tenant string, conn ModelConnection) {
	t.Helper()
	raw, err := json.Marshal(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), resources.Record{
		TenantID: tenant,
		Kind:     "model-surface",
		ID:       conn.Surface.ID,
		Spec:     raw,
	}, 0); err != nil {
		t.Fatalf("put surface %q: %v", conn.Surface.ID, err)
	}
}

func makeVerifiedWIFIdentity(t *testing.T, subject, email string, groups []string, isWorkforce bool, now time.Time) *models.WIFIdentity {
	t.Helper()
	groupVals := make([]any, len(groups))
	for i, g := range groups {
		groupVals[i] = g
	}
	claims := map[string]any{
		"iss":   "https://quota-identity.test",
		"sub":   subject,
		"email": email,
		"iat":   json.Number(strconv.FormatInt(now.Add(-time.Minute).Unix(), 10)),
		// The quota clock controls issuance, but access-point membership
		// checks credential expiry against the actual wall clock.
		"exp":    json.Number(strconv.FormatInt(apCredentialExpiry().Unix(), 10)),
		"groups": groupVals,
	}
	cfg := auth.WIFConfig{
		IsWorkforce:    isWorkforce,
		TrustedIssuers: []string{"https://quota-identity.test"},
		Verifier:       quotaHostTestVerifier{claims},
	}
	if isWorkforce {
		cfg.WorkforcePoolID = "people"
	} else {
		cfg.WorkloadPoolID = "workloads"
	}
	validator := auth.NewWIFValidator(registry.NewMemoryStore(), cfg)
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("Authorization", "Bearer independently-verified-by-fixture")
	id, err := validator.ExtractIdentity(r)
	if err != nil {
		t.Fatalf("ExtractIdentity(%s): %v", subject, err)
	}
	return id
}

// A test process can start in one quota hour and reach the access-point
// check in the next. Reproduce the boundary without sleeping or changing
// the package clock for other tests.
func TestVerifiedFixtureCrossesQuotaHour(t *testing.T) {
	previousHour := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	id := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, previousHour)
	if groups := identityGroups(id); len(groups) != 1 || groups[0] != "engineering" {
		t.Fatal("verified membership expired when the quota hour rolled over")
	}
	if _, known := auth.VerifiedIdentityGroups(id, id.VerifiedEvidence.ExpiresAt); known {
		t.Fatal("membership remained valid at credential expiry")
	}
}

func TestMeBudgetsSelfServiceTiersRollupUnknownAndNonDisclosure(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	bFix := budgetAPINew(t, true)
	bFix.h.Development = false
	bFix.h.clock = func() time.Time { return now }
	if bFix.h.Quota != nil {
		bFix.h.Quota.clock = func() time.Time { return now }
	}
	adjCache := NewAdjustmentCache(bFix.h.Store)
	adjCache.Now = func() time.Time { return now }
	bFix.h.budgetMu.Lock()
	bFix.h.adjustmentCache = adjCache
	bFix.h.budgetMu.Unlock()

	putSurfaceRecord(t, bFix.h.Store, "tenant", ModelConnection{
		Surface: modelapi.Surface{
			ID:        "vertex-1p",
			Origin:    "https://us-central1-aiplatform.googleapis.com",
			Project:   "proj-1",
			Location:  "us-central1",
			Publisher: "google",
			Protocol:  modelapi.ProtocolGoogleGenAI,
		},
	})

	aliceID := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	engGroup := budgetTestGroup("engineering")
	monthWin := budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"}

	// Hidden parent above shared team budget (must NOT appear in /me/budgets).
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:          "org-hidden-parent",
		DisplayName: "Secret Org Cap",
		Limit:       budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "10000.00"},
		Window:      monthWin,
	})
	// Shared child budget where alice is a direct member -> tier_category: "shared".
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:          "team-shared",
		Parent:      "org-hidden-parent",
		DisplayName: "Team Shared Pool",
		Limit:       budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "500.00"},
		Window:      monthWin,
		Members:     budgets.Members{Groups: []quotaplex.GroupRef{engGroup}},
	})
	// 1P included pool budget -> tier_category: "1p_pool".
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:          "seat-1p-pool",
		DisplayName: "Included Seat Pool",
		Limit:       budgets.Limit{Unit: budgets.UnitRequests, Amount: "1000"},
		Window:      monthWin,
		Partition:   budgets.PartitionPerPrincipal,
		Members:     budgets.Members{Groups: []quotaplex.GroupRef{engGroup}, Providers: []string{modelapi.ProviderBusinessAICode}},
	})
	// 1P PAYG budget via Vertex surface -> tier_category: "1p_payg".
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:          "seat-1p-payg",
		DisplayName: "1P PAYG",
		Limit:       budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "50.00"},
		Window:      monthWin,
		Partition:   budgets.PartitionPerPrincipal,
		Members:     budgets.Members{Groups: []quotaplex.GroupRef{engGroup}, Surfaces: []string{"vertex-1p"}},
	})
	// 3P PAYG override group: default (prec 10) superseded by alice power tier (prec 50) -> tier_category: "3p_payg".
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:            "seat-3p-default",
		DisplayName:   "3P Default",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "20.00"},
		Window:        monthWin,
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "tier-3p",
		Precedence:    10,
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{engGroup}, Providers: []string{modelapi.ProviderAnthropic}},
	})
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:            "seat-3p-power",
		DisplayName:   "3P Power",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "100.00"},
		Window:        monthWin,
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "tier-3p",
		Precedence:    50,
		Members:       budgets.Members{Principals: []string{aliceID.PrincipalID}, Providers: []string{modelapi.ProviderAnthropic}},
	})
	// Partitioned budget with no provider/surface/model selector -> tier_category: "unknown".
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:          "seat-generic",
		DisplayName: "Generic Seat",
		Limit:       budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "30.00"},
		Window:      monthWin,
		Partition:   budgets.PartitionPerPrincipal,
		Members:     budgets.Members{Principals: []string{aliceID.PrincipalID}},
	})

	// Add one active expiring top-up and one expired top-up on seat-3p-power for alice.
	activeExp := now.Add(24 * time.Hour)
	expiredExp := now.Add(-time.Hour)
	aliceScope := "principal:" + aliceID.PrincipalID
	adjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat-3p-power", aliceScope)
	adjSpec, err := json.Marshal(budgets.Adjustment{
		ID:          adjID,
		TargetKind:  budgets.AdjustmentTargetBudget,
		TargetID:    "seat-3p-power",
		ScopeKey:    aliceScope,
		PrincipalID: aliceID.PrincipalID,
		Entries: []budgets.AdjustmentEntry{
			{
				ID:        "tu-active",
				Mode:      budgets.AdjustmentModeTopUp,
				Unit:      budgets.UnitCost,
				Currency:  "USD",
				Amount:    "25.00",
				ExpiresAt: &activeExp,
				Reason:    "release crunch",
				GrantedBy: "manager",
				CreatedAt: now.Add(-time.Hour),
			},
			{
				ID:        "tu-expired",
				Mode:      budgets.AdjustmentModeTopUp,
				Unit:      budgets.UnitCost,
				Currency:  "USD",
				Amount:    "10.00",
				ExpiresAt: &expiredExp,
				Reason:    "old sprint",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bFix.h.Store.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     budgets.KindAdjustment,
		ID:       adjID,
		Spec:     adjSpec,
	}, 0); err != nil {
		t.Fatal(err)
	}

	questions := []budgets.TopUpSurveyQuestion{
		{Key: "project", Prompt: "Which project?", Required: true, AllowedValues: []string{"core", "infra"}},
	}
	meHandler := NewMeHandler(MeHandlerConfig{
		Connected:       bFix.h,
		Adjustments:     adjCache,
		SurveyQuestions: questions,
		Now:             func() time.Time { return now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		meHandler.Mount(r)
	})

	// 1. Unauthenticated caller returns 401 when Development is false.
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/v1/me/budgets", nil)
	wUnauth := httptest.NewRecorder()
	router.ServeHTTP(wUnauth, reqUnauth)
	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /me/budgets = %d %s, want 401", wUnauth.Code, wUnauth.Body.String())
	}

	// 2. Authenticated alice gets all 5 tier categories, active top-up applied (100+25=125),
	//    superseded default excluded, hidden parent excluded, survey_questions included.
	reqAlice := httptest.NewRequest(http.MethodGet, "/api/v1/me/budgets", nil)
	reqAlice = reqAlice.WithContext(context.WithValue(reqAlice.Context(), keyWIFIdentity, aliceID))
	wAlice := httptest.NewRecorder()
	router.ServeHTTP(wAlice, reqAlice)
	if wAlice.Code != http.StatusOK {
		t.Fatalf("alice /me/budgets = %d %s", wAlice.Code, wAlice.Body.String())
	}
	var resp MeBudgetsResponse
	if err := json.Unmarshal(wAlice.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.PrincipalID != aliceID.PrincipalID {
		t.Fatalf("PrincipalID = %q, want %q", resp.PrincipalID, aliceID.PrincipalID)
	}
	if len(resp.SurveyQuestions) != 1 || resp.SurveyQuestions[0].Key != "project" {
		t.Fatalf("unexpected survey_questions: %+v", resp.SurveyQuestions)
	}
	byID := map[string]MeBudget{}
	for _, b := range resp.Budgets {
		byID[b.ID] = b
	}
	if _, leaked := byID["org-hidden-parent"]; leaked {
		t.Fatalf("hidden parent budget leaked to /me/budgets: %+v", byID["org-hidden-parent"])
	}
	if _, superseded := byID["seat-3p-default"]; superseded {
		t.Fatalf("superseded lower-precedence budget should not appear: %+v", byID["seat-3p-default"])
	}
	wantTiers := map[string]string{
		"team-shared":   TierCategoryShared,
		"seat-1p-pool":  TierCategory1PPool,
		"seat-1p-payg":  TierCategory1PPAYG,
		"seat-3p-power": TierCategory3PPAYG,
		"seat-generic":  TierCategoryUnknown,
	}
	for id, wantTier := range wantTiers {
		got, ok := byID[id]
		if !ok {
			t.Fatalf("missing expected budget %q in %+v", id, resp.Budgets)
		}
		if got.TierCategory != wantTier {
			t.Fatalf("budget %q tier_category = %q, want %q", id, got.TierCategory, wantTier)
		}
		if got.Counters != "available" || got.Limit == nil || got.Spent == nil || got.Held == nil || got.Remaining == nil || got.WindowStart == nil || got.WindowEnd == nil {
			t.Fatalf("budget %q missing live counters/window: %+v", id, got)
		}
	}
	power := byID["seat-3p-power"]
	if !strings.HasPrefix(*power.Limit, "125") {
		t.Fatalf("expected active +25 top-up on seat-3p-power limit (125), got %q", *power.Limit)
	}
	if len(power.ActiveTopUps) != 1 || power.ActiveTopUps[0].ID != "tu-active" {
		t.Fatalf("expected only non-expired top-up tu-active, got %+v", power.ActiveTopUps)
	}
	if !power.CanRequestTopUp || byID["team-shared"].CanRequestTopUp {
		t.Fatalf("unexpected CanRequestTopUp flags: power=%v shared=%v", power.CanRequestTopUp, byID["team-shared"].CanRequestTopUp)
	}

	// 3. Unknown counters (no QuotaPlex engine) MUST omit limit/spent/held/remaining (NEVER "0")
	//    and set has_unknown: true on category roll-up summary!
	noQuotaConnected := &ConnectedHandler{
		Store:       bFix.h.Store,
		Tenant:      bFix.h.Tenant,
		Development: true,
		clock:       func() time.Time { return now },
	}
	meNoQuota := NewMeHandler(MeHandlerConfig{
		Connected:   noQuotaConnected,
		Adjustments: adjCache,
		Now:         func() time.Time { return now },
	})
	noQuotaRouter := chi.NewRouter()
	noQuotaRouter.Route("/api/v1", func(r chi.Router) {
		meNoQuota.Mount(r)
	})
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:          "dev-local-seat",
		DisplayName: "Dev Local Seat",
		Limit:       budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "15.50"},
		Window:      monthWin,
		Partition:   budgets.PartitionPerPrincipal,
		Members:     budgets.Members{Principals: []string{DevLocalPrincipalID}, Providers: []string{modelapi.ProviderOpenAI}},
	})
	wDev := httptest.NewRecorder()
	noQuotaRouter.ServeHTTP(wDev, httptest.NewRequest(http.MethodGet, "/api/v1/me/budgets", nil))
	if wDev.Code != http.StatusOK {
		t.Fatalf("dev fallback /me/budgets = %d %s", wDev.Code, wDev.Body.String())
	}
	var rawMap map[string]any
	if err := json.Unmarshal(wDev.Body.Bytes(), &rawMap); err != nil {
		t.Fatal(err)
	}
	if rawMap["principal_id"] != DevLocalPrincipalID {
		t.Fatalf("dev fallback principal_id = %v, want %q", rawMap["principal_id"], DevLocalPrincipalID)
	}
	rawBudgets, _ := rawMap["budgets"].([]any)
	if len(rawBudgets) != 1 {
		t.Fatalf("expected 1 dev-local budget, got %d: %s", len(rawBudgets), wDev.Body.String())
	}
	bObj := rawBudgets[0].(map[string]any)
	for _, forbidden := range []string{"limit", "spent", "held", "remaining"} {
		if _, present := bObj[forbidden]; present {
			t.Fatalf("unknown counter field %q must be omitted, not zero: %v", forbidden, bObj)
		}
	}
	if bObj["window_start"] == nil || bObj["window_end"] == nil {
		t.Fatalf("expected fractional cost budget window_start/end even without QuotaPlex: %v", bObj)
	}
	rawSummary, _ := rawMap["summary"].([]any)
	if len(rawSummary) != 1 {
		t.Fatalf("expected 1 rollup group, got %v", rawSummary)
	}
	sObj := rawSummary[0].(map[string]any)
	if sObj["has_unknown"] != true {
		t.Fatalf("expected has_unknown=true in summary rollup: %v", sObj)
	}
	for _, forbidden := range []string{"limit", "spent", "held", "remaining"} {
		if _, present := sObj[forbidden]; present {
			t.Fatalf("summary rollup field %q must be omitted when all budgets unknown: %v", forbidden, sObj)
		}
	}
}

func TestMeUsageStrictVisibilityForeignPrincipalForbiddenAndRollups(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ledger := usageledger.NewMemoryStore()
	writeLoss := usageledger.NewWriteLossTracker()

	aliceID := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	bobID := makeVerifiedWIFIdentity(t, "bob", "bob@example.com", []string{"engineering"}, true, now)

	i100, o50 := int64(100), int64(50)
	recs := []usageledger.Record{
		{
			ID:           "ul_alice_1",
			TenantID:     "tenant",
			StartedAt:    now.Add(-2 * time.Hour),
			FinishedAt:   now.Add(-2*time.Hour + time.Second),
			Plane:        usageledger.PlaneLLM,
			Provider:     modelapi.ProviderBusinessAICode,
			ModelID:      "gemini-2.5-pro",
			PrincipalID:  aliceID.PrincipalID,
			Status:       usageledger.StatusOK,
			Source:       usageledger.SourceManaged,
			Requests:     1,
			Usage:        &usageledger.Usage{InputTokens: &i100, OutputTokens: &o50},
			Cost:         usageledger.UnknownCost(),
			BillingTier:  usageledger.BillingTierIncludedPool,
			WorkflowLoop: usageledger.WorkflowLoopInner,
			ActorOrigin:  usageledger.ActorOriginHuman,
		},
		{
			ID:           "ul_alice_2",
			TenantID:     "tenant",
			StartedAt:    now.Add(-26 * time.Hour),
			FinishedAt:   now.Add(-26*time.Hour + time.Second),
			Plane:        usageledger.PlaneLLM,
			Provider:     modelapi.ProviderAnthropic,
			ModelID:      "claude-sonnet-4-5",
			PrincipalID:  aliceID.PrincipalID,
			Status:       usageledger.StatusOK,
			Source:       usageledger.SourceEgressCallout,
			Requests:     1,
			Usage:        &usageledger.Usage{InputTokens: &i100, OutputTokens: &o50},
			Cost:         usageledger.Cost{Basis: usageledger.BasisEstimated, Currency: "USD", Amount: "150000", Scale: 6},
			GrossCostUSD: "0.200000",
			NetCostUSD:   "0.150000",
			BillingTier:  usageledger.BillingTier3PPAYG,
			WorkflowLoop: usageledger.WorkflowLoopOuter,
			ActorOrigin:  usageledger.ActorOriginAgent,
		},
		{
			ID:           "ul_bob_secret",
			TenantID:     "tenant",
			StartedAt:    now.Add(-time.Hour),
			FinishedAt:   now.Add(-time.Hour + time.Second),
			Plane:        usageledger.PlaneLLM,
			Provider:     modelapi.ProviderOpenAI,
			ModelID:      "gpt-5-secret",
			PrincipalID:  bobID.PrincipalID,
			Status:       usageledger.StatusOK,
			Source:       usageledger.SourceManaged,
			Requests:     1,
			Usage:        &usageledger.Usage{InputTokens: &i100, OutputTokens: &o50},
			Cost:         usageledger.UnknownCost(),
			BillingTier:  usageledger.BillingTier3PPAYG,
			WorkflowLoop: usageledger.WorkflowLoopInner,
			ActorOrigin:  usageledger.ActorOriginHuman,
		},
	}
	for _, rec := range recs {
		if err := ledger.Append(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}

	meHandler := NewMeHandler(MeHandlerConfig{
		Ledger:    ledger,
		WriteLoss: writeLoss,
		Tenant:    func(*http.Request) (string, error) { return "tenant", nil },
		Now:       func() time.Time { return now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		meHandler.Mount(r)
	})

	// Give alice RoleAdmin to prove /me/usage STILL enforces strict single-principal scope.
	adminAccess := &models.ResolvedAccess{TenantID: "tenant", Identity: *aliceID, Roles: []models.IAMRole{models.RoleAdmin}}
	withAlice := func(req *http.Request) *http.Request {
		ctx := context.WithValue(req.Context(), keyWIFIdentity, aliceID)
		ctx = context.WithValue(ctx, keyWIFAccess, adminAccess)
		return req.WithContext(ctx)
	}

	// 1. Foreign principal_id query MUST be refused with 403 ME_SCOPE_FORBIDDEN.
	wForeign := httptest.NewRecorder()
	router.ServeHTTP(wForeign, withAlice(httptest.NewRequest(http.MethodGet, "/api/v1/me/usage?principal_id="+bobID.PrincipalID, nil)))
	if wForeign.Code != http.StatusForbidden || !strings.Contains(wForeign.Body.String(), "ME_SCOPE_FORBIDDEN") {
		t.Fatalf("foreign principal_id = %d %s, want 403 ME_SCOPE_FORBIDDEN", wForeign.Code, wForeign.Body.String())
	}

	// 2. Own usage returns by_model, by_billing_tier, by_workflow_loop, by_window, totals, completeness without bob's data.
	wOK := httptest.NewRecorder()
	router.ServeHTTP(wOK, withAlice(httptest.NewRequest(http.MethodGet, "/api/v1/me/usage?principal_id="+aliceID.PrincipalID, nil)))
	if wOK.Code != http.StatusOK {
		t.Fatalf("alice /me/usage = %d %s", wOK.Code, wOK.Body.String())
	}
	var resp MeUsageResponse
	if err := json.Unmarshal(wOK.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Totals.Records != 2 || resp.Totals.Requests != 2 {
		t.Fatalf("expected strictly alice's 2 records, got totals=%+v", resp.Totals)
	}
	if len(resp.ByModel) != 2 || len(resp.ByBillingTier) != 2 || len(resp.ByWorkflowLoop) != 2 || len(resp.ByWindow) != 2 {
		t.Fatalf("expected 2 groups across model/tier/loop/window, got model=%d tier=%d loop=%d window=%d",
			len(resp.ByModel), len(resp.ByBillingTier), len(resp.ByWorkflowLoop), len(resp.ByWindow))
	}
	for _, g := range resp.ByModel {
		if g.Key["model_id"] == "gpt-5-secret" {
			t.Fatalf("bob's model leaked into alice /me/usage: %+v", g)
		}
	}
	if !resp.Completeness.Complete || resp.Completeness.KnownWriteFailures != 0 {
		t.Fatalf("expected complete=true, got %+v", resp.Completeness)
	}

	// 3. Record write loss -> completeness.complete flips to false honestly.
	writeLoss.RecordFailure("tenant")
	wLoss := httptest.NewRecorder()
	router.ServeHTTP(wLoss, withAlice(httptest.NewRequest(http.MethodGet, "/api/v1/me/usage", nil)))
	if wLoss.Code != http.StatusOK {
		t.Fatalf("alice /me/usage with write loss = %d %s", wLoss.Code, wLoss.Body.String())
	}
	var lossResp MeUsageResponse
	if err := json.Unmarshal(wLoss.Body.Bytes(), &lossResp); err != nil {
		t.Fatal(err)
	}
	if lossResp.Completeness.Complete || lossResp.Completeness.KnownWriteFailures != 1 {
		t.Fatalf("expected complete=false known_write_failures=1, got %+v", lossResp.Completeness)
	}
}

func TestMeTopUpRequestsValidationMembershipScopeDerivationAndAlerts(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bFix := budgetAPINew(t, true)
	bFix.h.clock = func() time.Time { return now }
	if bFix.h.Quota != nil {
		bFix.h.Quota.clock = func() time.Time { return now }
	}
	alertSink := &meTestAlertSink{}
	engGroup := budgetTestGroup("engineering")
	salesGroup := budgetTestGroup("sales")
	monthWin := budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"}

	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:        "eng-seat",
		Limit:     budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "50.00"},
		Window:    monthWin,
		Partition: budgets.PartitionPerPrincipal,
		Members:   budgets.Members{Groups: []quotaplex.GroupRef{engGroup}},
	})
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:      "eng-shared",
		Limit:   budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "500.00"},
		Window:  monthWin,
		Members: budgets.Members{Groups: []quotaplex.GroupRef{engGroup}},
	})
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:        "sales-seat",
		Limit:     budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "50.00"},
		Window:    monthWin,
		Partition: budgets.PartitionPerPrincipal,
		Members:   budgets.Members{Groups: []quotaplex.GroupRef{salesGroup}},
	})

	topUpStore := budgets.NewTopUpRequestStore(bFix.h.Store)
	meHandler := NewMeHandler(MeHandlerConfig{
		Connected:  bFix.h,
		TopUpStore: topUpStore,
		Alerts:     alertSink,
		SurveyQuestions: []budgets.TopUpSurveyQuestion{
			{Key: "use_case", Prompt: "Use case?", Required: true, AllowedValues: []string{"incident", "release"}},
		},
		ApproverGroups: []string{"finops"},
		Now:            func() time.Time { return now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		meHandler.Mount(r)
	})

	aliceID := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	postMe := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/me/top-up-requests", bytes.NewBufferString(body))
		req = req.WithContext(context.WithValue(req.Context(), keyWIFIdentity, aliceID))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// 1. DisallowUnknownFields rejects principal_id/scope_key spoofing.
	if w := postMe(`{"budget_id":"eng-seat","requested_amount":"10.00","justification":"need more","principal_id":"bob"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown field principal_id = %d %s, want 400", w.Code, w.Body.String())
	}
	// 2. Non-member targeting sales-seat returns 404 NOT_FOUND (no disclosure).
	if w := postMe(`{"budget_id":"sales-seat","requested_amount":"10.00","justification":"need more","survey_responses":{"use_case":"release"}}`); w.Code != http.StatusNotFound {
		t.Fatalf("non-member budget = %d %s, want 404", w.Code, w.Body.String())
	}
	// 3. Shared (non-partitioned) budget rejected with 400.
	if w := postMe(`{"budget_id":"eng-shared","requested_amount":"10.00","justification":"need more","survey_responses":{"use_case":"release"}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("shared budget = %d %s, want 400", w.Code, w.Body.String())
	}
	// 4. Missing required survey response or disallowed value rejected with 400.
	if w := postMe(`{"budget_id":"eng-seat","requested_amount":"10.00","justification":"need more"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing survey response = %d %s, want 400", w.Code, w.Body.String())
	}
	if w := postMe(`{"budget_id":"eng-seat","requested_amount":"10.00","justification":"need more","survey_responses":{"use_case":"invalid"}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid survey value = %d %s, want 400", w.Code, w.Body.String())
	}

	// 5. Valid submission returns 201 Created, derives ScopeKey server-side, emits EventBudgetTopUpRequested.
	wCreate := postMe(`{"budget_id":"eng-seat","requested_amount":"25.00","justification":"Q4 release testing","survey_responses":{"use_case":"release"}}`)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("valid POST /me/top-up-requests = %d %s, want 201", wCreate.Code, wCreate.Body.String())
	}
	var created budgets.TopUpRequest
	if err := json.Unmarshal(wCreate.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.TenantID != "tenant" || created.PrincipalID != aliceID.PrincipalID || created.ScopeKey != "principal:"+aliceID.PrincipalID ||
		created.BudgetID != "eng-seat" || created.RequestedAmount != "25.00" || created.Status != budgets.TopUpStatusPending {
		t.Fatalf("unexpected created top-up request: %+v", created)
	}
	if created.WindowEnd.IsZero() || !created.WindowEnd.After(now) {
		t.Fatalf("expected future window_end on created request, got %+v", created)
	}

	evs := alertSink.Events()
	if len(evs) != 1 || evs[0].Type != alerts.EventBudgetTopUpRequested ||
		evs[0].ResourceKind != budgets.KindTopUpRequest || evs[0].ResourceID != created.ID {
		t.Fatalf("unexpected alert events: %+v", evs)
	}

	// 6. Duplicate pending request for the same window returns 409 TOP_UP_DUPLICATE_PENDING.
	wDup := postMe(`{"budget_id":"eng-seat","requested_amount":"15.00","justification":"another","survey_responses":{"use_case":"incident"}}`)
	if wDup.Code != http.StatusConflict || !strings.Contains(wDup.Body.String(), "TOP_UP_DUPLICATE_PENDING") {
		t.Fatalf("duplicate pending = %d %s, want 409 TOP_UP_DUPLICATE_PENDING", wDup.Code, wDup.Body.String())
	}

	// 7. GET /me/top-up-requests lists alice's requests and blocks foreign principal_id.
	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/me/top-up-requests", nil)
	reqList = reqList.WithContext(context.WithValue(reqList.Context(), keyWIFIdentity, aliceID))
	wList := httptest.NewRecorder()
	router.ServeHTTP(wList, reqList)
	if wList.Code != http.StatusOK {
		t.Fatalf("GET /me/top-up-requests = %d %s", wList.Code, wList.Body.String())
	}
	var listResp struct {
		TopUpRequests []budgets.TopUpRequest `json:"top_up_requests"`
	}
	if err := json.Unmarshal(wList.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.TopUpRequests) != 1 || listResp.TopUpRequests[0].ID != created.ID {
		t.Fatalf("unexpected GET /me/top-up-requests: %+v", listResp)
	}

	reqForeign := httptest.NewRequest(http.MethodGet, "/api/v1/me/top-up-requests?principal_id=bob", nil)
	reqForeign = reqForeign.WithContext(context.WithValue(reqForeign.Context(), keyWIFIdentity, aliceID))
	wForeign := httptest.NewRecorder()
	router.ServeHTTP(wForeign, reqForeign)
	if wForeign.Code != http.StatusForbidden || !strings.Contains(wForeign.Body.String(), "ME_SCOPE_FORBIDDEN") {
		t.Fatalf("foreign GET /me/top-up-requests = %d %s, want 403 ME_SCOPE_FORBIDDEN", wForeign.Code, wForeign.Body.String())
	}
}

func TestMeBudgetsAmbiguousOverrideGroupFailsClosed409(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bFix := budgetAPINew(t, false)
	bFix.h.Development = false
	bFix.h.clock = func() time.Time { return now }

	aliceID := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering", "platform"}, true, now)
	monthWin := budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"}

	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:            "tie-a",
		DisplayName:   "Tie A",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "50.00"},
		Window:        monthWin,
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "tier-group",
		Precedence:    10,
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{budgetTestGroup("engineering")}},
	})
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:            "tie-b",
		DisplayName:   "Tie B",
		Limit:         budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "75.00"},
		Window:        monthWin,
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "tier-group",
		Precedence:    10,
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{budgetTestGroup("platform")}},
	})

	meHandler := NewMeHandler(MeHandlerConfig{
		Connected: bFix.h,
		Now:       func() time.Time { return now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		meHandler.Mount(r)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/me/budgets", nil)
	req = req.WithContext(context.WithValue(req.Context(), keyWIFIdentity, aliceID))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "QUOTA_BUDGET_AMBIGUOUS") {
		t.Fatalf("ambiguous /me/budgets = %d %s, want 409 QUOTA_BUDGET_AMBIGUOUS", w.Code, w.Body.String())
	}
}

func TestMeTopUpRequestRollingBudgetExpiryUsesDuration(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bFix := budgetAPINew(t, false)
	bFix.h.Development = false
	bFix.h.clock = func() time.Time { return now }

	aliceID := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	putBudgetRecord(t, bFix.h.Store, "tenant", budgets.Budget{
		ID:          "rolling-5h",
		DisplayName: "5h Rolling",
		Limit:       budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "20.00"},
		Window:      budgets.Window{Kind: budgets.WindowRolling, Hours: 5},
		Partition:   budgets.PartitionPerPrincipal,
		Members:     budgets.Members{Groups: []quotaplex.GroupRef{budgetTestGroup("engineering")}},
	})

	meHandler := NewMeHandler(MeHandlerConfig{
		Connected:  bFix.h,
		TopUpStore: budgets.NewTopUpRequestStore(bFix.h.Store),
		Now:        func() time.Time { return now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		meHandler.Mount(r)
	})

	body := `{"budget_id":"rolling-5h","requested_amount":"10.00","justification":"5h burst"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/me/top-up-requests", bytes.NewBufferString(body))
	req = req.WithContext(context.WithValue(req.Context(), keyWIFIdentity, aliceID))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /me/top-up-requests = %d %s, want 201", w.Code, w.Body.String())
	}
	var created budgets.TopUpRequest
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	wantStart := now.UTC().Add(-5 * time.Hour)
	wantEnd := now.UTC().Add(5 * time.Hour)
	if !created.WindowStart.Equal(wantStart) || !created.WindowEnd.Equal(wantEnd) {
		t.Fatalf("rolling top-up window = [%s, %s], want [%s, %s]",
			created.WindowStart.Format(time.RFC3339), created.WindowEnd.Format(time.RFC3339),
			wantStart.Format(time.RFC3339), wantEnd.Format(time.RFC3339))
	}
}

func TestMeBudgetBAICTierUsesModelFilters(t *testing.T) {
	store := resources.NewMemoryStore()
	putSurfaceRecord(t, store, "tenant", ModelConnection{Surface: modelapi.Surface{ID: "baic", Protocol: modelapi.ProtocolBusinessAICode, BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"}}})
	baic := []string{modelapi.ProviderBusinessAICode}
	for _, tc := range []struct {
		name    string
		members budgets.Members
		want    string
	}{
		{"claude", budgets.Members{Providers: baic, ModelPrefixes: []string{"claude-"}}, TierCategory3PPAYG},
		{"surface", budgets.Members{Surfaces: []string{"baic"}, Models: []string{"claude-sonnet-5-5"}}, TierCategory3PPAYG},
		{"gemini", budgets.Members{Providers: baic, ModelPrefixes: []string{"gemini-"}}, TierCategory1PPool},
		{"mixed", budgets.Members{Providers: baic, ModelPrefixes: []string{"claude-", "gemini-4-neon"}}, TierCategoryUnknown},
		{"unrecognized", budgets.Members{Providers: baic, Models: []string{"pilot-model"}}, TierCategoryUnknown},
		{"unknown surface", budgets.Members{Surfaces: []string{"missing"}, Providers: baic, ModelPrefixes: []string{"claude-"}}, TierCategoryUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := budgets.Budget{Partition: budgets.PartitionPerPrincipal, Members: tc.members}
			if got := classifyBudgetTierCategory(t.Context(), store, "tenant", b); got != tc.want {
				t.Errorf("tier=%q, want %q", got, tc.want)
			}
		})
	}
}
