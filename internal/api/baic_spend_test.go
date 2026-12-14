package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestBAICSpendPolicy(t *testing.T) {
	for _, p := range []BAICSpendPolicy{{}, {Mode: "unknown"}, {Mode: "budgeted"}, {Mode: "budgeted", BudgetID: "cap", FallbackBudgetID: "cap"}, {Mode: "included_only", BudgetID: "cap"}, {Mode: "blocked", FallbackBudgetID: "paid"}} {
		if p.validate() == nil {
			t.Errorf("accepted %+v", p)
		}
	}
	m := BAICSpendPolicy{Mode: "included_only"}
	target := quotaplex.Target{Provider: modelapi.ProviderBusinessAICode, Operation: modelapi.BusinessAICodeStreamGenerateOperation}
	for _, tier := range []string{"", modelapi.BillingTierUnknown, modelapi.BillingTierPayGo, modelapi.BillingTierIncludedPool} {
		if (m.enforce(target, tier, nil) == nil) != (tier == modelapi.BillingTierIncludedPool) {
			t.Errorf("unexpected decision for %q", tier)
		}
	}
	p := BAICSpendPolicy{Mode: "budgeted", BudgetID: "cap"}
	good := quotaplex.BudgetDraw{ID: "cap", Unit: "cost", Currency: "USD", MeteringBasis: "gross"}
	for _, mutate := range []func(*quotaplex.BudgetDraw){
		func(d *quotaplex.BudgetDraw) { d.ID = "other" },
		func(d *quotaplex.BudgetDraw) { d.Unit = "requests" },
		func(d *quotaplex.BudgetDraw) { d.MeteringBasis = "net" },
		func(d *quotaplex.BudgetDraw) { d.OnUnknownCost = "allow_and_flag" },
		func(d *quotaplex.BudgetDraw) { d.ScopeKey = "somebody" },
		func(d *quotaplex.BudgetDraw) { d.Currency = "EUR" },
	} {
		d := good
		mutate(&d)
		if p.enforce(target, "", []quotaplex.BudgetDraw{d}) == nil {
			t.Errorf("accepted %+v", d)
		}
	}
	target.Operation = modelapi.BusinessAICodeGetQuotaStatusOperation
	if p.enforce(target, "", nil) != nil {
		t.Fatal("control failed")
	}
}

func TestBAICSpendPolicyPinnedToHost(t *testing.T) {
	cfg := quotaHostTestConfig(apQuotaNow)
	store := quotaplex.NewMemoryStore()
	open := func() (*QuotaHost, error) {
		return NewQuotaHost(context.Background(), cfg, store, func() time.Time { return apQuotaNow }, nil, nil)
	}
	cfg.Tenants[0].BusinessAICode = &BAICSpendPolicy{Mode: "included_only"}
	h, err := open()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tenants[0].BusinessAICode.Mode = "blocked"
	if h.tenants["tenant"].baic.Mode != "included_only" {
		t.Fatal("operator input mutation changed active spend policy")
	}
	if _, err := open(); err == nil {
		t.Fatal("same revision accepted different spend policy")
	}
}

func baicEgressFixture(t *testing.T, p BAICSpendPolicy, price int64) *egressAPIFixture {
	t.Helper()
	return baicEgressClockFixture(t, p, price, func() time.Time { return apQuotaNow })
}

func baicEgressClockFixture(t *testing.T, p BAICSpendPolicy, price int64, clock func() time.Time) *egressAPIFixture {
	t.Helper()
	f := newEgressAPIFixture(t, false)
	cfg := quotaHostTestConfig(apQuotaNow)
	cfg.Tenants[0].BusinessAICode = &p
	policy := &cfg.Tenants[0].Policy
	policy.Concurrency[0].Limit = 100
	policy.Meters["usd"] = quotaplex.Meter{ID: "usd", Unit: "money", Currency: "USD", Scale: 6}
	if price >= 0 {
		policy.PriceBooks = []quotaplex.PriceBook{{ID: "baic", Revision: 1, Match: quotaplex.Match{Provider: modelapi.ProviderBusinessAICode}, Prices: []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Numerator: price, Denominator: 1}}}}
	}
	h, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = h
	f.h.AttachBudgets()
	f.as(quotaHostTestIdentity(t, apQuotaNow, nil), apAllScopes...)
	f.put(BudgetKind, "paid", budgets.Budget{ID: "paid", Limit: budgets.Limit{Unit: "cost", Currency: "USD", Amount: "0.01"}, MeteringBasis: "gross", Window: budgets.Window{Kind: "calendar", Unit: "month", TimeZone: "UTC"}, Members: budgets.Members{Principals: []string{f.identity.PrincipalID}, Providers: []string{modelapi.ProviderBusinessAICode}}})
	f.h.budgetCache().Invalidate("tenant")
	return f
}

