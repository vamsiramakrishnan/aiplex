package quotaplex

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

// ClaimDispatch is a single successful transition, not an idempotent permission
// to invoke upstream repeatedly. If its response is lost, inspect the stored
// attempt and reconcile possible work; a second claim never grants dispatch.
// The host must reauthorize execution immediately before calling this method.
func (e *Engine) ClaimDispatch(ctx context.Context, tenant, attempt string) (DispatchClaim, error) {
	if err := e.checkTenant(tenant); err != nil {
		return DispatchClaim{}, err
	}
	if !validAccountingTime(e.clock().UTC()) {
		return DispatchClaim{}, fmt.Errorf("valid quota clock required")
	}
	var claim DispatchClaim
	err := e.store.Update(ctx, tenant, func(tx Tx) error {
		claim = DispatchClaim{}
		return e.claimDispatchTx(tx, tenant, attempt, &claim)
	})
	if err != nil {
		return DispatchClaim{}, err
	}
	return claim, nil
}

func (e *Engine) claimDispatchTx(tx Tx, tenant, attempt string, claim *DispatchClaim) error {
	var record attemptRecord
	if err := tx.Get(attemptKind, attempt, &record); err != nil {
		return err
	}
	// Dispatch authority must still be current after transaction contention,
	// not merely when the caller first tried to acquire this claim.
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return fmt.Errorf("valid quota clock required")
	}
	if !record.Decision.Allowed || record.Decision.State != "admitted" {
		return fmt.Errorf("attempt is not undispatched admission: %w", ErrDispatchClaimed)
	}
	if record.Decision.TenantID != tenant || record.Demand.AttemptID != attempt {
		return ErrConflict
	}
	org, err := allocationRecord[string](tx, "org-enrollment", "required")
	if err != nil {
		return err
	}
	if org != record.Organization {
		return fmt.Errorf("attempt predates organization allocation: %w", ErrDenied)
	}
	if err := verifyDispatchAuthority(tx, e.policy, record, now); err != nil {
		return err
	}
	record.DispatchClaim = DispatchClaim{TenantID: tenant, AttemptID: attempt, Fence: 1}
	record.DispatchAt = now
	record.Decision.State = "dispatching"
	if err := tx.Put(attemptKind, attempt, record); err != nil {
		return err
	}
	if err := tx.Create(ledgerKind, quotaHash(attempt, "dispatch"), ledgerEntry{AttemptID: attempt, Action: "dispatch", At: now, Policy: record.Plan.Policy}); err != nil {
		return err
	}
	*claim = record.DispatchClaim
	return nil
}

func verifyDispatchAuthority(tx Tx, compiled *CompiledPolicy, record attemptRecord, now time.Time) error {
	if !membershipValidAt(record.Demand.Principal.Membership, now) || (record.Demand.Actor != nil && !membershipValidAt(record.Demand.Actor.Membership, now)) {
		return fmt.Errorf("dispatch membership expired: %w", ErrDenied)
	}
	for _, budget := range record.Plan.Budgets {
		if budget.isRolling() {
			if now.Before(record.AdmittedAt) || rollingReservationExpired(budget, record.AdmittedAt, now) {
				return fmt.Errorf("undispatched reservation window expired: %w", ErrDenied)
			}
			continue
		}
		if now.Before(budget.Window.Start) || !now.Before(budget.Window.End) {
			return fmt.Errorf("undispatched reservation window expired: %w", ErrDenied)
		}
	}
	polKey := compiled.policyRecordKey
	if polKey == "" || record.Plan.Policy != compiled.ref {
		polKey = quotaHash(record.Plan.Policy.ID, record.Plan.Policy.Revision)
	}
	var pinned policyRecord
	if err := tx.Get(policyKind, polKey, &pinned); err != nil {
		return err
	}
	if pinned.Reference != record.Plan.Policy || now.Before(pinned.Policy.EffectiveAt) || (!pinned.Policy.ExpiresAt.IsZero() && !now.Before(pinned.Policy.ExpiresAt)) {
		return fmt.Errorf("dispatch policy is unavailable or expired: %w", ErrDenied)
	}
	return nil
}

func membershipValidAt(membership Membership, now time.Time) bool {
	return !now.IsZero() && !membership.IssuedAt.IsZero() && !membership.IssuedAt.After(now) && membership.ExpiresAt.After(now)
}

