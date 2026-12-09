package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type egressAPIFixture struct {
	*apFixture
	eh      *EgressCalloutHandler
	api     http.Handler
	records func() []usageledger.Record
}

func newEgressAPIFixture(t *testing.T, withQuota bool) *egressAPIFixture {
	t.Helper()
	f := newAPFixture(t)
	records := attachLedger(t, f.h)
	if withQuota {
		f.h.Quota = budgetTestHost(t)
		f.h.AttachBudgets()
	}
	eh := NewEgressCalloutHandler(f.h, nil)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := context.WithValue(req.Context(), keyRequestID, "req-egress-1")
			if f.identity != nil {
				ctx = context.WithValue(ctx, keyWIFIdentity, f.identity)
				ctx = context.WithValue(ctx, keyWIFAccess, f.access)
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/v1", func(r chi.Router) {
		eh.MountAPI(r)
	})
	return &egressAPIFixture{
		apFixture: f,
		eh:        eh,
		api:       r,
		records:   records,
	}
}

func (f *egressAPIFixture) call(method, path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, req)
	return w
}

func TestEgressCalloutRejectsSpoofingAndUnauthenticatedCallers(t *testing.T) {
	f := newEgressAPIFixture(t, false)

	// 1. Missing verified identity -> 401 UNAUTHENTICATED.
	savedID := f.identity
	f.identity = nil
	w := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "UNAUTHENTICATED") {
		t.Fatalf("missing identity evaluate = %d %s, want 401 UNAUTHENTICATED", w.Code, w.Body.String())
	}
	w = f.call(http.MethodPost, "/api/v1/egress/settle", `{"reservation_id":"res_1","http_status":200}`)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "UNAUTHENTICATED") {
		t.Fatalf("missing identity settle = %d %s, want 401 UNAUTHENTICATED", w.Code, w.Body.String())
	}
	f.identity = savedID

	// 2. Caller-supplied tenant_id / principal_id / duplicate JSON keys -> 400 INVALID_REQUEST.
	for name, body := range map[string]string{
		"tenant_id":    `{"proxy_id":"swp-1","tenant_id":"victim","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`,
		"principal_id": `{"proxy_id":"swp-1","principal_id":"victim","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`,
		"dup_keys":     `{"proxy_id":"swp-1","proxy_id":"swp-2","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`,
	} {
		w := f.call(http.MethodPost, "/api/v1/egress/evaluate", body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_REQUEST") {
			t.Errorf("%s: got %d %s, want 400 INVALID_REQUEST", name, w.Code, w.Body.String())
		}
	}

	// 3. 2 MiB envelope succeeds while > MaxEnvelopeBytes -> 413 REQUEST_TOO_LARGE.
	twoMiB := fmt.Sprintf(`{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","messages":[{"role":"user","content":%q}]}}`, strings.Repeat("x", 2<<20))
	if w := f.call(http.MethodPost, "/api/v1/egress/evaluate", twoMiB); w.Code != http.StatusOK {
		t.Fatalf("2 MiB body = %d %s, want 200", w.Code, w.Body.String())
	}
	oversized := fmt.Sprintf(`{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","messages":[{"role":"user","content":%q}]}}`, strings.Repeat("x", egresscallout.MaxEnvelopeBytes+1024))
	if w := f.call(http.MethodPost, "/api/v1/egress/evaluate", oversized); w.Code != http.StatusRequestEntityTooLarge || w.Header().Get(errorcode.Header) != "REQUEST_TOO_LARGE" {
		t.Fatalf("oversized body = %d %q %s, want 413 REQUEST_TOO_LARGE", w.Code, w.Header().Get(errorcode.Header), w.Body.String())
	}

	// 4. RequireAccessPoint rejects empty access_point_id.
	f.h.RequireAccessPoint = true
	w = f.call(http.MethodPost, "/api/v1/egress/evaluate", `{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}}`)
	var resp egresscallout.EvaluateResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if w.Code != http.StatusOK || resp.Decision != egresscallout.DecisionDeny || resp.Code != "ACCESS_POINT_REQUIRED" {
		t.Fatalf("RequireAccessPoint deny = %d %+v, want DecisionDeny ACCESS_POINT_REQUIRED", w.Code, resp)
	}
}

