package quotaplex

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"reflect"
	"sort"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	attemptRecoveryKind = "attempt-recovery"
	// resolverLease keeps two workers from asking a provider about the same
	// attempt at once. A lease that runs out can be taken over.
	resolverLease = 30 * time.Second
	// maxRecoveryFailures bounds the examples in a report. Failed counts them all.
	maxRecoveryFailures = 16
)

// TrustedRecoveryResolver may read the status/usage of one already submitted,
// pinned native resource. It must never replay submission or other provider
// writes. Nil evidence means terminal usage is not yet known. A host configures
// and authorizes this implementation; arbitrary API callers cannot choose it.
type TrustedRecoveryResolver interface {
	Resolve(context.Context, AttemptInfo) (*TerminalEvidence, error)
}

type TrustedRecoveryResolverFunc func(context.Context, AttemptInfo) (*TerminalEvidence, error)

func (f TrustedRecoveryResolverFunc) Resolve(ctx context.Context, attempt AttemptInfo) (*TerminalEvidence, error) {
	if f == nil {
		return nil, fmt.Errorf("trusted recovery resolver is unavailable")
	}
	return f(ctx, attempt)
}

// RecoveryPage is a bounded scan checkpoint. AfterID is the NextAfterID of the
// preceding page of the same operation and has no other meaning. Pages are
// different snapshots; reset the cursor after Done and periodically rescan for
// records inserted before the cursor.
type RecoveryPage struct {
	TenantID string `json:"tenant_id"`
	AfterID  string `json:"after_id,omitempty"`
	Limit    int    `json:"limit"`
}

type RecoveryFailure struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

// RecoveryReport contains bounded operational metadata, never provider payloads,
// credentials or raw transport errors. A failed item does not stop later IDs.
type RecoveryReport struct {
	Scanned     int               `json:"scanned"`
	Settled     int               `json:"settled"`
	Pending     int               `json:"pending"`
	Deferred    int               `json:"deferred"`
	Failed      int               `json:"failed"`
	Aborted     int               `json:"aborted"`
	Abandoned   int               `json:"abandoned,omitempty"`
	Returned    int               `json:"returned"`
	NextAfterID string            `json:"next_after_id,omitempty"`
	Done        bool              `json:"done"`
	Failures    []RecoveryFailure `json:"failures,omitempty"`
	// Unknown summarizes the scanned attempts still in the unknown state
	// after this page. Only RecoverAttempts sets it; it is never nil there,
	// so "none" is distinguishable from "not computed".
	Unknown *UnknownExposure `json:"unknown,omitempty"`
	// Backlog summarizes the scanned usage events that still wait to be settled
	// after this page. Only RunOnce sets it, whenever it could read the page.
	Backlog *EvidenceBacklog `json:"backlog,omitempty"`
}

// Progress reports whether the page changed anything, so that going on with the
// next page at once is worth it.
func (r RecoveryReport) Progress() bool {
	return r.Settled+r.Aborted+r.Abandoned+r.Returned > 0
}

// Merge adds the next page of the same operation, so that the report covers all
// pages from the first one to NextAfterID.
func (r *RecoveryReport) Merge(next RecoveryReport) {
	r.Scanned += next.Scanned
	r.Settled += next.Settled
	r.Pending += next.Pending
	r.Deferred += next.Deferred
	r.Failed += next.Failed
	r.Aborted += next.Aborted
	r.Abandoned += next.Abandoned
	r.Returned += next.Returned
	r.NextAfterID, r.Done = next.NextAfterID, next.Done
	r.Failures = append(r.Failures, next.Failures[:min(len(next.Failures), maxRecoveryFailures-len(r.Failures))]...)
	if next.Unknown != nil {
		if r.Unknown == nil {
			r.Unknown = newUnknownExposure(next.Unknown.AsOf)
		}
		r.Unknown.Merge(*next.Unknown)
	}
	if next.Backlog != nil {
		if r.Backlog == nil {
			r.Backlog = &EvidenceBacklog{}
		}
		r.Backlog.Merge(*next.Backlog)
	}
}

// EvidenceBacklog summarizes accepted usage that is not settled yet. The calls it
// belongs to have ended, but still hold their budget and permits.
type EvidenceBacklog struct {
	AsOf             time.Time  `json:"as_of"`
	Events           int        `json:"events"`
	OldestAcceptedAt *time.Time `json:"oldest_accepted_at,omitempty"`
	// UndatedEvents were listed by release 2.2, which did not note when. The
	// oldest age is unknown while there are any.
	UndatedEvents int `json:"undated_events,omitempty"`
	// Failing counts the events whose settlement has failed so far, by the code of
	// the last error. They are tried again after a growing delay.
	Failing map[string]int `json:"failing,omitempty"`
}

