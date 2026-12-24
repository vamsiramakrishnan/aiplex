package quotaplex

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"

	"github.com/vamsiramakrishnan/aiplex/pkg/enforcement"
)

var ErrTerminalEvidenceRequired = errors.New("trusted terminal usage is required")
var ErrDispatchNotClaimed = errors.New("dispatch has not been claimed")
var ErrRequestContextMismatch = errors.New("quota demand does not match trusted request context")

// DispatchAuthorizer rechecks execution authority immediately before a host
// acquires a dispatch claim. It must use verified identity/access, not trust a
// caller's arbitrary payload. The callback runs outside storage transactions.
type DispatchAuthorizer func(context.Context, Demand) error

type AdmissionDenied struct{ Decision Decision }

func (e *AdmissionDenied) Error() string { return "quota admission denied: " + e.Decision.Reason }

// ReasonInfo returns the closed metadata for this denial's reason.
func (e *AdmissionDenied) ReasonInfo() (ReasonInfo, bool) {
	if e == nil {
		return ReasonInfo{}, false
	}
	return LookupDenialReason(e.Decision.Reason)
}

// BoundProvider binds one typed demand to the generic enforcement pipeline.
// ClaimDispatch and SettleTerminal remain explicit host lifecycle operations;
// generic Outcome.Successful cannot establish terminal evidence or zero usage.
type BoundProvider struct {
	mu        sync.Mutex
	engine    *Engine
	demand    Demand
	authorize DispatchAuthorizer
	admit     func(context.Context, Demand) (Decision, error)
	used      bool
	admitted  bool
	estimated Vector
	claim     *DispatchClaim
	terminal  *Settlement
}

func copyDemand(d Demand) Demand {
	if d.Context.MembershipSnapshotRef != nil {
		ref := *d.Context.MembershipSnapshotRef
		d.Context.MembershipSnapshotRef = &ref
	}
	d.Principal.Membership.Groups = slices.Clone(d.Principal.Membership.Groups)
	if d.Actor != nil {
		actor := *d.Actor
		actor.Membership.Groups = slices.Clone(actor.Membership.Groups)
		d.Actor = &actor
	}
	d.Bounds = CloneVector(d.Bounds)
	d.TokenBoundGroups = maps.Clone(d.TokenBoundGroups)
	d.ParentAttemptIDs = slices.Clone(d.ParentAttemptIDs)
	return d
}

func (e *Engine) Bind(d Demand, authorize DispatchAuthorizer) (*BoundProvider, error) {
	return e.BindWithAdmission(d, authorize, e.Admit)
}

// BindWithAdmission lets a host compose atomic scheduling/admission with the
// existing lifecycle. The callback must durably admit the original demand;
// returning allow alone creates no claimable dispatch right.
func (e *Engine) BindWithAdmission(d Demand, authorize DispatchAuthorizer, admit func(context.Context, Demand) (Decision, error)) (*BoundProvider, error) {
	if e == nil || authorize == nil || admit == nil {
		return nil, fmt.Errorf("engine and dispatch authorizer are required")
	}
	if err := d.Context.Validate(); err != nil {
		return nil, err
	}
	d = copyDemand(d)
	return &BoundProvider{engine: e, demand: d, authorize: authorize, admit: admit}, nil
}

func (b *BoundProvider) Admit(ctx context.Context, request enforcement.Request) (enforcement.Receipt, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !reflect.DeepEqual(request, b.demand.Context) {
		return nil, ErrRequestContextMismatch
	}
	if b.used {
		return nil, ErrConflict
	}
	b.used = true
	decision, err := b.admit(ctx, copyDemand(b.demand))
	if err != nil {
		return nil, err
	}
	if decision.TenantID != b.demand.Context.TenantID || decision.AttemptID != b.demand.AttemptID {
		return nil, ErrConflict
	}
	if !decision.Allowed {
		return nil, &AdmissionDenied{Decision: decision}
	}
	if decision.State != "admitted" {
		return nil, ErrInvalidTransition
	}
	b.admitted = true
	return &boundReceipt{bound: b}, nil
}

// Estimate sets what the request alone is expected to consume, in policy meters.
// It is stored with the dispatch claim, so that it survives the loss of this
// process. See PartialUsage.
func (b *BoundProvider) Estimate(usage Vector) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.estimated = CloneVector(usage)
}

// ClaimDispatch claims a call that this process makes itself.
func (b *BoundProvider) ClaimDispatch(ctx context.Context) (DispatchClaim, error) {
	b.mu.Lock()
	if !b.admitted {
		b.mu.Unlock()
		return DispatchClaim{}, ErrDispatchNotClaimed
	}
	if b.claim != nil {
		b.mu.Unlock()
		return DispatchClaim{}, ErrConflict
	}
	demand, facts, authorize := copyDemand(b.demand), dispatchFacts{replica: b.engine.replica, estimated: b.estimated}, b.authorize
	b.mu.Unlock()
	if err := authorize(ctx, demand); err != nil {
		return DispatchClaim{}, err
	}
	claim, err := b.engine.claimDispatch(ctx, demand.Context.TenantID, demand.AttemptID, facts)
	if err != nil {
		return DispatchClaim{}, err
	}
	b.mu.Lock()
	b.claim = &claim
	// Neither is called again. They refer to the host's request, which would
	// otherwise stay in memory for as long as the provider needs.
	b.authorize, b.admit = nil, nil
	b.mu.Unlock()
	return claim, nil
}

