package quotaplex

import (
	"context"
	"fmt"
	"maps"
	"time"
)

// PartialUsage is what is known about the consumption of a call that has no final
// usage report, in policy meters. Meters without an entry are unknown.
type PartialUsage struct {
	// Observed is what the provider reported before the call ended. The call
	// consumed at least that much.
	Observed Vector
	// Estimated is derived from the request and from the part of the answer that
	// arrived. It is no evidence and settles nothing by itself. Only the automatic
	// resolution of unknown attempts uses it, where the provider reported less.
	Estimated Vector
}

func (u PartialUsage) clone() (PartialUsage, error) {
	if err := ValidateVector(u.Observed); err != nil {
		return PartialUsage{}, err
	}
	if err := ValidateVector(u.Estimated); err != nil {
		return PartialUsage{}, err
	}
	return PartialUsage{Observed: CloneVector(u.Observed), Estimated: CloneVector(u.Estimated)}, nil
}

// The basis of a quantity that was settled without a final usage report.
const (
	UsageObserved  = "observed"
	UsageEstimated = "estimated"
	UsageUnknown   = "unknown" // nothing is known about it; counted as zero
)

// Reasons for the unknown state that decide how an attempt can end. Any other text
// only explains the state.
const (
	// UnknownAwaitingResults is a job, such as a batch, that the provider has
	// accepted. Its usage arrives with its results.
	UnknownAwaitingResults = "batch_results_pending"
	// UnknownClientDisconnected is a call whose caller left before its end.
	UnknownClientDisconnected = "client_disconnected"
	// UnknownProviderEnded is a call that the provider has ended without a final
	// usage report: with an error, with an answer that lacks one, or by breaking the
	// connection. It is not open any more, so it gives back its concurrency permits.
	UnknownProviderEnded = "provider_ended"
	// UnknownModelMismatch and UnknownModelChanged are calls that another model than
	// the admitted one answered, from the start or in the middle.
	UnknownModelMismatch = "model_version_mismatch"
	UnknownModelChanged  = "model_version_changed"

	// The last two are assumptions of recovery about calls whose maker is silent.
	// A report that arrives after all replaces them.
	unknownReplicaLost = "replica_lost"
	unknownAbandoned   = "dispatch_abandoned"
)

func assumedByRecovery(reason string) bool {
	return reason == unknownReplicaLost || reason == unknownAbandoned
}

// MarkUnknown retains every spending hold. It also retains the concurrency permits,
// because a timeout, disconnect or expired local lease cannot prove provider work has
// stopped. Only UnknownProviderEnded says that it has.
func (e *Engine) MarkUnknown(ctx context.Context, claim DispatchClaim, reason string) error {
	return e.MarkUnknownWithUsage(ctx, claim, reason, PartialUsage{})
}

// MarkUnknownWithObserved marks an attempt unknown while retaining any
// lower-bound meter observations captured before the stream ended.
func (e *Engine) MarkUnknownWithObserved(ctx context.Context, claim DispatchClaim, reason string, observed Vector) error {
	return e.MarkUnknownWithUsage(ctx, claim, reason, PartialUsage{Observed: observed})
}

// MarkUnknownWithUsage marks an attempt unknown and keeps what is known about its
// consumption. The estimate of a meter replaces the one made before the dispatch.
// Only the first report counts, but it also counts if recovery had already given
// the call up.
func (e *Engine) MarkUnknownWithUsage(ctx context.Context, claim DispatchClaim, reason string, usage PartialUsage) error {
	_, err := e.markUnknown(ctx, claim, reason, usage)
	return err
}

// unknownActions name the ledger entries that markUnknownTx may write.
var unknownActions = []string{"unknown", "unknown-report"}