// RecordProviderResource durably correlates a submitted job/session before its
// terminal usage is known. The same claim may pin one immutable native resource;
// neither pinning nor replaying it releases exposure or permits another dispatch.
func (e *Engine) RecordProviderResource(ctx context.Context, claim DispatchClaim, resourceID string) error {
	if err := e.checkTenant(claim.TenantID); err != nil {
		return err
	}
	if policyText(resourceID, false) != nil || claim.Fence == 0 {
		return fmt.Errorf("bounded provider resource and dispatch claim required")
	}
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return fmt.Errorf("valid quota clock required")
	}
	return e.store.Update(ctx, claim.TenantID, func(tx Tx) error {
		var record attemptRecord
		if err := tx.Get(attemptKind, claim.AttemptID, &record); err != nil {
			return err
		}
		if record.DispatchClaim != claim {
			return ErrConflict
		}
		if record.ProviderResource != "" {
			if record.ProviderResource != resourceID {
				return ErrConflict
			}
			return nil
		}
		if record.Decision.State != "dispatching" && record.Decision.State != "unknown" {
			return ErrInvalidTransition
		}
		record.ProviderResource = resourceID
		if err := tx.Put(attemptKind, claim.AttemptID, record); err != nil {
			return err
		}
		return tx.Create(ledgerKind, quotaHash(claim.AttemptID, "provider-resource"), ledgerEntry{AttemptID: claim.AttemptID, Action: "provider-resource", At: now, Policy: record.Plan.Policy, ProviderResourceID: resourceID})
	})
}

// MarkUnknown retains every spending hold and concurrency permit. A timeout,
// disconnect or expired local lease cannot prove provider work has stopped.
func (e *Engine) MarkUnknown(ctx context.Context, claim DispatchClaim, reason string) error {
	return e.MarkUnknownWithObserved(ctx, claim, reason, nil)
}

// MarkUnknownWithObserved marks an attempt unknown while retaining any
// lower-bound meter observations captured before the stream ended.
func (e *Engine) MarkUnknownWithObserved(ctx context.Context, claim DispatchClaim, reason string, observed Vector) error {
	if err := e.checkTenant(claim.TenantID); err != nil {
		return err
	}
	if reason == "" || len(reason) > 1024 {
		return fmt.Errorf("bounded unknown-work reason required")
	}
	var cleanObserved Vector
	if len(observed) > 0 {
		if err := ValidateVector(observed); err != nil {
			return err
		}
		cleanObserved = CloneVector(observed)
	}
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return fmt.Errorf("valid quota clock required")
	}
	return e.store.Update(ctx, claim.TenantID, func(tx Tx) error {
		var record attemptRecord
		if err := tx.Get(attemptKind, claim.AttemptID, &record); err != nil {
			return err
		}
		if record.DispatchClaim != claim || claim.Fence == 0 {
			return ErrConflict
		}
		if record.Decision.State == "unknown" {
			return nil
		}
		if record.Decision.State != "dispatching" {
			return ErrInvalidTransition
		}
		record.Decision.State = "unknown"
		record.UnknownAt = now
		record.UnknownReason = reason
		if len(cleanObserved) > 0 {
			record.ObservedUsage = cleanObserved
		}
		if err := tx.Put(attemptKind, claim.AttemptID, record); err != nil {
			return err
		}
		return tx.Create(ledgerKind, quotaHash(claim.AttemptID, "unknown"), ledgerEntry{AttemptID: claim.AttemptID, Action: "unknown", At: now, Policy: record.Plan.Policy, Usage: cleanObserved})
	})
}

// Abort releases only a known-undispatched attempt. Rate capacity was consumed
// by its accepted admission and is intentionally not refunded.
func (e *Engine) Abort(ctx context.Context, tenant, attempt string) error {
	if err := e.checkTenant(tenant); err != nil {
		return err
	}
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return fmt.Errorf("valid quota clock required")
	}
	return e.store.Update(ctx, tenant, func(tx Tx) error {
		var record attemptRecord
		if err := tx.Get(attemptKind, attempt, &record); err != nil {
			return err
		}
		if record.Decision.State == "aborted" {
			return nil
		}
		if record.Decision.State != "admitted" || !record.Decision.Allowed {
			return ErrInvalidTransition
		}
		changes, err := releaseAttempt(tx, record, nil, nil, now)
		if err != nil {
			return err
		}
		record.Decision.State, record.Decision.Reason = "aborted", ReasonAborted
		if err := tx.Put(attemptKind, attempt, record); err != nil {
			return err
		}
		return tx.Create(ledgerKind, quotaHash(attempt, "abort"), ledgerEntry{AttemptID: attempt, Action: "release", At: now, Policy: record.Plan.Policy, Budgets: changes})
	})
}

