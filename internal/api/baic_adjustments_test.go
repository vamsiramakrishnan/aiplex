package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestBAICSpendReadsCommittedAdjustmentsAcrossReplicas(t *testing.T) {
	const control = `{"proxy_id":"edge","destination_host":"businessaicode.googleapis.com","destination_path":"/v1beta/projects/acme/locations/global:fetchConfig","method":"GET","wire_format":"businessaicode"}`
	for _, tc := range []struct{ kind, id, body string }{
		{budgets.AdjustmentTargetBudget, "portal", baicBody},
		{budgets.AdjustmentTargetOverrideGroup, "team", baicBody},
		{budgets.AdjustmentTargetBudget, "portal", control},
	} {
		name := tc.kind
		if tc.body == control {
			name += "/control"
		}
		t.Run(name, func(t *testing.T) {
			f := baicEgressFixture(t, BAICSpendPolicy{Mode: "budgeted", BudgetID: "paid"}, 1000)
			portal := budgets.Budget{
				ID: "portal", Partition: budgets.PartitionPerPrincipal,
				Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "100"},
				Window:  budgets.Window{Kind: "calendar", Unit: "day", TimeZone: "UTC"},
				Members: budgets.Members{Principals: []string{f.identity.PrincipalID}, Providers: []string{modelapi.ProviderBusinessAICode}},
			}
			if tc.kind == budgets.AdjustmentTargetOverrideGroup {
				portal.OverrideGroup = tc.id
			}
			f.put(BudgetKind, portal.ID, portal)
			// Hide the in-memory store's version signal, as with a remote registry.
			store := &failingAdjustmentStore{Store: f.store}
			scope := "principal:" + f.identity.PrincipalID
			primeReplica := func(wantFound bool) {
				t.Helper()
				cache := NewAdjustmentCache(store)
				cache.Now = func() time.Time { return apQuotaNow }
				if _, found, err := cache.Get(t.Context(), "tenant", tc.kind, tc.id, scope); err != nil || found != wantFound {
					t.Fatalf("prime replica: found=%v err=%v", found, err)
				}
				f.h.Quota.SetBudgetAdjustments(cache)
			}
			// Write from a different replica without touching this one's cache.
			id := budgets.AdjustmentResourceID(tc.kind, tc.id, scope)
			write := func(revision uint64, expiry *time.Time) uint64 {
				t.Helper()
				raw, err := json.Marshal(budgets.Adjustment{
					ID: id, ScopeKey: scope, TargetKind: tc.kind, TargetID: tc.id,
					Entries: []budgets.AdjustmentEntry{{
						ID: "portal-1", Mode: budgets.AdjustmentModeOverrideLimit,
						Unit: budgets.UnitRequests, Amount: "0", ExpiresAt: expiry,
					}},
				})
				if err != nil {
					t.Fatal(err)
				}
				rec, err := f.store.Put(t.Context(), resources.Record{TenantID: "tenant", Kind: budgets.KindAdjustment, ID: id, Spec: raw}, revision)
				if err != nil {
					t.Fatal(err)
				}
				return rec.Revision
			}

			primeReplica(false)
			revision := write(0, nil)
			if out := baicEvaluate(t, f, tc.body); out.Decision != "deny" || out.Code != "QUOTA_BUDGET_EXHAUSTED" || out.ReservationID != "" {
				t.Fatalf("missed committed block: %+v", out)
			}
			primeReplica(true)
			expired := time.Unix(0, 0).UTC()
			write(revision, &expired)
			if out := baicEvaluate(t, f, tc.body); out.Decision != "allow" {
				t.Fatalf("missed committed release: %+v", out)
			}
			store.getErr = errors.New("registry unavailable")
			w := f.call(http.MethodPost, "/api/v1/egress/evaluate", tc.body)
			if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "QUOTA_BUDGETS_UNAVAILABLE") {
				t.Fatalf("outage: %d %s", w.Code, w.Body.String())
			}
			store.getErr = nil
			if out := baicEvaluate(t, f, tc.body); out.Decision != "allow" {
				t.Fatalf("registry recovery: %+v", out)
			}
		})
	}
}
