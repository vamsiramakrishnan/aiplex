// Package sandboxplex reserves compute for authenticated schedulers. A tenant's
// policy and outstanding holds occupy one compare-and-swap record. Settlement
// moves a lease to an immutable receipt in the same storage transaction.
package sandboxplex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	wire "github.com/vamsiramakrishnan/aiplex/pkg/sandboxplex"
)

type (
	Policy  = wire.Policy
	Request = wire.Request
	Lease   = wire.Lease
	Receipt = wire.Receipt
)

const (
	kind   = "sandboxplex"
	poolID = "capacity"
	// Bound the active set so even a fully populated pool fits in a single
	// registry resource. Settled entries live in separate, immutable records.
	maxConcurrent = 256
	maxRetries    = 16
)

var (
	ErrInvalid     = errors.New("invalid sandbox request")
	ErrConflict    = errors.New("sandbox state or generation conflict")
	ErrDenied      = errors.New("sandbox policy denied the request")
	ErrExhausted   = errors.New("sandbox capacity exhausted")
	ErrNotFound    = errors.New("sandbox resource not found")
	ErrUnavailable = errors.New("sandbox storage unavailable")
)

// Service is safe to share between requests. All concurrency control lives in
// the configured registry, including across replicas and process restarts.
type Service struct {
	store resources.Store
	now   func() time.Time
}

func New(store resources.Store) *Service {
	return &Service{store: store, now: time.Now}
}

type pool struct {
	Policy Policy
	Holds  map[string]Lease
}

// Older replicas ignore unknown fields and would erase storage limits
// or generation pins on write. Omit the legacy policy field while either is
// present so those replicas fail their policy revision check.
type poolRecord struct {
	Policy   *Policy          `json:"policy,omitempty"`
	PolicyV2 *Policy          `json:"policy_v2,omitempty"`
	Holds    map[string]Lease `json:"holds"`
}

func (p pool) requiresV2() bool {
	if p.Policy.MaxStorageMiB > 0 {
		return true
	}
	for _, l := range p.Holds {
		if l.StorageMiB > 0 || l.ParentGeneration > 0 {
			return true
		}
	}
	return false
}

func (p pool) record() poolRecord {
	if p.requiresV2() {
		return poolRecord{PolicyV2: &p.Policy, Holds: p.Holds}
	}
	return poolRecord{Policy: &p.Policy, Holds: p.Holds}
}

func (s *Service) read(ctx context.Context, tenant, id string, dest any) (uint64, error) {
	if tenant == "" || len(tenant) > 512 {
		return 0, ErrDenied
	}
	if s == nil || s.store == nil {
		return 0, ErrUnavailable
	}
	record, err := s.store.Get(ctx, tenant, kind, id)
	if errors.Is(err, resources.ErrNotFound) {
		return 0, ErrNotFound
	}
	if err != nil || record.Kind != kind || record.TenantID != tenant || record.ID != id || record.Revision == 0 {
		return 0, ErrUnavailable
	}
	if err := json.Unmarshal(record.Spec, dest); err != nil {
		return 0, ErrUnavailable
	}
	return record.Revision, nil
}

func (s *Service) load(ctx context.Context, tenant string) (pool, uint64, error) {
	var rec poolRecord
	revision, err := s.read(ctx, tenant, poolID, &rec)
	if err != nil {
		return pool{}, 0, err
	}
	if (rec.Policy == nil) == (rec.PolicyV2 == nil) || rec.Holds == nil || len(rec.Holds) > maxConcurrent {
		return pool{}, 0, ErrUnavailable
	}
	p := pool{Holds: rec.Holds}
	if rec.PolicyV2 != nil {
		p.Policy = *rec.PolicyV2
	} else {
		p.Policy = *rec.Policy
	}
	if p.Policy.Revision == 0 || !validPolicy(p.Policy) || p.requiresV2() != (rec.PolicyV2 != nil) {
		return pool{}, 0, ErrUnavailable
	}
	for id, l := range p.Holds {
		if !validLease(tenant, id, l) || l.State == "settled" {
			return pool{}, 0, ErrUnavailable
		}
	}
	return p, revision, nil
}

func op(tenant, id string, value any, expected uint64) (resources.BatchOp, error) {
	data, err := json.Marshal(value)
	if err != nil || len(data) > 1000000 {
		return resources.BatchOp{}, ErrUnavailable
	}
	return resources.BatchOp{Record: resources.Record{TenantID: tenant, Kind: kind, ID: id, Spec: data}, Expected: expected}, nil
}

// commit never falls back to sequential writes. Freeing capacity without
// preserving the final receipt would permit a duplicate launch after a retry.
func (s *Service) commit(ctx context.Context, tenant string, p pool, revision uint64, settled *Lease) error {
	batch, ok := s.store.(resources.BatchStore)
	if !ok {
		return ErrUnavailable
	}
	entry, err := op(tenant, poolID, p.record(), revision)
	if err != nil {
		return err
	}
	ops := []resources.BatchOp{entry}
	if settled != nil {
		archive, err := op(tenant, settled.ID, settled, 0)
		if err != nil {
			return err
		}
		ops = append(ops, archive)
	}
	saved, err := batch.ApplyBatch(ctx, tenant, kind, ops)
	if errors.Is(err, resources.ErrConflict) {
		return ErrConflict
	}
	if err != nil || len(saved) != len(ops) {
		return ErrUnavailable
	}
	return nil
}

