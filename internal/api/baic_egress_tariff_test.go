package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func nativeEgressFixture(t *testing.T, cfg QuotaHostConfig, amount string) *egressAPIFixture {
	t.Helper()
	f := newEgressAPIFixture(t, false)
	cfg.Tenants[0].Policy.Concurrency[0].Limit = 100
	h, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = h
	f.h.AttachBudgets()
	f.as(quotaHostTestIdentity(t, apQuotaNow, nil), apAllScopes...)
	b := budgets.Budget{ID: "paid", Limit: budgets.Limit{Unit: "cost", Currency: "USD", Amount: "2"}, MeteringBasis: "gross",
		Window:  budgets.Window{Kind: "calendar", Unit: "week", TimeZone: "UTC"},
		Members: budgets.Members{Principals: []string{f.identity.PrincipalID}, Providers: []string{modelapi.ProviderBusinessAICode}}}
	f.put(BudgetKind, b.ID, b)
	if amount != "" {
		b.ID, b.Partition, b.Limit.Amount = "person", budgets.PartitionPerPrincipal, amount
		f.put(BudgetKind, b.ID, b)
	}
	f.h.budgetCache().Invalidate("tenant")
	return f
}

func strictBAICBody() string {
	return strings.Replace(baicBody, `"proxy_id"`, `"require_baic_token_budget":true,"proxy_id"`, 1)
}

func TestBAICNativeStrictAdmission(t *testing.T) {
	for _, tc := range []struct {
		name       string
		f          *egressAPIFixture
		body, code string
	}{
		{"no host", newEgressAPIFixture(t, false), strictBAICBody(), "BAIC_TOKEN_BUDGET_REQUIRED"},
		{"flat only", baicEgressFixture(t, BAICSpendPolicy{Mode: "budgeted", BudgetID: "paid"}, 10), strictBAICBody(), "BAIC_TOKEN_BUDGET_REQUIRED"},
		{"missing principal budget", nativeEgressFixture(t, baicNativeTariffConfig(), ""), baicBody, "BAIC_BUDGET_REQUIRED"},
		{"unlisted model", nativeEgressFixture(t, baicNativeTariffConfig(), "0.20"), strings.Replace(baicBody, "gemini-2.5-pro", "other", 1), "BAIC_TARIFF_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := baicEvaluate(t, tc.f, tc.body)
			if out.Decision != "deny" || out.Code != tc.code || out.ReservationID != "" || out.BAICTokenBudget {
				t.Fatalf("unexpected admission %+v", out)
			}
		})
	}
}

