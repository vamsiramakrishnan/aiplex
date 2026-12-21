// Package accounting orchestrates one admitted attempt across dispatch, trusted
// native observations, durable terminal acknowledgement and recovery. It has no
// HTTP handler, credential, model transport or identity-verifier dependencies.
// QuotaPlex owns the atomic accounting rules; adapters supply verified demand and
// provider-specific evidence policy, never caller-supplied consumption claims.
package accounting

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/pkg/enforcement"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

type SettlementMode string

const (
	MeteredUsage SettlementMode = ""
	RequestCount SettlementMode = "request_count"
	AsyncBatch   SettlementMode = "async_batch"
)

// UsagePolicy is established by a trusted native adapter alongside the demand's
// pinned configuration digest. It maps native counters to exact policy meters.
// Strict requires cumulative observations and model-version evidence. Callbacks
// express native counter composition (TTL cache buckets, modality ceilings or
// whole-second billing), not admission or persistence. They must be immutable
// for this attempt and must never perform provider I/O.
type UsagePolicy struct {
	Profile, Plane, ModelVersion, FallbackModelVersion string
	Meters                                             map[string]string
	Mode                                               SettlementMode
	Strict                                             bool
	ExposureIsAllowance                                bool
	ZeroOnNotSent, ZeroOnRejection, ZeroOnCache        bool
	UnpricedOnRejection                                bool
	ValidateTerminal                                   func(map[string]int64) error
	ExceedsNativeBounds                                func(map[string]int64) bool
	// WithinFallback checks an independent full provider limit. Without
	// this proof an overrun always disables the binding generation.
	WithinFallback    func(map[string]int64) bool
	NormalizeTerminal func(map[string]int64) map[string]int64
}

type Config struct {
	Engine    *quotaplex.Engine
	Demand    quotaplex.Demand
	Policy    UsagePolicy
	Authorize quotaplex.DispatchAuthorizer
	// Admit may compose scheduling with Engine.Admit. It must durably admit the
	// original demand; returning allow alone creates no dispatch right.
	Admit func(context.Context, quotaplex.Demand) (quotaplex.Decision, error)
	// Quarantine persists a disproven exposure/model binding before its evidence
	// is acknowledged. A process-local flag is not a sufficient implementation.
	Quarantine func(ctx context.Context, observedModel, reason string) error
}

// Admit reserves every matched limit through the engine's single transaction
// and returns a lease with no dispatch claim yet. A canceled/failed pipeline
// admission cleans up unconsumed reservations using the same enforcement path.
func Admit(ctx context.Context, cfg Config) (*Lease, error) {
	if cfg.Engine == nil || cfg.Authorize == nil || cfg.Quarantine == nil || len(cfg.Policy.Meters) == 0 {
		return nil, fmt.Errorf("accounting requires an engine, authorizer, quarantine and metering policy")
	}
	switch cfg.Policy.Mode {
	case MeteredUsage, RequestCount, AsyncBatch:
	default:
		return nil, fmt.Errorf("invalid accounting settlement mode")
	}
	for counter, meter := range cfg.Policy.Meters {
		if counter == "" || meter == "" {
			return nil, fmt.Errorf("invalid accounting meter mapping")
		}
	}
	if cfg.Policy.Plane != cfg.Demand.Target.Plane || cfg.Policy.ModelVersion != cfg.Demand.Target.ModelVersion || cfg.Policy.Strict != cfg.Demand.RequireModelVersion {
		return nil, fmt.Errorf("accounting evidence policy disagrees with the admitted target")
	}
	cfg.Demand = cloneDemand(cfg.Demand)
	cfg.Policy.Meters = maps.Clone(cfg.Policy.Meters)
	admit := cfg.Admit
	if admit == nil {
		admit = cfg.Engine.Admit
	}
	bound, err := cfg.Engine.BindWithAdmission(cfg.Demand, cfg.Authorize, admit)
	if err != nil {
		return nil, err
	}
	pipeline, err := enforcement.New([]string{"quota"}, map[string]enforcement.Provider{"quota": bound})
	if err != nil {
		return nil, err
	}
	ticket, err := pipeline.Admit(ctx, cfg.Demand.Context)
	if err != nil {
		return nil, err
	}
	return &Lease{engine: cfg.Engine, bound: bound, ticket: ticket, demand: cfg.Demand, policy: cfg.Policy, quarantine: cfg.Quarantine}, nil
}

