package quotaplex

import (
	"context"
	"fmt"
	"slices"
)

// sharedConcurrencyOwners resolves every inherited permit to its original
// owner. Sorting makes multiple parent references independent of their order,
// matching demandFingerprint's treatment of parents as a set.
func sharedConcurrencyOwners(tx Tx, demand Demand) (map[string]string, error) {
	owners := make(map[string]string)
	parents := slices.Clone(demand.ParentAttemptIDs)
	slices.Sort(parents)
	for _, id := range parents {
		var parent attemptRecord
		if err := tx.Get(attemptKind, id, &parent); err != nil {
			return nil, fmt.Errorf("parent attempt %s: %w", id, err)
		}
		if parent.Demand.AttemptID != id || !sameConcurrencyCaller(parent.Demand, demand) || !parent.Decision.Allowed ||
			(parent.Decision.State != "admitted" && parent.Decision.State != "dispatching") {
			return nil, fmt.Errorf("parent attempt %s is not active for caller: %w", id, ErrConflict)
		}
		for _, limit := range parent.Plan.Concurrency {
			owner := id
			if limit.Demand == 0 {
				// Older zero-demand plans did not persist ownership. Guessing
				// from whichever global permit is active can borrow unrelated
				// work's capacity; these plans require explicit reconciliation.
				if limit.OwnerAttemptID == "" {
					return nil, fmt.Errorf("shared concurrency owner is unavailable: %w", ErrConflict)
				}
				owner = limit.OwnerAttemptID
			} else if limit.Demand < 0 || limit.OwnerAttemptID != "" {
				return nil, fmt.Errorf("invalid concurrency ownership: %w", ErrConflict)
			}
			if owners[limit.Key] == "" {
				owners[limit.Key] = owner
			}
		}
	}
	return owners, nil
}

func sameConcurrencyCaller(a, b Demand) bool {
	return a.Context.TenantID == b.Context.TenantID &&
		a.Principal.ID == b.Principal.ID && a.Context.ActorID == b.Context.ActorID
}

// Owners are bounded by the matched control rules. Each transaction loads one
// snapshot per owner, so several keys can update it without losing references.
func loadConcurrencyOwner(tx Tx, owners map[string]*attemptRecord, id string, child Demand, limit ConcurrencyLimit) (*attemptRecord, ConcurrencyLimit, error) {
	if id == "" || id == child.AttemptID {
		return nil, ConcurrencyLimit{}, fmt.Errorf("invalid shared concurrency owner: %w", ErrConflict)
	}
	owner := owners[id]
	if owner == nil {
		owner = new(attemptRecord)
		if err := tx.Get(attemptKind, id, owner); err != nil {
			return nil, ConcurrencyLimit{}, err
		}
		owners[id] = owner
	}
	if owner.Demand.AttemptID != id || !sameConcurrencyCaller(owner.Demand, child) || !owner.Decision.Allowed {
		return nil, ConcurrencyLimit{}, fmt.Errorf("shared concurrency owner does not bind caller: %w", ErrConflict)
	}
	refs := owner.ConcurrencyReferences[limit.Key]
	if refs < 0 {
		return nil, ConcurrencyLimit{}, fmt.Errorf("invalid shared concurrency references: %w", ErrConflict)
	}
	switch owner.Decision.State {
	case "admitted", "dispatching", "unknown":
	case "settled", "aborted":
		if refs == 0 {
			return nil, ConcurrencyLimit{}, fmt.Errorf("shared concurrency permit was released: %w", ErrConflict)
		}
	default:
		return nil, ConcurrencyLimit{}, ErrInvalidTransition
	}
	for _, owned := range owner.Plan.Concurrency {
		if owned.Key == limit.Key && owned.Shape == limit.Shape && owned.Demand > 0 && owned.OwnerAttemptID == "" {
			return owner, owned, nil
		}
	}
	return nil, ConcurrencyLimit{}, fmt.Errorf("shared concurrency permit is unavailable: %w", ErrConflict)
}

// endedByProvider reports whether the call of an attempt is over although its usage is not
// known. Such an attempt holds a permit only for its descendants.
func (r attemptRecord) endedByProvider() bool {
	return r.Decision.State == "unknown" && r.UnknownReason == UnknownProviderEnded
}

