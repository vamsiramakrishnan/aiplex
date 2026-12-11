package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type failingKindPutStore struct {
	resources.Store
	vs       resources.VersionedStore
	failKind string
	mu       sync.Mutex
	failErr  error
	getCalls atomic.Int64
}

func (s *failingKindPutStore) setFailErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failErr = err
}

func (s *failingKindPutStore) KindVersion(tenant, kind string) uint64 {
	return s.vs.KindVersion(tenant, kind)
}

func (s *failingKindPutStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if kind == budgets.KindAdjustment {
		s.getCalls.Add(1)
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

func (s *failingKindPutStore) Put(ctx context.Context, rec resources.Record, expected uint64) (resources.Record, error) {
	if rec.Kind == s.failKind {
		s.mu.Lock()
		err := s.failErr
		s.mu.Unlock()
		if err != nil {
			return resources.Record{}, err
		}
	}
	return s.Store.Put(ctx, rec, expected)
}

type topUpFailingAuditStore struct {
	audit.Store
	appendErr error
}

func (s *topUpFailingAuditStore) Append(ctx context.Context, e audit.Event) error {
	if s.appendErr != nil {
		return s.appendErr
	}
	return s.Store.Append(ctx, e)
}

func withIdentityAndRoles(req *http.Request, id *models.WIFIdentity, roles ...models.IAMRole) *http.Request {
	ctx := context.WithValue(req.Context(), keyRequestID, "req-topup-test")
	if id != nil {
		ctx = context.WithValue(ctx, keyWIFIdentity, id)
		ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
			TenantID: "tenant",
			Identity: *id,
			Roles:    roles,
		})
	}
	return req.WithContext(ctx)
}

