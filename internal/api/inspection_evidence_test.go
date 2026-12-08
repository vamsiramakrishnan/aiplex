package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestInspectionPreviewResolvesFallbackUnionAndDirectScopes(t *testing.T) {
	f := newAPFixture(t)
	ap := apSpec()
	ap.Models[0].Backends = []routing.Backend{{SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"}, {SurfaceRef: "chat", NativeModel: "other"}}
	ap.ID = "routed"
	f.put(AccessPointKind, ap.ID, ap)
	for id, scope := range map[string]hooks.Scope{"tenant": {Kind: hooks.ScopeTenant}, "point": {Kind: hooks.ScopeAccessPoint, ID: "routed"}, "fallback": {Kind: hooks.ScopeModelSurface, ID: "chat"}} {
		f.put(hooks.Kind, id, hooks.Policy{ID: id, Scope: scope, Hooks: []hooks.Hook{{ID: "limit", Type: hooks.TypeSizeLimit, Phases: []string{hooks.PhaseRequest}, SizeLimit: &hooks.SizeLimitConfig{MaxChars: 30}}}})
	}
	get := func(q string, code int) hooks.Preview {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/inspection/preview?"+q, nil)
		w := httptest.NewRecorder()
		f.h.PreviewInspection(w, r)
		if w.Code != code {
			t.Fatalf("%s: status %d %s", q, w.Code, w.Body.String())
		}
		var view hooks.Preview
		if code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
		}
		return view
	}
	routed := get("access_point=routed&model=gemini-pro", 200)
	if len(routed.Hooks) != 3 || routed.Hooks[0].Name != "tenant/limit" || routed.Hooks[1].Name != "point/limit" || routed.Hooks[2].Name != "fallback/limit" || len(routed.Surfaces) != 2 || routed.Hooks[2].Revision == 0 || routed.AccessPointRevision == 0 {
		t.Fatalf("routed: %+v", routed)
	}
	direct := get("surface=genai", 200)
	if len(direct.Hooks) != 1 || direct.Hooks[0].Name != "tenant/limit" {
		t.Fatalf("direct: %+v", direct)
	}
	get("surface=genai&access_point=routed", 400)
	get("access_point=routed&model=missing", 404)
	get("connection=absent&access_point=routed", 404)
	get("surface=genai&surface=chat", 400)
	f.tenant = "other"
	get("surface=genai", 404)
}

func TestRequestExplanationBoundsAndScopesEveryEdge(t *testing.T) {
	h := usageFixture(t)
	now := time.Now().UTC()
	add := func(id, tenant, principal, parent, source string) {
		t.Helper()
		rec := usageledger.Record{ID: id, TenantID: tenant, RequestID: id, ParentRequestID: parent, PrincipalID: principal, Plane: usageledger.PlaneLLM, Requests: 1, Status: usageledger.StatusOK, Source: source, StartedAt: now, FinishedAt: now, Cost: usageledger.UnknownCost()}
		if id == "root" {
			rec.QuotaAttemptID = "attempt-one"
			rec.Attempts = []usageledger.Attempt{{SurfaceRef: "private-surface", NativeModel: "private-model", Outcome: "ok", UpstreamStatus: 200}}
		}
		if err := h.Ledger.Append(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}
	add("root", "tenant", "alice", "", usageledger.SourceManaged)
	add("visible-child", "tenant", "alice", "root", usageledger.SourceManaged)
	add("sibling", "tenant", "bob", "root", usageledger.SourceManaged)
	add("hidden-grandchild", "tenant", "alice", "sibling", usageledger.SourceManaged)
	add("elsewhere", "other", "alice", "root", usageledger.SourceManaged)
	add("reported", "tenant", "alice", "root", usageledger.SourceReported)
	h.VisibleQuotaState = func(r *http.Request, tenant, id string) string {
		if id != "attempt-one" || tenant != "tenant" {
			t.Fatalf("quota lookup %s/%s", tenant, id)
		}
		return "reserved"
	}
	router := chi.NewRouter()
	router.Get("/api/v1/usage/requests/{id}/explanation", h.ExplainRequest)
	get := func(id string, access *models.ResolvedAccess) usageledger.Explanation {
		t.Helper()
		var out usageledger.Explanation
		raw := usageGet(t, router.ServeHTTP, "/api/v1/usage/requests/"+id+"/explanation", access, 200)
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := get("root", viewerAccess("alice"))
	if out.Truncated || len(out.Exchanges) != 2 || out.Exchanges[0].RequestID != "root" || out.Exchanges[1].RequestID != "visible-child" || out.Exchanges[0].QuotaState != "reserved" || out.Exchanges[0].Attempts[0].SurfaceRef != "backend-1" || out.Exchanges[0].Attempts[0].NativeModel != "" {
		t.Fatalf("viewer %+v", out)
	}
	if out = get("root", adminAccess("admin")); len(out.Exchanges) != 4 || out.Exchanges[0].Attempts[0].SurfaceRef != "private-surface" {
		t.Fatalf("admin %+v", out)
	}
	if out = get("missing", viewerAccess("alice")); out.Truncated || len(out.Exchanges) != 0 {
		t.Fatalf("missing %+v", out)
	}
	for i := 0; i < maxExplainExchanges+2; i++ {
		add(fmt.Sprintf("wide-%d", i), "tenant", "alice", "wide", usageledger.SourceManaged)
	}
	if out = get("wide", viewerAccess("alice")); !out.Truncated || len(out.Exchanges) != maxExplainExchanges {
		t.Fatalf("wide %d/%v", len(out.Exchanges), out.Truncated)
	}
}

func TestProviderStatusCollectedOnlyOnRealModelResponse(t *testing.T) {
	f := newAPFixture(t)
	records := attachLedger(t, f.h)
	w := f.do("POST", "/ap/ide/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"hello"}]}`)
	if w.Code != 200 {
		t.Fatalf("call %d %s", w.Code, w.Body.String())
	}
	w = f.do("POST", "/ap/ide/v1/chat/completions", `{"model":"missing","messages":[]}`)
	if w.Code != 404 {
		t.Fatalf("missing %d", w.Code)
	}
	got := records()
	if len(got) != 2 {
		t.Fatalf("records %d", len(got))
	}
	for _, rec := range got {
		e := usageledger.ExchangeFacts(rec)
		if e.Delivery != "unknown" {
			t.Fatalf("unproven delivery %+v", e)
		}
		if rec.HTTPStatus == 200 && (e.Dispatch != "responded" || e.ProviderStatus != 200) {
			t.Fatalf("missing provider evidence %+v", rec)
		}
		if rec.HTTPStatus == 404 && (e.Dispatch != "unknown" || e.ProviderStatus != 0) {
			t.Fatalf("invented upstream %+v", rec)
		}
	}

	polRec := usageledger.Record{
		ID:               "pol-rec-1",
		TenantID:         "tenant",
		RequestID:        "req-pol-1",
		Plane:            usageledger.PlaneLLM,
		Operation:        "chat.completions",
		Status:           usageledger.StatusDenied,
		ErrorClass:       "access_policy_denied",
		PolicyID:         "interns-no-opus",
		PolicyRule:       "deny-opus",
		AuditPolicyRules: []string{"audit-pol:rule-1"},
		NotSent:          true,
		StartedAt:        time.Now().UTC(),
		FinishedAt:       time.Now().UTC(),
	}
	ev := usageledger.ExchangeFacts(polRec)
	if ev.ErrorClass != "access_policy_denied" || ev.PolicyID != "interns-no-opus" || ev.PolicyRule != "deny-opus" || len(ev.AuditPolicyRules) != 1 || ev.AuditPolicyRules[0] != "audit-pol:rule-1" || ev.Dispatch != "not_sent" {
		t.Fatalf("unexpected policy evidence: %+v", ev)
	}
}

func TestExplanationQualifiesUsageAndWithheldProviderError(t *testing.T) {
	rec := usageledger.Record{HTTPStatus: 200, QuotaAttemptID: "held", UsageBound: usageledger.UsageLowerBound, Usage: &usageledger.Usage{OutputTokens: usageledger.Int64(3)}}
	e := usageledger.ExchangeFacts(rec)
	if e.Dispatch != "unknown" || e.Delivery != "unknown" || e.QuotaState != "unknown" || e.UsageBound != usageledger.UsageLowerBound || *e.Usage.OutputTokens != 3 {
		t.Fatalf("%+v", e)
	}
	rec.Hooks = &usageledger.HookSummary{Results: []usageledger.HookResult{{Phase: "response", Type: hooks.TypeModelArmor, Decision: usageledger.HookSkipped, Rules: []usageledger.HookRuleCount{{ID: "provider_error_withheld", Count: 1}}}}}
	if e = usageledger.ExchangeFacts(rec); e.Delivery != "withheld" {
		t.Fatalf("%+v", e)
	}
}