type usageRecord struct {
	AttemptID string `json:"attempt_id"`
	Digest    string `json:"digest"`
}

// Settle acknowledges one terminal actual-usage result atomically with ledger,
// balance and permit updates. It prices against the original immutable plan.
// Actual overruns are retained as consumption/debt and block future admissions.
func (e *Engine) Settle(ctx context.Context, settlement Settlement) (Decision, error) {
	return e.settle(ctx, settlement, "")
}

func (e *Engine) settle(ctx context.Context, settlement Settlement, reviewedEvidenceDigest string) (Decision, error) {
	if err := e.validateSettlementInput(settlement); err != nil {
		return Decision{}, err
	}
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return Decision{}, fmt.Errorf("valid quota clock required")
	}
	eventDigest, settlementDigest := settlementDigests(settlement)
	var result Decision
	err := e.store.Update(ctx, settlement.TenantID, func(tx Tx) error {
		return settleTx(tx, settlement, eventDigest, settlementDigest, reviewedEvidenceDigest, now, &result)
	})
	if err != nil {
		return Decision{}, err
	}
	return result, nil
}

func (e *Engine) validateSettlementInput(settlement Settlement) error {
	if err := e.checkTenant(settlement.TenantID); err != nil {
		return err
	}
	if settlement.TenantID == "" || settlement.AttemptID == "" || settlement.EventID == "" || len(settlement.EventID) > 1024 || settlement.Claim.TenantID != settlement.TenantID || settlement.Claim.AttemptID != settlement.AttemptID || settlement.Claim.Fence == 0 {
		return fmt.Errorf("terminal usage requires tenant, attempt, event and matching dispatch claim")
	}
	if policyText(settlement.ProviderResourceID, true) != nil {
		return fmt.Errorf("bounded provider resource required")
	}
	if settlement.Usage == nil {
		return fmt.Errorf("terminal usage must distinguish explicit zero from unknown")
	}
	return ValidateVector(settlement.Usage)
}

func settleTx(tx Tx, settlement Settlement, eventDigest, settlementDigest, reviewedEvidenceDigest string, now time.Time, result *Decision) error {
	if err := tx.Prefetch([]Key{
		{Kind: attemptKind, ID: settlement.AttemptID}, {Kind: usageKind, ID: settlement.EventID},
		{Kind: terminalAttemptKind, ID: settlement.AttemptID}, {Kind: terminalEvidenceKind, ID: settlement.EventID},
	}); err != nil {
		return err
	}
	*result = Decision{}
	var record attemptRecord
	if err := tx.Get(attemptKind, settlement.AttemptID, &record); err != nil {
		return err
	}
	if record.DispatchClaim != settlement.Claim {
		return ErrConflict
	}
	if err := validateSettlementModel(record.Demand, settlement); err != nil {
		return err
	}
	if record.ProviderResource != "" && record.ProviderResource != settlement.ProviderResourceID {
		return fmt.Errorf("terminal usage does not identify the pinned provider resource: %w", ErrConflict)
	}
	if err := checkQueuedSettlement(tx, &record, settlement, eventDigest, reviewedEvidenceDigest); err != nil {
		return err
	}
	done, err := checkSettlementIdempotency(tx, &record, settlement, eventDigest, settlementDigest, result)
	if err != nil || done {
		return err
	}
	actual, grossMoney, err := computeSettlementActual(record, settlement)
	if err != nil {
		return err
	}
	changes, err := releaseAttempt(tx, record, actual, grossMoney, now)
	if err != nil {
		return err
	}
	var grossActual Vector
	if !settlement.Unpriced && record.Plan.DiscountDen > 0 && len(grossMoney) > 0 {
		grossActual, err = AddVectors(CloneVector(settlement.Usage), grossMoney)
		if err != nil {
			return err
		}
	}
	overrun := settlementHasOverrun(record.Plan, actual, changes) || exceedsTokenGroups(record.Demand, actual)
	record.Decision.State, record.Decision.Reason, record.Decision.Overrun = "settled", ReasonSettled, overrun
	if overrun {
		record.Decision.Reason = ReasonSettledOverrun
	}
	record.Unpriced = settlement.Unpriced
	record.Actual, record.GrossActual, record.SettlementDigest, record.ProviderResource = actual, grossActual, settlementDigest, settlement.ProviderResourceID
	if err := tx.Put(attemptKind, settlement.AttemptID, record); err != nil {
		return err
	}
	if err := tx.Create(usageKind, settlement.EventID, usageRecord{AttemptID: settlement.AttemptID, Digest: eventDigest}); err != nil {
		return err
	}
	if err := tx.Create(ledgerKind, quotaHash(settlement.AttemptID, "settle"), ledgerEntry{AttemptID: settlement.AttemptID, Action: "consume", At: now, Policy: record.Plan.Policy, Budgets: changes, Usage: actual, EventID: settlement.EventID, ProviderResourceID: settlement.ProviderResourceID}); err != nil {
		return err
	}
	*result = record.Decision
	return nil
}