func TestTopUpRequestsAuthzNonDisclosureAndDelegatedRejection(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store := resources.NewMemoryStore()
	topUpStore := budgets.NewTopUpRequestStore(store)

	aliceID := makeVerifiedWIFIdentity(t, "alice", "alice@example.com", []string{"finops"}, true, now)
	charlieID := makeVerifiedWIFIdentity(t, "charlie", "charlie@example.com", []string{"sales"}, true, now)
	managerID := makeVerifiedWIFIdentity(t, "manager", "manager@example.com", []string{"finops"}, true, now)
	delegatedID := makeVerifiedWIFIdentity(t, "manager", "manager@example.com", []string{"finops"}, true, now)
	delegatedID.ActorID = "agent-bot-1"

	created, err := topUpStore.Create(context.Background(), budgets.TopUpRequest{
		TenantID:        "tenant",
		BudgetID:        "eng-seat",
		ScopeKey:        "principal:" + aliceID.PrincipalID,
		PrincipalID:     aliceID.PrincipalID,
		WindowStart:     now.Add(-time.Hour),
		WindowEnd:       now.Add(23 * time.Hour),
		Unit:            budgets.UnitRequests,
		RequestedAmount: "5",
		Justification:   "extra quota for demo",
		ApproverGroups:  []string{"finops"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	h := NewTopUpRequestsHandler(TopUpRequestsConfig{
		Store:      store,
		TopUpStore: topUpStore,
		Tenant:     func(*http.Request) (string, error) { return "tenant", nil },
		Now:        func() time.Time { return now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		h.Mount(r)
	})

	// 1. Delegated agent deciding returns 403 TOP_UP_FORBIDDEN (never bare "FORBIDDEN").
	reqDel := withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+created.ID+"/decide", bytes.NewBufferString(`{"decision":"approve"}`)),
		delegatedID, models.RoleAdmin,
	)
	wDel := httptest.NewRecorder()
	router.ServeHTTP(wDel, reqDel)
	if wDel.Code != http.StatusForbidden || !strings.Contains(wDel.Body.String(), "TOP_UP_FORBIDDEN") {
		t.Fatalf("delegated decide = %d %s, want 403 TOP_UP_FORBIDDEN", wDel.Code, wDel.Body.String())
	}

	// 2. Self-approval blocked with 403 SELF_APPROVAL_FORBIDDEN (even when requester is admin/finops).
	reqSelf := withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+created.ID+"/decide", bytes.NewBufferString(`{"decision":"approve"}`)),
		aliceID, models.RoleAdmin,
	)
	wSelf := httptest.NewRecorder()
	router.ServeHTTP(wSelf, reqSelf)
	if wSelf.Code != http.StatusForbidden || !strings.Contains(wSelf.Body.String(), "SELF_APPROVAL_FORBIDDEN") {
		t.Fatalf("self-approval = %d %s, want 403 SELF_APPROVAL_FORBIDDEN", wSelf.Code, wSelf.Body.String())
	}

	// 3. Unauthorized non-approver deciding returns 403 TOP_UP_FORBIDDEN (never bare "FORBIDDEN").
	reqUnauthz := withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+created.ID+"/decide", bytes.NewBufferString(`{"decision":"approve"}`)),
		charlieID,
	)
	wUnauthz := httptest.NewRecorder()
	router.ServeHTTP(wUnauthz, reqUnauthz)
	if wUnauthz.Code != http.StatusForbidden || !strings.Contains(wUnauthz.Body.String(), "TOP_UP_FORBIDDEN") {
		t.Fatalf("unauthorized decide = %d %s, want 403 TOP_UP_FORBIDDEN", wUnauthz.Code, wUnauthz.Body.String())
	}

	// 4. Invisible GET /{id} for charlie returns 404 NOT_FOUND (not 403!).
	reqGetCharlie := withIdentityAndRoles(
		httptest.NewRequest(http.MethodGet, "/api/v1/top-up-requests/"+created.ID, nil),
		charlieID,
	)
	wGetCharlie := httptest.NewRecorder()
	router.ServeHTTP(wGetCharlie, reqGetCharlie)
	if wGetCharlie.Code != http.StatusNotFound || !strings.Contains(wGetCharlie.Body.String(), "NOT_FOUND") {
		t.Fatalf("invisible GET = %d %s, want 404 NOT_FOUND", wGetCharlie.Code, wGetCharlie.Body.String())
	}

	// 5. Eligible approver (manager in finops group) CAN view GET /{id} and sees it in GET /.
	reqGetMgr := withIdentityAndRoles(
		httptest.NewRequest(http.MethodGet, "/api/v1/top-up-requests/"+created.ID, nil),
		managerID,
	)
	wGetMgr := httptest.NewRecorder()
	router.ServeHTTP(wGetMgr, reqGetMgr)
	if wGetMgr.Code != http.StatusOK {
		t.Fatalf("manager GET = %d %s, want 200", wGetMgr.Code, wGetMgr.Body.String())
	}
	reqListMgr := withIdentityAndRoles(
		httptest.NewRequest(http.MethodGet, "/api/v1/top-up-requests", nil),
		managerID,
	)
	wListMgr := httptest.NewRecorder()
	router.ServeHTTP(wListMgr, reqListMgr)
	if wListMgr.Code != http.StatusOK || !strings.Contains(wListMgr.Body.String(), created.ID) {
		t.Fatalf("manager GET list = %d %s", wListMgr.Code, wListMgr.Body.String())
	}
}

