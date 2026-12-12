package elevation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Option configures an elevation Store.
type Option func(*Store)

// WithRequestTTL overrides the default pending elevation request TTL.
func WithRequestTTL(ttl time.Duration) Option {
	return func(s *Store) {
		if ttl > 0 && ttl <= MaxRequestTTL {
			s.requestTTL = ttl
		}
	}
}

// Store persists tenant-scoped elevation requests and grants using resources.Store CAS.
type Store struct {
	res        resources.Store
	requestTTL time.Duration
	createMu   sync.Mutex
}

// NewStore creates a Store backed by res.
func NewStore(res resources.Store, opts ...Option) *Store {
	s := &Store{
		res:        res,
		requestTTL: DefaultRequestTTL,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func normalizeNow(now time.Time) time.Time {
	if now.IsZero() {
		return time.Now().UTC()
	}
	return now.UTC()
}

func (s *Store) ensureReady(tenant string) error {
	if s == nil || s.res == nil {
		return fmt.Errorf("%w: elevation store is not configured", ErrInvalid)
	}
	if tenant == "" || !isPrintableBounded(tenant, maxShortFieldBytes, false) {
		return fmt.Errorf("%w: tenant_id is required", ErrInvalid)
	}
	return nil
}

func decodeRequestRecord(rec resources.Record, expectedTenant string) (Request, error) {
	if rec.TenantID != expectedTenant || rec.Kind != Kind {
		return Request{}, fmt.Errorf("%w: elevation record namespace mismatch", ErrInvalid)
	}
	var req Request
	if err := json.Unmarshal(rec.Spec, &req); err != nil {
		return Request{}, fmt.Errorf("%w: malformed elevation record: %v", ErrInvalid, err)
	}
	if req.TenantID != expectedTenant || req.ID != rec.ID {
		return Request{}, fmt.Errorf("%w: elevation record identity mismatch", ErrInvalid)
	}
	req.Revision = rec.Revision
	return req, nil
}

func encodeRequestRecord(req Request) ([]byte, error) {
	stored := req.Clone()
	stored.Revision = 0
	return json.Marshal(stored)
}

func samePendingKey(a, b Request) bool {
	return a.TenantID == b.TenantID &&
		a.PrincipalID == b.PrincipalID &&
		a.ActorID == b.ActorID &&
		a.CanonicalURI == b.CanonicalURI &&
		a.ArgsDigest == b.ArgsDigest &&
		a.AccessPointID == b.AccessPointID &&
		a.PolicyID == b.PolicyID &&
		a.RuleID == b.RuleID &&
		a.PolicyContextHash == b.PolicyContextHash
}

func callerMatchesRequest(c CallerMatch, r Request) bool {
	return c.PrincipalID != "" &&
		c.CanonicalURI != "" &&
		c.PrincipalID == r.PrincipalID &&
		c.ActorID == r.ActorID &&
		c.CanonicalURI == r.CanonicalURI &&
		c.ArgsDigest == r.ArgsDigest &&
		c.AccessPointID == r.AccessPointID &&
		c.PolicyID == r.PolicyID &&
		c.RuleID == r.RuleID &&
		c.PolicyContextHash == r.PolicyContextHash
}

// CreateOrReusePending returns an active, non-expired pending Request matching
// (TenantID, PrincipalID, ActorID, CanonicalURI, ArgsDigest) if one already exists
// (created=false), or creates and stores a new pending Request (created=true).
func (s *Store) CreateOrReusePending(ctx context.Context, req Request, now time.Time) (Request, bool, error) {
	now = normalizeNow(now)
	if err := s.ensureReady(req.TenantID); err != nil {
		return Request{}, false, err
	}
	candidate := req.Clone()
	ttl := s.requestTTL
	if ttl <= 0 {
		ttl = DefaultRequestTTL
	}
	if err := validatePendingInput(&candidate, now, ttl); err != nil {
		return Request{}, false, err
	}

	candidate.Status = StatusPending
	candidate.CreatedAt = now
	candidate.UseCount = 0
	candidate.GrantExpiresAt = nil
	candidate.DecidedBy = ""
	candidate.DecidedAt = nil
	candidate.DecisionReason = ""
	candidate.Revision = 0

	s.createMu.Lock()
	defer s.createMu.Unlock()

	recs, err := s.res.List(ctx, candidate.TenantID, Kind)
	if err != nil {
		return Request{}, false, err
	}
	var reusable *Request
	for _, rec := range recs {
		existing, decErr := decodeRequestRecord(rec, candidate.TenantID)
		if decErr != nil {
			return Request{}, false, decErr
		}
		if existing.Status != StatusPending || now.After(existing.ExpiresAt) {
			continue
		}
		if samePendingKey(existing, candidate) {
			if reusable == nil || existing.CreatedAt.After(reusable.CreatedAt) || (existing.CreatedAt.Equal(reusable.CreatedAt) && existing.ID > reusable.ID) {
				cp := existing.Clone()
				reusable = &cp
			}
		}
	}
	if reusable != nil {
		return reusable.Clone(), false, nil
	}

	if candidate.ID == "" {
		id, err := NewRequestID()
		if err != nil {
			return Request{}, false, err
		}
		candidate.ID = id
	}
	specBytes, err := encodeRequestRecord(candidate)
	if err != nil {
		return Request{}, false, err
	}
	saved, err := s.res.Put(ctx, resources.Record{
		TenantID: candidate.TenantID,
		Kind:     Kind,
		ID:       candidate.ID,
		Spec:     specBytes,
	}, 0)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return Request{}, false, fmt.Errorf("%w: elevation request %q already exists", ErrConflict, candidate.ID)
		}
		return Request{}, false, err
	}
	candidate.Revision = saved.Revision
	return candidate.Clone(), true, nil
}