func checkSettlementIdempotency(tx Tx, record *attemptRecord, settlement Settlement, eventDigest, settlementDigest string, result *Decision) (bool, error) {
	// Older event digests omit pricing mode. Keep their identity stable and
	// compare mode separately, even if both results would cost exactly zero.
	if record.Decision.State == "settled" && record.Unpriced != settlement.Unpriced {
		return false, ErrConflict
	}
	var event usageRecord
	eventErr := tx.Get(usageKind, settlement.EventID, &event)
	if eventErr == nil {
		if event.AttemptID != settlement.AttemptID || event.Digest != eventDigest || record.Decision.State != "settled" || record.SettlementDigest != settlementDigest {
			return false, ErrConflict
		}
		*result = record.Decision
		return true, nil
	} else if !errors.Is(eventErr, ErrNotFound) {
		return false, eventErr
	}
	if record.Decision.State == "settled" {
		if record.SettlementDigest != settlementDigest {
			return false, ErrConflict
		}
		if err := tx.Create(usageKind, settlement.EventID, usageRecord{AttemptID: settlement.AttemptID, Digest: eventDigest}); err != nil {
			return false, err
		}
		*result = record.Decision
		return true, nil
	}
	if record.Decision.State != "dispatching" && record.Decision.State != "unknown" {
		return false, ErrInvalidTransition
	}
	return false, nil
}

func computeSettlementActual(record attemptRecord, settlement Settlement) (actual, grossMoney Vector, err error) {
	for meter := range record.Demand.Bounds {
		if _, exists := settlement.Usage[meter]; !exists {
			return nil, nil, fmt.Errorf("terminal usage is incomplete for meter %s", meter)
		}
	}
	for meter := range settlement.Usage {
		definition, exists := record.Plan.Meters[meter]
		if !exists || definition.Unit == "money" {
			return nil, nil, fmt.Errorf("terminal usage contains an unknown or computed meter %s", meter)
		}
	}
	actual = CloneVector(settlement.Usage)
	if settlement.Unpriced {
		for meter, definition := range record.Plan.Meters {
			if definition.Unit == "money" {
				actual[meter] = 0
			}
		}
		return actual, actual, nil
	}
	if len(record.Plan.Prices) == 0 && !planHasMoneyBudget(record.Plan) {
		return actual, nil, nil
	}
	money, gross, err := priceUsageGrossAndNet(actual, record.Plan.Prices, record.Plan.Meters, record.Plan.DiscountNum, record.Plan.DiscountDen, nil)
	if err != nil {
		return nil, nil, err
	}
	for _, budget := range record.Plan.Budgets {
		for _, meter := range budgetMeters(budget) {
			if record.Plan.Meters[meter].Unit == "money" {
				if _, exists := money[meter]; !exists {
					return nil, nil, ErrUnknownPrice
				}
			}
		}
	}
	actual, err = AddVectors(actual, money)
	if err != nil {
		return nil, nil, err
	}
	return actual, gross, nil
}

// A group can exceed its attestation while every individual meter and
// even the rounded total cost remain within the reservation.
func exceedsTokenGroups(d Demand, actual Vector) bool {
	used := make(map[string]int64)
	for meter, group := range d.TokenBoundGroups {
		if actual[meter] > d.Bounds[meter]-used[group] {
			return true
		}
		used[group] += actual[meter]
	}
	return false
}

func settlementHasOverrun(plan Plan, actual Vector, changes []budgetMutation) bool {
	for meter, quantity := range actual {
		if quantity > plan.Bounds[meter] {
			return true
		}
	}
	for i, limit := range plan.Budgets {
		if limit.MeteringBasis == MeteringBasisGross && i < len(changes) && changes[i].Consumed > limit.Demand {
			return true
		}
	}
	return false
}

