package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

// callBinding is a request-count binding of one model operation.
func callBinding(surface, operation, model, provider string) QuotaBinding {
	return QuotaBinding{ID: surface + "-" + operation, TenantID: "tenant", Plane: "llmplex", ResourceID: surface, OperationID: operation, Model: model, ModelVersion: model, Provider: provider, Profile: "request-count", FundingAccountID: "team", Meters: map[string]string{"requests": "requests"}}
}

// bindQuota replaces the fixture's quota host. The caller keeps the scopes that
// withAPQuota gave it.
func bindQuota(t *testing.T, f *apFixture, bindings []QuotaBinding, rules ...quotaplex.BudgetRule) {
	t.Helper()
	old := withAPQuota(t, f, nil)
	policy := old.tenants["tenant"].policy.Policy()
	policy.Budgets[0].MeterID = "requests"
	for _, rule := range rules {
		rule.Period = policy.Budgets[0].Period
		policy.Budgets = append(policy.Budgets, rule)
	}
	host, err := NewQuotaHost(t.Context(), QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}, Bindings: bindings}, quotaplex.NewMemoryStore(), old.clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = host
}

// Every case also sends the request. A check that only admission or only the
// simulation knows shows up as two different answers.
func TestSimulationAgreesWithAdmission(t *testing.T) {
	bound := callBinding("chat", "openai.chat-completions", "chat-model", "google")
	other := func(change func(*QuotaBinding)) []QuotaBinding {
		b := bound
		change(&b)
		return []QuotaBinding{b}
	}
	for _, c := range []struct {
		name     string
		bindings []QuotaBinding
		rules    []quotaplex.BudgetRule
		qos      *AccessPointQoS
		modules  map[string]bool
		code     string
	}{
		{name: "covered", bindings: []QuotaBinding{bound}},
		{name: "model without a binding", bindings: other(func(b *QuotaBinding) { b.Model = "another-model" }), code: "QUOTA_COVERAGE_UNAVAILABLE"},
		{name: "budget on a meter the call does not carry", bindings: []QuotaBinding{bound}, rules: []quotaplex.BudgetRule{{ID: "calls", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "calls", Limit: 10}}, code: "QUOTA_UNSUPPORTED_METER"},
		{name: "binding for another provider", bindings: other(func(b *QuotaBinding) { b.Provider = "openai" }), code: "QUOTA_TARGET_UNAVAILABLE"},
		{name: "binding for another region", bindings: other(func(b *QuotaBinding) { b.Region = "elsewhere" }), code: "QUOTA_TARGET_UNAVAILABLE"},
		{name: "access point limit without a control", bindings: []QuotaBinding{bound}, qos: &AccessPointQoS{Class: "interactive", Limits: &AccessPointLimit{Concurrency: 2}}, code: "QUOTA_ACCESS_POINT_UNCOVERED"},
		{name: "module off", bindings: []QuotaBinding{bound}, modules: map[string]bool{"mcplex": true}, code: "MODULE_DISABLED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newAPFixture(t)
			bindQuota(t, f, c.bindings, c.rules...)
			if c.qos != nil {
				setQoS(f, c.qos)
			}
			f.h.EnabledModules = c.modules
			got := simulateModel(t, f.router, "ide", "chat-model", nil)
			w := f.do("POST", "/ap/ide/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"hi"}],"max_tokens":4}`)
			live := w.Header().Get("X-Aiplex-Error-Code")
			if live != c.code || (w.Code == 200) != (c.code == "") {
				t.Fatalf("live call: %d %s %s", w.Code, live, w.Body)
			}
			if (got.Outcome == routing.SimulationEligible) != (w.Code == 200) {
				t.Fatalf("simulation says %s, the call got %d %s: %+v", got.Outcome, w.Code, live, got)
			}
			if len(got.Candidates) > 0 && got.Candidates[0].Code != live {
				t.Fatalf("simulation names %q, the call got %q", got.Candidates[0].Code, live)
			}
		})
	}
}

