package quotaplex

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"math"
	"math/big"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"
)

var (
	ErrDenied            = errors.New("quota admission denied")
	ErrInvalidTransition = errors.New("invalid quota lifecycle transition")
	ErrDispatchClaimed   = errors.New("quota dispatch was already claimed")
)

const (
	attemptKind     = "attempt"
	budgetKind      = "budget"
	rateKind        = "rate"
	concurrencyKind = "concurrency"
	policyKind      = "policy"
	priceBookKind   = "price-book"
	policyHeadKind  = "policy-head"
	lineageKind     = "lineage"
	ledgerKind      = "ledger"
	usageKind       = "usage"
)

// Engine coordinates the quota-owned transaction boundary. Its public methods
// accept trusted host inputs, not authenticated end-user wire payloads. One
// compiled combined policy is active per tenant; provider I/O stays outside it.
type Engine struct {
	policy *CompiledPolicy
	store  Store
	clock  func() time.Time
	tenant string
}

func NewEngine(policy *CompiledPolicy, store Store, clock func() time.Time) (*Engine, error) {
	if policy == nil || store == nil || (reflect.ValueOf(store).Kind() == reflect.Pointer && reflect.ValueOf(store).IsNil()) {
		return nil, fmt.Errorf("compiled policy and transactional store are required")
	}
	if clock == nil {
		clock = time.Now
	}
	return &Engine{policy: policy, store: store, clock: clock, tenant: policy.policy.TenantID}, nil
}

type policyRecord struct {
	Reference PolicyRef `json:"reference"`
	Policy    Policy    `json:"policy"`
}

type lineageRecord struct {
	Shape string `json:"shape"`
}

type attemptRecord struct {
	Organization     string        `json:"organization,omitempty"`
	Fingerprint      string        `json:"fingerprint"`
	Demand           Demand        `json:"demand"`
	Plan             Plan          `json:"plan"`
	Decision         Decision      `json:"decision"`
	AdmittedAt       time.Time     `json:"admitted_at"`
	DispatchClaim    DispatchClaim `json:"dispatch_claim"`
	DispatchAt       time.Time     `json:"dispatch_at"`
	UnknownReason    string        `json:"unknown_reason,omitempty"`
	SettlementDigest string        `json:"settlement_digest,omitempty"`
	Actual           Vector        `json:"actual,omitempty"`
	ProviderResource string        `json:"provider_resource,omitempty"`
	// ConcurrencyReferences counts live descendants sharing each permit owned
	// by this attempt. A terminal owner retains its permit until the last child
	// settles or aborts; unknown children continue to hold their references.
	ConcurrencyReferences map[string]int64 `json:"concurrency_references,omitempty"`
}

type rollingBucket struct {
	Start    time.Time `json:"start"`
	Consumed int64     `json:"consumed"`
}

// These records deliberately retain quantities separately: an actual overrun
// can make available capacity negative without erasing consumed work.
type budgetRecord struct {
	Key         string    `json:"key"`
	RuleID      string    `json:"rule_id"`
	MeterID     string    `json:"meter_id"`
	Window      Window    `json:"window"`
	Shape       string    `json:"shape"`
	Limit       int64     `json:"limit"`
	LimitPolicy PolicyRef `json:"limit_policy"`
	Held        int64     `json:"held"`
	Consumed    int64     `json:"consumed"`
	Credited    int64     `json:"credited"`
	Debited     int64     `json:"debited"`
	// UnknownCost counts requests admitted under on_unknown_cost
	// allow_and_flag whose cost could not be computed. Crossed records the
	// alert thresholds consumption has reached in this window.
	UnknownCost        int64            `json:"unknown_cost,omitempty"`
	Crossed            []ThresholdCross `json:"crossed,omitempty"`
	PeriodKind         string           `json:"period_kind,omitempty"`
	RollingDuration    time.Duration    `json:"rolling_duration,omitempty"`
	RollingGranularity time.Duration    `json:"rolling_granularity,omitempty"`
	Rolling            []rollingBucket  `json:"rolling,omitempty"`
	RollingDebt        int64            `json:"rolling_debt,omitempty"`
	RollingDebtUntil   time.Time        `json:"rolling_debt_until,omitzero"`
}

type rateRecord struct {
	Shape     string    `json:"shape"`
	Available string    `json:"available"` // exact rational quantity, never a float
	At        time.Time `json:"at"`
}

type concurrencyRecord struct {
	Shape  string `json:"shape"`
	Active int64  `json:"active"`
}

type budgetMutation struct {
	Key      string `json:"key"`
	MeterID  string `json:"meter_id"`
	Held     int64  `json:"held"`
	Consumed int64  `json:"consumed"`
}

type ledgerEntry struct {
	AttemptID          string           `json:"attempt_id"`
	Action             string           `json:"action"`
	At                 time.Time        `json:"at"`
	Policy             PolicyRef        `json:"policy"`
	Budgets            []budgetMutation `json:"budgets,omitempty"`
	Usage              Vector           `json:"usage,omitempty"`
	EventID            string           `json:"event_id,omitempty"`
	ProviderResourceID string           `json:"provider_resource_id,omitempty"`
}

// AttemptInfo is a stored snapshot for authorized recovery workers. Reading an
// admitted result never creates another dispatch claim or refunds exposure.
type AttemptInfo struct {
	Demand                Demand           `json:"demand"`
	Plan                  Plan             `json:"plan"`
	Decision              Decision         `json:"decision"`
	AdmittedAt            time.Time        `json:"admitted_at"`
	Claim                 DispatchClaim    `json:"claim"`
	DispatchAt            time.Time        `json:"dispatch_at"`
	UnknownReason         string           `json:"unknown_reason,omitempty"`
	Actual                Vector           `json:"actual,omitempty"`
	ProviderResource      string           `json:"provider_resource,omitempty"`
	ConcurrencyReferences map[string]int64 `json:"concurrency_references,omitempty"`
}

