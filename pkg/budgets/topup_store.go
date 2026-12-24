package budgets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// TopUpStoreOption configures a TopUpRequestStore.
type TopUpStoreOption func(*TopUpRequestStore)

// WithMaxPendingPerPrincipal overrides the per-principal active pending request cap.
func WithMaxPendingPerPrincipal(limit int) TopUpStoreOption {
	return func(s *TopUpRequestStore) {
		if limit > 0 {
			s.maxPendingPerPrincipal = limit
		}
	}
}

// WithMaxPendingPerWindow overrides the per-(principal, budget_id, window) pending request cap.
func WithMaxPendingPerWindow(limit int) TopUpStoreOption {
	return func(s *TopUpRequestStore) {
		if limit > 0 {
			s.maxPendingPerWindow = limit
		}
	}
}

// TopUpRequestStore persists tenant-scoped TopUpRequest and BulkAdjustmentRun
// resources via resources.Store CAS.
type TopUpRequestStore struct {
	res                    resources.Store
	maxPendingPerPrincipal int
	maxPendingPerWindow    int
	createMu               sync.Mutex
}

// NewTopUpRequestStore constructs a TopUpRequestStore backed by res.
func NewTopUpRequestStore(res resources.Store, opts ...TopUpStoreOption) *TopUpRequestStore {
	s := &TopUpRequestStore{
		res:                    res,
		maxPendingPerPrincipal: DefaultMaxPendingPerPrincipal,
		maxPendingPerWindow:    DefaultMaxPendingPerWindow,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func normalizeTopUpNow(now time.Time) time.Time {
	if now.IsZero() {
		return time.Now().UTC()
	}
	return now.UTC()
}

func (s *TopUpRequestStore) ensureReady(tenant string) error {
	if s == nil || s.res == nil {
		return fmt.Errorf("%w: top-up store is not configured", ErrTopUpInvalid)
	}
	if tenant == "" || !isPrintableBounded(tenant, 512, false) {
		return fmt.Errorf("%w: tenant_id is required", ErrTopUpInvalid)
	}
	return nil
}

func decodeTopUpRecord(rec resources.Record, expectedTenant string) (TopUpRequest, error) {
	if rec.TenantID != expectedTenant || rec.Kind != KindTopUpRequest {
		return TopUpRequest{}, fmt.Errorf("%w: top-up record namespace mismatch", ErrTopUpInvalid)
	}
	req, err := DecodeTopUpRequest(rec.ID, rec.Spec)
	if err != nil {
		return TopUpRequest{}, err
	}
	if req.TenantID != expectedTenant {
		return TopUpRequest{}, fmt.Errorf("%w: top-up record tenant mismatch", ErrTopUpInvalid)
	}
	req.Revision = rec.Revision
	return req, nil
}

func encodeTopUpRequest(req TopUpRequest) ([]byte, error) {
	stored := req.Clone()
	stored.Revision = 0
	return json.Marshal(stored)
}

func (s *TopUpRequestStore) tryExpireCAS(ctx context.Context, tenant string, req TopUpRequest, now time.Time) (TopUpRequest, error) {
	expired := req.Clone()
	expired.Status = TopUpStatusExpired
	expired.UpdatedAt = now
	specBytes, err := encodeTopUpRequest(expired)
	if err != nil {
		return req, err
	}
	saved, err := s.res.Put(ctx, resources.Record{
		TenantID: tenant,
		Kind:     KindTopUpRequest,
		ID:       req.ID,
		Spec:     specBytes,
	}, req.Revision)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			latestRec, getErr := s.res.Get(ctx, tenant, KindTopUpRequest, req.ID)
			if getErr == nil {
				if latestReq, decErr := decodeTopUpRecord(latestRec, tenant); decErr == nil {
					return latestReq, nil
				}
			}
			return expired, nil
		}
		return expired, err
	}
	expired.Revision = saved.Revision
	return expired, nil
}

