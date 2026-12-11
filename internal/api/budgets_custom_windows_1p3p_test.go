package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
)

func TestBudgetAPICustomTumblingAnchorAndPrefixValidation(t *testing.T) {
	b := budgetAPINew(t, true)
	anchor := "2026-03-10T06:00:00Z"

	invalidCases := map[string]struct {
		id, body, field string
	}{
		"non_utc_anchor": {
			id:    "bad-tz",
			body:  `{"id":"bad-tz","limit":{"unit":"requests","amount":"5"},"window":{"kind":"tumbling","hours":24,"anchor":"2026-03-10T06:00:00+02:00"}}`,
			field: "window/anchor",
		},
		"lowercase_z_anchor": {
			id:    "bad-z",
			body:  `{"id":"bad-z","limit":{"unit":"requests","amount":"5"},"window":{"kind":"tumbling","hours":24,"anchor":"2026-03-10T06:00:00z"}}`,
			field: "window/anchor",
		},
		"whitespace_anchor": {
			id:    "bad-ws",
			body:  `{"id":"bad-ws","limit":{"unit":"requests","amount":"5"},"window":{"kind":"tumbling","hours":24,"anchor":" 2026-03-10T06:00:00Z"}}`,
			field: "window/anchor",
		},
		"year_zero_anchor": {
			id:    "bad-yr",
			body:  `{"id":"bad-yr","limit":{"unit":"requests","amount":"5"},"window":{"kind":"tumbling","hours":24,"anchor":"0000-01-01T00:00:00Z"}}`,
			field: "window/anchor",
		},
		"calendar_with_anchor": {
			id:    "bad-cal",
			body:  `{"id":"bad-cal","limit":{"unit":"requests","amount":"5"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC","anchor":"` + anchor + `"}}`,
			field: "window/anchor",
		},
		"rolling_with_anchor": {
			id:    "bad-roll",
			body:  `{"id":"bad-roll","limit":{"unit":"requests","amount":"5"},"window":{"kind":"rolling","hours":5,"anchor":"` + anchor + `"}}`,
			field: "window/anchor",
		},
		"multi_window_rolling_with_anchor": {
			id:    "bad-multi",
			body:  `{"id":"bad-multi","windows":[{"id":"w5h","limit":{"unit":"requests","amount":"5"},"window":{"kind":"rolling","hours":5,"anchor":"` + anchor + `"}}]}`,
			field: "windows/0/window/anchor",
		},
		"invalid_surface_id": {
			id:    "bad-surf",
			body:  `{"id":"bad-surf","limit":{"unit":"requests","amount":"5"},"window":{"kind":"tumbling","hours":1},"members":{"principals":["alice"],"surfaces":["bad/surface"]}}`,
			field: "members/surfaces/0",
		},
		"regex_prefix": {
			id:    "bad-pref",
			body:  `{"id":"bad-pref","limit":{"unit":"requests","amount":"5"},"window":{"kind":"tumbling","hours":1},"members":{"principals":["alice"],"model_prefixes":["gemini-*"]}}`,
			field: "members/model_prefixes/0",
		},
		"duplicate_prefix": {
			id:    "bad-dup",
			body:  `{"id":"bad-dup","limit":{"unit":"requests","amount":"5"},"window":{"kind":"tumbling","hours":1},"members":{"principals":["alice"],"model_prefixes":["gemini-","gemini-"]}}`,
			field: "members/model_prefixes/1",
		},
	}

	for name, tc := range invalidCases {
		w := b.call(http.MethodPut, "/api/v1/budgets/"+tc.id, tc.body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d %s, want 400", name, w.Code, w.Body.String())
		}
		var apiErr models.APIError
		if err := json.Unmarshal(w.Body.Bytes(), &apiErr); err != nil {
			t.Fatalf("%s: unmarshal error: %v", name, err)
		}
		if apiErr.Code != "INVALID_SPEC" || apiErr.Details["field"] != tc.field {
			t.Fatalf("%s: got code=%q details=%+v, want INVALID_SPEC field=%q", name, apiErr.Code, apiErr.Details, tc.field)
		}
	}

	// Over 128 surfaces / model_prefixes fails 400 INVALID_SPEC with field.
	many := make([]string, budgets.MaxSurfaceSelectors+1)
	for i := range many {
		many[i] = "s-" + strings.Repeat("a", 3) + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	overSurfacesBody, _ := json.Marshal(budgets.Budget{
		ID:      "over-surf",
		Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "5"},
		Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 1},
		Members: budgets.Members{Principals: []string{"alice"}, Surfaces: many},
	})
	if w := b.call(http.MethodPut, "/api/v1/budgets/over-surf", string(overSurfacesBody)); w.Code != 400 || !strings.Contains(w.Body.String(), `"field":"members/surfaces"`) {
		t.Fatalf("expected members/surfaces cap error, got %d %s", w.Code, w.Body.String())
	}

	// Valid multi-window custom-anchored budget with surfaces and model_prefixes saves cleanly.
	reset9 := 9
	good := budgets.Budget{
		ID:            "good-1p",
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "seat",
		CounterScope:  budgets.CounterScopeBudget,
		Precedence:    10,
		Members: budgets.Members{
			Groups:        []quotaplex.GroupRef{{Source: auth.MembershipSource(apIssuer, "people"), ID: "platform-eng"}},
			Surfaces:      []string{"vertex-shared"},
			ModelPrefixes: []string{"gemini-"},
		},
		Windows: []budgets.WindowSpec{
			{ID: "w5h", Limit: budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "10.00"}, Window: budgets.Window{Kind: budgets.WindowRolling, Hours: 5}},
			{ID: "w14d", Limit: budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "50.00"}, Window: budgets.Window{Kind: budgets.WindowTumbling, Hours: 14 * 24, Anchor: anchor}},
			{ID: "monthly", Limit: budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "200.00"}, Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC", DayOfMonth: 15, ResetHour: &reset9}},
		},
	}
	rawGood, _ := json.Marshal(good)
	if w := b.call(http.MethodPut, "/api/v1/budgets/good-1p", string(rawGood)); w.Code != http.StatusOK {
		t.Fatalf("valid custom budget failed: %d %s", w.Code, w.Body.String())
	}

	// CounterScopeOverrideGroup rejects mismatched tumbling anchor on PUT.
	og1 := budgets.Budget{
		ID:            "og-a",
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "og-uniform",
		CounterScope:  budgets.CounterScopeOverrideGroup,
		Precedence:    10,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "5"},
		Window:        budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
		Members:       budgets.Members{Principals: []string{"alice"}},
	}
	rawOG1, _ := json.Marshal(og1)
	if w := b.call(http.MethodPut, "/api/v1/budgets/og-a", string(rawOG1)); w.Code != http.StatusOK {
		t.Fatalf("og-a put failed: %d %s", w.Code, w.Body.String())
	}
	og2 := og1
	og2.ID = "og-b"
	og2.Precedence = 20
	og2.Window.Anchor = "2026-03-02T00:00:00Z"
	rawOG2, _ := json.Marshal(og2)
	if w := b.call(http.MethodPut, "/api/v1/budgets/og-b", string(rawOG2)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"field":"window"`) {
		t.Fatalf("mismatched anchor in counter_scope=override_group should fail 400 window, got %d %s", w.Code, w.Body.String())
	}
}

func TestQuotaHost1Pvs3PIsolationOnSharedSurface(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "shared-surface-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Rates:       []quotaplex.RateRule{{ID: "rate", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "requests", Rate: 1000, Interval: time.Second, Burst: 1000, Basis: "admitted"}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 20}},
	}
	cfg := QuotaHostConfig{
		MaxMembershipAge: 5 * time.Minute,
		Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "vertex-1p", TenantID: "tenant", Plane: "llmplex", ResourceID: "vertex-shared", OperationID: "models.generateContent", Model: "gemini-2.5-pro", Profile: "request-count", Provider: "vertex", ModelVersion: "gemini-2.5-pro", Meters: map[string]string{"requests": "requests"}},
			{ID: "vertex-3p", TenantID: "tenant", Plane: "llmplex", ResourceID: "vertex-shared", OperationID: "models.rawPredict", Model: "claude-opus-4-6", Profile: "request-count", Provider: "vertex", ModelVersion: "claude-opus-4-6", Meters: map[string]string{"requests": "requests"}},
			{ID: "other-1p", TenantID: "tenant", Plane: "llmplex", ResourceID: "vertex-other", OperationID: "models.generateContent", Model: "gemini-2.5-pro", Profile: "request-count", Provider: "vertex", ModelVersion: "gemini-2.5-pro", Meters: map[string]string{"requests": "requests"}},
		},
	}
	host, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	store := resources.NewMemoryStore()
	h := NewConnectedHandler(store, nil, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = host
	h.clock = func() time.Time { return now }
	h.AttachBudgets()

	// Seed surface & access point so member status checks also resolve SurfaceID via callerFacts.
	surfOps, err := modelapi.SelectOperations("models.generateContent")
	if err != nil {
		t.Fatal(err)
	}
	surf := modelapi.Surface{
		ID: "vertex-shared", Origin: "https://us-central1-aiplatform.googleapis.com", APIVersion: "v1",
		Project: "p", Publisher: "google", Location: "us-central1", Protocol: "google-genai", Models: []string{"gemini-2.5-pro", "claude-opus-4-6"}, Operations: surfOps,
	}
	if err := surf.Validate(); err != nil {
		t.Fatalf("invalid test surface: %v", err)
	}
	rawSurf, _ := json.Marshal(ModelConnection{Surface: surf})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: "model-surface", ID: "vertex-shared", Spec: rawSurf}, 0); err != nil {
		t.Fatal(err)
	}
	rawAP, _ := json.Marshal(AccessPoint{
		ID: "dev-ap", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "vertex-shared", NativeModel: "gemini-2.5-pro"},
			{Name: "claude-opus-4-6", SurfaceRef: "vertex-shared", NativeModel: "claude-opus-4-6"},
		},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: "dev-ap", Spec: rawAP}, 0); err != nil {
		t.Fatal(err)
	}

	alice := quotaHostTestIdentity(t, now, func(c map[string]any) { c["sub"] = "alice" })
	admin := quotaHostTestIdentity(t, now, func(c map[string]any) { c["sub"] = "admin" })

	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) { h.MountBudgets(r) })

	putBudget := func(b budgets.Budget) {
		raw, _ := json.Marshal(b)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/budgets/"+b.ID, strings.NewReader(string(raw)))
		ctx := context.WithValue(req.Context(), keyWIFIdentity, admin)
		ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: *admin, Roles: []models.IAMRole{models.RoleAdmin}})
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req.WithContext(ctx))
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT budget %s: %d %s", b.ID, rec.Code, rec.Body.String())
		}
	}

	putBudget(budgets.Budget{
		ID:          "cap-1p",
		DisplayName: "1P Gemini Cap",
		Limit:       budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
		Window:      budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
		Members:     budgets.Members{Principals: []string{alice.PrincipalID}, Surfaces: []string{"vertex-shared"}, ModelPrefixes: []string{"gemini-"}},
	})
	putBudget(budgets.Budget{
		ID:          "cap-3p",
		DisplayName: "3P Claude Cap",
		Limit:       budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:      budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
		Members:     budgets.Members{Principals: []string{alice.PrincipalID}, Surfaces: []string{"vertex-shared"}, ModelPrefixes: []string{"claude-"}},
	})

	callHost := func(surface, op, model, key string) error {
		r, in := quotaHostTestInvocation(alice, key, `{}`)
		in.Context.ResourceID = surface
		in.ResourceID = surface
		in.OperationID = op
		in.Model = model
		in.Target = quotaplex.Target{Provider: "vertex", ResourceID: surface, Operation: op, BillingAccount: "project", Region: "us-central1"}
		r = r.WithContext(context.WithValue(r.Context(), keyWIFAccess, &models.ResolvedAccess{
			Identity: *alice,
			Scopes:   []string{"llm:surface:" + surface + ":" + op, "llm:model:" + model},
		}))
		lease, err := host.Prepare(r.Context(), r, in)
		if err != nil {
			return err
		}
		if err := lease.BeforeDispatch(r.Context()); err != nil {
			return err
		}
		if err := lease.Observe(r.Context(), execution.Observation{Source: "upstream", ResourceID: "res-" + key, Counters: map[string]int64{"requests": 1}, Cumulative: true, Terminal: true}); err != nil {
			return err
		}
		return lease.Finish(r.Context(), execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true})
	}

	// Exhaust 3P (claude-opus-4-6 on vertex-shared).
	if err := callHost("vertex-shared", "models.rawPredict", "claude-opus-4-6", "3p-1"); err != nil {
		t.Fatalf("first 3P call failed: %v", err)
	}
	err3p := callHost("vertex-shared", "models.rawPredict", "claude-opus-4-6", "3p-2")
	se3p := quotaHostTestStatus(t, err3p, http.StatusTooManyRequests)
	if se3p.Code != "QUOTA_BUDGET_EXHAUSTED" || !strings.Contains(se3p.Message, "cap-3p") {
		t.Fatalf("expected cap-3p exhaustion, got %+v", se3p)
	}

	// 1P (gemini-2.5-pro on vertex-shared) remains completely unaffected until its own cap of 2!
	if err := callHost("vertex-shared", "models.generateContent", "gemini-2.5-pro", "1p-1"); err != nil {
		t.Fatalf("first 1P call after 3P exhaustion failed: %v", err)
	}
	if err := callHost("vertex-shared", "models.generateContent", "gemini-2.5-pro", "1p-2"); err != nil {
		t.Fatalf("second 1P call failed: %v", err)
	}
	err1p := callHost("vertex-shared", "models.generateContent", "gemini-2.5-pro", "1p-3")
	se1p := quotaHostTestStatus(t, err1p, http.StatusTooManyRequests)
	if se1p.Code != "QUOTA_BUDGET_EXHAUSTED" || !strings.Contains(se1p.Message, "cap-1p") {
		t.Fatalf("expected cap-1p exhaustion, got %+v", se1p)
	}

	// Calling gemini-2.5-pro on a different surface (vertex-other) is NOT blocked by cap-1p.
	if err := callHost("vertex-other", "models.generateContent", "gemini-2.5-pro", "other-1"); err != nil {
		t.Fatalf("other surface should not draw from vertex-shared cap-1p: %v", err)
	}

	// Plain member Alice can query status of cap-1p because callerFacts includes conn.Surface.ID.
	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/budgets/cap-1p/status", nil)
	statusCtx := context.WithValue(statusReq.Context(), keyWIFIdentity, alice)
	statusCtx = context.WithValue(statusCtx, keyWIFAccess, &models.ResolvedAccess{Identity: *alice})
	statusRec := httptest.NewRecorder()
	router.ServeHTTP(statusRec, statusReq.WithContext(statusCtx))
	if statusRec.Code != http.StatusOK || !strings.Contains(statusRec.Body.String(), `"spent":"2"`) {
		t.Fatalf("member status for surface-scoped budget = %d %s", statusRec.Code, statusRec.Body.String())
	}
}

func TestEgressCallout1Pvs3PIsolationOnSharedSurface(t *testing.T) {
	for _, order := range []string{"exhaust-3p-first", "exhaust-1p-first"} {
		t.Run(order, func(t *testing.T) {
			f := newEgressAPIFixture(t, true)
			genaiOps, err := modelapi.SelectOperations("models.generateContent")
			if err != nil {
				t.Fatal(err)
			}
			sharedSurf := modelapi.Surface{
				ID:         "vertex-shared",
				Origin:     f.upstream.URL,
				APIVersion: "v1",
				Project:    "project",
				Protocol:   "google-genai",
				Publisher:  "google",
				Location:   "us-central1",
				Models:     []string{"gemini-2.5-pro", "claude-opus-4-6"},
				Operations: genaiOps,
			}
			f.put("model-surface", sharedSurf.ID, ModelConnection{Surface: sharedSurf, IdentityRef: "host"})
			f.put(AccessPointKind, "vertex-ap", AccessPoint{
				ID:          "vertex-ap",
				CallerKinds: []string{CallerUser},
				Subjects:    AccessPointSubjects{Groups: []quotaplex.GroupRef{{Source: auth.MembershipSource(apIssuer, "people"), ID: "engineering"}}},
				Models: []AccessPointModel{
					{Name: "gemini-2.5-pro", SurfaceRef: "vertex-shared", NativeModel: "gemini-2.5-pro"},
					{Name: "claude-opus-4-6", SurfaceRef: "vertex-shared", NativeModel: "claude-opus-4-6"},
				},
			})

			groupRef := quotaplex.GroupRef{Source: auth.MembershipSource(apIssuer, "people"), ID: "engineering"}
			f.put(BudgetKind, "egress-1p", budgets.Budget{
				ID:      "egress-1p",
				Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
				Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
				Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"vertex-shared"}, ModelPrefixes: []string{"gemini-"}},
			})
			f.put(BudgetKind, "egress-3p", budgets.Budget{
				ID:      "egress-3p",
				Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
				Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
				Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"vertex-shared"}, ModelPrefixes: []string{"claude-"}},
			})
			f.h.budgetCache().Invalidate("tenant")

			alice := apUser("alice", "engineering")
			alice.VerifiedEvidence = &models.IdentityEvidence{
				Issuer: apIssuer, PoolID: "people", Subject: "alice",
				IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(),
				LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"engineering"},
			}
			f.as(alice, apAllScopes...)

			eval1P := func() egresscallout.EvaluateResponse {
				w := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
					"proxy_id":"swp-1",
					"access_point_id":"vertex-ap",
					"destination_host":"us-central1-aiplatform.googleapis.com",
					"destination_path":"/v1/projects/p/locations/us-central1/publishers/google/models/gemini-2.5-pro:generateContent",
					"method":"POST",
					"wire_format":"genai",
					"body":{"contents":[{"parts":[{"text":"hi"}]}]}
				}`)
				var resp egresscallout.EvaluateResponse
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decode 1p evaluate: %v (%s)", err, w.Body.String())
				}
				return resp
			}
			eval3P := func() egresscallout.EvaluateResponse {
				w := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
					"proxy_id":"swp-1",
					"access_point_id":"vertex-ap",
					"destination_host":"us-east5-aiplatform.googleapis.com",
					"destination_path":"/v1/projects/p/locations/us-east5/publishers/anthropic/models/claude-opus-4-6:rawPredict",
					"method":"POST",
					"wire_format":"anthropic",
					"body":{"anthropic_version":"vertex-2023-10-16","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}
				}`)
				var resp egresscallout.EvaluateResponse
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decode 3p evaluate: %v (%s)", err, w.Body.String())
				}
				return resp
			}

			if order == "exhaust-3p-first" {
				if r := eval3P(); r.Decision != egresscallout.DecisionAllow || strings.Join(r.BudgetIDs, ",") != "egress-3p" {
					t.Fatalf("first 3p eval = %+v", r)
				}
				if r := eval3P(); r.Decision != egresscallout.DecisionDeny || r.Code != "QUOTA_BUDGET_EXHAUSTED" {
					t.Fatalf("second 3p eval should be exhausted, got %+v", r)
				}
				for i := 0; i < 2; i++ {
					if r := eval1P(); r.Decision != egresscallout.DecisionAllow || strings.Join(r.BudgetIDs, ",") != "egress-1p" {
						t.Fatalf("1p call %d should succeed after 3p exhaustion, got %+v", i, r)
					}
				}
				if r := eval1P(); r.Decision != egresscallout.DecisionDeny || r.Code != "QUOTA_BUDGET_EXHAUSTED" {
					t.Fatalf("third 1p eval should be exhausted, got %+v", r)
				}
			} else {
				for i := 0; i < 2; i++ {
					if r := eval1P(); r.Decision != egresscallout.DecisionAllow || strings.Join(r.BudgetIDs, ",") != "egress-1p" {
						t.Fatalf("1p call %d = %+v", i, r)
					}
				}
				if r := eval1P(); r.Decision != egresscallout.DecisionDeny || r.Code != "QUOTA_BUDGET_EXHAUSTED" {
					t.Fatalf("third 1p eval should be exhausted, got %+v", r)
				}
				if r := eval3P(); r.Decision != egresscallout.DecisionAllow || strings.Join(r.BudgetIDs, ",") != "egress-3p" {
					t.Fatalf("3p eval should succeed after 1p exhaustion, got %+v", r)
				}
			}

			// Without an access point (unverified surface), surface-scoped budgets must never match.
			wNoAP := f.call(http.MethodPost, "/api/v1/egress/evaluate", `{
				"proxy_id":"swp-1",
				"destination_host":"generativelanguage.googleapis.com",
				"destination_path":"/v1beta/models/gemini-2.5-pro:generateContent",
				"method":"POST",
				"wire_format":"genai",
				"body":{"contents":[{"parts":[{"text":"hi"}]}]}
			}`)
			var noAPResp egresscallout.EvaluateResponse
			_ = json.Unmarshal(wNoAP.Body.Bytes(), &noAPResp)
			if noAPResp.Decision != egresscallout.DecisionAllow || len(noAPResp.BudgetIDs) != 0 {
				t.Fatalf("unverified surface matched surface-scoped budget: %+v", noAPResp)
			}
		})
	}
}

func TestLiveOverrideGroupTie409AndPreview200DiagnosticsAndResolvedWindows(t *testing.T) {
	t.Parallel()

	h := newE2EBudgetHarness(t, true)
	previewNow := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	h.clockMu.Lock()
	h.now = previewNow
	h.clockMu.Unlock()
	h.handler.clock = h.currentTime

	alice := h.identity("alice", "engineering")
	source := auth.MembershipSource("https://accounts.google.com", "people")
	engGroup := quotaplex.GroupRef{Source: source, ID: "engineering"}
	h.directory.SetGroups(alice.PrincipalID, engGroup)

	anchor14d := "2026-12-10T06:00:00Z"
	reset9 := 9
	h.putBudget(budgets.Budget{
		ID: "org-parent",
		Limit: budgets.Limit{
			Unit:   budgets.UnitRequests,
			Amount: "500",
		},
		Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
	})
	h.putBudget(budgets.Budget{
		ID:            "tier-base",
		DisplayName:   "Base Dev Tier",
		Parent:        "org-parent",
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "dev-tiers",
		CounterScope:  budgets.CounterScopeBudget,
		Precedence:    10,
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{engGroup}, Surfaces: []string{"surface"}, ModelPrefixes: []string{"gemini-"}},
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "5"},
		Window:        budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-12-01T00:00:00Z"},
	})
	h.putBudget(budgets.Budget{
		ID:            "tier-pro",
		DisplayName:   "Pro Dev Tier",
		Parent:        "org-parent",
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "dev-tiers",
		CounterScope:  budgets.CounterScopeBudget,
		Precedence:    50,
		Members:       budgets.Members{Principals: []string{alice.PrincipalID}, Surfaces: []string{"surface"}, ModelPrefixes: []string{"gemini-2.5-"}},
		Windows: []budgets.WindowSpec{
			{ID: "w5h", Limit: budgets.Limit{Unit: budgets.UnitRequests, Amount: "20"}, Window: budgets.Window{Kind: budgets.WindowRolling, Hours: 5}},
			{ID: "w14d", Limit: budgets.Limit{Unit: budgets.UnitRequests, Amount: "200"}, Window: budgets.Window{Kind: budgets.WindowTumbling, Hours: 14 * 24, Anchor: anchor14d}},
			{ID: "monthly", Limit: budgets.Limit{Unit: budgets.UnitRequests, Amount: "1000"}, Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC", DayOfMonth: 15, ResetHour: &reset9}},
		},
	})
	h.putBudget(budgets.Budget{
		ID:            "tie-a",
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "conflict-grp",
		Precedence:    40,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "10"},
		Window:        budgets.Window{Kind: budgets.WindowTumbling, Hours: 1},
		Members:       budgets.Members{Principals: []string{alice.PrincipalID}},
	})
	h.putBudget(budgets.Budget{
		ID:            "tie-b",
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "conflict-grp",
		Precedence:    40,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "20"},
		Window:        budgets.Window{Kind: budgets.WindowTumbling, Hours: 1},
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{engGroup}},
	})

	// 1. Live QuotaHost admission MUST fail closed with 409 QUOTA_BUDGET_AMBIGUOUS on equal-precedence tie.
	liveErr := h.executeRequest(alice, "gemini-2.5-flash", "live-tie-check")
	se := quotaHostTestStatus(t, liveErr, http.StatusConflict)
	if se.Code != "QUOTA_BUDGET_AMBIGUOUS" {
		t.Fatalf("expected 409 QUOTA_BUDGET_AMBIGUOUS, got %+v", se)
	}

	// 2. POST /api/v1/budgets/preview MUST return HTTP 200 with full diagnostics and resolved windows.
	admin := h.identity("admin-user")
	rec := h.callAPI(admin, []models.IAMRole{models.RoleAdmin}, http.MethodPost, "/api/v1/budgets/preview", BudgetPreviewRequest{
		Subject: BudgetPreviewSubject{
			Principal: alice.PrincipalID,
			Groups:    []quotaplex.GroupRef{engGroup},
		},
		Plane:   budgets.PlaneModels,
		Surface: "surface",
		Model:   "gemini-2.5-flash",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview returned %d: %s", rec.Code, rec.Body.String())
	}
	var out BudgetPreview
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if out.Surface != "surface" {
		t.Fatalf("expected echoed surface='surface', got %q", out.Surface)
	}
	if len(out.Conflicts) != 1 || out.Conflicts[0].OverrideGroup != "conflict-grp" || out.Conflicts[0].Precedence != 40 || strings.Join(out.Conflicts[0].BudgetIDs, ",") != "tie-a,tie-b" {
		t.Fatalf("unexpected conflicts: %+v", out.Conflicts)
	}
	if len(out.Superseded) != 1 || out.Superseded[0].ID != "tier-base" || out.Superseded[0].WinnerID != "tier-pro" || out.Superseded[0].WinnerPrecedence != 50 {
		t.Fatalf("unexpected superseded: %+v", out.Superseded)
	}
	if len(out.OverrideGroups) != 2 {
		t.Fatalf("expected 2 override_group outcomes, got %+v", out.OverrideGroups)
	}
	hasAmbiguousNote := false
	for _, note := range out.Notes {
		if strings.Contains(note, "a real request would be refused with 409 QUOTA_BUDGET_AMBIGUOUS:") {
			hasAmbiguousNote = true
		}
	}
	if !hasAmbiguousNote {
		t.Fatalf("missing 409 QUOTA_BUDGET_AMBIGUOUS warning note: %+v", out.Notes)
	}

	// Verify tier-pro resolved windows (5h rolling + 14d anchored tumbling + monthly day-15).
	var proDraw *BudgetPreviewDraw
	var gotDrawIDs []string
	for i := range out.Draws {
		gotDrawIDs = append(gotDrawIDs, out.Draws[i].ID)
		if out.Draws[i].ID == "tier-pro" {
			proDraw = &out.Draws[i]
		}
	}
	if strings.Join(gotDrawIDs, ",") != "tier-pro,org-parent" || proDraw == nil {
		t.Fatalf("expected draws [tier-pro, org-parent], got %v", gotDrawIDs)
	}
	if proDraw.CounterScope != budgets.CounterScopeBudget || len(proDraw.ResolvedWindows) != 3 || proDraw.WindowStart == nil || proDraw.WindowEnd == nil {
		t.Fatalf("unexpected tier-pro draw: %+v", proDraw)
	}
	wantW5h, err := budgets.ResolveWindow(proDraw.Windows[0].Window, previewNow)
	if err != nil {
		t.Fatal(err)
	}
	if !proDraw.WindowStart.Equal(wantW5h.Start) || !proDraw.WindowEnd.Equal(wantW5h.End) {
		t.Fatalf("primary window_start/window_end = [%s,%s), want [%s,%s)", proDraw.WindowStart, proDraw.WindowEnd, wantW5h.Start, wantW5h.End)
	}
	rw0, rw1, rw2 := proDraw.ResolvedWindows[0], proDraw.ResolvedWindows[1], proDraw.ResolvedWindows[2]
	if rw0.WindowID != "w5h" || !rw0.WindowStart.Equal(wantW5h.Start) || !rw0.WindowEnd.Equal(wantW5h.End) {
		t.Fatalf("w5h resolved window mismatch: %+v want %+v", rw0, wantW5h)
	}
	want14dStart := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	want14dEnd := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	if rw1.WindowID != "w14d" || !rw1.WindowStart.Equal(want14dStart) || !rw1.WindowEnd.Equal(want14dEnd) {
		t.Fatalf("w14d resolved window = %+v, want [%s,%s)", rw1, want14dStart, want14dEnd)
	}
	wantMonStart := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	wantMonEnd := time.Date(2027, 1, 15, 9, 0, 0, 0, time.UTC)
	if rw2.WindowID != "monthly" || !rw2.WindowStart.Equal(wantMonStart) || !rw2.WindowEnd.Equal(wantMonEnd) {
		t.Fatalf("monthly day-15 resolved window = %+v, want [%s,%s)", rw2, wantMonStart, wantMonEnd)
	}

	// Verify empty preview encodes Draws and Skipped as JSON arrays [], not null.
	emptyRec := h.callAPI(admin, []models.IAMRole{models.RoleAdmin}, http.MethodPost, "/api/v1/budgets/preview", BudgetPreviewRequest{
		Subject: BudgetPreviewSubject{Principal: "nobody"},
	})
	if emptyRec.Code != http.StatusOK || !strings.Contains(emptyRec.Body.String(), `"draws":[]`) || !strings.Contains(emptyRec.Body.String(), `"skipped":[]`) {
		t.Fatalf("expected non-null empty arrays in preview JSON: %d %s", emptyRec.Code, emptyRec.Body.String())
	}
}

func TestEgressCalloutMultiSurfaceDisambiguationAndRoutedBackends(t *testing.T) {
	f := newEgressAPIFixture(t, true)
	genaiOps, err := modelapi.SelectOperations("models.generateContent", "models.rawPredict")
	if err != nil {
		t.Fatal(err)
	}
	anthOps, err := modelapi.SelectProviderOperations(modelapi.ProviderAnthropic, "anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	oaiOps, err := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}

	mustPutSurface := func(s modelapi.Surface) {
		t.Helper()
		if err := s.Validate(); err != nil {
			t.Fatalf("surface %s invalid: %v", s.ID, err)
		}
		f.put("model-surface", s.ID, ModelConnection{Surface: s, IdentityRef: "host"})
	}

	// Case A surfaces: anthropic-1p (first in AP) vs vertex-east (second in AP), same native model claude-opus-4-6.
	mustPutSurface(modelapi.Surface{
		ID:         "anthropic-1p",
		Origin:     "https://api.anthropic.com",
		Protocol:   modelapi.ProtocolAnthropicMessages,
		Provider:   &modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"},
		Models:     []string{"claude-opus-4-6"},
		Operations: anthOps,
	})
	mustPutSurface(modelapi.Surface{
		ID:         "vertex-east",
		Origin:     "https://us-east5-aiplatform.googleapis.com",
		APIVersion: "v1",
		Project:    "project",
		Publisher:  "anthropic",
		Location:   "us-east5",
		Protocol:   "google-genai",
		Models:     []string{"claude-opus-4-6"},
		Operations: genaiOps,
	})

	// Case B surfaces: vertex-us vs vertex-eu, same native model gemini-2.5-pro.
	mustPutSurface(modelapi.Surface{
		ID:         "vertex-us",
		Origin:     "https://us-central1-aiplatform.googleapis.com",
		APIVersion: "v1",
		Project:    "project",
		Publisher:  "google",
		Location:   "us-central1",
		Protocol:   "google-genai",
		Models:     []string{"gemini-2.5-pro"},
		Operations: genaiOps,
	})
	mustPutSurface(modelapi.Surface{
		ID:         "vertex-eu",
		Origin:     "https://europe-west1-aiplatform.googleapis.com",
		APIVersion: "v1",
		Project:    "project",
		Publisher:  "google",
		Location:   "europe-west1",
		Protocol:   "google-genai",
		Models:     []string{"gemini-2.5-pro"},
		Operations: genaiOps,
	})

	// Case C surfaces: routed secondary backend vertex-fallback behind openai-primary.
	mustPutSurface(modelapi.Surface{
		ID:         "openai-primary",
		Origin:     "https://api.openai.com",
		Protocol:   modelapi.ProtocolOpenAIChat,
		Provider:   &modelapi.Provider{ID: modelapi.ProviderOpenAI},
		Models:     []string{"gpt-4o"},
		Operations: oaiOps,
	})
	mustPutSurface(modelapi.Surface{
		ID:         "vertex-fallback",
		Origin:     "https://us-central1-aiplatform.googleapis.com",
		APIVersion: "v1",
		Project:    "project",
		Publisher:  "google",
		Location:   "us-central1",
		Protocol:   "google-genai",
		Models:     []string{"gemini-2.5-flash"},
		Operations: genaiOps,
	})

	// Case D surfaces: two indistinguishable us-central1 Vertex surfaces for gemini-2.5-pro-dup.
	for _, id := range []string{"vertex-dup-a", "vertex-dup-b"} {
		mustPutSurface(modelapi.Surface{
			ID:         id,
			Origin:     "https://us-central1-aiplatform.googleapis.com",
			APIVersion: "v1",
			Project:    "project",
			Publisher:  "google",
			Location:   "us-central1",
			Protocol:   "google-genai",
			Models:     []string{"gemini-2.5-pro-dup"},
			Operations: genaiOps,
		})
	}

	groupRef := quotaplex.GroupRef{Source: auth.MembershipSource(apIssuer, "people"), ID: "engineering"}
	f.put(AccessPointKind, "multi-ap", AccessPoint{
		ID:          "multi-ap",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Groups: []quotaplex.GroupRef{groupRef}},
		Models: []AccessPointModel{
			{Name: "claude-anthropic", SurfaceRef: "anthropic-1p", NativeModel: "claude-opus-4-6"},
			{Name: "claude-vertex", SurfaceRef: "vertex-east", NativeModel: "claude-opus-4-6"},
			{Name: "gemini-us", SurfaceRef: "vertex-us", NativeModel: "gemini-2.5-pro"},
			{Name: "gemini-eu", SurfaceRef: "vertex-eu", NativeModel: "gemini-2.5-pro"},
			{
				Name: "routed-coding",
				Backends: []routing.Backend{
					{SurfaceRef: "openai-primary", NativeModel: "gpt-4o"},
					{SurfaceRef: "vertex-fallback", NativeModel: "gemini-2.5-flash"},
				},
			},
			{Name: "dup-a", SurfaceRef: "vertex-dup-a", NativeModel: "gemini-2.5-pro-dup"},
			{Name: "dup-b", SurfaceRef: "vertex-dup-b", NativeModel: "gemini-2.5-pro-dup"},
		},
	})

	for _, b := range []budgets.Budget{
		{
			ID:      "cap-anthropic-1p",
			Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
			Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
			Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"anthropic-1p"}},
		},
		{
			ID:      "cap-vertex-east",
			Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
			Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
			Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"vertex-east"}},
		},
		{
			ID:      "cap-vertex-us",
			Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
			Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
			Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"vertex-us"}},
		},
		{
			ID:      "cap-vertex-eu",
			Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
			Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
			Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"vertex-eu"}},
		},
		{
			ID:      "cap-vertex-fallback",
			Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
			Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: "2026-03-01T00:00:00Z"},
			Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"vertex-fallback"}},
		},
	} {
		f.put(BudgetKind, b.ID, b)
	}
	f.h.budgetCache().Invalidate("tenant")

	alice := apUser("alice", "engineering")
	alice.VerifiedEvidence = &models.IdentityEvidence{
		Issuer: apIssuer, PoolID: "people", Subject: "alice",
		IssuedAt: apQuotaNow.Add(-time.Minute), ExpiresAt: apCredentialExpiry(),
		LifetimeValid: true, GroupsPresent: true, GroupsValid: true, Groups: []string{"engineering"},
	}
	f.as(alice, apAllScopes...)

	eval := func(payload string) egresscallout.EvaluateResponse {
		t.Helper()
		w := f.call(http.MethodPost, "/api/v1/egress/evaluate", payload)
		if w.Code != http.StatusOK {
			t.Fatalf("evaluate HTTP %d: %s", w.Code, w.Body.String())
		}
		var resp egresscallout.EvaluateResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode evaluate response: %v (%s)", err, w.Body.String())
		}
		return resp
	}

	// Case A: Vertex destination selects vertex-east even though anthropic-1p is listed first in ap.Models.
	rVertexClaude := eval(`{
		"proxy_id":"swp-1",
		"access_point_id":"multi-ap",
		"destination_host":"us-east5-aiplatform.googleapis.com",
		"destination_path":"/v1/projects/project/locations/us-east5/publishers/anthropic/models/claude-opus-4-6:rawPredict",
		"method":"POST",
		"wire_format":"anthropic",
		"body":{"anthropic_version":"vertex-2023-10-16","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}
	}`)
	if rVertexClaude.Decision != egresscallout.DecisionAllow || strings.Join(rVertexClaude.BudgetIDs, ",") != "cap-vertex-east" {
		t.Fatalf("Case A vertex destination = %+v, want allow on cap-vertex-east", rVertexClaude)
	}

	// Case A converse: direct Anthropic destination selects anthropic-1p.
	rAnthClaude := eval(`{
		"proxy_id":"swp-1",
		"access_point_id":"multi-ap",
		"destination_host":"api.anthropic.com",
		"destination_path":"/v1/messages",
		"method":"POST",
		"wire_format":"anthropic",
		"body":{"model":"claude-opus-4-6","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}
	}`)
	if rAnthClaude.Decision != egresscallout.DecisionAllow || strings.Join(rAnthClaude.BudgetIDs, ",") != "cap-anthropic-1p" {
		t.Fatalf("Case A anthropic destination = %+v, want allow on cap-anthropic-1p", rAnthClaude)
	}

	// Case B: EU Vertex destination selects vertex-eu over vertex-us.
	rVertexEU := eval(`{
		"proxy_id":"swp-1",
		"access_point_id":"multi-ap",
		"destination_host":"europe-west1-aiplatform.googleapis.com",
		"destination_path":"/v1/projects/project/locations/europe-west1/publishers/google/models/gemini-2.5-pro:generateContent",
		"method":"POST",
		"wire_format":"genai",
		"body":{"contents":[{"parts":[{"text":"hi"}]}]}
	}`)
	if rVertexEU.Decision != egresscallout.DecisionAllow || strings.Join(rVertexEU.BudgetIDs, ",") != "cap-vertex-eu" {
		t.Fatalf("Case B EU destination = %+v, want allow on cap-vertex-eu", rVertexEU)
	}

	// Case C: Secondary routed backend Backends[1] (gemini-2.5-flash on vertex-fallback) is permitted and metered.
	rFallback := eval(`{
		"proxy_id":"swp-1",
		"access_point_id":"multi-ap",
		"destination_host":"us-central1-aiplatform.googleapis.com",
		"destination_path":"/v1/projects/project/locations/us-central1/publishers/google/models/gemini-2.5-flash:generateContent",
		"method":"POST",
		"wire_format":"genai",
		"body":{"contents":[{"parts":[{"text":"hi"}]}]}
	}`)
	if rFallback.Decision != egresscallout.DecisionAllow || strings.Join(rFallback.BudgetIDs, ",") != "cap-vertex-fallback" {
		t.Fatalf("Case C secondary backend = %+v, want allow on cap-vertex-fallback", rFallback)
	}

	// Case D: Equal-match ambiguity across two indistinguishable surfaces fails closed.
	rDup := eval(`{
		"proxy_id":"swp-1",
		"access_point_id":"multi-ap",
		"destination_host":"us-central1-aiplatform.googleapis.com",
		"destination_path":"/v1/projects/project/locations/us-central1/publishers/google/models/gemini-2.5-pro-dup:generateContent",
		"method":"POST",
		"wire_format":"genai",
		"body":{"contents":[{"parts":[{"text":"hi"}]}]}
	}`)
	if rDup.Decision != egresscallout.DecisionDeny || rDup.Code != "SURFACE_AMBIGUOUS" {
		t.Fatalf("Case D ambiguous tie = %+v, want DecisionDeny SURFACE_AMBIGUOUS", rDup)
	}
}
