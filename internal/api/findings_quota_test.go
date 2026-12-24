package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

func TestPlainSimulationBlocksQuarantinedBindingAndExpiredProviderLimits(t *testing.T) {
	f := newAPFixture(t)
	h := withAPQuota(t, f, nil)
	s := testBAICSurface("baic")
	s.Origin = f.upstream.URL
	s.Models = []string{"base-medium"}
	s.Operations, _ = modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
	f.put("model-surface", s.ID, ModelConnection{Surface: s, IdentityRef: "host", BillingProject: "billing-override"})
	ap := apSpec()
	ap.ID = "preflight-plain"
	ap.Models = []AccessPointModel{{Name: "flash", NativeModel: "base-medium", SurfaceRef: s.ID}}
	f.put(AccessPointKind, ap.ID, ap)
	f.access.Scopes = append(f.access.Scopes, "llm:surface:baic:*", "llm:model:*", "aiplex:quota:simulate")

	const path = "/api/v1/access-points/preflight-plain/simulate"
	const plainReq = `{"model":"flash"}`

	policy := h.tenants["tenant"].policy.Policy()
	policy.Budgets[0].MeterID = "requests"
	for _, meter := range []string{"uncached_input_tokens", "cached_tokens", "output_tokens", "thought_tokens"} {
		policy.Meters[meter] = quotaplex.Meter{ID: meter, Unit: "tokens"}
	}
	generate := QuotaBinding{
		ID: "generate", TenantID: "tenant", Plane: "llmplex", ResourceID: s.ID, OperationID: modelapi.BusinessAICodeGenerateOperation,
		Model: "base-medium", ModelVersion: "base", Provider: modelapi.ProviderBusinessAICode, Profile: quotaProfileGeminiAgentic,
		Meters: map[string]string{
			"requests":              "requests",
			"uncached_input_tokens": "uncached_input_tokens",
			"cached_tokens":         "cached_tokens",
			"output_tokens":         "output_tokens",
			"thought_tokens":        "thought_tokens",
		},
	}
	stream := generate
	stream.ID, stream.OperationID = "stream", modelapi.BusinessAICodeStreamGenerateOperation

	sink := &recordingAlertSink{}
	// First: expired/uncovered provider_limits on stream binding -> plain simulate must block!
	limits := preflightLimits{&quotaHostTestBounds{input: 100, expiry: apQuotaNow.Add(time.Hour)}, s.Project, s.Location}
	activate := func(auth TrustedBoundsAuthority) {
		t.Helper()
		cfg := QuotaHostConfig{Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}}, Bindings: []QuotaBinding{generate, stream}}
		var err error
		f.h.Quota, err = NewQuotaHost(t.Context(), cfg, quotaplex.NewMemoryStore(), h.clock, nil, auth, WithQuotaAlertSink(sink))
		if err != nil {
			t.Fatal(err)
		}
	}

	activate(limits)
	w := f.do("POST", path, plainReq)
	var got routing.Simulation
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("simulate failed: %d %s", w.Code, w.Body.String())
	}
	if got.Outcome != "blocked" || len(got.Candidates) != 1 || !strings.Contains(got.Candidates[0].Explanation, "provider_limits") {
		t.Fatalf("expected plain simulate to block uncovered/expired provider_limits, got outcome=%s candidates=%+v", got.Outcome, got.Candidates)
	}

	// Second: valid provider_limits -> plain simulate reports eligible.
	limits.billing = "billing-override"
	activate(limits)
	w = f.do("POST", path, plainReq)
	got = routing.Simulation{}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("simulate failed: %d %s", w.Code, w.Body.String())
	}
	if got.Outcome != "eligible" {
		t.Fatalf("expected eligible with valid provider_limits, got %s (%+v)", got.Outcome, got.Candidates)
	}

	// Third: quarantine binding -> alert emitted, ListActiveQuarantines sees it, AND plain simulate blocks!
	if err := f.h.Quota.quarantineBinding(t.Context(), stream, "base-drifted", "model_version_mismatch"); err != nil {
		t.Fatalf("quarantineBinding: %v", err)
	}
	evts := sink.Events()
	if len(evts) != 1 || evts[0].Type != alerts.EventQuotaBindingExposure || evts[0].Details["state"] != "quarantined" {
		t.Fatalf("expected quota.binding_exposure_changed alert, got %+v", evts)
	}
	activeQ, err := f.h.Quota.ListActiveQuarantines(t.Context(), "tenant")
	if err != nil || len(activeQ) != 1 || activeQ[0].BindingID != stream.ID || activeQ[0].ObservedModelVersion != "base-drifted" {
		t.Fatalf("unexpected ListActiveQuarantines: err=%v items=%+v", err, activeQ)
	}
	w = f.do("POST", path, plainReq)
	got = routing.Simulation{}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatalf("simulate failed: %d %s", w.Code, w.Body.String())
	}
	if got.Outcome != "blocked" || len(got.Candidates) != 1 || !strings.Contains(got.Candidates[0].Explanation, "quarantined") {
		t.Fatalf("expected plain simulate to block quarantined binding, got outcome=%s candidates=%+v", got.Outcome, got.Candidates)
	}
	var _ time.Time // keep deterministic clock via h.clock
}

