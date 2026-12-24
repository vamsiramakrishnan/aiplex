package budgets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func sampleTopUpRequest(now time.Time) TopUpRequest {
	return TopUpRequest{
		TenantID:         "acme",
		BudgetID:         "team-eng",
		OverrideGroup:    "eng-seats",
		ScopeKey:         "principal:user:alice",
		PrincipalID:      "user:alice",
		PrincipalDisplay: "Alice Engineer",
		WindowID:         "monthly",
		WindowStart:      now.Add(-24 * time.Hour),
		WindowEnd:        now.Add(24 * time.Hour),
		Unit:             UnitCost,
		Currency:         "USD",
		RequestedAmount:  "25.00",
		Justification:    "Running load test suite for release v0.6",
		SurveyResponses: map[string]string{
			"cost_center": "CC-100",
			"ticket":      "ENG-42",
		},
		ApproverGroups: []string{"okta:finops", "platform-leads"},
		ApproverRoles:  []string{"finops_approver"},
	}
}

func TestTopUpRequestValidationAndDecode(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	valid := sampleTopUpRequest(now)
	valid.ID = "tur_0123456789abcdef01234567"
	valid.Status = TopUpStatusPending
	valid.CreatedAt = now
	valid.UpdatedAt = now
	valid.ExpiresAt = valid.WindowEnd
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid TopUpRequest rejected: %v", err)
	}

	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeTopUpRequest(valid.ID, raw)
	if err != nil || decoded.ID != valid.ID || decoded.RequestedAmount != "25.00" {
		t.Fatalf("DecodeTopUpRequest failed: %+v err=%v", decoded, err)
	}
	if _, err := DecodeTopUpRequest(valid.ID, []byte(`{"id":"tur_0123456789abcdef01234567","extra":1}`)); err == nil {
		t.Fatal("DecodeTopUpRequest accepted unknown field")
	}
	if _, err := DecodeTopUpRequest("tur_ffffffffffffffffffffffff", raw); err == nil {
		t.Fatal("DecodeTopUpRequest accepted id mismatch")
	}
	if _, err := DecodeTopUpRequest(valid.ID, append(append([]byte(nil), raw...), []byte(" {}")...)); err == nil {
		t.Fatal("DecodeTopUpRequest accepted trailing data")
	}

	// Token top-up requires whole integer amount and no currency.
	tokReq := valid
	tokReq.Unit = UnitTokens
	tokReq.Currency = ""
	tokReq.RequestedAmount = "10000"
	if err := tokReq.Validate(); err != nil {
		t.Fatalf("valid token TopUpRequest rejected: %v", err)
	}

	tooManyGroups := make([]string, MaxTopUpApproverGroups+1)
	for i := range tooManyGroups {
		tooManyGroups[i] = fmt.Sprintf("grp-%d", i)
	}
	tooManyRoles := make([]string, MaxTopUpApproverRoles+1)
	for i := range tooManyRoles {
		tooManyRoles[i] = fmt.Sprintf("role-%d", i)
	}
	tooManySurvey := map[string]string{}
	for i := 0; i < MaxTopUpSurveyEntries+1; i++ {
		tooManySurvey[fmt.Sprintf("k%d", i)] = "v"
	}

	badCases := map[string]func(*TopUpRequest){
		"bad_id":                 func(r *TopUpRequest) { r.ID = "elev_0123456789abcdef01234567" },
		"empty_tenant":           func(r *TopUpRequest) { r.TenantID = "" },
		"bad_budget":             func(r *TopUpRequest) { r.BudgetID = "bad budget" },
		"bad_scope_prefix":       func(r *TopUpRequest) { r.ScopeKey = "actor:user:alice" },
		"mismatched_scope":       func(r *TopUpRequest) { r.ScopeKey = "principal:user:bob" },
		"empty_principal":        func(r *TopUpRequest) { r.PrincipalID = "" },
		"window_inverted":        func(r *TopUpRequest) { r.WindowEnd = r.WindowStart },
		"bad_unit":               func(r *TopUpRequest) { r.Unit = "dollars" },
		"missing_currency":       func(r *TopUpRequest) { r.Currency = "" },
		"tokens_with_currency":   func(r *TopUpRequest) { r.Unit = UnitTokens; r.RequestedAmount = "10"; r.Currency = "USD" },
		"tokens_with_decimal":    func(r *TopUpRequest) { r.Unit = UnitTokens; r.Currency = ""; r.RequestedAmount = "10.5" },
		"zero_amount":            func(r *TopUpRequest) { r.RequestedAmount = "0.00" },
		"negative_amount":        func(r *TopUpRequest) { r.RequestedAmount = "-5.00" },
		"approved_no_amount":     func(r *TopUpRequest) { r.Status = TopUpStatusApproved; r.ApprovedAmount = "" },
		"blank_justification":    func(r *TopUpRequest) { r.Justification = "   " },
		"long_justification":     func(r *TopUpRequest) { r.Justification = strings.Repeat("x", MaxTopUpJustificationBytes+1) },
		"control_justification":  func(r *TopUpRequest) { r.Justification = "line1\nline2" },
		"too_many_survey":        func(r *TopUpRequest) { r.SurveyResponses = tooManySurvey },
		"survey_key_space":       func(r *TopUpRequest) { r.SurveyResponses = map[string]string{"bad key": "ok"} },
		"survey_key_long":        func(r *TopUpRequest) { r.SurveyResponses = map[string]string{strings.Repeat("k", 65): "ok"} },
		"survey_val_long":        func(r *TopUpRequest) { r.SurveyResponses = map[string]string{"k": strings.Repeat("v", 513)} },
		"survey_val_ctrl":        func(r *TopUpRequest) { r.SurveyResponses = map[string]string{"k": "bad\x00val"} },
		"too_many_groups":        func(r *TopUpRequest) { r.ApproverGroups = tooManyGroups },
		"too_many_roles":         func(r *TopUpRequest) { r.ApproverRoles = tooManyRoles },
		"bad_status":             func(r *TopUpRequest) { r.Status = "unknown" },
		"updated_before_created": func(r *TopUpRequest) { r.UpdatedAt = r.CreatedAt.Add(-time.Second) },
		"bad_receipt_sha":        func(r *TopUpRequest) { r.Receipt = &TopUpReceipt{PayloadSHA256: "not-hex"} },
	}
	for name, mutate := range badCases {
		r := valid.Clone()
		mutate(&r)
		if err := r.Validate(); err == nil {
			t.Errorf("%s: expected validation failure", name)
		}
	}
}

