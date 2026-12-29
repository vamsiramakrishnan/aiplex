package accounting

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/enforcement"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// RequireFallback disables the primary proof. New calls must reserve the
// independently attested full limit. Any stronger quarantine takes precedence.
const RequireFallback = "primary_bound_exceeded"

type Lease struct {
	mu                  sync.Mutex
	engine              *quotaplex.Engine
	bound               *quotaplex.BoundProvider
	ticket              *enforcement.Ticket
	demand              quotaplex.Demand
	policy              UsagePolicy
	quarantine          func(context.Context, string, string) error
	unreported          *Unreported
	claim               *quotaplex.DispatchClaim
	claimUncertain      bool
	resource            string // the provider's identifier of the call
	resourceStored      bool
	modelVersion        string // the first one observed
	modelChanged        bool   // another one was observed later
	providerObserved    bool
	consumptionObserved bool
	// notSent marks an attempt whose request provably never left (no
	// connection was established): it settles as zero requests.
	notSent bool
	// unpriced settles an answer served from the response cache with every
	// money meter at zero.
	unpriced          bool
	counters          execution.CumulativeUsage
	evidence          *quotaplex.TerminalEvidence
	acknowledged      bool
	completed         bool
	exposureViolation string
}

func (l *Lease) AttemptID() string       { return l.demand.AttemptID }
func (l *Lease) MeteringProfile() string { return l.policy.Profile }

// durableTimeout bounds one try to store something about a call.
const durableTimeout = 5 * time.Second

func durableContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return execution.CleanupContext(ctx, durableTimeout)
}

func (l *Lease) BeforeDispatch(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.claim != nil || l.claimUncertain {
		return statusError(409, "QUOTA_DISPATCH_CONFLICT", "dispatch has already been claimed")
	}
	claim, err := l.bound.ClaimDispatch(ctx)
	if err != nil {
		// A definite conflict belongs to an already claimed attempt; this
		// request must not relabel another live execution as unknown.
		if errors.Is(err, quotaplex.ErrDispatchClaimed) || errors.Is(err, quotaplex.ErrConflict) || errors.Is(err, quotaplex.ErrInvalidTransition) {
			return AdmissionError(err)
		}
		bounded, cancel := durableContext(ctx)
		defer cancel()
		info, readErr := l.engine.GetAttempt(bounded, l.demand.Context.TenantID, l.demand.AttemptID)
		if readErr != nil {
			l.claimUncertain = true
			l.unreported.note(l.key(), lostClaim(l.engine, l.key()), readErr)
		} else if info.Claim.Fence != 0 {
			copy := info.Claim
			l.claim = &copy
			if markErr := l.markUnknownLocked(bounded, claimUnacknowledged, quotaplex.PartialUsage{}); markErr != nil {
				return statusError(503, "QUOTA_UNKNOWN_UNACKNOWLEDGED", "uncertain execution could not be durably recorded")
			}
		}
		var status *execution.StatusError
		if errors.As(err, &status) {
			return status
		}
		return AdmissionError(err)
	}
	l.claim = &claim
	return nil
}

const claimUnacknowledged = "dispatch claim acknowledgement unavailable"

func (l *Lease) key() attemptKey {
	return attemptKey{tenant: l.demand.Context.TenantID, attempt: l.demand.AttemptID}
}

// lostClaim ends an attempt whose claim may be stored although the answer to it got
// lost. This process did not make the call. But another request with the same
// attempt may own the claim, so the attempt keeps its hold.
func lostClaim(engine *quotaplex.Engine, key attemptKey) report {
	return func(ctx context.Context) error {
		info, err := engine.GetAttempt(ctx, key.tenant, key.attempt)
		if err != nil || info.Claim.Fence == 0 {
			return err // an admission without a claim expires
		}
		return engine.MarkUnknown(ctx, info.Claim, claimUnacknowledged)
	}
}

func (l *Lease) markUnknownLocked(ctx context.Context, reason string, usage quotaplex.PartialUsage) error {
	engine, claim, resource := l.engine, *l.claim, l.resource // not the lease, which keeps the request in memory
	if l.resourceStored {
		resource = ""
	}
	mark := func(ctx context.Context) error {
		if resource != "" {
			if err := engine.RecordProviderResource(ctx, claim, resource); err != nil {
				return err
			}
		}
		return engine.MarkUnknownWithUsage(ctx, claim, reason, usage)
	}
	err := mark(ctx)
	l.unreported.note(l.key(), mark, err)
	return err
}