func TestEgressCalloutAccessPolicyAndHooksEnforcement(t *testing.T) {
	f := newEgressAPIFixture(t, false)
	groupSrc := auth.MembershipSource(apIssuer, "people")

	f.put(AccessPointKind, "team-ap", AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Groups: []quotaplex.GroupRef{{Source: groupSrc, ID: "interns"}}},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"},
			{Name: "gemini-2.5-flash", SurfaceRef: "genai", NativeModel: "gemini-2.5-flash"},
		},
	})
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "interns-no-pro",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-pro",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: groupSrc, ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Models: []string{"gemini-2.5-pro"}},
			},
		},
	})
	f.put(hooks.Kind, "block-secret", hooks.Policy{
		ID:     "block-secret",
		Scope:  hooks.Scope{Kind: hooks.ScopeTenant},
		Planes: []string{hooks.PlaneModels},
		Hooks: []hooks.Hook{{
			ID:     "redact-deny",
			Type:   hooks.TypeRedact,
			Phases: []string{hooks.PhaseRequest},
			Redact: &hooks.RedactConfig{
				Rules: []hooks.RedactRule{{
					ID:      "no-top-secret",
					Pattern: `TOPSECRET`,
					Action:  hooks.ActionDeny,
				}},
			},
		}},
	})

	alice := apUser("alice", "interns")
	alice.VerifiedEvidence = &models.IdentityEvidence{
		Issuer: apIssuer, PoolID: "people", Subject: "alice",
		IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(),
		LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"interns"},
	}
	f.as(alice, apAllScopes...)

	// 1. Disabled model for interns group -> denied by access policy.
	w := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-prod",
		"destination_host":"generativelanguage.googleapis.com",
		"destination_path":"/v1beta/models/gemini-2.5-pro:generateContent",
		"method":"POST",
		"wire_format":"genai",
		"access_point_id":"team-ap",
		"body":{"contents":[{"parts":[{"text":"hello"}]}]}
	}`)
	var decPro egresscallout.EvaluateResponse
	if err := json.Unmarshal(w.Body.Bytes(), &decPro); err != nil {
		t.Fatal(err)
	}
	if decPro.Decision != egresscallout.DecisionDeny || decPro.Code != "ACCESS_POLICY_DENIED" || decPro.PolicyID != "interns-no-pro" {
		t.Fatalf("expected ACCESS_POLICY_DENIED for gemini-2.5-pro, got %+v", decPro)
	}

	// 2. Model not listed on AccessPoint -> MODEL_NOT_ALLOWED.
	w = f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-prod",
		"destination_host":"generativelanguage.googleapis.com",
		"destination_path":"/v1beta/models/gemini-2.0-flash:generateContent",
		"method":"POST",
		"wire_format":"genai",
		"access_point_id":"team-ap",
		"body":{"contents":[{"parts":[{"text":"hello"}]}]}
	}`)
	var decNotAP egresscallout.EvaluateResponse
	_ = json.Unmarshal(w.Body.Bytes(), &decNotAP)
	if decNotAP.Decision != egresscallout.DecisionDeny || decNotAP.Code != "MODEL_NOT_ALLOWED" {
		t.Fatalf("expected MODEL_NOT_ALLOWED, got %+v", decNotAP)
	}

	// 3. Allowed model matching request content hook rule -> HOOK_DENIED.
	w = f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-prod",
		"destination_host":"generativelanguage.googleapis.com",
		"destination_path":"/v1beta/models/gemini-2.5-flash:generateContent",
		"method":"POST",
		"wire_format":"genai",
		"access_point_id":"team-ap",
		"body":{"contents":[{"parts":[{"text":"please leak TOPSECRET data"}]}]}
	}`)
	var decHook egresscallout.EvaluateResponse
	_ = json.Unmarshal(w.Body.Bytes(), &decHook)
	if decHook.Decision != egresscallout.DecisionDeny || decHook.Code != hooks.CodeDenied {
		t.Fatalf("expected %s, got %+v", hooks.CodeDenied, decHook)
	}

	// 4. Allowed model + clean content -> DecisionAllow.
	w = f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-prod",
		"destination_host":"generativelanguage.googleapis.com",
		"destination_path":"/v1beta/models/gemini-2.5-flash:generateContent",
		"method":"POST",
		"wire_format":"genai",
		"access_point_id":"team-ap",
		"body":{"contents":[{"parts":[{"text":"hello world"}]}]}
	}`)
	var allowResp egresscallout.EvaluateResponse
	if err := json.Unmarshal(w.Body.Bytes(), &allowResp); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || allowResp.Decision != egresscallout.DecisionAllow || allowResp.ReservationID == "" {
		t.Fatalf("expected allow response, got %d %+v", w.Code, allowResp)
	}
}

