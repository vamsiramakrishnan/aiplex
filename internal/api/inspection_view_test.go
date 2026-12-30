package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestEnforcingInspectionView(t *testing.T) {
	f := newAPFixture(t)
	putHookPolicy(t, f.store, shadowPolicySpec)
	putHookPolicy(t, f.store, hookPolicySpec)
	var s usageledger.HookSummary
	s.Add(usageledger.HookResult{ID: "trial/deny", Type: "redact", Phase: "response", Decision: "allow", Shadow: true})
	if enforcingHooks(&s) != nil {
		t.Fatal("an observation alone must not imply that a policy was enforced")
	}
	s.Add(usageledger.HookResult{ID: "pii/mask", Type: "redact", Phase: "response", Decision: "deny"})
	s.OmittedResults = 2
	if out := enforcingHooks(&s); len(out.Results) != 1 || !out.Withheld() || out.Decision != "deny" || out.OmittedResults != 2 || !s.Results[0].Shadow {
		t.Fatalf("lost evidence or modified source: %+v / %+v", out, s)
	}
	now := time.Unix(1700000000, 0).UTC()
	store := usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return now }))
	u := NewUsageHandler(store, f.h.Tenant, false)
	err := u.Ledger.Append(context.Background(), usageledger.Record{
		TenantID: "tenant", ID: "example", RequestID: "example", PrincipalID: "alice",
		Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged, StartedAt: now, FinishedAt: now,
		Status: usageledger.StatusDenied, Requests: 1, Cost: usageledger.UnknownCost(), Hooks: &s,
	})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Get("/api/v1/inspection/preview", f.h.PreviewInspection)
	router.Get("/api/v1/usage/records", u.ListRecords)
	router.Get("/api/v1/usage/records/{id}", u.GetRecord)
	router.Get("/api/v1/usage/requests/{id}/explanation", u.ExplainRequest)
	for _, path := range []string{"/api/v1/inspection/preview?surface=chat", "/api/v1/usage/records", "/api/v1/usage/records/example", "/api/v1/usage/requests/example/explanation"} {
		t.Run(path, func(t *testing.T) {
			// Switch back to the default view after reading the same resource.
			for _, enforcing := range []bool{true, false} {
				var vary []string
				raw := usageGet(t, func(w http.ResponseWriter, r *http.Request) {
					if enforcing {
						r.Header.Set(InspectionViewHeader, "enforcing")
					}
					w.Header().Add("Vary", "Origin")
					router.ServeHTTP(w, r)
					vary = w.Header().Values("Vary")
				}, path, adminAccess("admin"), 200)
				body := string(raw)
				if !slices.Contains(vary, "Origin") || !slices.Contains(vary, InspectionViewHeader) {
					t.Fatalf("incorrect Vary: %v", vary)
				}
				if !strings.Contains(body, "pii/mask") || strings.Contains(body, "trial/deny") == enforcing || strings.Contains(body, `"shadow`) == enforcing {
					t.Fatalf("enforcing=%v: %s", enforcing, body)
				}
			}
		})
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Add(InspectionViewHeader, "enforcing")
	r.Header.Add(InspectionViewHeader, "other")
	if enforcingView(httptest.NewRecorder(), r) {
		t.Fatal("an ambiguous view must not hide evidence")
	}
}