func TestTopUpRequestsApproveTwoPhaseCASReceiptAuditAlertAndZeroCounterReset(t *testing.T) {
	// Set up a live QuotaHost enforcing a per_principal request budget (limit=1/day).
	seatBudget := budgets.Budget{
		ID:          "seat-req",
		DisplayName: "Seat Requests",
		Limit:       budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:      budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		Partition:   budgets.PartitionPerPrincipal,
		Members:     budgets.Members{Groups: []quotaplex.GroupRef{budgetTestGroup("engineering")}},
	}
	bh := budgetHostNew(t, seatBudget)
	now := bh.now

	mem := resources.NewMemoryStore()
	counting := &failingKindPutStore{Store: mem, vs: mem, failKind: budgets.KindAdjustment}
	putBudgetRecord(t, counting, "tenant", seatBudget)

	adjCache := NewAdjustmentCache(counting)
	adjCache.Now = func() time.Time { return bh.now }
	bh.host.SetBudgetAdjustments(adjCache)

	// Determine the canonical principal IDs produced by bh.call (via quotaHostTestIdentity).
	alicePrincipal := quotaHostTestIdentity(t, bh.now, func(c map[string]any) { c["sub"] = "alice"; c["groups"] = []any{"engineering"} }).PrincipalID
	bobPrincipal := quotaHostTestIdentity(t, bh.now, func(c map[string]any) { c["sub"] = "bob"; c["groups"] = []any{"engineering"} }).PrincipalID
	aliceScope := "principal:" + alicePrincipal
	bobScope := "principal:" + bobPrincipal

	// Warm AdjustmentCache for BOTH alice and bob before approval so we can prove
	// targeted InvalidateKey evicts alice while keeping bob warm.
	for _, scope := range []string{aliceScope, bobScope} {
		if adj, found, err := adjCache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-req", scope); err != nil || found || adj != nil {
			t.Fatalf("warm cache(%s) = (%+v, %v, %v)", scope, adj, found, err)
		}
	}

	// Alice consumes 1 of 1 request -> second call is denied with 429.
	if _, err := bh.call(t, "alice", "engineering", "call-1", ""); err != nil {
		t.Fatalf("first call should succeed: %v", err)
	}
	if _, err := bh.call(t, "alice", "engineering", "call-2", ""); err == nil {
		t.Fatal("second call should be denied by limit=1")
	} else {
		var se *execution.StatusError
		if !errors.As(err, &se) || se.Status != 429 {
			t.Fatalf("expected 429, got %v", err)
		}
	}

	// Create top-up request (+2 requests expiring at window end).
	topUpStore := budgets.NewTopUpRequestStore(counting)
	winEnd := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
	created, err := topUpStore.Create(context.Background(), budgets.TopUpRequest{
		TenantID:        "tenant",
		BudgetID:        "seat-req",
		ScopeKey:        aliceScope,
		PrincipalID:     alicePrincipal,
		WindowStart:     winEnd.Add(-24 * time.Hour),
		WindowEnd:       winEnd,
		Unit:            budgets.UnitRequests,
		RequestedAmount: "2",
		Justification:   "unblock debugging",
		ApproverGroups:  []string{"finops"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	signer, err := receipts.NewEphemeralEd25519Signer("key-topup-1")
	if err != nil {
		t.Fatal(err)
	}
	auditStore := audit.NewMemoryStore(100)
	alertSink := &meTestAlertSink{}

	handler := NewTopUpRequestsHandler(TopUpRequestsConfig{
		Store:       counting,
		TopUpStore:  topUpStore,
		Adjustments: adjCache,
		Tenant:      func(*http.Request) (string, error) { return "tenant", nil },
		Audit:       auditStore,
		Signer:      signer,
		Alerts:      alertSink,
		Now:         func() time.Time { return bh.now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		handler.Mount(r)
	})

	managerID := makeVerifiedWIFIdentity(t, "manager", "manager@example.com", []string{"finops"}, true, now)
	reqApprove := withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+created.ID+"/decide", bytes.NewBufferString(`{"decision":"approve","note":"approved for sprint"}`)),
		managerID,
	)
	wApprove := httptest.NewRecorder()
	router.ServeHTTP(wApprove, reqApprove)
	if wApprove.Code != http.StatusOK {
		t.Fatalf("approve failed: %d %s", wApprove.Code, wApprove.Body.String())
	}

	var approved budgets.TopUpRequest
	if err := json.Unmarshal(wApprove.Body.Bytes(), &approved); err != nil {
		t.Fatal(err)
	}
	wantEntryID := "tur-" + created.ID
	if approved.Status != budgets.TopUpStatusApproved || approved.ApprovedAmount != "2" ||
		approved.AdjustmentEntryID != wantEntryID || approved.DecidedBy != managerID.PrincipalID || approved.DecidedAt == nil {
		t.Fatalf("unexpected approved top-up request: %+v", approved)
	}
	if approved.Receipt == nil || !approved.Receipt.Signed || approved.Receipt.KeyID != "key-topup-1" ||
		approved.Receipt.Signature == "" || approved.Receipt.PayloadSHA256 == "" {
		t.Fatalf("expected signed receipt, got %+v", approved.Receipt)
	}

	// Verify Ed25519 receipt cryptographically against signer public key.
	verifyRec := receipts.TopUpDecisionReceipt{
		Type:              receipts.TopUpDecisionReceiptDomain,
		RequestID:         approved.ID,
		TenantID:          approved.TenantID,
		BudgetID:          approved.BudgetID,
		PrincipalID:       approved.PrincipalID,
		Decision:          approved.Status,
		ApprovedAmount:    approved.ApprovedAmount,
		Currency:          approved.Currency,
		Unit:              approved.Unit,
		WindowEnd:         approved.WindowEnd,
		AdjustmentID:      approved.AdjustmentID,
		AdjustmentEntryID: approved.AdjustmentEntryID,
		DecidedBy:         approved.DecidedBy,
		DecidedAt:         *approved.DecidedAt,
		KeyID:             approved.Receipt.KeyID,
		PayloadSHA256:     approved.Receipt.PayloadSHA256,
		Signature:         approved.Receipt.Signature,
	}
	if err := receipts.VerifyTopUpDecision(verifyRec, signer.PublicKey()); err != nil {
		t.Fatalf("VerifyTopUpDecision failed: %v", err)
	}

	// Verify audit event was appended.
	auditPage, err := auditStore.List(context.Background(), "tenant", audit.Filter{ResourceKind: budgets.KindTopUpRequest, ResourceID: approved.ID})
	if err != nil || len(auditPage.Events) != 1 || auditPage.Events[0].Action != "topup.approved" || auditPage.Events[0].PrincipalID != managerID.PrincipalID {
		t.Fatalf("unexpected audit events: %+v err=%v", auditPage.Events, err)
	}

	// Verify alert event was emitted.
	evs := alertSink.Events()
	if len(evs) != 1 || evs[0].Type != alerts.EventBudgetTopUpDecided ||
		evs[0].ResourceKind != budgets.KindTopUpRequest || evs[0].ResourceID != approved.ID {
		t.Fatalf("unexpected alert events: %+v", evs)
	}

	// Targeted cache invalidation: bob MUST remain a cache HIT (zero extra Store.Get).
	beforeBob := counting.getCalls.Load()
	if adj, found, err := adjCache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-req", bobScope); err != nil || found || adj != nil {
		t.Fatalf("bob cache.Get = (%+v, %v, %v)", adj, found, err)
	}
	if counting.getCalls.Load() != beforeBob {
		t.Fatalf("bob cache entry was wiped; expected targeted invalidation only")
	}

	// Zero counter reset verification:
	// Alice already spent 1; effective limit is now 1 + 2 = 3 (remaining = 2).
	// Calls 3 and 4 succeed; call 5 is denied with 429!
	if _, err := bh.call(t, "alice", "engineering", "call-3", ""); err != nil {
		t.Fatalf("call-3 after top-up should succeed: %v", err)
	}
	if _, err := bh.call(t, "alice", "engineering", "call-4", ""); err != nil {
		t.Fatalf("call-4 after top-up should succeed: %v", err)
	}
	if _, err := bh.call(t, "alice", "engineering", "call-5", ""); err == nil {
		t.Fatal("call-5 should be denied (counter must NOT have been reset; total spent = 3 of 1+2)")
	}

	// Second decide attempt returns 409 TOP_UP_CONFLICT.
	reqDup := withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+created.ID+"/decide", bytes.NewBufferString(`{"decision":"approve"}`)),
		managerID,
	)
	wDup := httptest.NewRecorder()
	router.ServeHTTP(wDup, reqDup)
	if wDup.Code != http.StatusConflict || !strings.Contains(wDup.Body.String(), "TOP_UP_CONFLICT") {
		t.Fatalf("double decide = %d %s, want 409 TOP_UP_CONFLICT", wDup.Code, wDup.Body.String())
	}
}