// BudgetBalance includes the last committed limit snapshot. A newly activated
// policy may change that limit before the next successful admission.
type BudgetBalance struct {
	Key         string    `json:"key"`
	RuleID      string    `json:"rule_id"`
	MeterID     string    `json:"meter_id"`
	Window      Window    `json:"window"`
	Limit       int64     `json:"limit"`
	LimitPolicy PolicyRef `json:"limit_policy"`
	Held        int64     `json:"held"`
	Consumed    int64     `json:"consumed"`
	Credited    int64     `json:"credited"`
	Debited     int64     `json:"debited"`
	Available   int64     `json:"available"`
	UnknownCost int64     `json:"unknown_cost,omitempty"`
}

func quotaHash(parts ...any) string {
	if len(parts) == 2 {
		if a, okA := parts[0].(string); okA {
			if b, okB := parts[1].(string); okB {
				return policyKey(a, b)
			}
		}
	}
	raw, _ := json.Marshal(parts)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

// Activate atomically publishes an immutable policy and changes the tenant's
// active head only from expectedDigest. Structural lineage edits require an
// explicit future migration; changing quantities cannot reset old balances.
func (e *Engine) Activate(ctx context.Context, expectedDigest string) error {
	policy, reference := e.policy.Policy(), e.policy.Reference()
	if err := policyUsableAt(policy, e.clock().UTC()); err != nil {
		return err
	}
	if policy.Organization != nil {
		if err := e.pinOrganization(ctx); err != nil {
			return err
		}
	}
	lineages := e.policy.Lineages()
	return e.store.Update(ctx, policy.TenantID, func(tx Tx) error {
		return e.activateTx(tx, expectedDigest, policy, reference, lineages)
	})
}

func (e *Engine) activateTx(tx Tx, expectedDigest string, policy Policy, reference PolicyRef, lineages map[string]string) error {
	var head PolicyRef
	err := tx.Get(policyHeadKind, "active", &head)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err == nil && head == reference {
		return nil
	}
	if head.Digest != expectedDigest {
		return ErrConflict
	}
	if head.Digest != "" && (head.ID != reference.ID || reference.Revision <= head.Revision) {
		return fmt.Errorf("policy identity replacement or non-increasing revision: %w", ErrConflict)
	}
	if err := e.activateCheckPrevious(tx, head, policy); err != nil {
		return err
	}
	if p := policy.Organization; p != nil {
		if err := tx.Put("org-enrollment", "required", p.ID); err != nil {
			return err
		}
	}
	if err := activateLineagesAndBooks(tx, lineages, policy.PriceBooks); err != nil {
		return err
	}
	return activatePolicySnapshot(tx, policy, reference)
}

func (e *Engine) activateCheckPrevious(tx Tx, head PolicyRef, policy Policy) error {
	if head.Digest == "" {
		return nil
	}
	var previous policyRecord
	if err := tx.Get(policyKind, quotaHash(head.ID, head.Revision), &previous); err != nil {
		return err
	}
	if p := previous.Policy.Organization; p != nil && !reflect.DeepEqual(p, policy.Organization) {
		next := policy.Organization
		if p.Period.Kind != "fixed" || e.clock().Before(p.Period.End) || next == nil ||
			next.Period.Kind != "fixed" || next.Period.Start.Before(p.Period.End) {
			return fmt.Errorf("overlapping or removed organization allocation: %w", ErrConflict)
		}
	}
	return nil
}

func activateLineagesAndBooks(tx Tx, lineages map[string]string, priceBooks []PriceBook) error {
	for _, key := range sortedEngineKeys(lineages) {
		var existing lineageRecord
		err := tx.Get(lineageKind, key, &existing)
		if err == nil {
			if existing.Shape != lineages[key] {
				return fmt.Errorf("policy lineage changed: %w", ErrConflict)
			}
		} else if errors.Is(err, ErrNotFound) {
			if err := tx.Create(lineageKind, key, lineageRecord{Shape: lineages[key]}); err != nil {
				return err
			}
		} else {
			return err
		}
	}
	for _, priceBook := range priceBooks {
		key := quotaHash(priceBook.ID, priceBook.Revision)
		var existing PriceBook
		if err := tx.Get(priceBookKind, key, &existing); err == nil {
			if quotaHash(existing) != quotaHash(priceBook) {
				return fmt.Errorf("price-book revision changed: %w", ErrConflict)
			}
		} else if errors.Is(err, ErrNotFound) {
			if err := tx.Create(priceBookKind, key, priceBook); err != nil {
				return err
			}
		} else {
			return err
		}
	}
	return nil
}

func activatePolicySnapshot(tx Tx, policy Policy, reference PolicyRef) error {
	key := quotaHash(reference.ID, reference.Revision)
	var existing policyRecord
	if err := tx.Get(policyKind, key, &existing); err == nil {
		if existing.Reference != reference {
			return ErrConflict
		}
	} else if errors.Is(err, ErrNotFound) {
		if err := tx.Create(policyKind, key, policyRecord{Reference: reference, Policy: policy}); err != nil {
			return err
		}
	} else {
		return err
	}
	return tx.Put(policyHeadKind, "active", reference)
}

func (e *Engine) Ready(ctx context.Context) error {
	if err := policyUsableAt(e.policy.policy, e.clock().UTC()); err != nil {
		return err
	}
	ref := e.policy.Reference()
	return e.store.View(ctx, e.tenant, func(tx Tx) error {
		var head PolicyRef
		if err := tx.Get(policyHeadKind, "active", &head); err != nil {
			return err
		}
		if head != ref {
			return fmt.Errorf("compiled policy is not active: %w", ErrConflict)
		}
		return nil
	})
}

func policyUsableAt(policy Policy, now time.Time) error {
	if !validAccountingTime(now) {
		return fmt.Errorf("valid quota clock required")
	}
	if now.Before(policy.EffectiveAt) || (!policy.ExpiresAt.IsZero() && !now.Before(policy.ExpiresAt)) {
		return fmt.Errorf("quota policy is not currently effective: %w", ErrDenied)
	}
	return nil
}

func sortedEngineKeys[V any](values map[string]V) []string {
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	if len(keys) > 1 {
		sort.Strings(keys)
	}
	return keys
}

// Admit applies every matched control in one transaction. Denials persist their
// replay result but commit no proposed budget, rate or concurrency mutations.
func (e *Engine) Admit(ctx context.Context, demand Demand) (Decision, error) {
	if err := ValidateDemand(demand); err != nil {
		return Decision{}, err
	}
	if demand.Context.TenantID != e.tenant {
		return Decision{}, fmt.Errorf("quota demand tenant does not match compiled policy")
	}
	resolveNow := e.clock().UTC()
	if !validAccountingTime(resolveNow) {
		return Decision{}, fmt.Errorf("quota clock returned invalid accounting time")
	}
	fingerprint, err := demandFingerprint(demand)
	if err != nil {
		return Decision{}, err
	}
	var prePlan Plan
	var preErr error
	hasPrePlan := e.policy.policy.Organization == nil
	if hasPrePlan {
		prePlan, preErr = e.policy.resolveValidated(demand, resolveNow)
	}
	var result Decision
	err = e.store.Update(ctx, demand.Context.TenantID, func(tx Tx) error {
		var dec Decision
		if err := e.admitTx(tx, demand, fingerprint, resolveNow, prePlan, preErr, hasPrePlan, &dec); err != nil {
			return err
		}
		result = dec
		return nil
	})
	if err != nil {
		return Decision{}, err
	}
	return result, nil
}

func (e *Engine) admitTx(tx Tx, demand Demand, fingerprint string, resolveNow time.Time, prePlan Plan, preErr error, hasPrePlan bool, result *Decision) error {
	var existing attemptRecord
	if err := tx.Get(attemptKind, demand.AttemptID, &existing); err == nil {
		if existing.Fingerprint != fingerprint {
			return ErrConflict
		}
		*result = existing.Decision
		return nil
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	decision := Decision{TenantID: demand.Context.TenantID, AttemptID: demand.AttemptID, Policy: e.policy.Reference(), State: "denied"}
	persistDenial := func(reason, budget string, retry time.Duration) error {
		decision.Reason, decision.RetryAfter, decision.BudgetID = reason, retry, budget
		*result = decision
		return tx.Create(attemptKind, demand.AttemptID, attemptRecord{Fingerprint: fingerprint, Demand: demand, Decision: decision})
	}
	var head PolicyRef
	if err := tx.Get(policyHeadKind, "active", &head); errors.Is(err, ErrNotFound) {
		return persistDenial(ReasonPolicyInactive, "", 0)
	} else if err != nil {
		return err
	} else if head != e.policy.Reference() {
		return persistDenial(ReasonPolicyInactive, "", 0)
	}
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return fmt.Errorf("quota clock returned invalid accounting time")
	}
	admittedDemand, plan, err := e.admitResolveInTx(tx, demand, resolveNow, now, prePlan, preErr, hasPrePlan)
	if err != nil {
		var denied *ResolveError
		if errors.As(err, &denied) {
			return persistDenial(denied.Code, denied.BudgetID, 0)
		}
		return err
	}
	decision.PayerID = plan.PayerID
	return e.admitControls(tx, admittedDemand, fingerprint, plan, decision, now, result, persistDenial)
}

func (e *Engine) admitResolveInTx(tx Tx, demand Demand, resolveNow, now time.Time, prePlan Plan, preErr error, hasPrePlan bool) (Demand, Plan, error) {
	if hasPrePlan && e.policy.preResolveValidAt(demand, prePlan, preErr, resolveNow, now) {
		if preErr != nil {
			return demand, Plan{}, preErr
		}
		if len(demand.ParentAttemptIDs) > 0 && len(prePlan.Concurrency) > 0 {
			prePlan.Concurrency = slices.Clone(prePlan.Concurrency)
		}
		return demand, prePlan, nil
	}
	admittedDemand := demand
	if e.policy.policy.Organization != nil {
		draw, err := e.organizationDraw(tx, now)
		if err != nil {
			return Demand{}, Plan{}, err
		}
		admittedDemand.Budgets = append(append([]BudgetDraw(nil), demand.Budgets...), draw)
	}
	plan, err := e.policy.resolveValidated(admittedDemand, now)
	return admittedDemand, plan, err
}

func (e *Engine) admitControls(tx Tx, demand Demand, fingerprint string, plan Plan, decision Decision, now time.Time, result *Decision, persistDenial func(string, string, time.Duration) error) error {
	if err := admitPrefetch(tx, demand, plan); err != nil {
		return err
	}
	var parentHeld map[string]string
	if len(demand.ParentAttemptIDs) > 0 {
		var err error
		parentHeld, err = sharedConcurrencyOwners(tx, demand)
		if err != nil {
			return err
		}
	}
	budgets, changes, deniedReason, deniedBudget, deniedRetry, err := admitBudgets(tx, plan, now)
	if err != nil {
		return err
	}
	if deniedReason != "" {
		return persistDenial(deniedReason, deniedBudget, deniedRetry)
	}
	rates, rateRetry, rateAllowed, err := admitRates(tx, plan, now)
	if err != nil {
		return err
	}
	if !rateAllowed {
		return persistDenial(ReasonRateExhausted, "", rateRetry)
	}
	concurrency, permitOwners, concAllowed, err := admitConcurrency(tx, demand, &plan, parentHeld)
	if err != nil {
		return err
	}
	if !concAllowed {
		return persistDenial(ReasonConcurrencyExhausted, "", 0)
	}
	return e.commitAdmitMutations(tx, demand, fingerprint, plan, decision, now, budgets, rates, concurrency, permitOwners, changes, result)
}

func admitPrefetch(tx Tx, demand Demand, plan Plan) error {
	keys := make([]Key, 0, len(plan.Budgets)+len(plan.Rates)+len(plan.Concurrency)+len(demand.ParentAttemptIDs)+1)
	keys = append(keys, Key{Kind: ledgerKind, ID: quotaHash(demand.AttemptID, "admit")})
	for _, pid := range demand.ParentAttemptIDs {
		keys = append(keys, Key{Kind: attemptKind, ID: pid})
	}
	for _, limit := range plan.Budgets {
		keys = append(keys, Key{Kind: budgetKind, ID: limit.Key})
	}
	for _, limit := range plan.Rates {
		keys = append(keys, Key{Kind: rateKind, ID: limit.Key})
	}
	for _, limit := range plan.Concurrency {
		keys = append(keys, Key{Kind: concurrencyKind, ID: limit.Key})
	}
	return tx.Prefetch(keys)
}

func admitBudgets(tx Tx, plan Plan, now time.Time) (map[string]budgetRecord, []budgetMutation, string, string, time.Duration, error) {
	budgets := make(map[string]budgetRecord, len(plan.Budgets))
	changes := make([]budgetMutation, 0, len(plan.Budgets))
	exhausted := false
	worstBudgetID := ""
	var worstRetry time.Duration
	for _, limit := range plan.Budgets {
		state, err := loadBudget(tx, limit)
		if err != nil {
			return nil, nil, "", "", 0, err
		}
		if limit.isRolling() {
			if err := pruneRolling(&state, limit, now); err != nil {
				return nil, nil, "", "", 0, err
			}
		}
		if state.Credited > 0 {
			if err := checkBudgetLoanExpiry(tx, limit, now); err != nil {
				var denied *ResolveError
				if errors.As(err, &denied) {
					return nil, nil, denied.Code, "", 0, nil
				}
				return nil, nil, "", "", 0, err
			}
		}
		if limit.UnknownCost {
			state.UnknownCost++
			state.Limit = limit.Limit
			state.LimitPolicy = plan.Policy
			budgets[limit.Key] = state
			continue
		}
		available, err := budgetAvailable(state, limit.Limit)
		if err != nil {
			return nil, nil, "", "", 0, err
		}
		if available < limit.Demand {
			retry := positiveDuration(limit.Window.End.Sub(now))
			if limit.isRolling() {
				retry = rollingRetryAfter(state, limit, available, now)
			}
			if !exhausted || retry > worstRetry {
				exhausted = true
				worstBudgetID = limit.BudgetID
				worstRetry = retry
			}
			continue
		}
		state.Held, err = checkedAdd(state.Held, limit.Demand)
		if err != nil {
			return nil, nil, "", "", 0, err
		}
		state.Limit = limit.Limit
		state.LimitPolicy = plan.Policy
		budgets[limit.Key] = state
		changes = append(changes, budgetMutation{Key: limit.Key, MeterID: limit.MeterID, Held: limit.Demand})
	}
	if exhausted {
		return nil, nil, ReasonBudgetExhausted, worstBudgetID, worstRetry, nil
	}
	return budgets, changes, "", "", 0, nil
}

func admitRates(tx Tx, plan Plan, now time.Time) (map[string]rateRecord, time.Duration, bool, error) {
	if len(plan.Rates) == 0 {
		return nil, 0, true, nil
	}
	rates := make(map[string]rateRecord, len(plan.Rates))
	for _, limit := range plan.Rates {
		state, retry, allowed, err := nextRate(tx, limit, now)
		if err != nil {
			return nil, 0, false, err
		}
		if !allowed {
			return nil, retry, false, nil
		}
		rates[limit.Key] = state
	}
	return rates, 0, true, nil
}

func admitConcurrency(tx Tx, demand Demand, plan *Plan, parentHeld map[string]string) (map[string]concurrencyRecord, map[string]*attemptRecord, bool, error) {
	if len(plan.Concurrency) == 0 {
		return nil, nil, true, nil
	}
	concurrency := make(map[string]concurrencyRecord, len(plan.Concurrency))
	var permitOwners map[string]*attemptRecord
	for i := range plan.Concurrency {
		limit := &plan.Concurrency[i]
		var state concurrencyRecord
		if err := tx.Get(concurrencyKind, limit.Key, &state); errors.Is(err, ErrNotFound) {
			state.Shape = limit.Shape
		} else if err != nil {
			return nil, nil, false, err
		}
		if state.Shape != limit.Shape || state.Active < 0 {
			return nil, nil, false, fmt.Errorf("concurrency state shape mismatch: %w", ErrConflict)
		}
		if ownerID := parentHeld[limit.Key]; ownerID != "" {
			if state.Active < 1 || state.Active > limit.Limit {
				return nil, nil, false, nil
			}
			if permitOwners == nil {
				permitOwners = make(map[string]*attemptRecord)
			}
			owner, _, err := loadConcurrencyOwner(tx, permitOwners, ownerID, demand, *limit)
			if err != nil {
				return nil, nil, false, err
			}
			if owner.ConcurrencyReferences == nil {
				owner.ConcurrencyReferences = make(map[string]int64)
			}
			refs, err := checkedAdd(owner.ConcurrencyReferences[limit.Key], 1)
			if err != nil {
				return nil, nil, false, err
			}
			owner.ConcurrencyReferences[limit.Key] = refs
			limit.OwnerAttemptID = ownerID
			limit.Demand = 0
			continue
		}
		if state.Active > limit.Limit || limit.Demand > limit.Limit-state.Active {
			return nil, nil, false, nil
		}
		var err error
		state.Active, err = checkedAdd(state.Active, limit.Demand)
		if err != nil {
			return nil, nil, false, err
		}
		concurrency[limit.Key] = state
	}
	return concurrency, permitOwners, true, nil
}

func (e *Engine) commitAdmitMutations(tx Tx, demand Demand, fingerprint string, plan Plan, decision Decision, now time.Time, budgets map[string]budgetRecord, rates map[string]rateRecord, concurrency map[string]concurrencyRecord, permitOwners map[string]*attemptRecord, changes []budgetMutation, result *Decision) error {
	for _, key := range sortedEngineKeys(budgets) {
		if err := tx.Put(budgetKind, key, budgets[key]); err != nil {
			return err
		}
	}
	for _, key := range sortedEngineKeys(rates) {
		if err := tx.Put(rateKind, key, rates[key]); err != nil {
			return err
		}
	}
	for _, key := range sortedEngineKeys(concurrency) {
		if err := tx.Put(concurrencyKind, key, concurrency[key]); err != nil {
			return err
		}
	}
	for _, id := range sortedEngineKeys(permitOwners) {
		if err := tx.Put(attemptKind, id, permitOwners[id]); err != nil {
			return err
		}
	}
	decision.Allowed, decision.Reason, decision.State = true, ReasonAllowed, "admitted"
	if err := tx.Create(ledgerKind, quotaHash(demand.AttemptID, "admit"), ledgerEntry{AttemptID: demand.AttemptID, Action: "hold", At: now, Policy: plan.Policy, Budgets: changes}); err != nil {
		return err
	}
	orgID := ""
	if p := e.policy.policy.Organization; p != nil {
		orgID = p.ID
	}
	if err := tx.Create(attemptKind, demand.AttemptID, attemptRecord{Organization: orgID, Fingerprint: fingerprint, Demand: demand, Plan: plan, Decision: decision, AdmittedAt: now}); err != nil {
		return err
	}
	*result = decision
	return nil
}

func positiveDuration(duration time.Duration) time.Duration {
	if duration < 0 {
		return 0
	}
	return duration
}

func alignedBucketStart(now time.Time, dur, gran time.Duration) (time.Time, error) {
	_, end, err := rollingWindow(Period{Kind: "rolling", Duration: dur, Granularity: gran}, now)
	if err != nil {
		return time.Time{}, err
	}
	return end.Add(-gran).UTC(), nil
}

func pruneRolling(state *budgetRecord, limit BudgetLimit, now time.Time) error {
	if !limit.isRolling() {
		return fmt.Errorf("rolling period required")
	}
	period := *limit.Period
	gran, _, err := rollingGranularity(period)
	if err != nil {
		return err
	}
	currentWindow, err := period.Resolve(now)
	if err != nil {
		return err
	}
	if state.PeriodKind != "" && state.PeriodKind != "rolling" {
		return fmt.Errorf("budget state period kind mismatch: %w", ErrConflict)
	}
	if state.RollingDuration != 0 && (state.RollingDuration != period.Duration || state.RollingGranularity != gran) {
		return fmt.Errorf("rolling budget configuration mismatch: %w", ErrConflict)
	}
	state.PeriodKind = "rolling"
	state.RollingDuration = period.Duration
	state.RollingGranularity = gran
	if len(state.Rolling) > 0 {
		kept := state.Rolling[:0]
		for _, b := range state.Rolling {
			if !b.Start.Before(currentWindow.Start) {
				kept = append(kept, b)
			}
		}
		state.Rolling = kept
	}
	if state.RollingDebt > 0 && !state.RollingDebtUntil.IsZero() && !now.Before(state.RollingDebtUntil) {
		state.RollingDebt = 0
		state.RollingDebtUntil = time.Time{}
	}
	var sum int64
	for _, b := range state.Rolling {
		sum, err = checkedAdd(sum, b.Consumed)
		if err != nil {
			return err
		}
	}
	sum, err = checkedAdd(sum, state.RollingDebt)
	if err != nil {
		return err
	}
	state.Consumed = sum
	state.Window = currentWindow
	effectiveLimit := limit.Limit
	if effectiveLimit <= 0 {
		effectiveLimit = state.Limit
	}
	if len(state.Crossed) > 0 {
		keptCrossed := make([]ThresholdCross, 0, len(state.Crossed))
		for _, c := range state.Crossed {
			if c.At.Before(currentWindow.Start) {
				continue
			}
			if effectiveLimit > 0 {
				lhs := new(big.Int).Mul(big.NewInt(state.Consumed), big.NewInt(100))
				rhs := new(big.Int).Mul(big.NewInt(effectiveLimit), big.NewInt(int64(c.Percent)))
				if lhs.Cmp(rhs) < 0 {
					continue
				}
			}
			keptCrossed = append(keptCrossed, c)
		}
		state.Crossed = keptCrossed
	}
	return nil
}

func rollingRetryAfter(state budgetRecord, limit BudgetLimit, available int64, now time.Time) time.Duration {
	if !limit.isRolling() {
		return 0
	}
	period := *limit.Period
	deficit := new(big.Int).Sub(big.NewInt(limit.Demand), big.NewInt(available))
	if deficit.Sign() <= 0 {
		return 0
	}
	type releaseEvent struct {
		at     time.Time
		amount int64
	}
	events := make([]releaseEvent, 0, len(state.Rolling)+1)
	for _, b := range state.Rolling {
		if b.Consumed > 0 {
			events = append(events, releaseEvent{at: b.Start.Add(period.Duration), amount: b.Consumed})
		}
	}
	if state.RollingDebt > 0 && !state.RollingDebtUntil.IsZero() {
		events = append(events, releaseEvent{at: state.RollingDebtUntil, amount: state.RollingDebt})
	}
	sort.Slice(events, func(i, j int) bool { return events[i].at.Before(events[j].at) })
	freed := new(big.Int)
	for _, ev := range events {
		freed.Add(freed, big.NewInt(ev.amount))
		if freed.Cmp(deficit) >= 0 {
			wait := positiveDuration(ev.at.Sub(now))
			if wait < time.Millisecond {
				return time.Millisecond
			}
			return wait
		}
	}
	if period.Duration < time.Millisecond {
		return time.Millisecond
	}
	return period.Duration
}

func loadBudget(tx Tx, limit BudgetLimit) (budgetRecord, error) {
	var state budgetRecord
	if err := tx.Get(budgetKind, limit.Key, &state); errors.Is(err, ErrNotFound) {
		rec := budgetRecord{Key: limit.Key, RuleID: limit.RuleID, MeterID: limit.MeterID, Window: limit.Window, Shape: limit.Shape, Limit: limit.Limit}
		if limit.isRolling() {
			period := *limit.Period
			gran, _, err := rollingGranularity(period)
			if err != nil {
				return budgetRecord{}, err
			}
			rec.PeriodKind = "rolling"
			rec.RollingDuration = period.Duration
			rec.RollingGranularity = gran
		}
		return rec, nil
	} else if err != nil {
		return budgetRecord{}, err
	}
	sameMeter := state.MeterID == limit.MeterID
	if limit.BudgetID != "" {
		// A tenant budget draw's counter is identified by its key, which
		// binds the budget id, the draw's shape (unit, currency, scale,
		// period) and the window. Its MeterID is the money meter identity
		// of a cost draw. Records written before that identity was fixed
		// carry "" (first written by an unpriced allow_and_flag request) or
		// the first priced money meter; an attempt admitted then carries the
		// same in its plan. They are the same counter: adopt the current
		// identity and keep every count.
		sameMeter = true
		if limit.MeterID != "" {
			state.MeterID = limit.MeterID
		}
	}
	windowMatches := state.Window.Start.Equal(limit.Window.Start) && state.Window.End.Equal(limit.Window.End)
	if limit.isRolling() {
		period := *limit.Period
		gran, _, err := rollingGranularity(period)
		if err != nil {
			return budgetRecord{}, err
		}
		windowMatches = (state.PeriodKind == "rolling" || state.PeriodKind == "") &&
			(state.RollingDuration == 0 || state.RollingDuration == period.Duration) &&
			(state.RollingGranularity == 0 || state.RollingGranularity == gran)
	}
	if state.Key != limit.Key || state.Shape != limit.Shape || !sameMeter || !windowMatches || state.Held < 0 || state.Consumed < 0 || state.Credited < 0 || state.Debited < 0 {
		return budgetRecord{}, fmt.Errorf("budget state shape mismatch: %w", ErrConflict)
	}
	return state, nil
}

type fpWriter struct {
	h   hash.Hash
	n   int
	buf [1024]byte
}

var fpWriterPool = sync.Pool{
	New: func() any { return &fpWriter{h: sha256.New()} },
}

func (w *fpWriter) flush() {
	if w.n > 0 {
		_, _ = w.h.Write(w.buf[:w.n])
		w.n = 0
	}
}

func (w *fpWriter) writeRaw(p []byte) {
	if w.n+len(p) <= len(w.buf) {
		copy(w.buf[w.n:], p)
		w.n += len(p)
		return
	}
	w.flush()
	if len(p) <= len(w.buf) {
		copy(w.buf[:], p)
		w.n = len(p)
		return
	}
	_, _ = w.h.Write(p)
}

func (w *fpWriter) writeByte(b byte) {
	if w.n == len(w.buf) {
		w.flush()
	}
	w.buf[w.n] = b
	w.n++
}

func (w *fpWriter) writeUint64(v uint64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], v)
	w.writeRaw(b[:])
}