func (b *EvidenceBacklog) add(event terminalPendingRecord) {
	b.Events++
	if event.LastErrorCode != "" {
		b.fail(event.LastErrorCode, 1)
	}
	if !validAccountingTime(event.AcceptedAt) {
		b.UndatedEvents++
		return
	}
	if at := event.AcceptedAt.UTC(); b.OldestAcceptedAt == nil || at.Before(*b.OldestAcceptedAt) {
		b.OldestAcceptedAt = &at
	}
}

func (b *EvidenceBacklog) fail(code string, events int) {
	if b.Failing == nil {
		b.Failing = map[string]int{}
	}
	b.Failing[code] += events
}

// Merge adds a later page or another tenant.
func (b *EvidenceBacklog) Merge(o EvidenceBacklog) {
	if o.AsOf.After(b.AsOf) {
		b.AsOf = o.AsOf
	}
	for code, events := range o.Failing {
		b.fail(code, events)
	}
	b.Events += o.Events
	b.UndatedEvents += o.UndatedEvents
	if o.OldestAcceptedAt != nil && (b.OldestAcceptedAt == nil || o.OldestAcceptedAt.Before(*b.OldestAcceptedAt)) {
		at := *o.OldestAcceptedAt
		b.OldestAcceptedAt = &at
	}
}

// OldestAge is how long the oldest event has waited. It is unknown (false) when
// nothing waits or when an event is undated.
func (b *EvidenceBacklog) OldestAge() (time.Duration, bool) {
	if b == nil || b.UndatedEvents > 0 || b.OldestAcceptedAt == nil {
		return 0, false
	}
	return max(0, b.AsOf.Sub(*b.OldestAcceptedAt)), true
}

// UnknownExposure summarizes attempts that were dispatched and whose outcome
// QuotaPlex never learned (state "unknown"). They keep holding budget until
// terminal evidence or a reviewed reconciliation settles them. Exposure is
// reported per meter and unit and is never folded into one cost. An amount
// that cannot be computed is counted in UncomputedAttempts and makes the
// meter's Quantity unknown (null), never 0.
type UnknownExposure struct {
	AsOf             time.Time  `json:"as_of"`
	Attempts         int        `json:"attempts"`
	OldestDispatchAt *time.Time `json:"oldest_dispatch_at,omitempty"`
	// UndatedAttempts are unknown attempts without a valid dispatch time; the
	// oldest age is then unknown.
	UndatedAttempts int `json:"undated_attempts,omitempty"`
	// Unreadable counts scanned attempt records that could not be decoded or
	// validated. Their state and exposure are unknown, so the summary is
	// incomplete while it is nonzero.
	Unreadable int `json:"unreadable,omitempty"`
	// Unaudited is set until the first audit after an upgrade has looked for
	// attempts of the earlier release. Some may be missing here until then.
	Unaudited bool           `json:"unaudited,omitempty"`
	Exposure  []HeldExposure `json:"exposure"`
}

// HeldExposure is the admitted bound (the most the attempts may have
// consumed) on one meter. Quantity is set only when every contributing amount
// is known and the sum fits; otherwise it is null and KnownPart is a lower
// bound. A MeterID or Unit of "" means the attempt's plan did not identify it.
type HeldExposure struct {
	MeterID            string `json:"meter_id"`
	Unit               string `json:"unit"`
	Currency           string `json:"currency,omitempty"`
	Scale              uint8  `json:"scale,omitempty"`
	Quantity           *int64 `json:"quantity"`
	KnownPart          int64  `json:"known_part"`
	UncomputedAttempts int    `json:"uncomputed_attempts"`
	Overflow           bool   `json:"overflow,omitempty"`
	Attempts           int    `json:"attempts"`
}

// String renders one exposure for operators. An unknown amount reads
// "unknown", with the known lower bound and the reason.
func (h HeldExposure) String() string {
	name, unit := h.MeterID, h.Unit
	if name == "" {
		name = "unknown meter"
	}
	switch unit {
	case "":
		unit = "(unknown unit)"
	case "money":
		currency := h.Currency
		if currency == "" {
			currency = "unknown currency"
		}
		unit = fmt.Sprintf("%s minor units (scale %d)", currency, h.Scale)
	}
	if h.Quantity != nil {
		return fmt.Sprintf("%s: %d %s", name, *h.Quantity, unit)
	}
	var reasons []string
	if h.UncomputedAttempts > 0 {
		reasons = append(reasons, fmt.Sprintf("%d attempt(s) not computable", h.UncomputedAttempts))
	}
	if h.Overflow {
		reasons = append(reasons, "sum overflows")
	}
	return fmt.Sprintf("%s: unknown (known part %d %s; %s)", name, h.KnownPart, unit, strings.Join(reasons, ", "))
}

func (h HeldExposure) key() [4]string {
	return [4]string{h.MeterID, h.Unit, h.Currency, fmt.Sprint(h.Scale)}
}