const baicBody = `{"proxy_id":"edge","destination_host":"businessaicode.googleapis.com","destination_path":"/v1beta/projects/acme/locations/global:generateContent","method":"POST","wire_format":"businessaicode","body":{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hello"}]}]}}`

func baicEvaluate(t *testing.T, f *egressAPIFixture, body string) egresscallout.EvaluateResponse {
	t.Helper()
	w := f.call(http.MethodPost, "/api/v1/egress/evaluate", body)
	var out egresscallout.EvaluateResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("evaluate %d %s", w.Code, w.Body.String())
	}
	return out
}

func TestBAICSpendEgress(t *testing.T) {
	p := BAICSpendPolicy{Mode: "budgeted", BudgetID: "paid"}
	for _, tc := range []struct {
		name   string
		policy BAICSpendPolicy
		price  int64
		code   string
	}{
		{"missing budget", BAICSpendPolicy{Mode: "budgeted", BudgetID: "missing"}, 10000, "BAIC_BUDGET_REQUIRED"},
		{"blocked", BAICSpendPolicy{Mode: "blocked"}, 10000, "BAIC_BLOCKED"},
		{"no entitlement", BAICSpendPolicy{Mode: "included_only"}, 10000, "BAIC_INCLUDED_ONLY"},
		{"unpriced", p, -1, "QUOTA_BUDGET_COST_UNKNOWN"},
		{"zero price", p, 0, "QUOTA_BUDGET_COST_UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := baicEgressFixture(t, tc.policy, tc.price)
			out := baicEvaluate(t, f, baicBody)
			if out.Decision != "deny" || out.Code != tc.code || out.ReservationID != "" {
				t.Fatalf("unexpected %+v", out)
			}
		})
	}
	for _, tc := range []struct {
		name, settle string
		reusable     bool
	}{
		{"success", `"http_status":200,"observed_usage":{"total_tokens":10}`, false},
		{"unknown", `"http_status":200,"aborted":true`, false},
		{"provider refusal", `"http_status":429`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := baicEgressFixture(t, p, 10000)
			out := baicEvaluate(t, f, baicBody)
			if out.Decision != "allow" || out.ReservationID == "" {
				t.Fatalf("first %+v", out)
			}
			if second := baicEvaluate(t, f, baicBody); second.Code != "QUOTA_BUDGET_EXHAUSTED" {
				t.Fatalf("hold missed %+v", second)
			}
			w := f.call(http.MethodPost, "/api/v1/egress/settle", fmt.Sprintf(`{"reservation_id":%q,%s}`, out.ReservationID, tc.settle))
			if w.Code != 200 {
				t.Fatalf("settle %d %s", w.Code, w.Body.String())
			}
			next := baicEvaluate(t, f, baicBody)
			if (next.Decision == "allow") != tc.reusable || (!tc.reusable && next.Code != "QUOTA_BUDGET_EXHAUSTED") {
				t.Fatalf("after settlement %+v", next)
			}
			if records := f.records(); len(records) != 1 || records[0].BillingTier != "unknown" {
				t.Fatalf("unattributed usage became included: %+v", records)
			}
		})
	}
}