func (w *fpWriter) writeStr(s string) {
	w.writeUint64(uint64(len(s)))
	if len(s) == 0 {
		return
	}
	if w.n+len(s) <= len(w.buf) {
		copy(w.buf[w.n:], s)
		w.n += len(s)
		return
	}
	w.flush()
	for len(s) > 0 {
		chunk := min(len(s), len(w.buf))
		copy(w.buf[:chunk], s[:chunk])
		_, _ = w.h.Write(w.buf[:chunk])
		s = s[chunk:]
	}
}

func (w *fpWriter) writeBool(v bool) {
	if v {
		w.writeByte(1)
		return
	}
	w.writeByte(0)
}

func (w *fpWriter) writeTime(t time.Time) {
	if t.IsZero() {
		w.writeByte(0)
		return
	}
	w.writeByte(1)
	var b [64]byte
	out := t.AppendFormat(b[:0], time.RFC3339Nano)
	w.writeUint64(uint64(len(out)))
	w.writeRaw(out)
}

func (w *fpWriter) writeSubject(s Subject) {
	w.writeStr(s.ID)
	w.writeStr(s.Kind)
	w.writeStr(s.Membership.Ref.ID)
	w.writeStr(s.Membership.Ref.Version)
	w.writeStr(s.Membership.TenantID)
	w.writeStr(s.Membership.SubjectID)
	w.writeTime(s.Membership.IssuedAt)
	w.writeTime(s.Membership.ExpiresAt)
	groups := canonicalGroupRefs(s.Membership.Groups)
	w.writeUint64(uint64(len(groups)))
	for _, g := range groups {
		w.writeStr(g.Source)
		w.writeStr(g.ID)
	}
}