func TestTopUpSurveyValidation(t *testing.T) {
	t.Parallel()
	questions := []TopUpSurveyQuestion{
		{Key: "env", Prompt: "Target environment", Required: true, AllowedValues: []string{"staging", "prod"}},
		{Key: "ticket", Prompt: "Tracking ticket", Required: false},
	}
	if err := ValidateSurveyQuestions(questions); err != nil {
		t.Fatalf("valid questions failed: %v", err)
	}
	if err := ValidateSurveyResponses(questions, map[string]string{"env": "prod", "ticket": "INC-9"}); err != nil {
		t.Fatalf("valid responses failed: %v", err)
	}
	if err := ValidateSurveyResponses(questions, map[string]string{"env": "staging"}); err != nil {
		t.Fatalf("optional question omitted should succeed: %v", err)
	}

	// Missing required key, blank required key, and invalid allowed_value fail closed.
	for name, resp := range map[string]map[string]string{
		"missing_required": {"ticket": "INC-9"},
		"blank_required":   {"env": "   "},
		"bad_allowed":      {"env": "dev"},
		"bad_map_key":      {"env": "prod", "has space": "1"},
	} {
		if err := ValidateSurveyResponses(questions, resp); err == nil {
			t.Errorf("%s: expected ValidateSurveyResponses to fail closed", name)
		}
	}

	// Duplicate question keys and invalid prompt fail.
	if err := ValidateSurveyQuestions([]TopUpSurveyQuestion{
		{Key: "dup", Prompt: "One"},
		{Key: "dup", Prompt: "Two"},
	}); err == nil {
		t.Fatal("expected duplicate survey question key rejection")
	}
	if err := ValidateSurveyQuestions([]TopUpSurveyQuestion{
		{Key: "ok", Prompt: "   "},
	}); err == nil {
		t.Fatal("expected blank survey question prompt rejection")
	}
}