// GetPolicy returns the current policy revision, independent of lease activity.
func (s *Service) GetPolicy(ctx context.Context, tenant string) (Policy, error) {
	p, _, err := s.load(ctx, tenant)
	return p.Policy, err
}

// SetPolicy requires the last policy revision, or zero for first creation.
// Lowering a limit blocks new allocations and extensions until capacity fits.
func (s *Service) SetPolicy(ctx context.Context, tenant string, policy Policy, expected uint64) (Policy, error) {
	if !validPolicy(policy) {
		return Policy{}, ErrInvalid
	}
	if policy.Revision != 0 && policy.Revision != expected {
		return Policy{}, ErrConflict
	}
	for range maxRetries {
		p, rev, err := s.load(ctx, tenant)
		if errors.Is(err, ErrNotFound) {
			p = pool{Holds: map[string]Lease{}}
		} else if err != nil {
			return Policy{}, err
		}
		if expected != p.Policy.Revision {
			return Policy{}, ErrConflict
		}
		policy.Revision = expected + 1
		p.Policy = policy
		if err = s.commit(ctx, tenant, p, rev, nil); errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return Policy{}, err
		}
		return policy, nil
	}
	return Policy{}, ErrConflict
}

// List returns outstanding holds. A blank actor is reserved for operators.
func (s *Service) List(ctx context.Context, tenant, actor string) ([]Lease, error) {
	p, _, err := s.load(ctx, tenant)
	if err != nil {
		return nil, err
	}
	out := make([]Lease, 0, len(p.Holds))
	for _, l := range p.Holds {
		if actor == "" || l.Actor == actor {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(a, b Lease) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// Get returns outstanding or settled state, isolated by tenant and actor.
// A blank actor is reserved for operator inspection.
func (s *Service) Get(ctx context.Context, tenant, actor, id string) (Lease, error) {
	if !validID(id) {
		return Lease{}, ErrInvalid
	}
	p, _, err := s.load(ctx, tenant)
	if err != nil {
		return Lease{}, err
	}
	return s.lookup(ctx, tenant, actor, id, p)
}

func (s *Service) lookup(ctx context.Context, tenant, actor, id string, p pool) (Lease, error) {
	l, ok := p.Holds[id]
	if !ok {
		if _, err := s.read(ctx, tenant, id, &l); err != nil {
			return Lease{}, err
		}
		if !validLease(tenant, id, l) || l.State != "settled" {
			return Lease{}, ErrUnavailable
		}
	}
	if actor != "" && actor != l.Actor {
		return Lease{}, ErrNotFound
	}
	return l, nil
}

// The same actor and attempt always name the same lease within a tenant. The
// request specification is compared separately so changed retries conflict.
func leaseID(tenant, actor, attempt string) string {
	b, _ := json.Marshal([3]string{tenant, actor, attempt})
	h := sha256.Sum256(b)
	return "sbx-" + hex.EncodeToString(h[:])
}

// Apply processes one scheduler operation. Only operator reconciliation may
// use the empty actor. An admission preview has no generation and cannot launch.
func (s *Service) Apply(ctx context.Context, tenant, actor, action string, r Request) (Lease, error) {
	if action == "reconcile" {
		if actor != "" {
			return Lease{}, ErrDenied
		}
	} else if !validActor(actor) {
		return Lease{}, ErrDenied
	}
	if !validRequest(action, r) {
		return Lease{}, ErrInvalid
	}
	creating := action == "reserve" || action == "admit"
	id := r.ID
	if creating {
		id = leaseID(tenant, actor, r.AttemptID)
	}
	for range maxRetries {
		p, rev, err := s.load(ctx, tenant)
		if creating && errors.Is(err, ErrNotFound) {
			return Lease{}, ErrDenied
		}
		if err != nil {
			return Lease{}, err
		}
		l, err := s.lookup(ctx, tenant, actor, id, p)
		now := s.now().UTC()
		switch {
		case creating && errors.Is(err, ErrNotFound):
			l = Lease{Request: r, Actor: actor, State: "admitted", PolicyRevision: p.Policy.Revision,
				ReservedAt: now, ExpiresAt: now.Add(seconds(r.LifetimeSeconds))}
			if err = p.allow(l, now); err != nil {
				return Lease{}, err
			}
			if action == "admit" {
				return l, nil
			}
			l.ID = id
			l.State = "reserved"
			l.Generation = rev + 1
		case err != nil:
			return Lease{}, err
		case creating:
			// Only reserve can replay a real allocation. A preview never
			// returns an existing lease as a new admission.
			if action == "admit" || original(l) != r {
				return Lease{}, ErrConflict
			}
			return l, nil
		default:
			changed, err := p.transition(&l, action, r, now)
			if err != nil {
				return Lease{}, err
			}
			if !changed {
				return l, nil
			}
		}
		var settled *Lease
		if l.State == "settled" {
			delete(p.Holds, id)
			settled = &l
		} else {
			p.Holds[id] = l
		}
		if err = s.commit(ctx, tenant, p, rev, settled); errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return Lease{}, err
		}
		return l, nil
	}
	return Lease{}, fmt.Errorf("%w: contention", ErrConflict)
}

func original(l Lease) Request {
	r := l.Request
	r.ID, r.Generation, r.RuntimeID, r.Receipt = "", 0, "", nil
	return r
}
