package quotaplex

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	terminalEvidenceKind = "terminal-evidence"
	terminalWorkKind     = "terminal-work"
	terminalAttemptKind  = "terminal-attempt"
	terminalPendingKind  = "terminal-pending"
	UsagePending         = "pending"
	// UsageProcessing is a lease on an event. Release 2.2 and earlier settled
	// an event in several transactions and took one; this version only respects it.
	UsageProcessing = "processing"
	UsageSettled    = "settled"

	// evidenceTimeout bounds storing evidence whose settlement failed.
	evidenceTimeout = 5 * time.Second
)

var ErrRecoveryDeferred = errors.New("quota recovery is deferred")
var ErrRecoveryLeaseLost = errors.New("quota recovery lease changed")
var ErrModelVersionMismatch = errors.New("observed model version does not match pinned quota target")
var ErrModelVersionMissing = errors.New("required observed model version is unavailable")

// TerminalEvidence is supplied only by an authenticated, authorized usage
// producer. Validation binds facts to an existing attempt; it does not establish
// that an arbitrary caller is a trusted producer or that a response is terminal.
// ObservedModelVersion preserves the provider's actual version separately from
// the pinned target; a mismatch is acknowledged but cannot settle at wrong prices.
type TerminalEvidence struct {
	Version              string     `json:"version"`
	ProducerID           string     `json:"producer_id"`
	ConfigurationDigest  string     `json:"configuration_digest"`
	ObservedModelVersion string     `json:"observed_model_version,omitempty"`
	RequireModelVersion  bool       `json:"require_model_version,omitempty"`
	Settlement           Settlement `json:"settlement"`
}

// UsageAcknowledgement acknowledges immutable terminal evidence after commit.
// Settled means that the ledger consumed it and released the attempt's holds in
// the same transaction. Until then the holds stay.
type UsageAcknowledgement struct {
	TenantID       string    `json:"tenant_id"`
	AttemptID      string    `json:"attempt_id"`
	EventID        string    `json:"event_id"`
	EvidenceDigest string    `json:"evidence_digest"`
	Status         string    `json:"status"`
	ResolutionID   string    `json:"resolution_id,omitempty"`
	AcceptedAt     time.Time `json:"accepted_at"`
	SettledAt      time.Time `json:"settled_at,omitempty"`
	NextAttemptAt  time.Time `json:"next_attempt_at,omitempty"`
	Attempts       uint64    `json:"attempts"`
	LastErrorCode  string    `json:"last_error_code,omitempty"`
	Decision       *Decision `json:"decision,omitempty"`
}

type terminalEvidenceRecord struct {
	Evidence TerminalEvidence `json:"evidence"`
	Digest   string           `json:"digest"`
}

type terminalWorkRecord struct {
	Ack        UsageAcknowledgement `json:"ack"`
	LeaseOwner string               `json:"lease_owner,omitempty"`
	LeaseUntil time.Time            `json:"lease_until,omitempty"`
	Generation uint64               `json:"generation"`
}

type terminalAttemptRecord struct {
	EventID string `json:"event_id"`
	Digest  string `json:"digest"`
}

// terminalPendingRecord lists an event that is not settled yet. It repeats what
// a worker needs to pick its next event without reading the event itself.
// Records of release 2.2 have only the first two fields.
type terminalPendingRecord struct {
	EventID       string    `json:"event_id"`
	Digest        string    `json:"digest"`
	AttemptID     string    `json:"attempt_id,omitempty"`
	AcceptedAt    time.Time `json:"accepted_at,omitzero"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitzero"`
	// LastErrorCode is set once a settlement of the event has failed.
	LastErrorCode string `json:"last_error_code,omitempty"`
}

