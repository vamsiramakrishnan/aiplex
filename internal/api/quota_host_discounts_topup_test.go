package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

func putContractDiscountRecord(t *testing.T, store *resources.MemoryStore, tenant string, d pricecatalog.ContractDiscount) {
	t.Helper()
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var rev uint64
	if existing, err := store.Get(context.Background(), tenant, pricecatalog.KindContractDiscount, d.ID); err == nil {
		rev = existing.Revision
	}
	if _, err := store.Put(context.Background(), resources.Record{
		TenantID: tenant,
		Kind:     pricecatalog.KindContractDiscount,
		ID:       d.ID,
		Spec:     raw,
	}, rev); err != nil {
		t.Fatal(err)
	}
}

func TestQuotaHostDiscountsResolutionAndFailClosed(t *testing.T) {
	f := quotaHostTestNew(t)
	discountStore := resources.NewMemoryStore()
	f.host.SetContractDiscountsStore(discountStore)

	identity := quotaHostTestIdentity(t, f.now, nil)
	r, in := quotaHostTestInvocation(identity, "discount-op-1", `{"text":"hello"}`)
	if in.Model == "" {
		in.Model = "gemini-2.5-pro"
	}

	effectiveFrom := f.now.Add(-time.Hour)
	putContractDiscountRecord(t, discountStore, "tenant", pricecatalog.ContractDiscount{
		ID:            "d-global",
		EffectiveFrom: effectiveFrom,
		DiscountPct:   "10",
	})
	putContractDiscountRecord(t, discountStore, "tenant", pricecatalog.ContractDiscount{
		ID:            "d-specific",
		Provider:      in.Target.Provider,
		SurfaceID:     in.ResourceID,
		ModelPrefix:   in.Model,
		EffectiveFrom: effectiveFrom,
		DiscountPct:   "25",
	})

	lease, err := f.host.Prepare(r.Context(), r, in)
	if err != nil {
		t.Fatalf("Prepare with active discount failed: %v", err)
	}
	attemptID := quotaHostTestAttempt(t, lease)
	attempt, err := f.host.Engines()["tenant"].GetAttempt(context.Background(), "tenant", attemptID)
	if err != nil {
		t.Fatal(err)
	}
	if attempt.Demand.DiscountID != "d-specific" || attempt.Demand.DiscountNum != 3 || attempt.Demand.DiscountDen != 4 {
		t.Fatalf("unexpected discount multiplier on demand: id=%q num=%d den=%d",
			attempt.Demand.DiscountID, attempt.Demand.DiscountNum, attempt.Demand.DiscountDen)
	}
	if err := lease.Abort(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Precedence tie must fail closed with 409 QUOTA_DISCOUNT_AMBIGUOUS.
	putContractDiscountRecord(t, discountStore, "tenant", pricecatalog.ContractDiscount{
		ID:            "d-specific-tie",
		Provider:      in.Target.Provider,
		SurfaceID:     in.ResourceID,
		ModelPrefix:   in.Model,
		EffectiveFrom: effectiveFrom,
		DiscountPct:   "30",
	})
	rTie, inTie := quotaHostTestInvocation(identity, "discount-op-tie", `{"text":"hello"}`)
	inTie.Model = in.Model
	if _, err := f.host.Prepare(rTie.Context(), rTie, inTie); err == nil {
		t.Fatal("expected ambiguous discount tie to fail closed")
	} else {
		var se *execution.StatusError
		if !errors.As(err, &se) || se.Status != 409 || se.Code != "QUOTA_DISCOUNT_AMBIGUOUS" {
			t.Fatalf("expected 409 QUOTA_DISCOUNT_AMBIGUOUS, got %v", err)
		}
	}

	// Deleting the tie and invalidating cache restores resolution immediately.
	existing, err := discountStore.Get(context.Background(), "tenant", pricecatalog.KindContractDiscount, "d-specific-tie")
	if err != nil {
		t.Fatal(err)
	}
	if err := discountStore.Delete(context.Background(), "tenant", pricecatalog.KindContractDiscount, "d-specific-tie", existing.Revision); err != nil {
		t.Fatal(err)
	}
	f.host.InvalidateContractDiscounts("tenant")

	resolved, err := f.host.ResolveContractDiscount(context.Background(), "tenant", in.Target.Provider, in.ResourceID, in.Model, f.now)
	if err != nil || resolved == nil || resolved.ID != "d-specific" {
		t.Fatalf("expected d-specific after invalidation, got %+v err=%v", resolved, err)
	}

	// Corrupt discount record fails closed with 503 QUOTA_DISCOUNTS_UNAVAILABLE.
	if _, err := discountStore.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     pricecatalog.KindContractDiscount,
		ID:       "d-corrupt",
		Spec:     []byte(`{"discount_pct":"not-a-number"}`),
	}, 0); err != nil {
		t.Fatal(err)
	}
	f.host.InvalidateContractDiscounts("tenant")
	rBad, inBad := quotaHostTestInvocation(identity, "discount-op-corrupt", `{"text":"hello"}`)
	inBad.Model = in.Model
	if _, err := f.host.Prepare(rBad.Context(), rBad, inBad); err == nil {
		t.Fatal("expected corrupt discount record to fail closed")
	} else {
		var se *execution.StatusError
		if !errors.As(err, &se) || se.Status != 503 || se.Code != "QUOTA_DISCOUNTS_UNAVAILABLE" {
			t.Fatalf("expected 503 QUOTA_DISCOUNTS_UNAVAILABLE, got %v", err)
		}
	}
}