// Complete reports whether count, age and every exposure amount are known.
func (u *UnknownExposure) Complete() bool {
	if u == nil || u.Unaudited || u.Unreadable > 0 || u.UndatedAttempts > 0 {
		return false
	}
	for _, e := range u.Exposure {
		if e.Quantity == nil {
			return false
		}
	}
	return true
}

// OldestAge is AsOf minus the oldest dispatch time. It is unknown (false)
// when there are no unknown attempts, when one is undated, or when the as-of
// time is missing.
func (u *UnknownExposure) OldestAge() (time.Duration, bool) {
	if u == nil || u.Attempts == 0 || u.UndatedAttempts > 0 || u.OldestDispatchAt == nil || !validAccountingTime(u.AsOf) {
		return 0, false
	}
	age := u.AsOf.Sub(*u.OldestDispatchAt)
	if age < 0 {
		age = 0
	}
	return age, true
}

// Merge adds another summary (a later page, or another tenant). The later
// as-of time is kept. Sums that would overflow keep their lower bound and
// become unknown.
func (u *UnknownExposure) Merge(o UnknownExposure) {
	if o.AsOf.After(u.AsOf) {
		u.AsOf = o.AsOf
	}
	u.Attempts += o.Attempts
	u.UndatedAttempts += o.UndatedAttempts
	u.Unreadable += o.Unreadable
	u.Unaudited = u.Unaudited || o.Unaudited
	if o.OldestDispatchAt != nil && (u.OldestDispatchAt == nil || o.OldestDispatchAt.Before(*u.OldestDispatchAt)) {
		at := *o.OldestDispatchAt
		u.OldestDispatchAt = &at
	}
	for _, e := range o.Exposure {
		u.add(e)
	}
	u.normalize()
}

func (u *UnknownExposure) add(e HeldExposure) {
	for i := range u.Exposure {
		current := &u.Exposure[i]
		if current.key() != e.key() {
			continue
		}
		sum, err := checkedAdd(current.KnownPart, e.KnownPart)
		if err != nil {
			current.Overflow = true
		} else {
			current.KnownPart = sum
		}
		current.Overflow = current.Overflow || e.Overflow
		current.UncomputedAttempts += e.UncomputedAttempts
		current.Attempts += e.Attempts
		return
	}
	e.Quantity = nil
	u.Exposure = append(u.Exposure, e)
}

// normalize sorts entries and derives Quantity from the known part.
func (u *UnknownExposure) normalize() {
	if u.Exposure == nil {
		u.Exposure = []HeldExposure{}
	}
	for i := range u.Exposure {
		e := &u.Exposure[i]
		e.Quantity = nil
		if e.UncomputedAttempts == 0 && !e.Overflow {
			q := e.KnownPart
			e.Quantity = &q
		}
	}
	sort.Slice(u.Exposure, func(i, j int) bool {
		a, b := u.Exposure[i].key(), u.Exposure[j].key()
		for k := range a {
			if a[k] != b[k] {
				return a[k] < b[k]
			}
		}
		return false
	})
}

// addAttempt counts one attempt in the unknown state.
func (u *UnknownExposure) addAttempt(attempt attemptRecord) {
	u.Attempts++
	if validAccountingTime(attempt.DispatchAt) {
		at := attempt.DispatchAt.UTC()
		if u.OldestDispatchAt == nil || at.Before(*u.OldestDispatchAt) {
			u.OldestDispatchAt = &at
		}
	} else {
		u.UndatedAttempts++
	}
	for _, e := range attemptExposure(attempt) {
		u.add(e)
	}
	u.normalize()
}

// attemptExposure lists one attempt's admitted bounds per meter. A bound on an
// undeclared meter, a negative bound, a plan without bounds and a cost that
// was admitted unpriced (on_unknown_cost allow_and_flag) are uncomputed.
func attemptExposure(attempt attemptRecord) []HeldExposure {
	out := map[[4]string]HeldExposure{}
	known := func(e HeldExposure, quantity int64) {
		e.Attempts, e.KnownPart = 1, quantity
		out[e.key()] = e
	}
	unknown := func(e HeldExposure) {
		e.Attempts, e.UncomputedAttempts, e.KnownPart = 1, 1, 0
		out[e.key()] = e
	}
	plan := attempt.Plan
	if len(plan.Bounds) == 0 {
		unknown(HeldExposure{})
	}
	for id, quantity := range plan.Bounds {
		meter, ok := plan.Meters[id]
		if !ok || meter.Unit == "" {
			unknown(HeldExposure{MeterID: id})
			continue
		}
		e := HeldExposure{MeterID: id, Unit: meter.Unit, Currency: meter.Currency, Scale: meter.Scale}
		if quantity < 0 {
			unknown(e)
			continue
		}
		known(e, quantity)
	}
	for _, limit := range plan.Budgets {
		if !limit.UnknownCost {
			continue
		}
		var draw *BudgetDraw
		for i := range attempt.Demand.Budgets {
			if attempt.Demand.Budgets[i].ID == limit.BudgetID {
				draw = &attempt.Demand.Budgets[i]
			}
		}
		if draw == nil {
			unknown(HeldExposure{Unit: "money"})
			continue
		}
		matched := false
		for id, meter := range plan.Meters {
			if meter.Unit != "money" || meter.Currency != draw.Currency || meter.Scale != draw.Scale {
				continue
			}
			matched = true
			e := HeldExposure{MeterID: id, Unit: "money", Currency: meter.Currency, Scale: meter.Scale}
			// Admission can flag the cost unknown while still holding a money
			// bound: PriceUsage skips billable meters bounded at 0, but
			// drawCostPriced requires a price for every billable bounded meter.
			// The bound is then only a known part, never an exact amount.
			if quantity, bounded := plan.Bounds[id]; bounded && quantity >= 0 {
				e.Attempts, e.UncomputedAttempts, e.KnownPart = 1, 1, quantity
				out[e.key()] = e
			} else {
				unknown(e)
			}
		}
		if !matched {
			unknown(HeldExposure{Unit: "money", Currency: draw.Currency, Scale: draw.Scale})
		}
	}
	entries := make([]HeldExposure, 0, len(out))
	for _, e := range out {
		entries = append(entries, e)
	}
	return entries
}

