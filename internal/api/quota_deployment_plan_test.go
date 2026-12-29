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
