package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestInterrogate_BudgetsOverflowCacheExpiryAndParentHardCap(t *testing.T) {
	h := newE2EBudgetHarness(t, false)
	alice := h.identity("alice")
	admin := h.identity("admin")

	h.putBudget(budgets.Budget{
		ID:        "org-parent-hard-cap",
		Partition: budgets.PartitionShared,
		Limit:     budgets.Limit{Unit: budgets.UnitRequests, Amount: "3"},
		Window:    budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   budgets.Members{Principals: []string{alice.PrincipalID}},
	})
	h.putBudget(budgets.Budget{
		ID:        "child-seat",
		Parent:    "org-parent-hard-cap",
		Partition: budgets.PartitionPerPrincipal,
		Limit:     budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:    budgets.Window{Kind: budgets.WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   budgets.Members{Principals: []string{alice.PrincipalID}},
	})

	rawCall := func(method, path, rawJSON string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(rawJSON))
		req.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(req.Context(), keyWIFIdentity, admin)
		ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
			Identity: *admin,
			Roles:    []models.IAMRole{models.RoleAdmin},
		})
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		h.router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Write-time rejection of negative, zero, MaxInt64+1 overflow, and unicode-escaped duplicate adjustments/top-ups.
	scopeAlice := "principal:" + alice.PrincipalID
	for name, payload := range map[string]string{
		"negative_topup":     fmt.Sprintf(`{"scope_key":%q,"amount":"-5","reason":"evil"}`, scopeAlice),
		"zero_topup":         fmt.Sprintf(`{"scope_key":%q,"amount":"0","reason":"evil"}`, scopeAlice),
		"overflow_topup":     fmt.Sprintf(`{"scope_key":%q,"amount":"9223372036854775808","reason":"evil"}`, scopeAlice),
		"unicode_dup_amount": fmt.Sprintf(`{"scope_key":%q,"amount":"1","\u0061mount":"99999999","reason":"evil"}`, scopeAlice),
		"unknown_tenant_key": fmt.Sprintf(`{"scope_key":%q,"tenant_id":"victim","amount":"1","reason":"evil"}`, scopeAlice),
	} {
		rec := rawCall(http.MethodPost, "/api/v1/budgets/child-seat/top-ups", payload)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST top-up %s returned %d, want 400 (%s)", name, rec.Code, rec.Body.String())
		}
	}

	// Large PUT adjustment near MaxInt64 followed by a valid top-up that pushes past MaxInt64 must not wrap negative.
	maxBaseAdj := budgets.Adjustment{
		ID:         budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "child-seat", scopeAlice),
		TargetKind: budgets.AdjustmentTargetBudget,
		TargetID:   "child-seat",
		ScopeKey:   scopeAlice,
		Entries: []budgets.AdjustmentEntry{
			{ID: "huge", Mode: budgets.AdjustmentModeOverrideLimit, Unit: budgets.UnitRequests, Amount: fmt.Sprintf("%d", int64(math.MaxInt64-1))},
		},
	}
	putRec := h.callAPI(admin, []models.IAMRole{models.RoleAdmin}, http.MethodPut, "/api/v1/budgets/child-seat/adjustments", maxBaseAdj)
	if putRec.Code != http.StatusCreated && putRec.Code != http.StatusOK {
		t.Fatalf("PUT maxBaseAdj failed: %d (%s)", putRec.Code, putRec.Body.String())
	}
	overRec := rawCall(http.MethodPost, "/api/v1/budgets/child-seat/top-ups", fmt.Sprintf(`{"scope_key":%q,"amount":"10","reason":"overflow"}`, scopeAlice))
	// Either rejected at write-time OR refused at admission without wrapping negative: check both!
	if overRec.Code == http.StatusOK || overRec.Code == http.StatusCreated {
		err := h.executeRequest(alice, "gemini-2.5-flash", "overflow-check")
		if err == nil {
			t.Fatal("expected overflowed adjustment not to grant unlimited/wrapped quota")
		}
	}
	// Clean up huge adjustment before testing expiry and parent cap.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/budgets/child-seat/adjustments/"+maxBaseAdj.ID, nil)
	delReq.Header.Set("If-Match", `"1"`)
	delCtx := context.WithValue(delReq.Context(), keyWIFIdentity, admin)
	delCtx = context.WithValue(delCtx, keyWIFAccess, &models.ResolvedAccess{Identity: *admin, Roles: []models.IAMRole{models.RoleAdmin}})
	delRec := httptest.NewRecorder()
	h.router.ServeHTTP(delRec, delReq.WithContext(delCtx))
	if delRec.Code != http.StatusOK && delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE huge adjustment = %d (%s)", delRec.Code, delRec.Body.String())
	}

	// 2. Top-up expiry with sub-second AdjustmentCache boundary:
	// AdjustmentCache TTL is 5s. Set ExpiresAt = now + 2s so the Adjustment stays IN cache across expiry!
	exp := h.currentTime().Add(2 * time.Second)
	topRec := h.callAPI(admin, []models.IAMRole{models.RoleAdmin}, http.MethodPost, "/api/v1/budgets/child-seat/top-ups", map[string]any{
		"scope_key":  scopeAlice,
		"amount":     "10",
		"expires_at": exp,
		"reason":     "short boost",
	})
	if topRec.Code != http.StatusCreated && topRec.Code != http.StatusOK {
		t.Fatalf("POST top-up failed: %d (%s)", topRec.Code, topRec.Body.String())
	}

	// Populate cache at now + 1s (1s before expiry): child effective limit = 1 + 10 = 11, parent hard cap = 3.
	h.advance(1 * time.Second)
	alice = h.identity("alice")
	if err := h.executeRequest(alice, "gemini-2.5-flash", "req-1"); err != nil {
		t.Fatalf("req-1 while top-up active failed: %v", err)
	}
	if err := h.executeRequest(alice, "gemini-2.5-flash", "req-2"); err != nil {
		t.Fatalf("req-2 while top-up active failed: %v", err)
	}

	// Advance ONLY 1s to EXACT ExpiresAt (only 1s elapsed since cache fill, well within 5s cache TTL!).
	// Even with AdjustmentCache hot, expired entry MUST stop applying immediately!
	h.advance(1 * time.Second)
	alice = h.identity("alice")
	code, st := h.getStatus(alice, nil, "child-seat", "")
	if code != http.StatusOK || st.Limit != "1" || st.Spent != "2" || st.Remaining != "0" || !st.OverLimit {
		t.Fatalf("stale cache extended top-up past exact ExpiresAt! status(%d)=%+v", code, st)
	}
	// Request 3 must now fail 429 on child-seat because top-up expired back to 1 (2 >= 1).
	quotaHostTestStatus(t, h.executeRequest(alice, "gemini-2.5-flash", "req-3-expired"), http.StatusTooManyRequests)

	// 3. Re-add large valid child top-up (+100) and verify parent hard cap (3) NEVER gets bypassed in same tx!
	topBig := h.callAPI(admin, []models.IAMRole{models.RoleAdmin}, http.MethodPost, "/api/v1/budgets/child-seat/top-ups", map[string]any{
		"scope_key":  scopeAlice,
		"amount":     "100",
		"expires_at": h.currentTime().Add(time.Hour),
		"reason":     "big boost",
	})
	if topBig.Code != http.StatusCreated && topBig.Code != http.StatusOK {
		t.Fatalf("POST big top-up failed: %d (%s)", topBig.Code, topBig.Body.String())
	}
	// Request 3 succeeds (parent used 3/3, child used 3/101).
	if err := h.executeRequest(alice, "gemini-2.5-flash", "req-3-parent-ok"); err != nil {
		t.Fatalf("req-3 within parent cap failed: %v", err)
	}
	// Request 4 MUST be denied by org-parent-hard-cap despite child having 98 remaining!
	err := h.executeRequest(alice, "gemini-2.5-flash", "req-4-parent-cap")
	se := quotaHostTestStatus(t, err, http.StatusTooManyRequests)
	if !strings.Contains(se.Message, "org-parent-hard-cap") {
		t.Fatalf("expected denial by org-parent-hard-cap, got: %+v", se)
	}
	_ = contracts.Version
	_ = quotaplex.Version
}