func newUnknownExposure(at time.Time) *UnknownExposure {
	return &UnknownExposure{AsOf: at, Exposure: []HeldExposure{}}
}

type Recovery struct {
	engine                      *Engine
	resolver                    TrustedRecoveryResolver
	clientDisconnectSettleAfter time.Duration
	unknownAutoExpireAfter      time.Duration
	onAutoReconciled            func(ctx context.Context, reason string)
}

func NewRecovery(engine *Engine, resolver TrustedRecoveryResolver) (*Recovery, error) {
	if engine == nil {
		return nil, fmt.Errorf("quota engine is required")
	}
	if resolver != nil {
		value := reflect.ValueOf(resolver)
		if (value.Kind() == reflect.Pointer || value.Kind() == reflect.Func) && value.IsNil() {
			return nil, fmt.Errorf("recovery resolver is nil")
		}
	}
	return &Recovery{engine: engine, resolver: resolver}, nil
}

// SetAutoResolution lets unknown attempts end by age: those whose client
// disconnected after the first duration, any other after the second. The second also
// ends the attempts whose call the provider ended, without a wait. They are
// settled with what is known about their consumption (see PartialUsage) and marked
// as provisional. A zero duration disables a rule. Without one, an attempt keeps
// its hold until evidence or a reviewed reconciliation settles it.
func (r *Recovery) SetAutoResolution(clientDisconnectAfter, unknownExpireAfter time.Duration, onAutoReconciled func(ctx context.Context, reason string)) {
	if r == nil {
		return
	}
	r.clientDisconnectSettleAfter = clientDisconnectAfter
	r.unknownAutoExpireAfter = unknownExpireAfter
	r.onAutoReconciled = onAutoReconciled
}

func (r *Recovery) scan(ctx context.Context, page RecoveryPage, kind string) ([]Record, RecoveryReport, error) {
	return r.scanNamespace(ctx, page, kind, page.TenantID)
}

func (r *Recovery) checkPage(page RecoveryPage) error {
	if err := r.engine.checkTenant(page.TenantID); err != nil {
		return err
	}
	if page.Limit < 1 || page.Limit > MaxTransactionRecords || policyText(page.AfterID, true) != nil {
		return fmt.Errorf("bounded recovery page is required")
	}
	return nil
}

func (r *Recovery) scanNamespace(ctx context.Context, page RecoveryPage, kind, namespace string) ([]Record, RecoveryReport, error) {
	if err := r.checkPage(page); err != nil {
		return nil, RecoveryReport{}, err
	}
	var records []Record
	err := r.engine.store.View(ctx, namespace, func(tx Tx) error {
		records = nil
		var err error
		records, err = tx.Scan(kind, page.AfterID, page.Limit)
		return err
	})
	if err != nil {
		return nil, RecoveryReport{}, err
	}
	return records, RecoveryReport{Done: len(records) < page.Limit, NextAfterID: page.AfterID}, nil
}

func recoveryFailure(report *RecoveryReport, id string, err error) {
	report.Failed++
	report.Pending++
	if len(report.Failures) < maxRecoveryFailures {
		report.Failures = append(report.Failures, RecoveryFailure{ID: id, Code: settlementErrorCode(err)})
	}
}

// settleWorkers is how many events of a page are settled at the same time, on a
// store that can commit several settlements together.
const settleWorkers = 16

