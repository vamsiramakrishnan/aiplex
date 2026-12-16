package sandboxplex

import (
	"reflect"
	"time"
)

// transition reports whether a CAS is needed. Replaying an already completed
// operation returns the previous decision without another write or charge.
func (p pool) transition(l *Lease, action string, r Request, now time.Time) (bool, error) {
	if l.Generation != r.Generation {
		return false, ErrConflict
	}
	if action == "settle" || action == "reconcile" {
		return p.settle(l, action, r.Receipt, now)
	}
	if now.Before(l.ReservedAt) || l.State == "settled" || l.State == "unknown" {
		return false, ErrConflict
	}
	if action == "cancel" {
		if l.State == "canceling" {
			return false, nil
		}
		l.State = "canceling"
		p.cancelChildren(l.ID)
		return true, nil
	}
	if !now.Before(l.ExpiresAt) || l.State == "canceling" {
		return false, ErrConflict
	}
	switch action {
	case "activate":
		if l.State == "active" && l.RuntimeID == r.RuntimeID {
			return false, nil
		}
		if l.State != "reserved" {
			return false, ErrConflict
		}
		if p.runtimeInUse(l, r.RuntimeID) {
			return false, ErrConflict
		}
		l.RuntimeID = r.RuntimeID
		l.ActivatedAt = &now
		l.State = "active"
	case "renew":
		if l.State != "active" || p.generationPinned(l.ID) {
			return false, ErrConflict
		}
		until := now.Add(seconds(r.LifetimeSeconds))
		if !until.After(l.ExpiresAt) {
			return false, ErrConflict
		}
		l.ExpiresAt = until
		l.Generation++
	default:
		return false, ErrInvalid
	}
	l.PolicyRevision = p.Policy.Revision
	return true, p.allow(*l, now)
}

// Check the same pool revision as the renewal. A concurrent child reservation
// either pins this generation first or must recheck the new generation.
func (p pool) generationPinned(id string) bool {
	for _, child := range p.Holds {
		if child.ParentID == id && child.ParentGeneration != 0 && (child.State == "reserved" || child.State == "active") {
			return true
		}
	}
	return false
}

// A launch can finish before its activation is recorded. Even in that case
// the reported runtime must not belong to another outstanding lease.
func (p pool) runtimeInUse(l *Lease, runtime string) bool {
	if runtime == "" {
		return false
	}
	for id, other := range p.Holds {
		if id != l.ID && other.RuntimeID == runtime && other.Provider == l.Provider {
			return true
		}
	}
	return false
}

// Cancellation revokes descendants in the same CAS without refunding a slot
// until each provider confirms teardown. Descendants must send their own receipts.
func (p pool) cancelChildren(id string) {
	for k, c := range p.Holds {
		if c.ParentID == id && (c.State == "active" || c.State == "reserved") {
			c.State = "canceling"
			p.Holds[k] = c
			p.cancelChildren(k)
		}
	}
}

func (p pool) settle(l *Lease, action string, r *Receipt, now time.Time) (bool, error) {
	if l.State == "settled" || l.State == "unknown" {
		if reflect.DeepEqual(l.Receipt, r) {
			return false, nil
		}
		if l.State == "settled" || action != "reconcile" || r.Outcome == "unknown" {
			return false, ErrConflict
		}
		l.UnknownReceipt = l.Receipt
	}
	if (l.RuntimeID != "" && l.RuntimeID != r.RuntimeID) || p.runtimeInUse(l, r.RuntimeID) {
		return false, ErrConflict
	}
	// A committed receipt is immutable. A retry on a lagging replica may read
	// that decision, but cannot create or revise one before the lease began.
	if now.Before(l.ReservedAt) || (l.ActivatedAt != nil && now.Before(*l.ActivatedAt)) {
		return false, ErrConflict
	}
	p.cancelChildren(l.ID)
	l.RuntimeID = r.RuntimeID
	l.Receipt = r
	if r.Outcome == "unknown" {
		l.State = "unknown"
		return true, nil
	}
	l.State = "settled"
	l.SettledAt = &now
	if l.ActivatedAt != nil {
		wall := int64(now.Sub(*l.ActivatedAt) / time.Second)
		l.WallSeconds = &wall
	}
	return true, nil
}