// Get loads one elevation request by tenant and ID.
func (s *Store) Get(ctx context.Context, tenant, id string) (Request, error) {
	if err := s.ensureReady(tenant); err != nil {
		return Request{}, err
	}
	if id == "" || !isPrintableBounded(id, maxShortFieldBytes, false) {
		return Request{}, fmt.Errorf("%w: id is required", ErrInvalid)
	}
	rec, err := s.res.Get(ctx, tenant, Kind, id)
	if err != nil {
		return Request{}, err
	}
	req, err := decodeRequestRecord(rec, tenant)
	if err != nil {
		return Request{}, err
	}
	return req.Clone(), nil
}

// List returns elevation requests in tenant filtered by filter and sorted newest first.
func (s *Store) List(ctx context.Context, tenant string, filter Filter) ([]Request, error) {
	if err := s.ensureReady(tenant); err != nil {
		return nil, err
	}
	if filter.Limit < 0 {
		return nil, fmt.Errorf("%w: limit cannot be negative", ErrInvalid)
	}
	if filter.Status != "" && !ValidStatus(filter.Status) {
		return nil, fmt.Errorf("%w: invalid status filter %q", ErrInvalid, filter.Status)
	}
	if filter.PrincipalID != "" && !isPrintableBounded(filter.PrincipalID, maxShortFieldBytes, false) {
		return nil, fmt.Errorf("%w: invalid principal_id filter", ErrInvalid)
	}
	if filter.Plane != "" && !isPrintableBounded(filter.Plane, 64, false) {
		return nil, fmt.Errorf("%w: invalid plane filter", ErrInvalid)
	}

	recs, err := s.res.List(ctx, tenant, Kind)
	if err != nil {
		return nil, err
	}
	out := make([]Request, 0, len(recs))
	for _, rec := range recs {
		req, decErr := decodeRequestRecord(rec, tenant)
		if decErr != nil {
			return nil, decErr
		}
		if filter.Status != "" && req.Status != filter.Status {
			continue
		}
		if filter.PrincipalID != "" && req.PrincipalID != filter.PrincipalID {
			continue
		}
		if filter.Plane != "" && req.Plane != filter.Plane {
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

// CanDecide reports whether actor satisfies the request's configured approver
// constraints, enforcing every element of ApproverRequirements conjunctively
// when present.
func CanDecide(actor Approver, req Request) bool {
	if len(req.ApproverRequirements) > 0 {
		for _, r := range req.ApproverRequirements {
			if !actorMatchesSelectors(actor, r.ApproverRoles, r.ApproverGroups, false) {
				return false
			}
		}
		return true
	}
	return actorMatchesSelectors(actor, req.ApproverRoles, req.ApproverGroups, true)
}

func actorAuthorizedForDecision(actor Approver, req Request) bool {
	return CanDecide(actor, req)
}

func actorMatchesSelectors(actor Approver, roles, groups []string, allowEmpty bool) bool {
	if len(roles) == 0 && len(groups) == 0 {
		return allowEmpty
	}
	for _, wantRole := range roles {
		if slices.Contains(actor.Roles, wantRole) {
			return true
		}
	}
	for _, wantGroup := range groups {
		if approverMatchesGroup(actor.Groups, wantGroup) {
			return true
		}
	}
	return false
}

func approverMatchesGroup(actorGroups []string, want string) bool {
	if want == "" {
		return false
	}
	unqualifiedWant := !strings.Contains(want, ":")
	for _, have := range actorGroups {
		if have == "" {
			continue
		}
		if have == want {
			return true
		}
		if unqualifiedWant && strings.HasSuffix(have, ":"+want) {
			return true
		}
	}
	return false
}

func validateActorAndReason(actor Approver, reason string) (string, error) {
	if strings.TrimSpace(actor.PrincipalID) == "" || !isPrintableBounded(actor.PrincipalID, maxShortFieldBytes, false) {
		return "", fmt.Errorf("%w: verified approver principal_id is required", ErrForbidden)
	}
	trimmedReason := strings.TrimSpace(reason)
	if trimmedReason != "" && !isPrintableBounded(trimmedReason, maxReasonBytes, true) {
		return "", fmt.Errorf("%w: invalid decision reason", ErrInvalid)
	}
	return trimmedReason, nil
}

// An expired grant is never usable, even if its status cannot be written.
// Keep backend details out of the conflict text returned by the HTTP API.
func (s *Store) expire(ctx context.Context, tenant string, req Request) error {
	expired := req.Clone()
	expired.Status = StatusExpired
	specBytes, err := encodeRequestRecord(expired)
	if err == nil {
		_, err = s.res.Put(ctx, resources.Record{
			TenantID: tenant,
			Kind:     Kind,
			ID:       req.ID,
			Spec:     specBytes,
		}, req.Revision)
	}
	if err != nil {
		return fmt.Errorf("%w: %w: expiry write could not be confirmed", ErrConflict, ErrExpired)
	}
	if req.Status == StatusApproved {
		return fmt.Errorf("%w: %w: grant expired at %s", ErrConflict, ErrExpired, req.GrantExpiresAt.UTC().Format(time.RFC3339))
	}
	return fmt.Errorf("%w: %w: request expired at %s", ErrConflict, ErrExpired, req.ExpiresAt.UTC().Format(time.RFC3339))
}

// Approve transitions an active, non-expired pending Request to StatusApproved via CAS.
// It strictly blocks self-approval unless actor.AllowSelfApproval is true, enforces
// configured ApproverRoles/ApproverGroups, and checks RequireJustification when set.
func (s *Store) Approve(ctx context.Context, tenant, id string, actor Approver, reason string, now time.Time) (Request, error) {
	now = normalizeNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return Request{}, err
	}
	if id == "" || !isPrintableBounded(id, maxShortFieldBytes, false) {
		return Request{}, fmt.Errorf("%w: id is required", ErrInvalid)
	}
	trimmedReason, err := validateActorAndReason(actor, reason)
	if err != nil {
		return Request{}, err
	}

	rec, err := s.res.Get(ctx, tenant, Kind, id)
	if err != nil {
		return Request{}, err
	}
	req, err := decodeRequestRecord(rec, tenant)
	if err != nil {
		return Request{}, err
	}
	if actor.PrincipalID == req.PrincipalID && !actor.AllowSelfApproval {
		return Request{}, fmt.Errorf("%w: %w", ErrForbidden, ErrSelfApproval)
	}
	if !actorAuthorizedForDecision(actor, req) {
		return Request{}, fmt.Errorf("%w: actor does not satisfy approver_roles or approver_groups", ErrForbidden)
	}
	if req.Status != StatusPending {
		if req.Status == StatusExpired {
			return Request{}, fmt.Errorf("%w: %w: request already expired", ErrConflict, ErrExpired)
		}
		return Request{}, fmt.Errorf("%w: %w: cannot approve request in status %q", ErrConflict, ErrInvalidTransition, req.Status)
	}
	if now.After(req.ExpiresAt) {
		return Request{}, s.expire(ctx, tenant, req)
	}
	if req.RequireJustification && trimmedReason == "" {
		return Request{}, fmt.Errorf("%w: %w", ErrInvalid, ErrJustificationRequired)
	}

	grantTTL := req.GrantTTLSeconds
	if grantTTL <= 0 {
		grantTTL = DefaultGrantTTLSeconds
	}
	grantExp := now.Add(time.Duration(grantTTL) * time.Second)
	decidedAt := now
	updated := req.Clone()
	updated.Status = StatusApproved
	updated.GrantTTLSeconds = grantTTL
	updated.GrantExpiresAt = &grantExp
	updated.DecidedBy = actor.PrincipalID
	updated.DecidedAt = &decidedAt
	updated.DecisionReason = trimmedReason

	specBytes, err := encodeRequestRecord(updated)
	if err != nil {
		return Request{}, err
	}
	saved, err := s.res.Put(ctx, resources.Record{
		TenantID: tenant,
		Kind:     Kind,
		ID:       id,
		Spec:     specBytes,
	}, rec.Revision)
	if err != nil {
		return Request{}, err
	}
	updated.Revision = saved.Revision
	return updated.Clone(), nil
}

// Deny transitions an active, non-expired pending Request to StatusDenied via CAS.
func (s *Store) Deny(ctx context.Context, tenant, id string, actor Approver, reason string, now time.Time) (Request, error) {
	now = normalizeNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return Request{}, err
	}
	if id == "" || !isPrintableBounded(id, maxShortFieldBytes, false) {
		return Request{}, fmt.Errorf("%w: id is required", ErrInvalid)
	}
	trimmedReason, err := validateActorAndReason(actor, reason)
	if err != nil {
		return Request{}, err
	}

	rec, err := s.res.Get(ctx, tenant, Kind, id)
	if err != nil {
		return Request{}, err
	}
	req, err := decodeRequestRecord(rec, tenant)
	if err != nil {
		return Request{}, err
	}
	if !actorAuthorizedForDecision(actor, req) {
		return Request{}, fmt.Errorf("%w: actor does not satisfy approver_roles or approver_groups", ErrForbidden)
	}
	if req.Status != StatusPending {
		if req.Status == StatusExpired {
			return Request{}, fmt.Errorf("%w: %w: request already expired", ErrConflict, ErrExpired)
		}
		return Request{}, fmt.Errorf("%w: %w: cannot deny request in status %q", ErrConflict, ErrInvalidTransition, req.Status)
	}
	if now.After(req.ExpiresAt) {
		return Request{}, s.expire(ctx, tenant, req)
	}

	decidedAt := now
	updated := req.Clone()
	updated.Status = StatusDenied
	updated.DecidedBy = actor.PrincipalID
	updated.DecidedAt = &decidedAt
	updated.DecisionReason = trimmedReason

	specBytes, err := encodeRequestRecord(updated)
	if err != nil {
		return Request{}, err
	}
	saved, err := s.res.Put(ctx, resources.Record{
		TenantID: tenant,
		Kind:     Kind,
		ID:       id,
		Spec:     specBytes,
	}, rec.Revision)
	if err != nil {
		return Request{}, err
	}
	updated.Revision = saved.Revision
	return updated.Clone(), nil
}

// Revoke transitions a pending or approved Request to StatusRevoked via CAS.
func (s *Store) Revoke(ctx context.Context, tenant, id string, actor Approver, reason string, now time.Time) (Request, error) {
	now = normalizeNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return Request{}, err
	}
	if id == "" || !isPrintableBounded(id, maxShortFieldBytes, false) {
		return Request{}, fmt.Errorf("%w: id is required", ErrInvalid)
	}
	trimmedReason, err := validateActorAndReason(actor, reason)
	if err != nil {
		return Request{}, err
	}

	rec, err := s.res.Get(ctx, tenant, Kind, id)
	if err != nil {
		return Request{}, err
	}
	req, err := decodeRequestRecord(rec, tenant)
	if err != nil {
		return Request{}, err
	}
	if actor.PrincipalID != req.PrincipalID && !actorAuthorizedForDecision(actor, req) {
		return Request{}, fmt.Errorf("%w: actor is not authorized to revoke elevation request", ErrForbidden)
	}
	if req.Status != StatusPending && req.Status != StatusApproved {
		return Request{}, fmt.Errorf("%w: %w: cannot revoke request in status %q", ErrConflict, ErrInvalidTransition, req.Status)
	}

	decidedAt := now
	updated := req.Clone()
	updated.Status = StatusRevoked
	updated.DecidedBy = actor.PrincipalID
	updated.DecidedAt = &decidedAt
	updated.DecisionReason = trimmedReason

	specBytes, err := encodeRequestRecord(updated)
	if err != nil {
		return Request{}, err
	}
	saved, err := s.res.Put(ctx, resources.Record{
		TenantID: tenant,
		Kind:     Kind,
		ID:       id,
		Spec:     specBytes,
	}, rec.Revision)
	if err != nil {
		return Request{}, err
	}
	updated.Revision = saved.Revision
	return updated.Clone(), nil
}