func TestBAICSpendNativeCannotProveIncluded(t *testing.T) {
	f := baicEgressFixture(t, BAICSpendPolicy{Mode: "included_only"}, 10000)
	ops, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	f.put("model-surface", "included", ModelConnection{IdentityRef: "host", Surface: modelapi.Surface{
		ID: "included", Protocol: modelapi.ProtocolBusinessAICode, Origin: "https://businessaicode.googleapis.com",
		APIVersion: "v1beta", Project: "acme", Location: "global", Models: []string{"gemini-2.5-pro"}, Operations: ops,
		BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier", BillingMode: modelapi.BusinessAICodeBillingModeIncludedPool},
	}})
	f.put(AccessPointKind, "included", AccessPoint{ID: "included", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{{Name: "gemini-2.5-pro", SurfaceRef: "included", NativeModel: "gemini-2.5-pro"}}})
	f.access = &models.ResolvedAccess{Identity: *f.identity, Roles: []models.IAMRole{models.RoleAdmin}, Scopes: []string{"llm:surface:*", "llm:model:*"}}
	out := baicEvaluate(t, f, strings.Replace(baicBody, `"proxy_id"`, `"access_point_id":"included","proxy_id"`, 1))
	if out.Decision != "deny" || out.Code != "BAIC_INCLUDED_ONLY" || out.ReservationID != "" {
		t.Fatalf("native included-only %+v", out)
	}
}

func TestBAICSpendRecoveryKeepsDispatchHold(t *testing.T) {
	now := apQuotaNow
	f := baicEgressClockFixture(t, BAICSpendPolicy{Mode: "budgeted", BudgetID: "paid"}, 10000, func() time.Time { return now })
	out := baicEvaluate(t, f, baicBody)
	if out.Decision != "allow" {
		t.Fatalf("evaluate %+v", out)
	}
	records := quotaHostTestAttempts(t, f.h.Quota.store)
	if len(records) != 1 {
		t.Fatalf("got %d attempts", len(records))
	}
	engine := f.h.Quota.tenants["tenant"].engine
	ctx := context.Background()
	info, err := engine.GetAttempt(ctx, "tenant", records[0].ID)
	if err != nil || info.Decision.State != "dispatching" || info.Claim.Fence == 0 {
		t.Fatalf("claim %q %v", info.Decision.State, err)
	}
	rec, err := quotaplex.NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Retry recovery immediately, after expiry and twice at the same instant.
	for _, elapsed := range []time.Duration{0, time.Minute, 10 * time.Minute, 10 * time.Minute} {
		now = apQuotaNow.Add(elapsed)
		if _, err := rec.RecoverAttempts(ctx, quotaplex.RecoveryPage{TenantID: "tenant", Limit: 10}); err != nil {
			t.Fatal(err)
		}
		after, err := engine.GetAttempt(ctx, "tenant", records[0].ID)
		if err != nil || (after.Decision.State != "dispatching" && after.Decision.State != "unknown") || after.Claim.Fence != info.Claim.Fence {
			t.Fatalf("after %v recovered to %q %v", elapsed, after.Decision.State, err)
		}
	}
	w := f.call(http.MethodPost, "/api/v1/egress/settle", fmt.Sprintf(`{"reservation_id":%q,"http_status":200,"observed_usage":{"total_tokens":10}}`, out.ReservationID))
	if w.Code != 200 {
		t.Fatalf("late settle %d %s", w.Code, w.Body.String())
	}
}

type unavailableBAICBackend struct {
	egresscallout.ReservationBackend
}

func (unavailableBAICBackend) Put(context.Context, egresscallout.Reservation) (egresscallout.Reservation, error) {
	return egresscallout.Reservation{}, fmt.Errorf("reservation store offline")
}

func TestBAICSpendRefundOnlyBeforeForward(t *testing.T) {
	f := baicEgressFixture(t, BAICSpendPolicy{Mode: "budgeted", BudgetID: "paid"}, 10000)
	healthy := f.eh.Engine
	f.eh.Engine = egresscallout.NewEngineWithBackend(unavailableBAICBackend{}, f.eh.engineOptions())
	w := f.call(http.MethodPost, "/api/v1/egress/evaluate", baicBody)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "RESERVATION_UNAVAILABLE") {
		t.Fatalf("failed reservation %d %s", w.Code, w.Body.String())
	}
	f.eh.Engine = healthy
	if out := baicEvaluate(t, f, baicBody); out.Decision != "allow" {
		t.Fatalf("unsent request stranded budget: %+v", out)
	}
}
