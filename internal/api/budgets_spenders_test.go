package api

import (
	"context"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestBudgetSpendersRanksBySettledCostBeforeEstimatedOrCached(t *testing.T) {
	store := usageledger.NewMemoryStore()
	h := &ConnectedHandler{Ledger: usageledger.NewRecorder(store)}

	now := time.Now().UTC()
	win := quotaplex.Window{Start: now.Add(-time.Hour), End: now.Add(time.Hour)}
	b := budgets.Budget{
		ID:          "rank-test",
		DisplayName: "Rank test",
		Limit:       budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "1.00"},
	}

	put := func(id, principal, display string, cost usageledger.Cost) {
		t.Helper()
		rec := usageledger.Record{
			ID:               id,
			StartedAt:        now,
			FinishedAt:       now,
			TenantID:         "tenant",
			Plane:            usageledger.PlaneLLM,
			ResourceID:       "local-models",
			Source:           usageledger.SourceManaged,
			PrincipalID:      principal,
			PrincipalDisplay: display,
			Requests:         1,
			Status:           usageledger.StatusOK,
			BudgetIDs:        []string{"rank-test"},
			Cost:             cost,
		}
		if err := store.Append(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
	}

	usd := func(basis, amount string) usageledger.Cost {
		return usageledger.Cost{Currency: "USD", Basis: basis, Amount: amount, Scale: 6}
	}

	// developer spent $0.005000 settled + $0.000006 estimated + cached $0.
	// Alphabetically, "estimated" < "settled", which previously caused
	// developer to rank below bob ($0.001000 settled only).
	put("r1", "p-dev", "developer@localhost", usd(usageledger.BasisSettled, "5000"))
	put("r2", "p-dev", "developer@localhost", usd(usageledger.BasisEstimated, "6"))
	put("r3", "p-dev", "developer@localhost", usageledger.CachedCost())
	// bob spent $0.001000 settled only.
	put("r4", "p-bob", "bob@localhost", usd(usageledger.BasisSettled, "1000"))
	// carol had only an unpriced allow_and_flag request ($0 settled, $0.002000 estimated).
	put("r5", "p-carol", "carol@localhost", usd(usageledger.BasisEstimated, "2000"))
	// dave had only $0.000500 estimated.
	put("r6", "p-dave", "dave@localhost", usd(usageledger.BasisEstimated, "500"))

	spenders, note := h.budgetSpenders(context.Background(), "tenant", b, win)
	if note != "" {
		t.Fatalf("unexpected note: %q", note)
	}
	wantOrder := []string{"p-dev", "p-bob", "p-carol", "p-dave"}
	if len(spenders) != len(wantOrder) {
		t.Fatalf("got %d spenders, want %d: %+v", len(spenders), len(wantOrder), spenders)
	}
	for i, want := range wantOrder {
		if spenders[i].PrincipalID != want {
			t.Fatalf("spenders[%d] = %s, want %s (full order: %+v)", i, spenders[i].PrincipalID, want, spenders)
		}
	}
}

// Nobody can be named for a request that has no price, or for one that only the
// longer of two windows still counts, when the ledger has no record of it.
func TestBudgetStatusWithSpendingThatNoRecordNames(t *testing.T) {
	flagged := costBudget("flagged", "Flagged", "0.005000", budgets.OnUnknownCostAllowAndFlag, "engineering")
	twoWindows := budgets.Budget{ID: "two-windows", Members: flagged.Members, Windows: []budgets.WindowSpec{
		{ID: "day", Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"}, Limit: budgets.Limit{Unit: budgets.UnitRequests, Amount: "5"}},
		{ID: "month", Window: budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"}, Limit: budgets.Limit{Unit: budgets.UnitRequests, Amount: "50"}},
	}}
	f := budgetHostNew(t, flagged, twoWindows)
	if _, err := f.call(t, "alice", "engineering", "unpriced", "surface2"); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(24 * time.Hour)
	h := &ConnectedHandler{Quota: f.host, Ledger: usageledger.NewRecorder(usageledger.NewMemoryStore())}
	for id, spent := range map[string]string{"flagged": "0.000000", "two-windows": "0"} {
		b, _ := f.source.tree.Get(id)
		st, _, _, err := h.budgetStatusForModelImpl(t.Context(), "tenant", f.source.tree, b, "", "", true, true)
		if err != nil || st.Spent != spent || st.TopSpenders != nil {
			t.Errorf("%s: %+v %v", id, st, err)
		}
	}
}