func (w *fpWriter) writePeriod(p Period) {
	w.writeStr(p.Kind)
	w.writeTime(p.Start)
	w.writeTime(p.End)
	w.writeTime(p.Anchor)
	w.writeUint64(uint64(p.Duration))
	w.writeUint64(uint64(p.Granularity))
	w.writeStr(p.CalendarUnit)
	w.writeStr(p.TimeZone)
}

func (w *fpWriter) writeTarget(t Target) {
	w.writeStr(t.Plane)
	w.writeStr(t.Provider)
	w.writeStr(t.ResourceID)
	w.writeStr(t.Operation)
	w.writeStr(t.PoolID)
	w.writeStr(t.BillingAccount)
	w.writeStr(t.Region)
	w.writeStr(t.ModelVersion)
	w.writeStr(t.AccessPointID)
	w.writeStr(t.CallerKind)
	w.writeStr(t.ClientID)
	w.writeStr(t.ConfigurationDigest)
}

func (w *fpWriter) writeBounds(bounds Vector) {
	w.writeUint64(uint64(len(bounds)))
	if len(bounds) == 0 {
		return
	}
	var stackKeys [8]string
	var keys []string
	if len(bounds) <= len(stackKeys) {
		keys = stackKeys[:0]
	} else {
		keys = make([]string, 0, len(bounds))
	}
	for k := range bounds {
		keys = append(keys, k)
	}
	if len(keys) > 1 {
		sort.Strings(keys)
	}
	for _, k := range keys {
		w.writeStr(k)
		w.writeUint64(uint64(bounds[k]))
	}
}