func TestTopUpCanDecideAuthorization(t *testing.T) {
	t.Parallel()
	req := TopUpRequest{
		PrincipalID:    "user:alice",
		ApproverGroups: []string{"okta:finops", "eng-leads"},
		ApproverRoles:  []string{"finops_approver"},
	}

	// Empty principal, delegated/agent callers, and self-approval blocked.
	if CanDecide(TopUpApprover{PrincipalID: "", Roles: []string{"admin"}}, req) {
		t.Fatal("empty principal_id must not decide")
	}
	if CanDecide(TopUpApprover{PrincipalID: "user:bob", ActorID: "agent:helper", Roles: []string{"finops_approver"}}, req) {
		t.Fatal("delegated actor_id caller must not decide")
	}
	if CanDecide(TopUpApprover{PrincipalID: "user:bob", Delegated: true, Roles: []string{"finops_approver"}}, req) {
		t.Fatal("delegated caller must not decide")
	}
	if CanDecide(TopUpApprover{PrincipalID: "user:bob", Roles: []string{"agent", "finops_approver"}}, req) {
		t.Fatal("agent-role caller must not decide")
	}
	if CanDecide(TopUpApprover{PrincipalID: "user:alice", Roles: []string{"finops_approver"}, Groups: []string{"okta:finops"}}, req) {
		t.Fatal("self-approval must be blocked unless AllowSelfApproval=true")
	}
	if !CanDecide(TopUpApprover{PrincipalID: "user:alice", AllowSelfApproval: true, Roles: []string{"finops_approver"}}, req) {
		t.Fatal("AllowSelfApproval=true with matching role should succeed")
	}

	// Exact source:group and unqualified group against verified source:group match; cross-source/unqualified against qualified fail.
	if !CanDecide(TopUpApprover{PrincipalID: "user:bob", Groups: []string{"okta:finops"}}, req) {
		t.Fatal("exact source:group match failed")
	}
	if !CanDecide(TopUpApprover{PrincipalID: "user:bob", Groups: []string{"google:eng-leads"}}, req) {
		t.Fatal("unqualified approver_group should match verified source:group")
	}
	if CanDecide(TopUpApprover{PrincipalID: "user:bob", Groups: []string{"google:finops", "finops"}}, req) {
		t.Fatal("wrong source or unqualified group must not satisfy qualified okta:finops")
	}

	// Restricted ApproverRoles blocks non-matching deployer/admin unless listed; unrestricted falls back to admin/deployer.
	if CanDecide(TopUpApprover{PrincipalID: "user:bob", Roles: []string{"deployer"}}, req) {
		t.Fatal("unlisted deployer role should not match when ApproverRoles/ApproverGroups restricted")
	}
	unrestricted := TopUpRequest{PrincipalID: "user:alice"}
	if !CanDecide(TopUpApprover{PrincipalID: "user:bob", Roles: []string{"admin"}}, unrestricted) {
		t.Fatal("admin should satisfy unrestricted top-up request")
	}
	if !CanDecide(TopUpApprover{PrincipalID: "user:bob", Roles: []string{"deployer"}}, unrestricted) {
		t.Fatal("deployer should satisfy unrestricted top-up request")
	}
	if CanDecide(TopUpApprover{PrincipalID: "user:bob", Roles: []string{"viewer"}}, unrestricted) {
		t.Fatal("viewer must not satisfy unrestricted top-up request")
	}
}

