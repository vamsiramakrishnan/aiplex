package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func quotaDeploymentPlanRequest(t *testing.T, f *apFixture) (int, QuotaDeploymentPlan, string) {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/v1/quota/deployment-plan", nil)
	ctx := context.WithValue(r.Context(), keyWIFIdentity, f.identity)
	ctx = context.WithValue(ctx, keyWIFAccess, f.access)
	w := httptest.NewRecorder()
	f.h.QuotaDeploymentPlan(w, r.WithContext(ctx))
	var plan QuotaDeploymentPlan
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
			t.Fatal(err, w.Body.String())
		}
	}
	return w.Code, plan, w.Body.String()
}

func planBinding(plan QuotaDeploymentPlan, plane, resource, operation, model string) (QuotaBinding, bool) {
	for _, b := range plan.Bindings {
		if b.Plane == plane && b.ResourceID == resource && b.OperationID == operation && b.Model == model {
			return b, true
		}
	}
	return QuotaBinding{}, false
}

func TestQuotaDeploymentPlanCoversEverySavedOperationAndBoots(t *testing.T) {
	f := newAPFixture(t)
	f.put("agent-connection", "helper", cloudagents.Connection{Provider: cloudagents.ProviderA2A})
	f.access.Roles = []models.IAMRole{models.RoleDeployer}
	if code, _, _ := quotaDeploymentPlanRequest(t, f); code != 403 {
		t.Fatalf("non-admin plan: %d", code)
	}
	f.access.Roles = []models.IAMRole{models.RoleAdmin}
	code, plan, body := quotaDeploymentPlanRequest(t, f)
	if code != 200 || !plan.Validation.Valid || plan.Validation.Validator != "host" || plan.Validation.Reference == nil {
		t.Fatalf("plan: %d %s", code, body)
	}
	if plan.Policy.Revision != 1 || plan.ExpectedDigest != "" || plan.MaxMembershipAge != time.Hour || plan.Kept != 0 || plan.Generated != len(plan.Bindings) {
		t.Fatalf("first policy: %s", body)
	}
	if len(plan.Policy.Concurrency) != 1 || plan.Policy.Concurrency[0].Limit != 64 || !strings.Contains(strings.Join(plan.Warnings, "\n"), "at most 64 concurrent calls") {
		t.Fatalf("warnings: %v", plan.Warnings)
	}
	for _, want := range []struct{ plane, resource, operation, model string }{
		{"llmplex", "genai", "models.generateContent", "gemini-2.5-pro"},
		{"llmplex", "genai", "models.streamGenerateContent", "provider-error"},
		{"llmplex", "genai", "models.generateContent", ""},
		{"llmplex", "claude", "models.rawPredict", "claude-sonnet-4-5"},
		{"mcplex", "github", "tools/call:delete", ""},
		{"mcplex", "search", "tools/call:searchx", ""},
		{"a2aplex", "helper", "send", ""},
	} {
		b, ok := planBinding(plan, want.plane, want.resource, want.operation, want.model)
		if !ok || b.Profile != quotaProfileRequests || b.TenantID != "tenant" || b.Meters["requests"] != "requests" {
			t.Fatalf("missing or wrong binding %+v: %+v\n%s", want, b, body)
		}
		if want.plane == "mcplex" && (b.Provider != "mcp" || b.Meters["tool_calls"] != "tool_calls") {
			t.Fatalf("tool binding: %+v", b)
		}
	}
	if m := plan.Policy.Meters["tool_calls"]; m.Unit != "calls" {
		t.Fatalf("tool meter: %+v", plan.Policy.Meters)
	}
	// The plan is what a replica boots from.
	if _, err := NewQuotaHost(context.Background(), QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: plan.Policy, Activate: true}}, Bindings: plan.Bindings, MaxMembershipAge: plan.MaxMembershipAge}, quotaplex.NewMemoryStore(), nil, nil, nil); err != nil {
		t.Fatal("rendered deployment does not boot:", err)
	}
	// Rendering twice gives the same deployment.
	if _, again, _ := quotaDeploymentPlanRequest(t, f); len(again.Bindings) != len(plan.Bindings) || again.Bindings[0].ID != plan.Bindings[0].ID {
		t.Fatal("plan is not deterministic")
	}
}