// A refusal of the quota host ends a routed call unless the route says
// otherwise, so a later backend that passes does not make the model reachable.
func TestSimulationAgreesWithRouteFailover(t *testing.T) {
	const op = "compat.chat-completions"
	first, second := callBinding("a", op, "m", "openai-compatible"), callBinding("b", op, "m-b", "openai-compatible")
	both := []QuotaBinding{first, second}
	unmetered := []quotaplex.BudgetRule{{ID: "a-calls", Scope: quotaplex.Scope{Kind: "tenant"}, Match: quotaplex.Match{ResourceID: "a"}, MeterID: "calls", Limit: 10}}
	weighted := &routing.Routing{Strategy: routing.StrategyWeighted}
	for _, c := range []struct {
		name      string
		bindings  []QuotaBinding
		rules     []quotaplex.BudgetRule
		routing   *routing.Routing
		weights   []int
		deny      string
		ungranted bool
		want      string
	}{
		{name: "both bound", bindings: both, want: "eligible"},
		{name: "first without a binding", bindings: []QuotaBinding{second}, want: "blocked"},
		{name: "second without a binding", bindings: []QuotaBinding{first}, want: "eligible"},
		{name: "weighted, first without a binding", bindings: []QuotaBinding{second}, routing: weighted, weights: []int{1, 1}, want: "uncertain"},
		{name: "backup without a binding", bindings: []QuotaBinding{second}, routing: weighted, weights: []int{0, 1}, want: "eligible"},
		{name: "first denied by quota", bindings: both, rules: unmetered, want: "blocked"},
		{name: "first denied by quota, next backend on quota denial", bindings: both, rules: unmetered, routing: &routing.Routing{Fallback: &routing.Fallback{OnQuotaDenied: "next_backend"}}, want: "eligible"},
		{name: "no grant for the first", bindings: both, ungranted: true, want: "eligible"},
		{name: "policy denies the first", bindings: both, deny: "a", want: "eligible"},
		{name: "policy denies the second", bindings: both, deny: "b", want: "eligible"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ap := newAPFixture(t)
			bindQuota(t, ap, c.bindings, c.rules...)
			f := newRouteFixture(t)
			f.h.Quota, f.h.ResolveAccess, f.identity = ap.h.Quota, ap.h.ResolveAccess, ap.identity
			ap.access.Scopes = append(ap.access.Scopes, "llm:surface:b:*", "llm:model:*")
			if !c.ungranted {
				ap.access.Scopes = append(ap.access.Scopes, "llm:surface:a:*")
			}
			f.scopes = ap.access.Scopes
			targets := backends("a/m", "b/m-b")
			for i := range c.weights {
				targets[i].Weight = &c.weights[i]
			}
			f.model(AccessPointModel{Name: "m", Backends: targets, Routing: c.routing})
			if c.deny != "" {
				putAccessPolicy(t, f.store, accesspolicy.Policy{ID: "p", Scope: accesspolicy.Scope{Kind: "tenant"}, Mode: "enforce", DefaultEffect: "allow", Planes: []string{"model"},
					Rules: []accesspolicy.Rule{{ID: "deny", Effect: "deny", Subjects: accesspolicy.SubjectSpec{Any: true}, Targets: accesspolicy.TargetSpec{Surfaces: []string{c.deny}}}}})
			}
			got := simulateModel(t, f.router, "r", "m", nil)
			if got.Outcome != c.want {
				t.Fatalf("simulation says %s, want %s: %+v", got.Outcome, c.want, got.Candidates)
			}
			answered := 0
			for i := range 10 {
				if w := f.chat(hello, "Idempotency-Key", fmt.Sprint("call-", i)); w.Code == 200 {
					answered++
				}
			}
			if c.want == "eligible" && answered != 10 || c.want == "blocked" && answered != 0 {
				t.Fatalf("simulation says %s, but %d of 10 calls were answered", got.Outcome, answered)
			}
		})
	}
}

// docs/voice.md tells operators to expect an eligible result for a live model.
func TestSimulationOfASessionOnlySurface(t *testing.T) {
	f := newAPFixture(t)
	ops, err := modelapi.SelectOperations("live.connect")
	if err != nil {
		t.Fatal(err)
	}
	s := modelapi.Surface{ID: "voice", Protocol: clientplex.GenAI, Origin: f.upstream.URL, APIVersion: "v1", Project: "p", Location: "us-central1", Publisher: "google", Models: []string{"live-model"}, Operations: ops}
	f.put("model-surface", s.ID, ModelConnection{Surface: s, IdentityRef: "host"})
	ap := apSpec()
	ap.ID, ap.Models = "talk", []AccessPointModel{{Name: "live-model", NativeModel: "live-model", SurfaceRef: s.ID}}
	f.put(AccessPointKind, ap.ID, ap)
	for operation, want := range map[string]string{"live.connect": "eligible", "models.generateContent": "blocked"} {
		bindQuota(t, f, []QuotaBinding{callBinding("voice", operation, "live-model", "google")})
		f.access.Scopes = append(f.access.Scopes, "llm:surface:voice:*", "llm:model:*")
		if got := simulateModel(t, f.router, "talk", "live-model", nil); got.Outcome != want || got.Candidates[0].Operation != "live.connect" {
			t.Fatalf("binding for %s: %+v", operation, got)
		}
	}
}

type anyTextBounds struct{}