func TestMeBudgetsReportsUnknownHeldAndAttempts(t *testing.T) {
	bFix := budgetAPINew(t, true)
	now := bFix.h.Quota.clock().UTC()
	bFix.h.Development = false
	bFix.h.clock = func() time.Time { return now }
	aliceID := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"engineering"}, true, now)
	engGroup := budgetTestGroup("engineering")
	dayWin := budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"}
	seatBudget := budgets.Budget{
		ID:          "seat-daily",
		DisplayName: "Daily Requests",
		Limit:       budgets.Limit{Unit: budgets.UnitRequests, Amount: "10"},
		Window:      dayWin,
		Partition:   budgets.PartitionPerPrincipal,
		Members:     budgets.Members{Groups: []quotaplex.GroupRef{engGroup}},
	}
	putBudgetRecord(t, bFix.h.Store, "tenant", seatBudget)

	engine := bFix.h.budgetEngine("tenant")
	if engine == nil {
		t.Fatal("expected quota engine")
	}
	scopeKey, err := seatBudget.ScopeKey(budgets.Facts{PrincipalID: aliceID.PrincipalID})
	if err != nil {
		t.Fatalf("ScopeKey: %v", err)
	}
	draws, err := seatBudget.Draws(0, scopeKey)
	if err != nil || len(draws) != 1 {
		t.Fatalf("Draws: err=%v len=%d", err, len(draws))
	}
	snapRef := contracts.SnapshotRef{ID: "snap-1", Version: "1"}
	demand := quotaplex.Demand{
		Version: quotaplex.Version,
		Context: contracts.RequestContext{
			Version:               contracts.Version,
			TenantID:              "tenant",
			RequestID:             "req-disconnect-1",
			PrincipalID:           aliceID.PrincipalID,
			ResourceID:            "surf-1",
			Purpose:               "native-execution",
			MembershipSnapshotRef: &snapRef,
		},
		Principal: quotaplex.Subject{
			Kind: "human",
			ID:   aliceID.PrincipalID,
			Membership: quotaplex.Membership{
				TenantID:  "tenant",
				SubjectID: aliceID.PrincipalID,
				Groups:    []quotaplex.GroupRef{engGroup},
				Ref:       snapRef,
				IssuedAt:  now.Add(-time.Minute),
				ExpiresAt: now.Add(time.Hour),
			},
		},
		LogicalOperationID: "op-disconnect",
		AttemptID:          "att-disconnect-1",
		PayloadDigest:      strings.Repeat("a", 64),
		Target:             quotaplex.Target{Plane: "llmplex", ResourceID: "surf-1", Operation: "generate", Provider: "mock", ConfigurationDigest: strings.Repeat("b", 64)},
		Bounds:             quotaplex.Vector{"requests": 1},
		Budgets:            draws,
	}
	dec, err := engine.Admit(t.Context(), demand)
	if err != nil || !dec.Allowed {
		t.Fatalf("Admit: dec=%+v err=%v", dec, err)
	}
	claim, err := engine.ClaimDispatch(t.Context(), "tenant", demand.AttemptID)
	if err != nil {
		t.Fatalf("ClaimDispatch: %v", err)
	}
	if err := engine.MarkUnknownWithObserved(t.Context(), claim, "client_disconnected", quotaplex.Vector{"requests": 1}); err != nil {
		t.Fatalf("MarkUnknownWithObserved: %v", err)
	}

	meH := NewMeHandler(MeHandlerConfig{
		Connected: bFix.h,
		Store:     bFix.h.Store,
		Tenant:    bFix.h.Tenant,
		Now:       func() time.Time { return now },
	})
	view := func() MeBudgetsResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/me/budgets", nil)
		req = req.WithContext(context.WithValue(req.Context(), keyWIFIdentity, aliceID))
		rec := httptest.NewRecorder()
		meH.GetBudgets(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /me/budgets: status=%d body=%s", rec.Code, rec.Body.String())
		}
		var resp MeBudgetsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Budgets) != 1 {
			t.Fatalf("expected 1 budget, got %+v", resp.Budgets)
		}
		return resp
	}
	resp := view()
	b := resp.Budgets[0]
	if b.Held == nil || *b.Held != "1" || b.UnknownHeld == nil || *b.UnknownHeld != "1" || b.UnknownAttempts != 1 {
		t.Fatalf("expected held=1, unknown_held=1, unknown_attempts=1, got %+v", b)
	}
	// Attempts of an earlier release may be missing until the first audit is done.
	if !resp.UnknownIncomplete {
		t.Fatal("figures from an unaudited list were shown as complete")
	}
	worker, err := quotaplex.NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	if audit, err := worker.AuditAttempts(t.Context(), "tenant"); err != nil || !audit.Complete {
		t.Fatalf("%+v %v", audit, err)
	}
	if resp = view(); resp.UnknownIncomplete || resp.Budgets[0].UnknownAttempts != 1 {
		t.Fatalf("%+v", resp)
	}
}