func TestTopUpRequestsRollbackAuditFailureUnsignedAndReject(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	mem := resources.NewMemoryStore()
	flakyStore := &failingKindPutStore{Store: mem, vs: mem, failKind: budgets.KindAdjustment}
	topUpStore := budgets.NewTopUpRequestStore(flakyStore)

	req1, err := topUpStore.Create(context.Background(), budgets.TopUpRequest{
		TenantID:        "tenant",
		BudgetID:        "seat-1",
		ScopeKey:        "principal:alice",
		PrincipalID:     "alice",
		WindowStart:     now.Add(-time.Hour),
		WindowEnd:       now.Add(23 * time.Hour),
		Unit:            budgets.UnitCost,
		Currency:        "USD",
		RequestedAmount: "20.00",
		Justification:   "test rollback",
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	auditBacking := audit.NewMemoryStore(100)
	flakyAudit := &topUpFailingAuditStore{Store: auditBacking}
	alertSink := &meTestAlertSink{}

	// No signer configured -> receipt.Signed must be false.
	handler := NewTopUpRequestsHandler(TopUpRequestsConfig{
		Store:      flakyStore,
		TopUpStore: topUpStore,
		Tenant:     func(*http.Request) (string, error) { return "tenant", nil },
		Audit:      flakyAudit,
		Signer:     nil,
		Alerts:     alertSink,
		Now:        func() time.Time { return now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		handler.Mount(r)
	})
	adminID := makeVerifiedWIFIdentity(t, "admin-1", "admin@example.com", nil, true, now)

	// 1. Adjustment Put failure rolls back TopUpRequest to pending and returns 503.
	flakyStore.setFailErr(errors.New("transient store outage"))
	wFail := httptest.NewRecorder()
	router.ServeHTTP(wFail, withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+req1.ID+"/decide", bytes.NewBufferString(`{"decision":"approve"}`)),
		adminID, models.RoleAdmin,
	))
	if wFail.Code != http.StatusServiceUnavailable || !strings.Contains(wFail.Body.String(), "TOP_UP_APPLY_FAILED") {
		t.Fatalf("adjustment failure = %d %s, want 503 TOP_UP_APPLY_FAILED", wFail.Code, wFail.Body.String())
	}
	afterRB, err := topUpStore.Get(context.Background(), "tenant", req1.ID, now)
	if err != nil || afterRB.Status != budgets.TopUpStatusPending || afterRB.DecidedBy != "" {
		t.Fatalf("expected rollback to pending, got %+v err=%v", afterRB, err)
	}

	// 2. Clear adjustment failure; inject audit.Store failure -> MUST fail closed with 503 AUDIT_UNAVAILABLE!
	flakyStore.setFailErr(nil)
	flakyAudit.appendErr = errors.New("audit disk full")
	wAuditFail := httptest.NewRecorder()
	router.ServeHTTP(wAuditFail, withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+req1.ID+"/decide", bytes.NewBufferString(`{"decision":"approve"}`)),
		adminID, models.RoleAdmin,
	))
	if wAuditFail.Code != http.StatusServiceUnavailable || !strings.Contains(wAuditFail.Body.String(), "AUDIT_UNAVAILABLE") {
		t.Fatalf("audit failure = %d %s, want 503 AUDIT_UNAVAILABLE", wAuditFail.Code, wAuditFail.Body.String())
	}

	// 3. Unsigned approval succeeds cleanly with Receipt.Signed == false.
	flakyAudit.appendErr = nil
	req2, err := topUpStore.Create(context.Background(), budgets.TopUpRequest{
		TenantID:        "tenant",
		BudgetID:        "seat-2",
		ScopeKey:        "principal:bob",
		PrincipalID:     "bob",
		WindowStart:     now.Add(-time.Hour),
		WindowEnd:       now.Add(23 * time.Hour),
		Unit:            budgets.UnitCost,
		Currency:        "USD",
		RequestedAmount: "15.00",
		Justification:   "unsigned approve",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	wUnsigned := httptest.NewRecorder()
	router.ServeHTTP(wUnsigned, withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+req2.ID+"/decide", bytes.NewBufferString(`{"decision":"approve","approved_amount":"10.00"}`)),
		adminID, models.RoleAdmin,
	))
	if wUnsigned.Code != http.StatusOK {
		t.Fatalf("unsigned approve = %d %s, want 200", wUnsigned.Code, wUnsigned.Body.String())
	}
	var unsignedResp budgets.TopUpRequest
	if err := json.Unmarshal(wUnsigned.Body.Bytes(), &unsignedResp); err != nil {
		t.Fatal(err)
	}
	if unsignedResp.Status != budgets.TopUpStatusApproved || unsignedResp.ApprovedAmount != "10.00" ||
		unsignedResp.Receipt == nil || unsignedResp.Receipt.Signed {
		t.Fatalf("unexpected unsigned approval response: %+v", unsignedResp)
	}

	// 4. Reject flow writes NO adjustment, marks rejected, appends audit, emits alert.
	req3, err := topUpStore.Create(context.Background(), budgets.TopUpRequest{
		TenantID:        "tenant",
		BudgetID:        "seat-3",
		ScopeKey:        "principal:carol",
		PrincipalID:     "carol",
		WindowStart:     now.Add(-time.Hour),
		WindowEnd:       now.Add(23 * time.Hour),
		Unit:            budgets.UnitCost,
		Currency:        "USD",
		RequestedAmount: "500.00",
		Justification:   "too big",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	wRej := httptest.NewRecorder()
	router.ServeHTTP(wRej, withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+req3.ID+"/decide", bytes.NewBufferString(`{"decision":"reject","note":"use shared pool"}`)),
		adminID, models.RoleAdmin,
	))
	if wRej.Code != http.StatusOK {
		t.Fatalf("reject = %d %s, want 200", wRej.Code, wRej.Body.String())
	}
	var rejResp budgets.TopUpRequest
	if err := json.Unmarshal(wRej.Body.Bytes(), &rejResp); err != nil {
		t.Fatal(err)
	}
	if rejResp.Status != budgets.TopUpStatusRejected || rejResp.AdjustmentID != "" || rejResp.AdjustmentEntryID != "" ||
		rejResp.Receipt == nil || rejResp.Receipt.Signed {
		t.Fatalf("unexpected reject response: %+v", rejResp)
	}
	carolAdjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat-3", "principal:carol")
	if _, gerr := mem.Get(context.Background(), "tenant", budgets.KindAdjustment, carolAdjID); !errors.Is(gerr, resources.ErrNotFound) {
		t.Fatalf("reject must not create adjustment entry, got err=%v", gerr)
	}
	rejAudit, err := auditBacking.List(context.Background(), "tenant", audit.Filter{ResourceKind: budgets.KindTopUpRequest, ResourceID: req3.ID})
	if err != nil || len(rejAudit.Events) != 1 || rejAudit.Events[0].Action != "topup.rejected" {
		t.Fatalf("unexpected reject audit events: %+v err=%v", rejAudit.Events, err)
	}
}