func (w *fpWriter) writeBudgets(draws []BudgetDraw) {
	w.writeUint64(uint64(len(draws)))
	for _, d := range draws {
		w.writeStr(d.ID)
		w.writeStr(d.CounterID)
		w.writeStr(d.ScopeKey)
		w.writeStr(d.Partition)
		w.writeStr(d.WindowID)
		w.writeStr(d.Unit)
		w.writeStr(d.Currency)
		w.writeByte(d.Scale)
		w.writeUint64(uint64(d.Limit))
		w.writePeriod(d.Period)
		w.writeStr(d.OnUnknownCost)
		w.writeStr(d.MeteringBasis)
		w.writeUint64(uint64(len(d.Thresholds)))
		for _, th := range d.Thresholds {
			w.writeUint64(uint64(th))
		}
	}
}

func demandFingerprint(demand Demand) (string, error) {
	fw := fpWriterPool.Get().(*fpWriter)
	fw.h.Reset()
	fw.n = 0
	fw.writeBool(demand.RequireModelVersion)
	fw.writeStr(demand.Version)
	fw.writeStr(demand.Context.Version)
	fw.writeStr(demand.Context.TenantID)
	// RequestID is correlation and may change across transport retries.
	fw.writeStr(demand.Context.PrincipalID)
	fw.writeStr(demand.Context.ActorID)
	if demand.Context.MembershipSnapshotRef != nil {
		fw.writeByte(1)
		fw.writeStr(demand.Context.MembershipSnapshotRef.ID)
		fw.writeStr(demand.Context.MembershipSnapshotRef.Version)
	} else {
		fw.writeByte(0)
	}
	fw.writeStr(demand.Context.ApplicationID)
	fw.writeStr(demand.Context.ResourceID)
	fw.writeStr(demand.Context.Purpose)
	fw.writeSubject(demand.Principal)
	if demand.Actor != nil {
		fw.writeByte(1)
		fw.writeSubject(*demand.Actor)
	} else {
		fw.writeByte(0)
	}
	fw.writeStr(demand.LogicalOperationID)
	fw.writeStr(demand.AttemptID)
	parents := demand.ParentAttemptIDs
	if len(parents) > 1 && !slices.IsSorted(parents) {
		parents = slices.Clone(parents)
		sort.Strings(parents)
	}
	fw.writeUint64(uint64(len(parents)))
	for _, p := range parents {
		fw.writeStr(p)
	}
	fw.writeStr(demand.PayloadDigest)
	fw.writeTarget(demand.Target)
	fw.writeStr(demand.FundingAccountID)
	fw.writeBounds(demand.Bounds)
	fw.writeBudgets(demand.Budgets)
	fw.writeStr(demand.DiscountID)
	fw.writeUint64(uint64(demand.DiscountNum))
	fw.writeUint64(uint64(demand.DiscountDen))
	fw.flush()
	var sum [sha256.Size]byte
	fw.h.Sum(sum[:0])
	fpWriterPool.Put(fw)
	var hexBuf [sha256.Size * 2]byte
	hex.Encode(hexBuf[:], sum[:])
	return string(hexBuf[:]), nil
}

