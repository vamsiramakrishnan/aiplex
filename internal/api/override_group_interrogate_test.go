package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestInterrogate_OverrideGroupCounterIsolationDowngradeAndAmbiguousTie(t *testing.T) {
	h := newE2EBudgetHarness(t, true)
	alice := h.identity("alice", "tier-a-grp")
	admin := h.identity("admin")
	source := auth.MembershipSource("https://accounts.google.com", "people")
	tierAGrp := quotaplex.GroupRef{Source: source, ID: "tier-a-grp"}
	tierBGrp := quotaplex.GroupRef{Source: source, ID: "tier-b-grp"}
	tieGrp := quotaplex.GroupRef{Source: source, ID: "tie-grp"}

	h.directory.SetGroups(alice.PrincipalID, tierAGrp)

	// Tier A: coding-tier, limit 5, precedence 10.
	h.putBudget(budgets.Budget{
		ID:            "coding-tier-a",
		OverrideGroup: "coding-tier",
		CounterScope:  budgets.CounterScopeOverrideGroup,
		Precedence:    10,
		Partition:     budgets.PartitionPerPrincipal,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "5"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{tierAGrp}},
	})
	// Tier B: SAME coding-tier override_group, LOWER limit 2, higher precedence 20.
	h.putBudget(budgets.Budget{
		ID:            "coding-tier-b",
		OverrideGroup: "coding-tier",
		CounterScope:  budgets.CounterScopeOverrideGroup,
		Precedence:    20,
		Partition:     budgets.PartitionPerPrincipal,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{tierBGrp}},
	})
	// Different override_group ("other-tier"): must maintain its own independent counter starting at 0.
	h.putBudget(budgets.Budget{
		ID:            "other-group-budget",
		OverrideGroup: "other-tier",
		CounterScope:  budgets.CounterScopeOverrideGroup,
		Precedence:    10,
		Partition:     budgets.PartitionPerPrincipal,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "4"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       budgets.Members{Principals: []string{alice.PrincipalID}},
	})
	// Default counter_scope ("budget"): must maintain its own isolated counter starting at 0.
	h.putBudget(budgets.Budget{
		ID:        "budget-scoped-isolation",
		Partition: budgets.PartitionPerPrincipal,
		Limit:     budgets.Limit{Unit: budgets.UnitRequests, Amount: "4"},
		Window:    budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   budgets.Members{Principals: []string{alice.PrincipalID}},
	})

	// 1. On Tier A (limit 5), spend 3 requests.
	for i := 1; i <= 3; i++ {
		if err := h.executeRequest(alice, "gemini-2.5-flash", fmt.Sprintf("tier-a-%d", i)); err != nil {
			t.Fatalf("tier-a request %d failed: %v", i, err)
		}
	}
	code, stA := h.getStatus(alice, nil, "coding-tier-a", "")
	if code != http.StatusOK || stA.Spent != "3" || stA.Remaining != "2" {
		t.Fatalf("tier-a status(%d) = %+v, want Spent=3 Remaining=2", code, stA)
	}
	// Separate groups/budgets also spent 3 independently (limit 4 -> remaining 1).
	code, stOther := h.getStatus(alice, nil, "other-group-budget", "")
	if code != http.StatusOK || stOther.Spent != "3" || stOther.Remaining != "1" {
		t.Fatalf("other-group-budget status(%d) = %+v", code, stOther)
	}

	// 2. Downgrade Alice to Tier B (limit 2, SAME override_group "coding-tier").
	// Prior 3 spend MUST carry over so Alice is immediately exhausted (3 >= 2) and denied 429!
	h.directory.SetGroups(alice.PrincipalID, tierBGrp)
	code, stB := h.getStatus(alice, nil, "coding-tier-b", "")
	if code != http.StatusOK || stB.Limit != "2" || stB.Spent != "3" || stB.Remaining != "0" || !stB.OverLimit {
		t.Fatalf("downgraded tier-b status(%d) = %+v, want Limit=2 Spent=3 Remaining=0 OverLimit=true", code, stB)
	}
	err := h.executeRequest(alice, "gemini-2.5-flash", "tier-b-must-fail")
	quotaHostTestStatus(t, err, http.StatusTooManyRequests)

	// Confirm unrelated counter_scope:"budget" / other override_group still only had 3 spent and was NOT bumped by tier-b's refusal.
	code, stIso := h.getStatus(alice, nil, "budget-scoped-isolation", "")
	if code != http.StatusOK || stIso.Spent != "3" || stIso.Remaining != "1" {
		t.Fatalf("isolated budget counter altered unexpectedly(%d): %+v", code, stIso)
	}

	// Also verify a fresh principal (bob) on coding-tier-b starts at 0 spent (partition isolation).
	bob := h.identity("bob", "tier-b-grp")
	h.directory.SetGroups(bob.PrincipalID, tierBGrp)
	if err := h.executeRequest(bob, "gemini-2.5-flash", "bob-1"); err != nil {
		t.Fatalf("bob fresh tier-b request failed: %v", err)
	}
	code, stBob := h.getStatus(admin, []models.IAMRole{models.RoleAdmin}, "coding-tier-b", "scope_key="+url.QueryEscape("principal:"+bob.PrincipalID))
	if code != http.StatusOK || stBob.Spent != "1" || stBob.Remaining != "1" {
		t.Fatalf("bob tier-b status(%d) = %+v, want Spent=1 Remaining=1", code, stBob)
	}

	// 3. Equal-precedence tie inside the same override_group must fail closed (409 QUOTA_BUDGET_AMBIGUOUS).
	h.putBudget(budgets.Budget{
		ID:            "coding-tier-tie-1",
		OverrideGroup: "coding-tier",
		CounterScope:  budgets.CounterScopeOverrideGroup,
		Precedence:    30,
		Partition:     budgets.PartitionPerPrincipal,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "10"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{tieGrp}},
	})
	h.putBudget(budgets.Budget{
		ID:            "coding-tier-tie-2",
		OverrideGroup: "coding-tier",
		CounterScope:  budgets.CounterScopeOverrideGroup,
		Precedence:    30,
		Partition:     budgets.PartitionPerPrincipal,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "20"},
		Window:        budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{tieGrp}},
	})
	h.directory.SetGroups(alice.PrincipalID, tieGrp)
	errTie := h.executeRequest(alice, "gemini-2.5-flash", "tie-must-fail")
	tieStatus := quotaHostTestStatus(t, errTie, http.StatusConflict)
	if !strings.Contains(tieStatus.Code, "QUOTA_BUDGET_AMBIGUOUS") {
		t.Fatalf("expected QUOTA_BUDGET_AMBIGUOUS, got %+v", tieStatus)
	}
}
