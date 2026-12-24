package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestEgressCalloutTopUpURLPropagationAndNonDisclosure(t *testing.T) {
	f := newEgressAPIFixture(t, true)
	now := apQuotaNow
	f.h.clock = func() time.Time { return now }
	f.h.Quota.clock = func() time.Time { return now }
	f.h.Quota.SetSelfServiceTopUpURL(f.h.Store, "https://portal.example.com/me/budgets")

	f.identity = makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)

	// Direct budget with limit=1 request/day.
	putBudgetRecord(t, f.h.Store, "tenant", budgets.Budget{
		ID:          "eng-egress-direct",
		DisplayName: "Eng Egress",
		Limit:       budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:      budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		Members:     budgets.Members{Groups: []quotaplex.GroupRef{budgetTestGroup("engineering")}},
	})
	f.h.budgetCache().Invalidate("tenant")

	evalBody := `{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`

	// 1st call admitted.
	w1 := f.call(http.MethodPost, "/api/v1/egress/evaluate", evalBody)
	if w1.Code != http.StatusOK {
		t.Fatalf("first evaluate = %d %s", w1.Code, w1.Body.String())
	}
	var resp1 egresscallout.EvaluateResponse
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Decision != egresscallout.DecisionAllow {
		t.Fatalf("expected allow on 1st call, got %+v", resp1)
	}

	// 2nd call denied on direct budget -> SelfServiceTopUpURL includes budget_id=eng-egress-direct.
	w2 := f.call(http.MethodPost, "/api/v1/egress/evaluate", evalBody)
	if w2.Code != http.StatusOK {
		t.Fatalf("second evaluate = %d %s", w2.Code, w2.Body.String())
	}
	var resp2 egresscallout.EvaluateResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.Decision != egresscallout.DecisionDeny || !strings.Contains(resp2.SelfServiceTopUpURL, "budget_id=eng-egress-direct") {
		t.Fatalf("expected SelfServiceTopUpURL with budget_id on direct denial, got %+v", resp2)
	}
	if !strings.Contains(w2.Header().Get("X-Aiplex-Top-Up-URL"), "budget_id=eng-egress-direct") ||
		!strings.Contains(w2.Header().Get("Link"), `rel="quota-topup"`) {
		t.Fatalf("missing top-up HTTP headers on /egress/evaluate: %+v", w2.Header())
	}

	// 3. Indirect hidden parent exhaustion -> SelfServiceTopUpURL MUST NOT leak hidden parent budget_id!
	f2 := newEgressAPIFixture(t, true)
	f2.h.clock = func() time.Time { return now }
	f2.h.Quota.clock = func() time.Time { return now }
	f2.h.Quota.SetSelfServiceTopUpURL(f2.h.Store, "https://portal.example.com/me/budgets")
	f2.identity = makeVerifiedWIFIdentity(t, "bob", "bob@example.com", []string{"sales"}, true, now)
	putBudgetRecord(t, f2.h.Store, "tenant", budgets.Budget{
		ID:          "secret-org-cap",
		DisplayName: "Secret Org Cap",
		Limit:       budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:      budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
	})
	putBudgetRecord(t, f2.h.Store, "tenant", budgets.Budget{
		ID:          "sales-child",
		DisplayName: "Sales Child",
		Parent:      "secret-org-cap",
		Limit:       budgets.Limit{Unit: budgets.UnitRequests, Amount: "10"},
		Window:      budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		Members:     budgets.Members{Groups: []quotaplex.GroupRef{budgetTestGroup("sales")}},
	})
	f2.h.budgetCache().Invalidate("tenant")
	w3 := f2.call(http.MethodPost, "/api/v1/egress/evaluate", evalBody)
	if w3.Code != http.StatusOK {
		t.Fatalf("child first evaluate = %d %s", w3.Code, w3.Body.String())
	}
	w4 := f2.call(http.MethodPost, "/api/v1/egress/evaluate", evalBody)
	if w4.Code != http.StatusOK {
		t.Fatalf("child second evaluate = %d %s", w4.Code, w4.Body.String())
	}
	var resp4 egresscallout.EvaluateResponse
	if err := json.Unmarshal(w4.Body.Bytes(), &resp4); err != nil {
		t.Fatal(err)
	}
	if resp4.Decision != egresscallout.DecisionDeny ||
		resp4.SelfServiceTopUpURL != "https://portal.example.com/me/budgets" ||
		strings.Contains(resp4.SelfServiceTopUpURL, "secret-org-cap") ||
		strings.Contains(resp4.SelfServiceTopUpURL, "budget_id=") ||
		w4.Header().Get("X-Aiplex-Budget-ID") != "" {
		t.Fatalf("indirect parent denial leaked hidden parent id or dropped base URL: hdrs=%+v resp=%+v", w4.Header(), resp4)
	}
}