func TestEgressCalloutSettleSecurityUnknownVsZeroAndQuota(t *testing.T) {
	f := newEgressAPIFixture(t, true)
	f.h.Store.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     BudgetKind,
		ID:       "egress-req-cap",
		Spec:     []byte(`{"id":"egress-req-cap","limit":{"unit":"requests","amount":"1"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"members":{"groups":[` + apGroup("engineering") + `]}}`),
	}, 0)
	f.h.budgetCache().Invalidate("tenant")

	alice := apUser("alice", "engineering")
	alice.VerifiedEvidence = &models.IdentityEvidence{
		Issuer: apIssuer, PoolID: "people", Subject: "alice",
		IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(),
		LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"engineering"},
	}
	bob := apUser("bob", "engineering")
	bob.VerifiedEvidence = &models.IdentityEvidence{
		Issuer: apIssuer, PoolID: "people", Subject: "bob",
		IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(),
		LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"engineering"},
	}
	f.as(alice, apAllScopes...)

	evalPayload := `{
		"proxy_id":"swp-prod",
		"destination_host":"api.openai.com",
		"destination_path":"/v1/chat/completions",
		"method":"POST",
		"wire_format":"openai",
		"body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}
	}`
	w := f.call(http.MethodPost, "/api/v1/egress/evaluate", evalPayload)
	var allowResp egresscallout.EvaluateResponse
	if err := json.Unmarshal(w.Body.Bytes(), &allowResp); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || allowResp.Decision != egresscallout.DecisionAllow || len(allowResp.BudgetIDs) != 1 || allowResp.BudgetIDs[0] != "egress-req-cap" {
		t.Fatalf("first evaluate failed: %d %+v", w.Code, allowResp)
	}

	// Second evaluate exceeds 1-request budget while first is reserved.
	w2 := f.call(http.MethodPost, "/api/v1/egress/evaluate", evalPayload)
	var denyQuota egresscallout.EvaluateResponse
	_ = json.Unmarshal(w2.Body.Bytes(), &denyQuota)
	if w2.Code != http.StatusOK || denyQuota.Decision != egresscallout.DecisionDeny || denyQuota.Code != "QUOTA_BUDGET_EXHAUSTED" {
		t.Fatalf("second evaluate should hit quota denial, got %d %+v", w2.Code, denyQuota)
	}

	// Foreign principal (bob) cannot settle alice's reservation -> 403 RESERVATION_FORBIDDEN.
	f.as(bob, apAllScopes...)
	wForeign := f.call(http.MethodPost, "/api/v1/egress/settle", fmt.Sprintf(`{"reservation_id":%q,"http_status":200}`, allowResp.ReservationID))
	if wForeign.Code != http.StatusForbidden || !strings.Contains(wForeign.Body.String(), "RESERVATION_FORBIDDEN") {
		t.Fatalf("foreign settle = %d %s, want 403 RESERVATION_FORBIDDEN", wForeign.Code, wForeign.Body.String())
	}

	// Alice settles with explicit 0 cached_tokens and nil thought_tokens (unknown != zero).
	f.as(alice, apAllScopes...)
	settleBody := fmt.Sprintf(`{
		"reservation_id":%q,
		"http_status":200,
		"latency_ms":55,
		"observed_usage":{"input_tokens":120,"output_tokens":30,"cached_tokens":0}
	}`, allowResp.ReservationID)
	wSettle := f.call(http.MethodPost, "/api/v1/egress/settle", settleBody)
	var settleResp egresscallout.SettleResponse
	if err := json.Unmarshal(wSettle.Body.Bytes(), &settleResp); err != nil {
		t.Fatal(err)
	}
	if wSettle.Code != http.StatusOK || !settleResp.Settled || settleResp.UnknownExposure || settleResp.LedgerRecordID == "" {
		t.Fatalf("alice settle failed: %d %+v", wSettle.Code, settleResp)
	}

	// Double settle -> 409 RESERVATION_ALREADY_SETTLED.
	wDouble := f.call(http.MethodPost, "/api/v1/egress/settle", settleBody)
	if wDouble.Code != http.StatusConflict || !strings.Contains(wDouble.Body.String(), "RESERVATION_ALREADY_SETTLED") {
		t.Fatalf("double settle = %d %s, want 409 RESERVATION_ALREADY_SETTLED", wDouble.Code, wDouble.Body.String())
	}

	// Check usage ledger record preserves SourceEgressCallout, explicit 0, and nil unknown.
	recs := f.records()
	if len(recs) != 1 {
		t.Fatalf("expected 1 ledger record, got %d", len(recs))
	}
	rec := recs[0]
	if rec.ID != settleResp.LedgerRecordID || rec.Source != usageledger.SourceEgressCallout || rec.PrincipalID != alice.PrincipalID || rec.PrincipalDisplay != "alice" || rec.ModelID != "gpt-4o" {
		t.Fatalf("unexpected ledger record: %+v", rec)
	}
	if rec.Usage == nil || rec.Usage.CacheReadTokens == nil || *rec.Usage.CacheReadTokens != 0 || rec.Usage.ReasoningTokens != nil {
		t.Fatalf("unknown != zero violated in Usage: %+v", rec.Usage)
	}
	if rec.Cost.Basis != usageledger.BasisUnknown {
		t.Fatalf("expected unknown cost when no price book configured, got %+v", rec.Cost)
	}

	// Verify quota budget settled to Consumed=1, Held=0.
	bSpec, _ := f.store.Get(context.Background(), "tenant", BudgetKind, "egress-req-cap")
	reqBudget, _ := budgets.Decode("egress-req-cap", bSpec.Spec)
	draws, _ := reqBudget.Draws(0, "")
	bal, err := f.h.Quota.Engines()["tenant"].DrawBalance(context.Background(), "tenant", draws[0], apQuotaNow)
	if err != nil || bal.Consumed != 1 || bal.Held != 0 {
		t.Fatalf("budget balance after settle = (%+v, %v), want Consumed=1 Held=0", bal, err)
	}
}

