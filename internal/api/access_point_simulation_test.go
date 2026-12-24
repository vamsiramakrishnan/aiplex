package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func simulateModel(t *testing.T, router http.Handler, id, model string, draft *accesspolicy.Policy) routing.Simulation {
	t.Helper()
	raw, err := json.Marshal(routing.SimulationRequest{Model: model, Candidate: draft})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/access-points/"+id+"/simulate", strings.NewReader(string(raw)))
	router.ServeHTTP(w, r)
	var out routing.Simulation
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("simulation returned %d %s", w.Code, w.Body)
	}
	if err := out.Validate(id, model); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	return out
}

func TestSimulationMatchesLiveRoutingWithoutStoreOrProviderEffects(t *testing.T) {
	f := newRouteFixture(t)
	// A grant denial skips a backend before dispatch even when post-dispatch
	// fallback is disabled. The preview and live route must agree.
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m", "b/m-b"), Routing: &routing.Routing{Fallback: &routing.Fallback{Disabled: true}}})
	p := accesspolicy.Policy{
		ID: "regions", Scope: accesspolicy.Scope{Kind: "access_point", ID: "r"}, Mode: "enforce", Planes: []string{"model"},
		Rules: []accesspolicy.Rule{{
			ID: "skip-a", Effect: "deny", Subjects: accesspolicy.SubjectSpec{Any: true},
			Targets: accesspolicy.TargetSpec{Models: []string{"m"}, Surfaces: []string{"a"}},
			When:    `caller.subject == "alice" && request.operation == "compat.chat-completions" && request.method == "POST" && request.path == "/api/v1/llm/native/a/v1/chat/completions"`,
		}},
	}
	putAccessPolicy(t, f.store, p)
	got := simulateModel(t, f.router, "r", "m", nil)
	if got.Outcome != "eligible" || len(got.Candidates) != 2 || got.Candidates[0].Decision != "blocked" || got.Candidates[0].RuleID != "skip-a" || got.Candidates[1].Decision != "eligible" {
		t.Fatalf("live policy %+v", got)
	}
	p.Rules[0].Targets.Surfaces = nil
	p.Rules[0].When = ""
	all := simulateModel(t, f.router, "r", "m", &p)
	if all.Outcome != "blocked" || all.Candidates[1].RuleID != "skip-a" || all.Candidates[1].BudgetKnown {
		t.Fatalf("draft did not replace the saved policy: %+v", all)
	}
	p.Mode = "audit"
	audit := simulateModel(t, f.router, "r", "m", &p)
	if audit.Candidates[0].Decision != "eligible" || !strings.Contains(audit.Candidates[0].Explanation, "audit") {
		t.Fatalf("audit policy must not block: %+v", audit)
	}
	if len(f.a.Requests())+len(f.b.Requests())+len(f.records()) != 0 {
		t.Fatal("preview dispatched a provider request or emitted usage")
	}
	if w := f.chat(hello); w.Code != 200 || !strings.Contains(w.Body.String(), "[b]") || len(f.a.Requests()) != 0 {
		t.Fatalf("saved grant and policy checks disagreed with simulation: %d %s", w.Code, w.Body)
	}
}

func TestSimulationPricesAndBreakerAreReadOnly(t *testing.T) {
	f := newRouteFixture(t)
	now := time.Now()
	f.h.Breakers = routing.NewBreakers(func() time.Time { return now })
	policy := &routing.Routing{Strategy: routing.StrategyLowestCost, LowestCost: &routing.LowestCost{RequirePrice: true}, Breaker: &routing.Breaker{FailureThreshold: 1, OpenMS: 500}}
	m := AccessPointModel{Name: "m", Backends: backends("a/m", "b/m-b"), Routing: policy}
	f.model(m)
	_, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: usageledger.PriceKind, ID: "m-b", Spec: json.RawMessage(`{"id":"m-b","model_id":"m-b","currency":"USD","scale":18,"meters":{"input_tokens":{"numerator":1,"denominator":1},"output_tokens":{"numerator":2,"denominator":1}}}`)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := simulateModel(t, f.router, "r", "m", nil)
	a, b := got.Candidates[1], got.Candidates[0]
	if a.SurfaceRef != "a" || a.Decision != "blocked" || a.PriceKnown || a.Reason != routing.ReasonExcludedNoCost || b.PriceAmount != "0.000000000005" || b.PriceCurrency != "USD" {
		t.Fatalf("incorrect comparison: %+v", got)
	}
	key := routing.BreakerKey("tenant", "r", "m", m.Backends[1])
	e := policy.Effective()
	br := f.h.Breakers
	br.Record(key, e, br.Allow(key, e), routing.OutcomeUnavailable, 503)
	if got := simulateModel(t, f.router, "r", "m", nil); got.Outcome != "blocked" || got.Candidates[0].Breaker != "open" {
		t.Fatalf("ignored an open circuit: %+v", got)
	}
	now = now.Add(time.Second)
	if got := simulateModel(t, f.router, "r", "m", nil); got.Outcome != "uncertain" || got.Candidates[0].Breaker != "half_open" {
		t.Fatalf("misreported a half-open circuit: %+v", got)
	}
	if a := br.Allow(key, e); !a.Allowed || !a.Probe {
		t.Fatal("simulation consumed a circuit probe")
	}
}