// markUnknown reports whether it changed the attempt.
func (e *Engine) markUnknown(ctx context.Context, claim DispatchClaim, reason string, usage PartialUsage) (changed bool, err error) {
	if err := e.checkTenant(claim.TenantID); err != nil {
		return false, err
	}
	if reason == "" || len(reason) > 1024 {
		return false, fmt.Errorf("bounded unknown-work reason required")
	}
	if usage, err = usage.clone(); err != nil {
		return false, err
	}
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return false, fmt.Errorf("valid quota clock required")
	}
	footprint := attemptFootprint(claim.AttemptID, unknownActions...)
	if reason == UnknownProviderEnded {
		if footprint, err = e.endingCall(ctx, claim.TenantID, claim.AttemptID, footprint); err != nil {
			return false, err
		}
	}
	err = updateKeys(ctx, e.store, claim.TenantID, footprint, func(tx Tx) (err error) {
		changed, err = markUnknownTx(tx, claim, reason, usage, now)
		return err
	})
	return changed && err == nil, err
}

func markUnknownTx(tx Tx, claim DispatchClaim, reason string, usage PartialUsage, now time.Time) (changed bool, err error) {
	var record attemptRecord
	if err := tx.Get(attemptKind, claim.AttemptID, &record); err != nil {
		return false, err
	}
	if record.DispatchClaim != claim || claim.Fence == 0 {
		return false, ErrConflict
	}
	action := unknownActions[0]
	switch {
	case record.Decision.State == "dispatching":
		record.Decision.State, record.UnknownAt = "unknown", now
	case record.Decision.State == "unknown" && assumedByRecovery(record.UnknownReason) && !assumedByRecovery(reason):
		action = unknownActions[1] // the attempt keeps its age
	case record.Decision.State == "unknown":
		return false, nil
	default:
		return false, ErrInvalidTransition
	}
	record.UnknownReason = reason
	if reason == UnknownProviderEnded {
		if err := endConcurrency(tx, &record); err != nil {
			return false, err
		}
	}
	if len(usage.Observed) > 0 {
		record.ObservedUsage = usage.Observed
	}
	if record.EstimatedUsage == nil {
		record.EstimatedUsage = usage.Estimated
	} else {
		maps.Copy(record.EstimatedUsage, usage.Estimated)
	}
	if err := tx.Put(attemptKind, claim.AttemptID, record); err != nil {
		return false, err
	}
	return true, tx.Create(ledgerKind, quotaHash(claim.AttemptID, action), ledgerEntry{AttemptID: claim.AttemptID, Action: "unknown", At: now, Policy: record.Plan.Policy, Usage: usage.Observed})
}

// provisionalUsage is what to book for a dispatched attempt that will not get a
// final report: for each meter the larger of what was observed and what was
// estimated. It also returns the basis of every quantity that is not certain.
//
// Estimates stay within the admitted bounds. A larger one would show an error of
// the estimate, not an overrun by the provider, and must not be booked as one.
func provisionalUsage(record attemptRecord) (Vector, map[string]string) {
	usage, basis := Vector{}, map[string]string{}
	used := map[string]int64{} // of a bound that several meters share
	meters := sortedEngineKeys(record.Demand.Bounds)
	for _, meter := range meters {
		switch record.Plan.Meters[meter].Unit {
		case "money": // priced from the other meters
			continue
		case "requests", "calls": // the dispatch itself is certain
			usage[meter] = min(1, record.Demand.Bounds[meter])
			continue
		}
		observed, known := record.ObservedUsage[meter]
		usage[meter], basis[meter] = observed, UsageUnknown
		if known {
			basis[meter] = UsageObserved
			if group := record.Demand.TokenBoundGroups[meter]; group != "" {
				used[group] = saturatingAdd(used[group], observed)
			}
		}
	}
	for _, meter := range meters {
		estimated, known := record.EstimatedUsage[meter]
		if !known || basis[meter] == "" {
			continue
		}
		limit := record.Demand.Bounds[meter]
		group := record.Demand.TokenBoundGroups[meter]
		if group != "" {
			limit = max(0, limit-used[group]) + usage[meter]
		}
		if estimated = min(estimated, limit); basis[meter] == UsageObserved && estimated <= usage[meter] {
			continue
		}
		if group != "" {
			used[group] = saturatingAdd(used[group], estimated-usage[meter])
		}
		usage[meter], basis[meter] = estimated, UsageEstimated
	}
	return usage, basis
}

func saturatingAdd(a, b int64) int64 {
	sum, err := checkedAdd(a, b)
	if err != nil {
		return 1<<63 - 1
	}
	return sum
}