// RunOnce settles one page of accepted usage that could not be settled when the
// call ended. An event that fails keeps its evidence and holds and is due again
// after a growing delay, so it does not hold up the others. Callers bound the
// time; what is left when it runs out stays on the list for the next round.
func (r *Recovery) RunOnce(ctx context.Context, page RecoveryPage) (RecoveryReport, error) {
	records, report, err := r.scan(ctx, page, terminalPendingKind)
	if err != nil {
		return report, err
	}
	now := r.engine.clock().UTC()
	if !validAccountingTime(now) {
		return report, fmt.Errorf("valid quota clock required")
	}
	report.Backlog = &EvidenceBacklog{AsOf: now}
	due := make([]terminalPendingRecord, 0, len(records))
	for _, record := range records {
		report.Scanned++
		report.NextAfterID = record.ID
		var event terminalPendingRecord
		if err := DecodeStoreValue(record.Value, &event); err != nil || event.EventID != record.ID {
			event = terminalPendingRecord{EventID: record.ID}
		}
		if now.Before(event.NextAttemptAt) {
			report.Deferred++
			report.Pending++
			report.Backlog.add(event)
			continue
		}
		due = append(due, event)
	}
	for i, outcome := range r.settleEvents(ctx, page.TenantID, due) {
		switch {
		case outcome.err == nil && outcome.ack.Status == UsageSettled:
			report.Settled++
			continue
		case errors.Is(outcome.err, ErrRecoveryDeferred):
			report.Deferred++
			report.Pending++
		case outcome.err != nil:
			due[i].LastErrorCode = settlementErrorCode(outcome.err)
			recoveryFailure(&report, due[i].EventID, outcome.err)
		default:
			report.Pending++
		}
		report.Backlog.add(due[i])
	}
	return report, ctx.Err()
}

type settledEvent struct {
	ack UsageAcknowledgement
	err error
}

// settleEvents settles the events in random order: replicas that read the same
// page then rarely wait for each other over the same event.
func (r *Recovery) settleEvents(ctx context.Context, tenant string, events []terminalPendingRecord) []settledEvent {
	outcomes := make([]settledEvent, len(events))
	var group errgroup.Group
	group.SetLimit(1)
	if _, keyed := r.engine.store.(KeyedStore); keyed {
		group.SetLimit(settleWorkers)
	}
	for _, i := range mathrand.Perm(len(events)) {
		group.Go(func() error {
			if ctx.Err() != nil {
				outcomes[i].err = ErrRecoveryDeferred
				return nil
			}
			outcomes[i].ack, outcomes[i].err = r.engine.processTerminal(ctx, tenant, events[i])
			return nil
		})
	}
	_ = group.Wait()
	return outcomes
}

type attemptRecoveryRecord struct {
	AttemptID     string    `json:"attempt_id"`
	Generation    uint64    `json:"generation"`
	Attempts      uint64    `json:"attempts"`
	LeaseOwner    string    `json:"lease_owner,omitempty"`
	LeaseUntil    time.Time `json:"lease_until,omitempty"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitempty"`
	LastErrorCode string    `json:"last_error_code,omitempty"`
}

// Lease expiry permits takeover. It is the committed generation change
// that fences a late worker, including after the next worker has finished.
func (a attemptRecoveryRecord) ownedLease(tx Tx, id string) (attemptRecoveryRecord, error) {
	var current attemptRecoveryRecord
	if err := tx.Get(attemptRecoveryKind, id, &current); err != nil {
		return attemptRecoveryRecord{}, err
	}
	if a.AttemptID != id || current.AttemptID != id || a.LeaseOwner == "" || current.LeaseOwner != a.LeaseOwner || current.Generation != a.Generation {
		return attemptRecoveryRecord{}, ErrRecoveryLeaseLost
	}
	return current, nil
}

// abandonedAfter is longer than any supported call takes. It catches what the other
// rules of abandon cannot see, such as the calls of release 2.2, which did not
// record who made them.
const abandonedAfter = 24 * time.Hour

// RecoverAttempts looks after one page of the attempts that still hold budget or
// permits. Uncertain provider work is never treated as unused: an attempt whose
// call was lost becomes unknown and keeps its hold until evidence, a reviewed
// reconciliation or the configured automatic resolution settles it. Only an
// admission that was never dispatched, and no longer can be, is released.
func (r *Recovery) RecoverAttempts(ctx context.Context, page RecoveryPage) (RecoveryReport, error) {
	if err := r.checkPage(page); err != nil {
		return RecoveryReport{}, err
	}
	open, err := r.engine.openAttempts(ctx, page.TenantID, page.AfterID, page.Limit)
	if err != nil {
		return RecoveryReport{}, err
	}
	report := RecoveryReport{Done: open.done, NextAfterID: page.AfterID}
	now := r.engine.clock().UTC()
	if !validAccountingTime(now) {
		return report, fmt.Errorf("valid quota clock required")
	}
	report.Unknown = newUnknownExposure(now)
	report.Unknown.Unaudited = !open.audited
	running := r.engine.runningReplicas(ctx, open.attempts)
	var stale []openAttempt
	for i := range open.attempts {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		attempt := &open.attempts[i]
		report.Scanned++
		report.NextAfterID = attempt.entry
		switch {
		case attempt.stale():
			stale = append(stale, *attempt)
		case attempt.err != nil:
			report.Unknown.Unreadable++
			recoveryFailure(&report, attempt.id, attempt.err)
		default:
			r.recoverAttempt(ctx, page.TenantID, attempt, running, &report)
		}
	}
	return report, r.engine.relist(ctx, page.TenantID, stale)
}