func TestTopUpApproveRejectsInvalidAmountPrecisionBeforeClaim(t *testing.T) {
	now := apQuotaNow
	b := budgetAPINew(t, true)
	b.h.clock = func() time.Time { return now }
	b.role(models.RoleAdmin)

	budgetRouter := chi.NewRouter()
	budgetRouter.Route("/api/v1", func(r chi.Router) {
		b.h.MountBudgets(r)
	})
	b.api = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), keyRequestID, "req-topup-prec")
		if b.identity != nil {
			ctx = context.WithValue(ctx, keyWIFIdentity, b.identity)
			ctx = context.WithValue(ctx, keyWIFAccess, b.access)
		}
		budgetRouter.ServeHTTP(w, r.WithContext(ctx))
	})

	for _, spec := range []struct {
		id   string
		body string
	}{
		{
			id:   "seat-cost",
			body: `{"id":"seat-cost","display_name":"Seat cost","limit":{"unit":"cost","currency":"USD","amount":"100.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"partition":"per_principal"}`,
		},
		{
			id:   "seat-req",
			body: `{"id":"seat-req","display_name":"Seat requests","limit":{"unit":"requests","amount":"100"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"partition":"per_principal"}`,
		},
	} {
		if w := b.call(http.MethodPut, "/api/v1/budgets/"+spec.id, spec.body); w.Code != http.StatusOK {
			t.Fatalf("put budget %s = %d %s", spec.id, w.Code, w.Body.String())
		}
	}

	topUpStore := budgets.NewTopUpRequestStore(b.h.Store)
	reqCost, err := topUpStore.Create(context.Background(), budgets.TopUpRequest{
		TenantID:        "tenant",
		BudgetID:        "seat-cost",
		ScopeKey:        "principal:alice",
		PrincipalID:     "alice",
		WindowStart:     now.Add(-time.Hour),
		WindowEnd:       now.Add(23 * time.Hour),
		Unit:            budgets.UnitCost,
		Currency:        "USD",
		RequestedAmount: "10.00",
		Justification:   "precision test",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	reqReq, err := topUpStore.Create(context.Background(), budgets.TopUpRequest{
		TenantID:        "tenant",
		BudgetID:        "seat-req",
		ScopeKey:        "principal:bob",
		PrincipalID:     "bob",
		WindowStart:     now.Add(-time.Hour),
		WindowEnd:       now.Add(23 * time.Hour),
		Unit:            budgets.UnitRequests,
		RequestedAmount: "10",
		Justification:   "fractional request test",
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	handler := NewTopUpRequestsHandler(TopUpRequestsConfig{
		Connected:  b.h,
		Store:      b.h.Store,
		TopUpStore: topUpStore,
		Tenant:     func(*http.Request) (string, error) { return "tenant", nil },
		Now:        func() time.Time { return now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		handler.Mount(r)
	})
	adminID := makeVerifiedWIFIdentity(t, "admin-1", "admin@example.com", nil, true, now)

	for _, tc := range []struct {
		reqID string
		body  string
	}{
		{reqID: reqCost.ID, body: `{"decision":"approve","approved_amount":"10.1234567"}`},
		{reqID: reqCost.ID, body: `{"decision":"approve","approved_amount":"0"}`},
		{reqID: reqReq.ID, body: `{"decision":"approve","approved_amount":"1.5"}`},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, withIdentityAndRoles(
			httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+tc.reqID+"/decide", bytes.NewBufferString(tc.body)),
			adminID, models.RoleAdmin,
		))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_SPEC") || !strings.Contains(w.Body.String(), "approved_amount") {
			t.Fatalf("decide %s (%s) = %d %s, want 400 INVALID_SPEC for approved_amount", tc.reqID, tc.body, w.Code, w.Body.String())
		}
	}

	for _, id := range []string{reqCost.ID, reqReq.ID} {
		got, gerr := topUpStore.Get(context.Background(), "tenant", id, now)
		if gerr != nil || got.Status != budgets.TopUpStatusPending || got.DecidedBy != "" {
			t.Fatalf("request %s should remain untouched pending, got %+v err=%v", id, got, gerr)
		}
	}
	if adjs, aerr := b.h.Store.List(context.Background(), "tenant", budgets.KindAdjustment); aerr != nil || len(adjs) != 0 {
		t.Fatalf("expected zero adjustments after rejected precisions, got len=%d err=%v", len(adjs), aerr)
	}
}

func TestTopUpApproveAndRejectAuditFailureRollbackAndRetry(t *testing.T) {
	now := apQuotaNow
	mem := resources.NewMemoryStore()
	topUpStore := budgets.NewTopUpRequestStore(mem)

	reqApp, err := topUpStore.Create(context.Background(), budgets.TopUpRequest{
		TenantID:        "tenant",
		BudgetID:        "seat-a",
		ScopeKey:        "principal:alice",
		PrincipalID:     "alice",
		WindowStart:     now.Add(-time.Hour),
		WindowEnd:       now.Add(23 * time.Hour),
		Unit:            budgets.UnitCost,
		Currency:        "USD",
		RequestedAmount: "20.00",
		Justification:   "approve rollback test",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	reqRej, err := topUpStore.Create(context.Background(), budgets.TopUpRequest{
		TenantID:        "tenant",
		BudgetID:        "seat-b",
		ScopeKey:        "principal:bob",
		PrincipalID:     "bob",
		WindowStart:     now.Add(-time.Hour),
		WindowEnd:       now.Add(23 * time.Hour),
		Unit:            budgets.UnitCost,
		Currency:        "USD",
		RequestedAmount: "30.00",
		Justification:   "reject rollback test",
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	auditBacking := audit.NewMemoryStore(100)
	flakyAudit := &topUpFailingAuditStore{Store: auditBacking, appendErr: errors.New("audit unavailable")}
	handler := NewTopUpRequestsHandler(TopUpRequestsConfig{
		Store:      mem,
		TopUpStore: topUpStore,
		Tenant:     func(*http.Request) (string, error) { return "tenant", nil },
		Audit:      flakyAudit,
		Now:        func() time.Time { return now },
	})
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		handler.Mount(r)
	})
	adminID := makeVerifiedWIFIdentity(t, "admin-1", "admin@example.com", nil, true, now)

	// 1. Approve audit failure -> 503 AUDIT_UNAVAILABLE, no leaked adjustment, request rolled back to pending.
	wAppFail := httptest.NewRecorder()
	router.ServeHTTP(wAppFail, withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+reqApp.ID+"/decide", bytes.NewBufferString(`{"decision":"approve"}`)),
		adminID, models.RoleAdmin,
	))
	if wAppFail.Code != http.StatusServiceUnavailable || !strings.Contains(wAppFail.Body.String(), "AUDIT_UNAVAILABLE") {
		t.Fatalf("approve audit failure = %d %s, want 503 AUDIT_UNAVAILABLE", wAppFail.Code, wAppFail.Body.String())
	}
	aliceAdjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat-a", "principal:alice")
	if rec, gerr := mem.Get(context.Background(), "tenant", budgets.KindAdjustment, aliceAdjID); !errors.Is(gerr, resources.ErrNotFound) {
		t.Fatalf("audit-failed approve leaked adjustment in store: rec=%+v err=%v", rec, gerr)
	}
	afterAppFail, err := topUpStore.Get(context.Background(), "tenant", reqApp.ID, now)
	if err != nil || afterAppFail.Status != budgets.TopUpStatusPending || afterAppFail.DecidedBy != "" {
		t.Fatalf("expected approve request rolled back to pending, got %+v err=%v", afterAppFail, err)
	}

	// 2. Reject audit failure -> 503 AUDIT_UNAVAILABLE, request rolled back to pending (not stuck rejected).
	wRejFail := httptest.NewRecorder()
	router.ServeHTTP(wRejFail, withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+reqRej.ID+"/decide", bytes.NewBufferString(`{"decision":"reject","note":"hold"}`)),
		adminID, models.RoleAdmin,
	))
	if wRejFail.Code != http.StatusServiceUnavailable || !strings.Contains(wRejFail.Body.String(), "AUDIT_UNAVAILABLE") {
		t.Fatalf("reject audit failure = %d %s, want 503 AUDIT_UNAVAILABLE", wRejFail.Code, wRejFail.Body.String())
	}
	afterRejFail, err := topUpStore.Get(context.Background(), "tenant", reqRej.ID, now)
	if err != nil || afterRejFail.Status != budgets.TopUpStatusPending || afterRejFail.DecidedBy != "" {
		t.Fatalf("expected reject request rolled back to pending, got %+v err=%v", afterRejFail, err)
	}

	// 3. Recovery: clear audit error and retry both decisions cleanly -> 200 OK.
	flakyAudit.appendErr = nil
	wAppOK := httptest.NewRecorder()
	router.ServeHTTP(wAppOK, withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+reqApp.ID+"/decide", bytes.NewBufferString(`{"decision":"approve"}`)),
		adminID, models.RoleAdmin,
	))
	if wAppOK.Code != http.StatusOK || !strings.Contains(wAppOK.Body.String(), `"status":"approved"`) {
		t.Fatalf("retry approve = %d %s, want 200 approved", wAppOK.Code, wAppOK.Body.String())
	}
	if _, gerr := mem.Get(context.Background(), "tenant", budgets.KindAdjustment, aliceAdjID); gerr != nil {
		t.Fatalf("retried approve adjustment missing: %v", gerr)
	}

	wRejOK := httptest.NewRecorder()
	router.ServeHTTP(wRejOK, withIdentityAndRoles(
		httptest.NewRequest(http.MethodPost, "/api/v1/top-up-requests/"+reqRej.ID+"/decide", bytes.NewBufferString(`{"decision":"reject","note":"hold"}`)),
		adminID, models.RoleAdmin,
	))
	if wRejOK.Code != http.StatusOK || !strings.Contains(wRejOK.Body.String(), `"status":"rejected"`) {
		t.Fatalf("retry reject = %d %s, want 200 rejected", wRejOK.Code, wRejOK.Body.String())
	}
}