func canonicalGroupRefs(groups []GroupRef) []GroupRef {
	if len(groups) == 0 {
		return nil
	}
	if len(groups) == 1 {
		return groups
	}
	sorted := true
	for i := 1; i < len(groups); i++ {
		a, b := groups[i-1], groups[i]
		if b.Source < a.Source || (b.Source == a.Source && b.ID < a.ID) {
			sorted = false
			break
		}
	}
	if sorted {
		return groups
	}
	out := slices.Clone(groups)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Source < b.Source || (a.Source == b.Source && a.ID < b.ID)
	})
	return out
}

func addSigned64(a, b int64) (int64, bool) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, false
	}
	return a + b, true
}

func subSigned64(a, b int64) (int64, bool) {
	if (b < 0 && a > math.MaxInt64+b) || (b > 0 && a < math.MinInt64+b) {
		return 0, false
	}
	return a - b, true
}

func budgetAvailable(state budgetRecord, limit int64) (int64, error) {
	if v, ok := addSigned64(limit, state.Credited); ok {
		if v, ok = subSigned64(v, state.Debited); ok {
			if v, ok = subSigned64(v, state.Held); ok {
				if v, ok = subSigned64(v, state.Consumed); ok {
					return v, nil
				}
			}
		}
	}
	available := new(big.Int).SetInt64(limit)
	available.Add(available, big.NewInt(state.Credited))
	available.Sub(available, big.NewInt(state.Debited))
	available.Sub(available, big.NewInt(state.Held))
	available.Sub(available, big.NewInt(state.Consumed))
	if !available.IsInt64() {
		return 0, ErrQuantityOverflow
	}
	return available.Int64(), nil
}