func TestTopUpStoreCreateCapsLazyExpiryAndList(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()
	store := NewTopUpRequestStore(resStore)
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	base := sampleTopUpRequest(now)
	base.ExpiresAt = time.Time{} // should default to WindowEnd
	created, err := store.Create(ctx, base, now)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if !ValidTopUpRequestID(created.ID) || created.Status != TopUpStatusPending || !created.ExpiresAt.Equal(base.WindowEnd) || created.Revision != 1 {
		t.Fatalf("unexpected created top-up request: %+v", created)
	}

	// Duplicate pending request for same (principal, budget_id, window_id, window_start) fails.
	if _, err := store.Create(ctx, base, now.Add(time.Minute)); !errors.Is(err, ErrDuplicatePendingTopUp) || !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected ErrDuplicatePendingTopUp + ErrConflict, got %v", err)
	}

	// Different window_id or window_start or budget_id succeeds up to max 5 pending per principal.
	for i := 2; i <= DefaultMaxPendingPerPrincipal; i++ {
		next := base
		next.BudgetID = fmt.Sprintf("budget-%d", i)
		if _, err := store.Create(ctx, next, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("create %d failed: %v", i, err)
		}
	}
	sixth := base
	sixth.BudgetID = "budget-6"
	if _, err := store.Create(ctx, sixth, now.Add(6*time.Minute)); !errors.Is(err, ErrTooManyPendingTopUps) || !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected ErrTooManyPendingTopUps + ErrConflict, got %v", err)
	}

	// Another principal is unaffected.
	bobReq := base
	bobReq.PrincipalID = "user:bob"
	bobReq.ScopeKey = "principal:user:bob"
	if _, err := store.Create(ctx, bobReq, now.Add(7*time.Minute)); err != nil {
		t.Fatalf("other principal create failed: %v", err)
	}

	// At exact ExpiresAt boundary, Get lazily expires the request via CAS.
	gotExpired, err := store.Get(ctx, "acme", created.ID, base.WindowEnd)
	if err != nil || gotExpired.Status != TopUpStatusExpired || gotExpired.Revision <= created.Revision {
		t.Fatalf("expected lazy expiry on Get at exact boundary, got %+v err=%v", gotExpired, err)
	}

	// List lazy-expires remaining stale items for Alice when now moves past all WindowEnd,
	// allowing Alice to create a fresh request afterwards.
	afterAllExp := base.WindowEnd.Add(time.Second)
	pendingAfter, err := store.List(ctx, "acme", TopUpFilter{PrincipalID: "user:alice", Status: TopUpStatusPending}, afterAllExp)
	if err != nil || len(pendingAfter) != 0 {
		t.Fatalf("expected 0 pending requests after lazy expiry in List, got %+v err=%v", pendingAfter, err)
	}
	expiredList, err := store.List(ctx, "acme", TopUpFilter{PrincipalID: "user:alice", Status: TopUpStatusExpired, Limit: 3}, afterAllExp)
	if err != nil || len(expiredList) != 3 {
		t.Fatalf("expected 3 limited expired requests, got %d err=%v", len(expiredList), err)
	}
	for i := 1; i < len(expiredList); i++ {
		if expiredList[i].CreatedAt.After(expiredList[i-1].CreatedAt) {
			t.Fatalf("List not sorted newest first: %v before %v", expiredList[i-1].CreatedAt, expiredList[i].CreatedAt)
		}
	}

	fresh := sampleTopUpRequest(afterAllExp)
	if _, err := store.Create(ctx, fresh, afterAllExp); err != nil {
		t.Fatalf("Create after lazy expiry failed: %v", err)
	}
}

type failingPutStore struct {
	resources.Store
	failNextPut atomic.Bool
}