func (l *Lease) resourceLocked(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	if !validText(id, true) {
		return statusError(502, "QUOTA_RESOURCE_INVALID", "upstream resource identifier is invalid")
	}
	l.providerObserved = true
	if l.claim == nil {
		return quotaplex.ErrDispatchNotClaimed
	}
	// Streams can repeat the same identifier on every frame, including
	// terminal replays.
	if l.resource == id {
		return nil
	}
	if l.evidence != nil {
		return statusError(502, "QUOTA_RESOURCE_CHANGED", "resource cannot change after terminal evidence")
	}
	if l.resource != "" {
		return statusError(502, "QUOTA_RESOURCE_CHANGED", "upstream resource identifier changed")
	}
	if l.policy.Mode == AsyncBatch {
		// Without its identifier nobody could book the results of the batch.
		if err := l.engine.AwaitResults(ctx, *l.claim, id); err != nil {
			return statusError(503, "QUOTA_RESOURCE_UNACKNOWLEDGED", "upstream resource could not be durably pinned")
		}
		l.resource, l.resourceStored = id, true
		return nil
	}
	// Any other call reports its usage itself. Its identifier only helps to review a
	// call that did not, so a running call does not fail if the store does not take
	// it now: the end of the call brings it again.
	l.resource, l.resourceStored = id, l.engine.RecordProviderResource(ctx, *l.claim, id) == nil
	return nil
}

func (l *Lease) Resource(ctx context.Context, resource execution.Resource) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	bounded, cancel := durableContext(ctx)
	defer cancel()
	return l.resourceLocked(bounded, resource.ID)
}

func (l *Lease) Observe(ctx context.Context, observation execution.Observation) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.claim == nil {
		return quotaplex.ErrDispatchNotClaimed
	}
	if observation.Source != "upstream" || len(observation.Counters) > 64 {
		return statusError(502, "QUOTA_USAGE_UNTRUSTED", "usage is outside the trusted producer contract")
	}
	for _, value := range observation.Counters {
		if value < 0 {
			return statusError(502, "QUOTA_USAGE_INVALID", "upstream usage contains negative quantities")
		}
	}
	l.providerObserved = true
	for counter, value := range observation.Counters {
		if counter != "requests" && value > 0 {
			l.consumptionObserved = true
		}
	}
	// A final report that lacks a metered figure proves only what it has. Finish then
	// records the attempt as unknown.
	observation.Terminal = observation.Terminal && l.policy.complete(observation.Counters)
	bounded, cancel := durableContext(ctx)
	defer cancel()
	if err := l.resourceLocked(bounded, observation.ResourceID); err != nil {
		return err
	}
	if observation.ModelVersion != "" {
		if !validText(observation.ModelVersion, true) {
			return statusError(502, "QUOTA_MODEL_VERSION_INVALID", "upstream model version is invalid")
		}
		if l.modelVersion != "" && l.modelVersion != observation.ModelVersion {
			l.modelChanged = true
			if err := l.quarantine(bounded, observation.ModelVersion, "model_version_changed"); err != nil {
				return statusError(503, "QUOTA_QUARANTINE_UNACKNOWLEDGED", "model-version quarantine could not be persisted")
			}
			return statusError(502, "QUOTA_MODEL_VERSION_CHANGED", "upstream model version changed within the attempt")
		}
		l.modelVersion = observation.ModelVersion
		if !observation.Terminal && l.policy.ModelVersion != "" && l.modelVersion != l.policy.ModelVersion {
			if err := l.quarantine(bounded, l.modelVersion, "model_version_mismatch"); err != nil {
				return statusError(503, "QUOTA_QUARANTINE_UNACKNOWLEDGED", "model-version quarantine could not be persisted")
			}
			return statusError(502, "QUOTA_MODEL_VERSION_MISMATCH", "upstream model version differs from the configured authority")
		}
	}
	if l.policy.Strict {
		if !observation.Cumulative {
			return statusError(502, "QUOTA_USAGE_INVALID", "protected usage must be cumulative")
		}
		if err := l.counters.Observe(observation.Counters); err != nil {
			if errors.Is(err, execution.ErrUsageRegression) {
				return statusError(502, "QUOTA_USAGE_REGRESSED", "upstream cumulative usage regressed")
			}
			return statusError(502, "QUOTA_USAGE_INVALID", "upstream cumulative usage is invalid")
		}
		if !observation.Terminal && l.recordOverrun(l.counters.Snapshot()) {
			if err := l.quarantine(bounded, l.modelVersion, l.exposureViolation); err != nil {
				return statusError(503, "QUOTA_QUARANTINE_UNACKNOWLEDGED", "provider-exposure quarantine could not be persisted")
			}
			// Stop reuse of the disproven exposure profile immediately while
			// allowing this claimed stream to produce complete actual evidence.
		}
	} else if observation.Cumulative {
		// These counters only matter if the call ends without a final report. An
		// update that goes back does not end the call: the last valid one stays.
		if err := l.counters.Observe(observation.Counters); err != nil && !errors.Is(err, execution.ErrUsageRegression) {
			return statusError(502, "QUOTA_USAGE_INVALID", "upstream cumulative usage is invalid")
		}
	}
	if !observation.Terminal || l.policy.Mode == AsyncBatch {
		// A batch attempt settles only through SettleBatch.
		return nil
	}
	if l.policy.Mode == RequestCount {
		return l.terminalLocked(bounded, map[string]int64{"requests": 1, "tool_calls": 1})
	}
	if l.policy.NormalizeTerminal != nil {
		return l.terminalLocked(bounded, l.policy.NormalizeTerminal(observation.Counters))
	}
	return l.terminalLocked(bounded, observation.Counters)
}

