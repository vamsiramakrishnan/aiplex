package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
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

	// 2. Non-workforce workload/agent calling BusinessAICode -> included_pool, outer_loop, agent!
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
	if rec2.BillingTier != usageledger.BillingTierIncludedPool ||
		rec2.WorkflowLoop != usageledger.WorkflowLoopOuter ||
		rec2.ActorOrigin != usageledger.ActorOriginAgent {
		t.Fatalf("unexpected BAIC workload FinOps dimensions: tier=%q loop=%q origin=%q",
			rec2.BillingTier, rec2.WorkflowLoop, rec2.ActorOrigin)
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