func TestSimulationCallerGrantsAndBudgetEvidence(t *testing.T) {
	f := newAPFixture(t)
	b := budgets.Budget{
		ID: "team", Members: budgets.Members{Groups: []quotaplex.GroupRef{{Source: "external", ID: "eng"}}, AccessPoints: []string{"ide"}, Surfaces: []string{"genai"}},
		Limit: budgets.Limit{Unit: budgets.UnitRequests, Amount: "100"}, Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
	}
	f.put(BudgetKind, b.ID, b)
	for model, op := range map[string]string{"gemini-pro": "models.generateContent", "chat-model": "openai.chat-completions", "claude": "models.rawPredict"} {
		got := simulateModel(t, f.router, "ide", model, nil)
		c := got.Candidates[0]
		if c.Operation != op || got.Outcome != "eligible" || !c.BudgetKnown || slices.Contains(c.BudgetIDs, b.ID) != (model == "gemini-pro") {
			t.Errorf("%s: %+v", model, got)
		}
	}
	f.as(apUser("alice"), apAllScopes...)
	if got := simulateModel(t, f.router, "ide", "gemini-pro", nil); got.Outcome != "uncertain" || got.Candidates[0].BudgetKnown {
		t.Fatalf("unknown group evidence: %+v", got)
	}
	f.as(apUser("alice"), "llm:model:*")
	if got := simulateModel(t, f.router, "ide", "gemini-pro", nil); got.Outcome != "blocked" || !strings.Contains(got.Candidates[0].Explanation, "llm:surface:genai:models.generateContent") {
		t.Fatalf("missing scope: %+v", got)
	}
	f.as(&models.WIFIdentity{PrincipalID: "agent"}, apAllScopes...)
	if got := simulateModel(t, f.router, "ide", "gemini-pro", nil); got.Outcome != "blocked" || len(got.Candidates) != 0 {
		t.Fatalf("access point admission: %+v", got)
	}
	if len(f.upstreamCalls()) != 0 {
		t.Fatal("simulation contacted the upstream")
	}
}

func TestSimulationRejectsInvalidAuthorityAndInput(t *testing.T) {
	f := newAPFixture(t)
	const path = "/api/v1/access-points/ide/simulate"
	const good = `{"model":"gemini-pro"}`
	expect := func(want int, body string) {
		t.Helper()
		w := f.do("POST", path, body, "X-Tenant-ID", "tenant")
		if w.Code != want || strings.Contains(w.Body.String(), "SENSITIVE") {
			t.Fatalf("expected %d, got %d %s", want, w.Code, w.Body)
		}
	}
	for _, body := range []string{"null", good + "{}", `{"model":"m","MODEL":"chat-model"}`, `{"model":"chat-model","candidate":{}}`, `{"model":"chat-model","tenant":"SENSITIVE"}`, `{"model":"chat-model","caller_kind":"user"}`, `{"model":"chat-model","input":{"subject":"SENSITIVE"}}`} {
		expect(400, body)
	}
	expect(400, `{"model":"chat-model","candidate":{"scope":{"kind":"tenant"},"mode":"SENSITIVE"}}`)
	expect(404, `{"model":"unknown"}`)
	f.tenant = "other"
	expect(404, good)
	f.tenant = "tenant"
	f.access.Roles = []models.IAMRole{models.RoleDeployer}
	expect(403, good)
	f.as(apUser("alice"), apAllScopes...)
	f.identity.ActorID = "delegate"
	expect(403, good)
	f.as(nil)
	expect(401, good)
}