// nextRate uses exact rational credit. A denied check returns no staged write;
// time-based refill is recomputed from the last committed acceptance.
func nextRate(tx Tx, limit RateLimit, now time.Time) (rateRecord, time.Duration, bool, error) {
	var state rateRecord
	err := tx.Get(rateKind, limit.Key, &state)
	if errors.Is(err, ErrNotFound) {
		if limit.Burst < limit.Demand {
			return rateRecord{}, 0, false, nil
		}
		return rateRecord{Shape: limit.Shape, Available: strconv.FormatInt(limit.Burst-limit.Demand, 10), At: now}, 0, true, nil
	}
	if err != nil {
		return rateRecord{}, 0, false, err
	}
	if state.Shape == limit.Shape && !state.At.IsZero() && now.Equal(state.At) {
		if avail, parseErr := strconv.ParseInt(state.Available, 10, 64); parseErr == nil && avail >= 0 && avail <= limit.Burst {
			if avail >= limit.Demand {
				return rateRecord{Shape: limit.Shape, Available: strconv.FormatInt(avail-limit.Demand, 10), At: now}, 0, true, nil
			}
			if limit.Rate == 0 || limit.Demand > limit.Burst {
				return rateRecord{}, 0, false, nil
			}
		}
	}
	credit, valid := new(big.Rat).SetString(state.Available)
	if !valid || credit.Sign() < 0 || credit.Cmp(new(big.Rat).SetInt64(limit.Burst)) > 0 || state.Shape != limit.Shape || state.At.IsZero() || now.Before(state.At) {
		return rateRecord{}, 0, false, fmt.Errorf("rate state or clock mismatch: %w", ErrConflict)
	}
	elapsed := now.Sub(state.At)
	if elapsed > 0 {
		refill := new(big.Rat).SetFrac(new(big.Int).Mul(big.NewInt(int64(elapsed)), big.NewInt(limit.Rate)), big.NewInt(int64(limit.Interval)))
		credit.Add(credit, refill)
		if credit.Cmp(new(big.Rat).SetInt64(limit.Burst)) > 0 {
			credit.SetInt64(limit.Burst)
		}
	}
	needed := new(big.Rat).SetInt64(limit.Demand)
	if credit.Cmp(needed) < 0 {
		return rateRecord{}, rateRetryAfter(credit, needed, limit), false, nil
	}
	credit.Sub(credit, needed)
	return rateRecord{Shape: limit.Shape, Available: credit.RatString(), At: now}, 0, true, nil
}