// recoverAttempt moves one open attempt on if it can. An attempt that stays
// unknown is counted with its exposure.
func (r *Recovery) recoverAttempt(ctx context.Context, tenant string, attempt *openAttempt, running replicaSet, report *RecoveryReport) {
	now := report.Unknown.AsOf
	switch attempt.Decision.State {
	case "admitted":
		aborted, err := r.abortExpiredAdmission(ctx, tenant, attempt.id)
		switch {
		case errors.Is(err, ErrInvalidTransition), errors.Is(err, ErrDispatchClaimed):
			report.Pending++ // dispatched in the meantime
		case err != nil:
			recoveryFailure(report, attempt.id, err)
		case aborted:
			report.Aborted++
		default:
			report.Pending++
		}
		return
	case "dispatching", "unknown":
	default:
		report.Unknown.Unreadable++
		recoveryFailure(report, attempt.id, ErrConflict)
		return
	}
	settled := false
	switch {
	case attempt.hasIdlePermit():
		// The next pass goes on with the usage.
		if err := r.engine.releaseIdlePermits(ctx, tenant, attempt.id); err != nil {
			recoveryFailure(report, attempt.id, err)
		} else {
			report.Pending++
		}
	case attempt.evidence != nil:
		// Accepted usage settles the attempt and nothing else may. RunOnce does
		// that; doing it here too covers an event that is not on its list.
		if now.Before(attempt.evidence.NextAttemptAt) {
			report.Pending++
			report.Deferred++
			break
		}
		ack, err := r.engine.processTerminal(ctx, tenant, *attempt.evidence)
		settled = report.settled(attempt.id, ack, err)
	case r.resolver != nil && attempt.ProviderResource != "":
		ack, err := r.resolveAttempt(ctx, tenant, attempt.id)
		settled = report.settled(attempt.id, ack, err)
	case attempt.Decision.State == "dispatching":
		r.abandon(ctx, attempt, running, report)
	default:
		settled = r.expireUnknown(ctx, tenant, attempt, report)
	}
	if !settled && attempt.Decision.State == "unknown" {
		report.Unknown.addAttempt(attempt.attemptRecord)
	}
}

// settled counts the outcome of a settlement and reports whether it happened.
func (r *RecoveryReport) settled(attempt string, ack UsageAcknowledgement, err error) bool {
	switch {
	case errors.Is(err, ErrRecoveryDeferred):
		r.Pending++
		r.Deferred++
	case err != nil:
		recoveryFailure(r, attempt, err)
	case ack.Status == UsageSettled:
		r.Settled++
		return true
	default:
		r.Pending++
	}
	return false
}

// abandon moves a dispatched attempt to unknown if nobody can report its outcome
// any more: the replica that made the call is gone, or the time in which a proxy
// may report has passed. The provider may still have done the work, so the hold
// stays. A report that does arrive later replaces the assumed reason, or settles
// the attempt.
func (r *Recovery) abandon(ctx context.Context, attempt *openAttempt, running replicaSet, report *RecoveryReport) {
	report.Pending++
	now := report.Unknown.AsOf
	var reason string
	switch {
	case attempt.DispatchedBy != "" && running.lost(attempt.DispatchedBy):
		reason = unknownReplicaLost
	case !attempt.ReportUntil.IsZero() && !now.Before(attempt.ReportUntil),
		now.Sub(attempt.DispatchAt) >= abandonedAfter: // also without a dispatch time
		reason = unknownAbandoned
	default:
		return
	}
	changed, err := r.engine.markUnknown(ctx, attempt.DispatchClaim, reason, PartialUsage{})
	if errors.Is(err, ErrInvalidTransition) || (err == nil && !changed) {
		return // it ended, or became unknown, in the meantime
	}
	if err != nil {
		report.Pending--
		recoveryFailure(report, attempt.id, err)
		return
	}
	report.Abandoned++
	attempt.Decision.State, attempt.UnknownAt, attempt.UnknownReason = "unknown", now, reason
}

