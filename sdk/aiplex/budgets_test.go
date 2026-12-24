package aiplex_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestBudgetClientRoutesAndRevisions(t *testing.T) {
	type seen struct{ method, path, ifMatch string }
	var calls []seen
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, seen{r.Method, r.URL.Path, r.Header.Get("If-Match")})
		switch {
		case r.Method == http.MethodDelete:
			w.WriteHeader(204)
		case r.URL.Path == "/api/v1/budgets/team/status":
			json.NewEncoder(w).Encode(map[string]any{"id": "team", "unit": "cost", "currency": "USD", "limit": "5", "spent": "2", "reserved": "0", "remaining": "3", "window": map[string]any{}, "include_tool_calls": true})
		case r.URL.Path == "/api/v1/budgets/preview":
			json.NewEncoder(w).Encode(map[string]any{"hypothetical": true, "draws": []any{map[string]any{"id": "team", "direct": true, "unit": "cost", "currency": "USD", "limit": "5", "window": map[string]any{}, "include_tool_calls": true}}, "skipped": []any{}, "notes": []any{}})
		case r.URL.Path == "/api/v1/budgets":
			json.NewEncoder(w).Encode([]map[string]any{{"id": "team", "revision": 3, "spec": map[string]any{"id": "team"}}})
		default:
			json.NewEncoder(w).Encode(map[string]any{"id": "team", "revision": 4, "spec": map[string]any{"id": "team"}})
		}
	}))
	defer server.Close()
	c := aiplex.NewClient(server.URL)
	ctx := context.Background()
	if list, err := c.ListBudgets(ctx); err != nil || len(list) != 1 || list[0].Revision != 3 {
		t.Fatal(list, err)
	}
	spec := budgets.Budget{ID: "team", Limit: budgets.Limit{Unit: "requests", Amount: "5"}, Window: budgets.Window{Kind: "tumbling", Hours: 1}}
	if rec, err := c.PutBudget(ctx, spec, 3); err != nil || rec.Revision != 4 {
		t.Fatal(rec, err)
	}
	if st, err := c.GetBudgetStatus(ctx, "team"); err != nil || st.Spent != "2" || st.Remaining != "3" || !st.IncludeToolCalls {
		t.Fatal(st, err)
	}
	if p, err := c.PreviewBudgets(ctx, aiplex.BudgetPreviewRequest{Subject: aiplex.BudgetPreviewSubject{Principal: "x"}}); err != nil || !p.Hypothetical || len(p.Draws) != 1 || !p.Draws[0].IncludeToolCalls {
		t.Fatal(p, err)
	}
	if err := c.DeleteBudget(ctx, "team", 0); err == nil {
		t.Fatal("delete without a revision accepted")
	}
	if err := c.DeleteBudget(ctx, "team", 4); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetBudget(ctx, "../x"); err == nil {
		t.Fatal("path aliasing accepted")
	}
	want := []seen{{"GET", "/api/v1/budgets", ""}, {"PUT", "/api/v1/budgets/team", "3"}, {"GET", "/api/v1/budgets/team/status", ""}, {"POST", "/api/v1/budgets/preview", ""}, {"DELETE", "/api/v1/budgets/team", "4"}}
	if len(calls) != len(want) {
		t.Fatal(calls)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("call %d: %+v want %+v", i, calls[i], want[i])
		}
	}
}

// An API of 2.2.0 stores the field as it is sent, and 2.1.0 cannot read it.
func TestPutBudgetLeavesOutDefaultTopUpSetting(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		body = string(raw)
		_, _ = w.Write([]byte(`{"id":"seat","revision":2,"spec":{"id":"seat"}}`))
	}))
	defer srv.Close()
	c := aiplex.NewClient(srv.URL)
	for setting, sent := range map[bool]bool{true: false, false: true} {
		if _, err := c.PutBudget(t.Context(), aiplex.Budget{ID: "seat", SelfServiceTopUp: &setting}, 1); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(body, "self_service_topup") != sent {
			t.Errorf("%v sends %s", setting, body)
		}
	}
}