func TestQuotaHostDiscountsSelfServiceTopUpURLAnd429NonDisclosure(t *testing.T) {
	tenantStore := resources.NewMemoryStore()
	tenantSpec, err := json.Marshal(tenants.Spec{
		ID:                  "tenant",
		DisplayName:         "Tenant One",
		Status:              "active",
		IsolationTier:       "shared",
		SelfServiceTopUpURL: "https://portal.example.com/budgets?view=me",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenantStore.Put(context.Background(), resources.Record{
		TenantID: tenants.PlatformNamespace,
		Kind:     tenants.Kind,
		ID:       "tenant",
		Spec:     tenantSpec,
	}, 0); err != nil {
		t.Fatal(err)
	}

	directBudget := reqBudget("direct-leaf", "", "Direct Leaf", "1", "engineering")
	fDirect := budgetHostNew(t, directBudget)
	fDirect.host.SetSelfServiceTopUpURL(tenantStore, "https://default.example.com/topup")

	gotDirect := fDirect.host.ResolveSelfServiceTopUpURL(context.Background(), "tenant", "team")
	parsed, err := url.Parse(gotDirect)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("view") != "me" || parsed.Query().Get("request_topup") != "1" || parsed.Query().Get("budget_id") != "team" {
		t.Fatalf("unexpected direct top-up URL: %q", gotDirect)
	}
	if gotFallback := fDirect.host.ResolveSelfServiceTopUpURL(context.Background(), "other-tenant", ""); gotFallback != "https://default.example.com/topup" {
		t.Fatalf("unexpected fallback top-up URL: %q", gotFallback)
	}

	// Unsafe URL on tenant record must be suppressed.
	if _, err := tenantStore.Put(context.Background(), resources.Record{
		TenantID: tenants.PlatformNamespace,
		Kind:     tenants.Kind,
		ID:       "unsafe-tenant",
		Spec:     []byte(`{"id":"unsafe-tenant","self_service_topup_url":"javascript:alert(1)"}`),
	}, 0); err != nil {
		t.Fatal(err)
	}
	if gotUnsafe := fDirect.host.ResolveSelfServiceTopUpURL(context.Background(), "unsafe-tenant", "b1"); gotUnsafe != "" {
		t.Fatalf("unsafe top-up URL leaked: %q", gotUnsafe)
	}

	// Direct exhaustion: consume direct-leaf limit=1 -> second call denied at direct budget.
	if _, err := fDirect.call(t, "alice", "engineering", "d-1", ""); err != nil {
		t.Fatal(err)
	}
	_, err = fDirect.call(t, "alice", "engineering", "d-2", "")
	var seDirect *execution.StatusError
	if !errors.As(err, &seDirect) || seDirect.Status != 429 {
		t.Fatalf("expected 429 on direct budget exhaustion, got %v", err)
	}
	if seDirect.Headers["X-Aiplex-Budget-ID"] != "direct-leaf" {
		t.Fatalf("expected X-Aiplex-Budget-ID=direct-leaf, got %v", seDirect.Headers)
	}
	if !strings.Contains(seDirect.Headers["X-Aiplex-Top-Up-URL"], "budget_id=direct-leaf") ||
		!strings.Contains(seDirect.Headers["Link"], `rel="quota-topup"`) ||
		!strings.Contains(seDirect.Message, "request a top-up at ") {
		t.Fatalf("missing deep-link headers/message on direct 429: headers=%v msg=%q", seDirect.Headers, seDirect.Message)
	}

	// Indirect parent exhaustion: org limit=1 exhausted by sibling, then alice draws through team-child -> !match.Direct!
	orgParent := reqBudget("org", "", "Org Pool", "1")
	teamEng := reqBudget("team-eng", "org", "Team Eng", "5", "engineering")
	teamChild := budgets.Budget{
		ID:          "team-child",
		Parent:      "org",
		DisplayName: "Team Child",
		Limit:       budgets.Limit{Unit: budgets.UnitRequests, Amount: "5"},
		Window:      budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		Members:     budgets.Members{Groups: []quotaplex.GroupRef{budgetTestGroup("sales")}},
	}
	fIndirect := budgetHostNew(t, orgParent, teamEng, teamChild)
	fIndirect.host.SetSelfServiceTopUpURL(tenantStore, "https://default.example.com/topup")
	if _, err := fIndirect.call(t, "bob", "engineering", "ind-1", ""); err != nil {
		t.Fatal(err)
	}
	_, err = fIndirect.call(t, "alice", "sales", "ind-2", "")
	var seIndirect *execution.StatusError
	if !errors.As(err, &seIndirect) || seIndirect.Status != 429 {
		t.Fatalf("expected 429 on indirect parent exhaustion, got %v", err)
	}
	if _, leaked := seIndirect.Headers["X-Aiplex-Budget-ID"]; leaked {
		t.Fatalf("indirect 429 leaked hidden ancestor budget ID header: %v", seIndirect.Headers)
	}
	if seIndirect.Headers["X-Aiplex-Reservation"] != "" || seIndirect.Headers["X-Aiplex-Remaining"] != "" || strings.Contains(seIndirect.Message, "remaining") {
		t.Fatalf("indirect 429 leaked hidden ancestor amounts: %+v", seIndirect)
	}
	topUpHeader := seIndirect.Headers["X-Aiplex-Top-Up-URL"]
	if topUpHeader == "" || strings.Contains(topUpHeader, "budget_id") || strings.Contains(topUpHeader, "org") {
		t.Fatalf("indirect 429 top-up URL must omit ancestor budget ID, got %q", topUpHeader)
	}
	if !strings.Contains(seIndirect.Headers["Link"], `rel="quota-topup"`) {
		t.Fatalf("indirect 429 missing Link header: %v", seIndirect.Headers)
	}
	if strings.Contains(seIndirect.Message, "Org Pool") || strings.Contains(seIndirect.Message, "(org)") {
		t.Fatalf("indirect 429 message leaked hidden ancestor name: %q", seIndirect.Message)
	}
}