func (s *TopUpRequestStore) expireIfDue(ctx context.Context, tenant string, req TopUpRequest, now time.Time) TopUpRequest {
	if req.Status != TopUpStatusPending || req.ExpiresAt.After(now) {
		return req
	}
	updated, err := s.tryExpireCAS(ctx, tenant, req, now)
	if err != nil {
		req.Status = TopUpStatusExpired
		req.UpdatedAt = now
		return req
	}
	return updated
}

func prepareNewTopUpCandidate(req TopUpRequest, now time.Time) (TopUpRequest, error) {
	candidate := req.Clone()
	if candidate.ScopeKey == "" && candidate.PrincipalID != "" {
		candidate.ScopeKey = "principal:" + candidate.PrincipalID
	}
	if !candidate.WindowStart.IsZero() {
		candidate.WindowStart = candidate.WindowStart.UTC()
	}
	if !candidate.WindowEnd.IsZero() {
		candidate.WindowEnd = candidate.WindowEnd.UTC()
	}
	if candidate.ExpiresAt.IsZero() {
		candidate.ExpiresAt = candidate.WindowEnd
	} else {
		candidate.ExpiresAt = candidate.ExpiresAt.UTC()
	}
	candidate.Justification = strings.TrimSpace(candidate.Justification)
	candidate.Status = TopUpStatusPending
	candidate.PendingDecision = ""
	candidate.CreatedAt = now
	candidate.UpdatedAt = now
	candidate.ApprovedAmount = ""
	candidate.DecidedBy = ""
	candidate.DecidedAt = nil
	candidate.ApproverNote = ""
	candidate.AdjustmentID = ""
	candidate.AdjustmentEntryID = ""
	candidate.Receipt = nil
	candidate.Revision = 0

	if candidate.ID == "" {
		id, err := NewTopUpRequestID()
		if err != nil {
			return TopUpRequest{}, err
		}
		candidate.ID = id
	}
	if err := candidate.Validate(); err != nil {
		return TopUpRequest{}, err
	}
	if !candidate.ExpiresAt.After(now) {
		return TopUpRequest{}, fieldErr("expires_at", "expires_at must be in the future")
	}
	return candidate, nil
}

// Create validates and creates a new pending TopUpRequest via CAS (expected=0),
// lazily expiring stale pending requests first and enforcing per-window and
// per-principal pending caps.
func (s *TopUpRequestStore) Create(ctx context.Context, req TopUpRequest, now time.Time) (TopUpRequest, error) {
	now = normalizeTopUpNow(now)
	if err := s.ensureReady(req.TenantID); err != nil {
		return TopUpRequest{}, err
	}
	candidate, err := prepareNewTopUpCandidate(req, now)
	if err != nil {
		return TopUpRequest{}, err
	}

	s.createMu.Lock()
	defer s.createMu.Unlock()

	if err := s.enforcePendingCaps(ctx, candidate, now); err != nil {
		return TopUpRequest{}, err
	}
	specBytes, err := encodeTopUpRequest(candidate)
	if err != nil {
		return TopUpRequest{}, err
	}
	saved, err := s.res.Put(ctx, resources.Record{
		TenantID: candidate.TenantID,
		Kind:     KindTopUpRequest,
		ID:       candidate.ID,
		Spec:     specBytes,
	}, 0)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return TopUpRequest{}, fmt.Errorf("%w: top-up request %q already exists", resources.ErrConflict, candidate.ID)
		}
		return TopUpRequest{}, err
	}
	candidate.Revision = saved.Revision
	return candidate.Clone(), nil
}