func TestSimulationOnlyAttributesTheDecidingRule(t *testing.T) {
	f := newAPFixture(t)
	f.put(BudgetKind, "agents", budgets.Budget{
		ID: "agents", Members: budgets.Members{AccessPoints: []string{"ide"}}, Partition: budgets.PartitionPerActor,
		Limit: budgets.Limit{Unit: budgets.UnitRequests, Amount: "50"}, Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
	})
	p := accesspolicy.Policy{
		ID: "example", Scope: accesspolicy.Scope{Kind: "tenant"}, Mode: "enforce", DefaultEffect: "deny", Planes: []string{"model"},
		Rules: []accesspolicy.Rule{{ID: "allow-chat", Effect: "allow", Subjects: accesspolicy.SubjectSpec{Any: true}, Targets: accesspolicy.TargetSpec{Models: []string{"chat-model"}}}},
	}
	got := simulateModel(t, f.router, "ide", "chat-model", &p)
	c := got.Candidates[0]
	if got.Outcome != "blocked" || c.PolicyID != "" || c.RuleID != "" || !strings.Contains(c.Explanation, "partition") {
		t.Fatalf("an allow rule cannot explain a later refusal: %+v", got)
	}
	p.DefaultEffect, p.Rules[0].Effect = "allow", "require_approval"
	got = simulateModel(t, f.router, "ide", "chat-model", &p)
	if got.Outcome != "uncertain" || got.Candidates[0].RuleID != "allow-chat" || !strings.Contains(got.Candidates[0].Explanation, "approval") {
		t.Fatalf("approval required: %+v", got)
	}
}

