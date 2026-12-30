package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func TestShadowPreservesTokenAndMoneyAdmission(t *testing.T) {
	upstream := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, quotaHostModelTerminal)
	}
	// Use the trusted profile's real reservation bounds. At exactly one
	// reservation of capacity the first request fits; after settlement the
	// remaining capacity cannot admit another identical bounded request.
	probe := quotaHostModelNew(t, true, upstream, nil)
	w := httptest.NewRecorder()
	probe.serve(w, probe.request("generateContent", "bounds", quotaHostModelBody, false), false)
	if w.Code != 200 {
		t.Fatalf("calibration: %d %s", w.Code, w.Body)
	}
	bounds := quotaHostModelAttempt(t, probe, w.Header().Get(execution.AttemptHeader)).Plan.Bounds
	for _, meter := range []string{"usd", "uncached_input_tokens"} {
		for _, mode := range []string{"disabled", "shadow"} {
			t.Run(meter+"/"+mode, func(t *testing.T) {
				if bounds[meter] <= 0 {
					t.Fatalf("missing reservation bound: %v", bounds)
				}
				f := quotaHostModelNew(t, true, upstream, func(cfg *QuotaHostConfig) {
					for i := range cfg.Tenants[0].Policy.Budgets {
						budget := &cfg.Tenants[0].Policy.Budgets[i]
						if budget.MeterID == meter {
							budget.Limit = bounds[meter]
						}
					}
				})
				if mode == "shadow" {
					putHookPolicy(t, f.resources, `{"id":"trial","mode":"shadow","scope":{"kind":"tenant"},"hooks":[{"id":"deny","type":"size_limit","phases":["request","response"],"size_limit":{"max_chars":1}}]}`)
				}
				records := attachLedger(t, f.handler)
				first := httptest.NewRecorder()
				f.serve(first, f.request("generateContent", "first", quotaHostModelBody, false), false)
				if first.Code != 200 || first.Body.String() != quotaHostModelTerminal {
					t.Fatalf("first: %d %s", first.Code, first.Body)
				}
				quotaHostModelAssertSettled(t, f, first.Header().Get(execution.AttemptHeader))
				info := quotaHostModelAttempt(t, f, first.Header().Get(execution.AttemptHeader))
				second := httptest.NewRecorder()
				f.serve(second, f.request("generateContent", "second", quotaHostModelBody, false), false)
				if second.Code != 429 || f.calls.Load() != 1 {
					t.Fatalf("budget failed to refuse: %d calls=%d %s", second.Code, f.calls.Load(), second.Body)
				}
				for _, budget := range info.Plan.Budgets {
					balance, err := f.host.Engines()["tenant"].BudgetBalance(context.Background(), "tenant", budget.Key)
					if err != nil || balance.Held != 0 || balance.Consumed != info.Actual[budget.MeterID] {
						t.Fatalf("refusal changed accounting: %+v %v", balance, err)
					}
				}
				var successful int
				for _, record := range records() {
					if record.HTTPStatus != 200 {
						continue
					}
					successful++
					if record.Cost.Amount != "14" || record.Cost.Scale != 6 {
						t.Fatalf("cost changed: %+v", record.Cost)
					}
					if record.Hooks != nil && (record.Hooks.Decision != "" || record.Hooks.Withheld() || record.Hooks.FailOpenUsed) {
						t.Fatalf("shadow changed enforcement: %+v", record.Hooks)
					}
				}
				if successful != 1 {
					t.Fatalf("successful records: %d", successful)
				}
			})
		}
	}
}