// Missing counters remain unknown. Native adapters may additionally establish
// disjoint subsets sharing a ceiling; an allowance overrun is not a broken bound.
func (l *Lease) exceedsExposure(native map[string]int64) bool {
	if l.policy.ExposureIsAllowance {
		return false
	}
	for counter, meter := range l.policy.Meters {
		if value, known := native[counter]; known && value > l.demand.Bounds[meter] {
			return true
		}
	}
	return l.policy.ExceedsNativeBounds != nil && l.policy.ExceedsNativeBounds(native)
}

// A partial report can already disprove the primary limit. Later usage
// may also disprove the fallback, but can never rehabilitate either proof.
func (l *Lease) recordOverrun(native map[string]int64) bool {
	if !l.exceedsExposure(native) {
		return false
	}
	if l.policy.WithinFallback == nil || !l.policy.WithinFallback(native) {
		l.exposureViolation = "exposure_bound_exceeded"
	} else if l.exposureViolation == "" {
		l.exposureViolation = RequireFallback
	}
	return true
}

func (l *Lease) observedModelVersion() string {
	if l.modelVersion != "" {
		return l.modelVersion
	}
	return l.policy.FallbackModelVersion
}

// versionRefused reports an answer whose model version is not the one the exposure
// bound was computed for. A strict profile needs the version to be observed.
func (l *Lease) versionRefused() bool {
	observed := l.observedModelVersion()
	if observed == "" {
		return l.policy.Strict
	}
	return l.policy.ModelVersion != "" && observed != l.policy.ModelVersion
}

func (l *Lease) terminalLocked(ctx context.Context, native map[string]int64) error {
	if l.claim == nil {
		return quotaplex.ErrDispatchNotClaimed
	}
	if l.policy.ValidateTerminal != nil {
		if err := l.policy.ValidateTerminal(native); err != nil {
			return err
		}
	}
	usage := quotaplex.Vector{}
	for counter, meter := range l.policy.Meters {
		value, present := native[counter]
		if counter == "requests" {
			// One dispatched request; a provably unsent attempt is none.
			value, present = 1, true
			if n, given := native["requests"]; given && n == 0 && l.notSent {
				value = 0
			}
		}
		if !present || value < 0 {
			return statusError(502, "QUOTA_USAGE_INCOMPLETE", "terminal usage omits a protected meter")
		}
		usage[meter] = value
	}
	l.recordOverrun(native)
	producer := "native-model"
	if l.policy.Plane == "mcplex" {
		producer = "native-tool"
	}
	if l.policy.Plane == "a2aplex" {
		producer = "native-agent"
	}
	if l.policy.Plane == "skillsplex" {
		producer = "native-skill"
	}
	eventID, _ := digest([]string{l.demand.Context.TenantID, l.demand.AttemptID, producer, "terminal"})
	observedVer := l.observedModelVersion()
	evidence := quotaplex.TerminalEvidence{Version: quotaplex.Version, ProducerID: producer, ConfigurationDigest: l.demand.Target.ConfigurationDigest, Settlement: quotaplex.Settlement{TenantID: l.demand.Context.TenantID, AttemptID: l.demand.AttemptID, EventID: eventID, Claim: *l.claim, Usage: usage, ProviderResourceID: l.resource, Unpriced: l.unpriced}, ObservedModelVersion: observedVer, RequireModelVersion: l.policy.Strict}
	if l.evidence != nil {
		oldDigest, _ := digest(l.evidence)
		newDigest, _ := digest(evidence)
		if oldDigest != newDigest {
			return statusError(502, "QUOTA_TERMINAL_CHANGED", "terminal evidence changed on replay")
		}
		if l.completed {
			return nil
		}
	} else {
		l.evidence = &evidence
	}
	return l.flushTerminalLocked(ctx)
}