// expireUnknown settles an attempt that has been unknown for as long as the
// operator allows, with what is known about its consumption. It reports whether
// the attempt is settled.
func (r *Recovery) expireUnknown(ctx context.Context, tenant string, attempt *openAttempt, report *RecoveryReport) bool {
	label := r.expired(attempt.attemptRecord, report.Unknown.AsOf)
	if label == "" {
		report.Pending++
		return false
	}
	usage, basis := provisionalUsage(attempt.attemptRecord)
	result, err := r.engine.settle(ctx, Settlement{
		TenantID:           tenant,
		AttemptID:          attempt.id,
		EventID:            quotaHash(attempt.id, "auto-reconcile", label),
		Claim:              attempt.DispatchClaim,
		Usage:              usage,
		ProviderResourceID: attempt.ProviderResource,
		ModelVersion:       attempt.Demand.Target.ModelVersion,
	}, settlementTerms{basis: basis})
	if err != nil {
		recoveryFailure(report, attempt.id, err)
		return false
	}
	report.Settled++
	if r.onAutoReconciled != nil && !result.repeated { // else another replica reports it
		r.onAutoReconciled(ctx, label)
	}
	return true
}

// expired returns the configured rule that ends the wait for this attempt, or "".
// A batch still waits for its results, and usage of a model that differs from the
// admitted one has no known price: neither ends by age.
func (r *Recovery) expired(attempt attemptRecord, now time.Time) string {
	switch attempt.UnknownReason {
	case UnknownAwaitingResults, UnknownModelMismatch, UnknownModelChanged:
		return ""
	}
	since := attempt.UnknownAt
	if since.IsZero() {
		since = attempt.DispatchAt
	}
	if attempt.DispatchClaim.Fence == 0 || !validAccountingTime(since) {
		return ""
	}
	age := now.Sub(since)
	switch {
	case attempt.UnknownReason == UnknownProviderEnded && r.unknownAutoExpireAfter > 0:
		return UnknownProviderEnded // no report can follow, and the call does not run any more
	case attempt.UnknownReason == UnknownClientDisconnected && r.clientDisconnectSettleAfter > 0 && age >= r.clientDisconnectSettleAfter:
		return "client_disconnected"
	case r.unknownAutoExpireAfter > 0 && age >= r.unknownAutoExpireAfter:
		return "unknown_expired"
	}
	return ""
}

func (r *Recovery) abortExpiredAdmission(ctx context.Context, tenant, id string) (bool, error) {
	now := r.engine.clock().UTC()
	if !validAccountingTime(now) {
		return false, fmt.Errorf("valid quota clock required")
	}
	expired := false
	err := r.engine.store.View(ctx, tenant, func(tx Tx) error {
		expired = false
		var attempt attemptRecord
		if err := tx.Get(attemptKind, id, &attempt); err != nil {
			return err
		}
		if attempt.Decision.State != "admitted" || attempt.DispatchClaim.Fence != 0 {
			return ErrInvalidTransition
		}
		if attempt.Demand.AttemptID != id || attempt.Decision.TenantID != tenant {
			return ErrConflict
		}
		expired = !membershipValidAt(attempt.Demand.Principal.Membership, now) || (attempt.Demand.Actor != nil && !membershipValidAt(attempt.Demand.Actor.Membership, now))
		for _, budget := range attempt.Plan.Budgets {
			if budget.isRolling() {
				if !now.Before(attempt.AdmittedAt) && rollingReservationExpired(budget, attempt.AdmittedAt, now) {
					expired = true
				}
				continue
			}
			if !now.Before(budget.Window.End) {
				expired = true
			}
		}
		var pinned policyRecord
		if err := tx.Get(policyKind, quotaHash(attempt.Plan.Policy.ID, attempt.Plan.Policy.Revision), &pinned); err != nil {
			return err
		}
		if pinned.Reference != attempt.Plan.Policy {
			return ErrConflict
		}
		if !pinned.Policy.ExpiresAt.IsZero() && !now.Before(pinned.Policy.ExpiresAt) {
			expired = true
		}
		return nil
	})
	if err != nil || !expired {
		return false, err
	}
	if err := r.engine.Abort(ctx, tenant, id); err != nil {
		return false, err
	}
	return true, nil
}

