package quotaplex

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// The register of replicas tells whether the process that makes a call still
// runs. A process renews its entry while it runs, for the first time before its
// first dispatch, and leaves the register at the end. The other replicas remove an
// entry that is no longer renewed. They compare what they read with what they read
// before, so the clocks of two machines never have to agree.
const (
	replicaNamespace = "__replicas__"
	replicaKind      = "replica"

	// ReplicaRenewal is how often a replica has to call Replica.Renew.
	ReplicaRenewal = 15 * time.Second
	// replicaPatience is how many renewals in a row a replica may miss.
	replicaPatience = 4
)

// reservedNamespace reports whether an ID is used for records that belong to no
// tenant.
func reservedNamespace(id string) bool {
	return id == organizationNamespace || id == replicaNamespace
}

type replicaRecord struct {
	Renewals uint64 `json:"renewals"`
}

// Replica is this process in the register. Its methods must not run at the same
// time.
type Replica struct {
	store    Store
	id       string
	renewals uint64
	others   map[string]missedRenewals
}

type missedRenewals struct {
	renewals uint64
	missed   int
}

// NewReplica identifies this process. The name helps an operator to recognize it,
// for example a host name. The ID is new for each process, because a restarted one
// cannot finish the calls of its predecessor. The first Renew enters the register.
func NewReplica(store Store, name string) (*Replica, error) {
	suffix, err := randomRecoveryNonce()
	if err != nil {
		return nil, err
	}
	r := &Replica{store: store, id: name + "/" + suffix[:12]}
	if len(name) > 256 || policyText(r.id, false) != nil {
		return nil, fmt.Errorf("bounded replica name required")
	}
	return r, nil
}

// ID names this process in the attempts that it dispatches.
func (r *Replica) ID() string { return r.id }

// Renew shows that this process still runs, and removes replicas that have not
// done so for a while. It returns the IDs it removed. A replica that cannot reach
// the register judges nobody: the others may be cut off just the same.
func (r *Replica) Renew(ctx context.Context) ([]string, error) {
	if err := r.renew(ctx); err != nil {
		r.others = nil
		return nil, err
	}
	current, err := registeredReplicas(ctx, r.store)
	if err != nil {
		r.others = nil
		return nil, err
	}
	delete(current, r.id)
	var removed []string
	others := make(map[string]missedRenewals, len(current))
	for id, renewals := range current {
		seen := missedRenewals{renewals: renewals}
		if before, known := r.others[id]; known && before.renewals == renewals {
			seen.missed = before.missed + 1
		}
		if seen.missed < replicaPatience {
			others[id] = seen
			continue
		}
		gone, err := r.remove(ctx, id, renewals)
		if err != nil {
			r.others = nil
			return removed, err
		}
		if gone {
			removed = append(removed, id)
		}
	}
	r.others = others
	slices.Sort(removed)
	return removed, nil
}

// Leave takes this process off the register. Calls that it has not finished are
// lost from then on.
func (r *Replica) Leave(ctx context.Context) error {
	return updateKeys(ctx, r.store, replicaNamespace, replicaFootprint(r.id), func(tx Tx) error {
		if err := tx.Delete(replicaKind, r.id); !errors.Is(err, ErrNotFound) {
			return err
		}
		return nil
	})
}

func replicaFootprint(id string) Footprint {
	return Footprint{Own: []Key{{Kind: replicaKind, ID: id}}}
}

// renew also enters a new replica, and one that the others have given up by mistake.
func (r *Replica) renew(ctx context.Context) error {
	r.renewals++
	return updateKeys(ctx, r.store, replicaNamespace, replicaFootprint(r.id), func(tx Tx) error {
		return tx.Put(replicaKind, r.id, replicaRecord{Renewals: r.renewals})
	})
}

// remove takes a replica off the register unless it has renewed its entry.
func (r *Replica) remove(ctx context.Context, id string, renewals uint64) (bool, error) {
	removed := false
	err := updateKeys(ctx, r.store, replicaNamespace, replicaFootprint(id), func(tx Tx) error {
		removed = false
		var current replicaRecord
		if err := tx.Get(replicaKind, id, &current); errors.Is(err, ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		if current.Renewals != renewals {
			return nil
		}
		removed = true
		return tx.Delete(replicaKind, id)
	})
	return removed && err == nil, err
}

// registeredReplicas returns the renewal count of every replica in the register.
func registeredReplicas(ctx context.Context, store Store) (map[string]uint64, error) {
	var replicas map[string]uint64
	err := store.View(ctx, replicaNamespace, func(tx Tx) error {
		replicas = map[string]uint64{}
		records, err := tx.List(replicaKind)
		if err != nil {
			return err
		}
		for _, record := range records {
			var replica replicaRecord
			if err := DecodeStoreValue(record.Value, &replica); err != nil {
				return err
			}
			replicas[record.ID] = replica.Renewals
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return replicas, nil
}

// replicaSet holds the replicas that run. The zero value knows nothing about them
// and calls none of them lost.
type replicaSet map[string]uint64

func (s replicaSet) lost(id string) bool {
	_, running := s[id]
	return s != nil && !running
}

// runningReplicas reads the register if one of the attempts depends on it. It has
// to run after the attempts were read: their replicas had entered the register by
// then, so one that is missing now is gone. If the register cannot be read, the
// attempts simply stay as they are until the next round.
func (e *Engine) runningReplicas(ctx context.Context, attempts []openAttempt) replicaSet {
	if !slices.ContainsFunc(attempts, func(a openAttempt) bool {
		return a.err == nil && a.Decision.State == "dispatching" && a.DispatchedBy != ""
	}) {
		return nil
	}
	running, err := registeredReplicas(ctx, e.store)
	if err != nil {
		return nil
	}
	if e.replica != "" {
		running[e.replica] = 0 // whatever the others think
	}
	return running
}