func (l *Lease) flushTerminalLocked(ctx context.Context) error {
	if l.evidence == nil {
		return quotaplex.ErrTerminalEvidenceRequired
	}
	mismatch := l.versionRefused()
	quarantine := func(context.Context) error { return nil }
	if mismatch || l.exposureViolation != "" {
		observed := l.observedModelVersion()
		if observed == "" {
			observed = "<missing>"
		}
		reason := l.exposureViolation
		if mismatch {
			reason = "model_version_mismatch"
		}
		store := l.quarantine
		quarantine = func(ctx context.Context) error { return store(ctx, observed, reason) }
	}
	// Accepted usage is safe even if it could not be settled yet: the recovery
	// worker settles it later. Usage of another model is only accepted.
	complete, repeat := l.bound.CompleteTerminal, l.engine.CompleteTerminal
	if mismatch {
		complete, repeat = l.engine.EnqueueTerminal, l.engine.EnqueueTerminal
	}
	evidence := *l.evidence
	again := func(ctx context.Context) error {
		if err := quarantine(ctx); err != nil {
			return err
		}
		_, err := repeat(ctx, evidence)
		return err
	}
	if err := quarantine(ctx); err != nil {
		l.unreported.note(l.key(), again, err)
		return statusError(503, "QUOTA_QUARANTINE_UNACKNOWLEDGED", "provider-exposure quarantine could not be persisted")
	}
	ack, err := complete(ctx, evidence)
	l.unreported.note(l.key(), again, err)
	if err != nil {
		return statusError(503, "QUOTA_USAGE_UNACKNOWLEDGED", "terminal usage could not be durably acknowledged")
	}
	l.acknowledged = true
	if !mismatch && !l.completed && ack.Status == quotaplex.UsageSettled {
		l.completed = l.ticket.Complete(ctx, enforcement.Outcome{Successful: true, Usage: l.evidence.Settlement.Usage}) == nil
	}
	if mismatch {
		return statusError(502, "QUOTA_MODEL_VERSION_MISMATCH", "upstream model version does not match its exposure authority")
	}
	return nil
}

func (l *Lease) Finish(ctx context.Context, result execution.Result) error {
	normalized, invalid := result.Normalize()
	l.mu.Lock()
	defer l.mu.Unlock()
	bounded, cancel := durableContext(ctx)
	defer cancel()
	if invalid == nil && ((l.providerObserved && (normalized.NotSent || normalized.Cached)) || (l.consumptionObserved && normalized.Rejected)) {
		invalid = fmt.Errorf("%w: disposition conflicts with observed provider facts", execution.ErrContradictoryResult)
	}
	if invalid != nil {
		if l.claim != nil && l.evidence == nil {
			invalid = errors.Join(invalid, l.markUnknownLocked(bounded, "contradictory execution evidence", quotaplex.PartialUsage{}))
		}
		return invalid
	}
	result = normalized
	if l.evidence != nil {
		if l.acknowledged {
			return nil
		}
		return l.flushTerminalLocked(bounded)
	}
	if l.claim == nil {
		if l.claimUncertain {
			return statusError(503, "QUOTA_DISPATCH_UNCERTAIN", "dispatch claim requires recovery")
		}
		return l.ticket.Abort(bounded)
	}
	return l.finishUnresolvedLocked(bounded, result)
}