func TestQuotaDeploymentPlanKeepsConfiguredBindingsAndAdvancesTheActivePolicy(t *testing.T) {
	f := newAPFixture(t)
	policy := quotaplex.Policy{Version: quotaplex.Version, TenantID: "tenant", ID: "team-policy", Revision: 3, EffectiveAt: apQuotaNow.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}, "calls": {ID: "calls", Unit: "calls"}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "team-active", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}}}
	bindings := []QuotaBinding{
		{ID: "github-search", TenantID: "tenant", Plane: "mcplex", ResourceID: "github", OperationID: "tools/call:search", Profile: "request-count", FundingAccountID: "team", Provider: "mcp", Meters: map[string]string{"requests": "requests", "tool_calls": "calls"}},
		{ID: "retired", TenantID: "tenant", Plane: "llmplex", ResourceID: "retired-surface", OperationID: "models.generateContent", Profile: "request-count", Provider: "google", Meters: map[string]string{"requests": "requests"}},
	}
	quota, err := NewQuotaHost(context.Background(), QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}, Bindings: bindings, MaxMembershipAge: 10 * time.Minute}, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = quota
	code, plan, body := quotaDeploymentPlanRequest(t, f)
	if code != 200 || !plan.Validation.Valid || plan.Validation.Validator != "engine" {
		t.Fatalf("plan: %d %s", code, body)
	}
	if plan.Policy.ID != "team-policy" || plan.Policy.Revision != 4 || plan.ExpectedDigest == "" || plan.MaxMembershipAge != 10*time.Minute || !plan.Policy.EffectiveAt.Equal(apQuotaNow) {
		t.Fatalf("policy lineage: %s", body)
	}
	if kept, ok := planBinding(plan, "mcplex", "github", "tools/call:search", ""); !ok || kept.ID != "github-search" || kept.FundingAccountID != "team" || plan.Kept != 1 {
		t.Fatalf("configured binding not kept as it was: %+v", kept)
	}
	if len(plan.Dropped) != 1 || plan.Dropped[0] != "retired" {
		t.Fatalf("binding of a removed surface: %v", plan.Dropped)
	}
	// The policy's own calls meter is used; no second one is added.
	if b, _ := planBinding(plan, "mcplex", "github", "tools/call:delete", ""); b.Meters["tool_calls"] != "calls" || len(plan.Policy.Meters) != 2 {
		t.Fatalf("tool meter reuse: %+v %v", b, plan.Policy.Meters)
	}
}

func TestQuotaDeploymentPlanRefusesMetersItCannotTellApart(t *testing.T) {
	now := apQuotaNow
	two := &quotaplex.Policy{Version: quotaplex.Version, TenantID: "tenant", ID: "p", Revision: 1, Meters: map[string]quotaplex.Meter{"a": {ID: "a", Unit: "requests"}, "b": {ID: "b", Unit: "requests"}}}
	if _, err := renderQuotaDeployment("tenant", two, nil, quotaPlanResources{}, 64, now); err == nil || !strings.Contains(err.Error(), "several requests meters") {
		t.Fatal("ambiguous request meters:", err)
	}
	wrong := &quotaplex.Policy{Version: quotaplex.Version, TenantID: "tenant", ID: "p", Revision: 1, Meters: map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "tokens"}}}
	if _, err := renderQuotaDeployment("tenant", wrong, nil, quotaPlanResources{}, 64, now); err == nil || !strings.Contains(err.Error(), "does not count requests") {
		t.Fatal("request meter of another unit:", err)
	}
}

