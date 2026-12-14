package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestCompoundProjectBudgetAccessPointAdmissionAndStatus(t *testing.T) {
	b := budgetAPINew(t, true)
	for _, ap := range []struct{ id, project string }{
		{"dev", "sandbox"}, {"dev-other", "sandbox"}, {"prod", "production"}, {"missing-project", ""},
	} {
		spec := apSpec()
		spec.ID, spec.Project = ap.id, ap.project
		b.put(AccessPointKind, spec.ID, spec)
	}
	path := "/api/v1/budgets/seat-project"
	w := b.call("PUT", path, budgetJSON("seat-project", "", "Project allowance", "requests", "1",
		`,"partition":"per_principal_project","members":{"groups":[`+apGroup("platform-eng")+`]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}

	b.verified("alice", "platform-eng")
	call := func(apID, untrustedProject string) (string, string) {
		t.Helper()
		w := mcpPost(b.apFixture, "/ap/"+apID+"/mcp", apSearchCall, "X-Project", untrustedProject)
		return w.Body.String(), w.Header().Get(errorcode.Header)
	}
	for _, tc := range []struct{ ap, claimedProject, errorCode string }{
		{"dev", "production", ""},
		{"dev-other", "a-fresh-project", "QUOTA_BUDGET_EXHAUSTED"},
		{"prod", "sandbox", ""},
		{"missing-project", "sandbox", "QUOTA_BUDGET_PARTITION_REQUIRED"},
	} {
		if body, code := call(tc.ap, tc.claimedProject); code != tc.errorCode || (tc.errorCode == "" && !strings.Contains(body, "github:search")) {
			t.Fatalf("%s: expected error code %q, got %q (%s)", tc.ap, tc.errorCode, code, body)
		}
	}
	aliceScope, err := quotaplex.CompoundBudgetScopeKey(budgets.PartitionPerPrincipalProject, b.identity.PrincipalID, "sandbox")
	if err != nil {
		t.Fatal(err)
	}
	statusQuery := path + "/status?scope_key=" + url.QueryEscape(aliceScope)
	w = b.call("GET", statusQuery, "")
	var status BudgetStatus
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || w.Code != http.StatusOK || status.Spent != "1" || status.ScopeKey != aliceScope {
		t.Fatalf("own status: %d %s", w.Code, w.Body.String())
	}
	b.verified("bob", "platform-eng")
	if body, _ := call("dev", "production"); !strings.Contains(body, "github:search") {
		t.Fatalf("second principal: %s", body)
	}
	if w := b.call("GET", statusQuery, ""); w.Code != http.StatusForbidden {
		t.Fatalf("other principal read status: %d %s", w.Code, w.Body.String())
	}
	b.role(models.RoleAdmin)
	if w := b.call("GET", statusQuery, ""); w.Code != http.StatusOK {
		t.Fatalf("admin status: %d %s", w.Code, w.Body.String())
	}
	adjustment := fmt.Sprintf(`{"scope_key":%q,"entries":[{"id":"expanded","mode":"override_limit","unit":"requests","amount":"2"}]}`, aliceScope)
	if w := b.call("PUT", path+"/adjustments", adjustment); w.Code != http.StatusOK {
		t.Fatalf("save adjustment: %d %s", w.Code, w.Body.String())
	}
	b.verified("alice", "platform-eng")
	if body, _ := call("dev", "production"); !strings.Contains(body, "github:search") {
		t.Fatalf("adjusted allowance: %s", body)
	}
	w = b.call("GET", statusQuery, "")
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || w.Code != http.StatusOK || status.Spent != "2" || status.Remaining != "0" {
		t.Fatalf("adjusted status: %d %s", w.Code, w.Body.String())
	}
}

func TestCompoundModelBudgetEgressUsesSavedCanonicalModel(t *testing.T) {
	f := newEgressAPIFixture(t, true)
	spec := apSpec()
	spec.ID = "compound"
	spec.Models = append(spec.Models, AccessPointModel{Name: "second-gemini-alias", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"})
	spec.Models = append(spec.Models, AccessPointModel{Name: "gpt-4o", SurfaceRef: "missing", NativeModel: "gpt-4o"})
	f.put(AccessPointKind, spec.ID, spec)
	collision := AccessPoint{ID: "collision", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{
		{Name: "provider-error", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"},
	}}
	f.put(AccessPointKind, collision.ID, collision)
	b := &budgetAPIFixture{apFixture: f.apFixture}
	b.verified("alice", "platform-eng")
	budget := reqBudget("seat-model", "", "Model allowance", "1")
	budget.Partition = budgets.PartitionPerPrincipalModel
	budget.Members.Principals = []string{f.identity.PrincipalID}
	budget.Members.Providers = []string{"google"}
	budget.Members.Models = []string{"gemini-2.5-pro", "provider-error"}
	f.put(BudgetKind, budget.ID, budget)
	f.h.budgetCache().Invalidate("tenant")

	for _, tc := range []struct {
		ap, model, host, destination, wire, body, code string
		decision                                       string
	}{
		{"compound", "gemini-2.5-pro", "generativelanguage.googleapis.com", "/v1beta/models/%s:generateContent", "genai", `{"contents":[{"parts":[{"text":"hi"}]}]}`, "", egresscallout.DecisionAllow},
		{"compound", "gemini-2.5-pro", "generativelanguage.googleapis.com", "/v1beta/models/%s:generateContent", "genai", `{"contents":[{"parts":[{"text":"hi"}]}]}`, "QUOTA_BUDGET_EXHAUSTED", egresscallout.DecisionDeny},
		{"compound", "gemini-pro", "generativelanguage.googleapis.com", "/v1beta/models/%s:generateContent", "genai", `{"contents":[{"parts":[{"text":"hi"}]}]}`, "QUOTA_BUDGET_PARTITION_REQUIRED", egresscallout.DecisionDeny},
		{"collision", "provider-error", "generativelanguage.googleapis.com", "/v1beta/models/%s:generateContent", "genai", `{"contents":[{"parts":[{"text":"hi"}]}]}`, "QUOTA_BUDGET_PARTITION_REQUIRED", egresscallout.DecisionDeny},
		{"compound", "provider-error", "generativelanguage.googleapis.com", "/v1beta/models/%s:generateContent", "genai", `{"contents":[{"parts":[{"text":"hi"}]}]}`, "", egresscallout.DecisionAllow},
		{"compound", "gpt-4o", "api.openai.com", "/v1/chat/completions", "openai", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`, "QUOTA_BUDGET_PARTITION_REQUIRED", egresscallout.DecisionDeny},
	} {
		destination := tc.destination
		if strings.Contains(destination, "%s") {
			destination = fmt.Sprintf(destination, tc.model)
		}
		body := fmt.Sprintf(`{"proxy_id":"swp-1","access_point_id":%q,"destination_host":%q,"destination_path":%q,"method":"POST","wire_format":%q,"body":%s}`, tc.ap, tc.host, destination, tc.wire, tc.body)
		w := f.call(http.MethodPost, "/api/v1/egress/evaluate", body)
		var resp egresscallout.EvaluateResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusOK || resp.Decision != tc.decision || (tc.code != "" && resp.Code != tc.code) {
			t.Fatalf("%s: %d %s", tc.model, w.Code, w.Body.String())
		}
		if tc.decision == egresscallout.DecisionAllow && strings.Join(resp.BudgetIDs, ",") != budget.ID {
			t.Fatalf("%s: expected draw from %s, got %v", tc.model, budget.ID, resp.BudgetIDs)
		}
	}
}