func (s *TopUpRequestStore) enforcePendingCaps(ctx context.Context, candidate TopUpRequest, now time.Time) error {
	recs, err := s.res.List(ctx, candidate.TenantID, KindTopUpRequest)
	if err != nil {
		return err
	}
	windowPending := 0
	principalPending := 0
	for _, rec := range recs {
		existing, decErr := decodeTopUpRecord(rec, candidate.TenantID)
		if decErr != nil {
			return decErr
		}
		if existing.Status == TopUpStatusPending && !existing.ExpiresAt.After(now) {
			expired, expErr := s.tryExpireCAS(ctx, candidate.TenantID, existing, now)
			if expErr != nil {
				return expErr
			}
			existing = expired
		}
		if existing.PrincipalID != candidate.PrincipalID {
			continue
		}
		if existing.Status != TopUpStatusPending && existing.Status != TopUpStatusApproving {
			continue
		}
		if existing.BudgetID == candidate.BudgetID &&
			existing.WindowID == candidate.WindowID &&
			existing.WindowStart.Equal(candidate.WindowStart) {
			windowPending++
			if windowPending >= s.maxPendingPerWindow {
				return fmt.Errorf("%w: %w", resources.ErrConflict, ErrDuplicatePendingTopUp)
			}
		}
		principalPending++
		if principalPending >= s.maxPendingPerPrincipal {
			return fmt.Errorf("%w: %w", resources.ErrConflict, ErrTooManyPendingTopUps)
		}
	}
	return nil
}

// Get loads one TopUpRequest by tenant and ID, applying best-effort lazy expiry
// via CAS if pending and !req.ExpiresAt.After(now).
func (s *TopUpRequestStore) Get(ctx context.Context, tenant, id string, now time.Time) (TopUpRequest, error) {
	now = normalizeTopUpNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return TopUpRequest{}, err
	}
	if !ValidTopUpRequestID(id) {
		return TopUpRequest{}, fmt.Errorf("%w: invalid top-up request id %q", ErrTopUpInvalid, id)
	}
	rec, err := s.res.Get(ctx, tenant, KindTopUpRequest, id)
	if err != nil {
		return TopUpRequest{}, err
	}
	req, err := decodeTopUpRecord(rec, tenant)
	if err != nil {
		return TopUpRequest{}, err
	}
	req = s.expireIfDue(ctx, tenant, req, now)
	return req.Clone(), nil
}

