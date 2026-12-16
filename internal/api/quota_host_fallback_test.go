package api

import (
	"context"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type fullProviderLimits struct{ *quotaHostTestBounds }

func (a fullProviderLimits) Bounds(ctx context.Context, r QuotaBoundsRequest) (QuotaBoundsProof, error) {
	p, err := a.quotaHostTestBounds.Bounds(ctx, r)
	p.FallbackInput, p.FallbackOutput = 150, 32
	p.CombinedTokenBounds = true
	return p, err
}

func TestBAICOverrunUsesFullLimitsAcrossReplicasAndFencesOldHolds(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	cfg := quotaHostTestConfig(now)
	policy, b := &cfg.Tenants[0].Policy, &cfg.Bindings[0]
	policy.Concurrency = nil
	b.Profile, b.Provider, b.OperationID = quotaProfileGeminiAgentic, modelapi.ProviderBusinessAICode, modelapi.BusinessAICodeGenerateOperation
	book := quotaplex.PriceBook{ID: "text", Revision: 1, Match: quotaplex.Match{Provider: b.Provider, ModelVersion: b.ModelVersion}}
	policy.Meters["usd"] = quotaplex.Meter{ID: "usd", Unit: "money", Scale: 6, Currency: "USD"}
	for _, id := range []string{"uncached_input_tokens", "cached_tokens", "output_tokens", "thought_tokens"} {
		policy.Meters[id] = quotaplex.Meter{ID: id, Unit: "tokens", Billable: true}
		b.Meters[id] = id
		book.Prices = append(book.Prices, quotaplex.UnitPrice{MeterID: id, MoneyMeterID: "usd", Numerator: 1, Denominator: 1})
	}
	policy.PriceBooks = []quotaplex.PriceBook{book}
	policy.Budgets = append(policy.Budgets, quotaplex.BudgetRule{ID: "money", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "usd", Limit: 1000, Period: policy.Budgets[0].Period})
	store := quotaplex.NewMemoryStore()
	authority := fullProviderLimits{&quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)}}
	replica := func() *QuotaHost {
		h, err := NewQuotaHost(ctx, cfg, store, func() time.Time { return now }, nil, authority)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	a, other := replica(), replica()
	id := quotaHostTestIdentity(t, now, nil)
	prepare := func(h *QuotaHost, key string) (execution.Lease, error) {
		r, in := quotaHostTestInvocation(id, key, `{"contents":[{"parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":3}}`)
		in.Target.Provider, in.Target.Operation, in.OperationID = b.Provider, b.OperationID, b.OperationID
		return h.Prepare(r.Context(), r, in)
	}
	reserve := func(h *QuotaHost, key string) execution.Lease {
		l, err := prepare(h, key)
		if err != nil {
			t.Fatalf("reserve %s: %v", key, err)
		}
		return l
	}
	info := func(l execution.Lease) quotaplex.AttemptInfo {
		i, err := other.Engines()["tenant"].GetAttempt(ctx, "tenant", quotaHostTestAttempt(t, l))
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	stale := reserve(other, "before")
	original := reserve(a, "primary")
	if len(info(original).Demand.TokenBoundGroups) != 4 {
		t.Fatal("missing initial combined hold")
	}
	if err := original.BeforeDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	observe := func(l execution.Lease, out, thoughts int64, terminal bool) {
		t.Helper()
		if err := l.Observe(ctx, execution.Observation{Source: "upstream", ModelVersion: b.ModelVersion, Cumulative: true, Terminal: terminal, Counters: map[string]int64{"uncached_input_tokens": 5, "cached_tokens": 1, "output_tokens": out, "thought_tokens": thoughts}}); err != nil {
			t.Fatal(err)
		}
	}
	// Neither subset alone exceeds 3. The stream already disproves the shared cap.
	observe(original, 2, 2, false)
	if err := stale.BeforeDispatch(ctx); err == nil {
		t.Fatal("a hold made under the old limit dispatched after overrun")
	}
	if err := stale.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	observe(original, 2, 3, true)
	if i := info(original); i.Decision.State != "settled" || i.Actual["usd"] != 11 {
		t.Fatalf("did not settle actual counters: %v %v", i.Decision, i.Actual)
	}
	wide := reserve(replica(), "after-restart")
	d := info(wide).Demand
	if d.Bounds["uncached_input_tokens"] != 150 || d.Bounds["cached_tokens"] != 150 || d.Bounds["thought_tokens"] != 32 || d.Bounds["output_tokens"] != 32 || len(d.TokenBoundGroups) != 0 {
		t.Fatalf("fallback used request cap or shared pricing: %v %v", d.Bounds, d.TokenBoundGroups)
	}
	if err := wide.BeforeDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	observe(wide, 17, 16, true)
	if i := info(wide); i.Decision.State != "settled" || i.Actual["usd"] != 39 {
		t.Fatal(i.Decision, i.Actual)
	}
	if err := a.quarantineBinding(ctx, *b, b.ModelVersion, accounting.RequireFallback); err != nil {
		t.Fatal(err)
	}
	if _, err := prepare(other, "after-hard-limit"); err == nil || quotaHostTestStatus(t, err, 503).Code != "QUOTA_CONFIGURATION_INACTIVE" {
		t.Fatal("later weaker evidence cleared quarantine", err)
	}
}