func (r *Recovery) acquireAttempt(ctx context.Context, tenant, id string) (attemptRecoveryRecord, AttemptInfo, error) {
	// A random owner identifies this process invocation; generation fences retries.
	owner, err := randomRecoveryNonce()
	if err != nil {
		return attemptRecoveryRecord{}, AttemptInfo{}, err
	}
	var state attemptRecoveryRecord
	var info AttemptInfo
	footprint := Footprint{Own: []Key{{Kind: attemptKind, ID: id}, {Kind: attemptRecoveryKind, ID: id}}}
	err = updateKeys(ctx, r.engine.store, tenant, footprint, func(tx Tx) error {
		state = attemptRecoveryRecord{}
		info = AttemptInfo{}
		var attempt attemptRecord
		if err := tx.Get(attemptKind, id, &attempt); err != nil {
			return err
		}
		if attempt.Decision.State != "dispatching" && attempt.Decision.State != "unknown" {
			return ErrInvalidTransition
		}
		if attempt.ProviderResource == "" || attempt.DispatchClaim.Fence == 0 || attempt.Demand.AttemptID != id || attempt.Decision.TenantID != tenant {
			return ErrConflict
		}
		if err := tx.Get(attemptRecoveryKind, id, &state); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if state.AttemptID != "" && state.AttemptID != id {
			return ErrConflict
		}
		// As for terminal work, a lock wait cannot consume the new lease.
		now := r.engine.clock().UTC()
		if !validAccountingTime(now) {
			return fmt.Errorf("valid quota clock required")
		}
		if now.Before(state.NextAttemptAt) || (state.LeaseOwner != "" && now.Before(state.LeaseUntil)) {
			return ErrRecoveryDeferred
		}
		if state.Generation == ^uint64(0) || state.Attempts == ^uint64(0) {
			return ErrQuantityOverflow
		}
		state.AttemptID = id
		state.Generation++
		state.Attempts++
		state.LeaseOwner, state.LeaseUntil = owner, now.Add(resolverLease)
		if err := tx.Put(attemptRecoveryKind, id, state); err != nil {
			return err
		}
		info = attempt.info()
		return nil
	})
	return state, info, err
}

// resolveAttempt asks the resolver once and books what it learned. The answer
// counts only while this worker still owns the lease it took before asking.
func (r *Recovery) resolveAttempt(ctx context.Context, tenant, id string) (UsageAcknowledgement, error) {
	lease, info, err := r.acquireAttempt(ctx, tenant, id)
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	evidence, resolveErr := r.resolver.Resolve(ctx, info)
	var ack UsageAcknowledgement
	if resolveErr == nil && evidence != nil {
		if evidence.Settlement.TenantID != tenant || evidence.Settlement.AttemptID != id || evidence.Settlement.Claim != info.Claim || evidence.Settlement.ProviderResourceID != info.ProviderResource || evidence.ConfigurationDigest != info.Demand.Target.ConfigurationDigest {
			resolveErr = ErrConflict
		} else if ack, resolveErr = r.engine.completeTerminal(ctx, *evidence, &lease); errors.Is(resolveErr, ErrRecoveryLeaseLost) {
			return ack, resolveErr
		}
	}
	code := ack.LastErrorCode
	if resolveErr != nil {
		code = settlementErrorCode(resolveErr)
	}
	return ack, errors.Join(resolveErr, r.releaseAttempt(ctx, tenant, lease, code))
}

func (r *Recovery) releaseAttempt(ctx context.Context, tenant string, lease attemptRecoveryRecord, code string) error {
	now := r.engine.clock().UTC()
	if !validAccountingTime(now) {
		return fmt.Errorf("valid quota clock required")
	}
	footprint := Footprint{Own: []Key{{Kind: attemptRecoveryKind, ID: lease.AttemptID}}}
	return updateKeys(ctx, r.engine.store, tenant, footprint, func(tx Tx) error {
		current, err := lease.ownedLease(tx, lease.AttemptID)
		if err != nil {
			return err
		}
		current.LeaseOwner, current.LeaseUntil = "", time.Time{}
		current.NextAttemptAt = now.Add(terminalBackoff(current.Attempts))
		current.LastErrorCode = code
		return tx.Put(attemptRecoveryKind, lease.AttemptID, current)
	})
}

func randomRecoveryNonce() (string, error) {
	// Not an authority token: it only disambiguates local worker coordination.
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", id[:]), nil
}

// ReconcileLoans returns only currently unused loan credit. Committed exposure
// remains outstanding, including after expiry; late releases require another
// pass. No method here expires or forgives provider consumption.
func (r *Recovery) ReconcileLoans(ctx context.Context, page RecoveryPage) (RecoveryReport, error) {
	records, report, err := r.scan(ctx, page, loanKind)
	if err != nil {
		return report, err
	}
	now := r.engine.clock().UTC()
	if !validAccountingTime(now) {
		return report, fmt.Errorf("valid quota clock required")
	}
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		report.Scanned++
		report.NextAfterID = record.ID
		var loan loanRecord
		if err := json.Unmarshal(record.Value, &loan); err != nil {
			recoveryFailure(&report, record.ID, err)
			continue
		}
		if err := validateLoanRecord(loan); err != nil || loan.Info.Request.TenantID != page.TenantID || loan.Info.Request.ID != record.ID {
			recoveryFailure(&report, record.ID, ErrConflict)
			continue
		}
		if loan.Info.Outstanding == 0 {
			continue
		}
		if now.Before(loan.Info.Request.ExpiresAt) {
			report.Pending++
			continue
		}
		returned, err := r.engine.ReturnUnusedLoan(ctx, page.TenantID, record.ID)
		if err != nil {
			recoveryFailure(&report, record.ID, err)
			continue
		}
		if returned.Returned > loan.Info.Returned {
			report.Returned++
		}
		if returned.Outstanding > 0 {
			report.Pending++
		}
	}
	return report, nil
}