// A budget that refuses a proxied call alerts like one that refuses a managed
// call, and so does the last settlement that fills it.
func TestEgressBudgetAlerts(t *testing.T) {
	f := newEgressAPIFixture(t, true)
	sink := &meTestAlertSink{}
	f.h.Quota.alertSink = sink
	now := apQuotaNow
	f.h.clock = func() time.Time { return now }
	f.h.Quota.clock = func() time.Time { return now }
	f.identity = makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	putBudgetRecord(t, f.h.Store, "tenant", budgets.Budget{
		ID:         "eng-egress",
		Limit:      budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:     budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		Members:    budgets.Members{Groups: []quotaplex.GroupRef{budgetTestGroup("engineering")}},
		Thresholds: []int{100},
	})
	f.h.budgetCache().Invalidate("tenant")

	const body = `{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`
	evaluate := func() (resp egresscallout.EvaluateResponse) {
		w := f.call(http.MethodPost, "/api/v1/egress/evaluate", body)
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}
	first := evaluate()
	if first.Decision != egresscallout.DecisionAllow {
		t.Fatalf("%+v", first)
	}
	f.call(http.MethodPost, "/api/v1/egress/settle", `{"reservation_id":"`+first.ReservationID+`","http_status":200,"observed_usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	if second := evaluate(); second.Decision != egresscallout.DecisionDeny {
		t.Fatalf("%+v", second)
	}
	var got []string
	for _, ev := range sink.Events() {
		got = append(got, ev.Type+" "+ev.BudgetID)
	}
	if want := []string{"budget.threshold.100 eng-egress", "budget.exhausted eng-egress"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestEgressCalloutRecordLedgerFinOpsDimensionsAndContractDiscounts(t *testing.T) {
	f := newEgressAPIFixture(t, true)
	now := apQuotaNow
	f.h.clock = func() time.Time { return now }
	f.h.Quota.clock = func() time.Time { return now }

	discountStore := resources.NewMemoryStore()
	f.h.Quota.SetContractDiscountsStore(discountStore)

	priceSpec, err := json.Marshal(usageledger.Price{
		ID:       "price-claude",
		ModelID:  "claude-sonnet-4-5",
		Provider: modelapi.ProviderAnthropic,
		Currency: "USD",
		Scale:    6,
		Meters: map[string]usageledger.Rational{
			usageledger.MeterInput:  {Numerator: 3, Denominator: 1},
			usageledger.MeterOutput: {Numerator: 15, Denominator: 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.Store.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     usageledger.PriceKind,
		ID:       "price-claude",
		Spec:     priceSpec,
	}, 0); err != nil {
		t.Fatal(err)
	}

	putContractDiscountRecord(t, discountStore, "tenant", pricecatalog.ContractDiscount{
		ID:            "ea-anthropic-25",
		Provider:      modelapi.ProviderAnthropic,
		ModelPrefix:   "claude-sonnet-",
		EffectiveFrom: now.Add(-time.Hour),
		DiscountPct:   "25",
	})

	// 1. Workforce human user calling Anthropic (3P PAYG, inner_loop, human) WITH spoofed headers ignored!
	f.identity = makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	evalReq := httptest.NewRequest(http.MethodPost, "/api/v1/egress/evaluate", strings.NewReader(
		`{"proxy_id":"swp-1","destination_host":"api.anthropic.com","destination_path":"/v1/messages","method":"POST","wire_format":"anthropic","body":{"model":"claude-sonnet-4-5","max_tokens":200,"messages":[{"role":"user","content":"hello"}]}}`,
	))
	evalReq.Header.Set("X-Billing-Tier", "included_pool")
	evalReq.Header.Set("X-Workflow-Loop", "outer_loop")
	evalReq.Header.Set("X-Actor-Origin", "agent")
	wEval := httptest.NewRecorder()
	f.api.ServeHTTP(wEval, evalReq)
	if wEval.Code != http.StatusOK {
		t.Fatalf("anthropic evaluate = %d %s", wEval.Code, wEval.Body.String())
	}
	var evResp egresscallout.EvaluateResponse
	if err := json.Unmarshal(wEval.Body.Bytes(), &evResp); err != nil {
		t.Fatal(err)
	}
	if evResp.Decision != egresscallout.DecisionAllow || evResp.ReservationID == "" {
		t.Fatalf("expected allow reservation, got %+v", evResp)
	}

	settleBody := `{"reservation_id":"` + evResp.ReservationID + `","http_status":200,"latency_ms":42,"observed_usage":{"input_tokens":1000,"output_tokens":200}}`
	wSettle := f.call(http.MethodPost, "/api/v1/egress/settle", settleBody)
	if wSettle.Code != http.StatusOK {
		t.Fatalf("anthropic settle = %d %s", wSettle.Code, wSettle.Body.String())
	}

	recs := f.records()
	if len(recs) != 1 {
		t.Fatalf("expected 1 ledger record, got %d", len(recs))
	}
	rec := recs[0]
	if rec.BillingTier != usageledger.BillingTier3PPAYG ||
		rec.WorkflowLoop != usageledger.WorkflowLoopInner ||
		rec.ActorOrigin != usageledger.ActorOriginHuman {
		t.Fatalf("unexpected FinOps dimensions (spoofed headers must be ignored): tier=%q loop=%q origin=%q",
			rec.BillingTier, rec.WorkflowLoop, rec.ActorOrigin)
	}
	// Gross = 1000*3 + 200*15 = 6000 micro-USD = 0.006000 USD; 25% discount -> Net = 4500 micro-USD = 0.004500 USD.
	if rec.GrossCostUSD != "0.006000" || rec.NetCostUSD != "0.004500" ||
		rec.DiscountID != "ea-anthropic-25" || rec.DiscountPct != "25" ||
		rec.Cost.Amount != "4500" || rec.Cost.Basis != usageledger.BasisEstimated {
		t.Fatalf("unexpected discounted ledger cost: gross=%q net=%q id=%q pct=%q cost=%+v",
			rec.GrossCostUSD, rec.NetCostUSD, rec.DiscountID, rec.DiscountPct, rec.Cost)
	}

	// 2a. Non-workforce workload/agent calling unconfigured BusinessAICode (no surface) -> unknown billing_tier, outer_loop, agent!
	f.identity = makeVerifiedWIFIdentity(t, "ci-bot", "ci-bot@example.com", []string{"ci"}, false, now)
	wEval2 := f.call(http.MethodPost, "/api/v1/egress/evaluate",
		`{"proxy_id":"swp-1","destination_host":"businessaicode.googleapis.com","destination_path":"/v1beta/projects/p1/locations/global:generateContent","method":"POST","wire_format":"businessaicode","body":{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}}`)
	if wEval2.Code != http.StatusOK {
		t.Fatalf("baic evaluate = %d %s", wEval2.Code, wEval2.Body.String())
	}
	var evResp2 egresscallout.EvaluateResponse
	if err := json.Unmarshal(wEval2.Body.Bytes(), &evResp2); err != nil {
		t.Fatal(err)
	}
	if evResp2.Decision != egresscallout.DecisionAllow || evResp2.ReservationID == "" {
		t.Fatalf("expected BAIC allow reservation, got %+v", evResp2)
	}
	wSettle2 := f.call(http.MethodPost, "/api/v1/egress/settle",
		`{"reservation_id":"`+evResp2.ReservationID+`","http_status":200,"latency_ms":15,"observed_usage":{"input_tokens":100,"output_tokens":50}}`)
	if wSettle2.Code != http.StatusOK {
		t.Fatalf("baic settle = %d %s", wSettle2.Code, wSettle2.Body.String())
	}
	recs = f.records()
	if len(recs) != 2 {
		t.Fatalf("expected 2 ledger records, got %d", len(recs))
	}
	var rec2 *usageledger.Record
	for i := range recs {
		if recs[i].ModelID == "gemini-2.5-pro" {
			rec2 = &recs[i]
			break
		}
	}
	if rec2 == nil {
		t.Fatalf("missing gemini-2.5-pro BAIC ledger record in %+v", recs)
	}
	if rec2.BillingTier != usageledger.BillingTierUnknown ||
		rec2.WorkflowLoop != usageledger.WorkflowLoopOuter ||
		rec2.ActorOrigin != usageledger.ActorOriginAgent {
		t.Fatalf("unexpected unconfigured BAIC workload FinOps dimensions: tier=%q loop=%q origin=%q",
			rec2.BillingTier, rec2.WorkflowLoop, rec2.ActorOrigin)
	}

	// 2b. Non-workforce workload/agent calling a configured non-overage included_pool BAIC surface -> included_pool, outer_loop, agent!
	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	f.put("model-surface", "baic-included", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "baic-included",
			Protocol:   modelapi.ProtocolBusinessAICode,
			Origin:     "https://businessaicode.googleapis.com",
			APIVersion: "v1beta",
			Project:    "p1",
			Location:   "global",
			Models:     []string{"gemini-2.5-pro"},
			Operations: baicOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{
				UserTier:     "gcp-ge-plus-tier",
				AllowOverage: false,
				BillingMode:  modelapi.BusinessAICodeBillingModeIncludedPool,
			},
		},
		IdentityRef: "host",
	})
	f.put(AccessPointKind, "ap-baic-included", AccessPoint{
		ID:          "ap-baic-included",
		CallerKinds: []string{CallerAgent, CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-included", NativeModel: "gemini-2.5-pro"},
		},
	})
	savedAccess := f.access
	f.as(f.identity, "llm:surface:*", "llm:model:*")
	wEval2b := f.call(http.MethodPost, "/api/v1/egress/evaluate",
		`{"proxy_id":"swp-1","access_point_id":"ap-baic-included","destination_host":"businessaicode.googleapis.com","destination_path":"/v1beta/projects/p1/locations/global:generateContent","method":"POST","wire_format":"businessaicode","body":{"aicode":{"experience":"gemini-2.5-pro"},"contents":[{"parts":[{"text":"hi"}]}]}}`)
	f.access = savedAccess
	if wEval2b.Code != http.StatusOK {
		t.Fatalf("configured baic evaluate = %d %s", wEval2b.Code, wEval2b.Body.String())
	}
	var evResp2b egresscallout.EvaluateResponse
	if err := json.Unmarshal(wEval2b.Body.Bytes(), &evResp2b); err != nil {
		t.Fatal(err)
	}
	if evResp2b.Decision != egresscallout.DecisionAllow || evResp2b.ReservationID == "" {
		t.Fatalf("expected configured BAIC allow reservation, got %+v", evResp2b)
	}
	wSettle2b := f.call(http.MethodPost, "/api/v1/egress/settle",
		`{"reservation_id":"`+evResp2b.ReservationID+`","http_status":200,"latency_ms":15,"observed_usage":{"input_tokens":100,"output_tokens":50}}`)
	if wSettle2b.Code != http.StatusOK {
		t.Fatalf("configured baic settle = %d %s", wSettle2b.Code, wSettle2b.Body.String())
	}
	recs = f.records()
	if len(recs) != 3 {
		t.Fatalf("expected 3 ledger records, got %d", len(recs))
	}
	var rec2b *usageledger.Record
	for i := range recs {
		if recs[i].AccessPointID == "ap-baic-included" {
			rec2b = &recs[i]
			break
		}
	}
	if rec2b == nil {
		t.Fatalf("missing ap-baic-included ledger record in %+v", recs)
	}
	if rec2b.BillingTier != usageledger.BillingTierIncludedPool ||
		rec2b.WorkflowLoop != usageledger.WorkflowLoopOuter ||
		rec2b.ActorOrigin != usageledger.ActorOriginAgent {
		t.Fatalf("unexpected configured BAIC workload FinOps dimensions: tier=%q loop=%q origin=%q",
			rec2b.BillingTier, rec2b.WorkflowLoop, rec2b.ActorOrigin)
	}

	// 3. Ambiguous tying contract discounts MUST fail closed on ledger cost (BasisUnknown, empty gross/net).
	putContractDiscountRecord(t, discountStore, "tenant", pricecatalog.ContractDiscount{
		ID:            "ea-anthropic-25-tie",
		Provider:      modelapi.ProviderAnthropic,
		ModelPrefix:   "claude-sonnet-",
		EffectiveFrom: now.Add(-time.Hour),
		DiscountPct:   "30",
	})
	f.h.Quota.InvalidateContractDiscounts("tenant")
	// Settle against an already-admitted reservation (or verify resolve fails closed on evaluate too):
	f.identity = makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	// Evaluate with ambiguous discount fails closed in quota admission with 409/deny.
	wTieEval := f.call(http.MethodPost, "/api/v1/egress/evaluate",
		`{"proxy_id":"swp-1","destination_host":"api.anthropic.com","destination_path":"/v1/messages","method":"POST","wire_format":"anthropic","body":{"model":"claude-sonnet-4-5","max_tokens":200,"messages":[{"role":"user","content":"tie"}]}}`)
	if wTieEval.Code != http.StatusOK {
		t.Fatalf("tie evaluate HTTP = %d %s", wTieEval.Code, wTieEval.Body.String())
	}
	var tieResp egresscallout.EvaluateResponse
	if err := json.Unmarshal(wTieEval.Body.Bytes(), &tieResp); err != nil {
		t.Fatal(err)
	}
	if tieResp.Decision != egresscallout.DecisionDeny || tieResp.Code != "QUOTA_DISCOUNT_AMBIGUOUS" {
		t.Fatalf("expected fail-closed QUOTA_DISCOUNT_AMBIGUOUS on evaluate, got %+v", tieResp)
	}
}

func TestEgressCalloutContractDiscountWithoutQuotaHost(t *testing.T) {
	f := newEgressAPIFixture(t, false)
	if f.h.Quota != nil {
		t.Fatalf("expected nil QuotaHost when withQuota=false")
	}
	now := apQuotaNow
	f.h.clock = func() time.Time { return now }

	memStore, ok := f.h.Store.(*resources.MemoryStore)
	if !ok {
		t.Fatalf("expected *resources.MemoryStore")
	}
	priceSpec, err := json.Marshal(usageledger.Price{
		ID:       "price-claude-noquota",
		ModelID:  "claude-sonnet-4-5",
		Provider: modelapi.ProviderAnthropic,
		Currency: "USD",
		Scale:    6,
		Meters: map[string]usageledger.Rational{
			usageledger.MeterInput:  {Numerator: 3, Denominator: 1},
			usageledger.MeterOutput: {Numerator: 15, Denominator: 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.Store.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     usageledger.PriceKind,
		ID:       "price-claude-noquota",
		Spec:     priceSpec,
	}, 0); err != nil {
		t.Fatal(err)
	}
	putContractDiscountRecord(t, memStore, "tenant", pricecatalog.ContractDiscount{
		ID:            "ea-noquota-20",
		Provider:      modelapi.ProviderAnthropic,
		ModelPrefix:   "claude-sonnet-",
		EffectiveFrom: now.Add(-time.Hour),
		DiscountPct:   "20",
	})

	f.identity = makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	wEval := f.call(http.MethodPost, "/api/v1/egress/evaluate",
		`{"proxy_id":"swp-1","destination_host":"api.anthropic.com","destination_path":"/v1/messages","method":"POST","wire_format":"anthropic","body":{"model":"claude-sonnet-4-5","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}}`)
	if wEval.Code != http.StatusOK {
		t.Fatalf("evaluate = %d %s", wEval.Code, wEval.Body.String())
	}
	var evResp egresscallout.EvaluateResponse
	if err := json.Unmarshal(wEval.Body.Bytes(), &evResp); err != nil {
		t.Fatal(err)
	}
	wSettle := f.call(http.MethodPost, "/api/v1/egress/settle",
		`{"reservation_id":"`+evResp.ReservationID+`","http_status":200,"latency_ms":25,"observed_usage":{"input_tokens":1000,"output_tokens":200}}`)
	if wSettle.Code != http.StatusOK {
		t.Fatalf("settle = %d %s", wSettle.Code, wSettle.Body.String())
	}
	recs := f.records()
	if len(recs) != 1 {
		t.Fatalf("expected 1 ledger record, got %d", len(recs))
	}
	rec := recs[0]
	// Gross = 6000 micro-USD (0.006000 USD), 20% off -> Net = 4800 micro-USD (0.004800 USD).
	if rec.GrossCostUSD != "0.006000" || rec.NetCostUSD != "0.004800" ||
		rec.DiscountID != "ea-noquota-20" || rec.DiscountPct != "20" || rec.Cost.Amount != "4800" {
		t.Fatalf("contract discount without QuotaHost not applied: gross=%q net=%q id=%q pct=%q cost=%+v",
			rec.GrossCostUSD, rec.NetCostUSD, rec.DiscountID, rec.DiscountPct, rec.Cost)
	}

	// Competing equal-priority discount without QuotaHost MUST fail closed on settle.
	wEval2 := f.call(http.MethodPost, "/api/v1/egress/evaluate",
		`{"proxy_id":"swp-1","destination_host":"api.anthropic.com","destination_path":"/v1/messages","method":"POST","wire_format":"anthropic","body":{"model":"claude-sonnet-4-5","max_tokens":100,"messages":[{"role":"user","content":"tie"}]}}`)
	if wEval2.Code != http.StatusOK {
		t.Fatalf("evaluate2 = %d %s", wEval2.Code, wEval2.Body.String())
	}
	var evResp2 egresscallout.EvaluateResponse
	if err := json.Unmarshal(wEval2.Body.Bytes(), &evResp2); err != nil {
		t.Fatal(err)
	}
	putContractDiscountRecord(t, memStore, "tenant", pricecatalog.ContractDiscount{
		ID:            "ea-noquota-30-tie",
		Provider:      modelapi.ProviderAnthropic,
		ModelPrefix:   "claude-sonnet-",
		EffectiveFrom: now.Add(-time.Hour),
		DiscountPct:   "30",
	})
	wSettle2 := f.call(http.MethodPost, "/api/v1/egress/settle",
		`{"reservation_id":"`+evResp2.ReservationID+`","http_status":200,"latency_ms":26,"observed_usage":{"input_tokens":1000,"output_tokens":200}}`)
	if wSettle2.Code != http.StatusOK {
		t.Fatalf("settle2 = %d %s", wSettle2.Code, wSettle2.Body.String())
	}
	recs2 := f.records()
	if len(recs2) != 2 {
		t.Fatalf("expected 2 ledger records, got %d", len(recs2))
	}
	var tieRec *usageledger.Record
	for i := range recs2 {
		if recs2[i].LatencyMS == 26 {
			tieRec = &recs2[i]
			break
		}
	}
	if tieRec == nil {
		t.Fatalf("missing settle2 ledger record in %+v", recs2)
	}
	if tieRec.Cost.Basis != usageledger.BasisUnknown || tieRec.GrossCostUSD != "" || tieRec.NetCostUSD != "" {
		t.Fatalf("expected fail-closed unknown cost on ambiguous discount without QuotaHost, got %+v (gross=%q net=%q)",
			tieRec.Cost, tieRec.GrossCostUSD, tieRec.NetCostUSD)
	}
}

func TestEgressCalloutPreservesActorClientTagsAndWorkflowLoopAcrossSettle(t *testing.T) {
	f := newEgressAPIFixture(t, false)
	now := apQuotaNow
	f.h.clock = func() time.Time { return now }

	tagPol, err := NewTagPolicy([]string{"by_dag"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Tags = tagPol

	groupSrc := auth.MembershipSource("https://quota-identity.test", "people")
	f.put(AccessPointKind, "finops-ap", AccessPoint{
		ID:          "finops-ap",
		CallerKinds: []string{CallerUser, CallerAgent, CallerClient},
		Subjects:    AccessPointSubjects{Groups: []quotaplex.GroupRef{{Source: groupSrc, ID: "engineering"}}},
		Labels:      map[string]string{"workflow_loop": "outer_loop"},
		Models: []AccessPointModel{
			{Name: "claude-sonnet-4-5", SurfaceRef: "anthropic-surf", NativeModel: "claude-sonnet-4-5"},
		},
	})
	anthOps, err := modelapi.SelectOperations("anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	f.put("model-surface", "anthropic-surf", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "anthropic-surf",
			Provider:   &modelapi.Provider{ID: modelapi.ProviderAnthropic},
			Protocol:   "anthropic-messages",
			Origin:     "https://api.anthropic.com",
			Models:     []string{"claude-sonnet-4-5"},
			Operations: anthOps,
		},
		IdentityRef: "host",
	})
	f.put(clientplex.Kind, "client-branchyard", clientplex.Registration{
		ID: "client-branchyard",
	})

	// 1. Human CallerClient/User with AP workflow_loop="outer_loop" and allowlisted by_dag tag on Evaluate,
	//    followed by a separate Settle call that carries NO X-Aiplex-Tags header.
	humanID := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	humanID.AuthorizedParty = "client-branchyard"
	f.identity = humanID

	evalReq1 := httptest.NewRequest(http.MethodPost, "/api/v1/egress/evaluate", strings.NewReader(
		`{"proxy_id":"swp-1","access_point_id":"finops-ap","destination_host":"api.anthropic.com","destination_path":"/v1/messages","method":"POST","wire_format":"anthropic","body":{"model":"claude-sonnet-4-5","max_tokens":100,"messages":[{"role":"user","content":"outer"}]}}`,
	))
	evalReq1.Header.Set(TagsHeader, "by_dag=dag-42")
	wEval1 := httptest.NewRecorder()
	f.api.ServeHTTP(wEval1, evalReq1)
	if wEval1.Code != http.StatusOK {
		t.Fatalf("evaluate1 = %d %s", wEval1.Code, wEval1.Body.String())
	}
	var ev1 egresscallout.EvaluateResponse
	if err := json.Unmarshal(wEval1.Body.Bytes(), &ev1); err != nil {
		t.Fatal(err)
	}
	if ev1.Decision != egresscallout.DecisionAllow || ev1.ReservationID == "" {
		t.Fatalf("expected allow for evaluate1, got %+v", ev1)
	}

	// Simulate separate Settle call without tags header and even without authorized party on proxy settle token.
	settleID1 := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	f.identity = settleID1
	wSettle1 := f.call(http.MethodPost, "/api/v1/egress/settle",
		`{"reservation_id":"`+ev1.ReservationID+`","http_status":200,"latency_ms":30,"observed_usage":{"input_tokens":50,"output_tokens":20}}`)
	if wSettle1.Code != http.StatusOK {
		t.Fatalf("settle1 = %d %s", wSettle1.Code, wSettle1.Body.String())
	}

	// 2. Delegated agent caller (ActorID + ActorSubject + ClientID), settled from a call preserving principal ownership
	//    while verifying ActorID, ActorDisplay, ClientID, and ActorOrigin survive across Evaluate -> Settle.
	delegatedID := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	delegatedID.ActorID = "agent-1"
	delegatedID.ActorSubject = "agent-1@example.com"
	delegatedID.AuthorizedParty = "client-branchyard"
	f.identity = delegatedID

	evalReq2 := httptest.NewRequest(http.MethodPost, "/api/v1/egress/evaluate", strings.NewReader(
		`{"proxy_id":"swp-1","access_point_id":"finops-ap","destination_host":"api.anthropic.com","destination_path":"/v1/messages","method":"POST","wire_format":"anthropic","body":{"model":"claude-sonnet-4-5","max_tokens":100,"messages":[{"role":"user","content":"agent"}]}}`,
	))
	evalReq2.Header.Set(TagsHeader, "by_dag=dag-99")
	wEval2 := httptest.NewRecorder()
	f.api.ServeHTTP(wEval2, evalReq2)
	if wEval2.Code != http.StatusOK {
		t.Fatalf("evaluate2 = %d %s", wEval2.Code, wEval2.Body.String())
	}
	var ev2 egresscallout.EvaluateResponse
	if err := json.Unmarshal(wEval2.Body.Bytes(), &ev2); err != nil {
		t.Fatal(err)
	}
	// Separate settle request with principal identity only (ActorID/azp/tags omitted on settle hop).
	f.identity = makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	wSettle2 := f.call(http.MethodPost, "/api/v1/egress/settle",
		`{"reservation_id":"`+ev2.ReservationID+`","http_status":200,"latency_ms":35,"observed_usage":{"input_tokens":80,"output_tokens":40}}`)
	if wSettle2.Code != http.StatusOK {
		t.Fatalf("settle2 = %d %s", wSettle2.Code, wSettle2.Body.String())
	}

	recs := f.records()
	if len(recs) != 2 {
		t.Fatalf("expected 2 ledger records, got %d", len(recs))
	}
	var r1, r2 *usageledger.Record
	for i := range recs {
		switch recs[i].LatencyMS {
		case 30:
			r1 = &recs[i]
		case 35:
			r2 = &recs[i]
		}
	}
	if r1 == nil || r2 == nil {
		t.Fatalf("missing expected human/agent records by LatencyMS in %+v", recs)
	}
	if r1.ClientID != "client-branchyard" || r1.Tags["by_dag"] != "dag-42" || r1.Tags["workflow_loop"] != "outer_loop" ||
		r1.WorkflowLoop != usageledger.WorkflowLoopOuter || r1.ActorOrigin != usageledger.ActorOriginHuman {
		t.Fatalf("record 1 did not preserve AP/client/tags/workflow_loop across Settle: %+v", *r1)
	}
	if r2.ActorID != "agent-1" || r2.ActorDisplay != "agent-1@example.com" || r2.ClientID != "client-branchyard" ||
		r2.Tags["by_dag"] != "dag-99" || r2.WorkflowLoop != usageledger.WorkflowLoopOuter ||
		r2.ActorOrigin != usageledger.ActorOriginAgent {
		t.Fatalf("record 2 did not preserve ActorID/ActorDisplay/ClientID/tags/origin across Settle: %+v", *r2)
	}
}