func evidenceShape(evidence TerminalEvidence) error {
	s := evidence.Settlement
	if evidence.Version != Version || policyText(evidence.ProducerID, false) != nil || policyText(evidence.ObservedModelVersion, true) != nil || policyText(s.ModelVersion, true) != nil || (evidence.ObservedModelVersion != "" && s.ModelVersion != "" && evidence.ObservedModelVersion != s.ModelVersion) || policyText(s.TenantID, false) != nil || policyText(s.AttemptID, false) != nil || policyText(s.EventID, false) != nil || policyText(s.ProviderResourceID, true) != nil || s.Claim.TenantID != s.TenantID || s.Claim.AttemptID != s.AttemptID || s.Claim.Fence == 0 || s.Usage == nil {
		return fmt.Errorf("terminal evidence requires version, producer, attempt, event and matching dispatch claim")
	}
	if err := ValidateVector(s.Usage); err != nil {
		return err
	}
	if len(s.Usage) > 64 {
		return fmt.Errorf("terminal evidence has too many meters")
	}
	return nil
}

func normalizeTerminalModelProof(evidence TerminalEvidence) (TerminalEvidence, error) {
	observed, proof := evidence.ObservedModelVersion, evidence.Settlement.ModelVersion
	if observed != "" && proof != "" && observed != proof {
		return TerminalEvidence{}, fmt.Errorf("terminal model proofs disagree: %w", ErrConflict)
	}
	if observed == "" {
		evidence.ObservedModelVersion = proof
	}
	if proof == "" {
		evidence.Settlement.ModelVersion = observed
	}
	return evidence, nil
}

func validateEvidenceAttempt(evidence TerminalEvidence, attempt attemptRecord) error {
	s := evidence.Settlement
	if attempt.Decision.TenantID != s.TenantID || attempt.Demand.AttemptID != s.AttemptID || attempt.DispatchClaim != s.Claim || evidence.ConfigurationDigest != attempt.Demand.Target.ConfigurationDigest {
		return ErrConflict
	}
	if attempt.ProviderResource != "" && attempt.ProviderResource != s.ProviderResourceID {
		return ErrConflict
	}
	if attempt.Decision.State != "dispatching" && attempt.Decision.State != "unknown" && attempt.Decision.State != "settled" {
		return ErrInvalidTransition
	}
	if (evidence.RequireModelVersion || attempt.Demand.RequireModelVersion) && attempt.Demand.Target.ModelVersion == "" {
		return fmt.Errorf("required model version has no pinned target: %w", ErrConflict)
	}
	for meter := range attempt.Demand.Bounds {
		if _, present := s.Usage[meter]; !present {
			return fmt.Errorf("terminal evidence omits bounded meter %s", meter)
		}
	}
	for meter := range s.Usage {
		definition, known := attempt.Plan.Meters[meter]
		if !known || definition.Unit == "money" {
			return fmt.Errorf("terminal evidence contains an unknown or computed meter")
		}
	}
	return nil
}

func terminalModelError(evidence TerminalEvidence, attempt attemptRecord) error {
	expected, observed := attempt.Demand.Target.ModelVersion, evidence.ObservedModelVersion
	if (evidence.RequireModelVersion || attempt.Demand.RequireModelVersion) && observed == "" {
		return ErrModelVersionMissing
	}
	if expected != "" && observed != "" && expected != observed {
		return ErrModelVersionMismatch
	}
	return nil
}

func validateTerminalRecords(eventID string, evidence terminalEvidenceRecord, work terminalWorkRecord) error {
	if evidenceShape(evidence.Evidence) != nil || evidence.Digest != quotaHash(evidence.Evidence) || eventID != evidence.Evidence.Settlement.EventID || work.Ack.EventID != eventID || work.Ack.EvidenceDigest != evidence.Digest || work.Ack.TenantID != evidence.Evidence.Settlement.TenantID || work.Ack.AttemptID != evidence.Evidence.Settlement.AttemptID || !validAccountingTime(work.Ack.AcceptedAt) {
		return fmt.Errorf("terminal evidence/work identity mismatch: %w", ErrConflict)
	}
	switch work.Ack.Status {
	case UsagePending:
		if work.LeaseOwner != "" || !work.LeaseUntil.IsZero() || work.Ack.Decision != nil || !work.Ack.SettledAt.IsZero() {
			return ErrConflict
		}
	case UsageProcessing:
		if work.LeaseOwner == "" || !validAccountingTime(work.LeaseUntil) || work.Generation == 0 || work.Ack.Decision != nil || !work.Ack.SettledAt.IsZero() {
			return ErrConflict
		}
	case UsageSettled:
		if work.LeaseOwner != "" || !work.LeaseUntil.IsZero() || !validAccountingTime(work.Ack.SettledAt) || work.Ack.Decision == nil || work.Ack.Decision.State != "settled" || work.Ack.Decision.TenantID != work.Ack.TenantID || work.Ack.Decision.AttemptID != work.Ack.AttemptID {
			return ErrConflict
		}
	default:
		return ErrConflict
	}
	return nil
}