// quotaPriceFixture activates a policy whose generateContent binding of
// gemini-2.5-pro is token-metered, with the given price books.
func quotaPriceFixture(t *testing.T, f *apFixture, policy *quotaplex.Policy, bindings []QuotaBinding) {
	t.Helper()
	if policy == nil {
		policy = &quotaplex.Policy{Version: quotaplex.Version, TenantID: "tenant", ID: "team-policy", Revision: 3, EffectiveAt: apQuotaNow.Add(-time.Hour),
			Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
			Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
			Concurrency: []quotaplex.ConcurrencyRule{{ID: "team-active", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}}}
		for _, m := range []string{"input", "cached", "output", "thought"} {
			policy.Meters[m] = quotaplex.Meter{ID: m, Unit: "tokens", Billable: true}
		}
		bindings = []QuotaBinding{{ID: "pro-tokens", TenantID: "tenant", Plane: "llmplex", ResourceID: "genai", OperationID: "models.generateContent", Model: "gemini-2.5-pro", ModelVersion: "gemini-2.5-pro-001",
			Profile: quotaProfileGemini, Provider: "google", Meters: map[string]string{"requests": "requests", "uncached_input_tokens": "input", "cached_tokens": "cached", "output_tokens": "output", "thought_tokens": "thought"}}}
	}
	bounds := &quotaHostTestBounds{input: 100, expiry: apQuotaNow.Add(time.Hour)}
	quota, err := NewQuotaHost(context.Background(), QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: *policy, Activate: true}}, Bindings: bindings, MaxMembershipAge: 10 * time.Minute}, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, bounds)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = quota
}

func setQuotaPrice(t *testing.T, f *apFixture, price usageledger.Price) {
	t.Helper()
	var expected uint64
	if current, err := f.store.Get(context.Background(), "tenant", usageledger.PriceKind, price.ID); err == nil {
		expected = current.Revision
	}
	raw, _ := json.Marshal(price)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: usageledger.PriceKind, ID: price.ID, Spec: raw}, expected); err != nil {
		t.Fatal(err)
	}
}

func proPrice(output int64) usageledger.Price {
	return usageledger.Price{ID: "pro", ModelID: "gemini-2.5-pro", Currency: "USD", Scale: 9, Meters: map[string]usageledger.Rational{
		usageledger.MeterInput: {Numerator: 1250, Denominator: 1}, usageledger.MeterCacheRead: {Numerator: 125, Denominator: 1},
		usageledger.MeterOutput: {Numerator: output, Denominator: 1}, usageledger.MeterReasoning: {Numerator: output, Denominator: 1}}}
}

func planUnpriced(plan QuotaDeploymentPlan, resource, model, reason string) bool {
	for _, u := range plan.Unpriced {
		if u.Resource == resource && u.Model == model && strings.Contains(u.Reason, reason) {
			return true
		}
	}
	return false
}

func TestQuotaDeploymentPlanPricesTokenBindingsFromSavedPrices(t *testing.T) {
	f := newAPFixture(t)
	quotaPriceFixture(t, f, nil, nil)
	setQuotaPrice(t, f, proPrice(10000))
	code, plan, body := quotaDeploymentPlanRequest(t, f)
	if code != 200 || !plan.Validation.Valid || plan.Validation.Validator != "engine" {
		t.Fatalf("plan: %d %s", code, body)
	}
	if len(plan.PriceBooks) != 1 || len(plan.Policy.PriceBooks) != 1 {
		t.Fatalf("price books: %s", body)
	}
	book := plan.Policy.PriceBooks[0]
	want := quotaplex.Match{Plane: "llmplex", Provider: "google", ResourceID: "genai", ModelVersion: "gemini-2.5-pro-001"}
	if book.ID != "price-genai-gemini-2-5-pro" || plan.PriceBooks[0] != book.ID || book.Revision != plan.Policy.Revision || book.Match != want {
		t.Fatalf("book: %+v", book)
	}
	rates := map[string]int64{}
	for _, p := range book.Prices {
		if p.MoneyMeterID != "usd" || p.Denominator != 1 {
			t.Fatalf("price: %+v", p)
		}
		rates[p.MeterID] = p.Numerator
	}
	if len(rates) != 4 || rates["input"] != 1250 || rates["cached"] != 125 || rates["output"] != 10000 || rates["thought"] != 10000 {
		t.Fatalf("rates: %v", rates)
	}
	if m := plan.Policy.Meters["usd"]; m.Unit != "money" || m.Currency != "USD" || m.Scale != 9 {
		t.Fatalf("money meter: %+v", plan.Policy.Meters)
	}
	// The stream operation is counted by requests only: a per-token price
	// cannot price it, so it is listed, not priced at zero.
	if !planUnpriced(plan, "genai", "gemini-2.5-pro", "counts requests only, and saved price pro charges") {
		t.Fatalf("request-count binding with a per-token price: %+v", plan.Unpriced)
	}
	if !planUnpriced(plan, "claude", "claude-sonnet-4-5", "no saved model-price") {
		t.Fatalf("model without a price: %+v", plan.Unpriced)
	}
}