func (l *Lease) finishUnresolvedLocked(bounded context.Context, result execution.Result) error {
	// A tool-usage call follows the same never-started rule as a model
	// exchange (pkg/execution dispatch.go); a request-count binding of a tool
	// call keeps its contract, so its result never carries these.
	if result.NotSent && l.policy.ZeroOnNotSent {
		// No request byte reached the provider (connection never
		// established): the attempt consumed nothing, not even a request, so
		// it settles at zero instead of leaving uncertain exposure. A routed
		// exchange retries or falls over to another attempt of its own.
		zero := map[string]int64{}
		for counter := range l.policy.Meters {
			zero[counter] = 0
		}
		zero["requests"] = 0
		if l.modelVersion == "" {
			l.modelVersion = l.policy.ModelVersion
		}
		l.notSent = true
		return l.terminalLocked(bounded, zero)
	}
	if l.policy.Mode == AsyncBatch {
		return l.finishBatchLocked(bounded, result)
	}
	// A cache hit (or an upstream agent rejection before processing, such as
	// 401/403/429) counts the request attempt while leaving every money meter
	// and cost budget at zero.
	l.unpriced = result.ResponseComplete && ((result.Cached && l.policy.ZeroOnCache) || (result.Rejected && l.policy.UnpricedOnRejection))
	if l.policy.Mode == RequestCount && result.ResponseComplete {
		return l.terminalLocked(bounded, map[string]int64{"requests": 1, "tool_calls": 1})
	}
	if result.ResponseComplete && ((result.Rejected && l.policy.ZeroOnRejection) || (result.Cached && l.policy.ZeroOnCache)) {
		// A documented not-processed rejection (see modelapi
		// rejectedBeforeProcessing), or an answer served from the AIPlex
		// response cache: one request, zero consumption. No model ran, so
		// the pinned target version stands as the version proof.
		zero := map[string]int64{"requests": 1}
		for counter := range l.policy.Meters {
			if counter != "requests" {
				zero[counter] = 0
			}
		}
		if l.modelVersion == "" {
			l.modelVersion = l.policy.ModelVersion
		}
		return l.terminalLocked(bounded, zero)
	}
	info, err := l.engine.GetAttempt(bounded, l.demand.Context.TenantID, l.demand.AttemptID)
	if err == nil && info.Decision.State == "settled" {
		return nil
	}
	usage := l.policy.partialUsage(l.counters.Snapshot(), result.OutputTextBytes)
	if err := l.markUnknownLocked(bounded, l.unknownReasonLocked(result), usage); err != nil {
		return statusError(503, "QUOTA_UNKNOWN_UNACKNOWLEDGED", "uncertain execution could not be durably recorded")
	}
	if result.ResponseComplete && result.Err == nil && !l.versionRefused() {
		return fmt.Errorf("%w: %w", execution.ErrUsageUnresolved, quotaplex.ErrTerminalEvidenceRequired)
	}
	return quotaplex.ErrTerminalEvidenceRequired
}

const usageUnavailable = "terminal usage unavailable"

func (l *Lease) unknownReasonLocked(result execution.Result) string {
	switch {
	case l.modelVersion != "" && l.policy.ModelVersion != "" && l.modelVersion != l.policy.ModelVersion:
		return quotaplex.UnknownModelMismatch
	case l.modelChanged:
		return quotaplex.UnknownModelChanged
	case result.CallerGone && !result.ResponseComplete:
		return quotaplex.UnknownClientDisconnected
	case result.EndedByUpstream():
		return quotaplex.UnknownProviderEnded
	}
	return usageUnavailable
}

func (l *Lease) Abort(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	bounded, cancel := durableContext(ctx)
	defer cancel()
	if l.claim != nil || l.claimUncertain {
		return quotaplex.ErrInvalidTransition
	}
	return l.ticket.Abort(bounded)
}

var _ execution.Lease = (*Lease)(nil)
var _ execution.AttemptReceipt = (*Lease)(nil)

// finishBatchLocked ends a batch-create exchange. A provider rejection is provider
// evidence that no batch exists and settles one request with zero for every other
// bound meter. An answer of success is evidence that one does, even if its id could
// not be read or recorded: the attempt then stays open (unknown) until SettleBatch
// or a review.
func (l *Lease) finishBatchLocked(ctx context.Context, result execution.Result) error {
	// One rule for every exchange: only a documented not-processed rejection
	// of the create itself (modelapi rejectedBeforeProcessing) releases it.
	// Later polls and results fetches are separate attempts and never release
	// an open batch.
	if result.ResponseComplete && result.Err == nil && result.Rejected {
		zero := map[string]int64{}
		for native := range l.policy.Meters {
			zero[native] = 0
		}
		if l.modelVersion == "" {
			l.modelVersion = l.policy.ModelVersion
		}
		return l.terminalLocked(ctx, zero)
	}
	reason := usageUnavailable
	if result.StatusCode >= 200 && result.StatusCode < 300 {
		if l.resource != "" && result.ResponseComplete && result.Err == nil {
			return nil // Resource recorded that the attempt waits
		}
		reason = quotaplex.UnknownAwaitingResults
	}
	if err := l.markUnknownLocked(ctx, reason, quotaplex.PartialUsage{}); err != nil {
		return statusError(503, "QUOTA_UNKNOWN_UNACKNOWLEDGED", "uncertain execution could not be durably recorded")
	}
	return quotaplex.ErrTerminalEvidenceRequired
}