func TestBAICNativeSettlement(t *testing.T) {
	for _, tc := range []struct {
		name, settle     string
		usd              int64
		unknown, overrun bool
	}{
		{"thinking SSE", `"http_status":200,"response_content_type":"text/event-stream","response_text":"data: {\"response\":{\"usageMetadata\":{\"promptTokenCount\":20,\"cachedContentTokenCount\":7,\"candidatesTokenCount\":3,\"thoughtsTokenCount\":81,\"totalTokenCount\":104}}}\n\n"`, 230, false, false},
		{"cache omitted", `"http_status":200,"observed_usage":{"input_tokens":20,"output_tokens":3,"total_tokens":23}`, 89, false, false},
		{"partial", `"http_status":200,"observed_usage":{"total_tokens":7}`, 0, true, false},
		{"unclassified tokens", `"http_status":200,"observed_usage":{"input_tokens":20,"output_tokens":3,"total_tokens":24}`, 0, true, false},
		{"missing", `"http_status":200`, 0, true, false},
		{"interrupted", `"http_status":200,"aborted":true,"observed_usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}`, 0, true, false},
		{"ambiguous failure", `"http_status":503`, 0, true, false},
		{"refusal", `"http_status":429`, 0, false, false},
		{"overrun", `"http_status":200,"observed_usage":{"input_tokens":300,"output_tokens":3,"total_tokens":303}`, 1209, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// One full hold plus exactly the normal thinking call's cost.
			f := nativeEgressFixture(t, baicNativeTariffConfig(), "0.001230")
			out := baicEvaluate(t, f, strings.Replace(strictBAICBody(), ":generateContent", ":streamGenerateContent", 1))
			if out.Decision != "allow" || !out.BAICTokenBudget || out.ReservationID == "" {
				t.Fatalf("first %+v", out)
			}
			id := quotaHostTestAttempts(t, f.h.Quota.store)[0].ID
			if next := baicEvaluate(t, f, baicBody); next.Code != "QUOTA_BUDGET_EXHAUSTED" {
				t.Fatalf("hold missed %+v", next)
			}
			w := f.call(http.MethodPost, "/api/v1/egress/settle", fmt.Sprintf(`{"reservation_id":%q,%s}`, out.ReservationID, tc.settle))
			var result egresscallout.SettleResponse
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.UnknownExposure != tc.unknown {
				t.Fatalf("settle %d %s", w.Code, w.Body.String())
			}
			info, err := f.h.Quota.tenants["tenant"].engine.GetAttempt(context.Background(), "tenant", id)
			if err != nil || (info.Decision.State == "unknown") != tc.unknown || info.Decision.Overrun != tc.overrun || info.Actual["usd"] != tc.usd || !tc.unknown && info.Actual["requests"] != 1 {
				t.Fatalf("state %s overrun %v actual %v, err %v", info.Decision.State, info.Decision.Overrun, info.Actual, err)
			}
			if tc.usd == 230 {
				records := f.records()
				if len(records) != 1 || records[0].Cost.Amount != "230" || info.Actual["uncached_input_tokens"] != 13 || info.Actual["cached_tokens"] != 7 || info.Actual["thought_tokens"] != 81 {
					t.Fatalf("cost or token split incorrect, actual %v ledger %+v", info.Actual, records)
				}
			}
			next := baicEvaluate(t, f, baicBody)
			if want := !tc.unknown && !tc.overrun; (next.Decision == "allow") != want || !want && next.Code != "QUOTA_BUDGET_EXHAUSTED" {
				t.Fatalf("after settlement %+v", next)
			}
		})
	}
}

func TestBAICNativeEightParallelTwoFit(t *testing.T) {
	f := nativeEgressFixture(t, baicNativeTariffConfig(), "0.002")
	start := make(chan struct{})
	var wg sync.WaitGroup
	var results [8]egresscallout.EvaluateResponse
	for i := range results {
		wg.Go(func() {
			<-start
			w := f.call(http.MethodPost, "/api/v1/egress/evaluate", strictBAICBody())
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &results[i]) != nil {
				t.Errorf("evaluate %d %s", w.Code, w.Body.String())
			}
		})
	}
	close(start)
	wg.Wait()
	var allowed int
	for _, r := range results {
		if r.Decision == "allow" && r.BAICTokenBudget {
			allowed++
		} else if r.Code != "QUOTA_BUDGET_EXHAUSTED" {
			t.Errorf("unexpected %+v", r)
		}
	}
	if allowed != 2 {
		t.Fatalf("got %d admissions, want 2", allowed)
	}
}

func TestBAICNativeExactExperiencePricing(t *testing.T) {
	cfg := baicNativeTariffConfig()
	tenant := &cfg.Tenants[0]
	second := tenant.BusinessAICode.NativeTariffs[0]
	second.Model, second.ModelVersion = "other", "local-v2"
	tenant.BusinessAICode.NativeTariffs = append(tenant.BusinessAICode.NativeTariffs, second)
	book := tenant.Policy.PriceBooks[0]
	book.ID, book.Match.ModelVersion = "other", second.ModelVersion
	book.Prices = append([]quotaplex.UnitPrice(nil), book.Prices...)
	book.Prices[0].Numerator *= 2
	tenant.Policy.PriceBooks = append(tenant.Policy.PriceBooks, book)
	f := nativeEgressFixture(t, cfg, "0.001")
	if out := baicEvaluate(t, f, strings.Replace(baicBody, "gemini-2.5-pro", "other", 1)); out.Code != "QUOTA_BUDGET_EXHAUSTED" {
		t.Fatalf("expensive %+v", out)
	}
	if out := baicEvaluate(t, f, baicBody); !out.BAICTokenBudget || out.Decision != "allow" {
		t.Fatalf("cheap %+v", out)
	}
}