// RecordProviderResource durably pins a known job/session coordinate as soon as
// the host receives it, allowing recovery before terminal usage is available.
func (b *BoundProvider) RecordProviderResource(ctx context.Context, resourceID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.claim == nil {
		return ErrDispatchNotClaimed
	}
	return b.engine.RecordProviderResource(ctx, *b.claim, resourceID)
}

// SettleTerminal durably acknowledges one trusted final usage result. A client
// disconnect or missing final frame must use MarkUnknown instead. Native host
// adapters, not arbitrary API callers, establish that this evidence is terminal.
func (b *BoundProvider) SettleTerminal(ctx context.Context, eventID string, usage Vector, providerResourceID string) (Decision, error) {
	return b.SettleTerminalWithModelVersion(ctx, eventID, usage, providerResourceID, "")
}

// SettleTerminalWithModelVersion binds terminal usage to an observed model
// version when the admission requires it. The version is part of replay identity.
func (b *BoundProvider) SettleTerminalWithModelVersion(ctx context.Context, eventID string, usage Vector, providerResourceID, modelVersion string) (Decision, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.claim == nil {
		return Decision{}, ErrDispatchNotClaimed
	}
	if usage == nil {
		return Decision{}, ErrTerminalEvidenceRequired
	}
	// Explicit zeros distinguish known-zero usage from a missing measurement.
	for meter := range b.demand.Bounds {
		if _, ok := usage[meter]; !ok {
			return Decision{}, fmt.Errorf("%w: missing meter %s", ErrTerminalEvidenceRequired, meter)
		}
	}
	settlement := Settlement{TenantID: b.demand.Context.TenantID, AttemptID: b.demand.AttemptID, EventID: eventID, Claim: *b.claim, Usage: CloneVector(usage), ProviderResourceID: providerResourceID, ModelVersion: modelVersion}
	decision, err := b.engine.Settle(ctx, settlement)
	if err != nil {
		return Decision{}, err
	}
	b.terminal = &settlement
	return decision, nil
}

// CompleteTerminal durably accepts final usage and, if it can, settles it. Only a
// settlement completes the bound receipt; until then the recovery worker owns the
// accepted evidence and the acknowledgement says that it is pending.
func (b *BoundProvider) CompleteTerminal(ctx context.Context, evidence TerminalEvidence) (UsageAcknowledgement, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	evidence, err := b.boundEvidence(evidence)
	if err != nil {
		return UsageAcknowledgement{}, err
	}
	ack, err := b.engine.CompleteTerminal(ctx, evidence)
	if err == nil {
		b.completed(evidence, ack)
	}
	return ack, err
}

// ProcessTerminal completes the bound receipt from an existing durable outbox
// event. Reconstructing a second direct settlement can lose pricing provenance
// (for example, an unpriced cache hit).
func (b *BoundProvider) ProcessTerminal(ctx context.Context, evidence TerminalEvidence) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	evidence, err := b.boundEvidence(evidence)
	if err != nil {
		return err
	}
	ack, err := b.engine.processTerminal(ctx, b.claim.TenantID, terminalPendingRecord{EventID: evidence.Settlement.EventID, Digest: quotaHash(evidence), AttemptID: b.claim.AttemptID})
	if err != nil {
		return err
	}
	if !b.completed(evidence, ack) {
		return ErrConflict
	}
	return nil
}

// boundEvidence checks that evidence belongs to this claim and returns it as the
// engine stores it.
func (b *BoundProvider) boundEvidence(evidence TerminalEvidence) (TerminalEvidence, error) {
	if b.claim == nil {
		return TerminalEvidence{}, ErrDispatchNotClaimed
	}
	if evidence.Settlement.Claim != *b.claim {
		return TerminalEvidence{}, ErrConflict
	}
	evidence, err := normalizeTerminalModelProof(evidence)
	if err != nil {
		return TerminalEvidence{}, err
	}
	evidence.RequireModelVersion = evidence.RequireModelVersion || b.demand.RequireModelVersion
	evidence.Settlement.Usage = CloneVector(evidence.Settlement.Usage)
	return evidence, nil
}

// completed records settled usage for the receipt. A reviewed correction settles
// the ledger but cannot attest that this usage was correct.
func (b *BoundProvider) completed(evidence TerminalEvidence, ack UsageAcknowledgement) bool {
	if ack.Status != UsageSettled || ack.ResolutionID != "" {
		return false
	}
	b.terminal = &evidence.Settlement
	return true
}

func (b *BoundProvider) MarkUnknown(ctx context.Context, reason string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.claim == nil {
		return ErrDispatchNotClaimed
	}
	return b.engine.MarkUnknown(ctx, *b.claim, reason)
}

type boundReceipt struct{ bound *BoundProvider }

func (r *boundReceipt) Complete(_ context.Context, out enforcement.Outcome) error {
	b := r.bound
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.terminal == nil {
		return ErrTerminalEvidenceRequired
	}
	if out.Usage != nil && !maps.Equal(out.Usage, b.terminal.Usage) {
		return ErrConflict
	}
	// Both direct and outbox paths set terminal only after durable settlement.
	return nil
}

func (r *boundReceipt) Abort(ctx context.Context) error {
	b := r.bound
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.engine.Abort(ctx, b.demand.Context.TenantID, b.demand.AttemptID)
}