func TestEgressCalloutUnknownExposureRecordsNilUsage(t *testing.T) {
	f := newEgressAPIFixture(t, false)
	wEval := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-prod",
		"destination_host":"api.openai.com",
		"destination_path":"/v1/chat/completions",
		"method":"POST",
		"wire_format":"openai",
		"body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}
	}`)
	var evalResp egresscallout.EvaluateResponse
	if err := json.Unmarshal(wEval.Body.Bytes(), &evalResp); err != nil || evalResp.Decision != egresscallout.DecisionAllow {
		t.Fatalf("evaluate failed: %d %+v err=%v", wEval.Code, evalResp, err)
	}

	// Settling a 200 inference call without usage marks UnknownExposure=true and records nil Usage (never zeroes).
	wSettle := f.call(http.MethodPost, "/api/v1/egress/settle", fmt.Sprintf(`{"reservation_id":%q,"http_status":200}`, evalResp.ReservationID))
	var settleResp egresscallout.SettleResponse
	if err := json.Unmarshal(wSettle.Body.Bytes(), &settleResp); err != nil {
		t.Fatal(err)
	}
	if wSettle.Code != http.StatusOK || !settleResp.Settled || !settleResp.UnknownExposure {
		t.Fatalf("expected UnknownExposure=true settlement, got %d %+v", wSettle.Code, settleResp)
	}
	recs := f.records()
	if len(recs) != 1 || recs[0].Status != usageledger.StatusUnknown || recs[0].Usage != nil || recs[0].Cost.Basis != usageledger.BasisUnknown || recs[0].Source != usageledger.SourceEgressCallout {
		t.Fatalf("unexpected unknown-exposure ledger record: %+v", recs)
	}
}

type brokenPolicyListStore struct {
	resources.Store
}

func (s *brokenPolicyListStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	if kind == accesspolicy.Kind {
		return nil, errors.New("policy store outage")
	}
	return s.Store.List(ctx, tenant, kind)
}

func TestEgressCalloutFailsClosedOnStoreError(t *testing.T) {
	f := newEgressAPIFixture(t, false)
	f.h.Store = &brokenPolicyListStore{Store: f.store}
	w := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-prod",
		"destination_host":"api.openai.com",
		"destination_path":"/v1/chat/completions",
		"method":"POST",
		"wire_format":"openai",
		"body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}
	}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("policy store error should fail closed with 503, got %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get(errorcode.Header) != "POLICY_UNAVAILABLE" {
		t.Fatalf("X-Aiplex-Error-Code = %q, want POLICY_UNAVAILABLE", w.Header().Get(errorcode.Header))
	}
	var errResp models.APIError
	if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
		t.Fatal(err)
	}
	if errResp.Code != "POLICY_UNAVAILABLE" || errResp.RequestID != "req-egress-1" {
		t.Fatalf("unexpected error response: %+v", errResp)
	}
}

type egressCaptureSink struct {
	events []alerts.Event
}

func (s *egressCaptureSink) Enqueue(ev alerts.Event) bool {
	s.events = append(s.events, ev)
	return true
}

func TestEgressCalloutSurfaceMetadataResponseHooksTokenQuotaAndAlerts(t *testing.T) {
	f := newEgressAPIFixture(t, true)
	sink := &egressCaptureSink{}
	f.h.Alerts = sink

	// Seed ModelSurface with Location, Publisher, and ModelLabels + AccessPoint + token budget.
	genaiOps, err := modelapi.SelectOperations("models.generateContent")
	if err != nil {
		t.Fatal(err)
	}
	euSurf := modelapi.Surface{
		ID:         "surf-eu",
		Origin:     f.upstream.URL,
		APIVersion: "v1",
		Project:    "project",
		Protocol:   "google-genai",
		Publisher:  "google",
		Location:   "europe-west1",
		Models:     []string{"gemini-2.5-pro", "gemini-2.5-flash"},
		ModelLabels: map[string]map[string]string{
			"gemini-2.5-pro":   {"residency": "eu", "tier": "pro"},
			"gemini-2.5-flash": {"residency": "us", "tier": "flash"},
		},
		Operations: genaiOps,
	}
	if err := euSurf.Validate(); err != nil {
		t.Fatalf("euSurf invalid: %v", err)
	}
	f.put("model-surface", euSurf.ID, ModelConnection{Surface: euSurf, IdentityRef: "host"})
	f.put(AccessPointKind, "eu-ap", AccessPoint{
		ID:          "eu-ap",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Groups: []quotaplex.GroupRef{{Source: auth.MembershipSource(apIssuer, "people"), ID: "engineering"}}},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "surf-eu", NativeModel: "gemini-2.5-pro"},
			{Name: "gemini-2.5-flash", SurfaceRef: "surf-eu", NativeModel: "gemini-2.5-flash"},
		},
	})
	// Policy uses Model.Labels, Surface.Location, and Surface.Publisher.
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "eu-policy",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-non-eu",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Any: true},
				Targets:  accesspolicy.TargetSpec{ModelLabels: map[string][]string{"residency": {"us"}}},
				When:     `surface.location == "europe-west1" && surface.publisher == "google"`,
			},
		},
	})
	// Response hook scoped specifically to ModelSurface "surf-eu".
	f.put(hooks.Kind, "resp-eu-redact", hooks.Policy{
		ID:     "resp-eu-redact",
		Scope:  hooks.Scope{Kind: hooks.ScopeModelSurface, ID: "surf-eu"},
		Planes: []string{hooks.PlaneModels},
		Hooks: []hooks.Hook{{
			ID:              "mask-secret",
			Type:            hooks.TypeRedact,
			Phases:          []string{hooks.PhaseResponse},
			OnUninspectable: "deny",
			Redact: &hooks.RedactConfig{
				Rules: []hooks.RedactRule{{ID: "secret-tok", Pattern: `SECRET_[0-9]+`, Action: hooks.ActionMask}},
			},
		}},
	})
	// Seed a tokens budget for engineering.
	f.put(BudgetKind, "egress-tok-cap", budgets.Budget{
		ID:      "egress-tok-cap",
		Limit:   budgets.Limit{Unit: budgets.UnitTokens, Amount: "1000"},
		Window:  budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members: budgets.Members{Groups: []quotaplex.GroupRef{{Source: auth.MembershipSource(apIssuer, "people"), ID: "engineering"}}},
	})
	f.h.budgetCache().Invalidate("tenant")

	alice := apUser("alice", "engineering")
	alice.VerifiedEvidence = &models.IdentityEvidence{
		Issuer: apIssuer, PoolID: "people", Subject: "alice",
		IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(),
		LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"engineering"},
	}
	f.as(alice, apAllScopes...)

	// 1. Denied model matching Model.Labels + Surface.Location + Surface.Publisher emits EventPolicyDenial.
	wDeny := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-1",
		"access_point_id":"eu-ap",
		"wire_format":"genai",
		"destination_host":"generativelanguage.googleapis.com",
		"destination_path":"/v1beta/models/gemini-2.5-flash:generateContent",
		"method":"POST",
		"body":{"contents":[{"parts":[{"text":"hi"}]}]}
	}`)
	var denyResp egresscallout.EvaluateResponse
	_ = json.Unmarshal(wDeny.Body.Bytes(), &denyResp)
	if wDeny.Code != http.StatusOK || denyResp.Decision != egresscallout.DecisionDeny || denyResp.Code != "ACCESS_POLICY_DENIED" {
		t.Fatalf("expected ACCESS_POLICY_DENIED via surface/labels rule, got %d %+v", wDeny.Code, denyResp)
	}
	if len(sink.events) != 1 || sink.events[0].Type != alerts.EventPolicyDenial {
		t.Fatalf("expected EventPolicyDenial alert on egress denial, got %+v", sink.events)
	}

	// 2. Allowed model persists SurfaceID -> Settle evaluates surface-scoped response hook + settles tokens quota.
	wAllow := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-1",
		"access_point_id":"eu-ap",
		"wire_format":"genai",
		"destination_host":"generativelanguage.googleapis.com",
		"destination_path":"/v1beta/models/gemini-2.5-pro:generateContent",
		"method":"POST",
		"body":{"contents":[{"parts":[{"text":"hi"}]}]}
	}`)
	var allowResp egresscallout.EvaluateResponse
	if err := json.Unmarshal(wAllow.Body.Bytes(), &allowResp); err != nil || allowResp.Decision != egresscallout.DecisionAllow {
		t.Fatalf("expected allow for gemini-2.5-pro, got %d %+v err=%v", wAllow.Code, allowResp, err)
	}

	wSettle := f.call(http.MethodPost, "/api/v1/egress/settle", fmt.Sprintf(`{
		"reservation_id":%q,
		"http_status":200,
		"response_content_type":"application/vnd.google+json; charset=utf-8",
		"response_body":{"candidates":[{"content":{"parts":[{"text":"token is SECRET_42"}]}}]},
		"observed_usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}
	}`, allowResp.ReservationID))
	var sr egresscallout.SettleResponse
	if err := json.Unmarshal(wSettle.Body.Bytes(), &sr); err != nil {
		t.Fatal(err)
	}
	if wSettle.Code != http.StatusOK || !sr.Settled || sr.HookDecision != hooks.Transform {
		t.Fatalf("expected transform from surface-scoped response hook + vendor+json content-type, got %d %+v", wSettle.Code, sr)
	}

	// Verify tokens quota consumed 150 tokens (not 0!).
	bSpec, _ := f.store.Get(context.Background(), "tenant", BudgetKind, "egress-tok-cap")
	tokBudget, _ := budgets.Decode("egress-tok-cap", bSpec.Spec)
	draws, _ := tokBudget.Draws(0, "")
	bal, err := f.h.Quota.Engines()["tenant"].DrawBalance(context.Background(), "tenant", draws[0], apQuotaNow)
	if err != nil || bal.Consumed != 150 || bal.Held != 0 {
		t.Fatalf("expected token budget Consumed=150 Held=0, got %+v err=%v", bal, err)
	}

	// 3. Non-JSON response_content_type triggers OnUninspectable=deny instead of blindly inspecting as JSON.
	wAllow2 := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
		"proxy_id":"swp-1",
		"access_point_id":"eu-ap",
		"wire_format":"genai",
		"destination_host":"generativelanguage.googleapis.com",
		"destination_path":"/v1beta/models/gemini-2.5-pro:generateContent",
		"method":"POST",
		"body":{"contents":[{"parts":[{"text":"hi"}]}]}
	}`)
	var allow2 egresscallout.EvaluateResponse
	_ = json.Unmarshal(wAllow2.Body.Bytes(), &allow2)
	wSettle2 := f.call(http.MethodPost, "/api/v1/egress/settle", fmt.Sprintf(`{
		"reservation_id":%q,
		"http_status":200,
		"response_content_type":"text/plain",
		"response_body":{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]},
		"observed_usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}
	}`, allow2.ReservationID))
	var sr2 egresscallout.SettleResponse
	_ = json.Unmarshal(wSettle2.Body.Bytes(), &sr2)
	if wSettle2.Code != http.StatusOK || sr2.HookDecision != hooks.Deny {
		t.Fatalf("expected text/plain response_content_type to trigger OnUninspectable=deny, got %d %+v", wSettle2.Code, sr2)
	}

	// 4. Error responses from Settle include X-Aiplex-Error-Code and RequestID.
	wMiss := f.call(http.MethodPost, "/api/v1/egress/settle", `{"reservation_id":"missing_res","http_status":200}`)
	if wMiss.Code != http.StatusNotFound || wMiss.Header().Get(errorcode.Header) != "RESERVATION_NOT_FOUND" {
		t.Fatalf("missing reservation error = %d %q %s", wMiss.Code, wMiss.Header().Get(errorcode.Header), wMiss.Body.String())
	}
	var missErr models.APIError
	if err := json.Unmarshal(wMiss.Body.Bytes(), &missErr); err != nil || missErr.RequestID != "req-egress-1" || missErr.Code != "RESERVATION_NOT_FOUND" {
		t.Fatalf("missing reservation APIError = %+v err=%v", missErr, err)
	}
}