// A request that spans a rollout must settle once at the old rate. Later
// requests must use the newly active book, even on the same model.
func TestBAICNativeSettlementAcrossPriceRevision(t *testing.T) {
	cfg := baicNativeTariffConfig()
	f := nativeEgressFixture(t, cfg, "0.001089")
	out := baicEvaluate(t, f, strictBAICBody())
	if !out.BAICTokenBudget {
		t.Fatalf("initial admission %+v", out)
	}
	old := f.h.Quota
	tenant := &cfg.Tenants[0]
	tenant.ExpectedDigest = old.tenants["tenant"].policy.Reference().Digest
	tenant.Policy.Revision++
	book := &tenant.Policy.PriceBooks[0]
	book.Revision++
	book.Prices[0].Numerator *= 2
	h, err := NewQuotaHost(t.Context(), cfg, old.store, func() time.Time { return apQuotaNow }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = h
	f.h.AttachBudgets()
	body := fmt.Sprintf(`{"reservation_id":%q,"http_status":200,"observed_usage":{"input_tokens":20,"output_tokens":3,"total_tokens":23}}`, out.ReservationID)
	w := f.call(http.MethodPost, "/api/v1/egress/settle", body)
	if w.Code != 200 {
		t.Fatalf("settle %d %s", w.Code, w.Body.String())
	}
	if again := f.call(http.MethodPost, "/api/v1/egress/settle", body); again.Code != 409 {
		t.Fatalf("duplicate %d %s", again.Code, again.Body.String())
	}
	if recs := f.records(); len(recs) != 1 || recs[0].Cost.Amount != "89" {
		t.Fatalf("historical rate lost: %+v", recs)
	}
	if next := baicEvaluate(t, f, strictBAICBody()); next.Code != "QUOTA_BUDGET_EXHAUSTED" {
		t.Fatalf("stale price %+v", next)
	}
}

func TestBAICNativeTokenBudgetUsesDisjointMeters(t *testing.T) {
	f := nativeEgressFixture(t, baicNativeTariffConfig(), "0.20")
	// The independent token cap can fit one 400-token reservation plus
	// 104 observed tokens, exactly. Counting cache twice would deny it.
	f.put(BudgetKind, "tokens", budgets.Budget{ID: "tokens", Partition: budgets.PartitionPerPrincipal,
		Limit: budgets.Limit{Unit: "tokens", Amount: "504"}, Window: budgets.Window{Kind: "calendar", Unit: "week", TimeZone: "UTC"},
		Members: budgets.Members{Principals: []string{f.identity.PrincipalID}}})
	f.h.budgetCache().Invalidate("tenant")
	first := baicEvaluate(t, f, strictBAICBody())
	if !first.BAICTokenBudget {
		t.Fatalf("initial admission %+v", first)
	}
	if next := baicEvaluate(t, f, baicBody); next.Code != "QUOTA_BUDGET_EXHAUSTED" {
		t.Fatalf("token hold %+v", next)
	}
	body := fmt.Sprintf(`{"reservation_id":%q,"http_status":200,"observed_usage":{"input_tokens":20,"cached_tokens":7,"output_tokens":3,"thought_tokens":81,"total_tokens":104}}`, first.ReservationID)
	if w := f.call(http.MethodPost, "/api/v1/egress/settle", body); w.Code != 200 {
		t.Fatalf("settle %d %s", w.Code, w.Body.String())
	}
	if next := baicEvaluate(t, f, strictBAICBody()); !next.BAICTokenBudget {
		t.Fatalf("remaining 400 tokens %+v", next)
	}
}