func planHasMoneyBudget(plan Plan) bool {
	for _, budget := range plan.Budgets {
		for _, meter := range budgetMeters(budget) {
			if plan.Meters[meter].Unit == "money" {
				return true
			}
		}
	}
	return false
}

func releaseAttempt(tx Tx, record attemptRecord, actual, grossMoney Vector, now time.Time) ([]budgetMutation, error) {
	changes := make([]budgetMutation, 0, len(record.Plan.Budgets))
	for _, limit := range record.Plan.Budgets {
		state, err := loadBudget(tx, limit)
		if err != nil {
			return nil, err
		}
		if state.Held < limit.Demand {
			return nil, fmt.Errorf("reservation hold underflow: %w", ErrConflict)
		}
		state.Held -= limit.Demand
		var consumed int64
		for _, meter := range budgetMeters(limit) {
			qty := actual[meter]
			if limit.MeteringBasis == MeteringBasisGross && grossMoney != nil {
				if g, ok := grossMoney[meter]; ok {
					qty = g
				}
			}
			if consumed, err = checkedAdd(consumed, qty); err != nil {
				return nil, err
			}
		}
		if limit.isRolling() {
			if err := releaseRollingBudget(&state, limit, record.AdmittedAt, consumed, now); err != nil {
				return nil, err
			}
		} else {
			state.Consumed, err = checkedAdd(state.Consumed, consumed)
			if err != nil {
				return nil, err
			}
		}
		state.Crossed = crossThresholds(state, limit, now)
		if err := tx.Put(budgetKind, limit.Key, state); err != nil {
			return nil, err
		}
		changes = append(changes, budgetMutation{Key: limit.Key, MeterID: limit.MeterID, Held: -limit.Demand, Consumed: consumed})
	}
	if err := releaseConcurrency(tx, record); err != nil {
		return nil, err
	}
	return changes, nil
}

func releaseRollingBudget(state *budgetRecord, limit BudgetLimit, admittedAt time.Time, consumed int64, now time.Time) error {
	if err := pruneRolling(state, limit, now); err != nil {
		return err
	}
	if consumed > 0 {
		gran := state.RollingGranularity
		bStart, err := alignedBucketStart(admittedAt, limit.Period.Duration, gran)
		if err != nil {
			return err
		}
		if bStart.Before(state.Window.Start) {
			if overrun := consumed - limit.Demand; overrun > 0 {
				state.RollingDebt, err = checkedAdd(state.RollingDebt, overrun)
				if err != nil {
					return err
				}
				until := now.Add(limit.Period.Duration)
				if until.After(state.RollingDebtUntil) {
					state.RollingDebtUntil = until
				}
			}
		} else if err := addRollingBucketConsumption(state, bStart, consumed); err != nil {
			return err
		}
		if err := pruneRolling(state, limit, now); err != nil {
			return err
		}
	}
	return nil
}

func addRollingBucketConsumption(state *budgetRecord, bStart time.Time, consumed int64) error {
	for i := range state.Rolling {
		if state.Rolling[i].Start.Equal(bStart) {
			sum, err := checkedAdd(state.Rolling[i].Consumed, consumed)
			if err != nil {
				return err
			}
			state.Rolling[i].Consumed = sum
			return nil
		}
	}
	if len(state.Rolling) >= maxRollingBuckets {
		return fmt.Errorf("rolling bucket count exceeded %d", maxRollingBuckets)
	}
	state.Rolling = append(state.Rolling, rollingBucket{Start: bStart, Consumed: consumed})
	sort.Slice(state.Rolling, func(i, j int) bool { return state.Rolling[i].Start.Before(state.Rolling[j].Start) })
	return nil
}

func rollingReservationExpired(budget BudgetLimit, admittedAt, now time.Time) bool {
	if !budget.isRolling() || budget.Period == nil {
		return false
	}
	if !now.Before(admittedAt.Add(budget.Period.Duration)) {
		return true
	}
	gran, _, err := rollingGranularity(*budget.Period)
	if err != nil {
		return true
	}
	bStart, err := alignedBucketStart(admittedAt, budget.Period.Duration, gran)
	if err != nil {
		return true
	}
	currentWindow, err := budget.Period.Resolve(now)
	if err != nil {
		return true
	}
	return bStart.Before(currentWindow.Start)
}