// List returns tenant top-up requests matching filter (after lazy-expiring stale
// pending requests), sorted newest first.
func (s *TopUpRequestStore) List(ctx context.Context, tenant string, filter TopUpFilter, now time.Time) ([]TopUpRequest, error) {
	now = normalizeTopUpNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return nil, err
	}
	if err := validateTopUpFilter(filter); err != nil {
		return nil, err
	}
	recs, err := s.res.List(ctx, tenant, KindTopUpRequest)
	if err != nil {
		return nil, err
	}
	out := make([]TopUpRequest, 0, len(recs))
	for _, rec := range recs {
		req, decErr := decodeTopUpRecord(rec, tenant)
		if decErr != nil {
			return nil, decErr
		}
		req = s.expireIfDue(ctx, tenant, req, now)
		if !matchesTopUpFilter(req, filter) {
			continue
		}
		out = append(out, req.Clone())
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func validateTopUpFilter(filter TopUpFilter) error {
	if filter.Limit < 0 {
		return fmt.Errorf("%w: limit cannot be negative", ErrTopUpInvalid)
	}
	if filter.Status != "" && !ValidTopUpStatus(filter.Status) {
		return fmt.Errorf("%w: invalid status filter %q", ErrTopUpInvalid, filter.Status)
	}
	if filter.PrincipalID != "" && !isPrintableBounded(filter.PrincipalID, 512, false) {
		return fmt.Errorf("%w: invalid principal_id filter", ErrTopUpInvalid)
	}
	if filter.BudgetID != "" && !idPattern.MatchString(filter.BudgetID) {
		return fmt.Errorf("%w: invalid budget_id filter", ErrTopUpInvalid)
	}
	return nil
}

func matchesTopUpFilter(req TopUpRequest, filter TopUpFilter) bool {
	if filter.Status != "" && req.Status != filter.Status {
		return false
	}
	if filter.PrincipalID != "" && req.PrincipalID != filter.PrincipalID {
		return false
	}
	if filter.BudgetID != "" && req.BudgetID != filter.BudgetID {
		return false
	}
	return true
}

func normalizeClaimDecision(decision string) (string, error) {
	switch decision {
	case TopUpDecisionApprove, TopUpStatusApproved:
		return TopUpStatusApproved, nil
	case TopUpDecisionReject, TopUpStatusRejected:
		return TopUpStatusRejected, nil
	default:
		return "", fmt.Errorf("%w: invalid decision %q", ErrTopUpInvalid, decision)
	}
}

func validateActorNote(note string) (string, error) {
	trimmed := strings.TrimSpace(note)
	if trimmed != "" && !isPrintableBounded(trimmed, MaxTopUpApproverNoteBytes, true) {
		return "", fmt.Errorf("%w: invalid approver_note", ErrTopUpInvalid)
	}
	return trimmed, nil
}

func checkClaimAuthz(actor TopUpApprover, req TopUpRequest) error {
	if strings.TrimSpace(actor.PrincipalID) == "" || !isPrintableBounded(actor.PrincipalID, 512, false) {
		return fmt.Errorf("%w: verified approver principal_id is required", ErrTopUpForbidden)
	}
	if actor.ActorID != "" || actor.Delegated || slicesContainsAgentRole(actor.Roles) {
		return fmt.Errorf("%w: delegated or agent callers cannot decide top-up requests", ErrTopUpForbidden)
	}
	if actor.PrincipalID == req.PrincipalID && !actor.AllowSelfApproval {
		return fmt.Errorf("%w: %w", ErrTopUpForbidden, ErrSelfApproval)
	}
	if !CanDecide(actor, req) {
		return fmt.Errorf("%w: actor does not satisfy approver_roles or approver_groups", ErrTopUpForbidden)
	}
	return nil
}

func slicesContainsAgentRole(roles []string) bool {
	for _, r := range roles {
		if r == "agent" {
			return true
		}
	}
	return false
}

// ClaimDecision atomically transitions a non-expired pending TopUpRequest to
// TopUpStatusApproving via CAS so the caller can apply side-effects (such as
// writing the AdjustmentEntry) before calling FinalizeDecision or RollbackDecision.
func (s *TopUpRequestStore) ClaimDecision(ctx context.Context, tenant, id string, actor TopUpApprover, decision, approvedAmount, note string, now time.Time) (TopUpRequest, error) {
	now = normalizeTopUpNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return TopUpRequest{}, err
	}
	if !ValidTopUpRequestID(id) {
		return TopUpRequest{}, fmt.Errorf("%w: invalid top-up request id %q", ErrTopUpInvalid, id)
	}
	targetStatus, err := normalizeClaimDecision(decision)
	if err != nil {
		return TopUpRequest{}, err
	}
	trimmedNote, err := validateActorNote(note)
	if err != nil {
		return TopUpRequest{}, err
	}

	rec, err := s.res.Get(ctx, tenant, KindTopUpRequest, id)
	if err != nil {
		return TopUpRequest{}, err
	}
	req, err := decodeTopUpRecord(rec, tenant)
	if err != nil {
		return TopUpRequest{}, err
	}
	if err := checkClaimAuthz(actor, req); err != nil {
		return TopUpRequest{}, err
	}
	if err := s.ensurePendingAndUnexpired(ctx, tenant, req, now); err != nil {
		return TopUpRequest{}, err
	}

	finalApprovedAmt := ""
	if targetStatus == TopUpStatusApproved {
		if !isValidPositiveBudgetAmount(approvedAmount, req.Unit) {
			return TopUpRequest{}, fieldErr("approved_amount", "approved_amount must be a positive decimal amount matching unit %q", req.Unit)
		}
		finalApprovedAmt = approvedAmount
	}

	decidedAt := now
	updated := req.Clone()
	updated.Status = TopUpStatusApproving
	updated.PendingDecision = targetStatus
	updated.ApprovedAmount = finalApprovedAmt
	updated.DecidedBy = actor.PrincipalID
	updated.DecidedAt = &decidedAt
	updated.ApproverNote = trimmedNote
	updated.UpdatedAt = now
	return s.putTopUpCAS(ctx, tenant, id, updated, rec.Revision)
}