func TestBudgetStatusWithScopeAndEnterpriseFields(t *testing.T) {
	var rawQuery, previewBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/budgets/seat/status":
			rawQuery = r.URL.RawQuery
			json.NewEncoder(w).Encode(map[string]any{
				"id": "seat", "unit": "cost", "currency": "USD", "limit": "10", "spent": "2", "reserved": "0", "remaining": "8",
				"partition": "per_principal", "scope_key": "principal:alice", "override_group": "tier", "precedence": 20, "include_agent_calls": true,
				"windows": []any{map[string]any{"id": "5h", "limit": "10", "spent": "2", "reserved": "0", "remaining": "8"}},
			})
		case "/api/v1/budgets/preview":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			b, _ := json.Marshal(body)
			previewBody = string(b)
			json.NewEncoder(w).Encode(map[string]any{
				"hypothetical": true,
				"draws": []any{map[string]any{
					"id": "seat", "direct": true, "unit": "cost", "currency": "USD", "limit": "10",
					"partition": "per_principal", "override_group": "tier", "precedence": 20, "include_agent_calls": true,
					"windows": []any{map[string]any{"id": "5h", "limit": map[string]any{"unit": "cost", "currency": "USD", "amount": "10"}, "window": map[string]any{"kind": "rolling", "hours": 5}}},
				}},
				"skipped": []any{}, "notes": []any{},
			})
		}
	}))
	defer server.Close()

	c := aiplex.NewClient(server.URL)
	st, err := c.BudgetStatusWithScope(context.Background(), "seat", "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	if rawQuery != "scope_key=principal%3Aalice" || st.Partition != "per_principal" || st.ScopeKey != "principal:alice" || st.OverrideGroup != "tier" || st.Precedence != 20 || !st.IncludeAgentCalls || len(st.Windows) != 1 || st.Windows[0].ID != "5h" {
		t.Fatalf("unexpected BudgetStatus: query=%q st=%+v", rawQuery, st)
	}
	prev, err := c.PreviewBudgets(context.Background(), aiplex.BudgetPreviewRequest{
		Provider: "openai", Model: "gpt-4o",
		Subject: aiplex.BudgetPreviewSubject{Principal: "alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if previewBody == "" || len(prev.Draws) != 1 || prev.Draws[0].Partition != "per_principal" || prev.Draws[0].OverrideGroup != "tier" || prev.Draws[0].Precedence != 20 || !prev.Draws[0].IncludeAgentCalls || len(prev.Draws[0].Windows) != 1 {
		t.Fatalf("unexpected PreviewBudgets: body=%s prev=%+v", previewBody, prev)
	}
}

func TestPreviewBudgetsCustomWindowsAndOverrideDiagnosticsRoundTrip(t *testing.T) {
	var seenPut, seenPreview map[string]any
	start := "2026-03-10T06:00:00Z"
	end := "2026-03-24T06:00:00Z"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/budgets/custom-1p":
			_ = json.NewDecoder(r.Body).Decode(&seenPut)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tenant_id": "t",
				"kind":      "budget",
				"id":        "custom-1p",
				"revision":  1,
				"spec": map[string]any{
					"id": "custom-1p",
					"limit": map[string]any{
						"unit": "cost", "currency": "USD", "amount": "50.00",
					},
					"window": map[string]any{
						"kind": "tumbling", "hours": 336, "anchor": start,
					},
					"members": map[string]any{
						"principals":     []string{"alice"},
						"surfaces":       []string{"vertex-shared"},
						"model_prefixes": []string{"gemini-"},
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/budgets/preview":
			_ = json.NewDecoder(r.Body).Decode(&seenPreview)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hypothetical": true,
				"plane":        "llmplex",
				"surface":      "vertex-shared",
				"draws": []any{map[string]any{
					"id":             "custom-1p",
					"direct":         true,
					"unit":           "cost",
					"currency":       "USD",
					"limit":          "50.00",
					"window":         map[string]any{"kind": "tumbling", "hours": 336, "anchor": start},
					"window_start":   start,
					"window_end":     end,
					"partition":      "per_principal",
					"override_group": "dev-tiers",
					"counter_scope":  "budget",
					"precedence":     50,
					"resolved_windows": []any{map[string]any{
						"window_id":    "w14d",
						"window_start": start,
						"window_end":   end,
						"unit":         "cost",
						"currency":     "USD",
						"limit":        "50.00",
					}},
				}},
				"skipped": []any{},
				"superseded": []any{map[string]any{
					"id":                "base-1p",
					"override_group":    "dev-tiers",
					"precedence":        10,
					"winner_id":         "custom-1p",
					"winner_precedence": 50,
					"reasons":           []string{"surface:vertex-shared", "model_prefix:gemini-"},
				}},
				"override_groups": []any{map[string]any{
					"override_group":    "dev-tiers",
					"winner_id":         "custom-1p",
					"winner_precedence": 50,
				}},
				"conflicts": []any{map[string]any{
					"override_group": "conflict-grp",
					"precedence":     40,
					"budget_ids":     []string{"tie-a", "tie-b"},
					"message":        `ambiguous override_group "conflict-grp": equal precedence 40`,
				}},
				"notes": []string{`a real request would be refused with 409 QUOTA_BUDGET_AMBIGUOUS: ambiguous override_group "conflict-grp": equal precedence 40`},
			})
		}
	}))
	defer server.Close()

	c := aiplex.NewClient(server.URL)
	rec, err := c.PutBudget(context.Background(), budgets.Budget{
		ID:     "custom-1p",
		Limit:  budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "50.00"},
		Window: budgets.Window{Kind: budgets.WindowTumbling, Hours: 336, Anchor: start},
		Members: budgets.Members{
			Principals:    []string{"alice"},
			Surfaces:      []string{"vertex-shared"},
			ModelPrefixes: []string{"gemini-"},
		},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Spec.Window.Anchor != start || len(rec.Spec.Members.Surfaces) != 1 || rec.Spec.Members.ModelPrefixes[0] != "gemini-" || seenPut == nil {
		t.Fatalf("unexpected PutBudget round-trip: rec=%+v seen=%+v", rec, seenPut)
	}

	prev, err := c.PreviewBudgets(context.Background(), aiplex.BudgetPreviewRequest{
		Surface: "vertex-shared",
		Model:   "gemini-2.5-pro",
		Subject: aiplex.BudgetPreviewSubject{Principal: "alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenPreview["surface"] != "vertex-shared" || prev.Surface != "vertex-shared" {
		t.Fatalf("surface round-trip failed: req=%+v resp=%+v", seenPreview, prev)
	}
	if len(prev.Draws) != 1 || prev.Draws[0].CounterScope != "budget" || prev.Draws[0].WindowStart == nil || prev.Draws[0].WindowEnd == nil || len(prev.Draws[0].ResolvedWindows) != 1 || prev.Draws[0].ResolvedWindows[0].WindowID != "w14d" {
		t.Fatalf("unexpected preview draw round-trip: %+v", prev.Draws)
	}
	if len(prev.Superseded) != 1 || prev.Superseded[0].WinnerID != "custom-1p" || len(prev.OverrideGroups) != 1 || len(prev.Conflicts) != 1 || prev.Conflicts[0].OverrideGroup != "conflict-grp" {
		t.Fatalf("unexpected override diagnostics round-trip: %+v", prev)
	}
}