func (s *failingPutStore) Put(ctx context.Context, r resources.Record, expected uint64) (resources.Record, error) {
	if s.failNextPut.Swap(false) {
		return resources.Record{}, resources.ErrConflict
	}
	return s.Store.Put(ctx, r, expected)
}

func TestTopUpClaimFinalizeRollbackCancelAndConcurrency(t *testing.T) {
	ctx := context.Background()
	rawStore := resources.NewMemoryStore()
	casWrap := &failingPutStore{Store: rawStore}
	store := NewTopUpRequestStore(casWrap)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	req, err := store.Create(ctx, sampleTopUpRequest(now), now)
	if err != nil {
		t.Fatal(err)
	}

	approver := TopUpApprover{
		PrincipalID: "user:carol",
		Groups:      []string{"okta:finops"},
	}

	// Self-approval blocked with ErrSelfApproval + ErrTopUpForbidden.
	if _, err := store.ClaimDecision(ctx, "acme", req.ID, TopUpApprover{
		PrincipalID: "user:alice",
		Roles:       []string{"finops_approver"},
	}, TopUpDecisionApprove, "10.00", "need more", now.Add(time.Minute)); !errors.Is(err, ErrSelfApproval) || !errors.Is(err, ErrTopUpForbidden) {
		t.Fatalf("expected ErrSelfApproval + ErrTopUpForbidden, got %v", err)
	}

	// Zero or negative approved amount rejected.
	if _, err := store.ClaimDecision(ctx, "acme", req.ID, approver, TopUpDecisionApprove, "0.00", "no", now.Add(time.Minute)); err == nil {
		t.Fatal("expected zero approved_amount rejection")
	}

	// CAS conflict during ClaimDecision leaves request pending.
	casWrap.failNextPut.Store(true)
	if _, err := store.ClaimDecision(ctx, "acme", req.ID, approver, TopUpDecisionApprove, "20.00", "ok", now.Add(time.Minute)); !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected ErrConflict on simulated stale Put, got %v", err)
	}
	stillPending, err := store.Get(ctx, "acme", req.ID, now.Add(time.Minute))
	if err != nil || stillPending.Status != TopUpStatusPending {
		t.Fatalf("expected pending after CAS failure, got %+v err=%v", stillPending, err)
	}

	// Phase 1 ClaimDecision -> approving, then RollbackDecision -> pending.
	claimed, err := store.ClaimDecision(ctx, "acme", req.ID, approver, TopUpDecisionApprove, "20.00", "trying", now.Add(2*time.Minute))
	if err != nil || claimed.Status != TopUpStatusApproving || claimed.ApprovedAmount != "20.00" || claimed.DecidedBy != "user:carol" {
		t.Fatalf("ClaimDecision failed: %+v err=%v", claimed, err)
	}
	if _, err := store.ClaimDecision(ctx, "acme", req.ID, approver, TopUpDecisionApprove, "20.00", "dup", now.Add(2*time.Minute)); !errors.Is(err, ErrInvalidTransition) || !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected ErrInvalidTransition on double claim, got %v", err)
	}
	rolledBack, err := store.RollbackDecision(ctx, "acme", req.ID, "adjustment write failed", now.Add(3*time.Minute))
	if err != nil || rolledBack.Status != TopUpStatusPending || rolledBack.ApprovedAmount != "" || rolledBack.DecidedBy != "" || rolledBack.DecidedAt != nil {
		t.Fatalf("RollbackDecision failed: %+v err=%v", rolledBack, err)
	}
	if _, err := store.RollbackDecision(ctx, "acme", req.ID, "", now.Add(3*time.Minute)); !errors.Is(err, ErrInvalidTransition) || !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected ErrInvalidTransition rolling back pending request, got %v", err)
	}

	// Re-claim and FinalizeDecision -> approved with receipt.
	claimed2, err := store.ClaimDecision(ctx, "acme", req.ID, approver, TopUpDecisionApprove, "15.00", "approved partial", now.Add(4*time.Minute))
	if err != nil || claimed2.Status != TopUpStatusApproving {
		t.Fatalf("re-claim failed: %+v err=%v", claimed2, err)
	}
	receipt := &TopUpReceipt{
		KeyID:         "k1",
		PayloadSHA256: strings.Repeat("a", 64),
		Signature:     "c2ln",
		Signed:        true,
		RecordedAt:    now.Add(5 * time.Minute),
	}
	finalized, err := store.FinalizeDecision(ctx, "acme", req.ID, "budget:team-eng/abc", "tu-1", receipt, now.Add(5*time.Minute))
	if err != nil || finalized.Status != TopUpStatusApproved || finalized.AdjustmentID != "budget:team-eng/abc" || finalized.AdjustmentEntryID != "tu-1" || finalized.Receipt == nil || !finalized.Receipt.Signed {
		t.Fatalf("FinalizeDecision failed: %+v err=%v", finalized, err)
	}
	if _, err := store.FinalizeDecision(ctx, "acme", req.ID, "budget:team-eng/abc", "tu-1", receipt, now.Add(6*time.Minute)); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("expected ErrInvalidTransition on second FinalizeDecision, got %v", err)
	}

	// Reject flow via ClaimDecision -> FinalizeDecision.
	rejIn := sampleTopUpRequest(now)
	rejIn.BudgetID = "budget-reject"
	rejReq, err := store.Create(ctx, rejIn, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimDecision(ctx, "acme", rejReq.ID, approver, TopUpDecisionReject, "", "over policy cap", now.Add(time.Minute)); err != nil {
		t.Fatalf("reject ClaimDecision failed: %v", err)
	}
	rejFinal, err := store.FinalizeDecision(ctx, "acme", rejReq.ID, "", "", nil, now.Add(2*time.Minute))
	if err != nil || rejFinal.Status != TopUpStatusRejected || rejFinal.ApprovedAmount != "" || rejFinal.AdjustmentID != "" {
		t.Fatalf("reject FinalizeDecision failed: %+v err=%v", rejFinal, err)
	}

	// Cancel flow: only requesting principal can cancel pending request.
	canIn := sampleTopUpRequest(now)
	canIn.BudgetID = "budget-cancel"
	canReq, err := store.Create(ctx, canIn, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Cancel(ctx, "acme", canReq.ID, "user:bob", "not yours", now.Add(time.Minute)); !errors.Is(err, ErrTopUpForbidden) {
		t.Fatalf("expected ErrTopUpForbidden for non-requester Cancel, got %v", err)
	}
	canceled, err := store.Cancel(ctx, "acme", canReq.ID, "user:alice", "no longer needed", now.Add(time.Minute))
	if err != nil || canceled.Status != TopUpStatusCanceled {
		t.Fatalf("Cancel failed: %+v err=%v", canceled, err)
	}

	// ClaimDecision past expiry fails closed with ErrConflict + ErrTopUpExpired.
	expIn := sampleTopUpRequest(now)
	expIn.BudgetID = "budget-exp"
	expReq, err := store.Create(ctx, expIn, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimDecision(ctx, "acme", expReq.ID, approver, TopUpDecisionApprove, "5.00", "late", expReq.ExpiresAt); !errors.Is(err, ErrTopUpExpired) || !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected ErrTopUpExpired + ErrConflict on expired ClaimDecision, got %v", err)
	}

	// Concurrent ClaimDecision race: 16 goroutines -> strictly 1 win, 15 ErrConflict.
	raceIn := sampleTopUpRequest(now)
	raceIn.BudgetID = "budget-race"
	raceReq, err := store.Create(ctx, raceIn, now)
	if err != nil {
		t.Fatal(err)
	}
	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	var wins, conflicts atomic.Int32
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := store.ClaimDecision(ctx, "acme", raceReq.ID, approver, TopUpDecisionApprove, "10.00", "go", now.Add(time.Second))
			if err == nil {
				wins.Add(1)
			} else if errors.Is(err, resources.ErrConflict) {
				conflicts.Add(1)
			} else {
				t.Errorf("unexpected ClaimDecision race err: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 || conflicts.Load() != workers-1 {
		t.Fatalf("ClaimDecision race: wins=%d conflicts=%d, want 1 and %d", wins.Load(), conflicts.Load(), workers-1)
	}
}

func TestBulkAdjustmentRunSaveDecodeAndIdempotency(t *testing.T) {
	ctx := context.Background()
	store := NewTopUpRequestStore(resources.NewMemoryStore())
	now := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)

	digest := ComputeBulkAdjustmentRequestSHA256([]byte(`{"budget_id":"team-eng","rows":[1,2]}`))
	run := BulkAdjustmentRun{
		IdempotencyKey: "idem-key-1",
		BudgetID:       "team-eng",
		RequestSHA256:  digest,
		CreatedBy:      "user:admin",
		CreatedAt:      now,
		Total:          2,
		Applied:        1,
		Failed:         1,
		Results: []BulkAdjustmentRowResult{
			{Row: 0, ScopeKey: "principal:alice", PrincipalID: "alice", AdjustmentID: "adj-1", EntryID: "e-1", Status: "applied"},
			{Row: 1, ScopeKey: "principal:bob", PrincipalID: "bob", Status: "failed", Error: "invalid amount"},
		},
	}

	saved, created, err := store.SaveBulkAdjustmentRun(ctx, "acme", run)
	if err != nil || !created || saved.ID != BulkAdjustmentRunResourceID("team-eng", "idem-key-1") || saved.Revision != 1 {
		t.Fatalf("SaveBulkAdjustmentRun create failed: created=%v saved=%+v err=%v", created, saved, err)
	}

	// Deterministic idempotent replay with same RequestSHA256 returns existing record with created=false.
	replayed, created2, err := store.SaveBulkAdjustmentRun(ctx, "acme", run)
	if err != nil || created2 || replayed.ID != saved.ID || replayed.Revision != saved.Revision {
		t.Fatalf("idempotent replay failed: created=%v replayed=%+v err=%v", created2, replayed, err)
	}

	// Reusing idempotency key with different RequestSHA256 fails closed with ErrConflict.
	different := run
	different.RequestSHA256 = ComputeBulkAdjustmentRequestSHA256([]byte(`{"budget_id":"team-eng","rows":[99]}`))
	if _, _, err := store.SaveBulkAdjustmentRun(ctx, "acme", different); !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected ErrConflict on mismatched RequestSHA256 replay, got %v", err)
	}

	// A run is replaced only at the revision that was read.
	claim := BulkAdjustmentRun{IdempotencyKey: "taken-over", BudgetID: "team-eng", RequestSHA256: digest, CreatedAt: now, Total: 2, Pending: true}
	first, _, err := store.SaveBulkAdjustmentRun(ctx, "acme", claim)
	if err != nil {
		t.Fatal(err)
	}
	claim.Revision, claim.CreatedAt = first.Revision, now.Add(time.Hour)
	second, taken, err := store.SaveBulkAdjustmentRun(ctx, "acme", claim)
	if err != nil || !taken || second.Revision != first.Revision+1 || !second.CreatedAt.Equal(claim.CreatedAt) {
		t.Fatalf("take over: taken=%v run=%+v err=%v", taken, second, err)
	}
	if late, taken, err := store.SaveBulkAdjustmentRun(ctx, "acme", claim); err != nil || taken || late.Revision != second.Revision {
		t.Fatalf("take over at a stale revision: taken=%v run=%+v err=%v", taken, late, err)
	}

	got, found, err := store.GetBulkAdjustmentRun(ctx, "acme", "team-eng", "idem-key-1")
	if err != nil || !found || got.ID != saved.ID || len(got.Results) != 2 {
		t.Fatalf("GetBulkAdjustmentRun failed: found=%v got=%+v err=%v", found, got, err)
	}
	if _, foundMissing, err := store.GetBulkAdjustmentRun(ctx, "acme", "team-eng", "missing"); err != nil || foundMissing {
		t.Fatalf("missing GetBulkAdjustmentRun = (%v, %v), want (false, nil)", foundMissing, err)
	}

	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeBulkAdjustmentRun(saved.ID, raw); err != nil {
		t.Fatalf("DecodeBulkAdjustmentRun failed: %v", err)
	}
	if _, err := DecodeBulkAdjustmentRun("wrong-id", raw); err == nil {
		t.Fatal("DecodeBulkAdjustmentRun accepted mismatched id")
	}

	// Reject malformed BulkAdjustmentRun inputs.
	badRun := run
	badRun.ID = BulkAdjustmentRunResourceID(badRun.BudgetID, badRun.IdempotencyKey)
	badRun.RequestSHA256 = "short"
	if err := badRun.Validate(); err == nil {
		t.Fatal("expected invalid request_sha256 rejection")
	}
	badCounts := run
	badCounts.ID = BulkAdjustmentRunResourceID(badCounts.BudgetID, badCounts.IdempotencyKey)
	badCounts.Applied = 3
	if err := badCounts.Validate(); err == nil {
		t.Fatal("expected invalid applied > total rejection")
	}
}