// ConsumeGrant verifies an approved grant matches caller on (PrincipalID, ActorID, CanonicalURI, ArgsDigest),
// has not expired, and has remaining uses, then atomically increments UseCount via CAS
// (transitioning to StatusConsumed when UseCount reaches MaxUses). Stale CAS conflicts
// are rejected with ErrConflict so concurrent races never exceed MaxUses consumptions.
func (s *Store) ConsumeGrant(ctx context.Context, tenant, id string, caller CallerMatch, now time.Time) (Request, error) {
	now = normalizeNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return Request{}, err
	}
	if id == "" || !isPrintableBounded(id, maxShortFieldBytes, false) {
		return Request{}, fmt.Errorf("%w: id is required", ErrInvalid)
	}
	if caller.PrincipalID == "" || caller.CanonicalURI == "" {
		return Request{}, fmt.Errorf("%w: caller principal_id and canonical_uri are required", ErrInvalid)
	}

	rec, err := s.res.Get(ctx, tenant, Kind, id)
	if err != nil {
		return Request{}, err
	}
	req, err := decodeRequestRecord(rec, tenant)
	if err != nil {
		return Request{}, err
	}
	if !callerMatchesRequest(caller, req) {
		return Request{}, fmt.Errorf("%w: %w", ErrForbidden, ErrCallerMismatch)
	}
	if req.Status != StatusApproved {
		if req.Status == StatusExpired {
			return Request{}, fmt.Errorf("%w: %w: grant already expired", ErrConflict, ErrExpired)
		}
		return Request{}, fmt.Errorf("%w: %w: grant status is %q", ErrConflict, ErrInvalidTransition, req.Status)
	}
	if req.GrantExpiresAt == nil {
		return Request{}, fmt.Errorf("%w: grant_expires_at is missing", ErrInvalid)
	}
	if now.After(*req.GrantExpiresAt) {
		return Request{}, s.expire(ctx, tenant, req)
	}
	if req.UseCount >= req.MaxUses {
		return Request{}, fmt.Errorf("%w: %w: grant uses exhausted (%d/%d)", ErrConflict, ErrInvalidTransition, req.UseCount, req.MaxUses)
	}

	updated := req.Clone()
	updated.UseCount++
	if updated.UseCount >= updated.MaxUses {
		updated.Status = StatusConsumed
	}

	specBytes, err := encodeRequestRecord(updated)
	if err != nil {
		return Request{}, err
	}
	saved, err := s.res.Put(ctx, resources.Record{
		TenantID: tenant,
		Kind:     Kind,
		ID:       id,
		Spec:     specBytes,
	}, rec.Revision)
	if err != nil {
		return Request{}, err
	}
	updated.Revision = saved.Revision
	return updated.Clone(), nil
}

