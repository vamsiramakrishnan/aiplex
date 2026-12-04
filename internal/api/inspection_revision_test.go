package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// An operator can compare a preview to a past request even after a policy edit.
// Two different policies use the same local hook ID. Each can deny the request.
func TestInspectionExplanationKeepsExecutedPolicyRevision(t *testing.T) {
	f := newAPFixture(t)
	attachLedger(t, f.h)
	usage := NewUsageHandler(f.h.Ledger.Store(), f.h.Tenant, false)
	router := chi.NewRouter()
	router.Use(RequestID, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), keyWIFIdentity, f.identity)
			ctx = context.WithValue(ctx, keyWIFAccess, f.access)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.Get("/api/v1/inspection/preview", f.h.PreviewInspection)
	router.Get("/api/v1/usage/requests/{id}/explanation", usage.ExplainRequest)
	f.h.MountAccessPointEndpoints(router)
	f.router = router

	const pii = `{"id":"pii","scope":{"kind":"tenant"},"hooks":[{"id":"check","type":"redact","phases":["request"],"redact":{"rules":[{"id":"email","builtin":"email","action":"deny"}]}}]}`
	putHookPolicy(t, f.store, pii)
	putHookPolicy(t, f.store, `{"id":"capacity","scope":{"kind":"access_point","id":"ide"},"hooks":[{"id":"check","type":"size_limit","phases":["request"],"size_limit":{"max_chars":25}}]}`)

	preview := func() []hooks.PreviewHook {
		t.Helper()
		w := f.do(http.MethodGet, "/api/v1/inspection/preview?access_point=ide&model=chat-model", "")
		var v hooks.Preview
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v.Hooks) != 2 {
			t.Fatalf("inspection preview (%d): %s", w.Code, w.Body.String())
		}
		return v.Hooks
	}
	invoke := func(prompt string) string {
		t.Helper()
		w := f.do(http.MethodPost, "/ap/ide/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"`+prompt+`"}]}`, "Content-Type", "application/json")
		id := w.Header().Get(AccessPointRequestIDHeader)
		if w.Code != http.StatusForbidden || id == "" || len(f.upstreamCalls()) != 0 {
			t.Fatalf("expected a managed pre-dispatch refusal, got %d (%q): %s", w.Code, id, w.Body.String())
		}
		f.h.Ledger.Flush()
		return id
	}
	explain := func(id string) []usageledger.HookResult {
		t.Helper()
		w := f.do(http.MethodGet, "/api/v1/usage/requests/"+id+"/explanation", "")
		var v usageledger.Explanation
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil || len(v.Exchanges) != 1 || v.Exchanges[0].Inspection == nil {
			t.Fatalf("request explanation (%d): %s", w.Code, w.Body.String())
		}
		return v.Exchanges[0].Inspection.Results
	}

	before := preview()
	if before[0].Name != "pii/check" || before[1].Name != "capacity/check" || before[0].Revision == 0 || before[1].Revision == 0 {
		t.Fatalf("preview missing qualified hooks and store revisions: %+v", before)
	}
	piiRequest := invoke("someone@example.com")
	putHookPolicy(t, f.store, strings.Replace(pii, `"action":"deny"`, `"action":"mask"`, 1))
	after := preview()
	if after[0].Revision <= before[0].Revision || after[1].Revision != before[1].Revision {
		t.Fatalf("unexpected revisions before %+v and after %+v", before, after)
	}

	old := explain(piiRequest)
	if len(old) != 1 || old[0].ID != before[0].Name || old[0].PolicyRevision != before[0].Revision || old[0].Phase != hooks.PhaseRequest || old[0].Decision != usageledger.HookDeny || len(old[0].Rules) != 1 || old[0].Rules[0].ID != "email" {
		t.Fatalf("past request must name the original PII denial: %+v", old)
	}
	now := explain(invoke("ordinary text exceeding the size limit"))
	if len(now) != 2 || now[0].ID != after[0].Name || now[0].PolicyRevision != after[0].Revision || now[0].Decision != usageledger.HookAllow {
		t.Fatalf("unrelated denial was attributed to the PII policy: %+v", now)
	}
	denial := now[1]
	if denial.ID != after[1].Name || denial.PolicyRevision != after[1].Revision || denial.Phase != hooks.PhaseRequest || denial.Decision != usageledger.HookDeny || len(denial.Rules) != 1 || denial.Rules[0].ID != "max_chars" {
		t.Fatalf("size-limit denial missing from evidence: %+v", denial)
	}
}