type readOnlyPutErrStore struct {
	resources.Store
}

func (s *readOnlyPutErrStore) Put(ctx context.Context, r resources.Record, expected uint64) (resources.Record, error) {
	return resources.Record{}, errors.New("transient write failure")
}

func TestTopUpCrossTenantBudgetFilterAndBestEffortGetExpiry(t *testing.T) {
	ctx := context.Background()
	mem := resources.NewMemoryStore()
	store := NewTopUpRequestStore(mem, WithMaxPendingPerPrincipal(6), WithMaxPendingPerWindow(1))
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)

	req, err := store.Create(ctx, sampleTopUpRequest(now), now)
	if err != nil {
		t.Fatal(err)
	}
	otherBudget := sampleTopUpRequest(now)
	otherBudget.BudgetID = "team-ml"
	if _, err := store.Create(ctx, otherBudget, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	// Filter by BudgetID returns only matching budget.
	filtered, err := store.List(ctx, "acme", TopUpFilter{BudgetID: "team-ml"}, now.Add(2*time.Second))
	if err != nil || len(filtered) != 1 || filtered[0].BudgetID != "team-ml" {
		t.Fatalf("BudgetID filter failed: %+v err=%v", filtered, err)
	}

	// Cross-tenant isolation: beta cannot see or claim acme's request.
	if _, err := store.Get(ctx, "beta", req.ID, now); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("expected ErrNotFound across tenants on Get, got %v", err)
	}
	if betaList, err := store.List(ctx, "beta", TopUpFilter{}, now); err != nil || len(betaList) != 0 {
		t.Fatalf("expected empty cross-tenant List, got %+v err=%v", betaList, err)
	}
	if _, err := store.ClaimDecision(ctx, "beta", req.ID, TopUpApprover{PrincipalID: "user:carol", Groups: []string{"okta:finops"}}, TopUpDecisionApprove, "10.00", "ok", now); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("expected ErrNotFound across tenants on ClaimDecision, got %v", err)
	}

	// Best-effort lazy expiry in Get returns expired even if Put fails transiently.
	roStore := NewTopUpRequestStore(&readOnlyPutErrStore{Store: mem})
	gotExp, err := roStore.Get(ctx, "acme", req.ID, req.ExpiresAt.Add(time.Second))
	if err != nil || gotExp.Status != TopUpStatusExpired {
		t.Fatalf("expected best-effort expired status on Get when Put fails, got %+v err=%v", gotExp, err)
	}
}
