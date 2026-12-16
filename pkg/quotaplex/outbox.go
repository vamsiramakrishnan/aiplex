package quotaplex

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	UsageProcessing      = "processing"
	UsageSettled         = "settled"
	terminalLease        = 30 * time.Second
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
// Pending/processing means settlement acknowledgement is incomplete: the ledger
// may already have committed before the worker recorded its acknowledgement.
// Only ledger settlement releases holds; settled confirms it also completed.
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
	return e.enqueueTerminal(ctx, evidence, nil)
}

func (e *Engine) enqueueTerminal(ctx context.Context, evidence TerminalEvidence, resolver *attemptRecoveryRecord) (UsageAcknowledgement, error) {
	if err := e.checkTenant(evidence.Settlement.TenantID); err != nil {
		return UsageAcknowledgement{}, err
	}
	var err error
	evidence, err = normalizeTerminalModelProof(evidence)
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	if err := evidenceShape(evidence); err != nil {
		return UsageAcknowledgement{}, err
	}
	// Snapshot caller-owned maps before entering a retryable transaction.
	raw, err := EncodeStoreValue(evidence)
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	if err = DecodeStoreValue(raw, &evidence); err != nil {
		return UsageAcknowledgement{}, err
	}
	now := e.clock().UTC()
	if !validAccountingTime(now) {
		return UsageAcknowledgement{}, fmt.Errorf("valid quota clock required")
	}
	s := evidence.Settlement
	var result UsageAcknowledgement
	err = e.store.Update(ctx, s.TenantID, func(tx Tx) error {
		result = UsageAcknowledgement{}
		attempt, err := readTerminalAttempt(tx, s, resolver)
		if err != nil {
			return err
		}
		// Admission is authoritative: a terminal producer cannot accidentally
		// downgrade the original model-proof requirement.
		normalized := evidence
		normalized.RequireModelVersion = normalized.RequireModelVersion || attempt.Demand.RequireModelVersion
		if err := validateEvidenceAttempt(normalized, attempt); err != nil {
			return err
		}
		digest := quotaHash(normalized)
		prior, err := existingTerminal(tx, s, digest)
		if err != nil {
			return err
		}
		if prior != nil {
			result = *prior
			return nil
		}
		ack := UsageAcknowledgement{TenantID: s.TenantID, AttemptID: s.AttemptID, EventID: s.EventID, EvidenceDigest: digest, Status: UsagePending, AcceptedAt: now, NextAttemptAt: now}
		// Reject conflicts even if the producer used a fresh event ID. Otherwise
		// immutable work would be queued that can never settle.
		eventDigest, settlementDigest := settlementDigests(normalized.Settlement)
		if attempt.Decision.State == "settled" && (attempt.Unpriced != s.Unpriced || attempt.SettlementDigest != settlementDigest) {
			return ErrConflict
		}
		// A direct prior settlement may already own this tenant-global event ID.
		var priorUsage usageRecord
		if err := tx.Get(usageKind, s.EventID, &priorUsage); err == nil {
			if priorUsage.AttemptID != s.AttemptID || priorUsage.Digest != eventDigest || attempt.Decision.State != "settled" {
				return ErrConflict
			}
			if terminalModelError(normalized, attempt) == nil {
				decision := attempt.Decision
				ack.Status, ack.SettledAt, ack.NextAttemptAt, ack.Decision = UsageSettled, now, time.Time{}, &decision
			}
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := tx.Create(terminalEvidenceKind, s.EventID, terminalEvidenceRecord{Evidence: normalized, Digest: digest}); err != nil {
			return err
		}
		if err := tx.Create(terminalAttemptKind, s.AttemptID, terminalAttemptRecord{EventID: s.EventID, Digest: digest}); err != nil {
			return err
		}
		if err := tx.Create(terminalWorkKind, s.EventID, terminalWorkRecord{Ack: ack}); err != nil {
			return err
		}
		if ack.Status != UsageSettled {
			if err := tx.Create(terminalPendingKind, s.EventID, terminalAttemptRecord{EventID: s.EventID, Digest: digest}); err != nil {
				return err
			}
		}
		result = ack
		return nil
	})
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	return result, nil
}

// The first accepted event pins the attempt. Fence a returning resolver
// in the evidence transaction, including on every store retry.
func readTerminalAttempt(tx Tx, s Settlement, resolver *attemptRecoveryRecord) (attemptRecord, error) {
	keys := []Key{
		{Kind: terminalAttemptKind, ID: s.AttemptID}, {Kind: attemptKind, ID: s.AttemptID},
		{Kind: terminalEvidenceKind, ID: s.EventID}, {Kind: terminalWorkKind, ID: s.EventID},
		{Kind: terminalPendingKind, ID: s.EventID}, {Kind: usageKind, ID: s.EventID},
	}
	if resolver != nil {
		keys = append(keys, Key{Kind: attemptRecoveryKind, ID: s.AttemptID})
	}
	if err := tx.Prefetch(keys); err != nil {
		return attemptRecord{}, err
	}
	if resolver != nil {
		if _, err := resolver.ownedLease(tx, s.AttemptID); err != nil {
			return attemptRecord{}, err
		}
	}
	var attempt attemptRecord
	err := tx.Get(attemptKind, s.AttemptID, &attempt)
	return attempt, err
}

// existingTerminal returns nil only when neither coordinate has been
// claimed. A partial or mismatched event can never be treated as new.
func existingTerminal(tx Tx, s Settlement, digest string) (*UsageAcknowledgement, error) {
	var canonical terminalAttemptRecord
	indexErr := tx.Get(terminalAttemptKind, s.AttemptID, &canonical)
	if indexErr == nil && (canonical.EventID != s.EventID || canonical.Digest != digest) {
		return nil, ErrConflict
	}
	if indexErr != nil && !errors.Is(indexErr, ErrNotFound) {
		return nil, indexErr
	}
	var prior terminalEvidenceRecord
	err := tx.Get(terminalEvidenceKind, s.EventID, &prior)
	if errors.Is(err, ErrNotFound) {
		if indexErr == nil {
			return nil, ErrConflict
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if prior.Digest != digest || indexErr != nil {
		return nil, ErrConflict
	}
	var work terminalWorkRecord
	if err := tx.Get(terminalWorkKind, s.EventID, &work); err != nil {
		return nil, err
	}
	if err := validateTerminalRecords(s.EventID, prior, work); err != nil {
		return nil, err
	}
	return &work.Ack, nil
}

// GetUsageAcknowledgement reads durable acceptance/settlement state. It does not
// authenticate the caller or supply permission to execute the attempt again.
func (e *Engine) GetUsageAcknowledgement(ctx context.Context, tenant, eventID string) (UsageAcknowledgement, error) {
	if err := e.checkTenant(tenant); err != nil {
		return UsageAcknowledgement{}, err
	}
	var result UsageAcknowledgement
	err := e.store.View(ctx, tenant, func(tx Tx) error {
		if err := tx.Prefetch([]Key{{Kind: terminalEvidenceKind, ID: eventID}, {Kind: terminalWorkKind, ID: eventID}}); err != nil {
			return err
		}
		var evidence terminalEvidenceRecord
		var work terminalWorkRecord
		if err := tx.Get(terminalEvidenceKind, eventID, &evidence); err != nil {
			return err
		}
		if err := tx.Get(terminalWorkKind, eventID, &work); err != nil {
			return err
		}
		if err := validateTerminalRecords(eventID, evidence, work); err != nil {
			return err
		}
		result = work.Ack
		return nil
	})
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	return result, nil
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

// ProcessTerminal retries only the pinned settlement transaction. Its lease is
// worker coordination, never an execution/spend lease: expiry cannot release
// exposure or authorize another provider dispatch. A crash after settlement and
// before work acknowledgement safely retries the same idempotent settlement.
func (e *Engine) ProcessTerminal(ctx context.Context, tenant, eventID string) (UsageAcknowledgement, error) {
	return e.processTerminal(ctx, tenant, eventID, nil)
}

// Live receipts and attempt scans pin both the attempt and its evidence.
// An event scan addresses the authoritative outbox record directly.
type terminalExpectation struct {
	attemptID string
	digest    string
}

func (e *Engine) processTerminal(ctx context.Context, tenant, eventID string, expected *terminalExpectation) (UsageAcknowledgement, error) {
	if err := e.checkTenant(tenant); err != nil {
		return UsageAcknowledgement{}, err
	}
	if policyText(eventID, false) != nil {
		return UsageAcknowledgement{}, fmt.Errorf("bounded event ID required")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return UsageAcknowledgement{}, err
	}
	owner := hex.EncodeToString(nonce[:])
	claim, err := e.acquireTerminal(ctx, tenant, eventID, expected, owner)
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	if claim.work.Ack.Status == UsageSettled {
		return claim.work.Ack, nil
	}
	var decision Decision
	settleErr := claim.modelErr
	if settleErr == nil {
		decision, settleErr = e.Settle(ctx, claim.settlement)
	}
	return e.finishTerminal(ctx, tenant, eventID, claim.work, decision, settleErr)
}

type terminalClaim struct {
	work       terminalWorkRecord
	settlement Settlement
	modelErr   error
}

// Model drift is a settlement failure, not a lease failure. Acquire the job
// so the normal retry path records the reason and backs off.
func (e *Engine) acquireTerminal(ctx context.Context, tenant, eventID string, expected *terminalExpectation, owner string) (terminalClaim, error) {
	var claim terminalClaim
	err := e.store.Update(ctx, tenant, func(tx Tx) error {
		claim = terminalClaim{}
		if err := tx.Prefetch([]Key{{Kind: terminalEvidenceKind, ID: eventID}, {Kind: terminalWorkKind, ID: eventID}, {Kind: terminalPendingKind, ID: eventID}}); err != nil {
			return err
		}
		var evidence terminalEvidenceRecord
		var work terminalWorkRecord
		if err := tx.Get(terminalEvidenceKind, eventID, &evidence); err != nil {
			return err
		}
		if err := tx.Get(terminalWorkKind, eventID, &work); err != nil {
			return err
		}
		if err := validateTerminalRecords(eventID, evidence, work); err != nil {
			return err
		}
		if expected != nil && (expected.digest != evidence.Digest || expected.attemptID != work.Ack.AttemptID) {
			return ErrConflict
		}
		// Start the lease from this snapshot, after any transaction wait.
		now := e.clock().UTC()
		if !validAccountingTime(now) {
			return fmt.Errorf("valid quota clock required")
		}
		if work.Ack.Status == UsageSettled {
			claim.work = work
			return nil
		}
		var pending terminalAttemptRecord
		if err := tx.Get(terminalPendingKind, eventID, &pending); err != nil {
			return err
		}
		if pending.EventID != eventID || pending.Digest != evidence.Digest {
			return ErrConflict
		}
		var attempt attemptRecord
		if err := tx.Get(attemptKind, evidence.Evidence.Settlement.AttemptID, &attempt); err != nil {
			return err
		}
		if err := validateEvidenceAttempt(evidence.Evidence, attempt); err != nil {
			return err
		}
		claim.modelErr = terminalModelError(evidence.Evidence, attempt)
		if (work.Ack.Status == UsageProcessing && now.Before(work.LeaseUntil)) || now.Before(work.Ack.NextAttemptAt) {
			claim.work = work
			return ErrRecoveryDeferred
		}
		if work.Generation == ^uint64(0) || work.Ack.Attempts == ^uint64(0) {
			return ErrQuantityOverflow
		}
		work.Generation++
		work.Ack.Attempts++
		work.Ack.Status = UsageProcessing
		work.LeaseOwner, work.LeaseUntil = owner, now.Add(terminalLease)
		if err := tx.Put(terminalWorkKind, eventID, work); err != nil {
			return err
		}
		claim.settlement, claim.work = evidence.Evidence.Settlement, work
		return nil
	})
	return claim, err
}

// A worker can acknowledge only the generation it acquired. Losing that
// race cannot undo a settlement that has already committed.
func (e *Engine) finishTerminal(ctx context.Context, tenant, eventID string, acquired terminalWorkRecord, decision Decision, settleErr error) (UsageAcknowledgement, error) {
	finished := e.clock().UTC()
	if !validAccountingTime(finished) {
		return acquired.Ack, fmt.Errorf("valid quota clock required")
	}
	var result UsageAcknowledgement
	writeErr := e.store.Update(ctx, tenant, func(tx Tx) error {
		result = UsageAcknowledgement{}
		if err := tx.Prefetch([]Key{{Kind: terminalWorkKind, ID: eventID}, {Kind: terminalPendingKind, ID: eventID}}); err != nil {
			return err
		}
		var work terminalWorkRecord
		if err := tx.Get(terminalWorkKind, eventID, &work); err != nil {
			return err
		}
		if work.Ack.EvidenceDigest != acquired.Ack.EvidenceDigest {
			return ErrConflict
		}
		if work.Ack.Status == UsageSettled {
			result = work.Ack
			return nil
		}
		if work.LeaseOwner != acquired.LeaseOwner || work.Generation != acquired.Generation {
			return ErrRecoveryLeaseLost
		}
		work.LeaseOwner, work.LeaseUntil = "", time.Time{}
		if settleErr == nil {
			work.Ack.Status, work.Ack.SettledAt, work.Ack.NextAttemptAt, work.Ack.LastErrorCode = UsageSettled, finished, time.Time{}, ""
			work.Ack.Decision = &decision
			if err := tx.Delete(terminalPendingKind, eventID); err != nil {
				return err
			}
		} else {
			work.Ack.Status = UsagePending
			work.Ack.LastErrorCode = settlementErrorCode(settleErr)
			work.Ack.NextAttemptAt = finished.Add(terminalBackoff(work.Ack.Attempts))
		}
		if err := tx.Put(terminalWorkKind, eventID, work); err != nil {
			return err
		}
		result = work.Ack
		return nil
	})
	if writeErr != nil {
		return acquired.Ack, errors.Join(settleErr, writeErr)
	}
	return result, settleErr
}