func (s *TopUpRequestStore) ensurePendingAndUnexpired(ctx context.Context, tenant string, req TopUpRequest, now time.Time) error {
	if req.Status != TopUpStatusPending {
		if req.Status == TopUpStatusExpired {
			return fmt.Errorf("%w: %w: request already expired", resources.ErrConflict, ErrTopUpExpired)
		}
		return fmt.Errorf("%w: %w: cannot decide request in status %q", resources.ErrConflict, ErrInvalidTransition, req.Status)
	}
	if !now.Before(req.ExpiresAt) {
		if _, expErr := s.tryExpireCAS(ctx, tenant, req, now); expErr != nil {
			return expErr
		}
		return fmt.Errorf("%w: %w: request expired at %s", resources.ErrConflict, ErrTopUpExpired, req.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return nil
}

// FinalizeDecision transitions a TopUpRequest from TopUpStatusApproving to its
// claimed final status (approved or rejected) via CAS, recording adjustment and
// receipt references.
func (s *TopUpRequestStore) FinalizeDecision(ctx context.Context, tenant, id, adjustmentID, adjustmentEntryID string, receipt *TopUpReceipt, now time.Time) (TopUpRequest, error) {
	now = normalizeTopUpNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return TopUpRequest{}, err
	}
	if !ValidTopUpRequestID(id) {
		return TopUpRequest{}, fmt.Errorf("%w: invalid top-up request id %q", ErrTopUpInvalid, id)
	}
	rec, err := s.res.Get(ctx, tenant, KindTopUpRequest, id)
	if err != nil {
		return TopUpRequest{}, err
	}
	req, err := decodeTopUpRecord(rec, tenant)
	if err != nil {
		return TopUpRequest{}, err
	}
	if req.Status != TopUpStatusApproving {
		return TopUpRequest{}, fmt.Errorf("%w: %w: cannot finalize request in status %q", resources.ErrConflict, ErrInvalidTransition, req.Status)
	}
	finalStatus := req.PendingDecision
	if finalStatus == "" {
		if req.ApprovedAmount != "" {
			finalStatus = TopUpStatusApproved
		} else {
			finalStatus = TopUpStatusRejected
		}
	}
	updated := req.Clone()
	updated.Status = finalStatus
	updated.PendingDecision = ""
	updated.UpdatedAt = now
	if finalStatus == TopUpStatusApproved {
		updated.AdjustmentID = adjustmentID
		updated.AdjustmentEntryID = adjustmentEntryID
	} else {
		updated.AdjustmentID = ""
		updated.AdjustmentEntryID = ""
		updated.ApprovedAmount = ""
	}
	if receipt != nil {
		cp := receipt.Clone()
		if cp.RecordedAt.IsZero() {
			cp.RecordedAt = now
		}
		updated.Receipt = cp
	}
	if err := updated.Validate(); err != nil {
		return TopUpRequest{}, err
	}
	return s.putTopUpCAS(ctx, tenant, id, updated, rec.Revision)
}

// RollbackDecision restores a TopUpRequest from TopUpStatusApproving back to
// TopUpStatusPending via CAS if applying the budget adjustment fails before finalizing.
func (s *TopUpRequestStore) RollbackDecision(ctx context.Context, tenant, id, note string, now time.Time) (TopUpRequest, error) {
	now = normalizeTopUpNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return TopUpRequest{}, err
	}
	if !ValidTopUpRequestID(id) {
		return TopUpRequest{}, fmt.Errorf("%w: invalid top-up request id %q", ErrTopUpInvalid, id)
	}
	trimmedNote, err := validateActorNote(note)
	if err != nil {
		return TopUpRequest{}, err
	}
	rec, err := s.res.Get(ctx, tenant, KindTopUpRequest, id)
	if err != nil {
		return TopUpRequest{}, err
	}
	req, err := decodeTopUpRecord(rec, tenant)
	if err != nil {
		return TopUpRequest{}, err
	}
	if req.Status != TopUpStatusApproving {
		return TopUpRequest{}, fmt.Errorf("%w: %w: cannot rollback request in status %q", resources.ErrConflict, ErrInvalidTransition, req.Status)
	}
	updated := req.Clone()
	updated.Status = TopUpStatusPending
	updated.PendingDecision = ""
	updated.ApprovedAmount = ""
	updated.DecidedBy = ""
	updated.DecidedAt = nil
	updated.AdjustmentID = ""
	updated.AdjustmentEntryID = ""
	updated.Receipt = nil
	updated.ApproverNote = trimmedNote
	updated.UpdatedAt = now
	return s.putTopUpCAS(ctx, tenant, id, updated, rec.Revision)
}