func rateRetryAfter(credit, needed *big.Rat, limit RateLimit) time.Duration {
	if limit.Rate == 0 || limit.Demand > limit.Burst {
		return 0
	}
	wait := new(big.Rat).Sub(needed, credit)
	wait.Mul(wait, new(big.Rat).SetFrac(big.NewInt(int64(limit.Interval)), big.NewInt(limit.Rate)))
	quotient, remainder := new(big.Int), new(big.Int)
	quotient.QuoRem(wait.Num(), wait.Denom(), remainder)
	if remainder.Sign() > 0 {
		quotient.Add(quotient, big.NewInt(1))
	}
	if !quotient.IsInt64() {
		return time.Duration(1<<63 - 1)
	}
	return time.Duration(quotient.Int64())
}

func (e *Engine) GetAttempt(ctx context.Context, tenant, attempt string) (AttemptInfo, error) {
	if err := e.checkTenant(tenant); err != nil {
		return AttemptInfo{}, err
	}
	var record attemptRecord
	err := e.store.View(ctx, tenant, func(tx Tx) error { return tx.Get(attemptKind, attempt, &record) })
	if err != nil {
		return AttemptInfo{}, err
	}
	return AttemptInfo{Demand: record.Demand, Plan: record.Plan, Decision: record.Decision, AdmittedAt: record.AdmittedAt, Claim: record.DispatchClaim, DispatchAt: record.DispatchAt, UnknownReason: record.UnknownReason, Actual: record.Actual, ProviderResource: record.ProviderResource, ConcurrencyReferences: record.ConcurrencyReferences}, nil
}

func (e *Engine) BudgetBalance(ctx context.Context, tenant, key string) (BudgetBalance, error) {
	if err := e.checkTenant(tenant); err != nil {
		return BudgetBalance{}, err
	}
	var record budgetRecord
	err := e.store.View(ctx, tenant, func(tx Tx) error { return tx.Get(budgetKind, key, &record) })
	if err != nil {
		return BudgetBalance{}, err
	}
	if record.PeriodKind == "rolling" || record.RollingDuration > 0 {
		if record.RollingDuration > 0 {
			p := Period{Kind: "rolling", Duration: record.RollingDuration, Granularity: record.RollingGranularity}
			if err := pruneRolling(&record, BudgetLimit{Key: record.Key, RuleID: record.RuleID, Period: &p, Limit: record.Limit}, e.clock().UTC()); err != nil {
				return BudgetBalance{}, err
			}
		} else {
			for _, rule := range e.policy.policy.Budgets {
				if rule.Period.Kind == "rolling" && ("budget:"+rule.ID == record.RuleID || rule.ID == record.RuleID) {
					p := rule.Period
					limitVal := record.Limit
					if limitVal <= 0 {
						limitVal = rule.Limit
					}
					if err := pruneRolling(&record, BudgetLimit{Key: record.Key, RuleID: record.RuleID, Period: &p, Limit: limitVal}, e.clock().UTC()); err != nil {
						return BudgetBalance{}, err
					}
					break
				}
			}
		}
	}
	available, err := budgetAvailable(record, record.Limit)
	if err != nil {
		return BudgetBalance{}, err
	}
	return BudgetBalance{Key: record.Key, RuleID: record.RuleID, MeterID: record.MeterID, Window: record.Window, Limit: record.Limit, LimitPolicy: record.LimitPolicy, Held: record.Held, Consumed: record.Consumed, Credited: record.Credited, Debited: record.Debited, Available: available, UnknownCost: record.UnknownCost}, nil
}

func (e *Engine) checkTenant(tenant string) error {
	if tenant != e.tenant {
		return fmt.Errorf("quota tenant does not match compiled policy")
	}
	return nil
}
