package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
)

// A grant remains retired even when the caller switches writers or keys.
func TestGrantCannotReturnThroughAnotherWriter(t *testing.T) {
	const named = "/api/v1/budgets/class"
	const group = "/api/v1/budgets/override-groups/pool"
	const single = `{"scope_key":"alice","entry_id":"portal-42","amount":"6.00","expires_in_seconds":3600}`
	const namedBatch = `{"idempotency_key":"batch","mode":"top_up","expires_in_seconds":3600,"unit":"cost","items":[{"scope_key":"alice","entry_id":"portal-42","amount":"6.00"}]}`
	const groupBatch = `{"batch_id":"batch","mode":"top_up","items":[` + single + `]}`
	const replacement = `{"mode":"replace","items":[{"scope_key":"alice","entries":[{"id":"portal-42","mode":"top_up","amount":"6.00","unit":"cost","currency":"USD"}]}]}`
	for _, tc := range []struct{ name, path, batch string }{
		{"named", named, namedBatch}, {"group", group, groupBatch}, {"replace", group, replacement},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, batchFirst := range []bool{false, true} {
				b, _ := budgetAdjustmentFixture(t)
				createBulkTestSeatBudget(t, b, "class", "pool")
				first, second := "/top-ups", "/adjustments:bulk"
				req, retry := single, tc.batch
				if batchFirst {
					first, second = second, first
					req, retry = retry, req
				}
				w := b.call(http.MethodPost, tc.path+first, req)
				if w.Code != 200 {
					t.Fatal(w.Code, w.Body.String())
				}
				kind := budgets.AdjustmentTargetBudget
				target := "class"
				if tc.path == group {
					kind = budgets.AdjustmentTargetOverrideGroup
					target = "pool"
				}
				id := budgets.AdjustmentResourceID(kind, target, "principal:alice")
				if err := b.h.Store.Delete(t.Context(), "tenant", budgets.KindAdjustment, id, 1); err != nil {
					t.Fatal(err)
				}
				if tc.path == named && !batchFirst {
					w = b.call(http.MethodPost, tc.path+second, strings.Replace(retry, "{", `{"dry_run":true,`, 1))
					if !strings.Contains(w.Body.String(), `"invalid":1`) || !strings.Contains(w.Body.String(), "entry_id already granted") {
						t.Errorf("dry run of a retired grant: %d %.240s", w.Code, w.Body.String())
					}
				}
				w = b.call(http.MethodPost, tc.path+second, retry)
				if tc.path == named && !batchFirst {
					var result BulkAdjustmentResponse
					if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Failed != 1 || result.Results[0].Error != "entry_id already granted" {
						t.Errorf("batch resurrected retired grant: %d %.240s", w.Code, w.Body.String())
					}
				} else if w.Code != 409 || !strings.Contains(w.Body.String(), "TOP_UP_RETIRED") {
					t.Errorf("second writer %s restored a retired grant: %d %.240s", second, w.Code, w.Body.String())
				}
				if _, err := b.h.Store.Get(t.Context(), "tenant", budgets.KindAdjustment, id); err == nil {
					t.Error("revoked balance reappeared")
				}
			}
		})
	}
}
