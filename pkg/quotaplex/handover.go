package quotaplex

import (
	"errors"
	"slices"
	"time"
)

// MaxHandover bounds how long a policy may stay in force after its replacement.
const MaxHandover = time.Hour

const handoverID = "handover"

// policyHandover lists the policies that newer revisions have replaced, but that
// replicas may still enforce, because a rollout has not replaced those replicas yet.
type policyHandover struct {
	Replaced []replacedPolicy `json:"replaced"`
}

type replacedPolicy struct {
	Policy PolicyRef `json:"policy"`
	Until  time.Time `json:"until"`
}

// SetHandover sets how long the policy that this engine replaces stays in force on
// replicas that still run it. They take from the same counters as the new policy, with
// the limits and prices of the old one. By default they refuse every call as soon as
// the new policy is active. Call it before the engine is used.
func (e *Engine) SetHandover(d time.Duration) { e.handover = d }

// HandoverKey returns the store key that a replica with a replaced policy reads besides
// ReadyKey.
func (e *Engine) HandoverKey() Key { return Key{Kind: policyHeadKind, ID: handoverID} }

// startHandover records with the activation until when the replaced policy counts.
// Without a handover it ends the ones that still run: an operator who wants a change to
// apply at once wants that for all replicas.
func (e *Engine) startHandover(tx Tx, replaced PolicyRef, now time.Time) error {
	var list policyHandover
	err := tx.Get(policyHeadKind, handoverID, &list)
	if errors.Is(err, ErrNotFound) && (e.handover <= 0 || replaced.Digest == "") {
		return nil
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if e.handover <= 0 || replaced.Digest == "" {
		return tx.Delete(policyHeadKind, handoverID)
	}
	list.Replaced = slices.DeleteFunc(list.Replaced, func(p replacedPolicy) bool { return !now.Before(p.Until) })
	list.Replaced = append(list.Replaced, replacedPolicy{Policy: replaced, Until: now.Add(e.handover)})
	return tx.Put(policyHeadKind, handoverID, list)
}

// HandingOver reports whether the policy of this engine has been replaced and may still
// be enforced here.
func (e *Engine) HandingOver(tx Tx) (bool, error) {
	var list policyHandover
	if err := tx.Get(policyHeadKind, handoverID, &list); errors.Is(err, ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	now := e.clock().UTC()
	return slices.ContainsFunc(list.Replaced, func(p replacedPolicy) bool {
		return p.Policy == e.policy.Reference() && now.Before(p.Until)
	}), nil
}

// inForce reports whether calls may be admitted under the policy of this engine: it is
// the active one, or it is being handed over.
func (e *Engine) inForce(tx Tx) (bool, error) {
	var head PolicyRef
	if err := tx.Get(policyHeadKind, "active", &head); err != nil {
		return false, err
	}
	if head == e.policy.Reference() {
		return true, nil
	}
	return e.HandingOver(tx)
}