// checkQueuedSettlement keeps the direct and outbox paths in one namespace.
// A queued event owns its ID immediately and pins the attempt until settlement.
// Only a reviewed reconciliation can replace pending evidence.
func checkQueuedSettlement(tx Tx, attempt *attemptRecord, s Settlement, eventDigest, reviewedEvidenceDigest string) error {
	var canonical terminalAttemptRecord
	err := tx.Get(terminalAttemptKind, s.AttemptID, &canonical)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	queued := err == nil
	if queued && canonical.EventID != s.EventID && attempt.Decision.State != "settled" {
		if reviewedEvidenceDigest == "" || reviewedEvidenceDigest != canonical.Digest {
			return ErrConflict
		}
	}
	var prior terminalEvidenceRecord
	err = tx.Get(terminalEvidenceKind, s.EventID, &prior)
	if errors.Is(err, ErrNotFound) {
		if queued && canonical.EventID == s.EventID {
			return ErrConflict
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !queued || canonical.EventID != s.EventID || canonical.Digest != prior.Digest || prior.Digest != quotaHash(prior.Evidence) {
		return ErrConflict
	}
	original := prior.Evidence.Settlement
	originalDigest, _ := settlementDigests(original)
	if originalDigest != eventDigest || original.Unpriced != s.Unpriced || terminalModelError(prior.Evidence, *attempt) != nil {
		return ErrConflict
	}
	if attempt.Decision.State == "settled" && !attempt.Unpriced && original.Unpriced {
		return restoreUnpricedSettlement(tx, attempt, prior, eventDigest)
	}
	return nil
}

// A worker can restart across an upgrade after committing the charge but
// before acknowledging it. Older versions pinned Unpriced in the evidence
// alone. Restore it only from that immutable, matching event.
func restoreUnpricedSettlement(tx Tx, attempt *attemptRecord, prior terminalEvidenceRecord, eventDigest string) error {
	s := prior.Evidence.Settlement
	var work terminalWorkRecord
	if err := tx.Get(terminalWorkKind, s.EventID, &work); err != nil {
		return err
	}
	if err := validateTerminalRecords(s.EventID, prior, work); err != nil {
		return err
	}
	if work.Ack.ResolutionID != "" || len(attempt.GrossActual) > 0 {
		return ErrConflict
	}
	for id, meter := range attempt.Plan.Meters {
		if meter.Unit == "money" {
			if value, ok := attempt.Actual[id]; !ok || value != 0 {
				return ErrConflict
			}
		}
	}
	var event usageRecord
	if err := tx.Get(usageKind, s.EventID, &event); err != nil {
		return err
	}
	if event.AttemptID != s.AttemptID || event.Digest != eventDigest {
		return ErrConflict
	}
	attempt.Unpriced = true
	return tx.Put(attemptKind, s.AttemptID, *attempt)
}

// EnqueueTerminal durably acknowledges known terminal usage without requiring
// settlement availability. The host must call with a bounded durability context
// that can outlive the client context. Unknown pricing or later settlement errors
// retain both the immutable evidence and outstanding exposure for reconciliation.
func (e *Engine) EnqueueTerminal(ctx context.Context, evidence TerminalEvidence) (UsageAcknowledgement, error) {
	evidence, err := e.terminalFacts(evidence)
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	return e.storeTerminal(ctx, evidence, nil, nil)
}

// CompleteTerminal accepts terminal usage and settles it in one transaction, so
// that a finished call frees its budget and permits at once. If that transaction
// cannot commit, the evidence is stored without it and the recovery worker
// settles it later: what a call consumed must not be forgotten because a budget
// was busy or a price was missing. The settlement may have used up the caller's
// time by then, so storing the evidence has a few seconds of its own.
//
// Without an error the evidence is durable; the status says whether it is settled.
func (e *Engine) CompleteTerminal(ctx context.Context, evidence TerminalEvidence) (UsageAcknowledgement, error) {
	return e.completeTerminal(ctx, evidence, nil)
}

func (e *Engine) completeTerminal(ctx context.Context, evidence TerminalEvidence, resolver *attemptRecoveryRecord) (UsageAcknowledgement, error) {
	evidence, err := e.terminalFacts(evidence)
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	ack, settleErr := e.settleTerminal(ctx, evidence, resolver)
	if settleErr == nil {
		return ack, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), evidenceTimeout)
	defer cancel()
	return e.storeTerminal(ctx, evidence, resolver, settleErr)
}

// terminalFacts checks evidence and detaches it from the caller's maps, so that
// a repeated transaction sees the same facts.
func (e *Engine) terminalFacts(evidence TerminalEvidence) (TerminalEvidence, error) {
	if err := e.checkTenant(evidence.Settlement.TenantID); err != nil {
		return TerminalEvidence{}, err
	}
	evidence, err := normalizeTerminalModelProof(evidence)
	if err != nil {
		return TerminalEvidence{}, err
	}
	if err := evidenceShape(evidence); err != nil {
		return TerminalEvidence{}, err
	}
	raw, err := EncodeStoreValue(evidence)
	if err != nil {
		return TerminalEvidence{}, err
	}
	err = DecodeStoreValue(raw, &evidence)
	return evidence, err
}

func terminalFootprint(attempt, eventID string) Footprint {
	footprint := attemptFootprint(attempt, "settle")
	footprint.Own = append(footprint.Own, Key{Kind: terminalAttemptKind, ID: attempt})
	for _, kind := range []string{terminalEvidenceKind, terminalWorkKind, terminalPendingKind, usageKind} {
		footprint.Own = append(footprint.Own, Key{Kind: kind, ID: eventID})
	}
	return footprint
}

// acceptFootprint covers acceptTerminal.
func acceptFootprint(s Settlement, resolver *attemptRecoveryRecord) Footprint {
	footprint := terminalFootprint(s.AttemptID, s.EventID)
	if resolver == nil {
		return footprint
	}
	footprint.Own = append(footprint.Own, Key{Kind: attemptRecoveryKind, ID: s.AttemptID})
	return footprint
}

// settleTerminal accepts and settles evidence, or changes nothing.
func (e *Engine) settleTerminal(ctx context.Context, evidence TerminalEvidence, resolver *attemptRecoveryRecord) (UsageAcknowledgement, error) {
	s := evidence.Settlement
	footprint, err := e.closing(ctx, s.TenantID, s.AttemptID, acceptFootprint(s, resolver))
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	return e.updateTerminal(ctx, s.TenantID, footprint, func(tx Tx, now time.Time) (*terminalJob, error) {
		job, err := acceptTerminal(tx, evidence, resolver, now)
		if err != nil || !job.due(now) {
			return job, err
		}
		return job, job.settle(tx, now)
	})
}

// storeTerminal keeps evidence for the recovery worker. settleErr is why a first
// settlement failed, or nil if none was tried.
func (e *Engine) storeTerminal(ctx context.Context, evidence TerminalEvidence, resolver *attemptRecoveryRecord, settleErr error) (UsageAcknowledgement, error) {
	s := evidence.Settlement
	return e.updateTerminal(ctx, s.TenantID, acceptFootprint(s, resolver), func(tx Tx, now time.Time) (*terminalJob, error) {
		job, err := acceptTerminal(tx, evidence, resolver, now)
		if err != nil || settleErr == nil || !job.due(now) {
			return job, err
		}
		return job, job.defers(tx, settleErr, now)
	})
}

// updateTerminal runs a transition of one event and returns the acknowledgement
// it committed. The clock is read inside the transaction, so that waiting for the
// records cannot backdate a settlement or shorten a delay.
func (e *Engine) updateTerminal(ctx context.Context, tenant string, footprint Footprint, transition func(Tx, time.Time) (*terminalJob, error)) (UsageAcknowledgement, error) {
	var job *terminalJob
	err := updateKeys(ctx, e.store, tenant, footprint, func(tx Tx) error {
		now := e.clock().UTC()
		if !validAccountingTime(now) {
			return fmt.Errorf("valid quota clock required")
		}
		var err error
		job, err = transition(tx, now)
		return err
	})
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	e.reportCrossed(job.crossed)
	return job.work.Ack, nil
}

// terminalJob is one accepted event inside a transaction.
type terminalJob struct {
	evidence terminalEvidenceRecord
	work     terminalWorkRecord
	crossed  []ThresholdCrossing // by its settlement
}

// acceptTerminal stores the evidence, or finds the event that an earlier
// delivery of the same evidence created. The first accepted event pins the
// attempt. A returning resolver is fenced here, on every store retry.
func acceptTerminal(tx Tx, evidence TerminalEvidence, resolver *attemptRecoveryRecord, now time.Time) (*terminalJob, error) {
	s := evidence.Settlement
	if resolver != nil {
		if _, err := resolver.ownedLease(tx, s.AttemptID); err != nil {
			return nil, err
		}
	}
	var attempt attemptRecord
	if err := tx.Get(attemptKind, s.AttemptID, &attempt); err != nil {
		return nil, err
	}
	// Admission is authoritative: a terminal producer cannot accidentally
	// downgrade the original model-proof requirement.
	evidence.RequireModelVersion = evidence.RequireModelVersion || attempt.Demand.RequireModelVersion
	if err := validateEvidenceAttempt(evidence, attempt); err != nil {
		return nil, err
	}
	digest := quotaHash(evidence)
	if prior, err := existingTerminal(tx, s, digest); prior != nil || err != nil {
		return prior, err
	}
	job := &terminalJob{
		evidence: terminalEvidenceRecord{Evidence: evidence, Digest: digest},
		work: terminalWorkRecord{Ack: UsageAcknowledgement{
			TenantID: s.TenantID, AttemptID: s.AttemptID, EventID: s.EventID, EvidenceDigest: digest,
			Status: UsagePending, AcceptedAt: now, NextAttemptAt: now,
		}},
	}
	// Reject conflicts even if the producer used a fresh event ID. Otherwise
	// immutable work would be queued that can never settle.
	eventDigest, settlementDigest := settlementDigests(s)
	if attempt.Decision.State == "settled" && (attempt.Unpriced != s.Unpriced || attempt.SettlementDigest != settlementDigest) {
		return nil, ErrConflict
	}
	// A direct prior settlement may already own this tenant-global event ID.
	var usage usageRecord
	if err := tx.Get(usageKind, s.EventID, &usage); err == nil {
		if usage.AttemptID != s.AttemptID || usage.Digest != eventDigest || attempt.Decision.State != "settled" {
			return nil, ErrConflict
		}
		if terminalModelError(evidence, attempt) == nil {
			job.work.Ack.settled(attempt.Decision, now)
		}
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err := tx.Create(terminalEvidenceKind, s.EventID, job.evidence); err != nil {
		return nil, err
	}
	if err := tx.Create(terminalAttemptKind, s.AttemptID, terminalAttemptRecord{EventID: s.EventID, Digest: digest}); err != nil {
		return nil, err
	}
	// Every transition that decides how an attempt ends writes the attempt itself,
	// even unchanged as here. A 2.2 replica only notices what it reads and writes:
	// if it releases the attempt by age at this moment, this makes it start over.
	if err := tx.Put(attemptKind, s.AttemptID, attempt); err != nil {
		return nil, err
	}
	return job, job.save(tx)
}

// existingTerminal returns nil only when neither coordinate has been
// claimed. A partial or mismatched event can never be treated as new.
func existingTerminal(tx Tx, s Settlement, digest string) (*terminalJob, error) {
	var canonical terminalAttemptRecord
	indexErr := tx.Get(terminalAttemptKind, s.AttemptID, &canonical)
	if indexErr == nil && (canonical.EventID != s.EventID || canonical.Digest != digest) {
		return nil, ErrConflict
	}
	if indexErr != nil && !errors.Is(indexErr, ErrNotFound) {
		return nil, indexErr
	}
	job, err := readTerminalJob(tx, s.EventID)
	if errors.Is(err, ErrNotFound) {
		if indexErr == nil {
			return nil, ErrConflict
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if job.evidence.Digest != digest || indexErr != nil {
		return nil, ErrConflict
	}
	return job, nil
}

// readTerminalJob returns ErrNotFound only if the event was never accepted.
func readTerminalJob(tx Tx, eventID string) (*terminalJob, error) {
	var job terminalJob
	if err := tx.Get(terminalEvidenceKind, eventID, &job.evidence); err != nil {
		return nil, err
	}
	if err := tx.Get(terminalWorkKind, eventID, &job.work); errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("terminal evidence has no work record: %w", ErrConflict)
	} else if err != nil {
		return nil, err
	}
	if err := validateTerminalRecords(eventID, job.evidence, job.work); err != nil {
		return nil, err
	}
	return &job, nil
}

// due reports whether the event may be settled now.
func (j *terminalJob) due(now time.Time) bool {
	switch j.work.Ack.Status {
	case UsageSettled:
		return false
	case UsageProcessing:
		return !now.Before(j.work.LeaseUntil)
	}
	return !now.Before(j.work.Ack.NextAttemptAt)
}

// settle consumes the accepted usage, releases what the attempt holds and
// acknowledges both. Usage of another model than the admitted one is never
// priced: its evidence and the attempt's holds stay for a reviewed decision.
func (j *terminalJob) settle(tx Tx, now time.Time) error {
	evidence := j.evidence.Evidence
	var attempt attemptRecord
	if err := tx.Get(attemptKind, evidence.Settlement.AttemptID, &attempt); err != nil {
		return err
	}
	if err := validateEvidenceAttempt(evidence, attempt); err != nil {
		return err
	}
	if err := terminalModelError(evidence, attempt); err != nil {
		return err
	}
	result, err := settleTx(tx, evidence.Settlement, settlementTerms{}, now)
	if err != nil {
		return err
	}
	if err := j.tried(); err != nil {
		return err
	}
	j.crossed = result.crossed
	j.work.Ack.settled(result.decision, now)
	return j.save(tx)
}

// defers records why the event could not be settled and when to try again.
func (j *terminalJob) defers(tx Tx, cause error, now time.Time) error {
	if err := j.tried(); err != nil {
		return err
	}
	ack := &j.work.Ack
	ack.Status, ack.LastErrorCode = UsagePending, settlementErrorCode(cause)
	ack.NextAttemptAt = now.Add(terminalBackoff(ack.Attempts))
	return j.save(tx)
}

// resolve acknowledges an event whose attempt was settled with the reviewed usage
// of a reconciliation instead of this evidence.
func (j *terminalJob) resolve(tx Tx, decision Decision, reconciliation string, now time.Time) error {
	j.work.LeaseOwner, j.work.LeaseUntil = "", time.Time{}
	j.work.Ack.settled(decision, now)
	j.work.Ack.ResolutionID = reconciliation
	return j.save(tx)
}

// tried counts an attempt to settle. The new generation fences a worker of an
// earlier release whose lease has expired.
func (j *terminalJob) tried() error {
	if j.work.Generation == ^uint64(0) || j.work.Ack.Attempts == ^uint64(0) {
		return ErrQuantityOverflow
	}
	j.work.Generation++
	j.work.Ack.Attempts++
	j.work.LeaseOwner, j.work.LeaseUntil = "", time.Time{}
	return nil
}

func (a *UsageAcknowledgement) settled(decision Decision, now time.Time) {
	a.Status, a.SettledAt, a.NextAttemptAt, a.LastErrorCode, a.Decision = UsageSettled, now, time.Time{}, "", &decision
}

// save writes the work record and keeps the list of pending events in step.
func (j *terminalJob) save(tx Tx) error {
	ack := j.work.Ack
	if err := tx.Put(terminalWorkKind, ack.EventID, j.work); err != nil {
		return err
	}
	if ack.Status != UsageSettled {
		return tx.Put(terminalPendingKind, ack.EventID, terminalPendingRecord{EventID: ack.EventID, Digest: ack.EvidenceDigest, AttemptID: ack.AttemptID, AcceptedAt: ack.AcceptedAt, NextAttemptAt: ack.NextAttemptAt, LastErrorCode: ack.LastErrorCode})
	}
	if err := tx.Delete(terminalPendingKind, ack.EventID); !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

// GetUsageAcknowledgement reads durable acceptance/settlement state. It does not
// authenticate the caller or supply permission to execute the attempt again.
func (e *Engine) GetUsageAcknowledgement(ctx context.Context, tenant, eventID string) (UsageAcknowledgement, error) {
	_, ack, err := e.GetTerminalEvidence(ctx, tenant, eventID)
	return ack, err
}

func settlementErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrModelVersionMismatch):
		return "model_version_mismatch"
	case errors.Is(err, ErrModelVersionMissing):
		return "model_version_missing"
	case errors.Is(err, ErrUnknownPrice):
		return "price_unavailable"
	case errors.Is(err, ErrQuantityOverflow):
		return "quantity_overflow"
	case errors.Is(err, ErrConflict), errors.Is(err, ErrInvalidTransition):
		return "settlement_conflict"
	case errors.Is(err, ErrContention):
		return "records_busy"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "settlement_interrupted"
	default:
		return "settlement_unavailable"
	}
}

func terminalBackoff(attempt uint64) time.Duration {
	if attempt == 0 {
		return time.Second
	}
	if attempt > 9 {
		return 5 * time.Minute
	}
	return time.Second * time.Duration(uint64(1)<<(attempt-1))
}

// ProcessTerminal settles an accepted event. It authorizes no other provider
// dispatch and releases nothing without settling. When the settlement fails, the
// event keeps its evidence and holds and is due again after a growing delay.
func (e *Engine) ProcessTerminal(ctx context.Context, tenant, eventID string) (UsageAcknowledgement, error) {
	return e.processTerminal(ctx, tenant, terminalPendingRecord{EventID: eventID})
}

// processTerminal settles the event only if it matches the attempt and digest
// that the caller expects, as far as those are given.
func (e *Engine) processTerminal(ctx context.Context, tenant string, expected terminalPendingRecord) (UsageAcknowledgement, error) {
	if err := e.checkTenant(tenant); err != nil {
		return UsageAcknowledgement{}, err
	}
	if policyText(expected.EventID, false) != nil {
		return UsageAcknowledgement{}, fmt.Errorf("bounded event ID required")
	}
	if expected.AttemptID == "" { // listed by release 2.2, or named by a caller
		ack, err := e.GetUsageAcknowledgement(ctx, tenant, expected.EventID)
		if err != nil || ack.Status == UsageSettled {
			return ack, err
		}
		expected.AttemptID = ack.AttemptID
	}
	own := terminalFootprint(expected.AttemptID, expected.EventID)
	all, err := e.closing(ctx, tenant, expected.AttemptID, own)
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	ack, settleErr := e.updateTerminal(ctx, tenant, all, func(tx Tx, now time.Time) (*terminalJob, error) {
		job, err := expected.job(tx)
		if err != nil || job.work.Ack.Status == UsageSettled {
			return job, err
		}
		if !job.due(now) {
			return nil, ErrRecoveryDeferred
		}
		return job, job.settle(tx, now)
	})
	if settleErr == nil || errors.Is(settleErr, ErrRecoveryDeferred) {
		return ack, settleErr
	}
	// Nothing was settled, unless only the reply to the commit was lost. The
	// record tells which.
	ack, err = e.updateTerminal(ctx, tenant, own, func(tx Tx, now time.Time) (*terminalJob, error) {
		job, err := expected.job(tx)
		if err != nil || !job.due(now) {
			return job, err
		}
		return job, job.defers(tx, settleErr, now)
	})
	if err == nil && ack.Status == UsageSettled {
		return ack, nil
	}
	return ack, errors.Join(settleErr, err)
}

func (r terminalPendingRecord) job(tx Tx) (*terminalJob, error) {
	job, err := readTerminalJob(tx, r.EventID)
	if err != nil {
		return nil, err
	}
	if r.AttemptID != job.work.Ack.AttemptID || (r.Digest != "" && r.Digest != job.evidence.Digest) {
		return nil, ErrConflict
	}
	return job, nil
}