func (anyTextBounds) ConfigurationDigest() string { return "" }
func (anyTextBounds) Bounds(_ context.Context, in QuotaBoundsRequest) (QuotaBoundsProof, error) {
	return QuotaBoundsProof{NativeBounds: map[string]int64{"uncached_input_tokens": 100, "input_tokens": 100, "output_tokens": in.RequestedOutput, "thought_tokens": in.RequestedOutput}, EvidenceRef: "r", ExpiresAt: in.At.Add(time.Hour), ConfigurationDigest: in.Target.ConfigurationDigest, ModelVersion: in.Target.ModelVersion}, nil
}

// A sample that a profile rejects would turn a covered model into an uncertain one.
func TestSimulationRequestsPassEveryTokenProfile(t *testing.T) {
	const native = "model-v1"
	sel := func(ids ...string) []modelapi.Operation {
		ops, err := modelapi.SelectOperations(ids...)
		if err != nil {
			t.Fatal(err)
		}
		return ops
	}
	vertex := func(protocol, publisher, endpoint string, ids ...string) modelapi.Surface {
		return modelapi.Surface{ID: "s", Protocol: protocol, Origin: "https://us-central1-aiplatform.googleapis.com", APIVersion: "v1", Project: "p", Location: "global", Publisher: publisher, Endpoint: endpoint, Models: []string{native}, Operations: sel(ids...)}
	}
	provider := func(p modelapi.Provider, protocol string, ids ...string) modelapi.Surface {
		ops, err := modelapi.SelectProviderOperations(p.ID, ids...)
		if err != nil {
			t.Fatal(err)
		}
		return modelapi.Surface{ID: "s", Protocol: protocol, Origin: "https://example.test", Models: []string{native}, Operations: ops, Provider: &p}
	}
	baic := testBAICSurface("s")
	baic.Models, baic.Operations = []string{native}, sel(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
	allowed := baic
	allowed.BusinessAICode = &modelapi.BusinessAICodeConfig{AllowedUserTiers: []string{"gcp-ge-standard-tier"}}
	streamOnly := baic
	streamOnly.Operations = sel(modelapi.BusinessAICodeStreamGenerateOperation)
	pa := modelapi.Surface{ID: "s", Protocol: modelapi.ProtocolCloudCodePA, Origin: "https://cloudcode-pa.googleapis.com", APIVersion: "v1internal", Project: "p", Location: "global", Models: []string{native}, Operations: sel(modelapi.CloudCodePAGenerateOperation, modelapi.CloudCodePAStreamGenerateOperation)}
	h := &QuotaHost{bounds: anyTextBounds{}}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name     string
		s        modelapi.Surface
		wire     string
		profiles []string
		forms    int
	}{
		{"vertex genai", vertex(clientplex.GenAI, "google", "", "models.generateContent", "models.streamGenerateContent"), WireGenAI, []string{quotaProfileGemini, quotaProfileGeminiAgentic}, 2},
		{"vertex openai endpoint", vertex(clientplex.OpenAIChat, "google", "openapi", "openai.chat-completions"), WireOpenAIChat, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic, quotaProfileVertexOpenAI}, 1},
		{"vertex responses endpoint", vertex(clientplex.Responses, "", "openapi", "response.create"), WireOpenAIResponses, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic}, 1},
		{"vertex anthropic", vertex("anthropic-messages", "anthropic", "", "models.rawPredict", "models.streamRawPredict"), WireAnthropic, []string{quotaProfileAnthropic, quotaProfileAnthropicAgentic}, 2},
		{"baic genai", baic, WireGenAI, []string{quotaProfileGemini, quotaProfileGeminiAgentic}, 2},
		{"baic native", baic, WireBusinessAICode, []string{quotaProfileGemini, quotaProfileGeminiAgentic}, 2},
		{"baic allowed tiers", allowed, WireGenAI, []string{quotaProfileGemini, quotaProfileGeminiAgentic}, 2},
		{"baic native allowed tiers", allowed, WireBusinessAICode, []string{quotaProfileGemini, quotaProfileGeminiAgentic}, 2},
		{"baic stream only", streamOnly, WireGenAI, []string{quotaProfileGemini, quotaProfileGeminiAgentic}, 1},
		{"cloud code genai", pa, WireGenAI, []string{quotaProfileGemini, quotaProfileGeminiAgentic}, 2},
		{"cloud code native", pa, WireCloudCodePA, []string{quotaProfileGemini, quotaProfileGeminiAgentic}, 2},
		{"openai chat", provider(modelapi.Provider{ID: modelapi.ProviderOpenAI}, "openai-chat", "openai.v1.chat-completions"), WireOpenAIChat, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic}, 1},
		{"openai completions", provider(modelapi.Provider{ID: modelapi.ProviderOpenAI}, "openai-chat", "openai.v1.completions"), WireOpenAICompletions, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic}, 1},
		{"openai responses", provider(modelapi.Provider{ID: modelapi.ProviderOpenAI}, "openai-responses", "openai.v1.responses"), WireOpenAIResponses, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic}, 1},
		{"openai embeddings", provider(modelapi.Provider{ID: modelapi.ProviderOpenAI}, "openai-embeddings", "openai.v1.embeddings"), WireOpenAIEmbeddings, []string{quotaProfileEmbedding}, 1},
		{"azure chat v1", provider(modelapi.Provider{ID: modelapi.ProviderAzureOpenAI}, "openai-chat", "azure.v1.chat-completions"), WireOpenAIChat, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic}, 1},
		{"azure chat deployment", provider(modelapi.Provider{ID: modelapi.ProviderAzureOpenAI, APIVersion: "2024-10-21"}, "openai-chat", "azure.deployments.chat-completions"), WireOpenAIChat, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic}, 1},
		{"azure responses", provider(modelapi.Provider{ID: modelapi.ProviderAzureOpenAI}, "openai-responses", "azure.v1.responses"), WireOpenAIResponses, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic}, 1},
		{"azure messages", provider(modelapi.Provider{ID: modelapi.ProviderAzureOpenAI}, "anthropic-messages", modelapi.AzureAnthropicMessagesOperation), WireAnthropic, []string{quotaProfileAnthropic, quotaProfileAnthropicAgentic}, 1},
		{"azure embeddings", provider(modelapi.Provider{ID: modelapi.ProviderAzureOpenAI}, "openai-embeddings", "azure.v1.embeddings"), WireOpenAIEmbeddings, []string{quotaProfileEmbedding}, 1},
		{"compatible chat", provider(modelapi.Provider{ID: modelapi.ProviderOpenAICompatible, UsageSemantics: "openai"}, "openai-chat", "compat.chat-completions"), WireOpenAIChat, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic}, 1},
		{"compatible completions", provider(modelapi.Provider{ID: modelapi.ProviderOpenAICompatible, UsageSemantics: "openai"}, "openai-chat", "compat.completions"), WireOpenAICompletions, []string{quotaProfileOpenAI, quotaProfileOpenAIAgentic}, 1},
		{"anthropic", provider(modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"}, "anthropic-messages", "anthropic.messages"), WireAnthropic, []string{quotaProfileAnthropic, quotaProfileAnthropicAgentic}, 1},
		{"bedrock converse", provider(modelapi.Provider{ID: modelapi.ProviderBedrock, Region: "r"}, "bedrock-converse", "bedrock.converse", "bedrock.converse-stream"), WireBedrockConverse, []string{quotaProfileBedrockConverse, quotaProfileBedrockConverseAgentic}, 2},
		{"bedrock invoke", provider(modelapi.Provider{ID: modelapi.ProviderBedrock, Region: "r"}, "bedrock-invoke", "bedrock.invoke", "bedrock.invoke-stream"), WireBedrockInvoke, []string{quotaProfileAnthropic, quotaProfileAnthropicAgentic}, 2},
		{"bedrock mantle", provider(modelapi.Provider{ID: modelapi.ProviderBedrock, Region: "r"}, "anthropic-messages", modelapi.BedrockMantleMessagesOperation), WireAnthropic, []string{quotaProfileAnthropic, quotaProfileAnthropicAgentic}, 1},
		{"gemini developer", provider(modelapi.Provider{ID: modelapi.ProviderGeminiDeveloper}, clientplex.GenAI, "gemini.models.generateContent", "gemini.models.streamGenerateContent"), WireGenAI, []string{quotaProfileGemini, quotaProfileGeminiAgentic}, 2},
	} {
		requests := simulationRequests(c.s, native, c.wire)
		if len(requests) != c.forms {
			t.Errorf("%s: %d forms, want %d", c.name, len(requests), c.forms)
		}
		for _, in := range requests {
			for _, profile := range c.profiles {
				b := QuotaBinding{ID: "b", Plane: "llmplex", ResourceID: "s", OperationID: in.Operation.ID, Model: native, ModelVersion: "v", Provider: c.s.ProviderID(), Profile: profile, Meters: map[string]string{"output_tokens": "o"}}
				inv := QuotaInvocation{Plane: "llmplex", ResourceID: "s", OperationID: in.Operation.ID, Model: native, Body: in.Body, RawQuery: in.RawQuery, Headers: in.Headers}
				if c.s.Provider != nil {
					inv.UsageSemantics = c.s.Provider.UsageSemantics
				}
				_, _, err := h.nativeBounds(t.Context(), b, quotaplex.Target{ModelVersion: "v", Operation: in.Operation.ID}, inv, now, false)
				if err != nil {
					t.Errorf("%s %s %s: %v\n%s", c.name, in.Operation.ID, profile, err, in.Body)
				}
			}
		}
	}
}