// Cancel transitions a pending TopUpRequest to TopUpStatusCanceled via CAS when
// invoked by the requesting principal.
func (s *TopUpRequestStore) Cancel(ctx context.Context, tenant, id, principalID, note string, now time.Time) (TopUpRequest, error) {
	now = normalizeTopUpNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return TopUpRequest{}, err
	}
	if !ValidTopUpRequestID(id) {
		return TopUpRequest{}, fmt.Errorf("%w: invalid top-up request id %q", ErrTopUpInvalid, id)
	}
	if strings.TrimSpace(principalID) == "" || !isPrintableBounded(principalID, 512, false) {
		return TopUpRequest{}, fmt.Errorf("%w: verified principal_id is required", ErrTopUpForbidden)
	}
	trimmedNote, err := validateActorNote(note)
	if err != nil {
		return TopUpRequest{}, err
	}
	rec, err := s.res.Get(ctx, tenant, KindTopUpRequest, id)
	if err != nil {
		return TopUpRequest{}, err
	}
	req, err := decodeTopUpRecord(rec, tenant)
	if err != nil {
		return TopUpRequest{}, err
	}
	if req.PrincipalID != principalID {
		return TopUpRequest{}, fmt.Errorf("%w: only the requesting principal may cancel a pending top-up request", ErrTopUpForbidden)
	}
	if err := s.ensurePendingAndUnexpired(ctx, tenant, req, now); err != nil {
		return TopUpRequest{}, err
	}
	decidedAt := now
	updated := req.Clone()
	updated.Status = TopUpStatusCanceled
	updated.DecidedBy = principalID
	updated.DecidedAt = &decidedAt
	updated.ApproverNote = trimmedNote
	updated.UpdatedAt = now
	return s.putTopUpCAS(ctx, tenant, id, updated, rec.Revision)
}

func (s *TopUpRequestStore) putTopUpCAS(ctx context.Context, tenant, id string, updated TopUpRequest, expected uint64) (TopUpRequest, error) {
	specBytes, err := encodeTopUpRequest(updated)
	if err != nil {
		return TopUpRequest{}, err
	}
	saved, err := s.res.Put(ctx, resources.Record{
		TenantID: tenant,
		Kind:     KindTopUpRequest,
		ID:       id,
		Spec:     specBytes,
	}, expected)
	if err != nil {
		return TopUpRequest{}, err
	}
	updated.Revision = saved.Revision
	return updated.Clone(), nil
}

// GetBulkAdjustmentRun loads a saved BulkAdjustmentRun by (budgetID, idempotencyKey).
func GetBulkAdjustmentRun(ctx context.Context, res resources.Store, tenant, budgetID, idempotencyKey string) (BulkAdjustmentRun, bool, error) {
	if res == nil {
		return BulkAdjustmentRun{}, false, fmt.Errorf("%w: resource store is not configured", ErrTopUpInvalid)
	}
	if tenant == "" || !isPrintableBounded(tenant, 512, false) {
		return BulkAdjustmentRun{}, false, fmt.Errorf("%w: tenant_id is required", ErrTopUpInvalid)
	}
	if !idPattern.MatchString(budgetID) || idempotencyKey == "" || !isPrintableBounded(idempotencyKey, 256, false) {
		return BulkAdjustmentRun{}, false, fmt.Errorf("%w: valid budget_id and idempotency_key are required", ErrTopUpInvalid)
	}
	id := BulkAdjustmentRunResourceID(budgetID, idempotencyKey)
	rec, err := res.Get(ctx, tenant, KindBulkAdjustmentRun, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return BulkAdjustmentRun{}, false, nil
		}
		return BulkAdjustmentRun{}, false, err
	}
	run, err := DecodeBulkAdjustmentRun(rec.ID, rec.Spec)
	if err != nil {
		return BulkAdjustmentRun{}, false, err
	}
	if err := run.Validate(); err != nil {
		return BulkAdjustmentRun{}, false, err
	}
	run.Revision = rec.Revision
	return run.Clone(), true, nil
}

