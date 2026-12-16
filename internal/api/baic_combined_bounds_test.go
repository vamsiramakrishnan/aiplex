package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type combinedBoundsAuthority struct {
	quotaHostTestBounds
	combined bool
}

func (a *combinedBoundsAuthority) Bounds(ctx context.Context, req QuotaBoundsRequest) (QuotaBoundsProof, error) {
	p, err := a.quotaHostTestBounds.Bounds(ctx, req)
	p.CombinedTokenBounds = a.combined
	return p, err
}

const combinedBoundsBody = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":65536,"thinkingConfig":{"thinkingLevel":"MEDIUM"}}}`

func TestBAICCombinedTokenBounds(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		op                        string
		combined, change, overrun bool
	}{
		{"legacy", modelapi.BusinessAICodeGenerateOperation, false, false, false},
		{"generate", modelapi.BusinessAICodeGenerateOperation, true, false, false},
		{"stream", modelapi.BusinessAICodeStreamGenerateOperation, true, false, false},
		{"changed before dispatch", modelapi.BusinessAICodeGenerateOperation, true, true, false},
		{"joint ceiling breached", modelapi.BusinessAICodeGenerateOperation, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
			cfg := quotaHostTestConfig(now)
			b, p := &cfg.Bindings[0], &cfg.Tenants[0].Policy
			b.Provider, b.OperationID, b.Profile = modelapi.ProviderBusinessAICode, tc.op, quotaProfileGeminiAgentic
			b.BillingAccount, b.Region = "project", "us-central1"
			for native, id := range map[string]string{"uncached_input_tokens": "fresh", "cached_tokens": "cache", "output_tokens": "answer", "thought_tokens": "reason"} {
				b.Meters[native] = id
				p.Meters[id] = quotaplex.Meter{ID: id, Unit: "tokens", Billable: true}
			}
			p.Meters["usd"] = quotaplex.Meter{ID: "usd", Unit: "money", Currency: "USD", Scale: 6}
			p.PriceBooks = []quotaplex.PriceBook{{ID: "text", Revision: 1, Prices: []quotaplex.UnitPrice{
				{MeterID: "fresh", MoneyMeterID: "usd", Numerator: 3, Denominator: 1},
				{MeterID: "cache", MoneyMeterID: "usd", Numerator: 3, Denominator: 20},
				{MeterID: "answer", MoneyMeterID: "usd", Numerator: 15, Denominator: 1},
				{MeterID: "reason", MoneyMeterID: "usd", Numerator: 15, Denominator: 1},
			}}}
			p.Budgets = append(p.Budgets, quotaplex.BudgetRule{ID: "ceiling", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "usd", Limit: 6_000_000, Period: p.Budgets[0].Period})
			auth := &combinedBoundsAuthority{quotaHostTestBounds{input: 1_048_576, expiry: now.Add(time.Hour)}, tc.combined}
			host, err := NewQuotaHost(ctx, cfg, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, auth)
			if err != nil {
				t.Fatal(err)
			}
			r, in := quotaHostTestInvocation(quotaHostTestIdentity(t, now, nil), "bounds", combinedBoundsBody)
			in.OperationID, in.Target.Operation, in.Target.Provider = tc.op, tc.op, b.Provider
			if tc.op == modelapi.BusinessAICodeStreamGenerateOperation {
				in.RawQuery = "alt=sse"
			}
			lease, err := host.Prepare(r.Context(), r, in)
			if err != nil {
				t.Fatal(err)
			}
			engine := host.Engines()["tenant"]
			id := quotaHostTestAttempt(t, lease)
			info, err := engine.GetAttempt(ctx, "tenant", id)
			if err != nil {
				t.Fatal(err)
			}
			want := int64(5_269_095)
			if tc.combined {
				want = 4_128_768
			}
			if info.Plan.Bounds["usd"] != want || info.Plan.Bounds["cache"] != 1_048_576 || info.Plan.Bounds["reason"] != 65_536 {
				t.Fatalf("unexpected reservation %+v, want %d micro-USD", info.Plan.Bounds, want)
			}
			if tc.change {
				auth.combined = false
				quotaHostTestStatus(t, lease.BeforeDispatch(ctx), 409)
				if err := lease.Abort(ctx); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err := lease.BeforeDispatch(ctx); err != nil {
				t.Fatal(err)
			}
			usage := map[string]int64{"uncached_input_tokens": 10_047, "cached_tokens": 0, "output_tokens": 2, "thought_tokens": 23}
			if tc.overrun {
				// Every independent counter and the actual cost still fit.
				usage["uncached_input_tokens"], usage["cached_tokens"] = 1, 1_048_576
			}
			if err := lease.Observe(ctx, execution.Observation{Source: "upstream", ModelVersion: b.ModelVersion, Counters: usage, Cumulative: true, Terminal: true}); err != nil {
				t.Fatal(err)
			}
			if err := lease.Finish(ctx, execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true}); err != nil {
				t.Fatal(err)
			}
			info, err = engine.GetAttempt(ctx, "tenant", id)
			if err != nil || info.Decision.State != "settled" || info.Decision.Overrun != tc.overrun {
				t.Fatalf("unexpected settlement %+v %v", info.Decision, err)
			}
			if tc.overrun {
				_, err = host.Prepare(r.Context(), r, in)
				quotaHostTestStatus(t, err, 503)
			} else if info.Actual["usd"] != 30_516 {
				t.Fatalf("actual changed with reservation: %+v", info.Actual)
			}
		})
	}
}

func TestQuotaPreviewRejectsCallerSuppliedTokenBoundGroups(t *testing.T) {
	_, _, router, _ := adminHTTPFixture(t)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, adminRequest("POST", "/quota/preview", `{"context":{"tenant_id":"tenant"},"token_bound_groups":{"fresh":"in","cache":"in"}}`, "operator", "", nil))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "trusted provider evidence") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