func cloneDemand(d quotaplex.Demand) quotaplex.Demand {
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
	d.Bounds = maps.Clone(d.Bounds)
	d.TokenBoundGroups = maps.Clone(d.TokenBoundGroups)
	d.ParentAttemptIDs = slices.Clone(d.ParentAttemptIDs)
	d.Budgets = slices.Clone(d.Budgets)
	for i := range d.Budgets {
		d.Budgets[i].Thresholds = slices.Clone(d.Budgets[i].Thresholds)
	}
	return d
}

func statusError(status int, code, message string) error {
	return &execution.StatusError{Status: status, Code: code, Message: message}
}

// ClassifyQuotaUnavailableError maps an underlying quota store or runtime
// error to a strictly bounded operational category for metrics and logs.
func ClassifyQuotaUnavailableError(err error) string {
	if err == nil {
		return "store_error"
	}
	if errors.Is(err, context.Canceled) {
		return "context_canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "40001"), strings.Contains(msg, "serialization"), strings.Contains(msg, "deadlock"), strings.Contains(msg, "sqlite_busy"), strings.Contains(msg, "database is locked"):
		return "serialization_conflict"
	case strings.Contains(msg, "too many clients"), strings.Contains(msg, "connection pool"), strings.Contains(msg, "connection refused"), strings.Contains(msg, "bad connection"), strings.Contains(msg, "broken pipe"):
		return "pool_timeout"
	case strings.Contains(msg, "not active"), strings.Contains(msg, "quarantined"), strings.Contains(msg, "not currently effective"), strings.Contains(msg, "not ready"):
		return "not_ready"
	default:
		return "store_error"
	}
}

// AdmissionError preserves transport-neutral decision facts in the shared
// execution error contract. Hosts may enrich a budget denial with safe details.
func AdmissionError(err error) error {
	var denied *quotaplex.AdmissionDenied
	if errors.As(err, &denied) {
		if info, ok := denied.ReasonInfo(); ok {
			status := &execution.StatusError{Status: info.HTTPStatus, Code: info.WireCode, Message: "quota admission denied", RetryAfter: denied.Decision.RetryAfter}
			if info.Reason == quotaplex.ReasonBudgetExhausted {
				// A window boundary is informative. It cannot guarantee that the
				// same request will fit or that funds will still be available.
				status.Headers = map[string]string{"X-Should-Retry": "false"}
			}
			return status
		}
		return &execution.StatusError{Status: 429, Code: "QUOTA_" + strings.ToUpper(denied.Decision.Reason), Message: "quota admission denied", RetryAfter: denied.Decision.RetryAfter}
	}
	if errors.Is(err, quotaplex.ErrConflict) || errors.Is(err, quotaplex.ErrInvalidTransition) || errors.Is(err, quotaplex.ErrDispatchClaimed) {
		return statusError(409, "QUOTA_ATTEMPT_CONFLICT", "quota attempt cannot be repeated with these facts")
	}
	category := ClassifyQuotaUnavailableError(err)
	log.Warn().Err(err).Str("category", category).Msg("quota admission unavailable")
	telemetry.Metrics().RecordQuotaUnavailableError(context.Background(), category)
	return statusError(503, "QUOTA_UNAVAILABLE", "quota admission unavailable")
}

// Keep event IDs byte-compatible with the original API host's digest contract.
func digest(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func validText(value string, required bool) bool {
	if value == "" {
		return !required
	}
	if len(value) > 1024 || strings.TrimSpace(value) != value || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