// SaveBulkAdjustmentRun writes run over the stored revision that it carries,
// where 0 creates it. If the stored run is at another revision by now, it returns
// (stored, false, nil) when that one is for the same request, by RequestSHA256,
// and resources.ErrConflict when it is for a different one.
func SaveBulkAdjustmentRun(ctx context.Context, res resources.Store, tenant string, run BulkAdjustmentRun) (BulkAdjustmentRun, bool, error) {
	if res == nil {
		return BulkAdjustmentRun{}, false, fmt.Errorf("%w: resource store is not configured", ErrTopUpInvalid)
	}
	if tenant == "" || !isPrintableBounded(tenant, 512, false) {
		return BulkAdjustmentRun{}, false, fmt.Errorf("%w: tenant_id is required", ErrTopUpInvalid)
	}
	candidate := run.Clone()
	if candidate.TenantID == "" {
		candidate.TenantID = tenant
	} else if candidate.TenantID != tenant {
		return BulkAdjustmentRun{}, false, fmt.Errorf("%w: tenant_id mismatch", ErrTopUpInvalid)
	}
	if candidate.ID == "" && candidate.BudgetID != "" && candidate.IdempotencyKey != "" {
		candidate.ID = BulkAdjustmentRunResourceID(candidate.BudgetID, candidate.IdempotencyKey)
	}
	expected := candidate.Revision
	candidate.Revision = 0
	if err := candidate.Validate(); err != nil {
		return BulkAdjustmentRun{}, false, err
	}
	specBytes, err := json.Marshal(candidate)
	if err != nil {
		return BulkAdjustmentRun{}, false, err
	}
	saved, err := res.Put(ctx, resources.Record{
		TenantID: tenant,
		Kind:     KindBulkAdjustmentRun,
		ID:       candidate.ID,
		Spec:     specBytes,
	}, expected)
	if err == nil {
		candidate.Revision = saved.Revision
		return candidate.Clone(), true, nil
	}
	if !errors.Is(err, resources.ErrConflict) {
		return BulkAdjustmentRun{}, false, err
	}
	existing, found, gerr := GetBulkAdjustmentRun(ctx, res, tenant, candidate.BudgetID, candidate.IdempotencyKey)
	if gerr != nil {
		return BulkAdjustmentRun{}, false, gerr
	}
	if !found {
		return BulkAdjustmentRun{}, false, resources.ErrConflict
	}
	if existing.RequestSHA256 != candidate.RequestSHA256 {
		return BulkAdjustmentRun{}, false, fmt.Errorf("%w: idempotency_key %q reused with different request payload", resources.ErrConflict, candidate.IdempotencyKey)
	}
	return existing, false, nil
}

// GetBulkAdjustmentRun loads a saved BulkAdjustmentRun from the store's backing resources.Store.
func (s *TopUpRequestStore) GetBulkAdjustmentRun(ctx context.Context, tenant, budgetID, idempotencyKey string) (BulkAdjustmentRun, bool, error) {
	if err := s.ensureReady(tenant); err != nil {
		return BulkAdjustmentRun{}, false, err
	}
	return GetBulkAdjustmentRun(ctx, s.res, tenant, budgetID, idempotencyKey)
}

// SaveBulkAdjustmentRun deterministically saves a BulkAdjustmentRun via the store's backing resources.Store.
func (s *TopUpRequestStore) SaveBulkAdjustmentRun(ctx context.Context, tenant string, run BulkAdjustmentRun) (BulkAdjustmentRun, bool, error) {
	if err := s.ensureReady(tenant); err != nil {
		return BulkAdjustmentRun{}, false, err
	}
	return SaveBulkAdjustmentRun(ctx, s.res, tenant, run)
}