// FindActiveApproved scans approved elevation requests in tenant matching
// (PrincipalID, ActorID, CanonicalURI, ArgsDigest) whose grant has not expired and
// has remaining uses, returning the newest active grant if one exists.
func (s *Store) FindActiveApproved(ctx context.Context, tenant string, caller CallerMatch, now time.Time) (Request, bool, error) {
	now = normalizeNow(now)
	if err := s.ensureReady(tenant); err != nil {
		return Request{}, false, err
	}
	if caller.PrincipalID == "" || caller.CanonicalURI == "" {
		return Request{}, false, fmt.Errorf("%w: caller principal_id and canonical_uri are required", ErrInvalid)
	}

	recs, err := s.res.List(ctx, tenant, Kind)
	if err != nil {
		return Request{}, false, err
	}
	var best *Request
	for _, rec := range recs {
		req, decErr := decodeRequestRecord(rec, tenant)
		if decErr != nil {
			return Request{}, false, decErr
		}
		if req.Status != StatusApproved || req.GrantExpiresAt == nil || now.After(*req.GrantExpiresAt) || req.UseCount >= req.MaxUses {
			continue
		}
		if !callerMatchesRequest(caller, req) {
			continue
		}
		if best == nil || req.CreatedAt.After(best.CreatedAt) || (req.CreatedAt.Equal(best.CreatedAt) && req.ID > best.ID) {
			cp := req.Clone()
			best = &cp
		}
	}
	if best == nil {
		return Request{}, false, nil
	}
	return best.Clone(), true, nil
}
