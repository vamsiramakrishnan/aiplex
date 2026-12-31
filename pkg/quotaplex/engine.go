package quotaplex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"time"
)

var (
	ErrDenied            = errors.New("quota admission denied")
	ErrInvalidTransition = errors.New("invalid quota lifecycle transition")
	ErrDispatchClaimed   = errors.New("quota dispatch was already claimed")
	// These conflicts let hosts report safe recovery steps without exposing
	// the active policy, supplied digest or underlying storage errors.
	ErrPolicyDigestConflict = fmt.Errorf("expected_digest does not match the active policy: %w", ErrConflict)
	ErrPolicyMeterConflict  = fmt.Errorf("policy lineage changed: restore the existing meter definitions before retrying: %w", ErrConflict)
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
	policy  *CompiledPolicy
	store   Store
	clock   func() time.Time
	tenant  string
	replica string
	crossed func(ThresholdCrossing)
	// handover is how long the policy that this one replaces stays in force.
	handover time.Duration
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

// SetReplica names the process whose calls this engine accounts for, by its ID in
// the register of replicas. If the process is lost, the calls it had dispatched
// through a BoundProvider become unknown instead of staying "dispatching" for
// ever. Call it before the engine is used.
func (e *Engine) SetReplica(id string) { e.replica = id }

// ThresholdCrossing is an alert threshold that the consumption of a budget has
// reached, with the draw of the call that reached it.
type ThresholdCrossing struct {
	TenantID string
	Draw     BudgetDraw
	Cross    ThresholdCross
}

// OnThresholdCrossed sets the function that is told when a call settled by this
// engine reaches an alert threshold. It is told once for each threshold, after the
// commit, also if the call is settled by a recovery worker or a review. It must not
// block. Call OnThresholdCrossed before the engine is used.
func (e *Engine) OnThresholdCrossed(fn func(ThresholdCrossing)) { e.crossed = fn }

func (e *Engine) reportCrossed(crossed []ThresholdCrossing) {
	if e.crossed == nil {
		return
	}
	for _, crossing := range crossed {
		e.crossed(crossing)
	}
}

type policyRecord struct {
	Reference PolicyRef `json:"reference"`
	Policy    Policy    `json:"policy"`
}

type lineageRecord struct {
	Shape string `json:"shape"`
}

type attemptRecord struct {
	Organization  string        `json:"organization,omitempty"`
	Fingerprint   string        `json:"fingerprint"`
	Demand        Demand        `json:"demand"`
	Plan          Plan          `json:"plan"`
	Decision      Decision      `json:"decision"`
	AdmittedAt    time.Time     `json:"admitted_at"`
	DispatchClaim DispatchClaim `json:"dispatch_claim"`
	DispatchAt    time.Time     `json:"dispatch_at"`
	// DispatchedBy is the replica that makes the call and has to report how it
	// ended. ReportUntil is set instead for a call that a proxy makes: after it
	// the proxy cannot report any more.
	DispatchedBy  string    `json:"dispatched_by,omitempty"`
	ReportUntil   time.Time `json:"report_until,omitzero"`
	UnknownAt     time.Time `json:"unknown_at,omitzero"`
	UnknownReason string    `json:"unknown_reason,omitempty"`
	ObservedUsage Vector    `json:"observed_usage,omitempty"`
	// EstimatedUsage and UsageBasis: see PartialUsage and provisionalUsage.
	EstimatedUsage   Vector            `json:"estimated_usage,omitempty"`
	UsageBasis       map[string]string `json:"usage_basis,omitempty"`
	SettlementDigest string            `json:"settlement_digest,omitempty"`
	Unpriced         bool              `json:"unpriced,omitempty"`
	Actual           Vector            `json:"actual,omitempty"`
	GrossActual      Vector            `json:"gross_actual,omitempty"`
	ProviderResource string            `json:"provider_resource,omitempty"`
	// ConcurrencyReferences counts live descendants sharing each permit owned
	// by this attempt. An owner whose call is over retains its permit until the
	// last child settles, aborts or is ended by its provider; other unknown
	// children continue to hold their references.
	ConcurrencyReferences map[string]int64 `json:"concurrency_references,omitempty"`
}

type rollingBucket struct {
	Start     time.Time `json:"start"`
	Consumed  int64     `json:"consumed"`
	Estimated int64     `json:"estimated,omitempty"`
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
	UnknownCost int64 `json:"unknown_cost,omitempty"`
	// Estimated counts settled requests whose consumption is provisional because
	// the provider sent no final report (see PartialUsage).
	Estimated          int64            `json:"estimated,omitempty"`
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
	AttemptID          string            `json:"attempt_id"`
	Action             string            `json:"action"`
	At                 time.Time         `json:"at"`
	Policy             PolicyRef         `json:"policy"`
	Budgets            []budgetMutation  `json:"budgets,omitempty"`
	Usage              Vector            `json:"usage,omitempty"`
	UsageBasis         map[string]string `json:"usage_basis,omitempty"`
	EventID            string            `json:"event_id,omitempty"`
	ProviderResourceID string            `json:"provider_resource_id,omitempty"`
}

// AttemptInfo is a stored snapshot for authorized recovery workers. Reading an
// admitted result never creates another dispatch claim or refunds exposure.
type AttemptInfo struct {
	Demand        Demand        `json:"demand"`
	Plan          Plan          `json:"plan"`
	Decision      Decision      `json:"decision"`
	AdmittedAt    time.Time     `json:"admitted_at"`
	Claim         DispatchClaim `json:"claim"`
	DispatchAt    time.Time     `json:"dispatch_at"`
	UnknownAt     time.Time     `json:"unknown_at,omitzero"`
	UnknownReason string        `json:"unknown_reason,omitempty"`
	ObservedUsage Vector        `json:"observed_usage,omitempty"`
	// EstimatedUsage is what the call was expected to have consumed when it ended
	// without a final usage report. It is no evidence.
	EstimatedUsage Vector `json:"estimated_usage,omitempty"`
	Unpriced       bool   `json:"unpriced,omitempty"`
	Actual         Vector `json:"actual,omitempty"`
	// UsageBasis is set if Actual is provisional, because the provider sent no
	// final report. It tells for each meter that is not certain whether its
	// quantity was observed, estimated or is unknown and counted as zero.
	UsageBasis            map[string]string `json:"usage_basis,omitempty"`
	GrossActual           Vector            `json:"gross_actual,omitempty"`
	ProviderResource      string            `json:"provider_resource,omitempty"`
	ConcurrencyReferences map[string]int64  `json:"concurrency_references,omitempty"`
}

func (r attemptRecord) info() AttemptInfo {
	return AttemptInfo{
		Demand: r.Demand, Plan: r.Plan, Decision: r.Decision, AdmittedAt: r.AdmittedAt,
		Claim: r.DispatchClaim, DispatchAt: r.DispatchAt, UnknownAt: r.UnknownAt, UnknownReason: r.UnknownReason,
		ObservedUsage: r.ObservedUsage, EstimatedUsage: r.EstimatedUsage,
		Unpriced: r.Unpriced, Actual: r.Actual, UsageBasis: r.UsageBasis, GrossActual: r.GrossActual,
		ProviderResource: r.ProviderResource, ConcurrencyReferences: r.ConcurrencyReferences,
	}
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
	// Estimated counts settled requests in the window whose consumption is
	// provisional, because the provider sent no final usage report.
	Estimated int64 `json:"estimated,omitempty"`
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
		if head.Digest == "" {
			return fmt.Errorf("first policy activation requires an empty expected_digest: %w", ErrConflict)
		}
		return ErrPolicyDigestConflict
	}
	if head.Digest != "" && (head.ID != reference.ID || reference.Revision <= head.Revision) {
		return fmt.Errorf("policy identity replacement or non-increasing revision: %w", ErrConflict)
	}
	if err := e.activateCheckPrevious(tx, head, policy); err != nil {
		return err
	}
	if p := policy.Organization; p != nil {
		if err := tx.Put(organizationEnrollmentKind, "required", p.ID); err != nil {
			return err
		}
	}
	if err := activateLineagesAndBooks(tx, lineages, policy.PriceBooks); err != nil {
		return err
	}
	if err := e.startHandover(tx, head, e.clock().UTC()); err != nil {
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
	// Meter definitions also feed rule fingerprints. Diagnose this specific
	// conflict before a dependent rule can produce a generic lineage error.
	for id, meter := range policy.Meters {
		if old, ok := previous.Policy.Meters[id]; ok && old != meter {
			return ErrPolicyMeterConflict
		}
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
	return e.store.View(ctx, e.tenant, e.CheckReadyTx)
}

// ReadyKey returns the store key inspected by CheckReadyTx so callers can
// prefetch it alongside host-level state in a single read transaction.
func (e *Engine) ReadyKey() Key {
	return Key{Kind: policyHeadKind, ID: "active"}
}

// CheckReadyTx validates policy effectiveness and that the policy is active, or being
// handed over, inside an existing read transaction.
func (e *Engine) CheckReadyTx(tx Tx) error {
	if err := policyUsableAt(e.policy.policy, e.clock().UTC()); err != nil {
		return err
	}
	if ok, err := e.inForce(tx); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("compiled policy is not active: %w", ErrConflict)
	}
	return nil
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
	update := func(tx Tx) error {
		var dec Decision
		if err := e.admitTx(tx, demand, fingerprint, resolveNow, prePlan, preErr, hasPrePlan, &dec); err != nil {
			return err
		}
		result = dec
		return nil
	}
	footprint, err := e.admissionFootprint(ctx, demand, resolveNow, prePlan, hasPrePlan && preErr == nil)
	if err != nil {
		return Decision{}, err
	}
	if err := updateKeys(ctx, e.store, e.tenant, footprint, update); err != nil {
		return Decision{}, err
	}
	return result, nil
}

// admissionFootprint lists what the admission will probably use. The callback
// checks the policy, the clock and the plan again once it holds the records.
func (e *Engine) admissionFootprint(ctx context.Context, demand Demand, now time.Time, plan Plan, planned bool) (Footprint, error) {
	footprint := attemptFootprint(demand.AttemptID, "admit")
	footprint.Own = append(footprint.Own, openAttemptKey(demand.Principal.ID, demand.AttemptID))
	footprint.Reference = []Key{e.ReadyKey(), e.HandoverKey()}
	if _, keyed := e.store.(KeyedStore); !keyed {
		return footprint, nil
	}
	if grant, ok := e.localGrantKey(now); ok {
		// The grant is lowered only after checking the budget it limits, so an
		// admission holds both until it has added to that budget.
		footprint.Shared = append(footprint.Shared, grant)
		err := e.store.View(ctx, e.tenant, func(tx Tx) error {
			_, resolved, err := e.admitResolveInTx(tx, demand, now, now, plan, nil, false)
			plan, planned = resolved, err == nil
			var denied *ResolveError
			if errors.As(err, &denied) {
				return nil
			}
			return err
		})
		if err != nil {
			return Footprint{}, err
		}
	}
	if planned {
		footprint.Shared = append(footprint.Shared, plan.counterKeys()...)
	}
	for _, parent := range demand.ParentAttemptIDs {
		footprint.Shared = append(footprint.Shared, Key{Kind: attemptKind, ID: parent})
	}
	return footprint, nil
}

// counterKeys are the shared records an attempt with this plan takes from.
func (p Plan) counterKeys() []Key {
	keys := make([]Key, 0, len(p.Budgets)+len(p.Rates)+len(p.Concurrency))
	for _, limit := range p.Budgets {
		keys = append(keys, Key{Kind: budgetKind, ID: limit.Key})
	}
	for _, limit := range p.Rates {
		keys = append(keys, Key{Kind: rateKind, ID: limit.Key})
	}
	for _, limit := range p.Concurrency {
		keys = append(keys, Key{Kind: concurrencyKind, ID: limit.Key})
	}
	return keys
}

type admissionDenial struct {
	reason     string
	budgetID   string
	retryAfter time.Duration
	shortfall  BudgetShortfall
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
	persistDenial := func(d admissionDenial) error {
		decision.Reason, decision.RetryAfter = d.reason, d.retryAfter
		decision.BudgetID, decision.Shortfall = d.budgetID, d.shortfall
		*result = decision
		return tx.Create(attemptKind, demand.AttemptID, attemptRecord{Fingerprint: fingerprint, Demand: demand, Decision: decision})
	}
	if ok, err := e.inForce(tx); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	} else if !ok {
		return persistDenial(admissionDenial{reason: ReasonPolicyInactive})
	}
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return fmt.Errorf("quota clock returned invalid accounting time")
	}
	admittedDemand, plan, err := e.admitResolveInTx(tx, demand, resolveNow, now, prePlan, preErr, hasPrePlan)
	if err != nil {
		var denied *ResolveError
		if errors.As(err, &denied) {
			return persistDenial(admissionDenial{reason: denied.Code, budgetID: denied.BudgetID})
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

func (e *Engine) admitControls(tx Tx, demand Demand, fingerprint string, plan Plan, decision Decision, now time.Time, result *Decision, persistDenial func(admissionDenial) error) error {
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
	budgets, changes, denied, err := admitBudgets(tx, plan, now)
	if err != nil {
		return err
	}
	if denied.reason != "" {
		return persistDenial(denied)
	}
	rates, rateRetry, rateAllowed, err := admitRates(tx, plan, now)
	if err != nil {
		return err
	}
	if !rateAllowed {
		return persistDenial(admissionDenial{reason: ReasonRateExhausted, retryAfter: rateRetry})
	}
	concurrency, permitOwners, concAllowed, err := admitConcurrency(tx, demand, &plan, parentHeld)
	if err != nil {
		return err
	}
	if !concAllowed {
		return persistDenial(admissionDenial{reason: ReasonConcurrencyExhausted})
	}
	return e.commitAdmitMutations(tx, demand, fingerprint, plan, decision, now, budgets, rates, concurrency, permitOwners, changes, result)
}

func admitPrefetch(tx Tx, demand Demand, plan Plan) error {
	keys := append(plan.counterKeys(), Key{Kind: ledgerKind, ID: quotaHash(demand.AttemptID, "admit")})
	for _, parent := range demand.ParentAttemptIDs {
		keys = append(keys, Key{Kind: attemptKind, ID: parent})
	}
	return tx.Prefetch(keys)
}

func admitBudgets(tx Tx, plan Plan, now time.Time) (map[string]budgetRecord, []budgetMutation, admissionDenial, error) {
	budgets := make(map[string]budgetRecord, len(plan.Budgets))
	changes := make([]budgetMutation, 0, len(plan.Budgets))
	var worst admissionDenial
	for _, limit := range plan.Budgets {
		state, err := loadBudget(tx, limit)
		if err != nil {
			return nil, nil, admissionDenial{}, err
		}
		if limit.isRolling() {
			if err := pruneRolling(&state, limit, now); err != nil {
				return nil, nil, admissionDenial{}, err
			}
		}
		if state.Credited > 0 {
			if err := checkBudgetLoanExpiry(tx, limit, now); err != nil {
				var denied *ResolveError
				if errors.As(err, &denied) {
					return nil, nil, admissionDenial{reason: denied.Code}, nil
				}
				return nil, nil, admissionDenial{}, err
			}
		}
		if limit.UnknownCost {
			state.UnknownCost, err = checkedAdd(state.UnknownCost, 1)
			if err != nil {
				return nil, nil, admissionDenial{}, err
			}
			state.Limit = limit.Limit
			state.LimitPolicy = plan.Policy
			budgets[limit.Key] = state
			continue
		}
		available, err := budgetAvailable(state, limit.Limit)
		if err != nil {
			return nil, nil, admissionDenial{}, err
		}
		if available < limit.Demand {
			retry := positiveDuration(limit.Window.End.Sub(now))
			if limit.isRolling() {
				retry = rollingRetryAfter(state, limit, available, now)
			}
			if worst.reason == "" || retry > worst.retryAfter {
				// Keep the amounts and reset from the same transaction and
				// window. A later balance read can observe a settlement or reset.
				worst = admissionDenial{reason: ReasonBudgetExhausted, budgetID: limit.BudgetID, retryAfter: retry}
				if limit.BudgetID != "" {
					worst.shortfall = BudgetShortfall{WindowID: limit.WindowID, Available: available, Reservation: limit.Demand, Held: state.Held}
				}
			}
			continue
		}
		state.Held, err = checkedAdd(state.Held, limit.Demand)
		if err != nil {
			return nil, nil, admissionDenial{}, err
		}
		state.Limit = limit.Limit
		state.LimitPolicy = plan.Policy
		budgets[limit.Key] = state
		changes = append(changes, budgetMutation{Key: limit.Key, MeterID: limit.MeterID, Held: limit.Demand})
	}
	if worst.reason != "" {
		return nil, nil, worst, nil
	}
	return budgets, changes, admissionDenial{}, nil
}

func admitRates(tx Tx, plan Plan, now time.Time) (map[string]rateRecord, time.Duration, bool, error) {
	if len(plan.Rates) == 0 {
		return nil, 0, true, nil
	}
	rates := make(map[string]rateRecord, len(plan.Rates))
	var longest time.Duration
	for _, limit := range plan.Rates {
		state, retry, allowed, err := nextRate(tx, limit, now)
		if err != nil {
			return nil, 0, false, err
		}
		if !allowed {
			if retry == 0 {
				// A demand larger than any matching burst can never fit by waiting.
				return nil, 0, false, nil
			}
			longest = max(longest, retry)
			continue
		}
		rates[limit.Key] = state
	}
	if longest > 0 {
		return nil, longest, false, nil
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
	if err := listAttempt(tx, demand.Principal.ID, demand.AttemptID); err != nil {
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
	var sum, estimated int64
	for _, b := range state.Rolling {
		sum, err = checkedAdd(sum, b.Consumed)
		if err != nil {
			return err
		}
		estimated += b.Estimated
	}
	state.Estimated = estimated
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

func demandFingerprint(demand Demand) (string, error) {
	// RequestID is correlation and may change across transport retries. Group
	// membership is a set; ordering cannot create another accounting identity.
	demand.Context.RequestID = ""
	if len(demand.ParentAttemptIDs) > 1 && !slices.IsSorted(demand.ParentAttemptIDs) {
		demand.ParentAttemptIDs = slices.Clone(demand.ParentAttemptIDs)
		sort.Strings(demand.ParentAttemptIDs)
	}
	demand.Principal.Membership.Groups = canonicalGroupRefs(demand.Principal.Membership.Groups)
	if demand.Actor != nil {
		actor := *demand.Actor
		actor.Membership.Groups = canonicalGroupRefs(actor.Membership.Groups)
		demand.Actor = &actor
	}
	raw, err := json.Marshal(demand)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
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

// maxClockSkew is how far one replica's clock may be behind another's. For a rate
// that the other has just used, no time has passed then: it gets no refill and its
// time does not go back. A clock further behind was set back, and what the rate
// allows is unknown.
const maxClockSkew = time.Second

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
	if behind := state.At.Sub(now); behind > 0 && behind <= maxClockSkew {
		now = state.At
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
	return record.info(), nil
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
	return BudgetBalance{Key: record.Key, RuleID: record.RuleID, MeterID: record.MeterID, Window: record.Window, Limit: record.Limit, LimitPolicy: record.LimitPolicy, Held: record.Held, Consumed: record.Consumed, Credited: record.Credited, Debited: record.Debited, Available: available, UnknownCost: record.UnknownCost, Estimated: record.Estimated}, nil
}

func (e *Engine) checkTenant(tenant string) error {
	if tenant != e.tenant {
		return fmt.Errorf("quota tenant does not match compiled policy")
	}
	return nil
}