func TestSimulationKeepsFreeAndIncomparablePricesDistinct(t *testing.T) {
	f := newRouteFixture(t)
	policy := &routing.Routing{Strategy: routing.StrategyLowestCost, LowestCost: &routing.LowestCost{RequirePrice: true}}
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m", "b/m-b"), Routing: policy})
	for model, currency := range map[string]string{"m": "USD", "m-b": "EUR"} {
		raw, err := json.Marshal(usageledger.Price{
			ID: model, ModelID: model, Currency: currency, Scale: 6,
			Meters: map[string]usageledger.Rational{usageledger.MeterInput: {Denominator: 1}, usageledger.MeterOutput: {Denominator: 1}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.Put(t.Context(), resources.Record{TenantID: "tenant", Kind: usageledger.PriceKind, ID: model, Spec: raw}, 0); err != nil {
			t.Fatal(err)
		}
	}
	got := simulateModel(t, f.router, "r", "m", nil)
	a, b := got.Candidates[0], got.Candidates[1]
	if !a.PriceKnown || a.PriceAmount != "0" || a.PriceCurrency != "USD" || a.Decision != "eligible" ||
		!b.PriceKnown || b.PriceAmount != "0" || b.PriceCurrency != "EUR" || b.Decision != "blocked" || !strings.Contains(b.Explanation, "currency") {
		t.Fatalf("free price or currency evidence lost: %+v", got)
	}
}

func TestSimulationBAICRequiresExplicitAliasAndBothActiveVersionPins(t *testing.T) {
	f := newAPFixture(t)
	h := withAPQuota(t, f, nil)
	s := testBAICSurface("baic")
	s.Origin = f.upstream.URL
	s.Models = []string{"base-medium"}
	s.Operations, _ = modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
	f.put("model-surface", s.ID, ModelConnection{Surface: s, IdentityRef: "host", BillingProject: "billing-override"})
	ap := apSpec()
	ap.ID = "preflight"
	ap.Models = []AccessPointModel{{Name: "flash", NativeModel: "base-medium", SurfaceRef: s.ID}}
	f.put(AccessPointKind, ap.ID, ap)
	f.access.Scopes = append(f.access.Scopes, "llm:surface:baic:*", "llm:model:*")
	const path = "/api/v1/access-points/preflight/simulate"
	const req = `{"model":"flash","expected_baic_version":"base"}`
	for _, version := range []string{`null`, `""`, `" base"`, `[]`} {
		if w := f.do("POST", path, strings.Replace(req, `"base"`, version, 1)); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid version %s: %d %s", version, w.Code, w.Body)
		}
	}
	if w := f.do("POST", path, req); w.Code != 403 || !strings.Contains(w.Body.String(), "QUOTA_ACTION_DENIED") {
		t.Fatalf("missing quota grant: %d %s", w.Code, w.Body)
	}
	f.access.Scopes = append(f.access.Scopes, "aiplex:quota:simulate")
	if w := f.do("POST", path, `{"model":"base","expected_baic_version":"base"}`); w.Code != 404 || !strings.Contains(w.Body.String(), "CLIENT_NAME=SURFACE:EXPERIENCE") {
		t.Fatalf("implicit alias: %d %s", w.Code, w.Body)
	}
	check := func(want, version, why string) {
		t.Helper()
		w := f.do("POST", path, req)
		var got routing.Simulation
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Validate(ap.ID, "flash") != nil ||
			got.Outcome != want || len(got.Candidates) != 1 || got.Candidates[0].VerifiedBAICVersion != version ||
			!strings.Contains(got.Candidates[0].Explanation, why) {
			t.Fatalf("want %s, version %q, reason containing %q, got %d %s", want, version, why, w.Code, w.Body)
		}
		if len(f.upstreamCalls()) != 0 || len(quotaHostTestAttempts(t, f.h.Quota.store)) != 0 {
			t.Fatal("preflight dispatched or reserved quota")
		}
	}
	generate := QuotaBinding{
		ID: "generate", TenantID: "tenant", Plane: "llmplex", ResourceID: s.ID, OperationID: modelapi.BusinessAICodeGenerateOperation,
		Model: "base-medium", ModelVersion: "base", Provider: modelapi.ProviderBusinessAICode, Profile: quotaProfileRequests,
		Meters: map[string]string{"requests": "requests"},
	}
	stream := generate
	stream.ID, stream.OperationID = "stream", modelapi.BusinessAICodeStreamGenerateOperation
	var authority TrustedBoundsAuthority
	policy := h.tenants["tenant"].policy.Policy()
	policy.Budgets[0].MeterID = "requests"
	activate := func(bindings ...QuotaBinding) {
		t.Helper()
		cfg := QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}, Bindings: bindings}
		var err error
		f.h.Quota, err = NewQuotaHost(t.Context(), cfg, quotaplex.NewMemoryStore(), h.clock, nil, authority)
		if err != nil {
			t.Fatal(err)
		}
	}
	activate(generate)
	check("blocked", "", modelapi.BusinessAICodeStreamGenerateOperation)
	stream.ModelVersion = "base-medium"
	activate(generate, stream)
	check("blocked", "", "model_version")
	stream.ModelVersion = "base"
	stream.BillingAccount = s.Project
	activate(generate, stream)
	check("blocked", "", "billing project")
	stream.BillingAccount, stream.Region = "", "other"
	activate(generate, stream)
	check("blocked", "", "region")
	stream.Region = ""
	activate(generate, stream)
	check("eligible", "base", "")
	if err := f.h.Quota.quarantineBinding(t.Context(), stream, "changed", "test"); err != nil {
		t.Fatal(err)
	}
	check("blocked", "", "quarantined")

	// No binding-level pins. Both operations still require proof for the
	// effective billing override and region, including the stream sibling.
	generate.Profile, stream.Profile = quotaProfileGeminiAgentic, quotaProfileGeminiAgentic
	for _, meter := range []string{"uncached_input_tokens", "cached_tokens", "output_tokens", "thought_tokens"} {
		policy.Meters[meter] = quotaplex.Meter{ID: meter, Unit: "tokens"}
		generate.Meters[meter] = meter // stream shares this map
	}
	limits := preflightLimits{&quotaHostTestBounds{input: 100, expiry: apQuotaNow.Add(time.Hour)}, s.Project, s.Location}
	authority = limits
	activate(generate, stream)
	check("blocked", "", "provider_limits for "+stream.OperationID)
	limits.billing = "billing-override"
	authority = limits
	activate(generate, stream)
	check("eligible", "base", "")
	for _, binding := range f.h.Quota.bindings {
		if binding.Meters["requests"] != "requests" || len(binding.Limits) != 0 {
			t.Fatal("provider-limit preview mutated an active binding", binding.ID)
		}
	}
}

type preflightLimits struct {
	*quotaHostTestBounds
	billing, region string
}

func (a preflightLimits) Bounds(ctx context.Context, in QuotaBoundsRequest) (QuotaBoundsProof, error) {
	billing := a.billing
	if in.Target.Operation == modelapi.BusinessAICodeGenerateOperation {
		billing = "billing-override"
	}
	if in.Target.BillingAccount != billing || in.Target.Region != a.region {
		return QuotaBoundsProof{}, errors.New("limits do not cover this target")
	}
	return a.quotaHostTestBounds.Bounds(ctx, in)
}