func TestQuotaDeploymentPlanKeepsUnchangedPriceBooksAndRevisesChangedOnes(t *testing.T) {
	f := newAPFixture(t)
	quotaPriceFixture(t, f, nil, nil)
	setQuotaPrice(t, f, proPrice(10000))
	_, first, body := quotaDeploymentPlanRequest(t, f)
	if !first.Validation.Valid || len(first.Policy.PriceBooks) != 1 {
		t.Fatalf("first plan: %s", body)
	}
	activate := func(plan QuotaDeploymentPlan) {
		quotaPriceFixture(t, f, &plan.Policy, plan.Bindings)
	}
	activate(first)
	_, same, body := quotaDeploymentPlanRequest(t, f)
	if !same.Validation.Valid || same.Policy.Revision != first.Policy.Revision+1 || len(same.Policy.PriceBooks) != 1 {
		t.Fatalf("unchanged plan: %s", body)
	}
	if quotaBookContent(same.Policy.PriceBooks[0]) != quotaBookContent(first.Policy.PriceBooks[0]) || same.Policy.PriceBooks[0].Revision != first.Policy.PriceBooks[0].Revision {
		t.Fatalf("an unchanged price changed its book: %+v -> %+v", first.Policy.PriceBooks[0], same.Policy.PriceBooks[0])
	}
	activate(same)
	setQuotaPrice(t, f, proPrice(12000))
	_, changed, body := quotaDeploymentPlanRequest(t, f)
	if !changed.Validation.Valid || len(changed.Policy.PriceBooks) != 1 {
		t.Fatalf("changed plan: %s", body)
	}
	if rev := changed.Policy.PriceBooks[0].Revision; rev <= same.Policy.PriceBooks[0].Revision || quotaBookContent(changed.Policy.PriceBooks[0]) == quotaBookContent(same.Policy.PriceBooks[0]) {
		t.Fatalf("a changed price kept its book revision: %+v", changed.Policy.PriceBooks[0])
	}
	// A price that can no longer be applied takes its book out: the calls
	// become unknown cost, not the old price.
	activate(changed)
	tiered := proPrice(12000)
	tiered.Tiers = []usageledger.PriceTier{{AboveInputTokens: 200000, Meters: proPrice(24000).Meters}}
	setQuotaPrice(t, f, tiered)
	_, gone, body := quotaDeploymentPlanRequest(t, f)
	if !gone.Validation.Valid || len(gone.Policy.PriceBooks) != 0 || len(gone.PriceBooks) != 0 {
		t.Fatalf("tiered plan: %s", body)
	}
	if !planUnpriced(gone, "genai", "gemini-2.5-pro", "context-length tiers") || !strings.Contains(strings.Join(gone.Warnings, "\n"), "price book price-genai-gemini-2-5-pro is left out") {
		t.Fatalf("tiered price: %+v %v", gone.Unpriced, gone.Warnings)
	}
}