// endConcurrency gives back the permits of an attempt whose call is over although its
// usage is not known. A permit that descendants still use stays until the last of them is
// done. What was given back leaves the plan, so that the settlement, also by an earlier
// release, does not give it back again.
func endConcurrency(tx Tx, record *attemptRecord) error {
	ended := *record
	ended.Plan.Concurrency = nil
	var kept []ConcurrencyLimit
	for _, limit := range record.Plan.Concurrency {
		if record.ConcurrencyReferences[limit.Key] > 0 {
			kept = append(kept, limit)
		} else {
			ended.Plan.Concurrency = append(ended.Plan.Concurrency, limit)
		}
	}
	if err := releaseConcurrency(tx, ended); err != nil {
		return err
	}
	record.Plan.Concurrency = kept
	return nil
}

// hasIdlePermit reports whether an attempt whose call the provider ended holds a permit
// that no descendant uses any more. The last descendant gives it back, but replicas of
// earlier releases do not do that.
func (r attemptRecord) hasIdlePermit() bool {
	return r.endedByProvider() && slices.ContainsFunc(r.Plan.Concurrency, func(limit ConcurrencyLimit) bool {
		return r.ConcurrencyReferences[limit.Key] == 0
	})
}

func (e *Engine) releaseIdlePermits(ctx context.Context, tenant, attempt string) error {
	footprint, err := e.endingCall(ctx, tenant, attempt, attemptFootprint(attempt))
	if err != nil {
		return err
	}
	return updateKeys(ctx, e.store, tenant, footprint, func(tx Tx) error {
		var record attemptRecord
		if err := tx.Get(attemptKind, attempt, &record); err != nil {
			return err
		}
		if !record.hasIdlePermit() {
			return nil // settled, or released by another replica, in the meantime
		}
		if err := endConcurrency(tx, &record); err != nil {
			return err
		}
		return tx.Put(attemptKind, attempt, record)
	})
}

// releaseConcurrency releases exactly one reference per completed attempt.
// Spending settlement is independent: a parent can be terminal while unknown
// descendant work still owns its shared permit.
func releaseConcurrency(tx Tx, record attemptRecord) error {
	owners := make(map[string]*attemptRecord)
	for _, limit := range record.Plan.Concurrency {
		release := limit.Demand
		if limit.OwnerAttemptID != "" {
			if limit.Demand != 0 {
				return fmt.Errorf("shared concurrency demand must be zero: %w", ErrConflict)
			}
			owner, owned, err := loadConcurrencyOwner(tx, owners, limit.OwnerAttemptID, record.Demand, limit)
			if err != nil {
				return err
			}
			refs := owner.ConcurrencyReferences[limit.Key]
			if refs < 1 {
				return fmt.Errorf("shared concurrency reference underflow: %w", ErrConflict)
			}
			if refs == 1 {
				delete(owner.ConcurrencyReferences, limit.Key)
			} else {
				owner.ConcurrencyReferences[limit.Key] = refs - 1
			}
			ended := owner.endedByProvider()
			if refs != 1 || (!ended && !attemptEnded(owner.Decision.State)) {
				continue
			}
			release = owned.Demand
			if ended { // its settlement is still to come, see endConcurrency
				owner.Plan.Concurrency = slices.DeleteFunc(owner.Plan.Concurrency, func(l ConcurrencyLimit) bool { return l.Key == limit.Key })
			}
		} else {
			if limit.Demand <= 0 {
				return fmt.Errorf("shared concurrency owner is unavailable: %w", ErrConflict)
			}
			if refs := record.ConcurrencyReferences[limit.Key]; refs > 0 {
				continue
			} else if refs < 0 {
				return fmt.Errorf("invalid shared concurrency references: %w", ErrConflict)
			}
		}
		var state concurrencyRecord
		if err := tx.Get(concurrencyKind, limit.Key, &state); err != nil {
			return err
		}
		if state.Shape != limit.Shape || state.Active < release {
			return fmt.Errorf("concurrency permit underflow: %w", ErrConflict)
		}
		state.Active -= release
		if err := tx.Put(concurrencyKind, limit.Key, state); err != nil {
			return err
		}
	}
	for _, id := range sortedEngineKeys(owners) {
		if err := tx.Put(attemptKind, id, owners[id]); err != nil {
			return err
		}
	}
	return nil
}