func TestQuotaDeploymentPlanLeavesOutPricesItCannotApplyExactly(t *testing.T) {
	future := apQuotaNow.Add(24 * time.Hour)
	batch := true
	for name, c := range map[string]struct {
		mutate func(*usageledger.Price)
		reason string
	}{
		"tiers": {func(p *usageledger.Price) {
			p.Tiers = []usageledger.PriceTier{{AboveInputTokens: 1000, Meters: p.Meters}}
		}, "context-length tiers"},
		"batch selector":   {func(p *usageledger.Price) { p.Batch = &batch }, "batch, service tier or image selector"},
		"service tier":     {func(p *usageledger.Price) { p.ServiceTier = "flex" }, "batch, service tier or image selector"},
		"future":           {func(p *usageledger.Price) { p.EffectiveFrom = &future }, "takes effect at"},
		"unpriced thought": {func(p *usageledger.Price) { delete(p.Meters, usageledger.MeterReasoning) }, "does not price reasoning_tokens"},
		"uncounted meter": {func(p *usageledger.Price) {
			p.Meters[usageledger.MeterCacheWrite] = usageledger.Rational{Numerator: 5, Denominator: 1}
		}, "charges cache_write_tokens, which the binding does not count"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAPFixture(t)
			quotaPriceFixture(t, f, nil, nil)
			price := proPrice(10000)
			c.mutate(&price)
			setQuotaPrice(t, f, price)
			code, plan, body := quotaDeploymentPlanRequest(t, f)
			if code != 200 || !plan.Validation.Valid || len(plan.Policy.PriceBooks) != 0 {
				t.Fatalf("plan: %d %s", code, body)
			}
			if !planUnpriced(plan, "genai", "gemini-2.5-pro", c.reason) {
				t.Fatalf("unpriced: %+v", plan.Unpriced)
			}
			if _, added := plan.Policy.Meters["usd"]; added {
				t.Fatal("a money meter was added with nothing to price")
			}
		})
	}
	// A policy without money meters gets one in the prices' one currency.
	f := newAPFixture(t)
	quotaPriceFixture(t, f, nil, nil)
	price := proPrice(10000)
	price.Currency = "EUR"
	setQuotaPrice(t, f, price)
	_, plan, _ := quotaDeploymentPlanRequest(t, f)
	if len(plan.Policy.PriceBooks) != 1 || plan.Policy.Meters["eur"].Currency != "EUR" {
		t.Fatalf("a single currency gets its money meter: %+v", plan.Policy.Meters)
	}
}

func TestQuotaDeploymentPlanRefusesPricesInAnotherCurrencyThanTheMoneyMeter(t *testing.T) {
	f := newAPFixture(t)
	policy := &quotaplex.Policy{Version: quotaplex.Version, TenantID: "tenant", ID: "team-policy", Revision: 3, EffectiveAt: apQuotaNow.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}, "usd": {ID: "usd", Unit: "money", Currency: "USD", Scale: 6}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "team-active", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}}}
	for _, m := range []string{"input", "cached", "output", "thought"} {
		policy.Meters[m] = quotaplex.Meter{ID: m, Unit: "tokens", Billable: true}
	}
	bindings := []QuotaBinding{{ID: "pro-tokens", TenantID: "tenant", Plane: "llmplex", ResourceID: "genai", OperationID: "models.generateContent", Model: "gemini-2.5-pro", ModelVersion: "gemini-2.5-pro-001",
		Profile: quotaProfileGemini, Provider: "google", Meters: map[string]string{"requests": "requests", "uncached_input_tokens": "input", "cached_tokens": "cached", "output_tokens": "output", "thought_tokens": "thought"}}}
	quotaPriceFixture(t, f, policy, bindings)
	setQuotaPrice(t, f, proPrice(10000)) // scale 9, the meter counts scale 6
	_, plan, body := quotaDeploymentPlanRequest(t, f)
	if !plan.Validation.Valid || len(plan.Policy.PriceBooks) != 0 || !planUnpriced(plan, "genai", "gemini-2.5-pro", "no money meter in that currency and scale") {
		t.Fatalf("scale mismatch: %s", body)
	}
}

func TestQuotaDeploymentPlanPricesRequestCountBindingsOnlyFromPerRequestPrices(t *testing.T) {
	f := newAPFixture(t)
	setQuotaPrice(t, f, usageledger.Price{ID: "chat", ModelID: "chat-model", Currency: "USD", Scale: 6, Meters: map[string]usageledger.Rational{usageledger.MeterRequests: {Numerator: 2000, Denominator: 1}}})
	setQuotaPrice(t, f, proPrice(10000))
	_, plan, body := quotaDeploymentPlanRequest(t, f)
	if !plan.Validation.Valid || len(plan.Policy.PriceBooks) != 0 {
		t.Fatalf("plan: %s", body)
	}
	// Generated request-count bindings carry no model version, so no book
	// can tell one model's calls from another's on the same surface.
	if !planUnpriced(plan, "chat", "chat-model", "no model_version") {
		t.Fatalf("per-request price: %+v", plan.Unpriced)
	}
	if !planUnpriced(plan, "genai", "gemini-2.5-pro", "counts requests only, and saved price pro charges cache_read_tokens, input_tokens") {
		t.Fatalf("per-token price on a request-count binding: %+v", plan.Unpriced)
	}
}
