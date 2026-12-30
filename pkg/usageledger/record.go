// Package usageledger keeps one append-only, tenant-scoped record per managed
// exchange on every plane. Records describe who called what, how it ended, the
// provider-normalized usage that was observed and the cost basis. They never
// contain prompts, completions, tool arguments, results or credentials.
//
// Unknown stays unknown: a usage counter the provider did not report is null,
// never zero, and a cost that neither a quota settlement nor an operator price
// establishes has basis "unknown" and no amount.
package usageledger

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
)

const (
	PlaneLLM    = "llmplex"
	PlaneMCP    = "mcplex"
	PlaneA2A    = "a2aplex"
	PlaneSkills = "skillsplex"
	PlaneMemory = "memplex"

	StatusOK      = "ok"
	StatusError   = "error"
	StatusDenied  = "denied"
	StatusUnknown = "unknown"

	SourceManaged       = "managed"
	SourceReported      = "reported"
	SourceEgressCallout = "egress_callout"

	UsageLowerBound = "lower_bound"
	UsageAmbiguous  = "ambiguous"
	UsagePartial    = "partial"
	// UsageBoundNone is a filter value only: records with no usage_bound.
	UsageBoundNone = "none"

	BasisSettled   = "settled"
	BasisEstimated = "estimated"
	BasisUnknown   = "unknown"
	// BasisReported is a cost the harness itself reported (for example Claude
	// Code's cost_usd). It is the sender's estimate, neither settled by a
	// provider invoice nor computed from an AIPlex price.
	BasisReported = "reported"

	// MaxTextLength bounds every identifier stored on a record.
	MaxTextLength = 512

	// MaxBudgetIDs bounds saved-budget attribution. Every budget in a tenant
	// inventory may match the same managed exchange.
	MaxBudgetIDs = 128
	// MaxCallerGroups bounds caller_groups on one record, matching WIF claim bounds.
	MaxCallerGroups = 1024
	// MaxCallerGroupLength bounds a single caller_groups entry (72-byte source prefix + 1024-byte WIF claim).
	MaxCallerGroupLength = 1100
	// MaxScale bounds fixed-point money precision, matching QuotaPlex meters.
	MaxScale = 18
	// MaxRecordTokens bounds any single-record token counter so malformed or
	// hostile reported telemetry cannot overflow 64-bit group sums in Summarize.
	MaxRecordTokens int64 = 1_000_000_000
	// MaxFinOpsIDLength bounds FinOps identifiers (discount_id, pr_correlation_id).
	MaxFinOpsIDLength = 128

	// FinOps billing tier dimensions.
	BillingTierIncludedPool = "included_pool"
	BillingTier1PPAYG       = "1p_payg"
	BillingTier3PPAYG       = "3p_payg"
	BillingTierPayGo        = "paygo"
	BillingTierUnknown      = "unknown"

	// FinOps workflow loop dimensions.
	WorkflowLoopInner   = "inner_loop"
	WorkflowLoopOuter   = "outer_loop"
	WorkflowLoopUnknown = "unknown"

	// FinOps actor origin dimensions.
	ActorOriginHuman   = "human"
	ActorOriginAgent   = "agent"
	ActorOriginUnknown = "unknown"

	// PR state values for ProductivityMetrics.
	PRStateOpen    = "open"
	PRStateMerged  = "merged"
	PRStateClosed  = "closed"
	PRStateUnknown = "unknown"
)

// ValidPlanes lists the supported AIPlex planes in wire order.
var ValidPlanes = []string{PlaneLLM, PlaneMCP, PlaneA2A, PlaneSkills, PlaneMemory}

// ValidPlane reports whether plane is a supported AIPlex usage-ledger plane.
func ValidPlane(plane string) bool {
	switch plane {
	case PlaneLLM, PlaneMCP, PlaneA2A, PlaneSkills, PlaneMemory:
		return true
	default:
		return false
	}
}

// IsAuthoritativeManagedSource reports whether s is an authoritative managed
// record source (access-point managed exchanges or egress callout
// settlements), as opposed to client-reported telemetry.
func IsAuthoritativeManagedSource(s string) bool {
	return s == SourceManaged || s == SourceEgressCallout
}

var (
	ErrNotFound = errors.New("usage record not found")
	ErrConflict = errors.New("usage record already exists")
	ErrInvalid  = errors.New("invalid usage record")
)

// Usage holds provider-normalized token counters. A nil counter is unknown;
// a zero counter is a reported zero.
type Usage struct {
	InputTokens      *int64 `json:"input_tokens"`
	OutputTokens     *int64 `json:"output_tokens"`
	CacheReadTokens  *int64 `json:"cache_read_tokens"`
	CacheWriteTokens *int64 `json:"cache_write_tokens"`
	ReasoningTokens  *int64 `json:"reasoning_tokens"`
	TotalTokens      *int64 `json:"total_tokens"`
	// UnitUsage holds per-modality token splits and non-token units (see
	// units.go). Each field is omitted when unknown.
	UnitUsage
}

// Counter names usable in group sums and price meters.
const (
	CounterInput      = "input_tokens"
	CounterOutput     = "output_tokens"
	CounterCacheRead  = "cache_read_tokens"
	CounterCacheWrite = "cache_write_tokens"
	CounterReasoning  = "reasoning_tokens"
	CounterTotal      = "total_tokens"
)

// TokenCounters lists the usage counters in their wire order.
var TokenCounters = []string{CounterInput, CounterOutput, CounterCacheRead, CounterCacheWrite, CounterReasoning, CounterTotal}

// Counter returns a counter by wire name; nil means unknown.
func (u *Usage) Counter(name string) *int64 {
	if u == nil {
		return nil
	}
	switch name {
	case CounterInput:
		return u.InputTokens
	case CounterOutput:
		return u.OutputTokens
	case CounterCacheRead:
		return u.CacheReadTokens
	case CounterCacheWrite:
		return u.CacheWriteTokens
	case CounterReasoning:
		return u.ReasoningTokens
	case CounterTotal:
		return u.TotalTokens
	}
	return nil
}

// Known reports whether at least one counter is known.
func (u *Usage) Known() bool {
	if u == nil {
		return false
	}
	for _, name := range TokenCounters {
		if u.Counter(name) != nil {
			return true
		}
	}
	return u.UnitUsage.known()
}

// ValidationOptions configures optional overrides for Record and Usage validation.
type ValidationOptions struct {
	// MaxTokens bounds any single-record token counter. Zero or negative uses MaxRecordTokens.
	MaxTokens int64 `json:"max_tokens,omitempty"`
}

func (o ValidationOptions) effectiveMaxTokens() int64 {
	if o.MaxTokens > 0 {
		return o.MaxTokens
	}
	return MaxRecordTokens
}

// Validate checks token and unit counter bounds and included-cache invariants.
func (u *Usage) Validate() error {
	return u.ValidateWith(ValidationOptions{})
}

// ValidateWith checks token and unit counter bounds using opts.
func (u *Usage) ValidateWith(opts ValidationOptions) error {
	if u == nil {
		return nil
	}
	maxTokens := opts.effectiveMaxTokens()
	for _, name := range TokenCounters {
		if v := u.Counter(name); v != nil {
			if *v < 0 {
				return invalid("usage counter %s is negative", name)
			}
			if *v > maxTokens {
				return invalid("usage counter %s exceeds max record tokens (%d)", name, maxTokens)
			}
		}
	}
	if u.InputTokens != nil && u.CacheReadTokens != nil && *u.CacheReadTokens > *u.InputTokens {
		return invalid("cached tokens exceed included input tokens")
	}
	return u.UnitUsage.validateWith(maxTokens)
}

// Cost is a fixed-point monetary amount: Amount minor units at Scale decimal
// places of Currency. Amount is a decimal integer string so totals stay exact
// for every JSON consumer. With basis "unknown" no currency or amount is set.
type Cost struct {
	Basis    string `json:"basis"`
	Currency string `json:"currency,omitempty"`
	Amount   string `json:"amount,omitempty"`
	Scale    uint8  `json:"scale"`
	// Exact is the unrounded amount in minor units as a fraction ("37/4" for
	// 9.25), set only when Amount was rounded up from it. Summaries add Exact
	// values before rounding once, so rounding does not accumulate.
	Exact string `json:"exact,omitempty"`
	// PriceID names the model-price an estimate used.
	PriceID string `json:"price_id,omitempty"`
	// BackfilledAt is set when the cost was computed after the record was
	// written, for a record whose cost was unknown at write time.
	BackfilledAt *time.Time `json:"backfilled_at,omitempty"`
	// GrossAmount and GrossExact record the undiscounted cost in the same
	// currency and scale when a ContractDiscount applied; Amount holds the net.
	GrossAmount         string `json:"gross_amount,omitempty"`
	GrossExact          string `json:"gross_exact,omitempty"`
	DiscountBasisPoints int64  `json:"discount_basis_points,omitempty"`
	DiscountID          string `json:"discount_id,omitempty"`
}

// MarshalJSON omits the scale of an unknown cost so it cannot be read as zero.
// A known cost also carries amount_decimal, the same value written as a decimal
// string ("6" at scale 6 is "0.000006"); it is derived from amount and scale,
// never stored, and amount and scale stay authoritative.
func (c Cost) MarshalJSON() ([]byte, error) {
	if c.Basis == BasisUnknown || c.Basis == "" {
		return json.Marshal(struct {
			Basis string `json:"basis"`
		}{BasisUnknown})
	}
	type plain Cost
	decimal, _ := DecimalString(c.Amount, c.Scale)
	var grossDecimal string
	if c.GrossAmount != "" {
		grossDecimal, _ = DecimalString(c.GrossAmount, c.Scale)
	}
	return json.Marshal(struct {
		plain
		AmountDecimal      string `json:"amount_decimal,omitempty"`
		GrossAmountDecimal string `json:"gross_amount_decimal,omitempty"`
	}{plain(c), decimal, grossDecimal})
}

// DecimalString writes a decimal-integer string of minor units at scale decimal
// places exactly, without floating point and without grouping: ("6", 6) is
// "0.000006" and ("250", 2) is "2.50". ok is false when amount is not a
// decimal integer.
func DecimalString(amount string, scale uint8) (string, bool) {
	sign, digits := "", amount
	if strings.HasPrefix(digits, "-") {
		sign, digits = "-", digits[1:]
	}
	if digits == "" {
		return "", false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		digits = "0"
	}
	n := int(scale)
	if n == 0 {
		if digits == "0" {
			sign = ""
		}
		return sign + digits, true
	}
	if len(digits) <= n {
		digits = strings.Repeat("0", n-len(digits)+1) + digits
	}
	whole, frac := digits[:len(digits)-n], digits[len(digits)-n:]
	if whole == "0" && strings.Trim(frac, "0") == "" {
		sign = ""
	}
	return sign + whole + "." + frac, true
}

// UnknownCost is the cost of an exchange no settlement or price establishes.
func UnknownCost() Cost { return Cost{Basis: BasisUnknown} }

// AmountInt parses the fixed-point amount.
func (c Cost) AmountInt() (*big.Int, bool) {
	if c.Amount == "" {
		return nil, false
	}
	value, ok := new(big.Int).SetString(c.Amount, 10)
	if !ok || value.Sign() < 0 || value.String() != c.Amount {
		return nil, false
	}
	return value, true
}

// Record is one managed or reported exchange.
type Record struct {
	ID         string    `json:"id"`
	TenantID   string    `json:"tenant_id"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	LatencyMS  int64     `json:"latency_ms"`
	// LatencyKnown distinguishes a measured 0ms sub-millisecond exchange from
	// a record whose latency was not observed (such as an OTLP log without a
	// duration attribute).
	LatencyKnown    bool   `json:"latency_known,omitempty"`
	Plane           string `json:"plane"`
	Provider        string `json:"provider,omitempty"`
	ResourceID      string `json:"resource_id,omitempty"`
	ResourceVersion string `json:"resource_version,omitempty"`
	ResourceDigest  string `json:"resource_digest,omitempty"`
	Operation       string `json:"operation,omitempty"`
	ModelID         string `json:"model_id,omitempty"`
	ModelVersion    string `json:"model_version,omitempty"`
	ToolName        string `json:"tool_name,omitempty"`
	SkillName       string `json:"skill_name,omitempty"`
	PrincipalID     string `json:"principal_id,omitempty"`
	// PrincipalDisplay is a human label for the principal (verified email,
	// display name or subject) recorded by the server when the identity was
	// verified. It is for display only; PrincipalID stays the key.
	PrincipalDisplay string `json:"principal_display,omitempty"`
	ActorID          string `json:"actor_id,omitempty"`
	// ActorDisplay is the verified actor subject (an agent), for display only.
	ActorDisplay string `json:"actor_display,omitempty"`
	// ClientID is the verified token's authorized party. A public OAuth client
	// id is attribution, not a security boundary.
	ClientID string `json:"client_id,omitempty"`
	// CallerGroups holds verified group identifiers for the caller when group
	// membership is known. Nil means group membership is unknown (serialized as
	// null); []string{} means verified membership in zero groups (serialized as []).
	CallerGroups []string `json:"caller_groups"`
	// AccessPointID and CallerKind are set only for exchanges that entered
	// through an access point; CallerKind is agent, user or client.
	AccessPointID string `json:"access_point_id,omitempty"`
	CallerKind    string `json:"caller_kind,omitempty"`
	// BudgetIDs are the tenant budgets the exchange drew from (its own and
	// every ancestor), recorded only for an attempt that was dispatched.
	BudgetIDs       []string `json:"budget_ids,omitempty"`
	RequestID       string   `json:"request_id,omitempty"`
	ParentRequestID string   `json:"parent_request_id,omitempty"`
	RootRequestID   string   `json:"root_request_id,omitempty"`
	DelegationRunID string   `json:"delegation_run_id,omitempty"`
	// TraceID and SpanID are the W3C identifiers of the exchange's span (the
	// CLIENT span of a managed exchange; for a record reported through the
	// legacy usage report, the SERVER span of the request that reported it;
	// for a record from harness telemetry, the ids on the harness's own log
	// event, empty when the event carried none). The trace continues the caller's
	// traceparent when it sent a valid one. They are generated whether or not
	// telemetry export is on, so logs, traces and records correlate.
	TraceID string `json:"trace_id,omitempty"`
	SpanID  string `json:"span_id,omitempty"`
	// ProviderStatus is the last native model round trip for which the gateway
	// received upstream HTTP response headers. It says nothing about body delivery.
	ProviderStatus int `json:"provider_status,omitempty"`
	// NotSent is true when the gateway verified that no upstream connection was
	// opened and zero request bytes were written (execution.Result.NotSent).
	NotSent        bool   `json:"not_sent,omitempty"`
	QuotaAttemptID string `json:"quota_attempt_id,omitempty"`
	Streaming      bool   `json:"streaming"`
	// Session is true for a WebSocket session exchange: one record covers the
	// whole session and its usage is final only with a terminal observation.
	Session    bool   `json:"session,omitempty"`
	Status     string `json:"status"`
	HTTPStatus int    `json:"http_status,omitempty"`
	ErrorClass string `json:"error_class,omitempty"`
	Source     string `json:"source"`
	// Harness, HarnessVersion and SessionID describe a reported record (see
	// telemetry_fields.go). They are labels the sender chose, never identity.
	Harness         string `json:"harness,omitempty"`
	HarnessVersion  string `json:"harness_version,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	ClientRequestID string `json:"client_request_id,omitempty"`
	// CallerSpanID is the span id of the traceparent the caller sent with a
	// managed request. It only correlates a reported record to this one.
	CallerSpanID       string            `json:"caller_span_id,omitempty"`
	ReportedAttributes map[string]string `json:"reported_attributes,omitempty"`
	// Tags are experiment labels from trusted access point configuration and
	// an operator-allowlisted request header (see telemetry_fields.go).
	Tags     map[string]string `json:"tags,omitempty"`
	Requests int64             `json:"requests"`
	Usage    *Usage            `json:"usage"`
	// UsageBound qualifies Usage when the exchange ended without final usage
	// evidence: "lower_bound" (the counters are what was observed before the
	// exchange ended), "ambiguous" (a resumed session whose counter
	// composition is unconfirmed) or "partial" (non-token units such as audio
	// seconds were reported but are not representable here). Empty means the
	// counters are the exchange's final reported usage (or unknown when nil).
	// Units the ledger holds (UnitUsage) no longer make a record partial.
	UsageBound string `json:"usage_bound,omitempty"`
	// Batch is true for an exchange that belongs to a provider batch job (its
	// creation, or the results fetch that settled it), so an operator
	// model-price with "batch": true can match it. No discount is built in.
	Batch bool `json:"batch,omitempty"`
	// ImageSize and ImageQuality are the billing dimensions the provider
	// reported for generated images (for example "1024x1024", "high").
	ImageSize    string `json:"image_size,omitempty"`
	ImageQuality string `json:"image_quality,omitempty"`
	// ServiceTier is the processing tier the provider reported for the
	// exchange (OpenAI service_tier, for example "default", "flex",
	// "priority"); "mixed" when parts of one exchange disagreed.
	ServiceTier string `json:"service_tier,omitempty"`
	// ServerTools counts provider-side tool requests the provider reported
	// (kind to count, for example web_search). See server_tools.go.
	ServerTools map[string]int64 `json:"server_tools,omitempty"`
	Cost        Cost             `json:"cost"`
	// ProviderLimits is the provider rate-limit metadata observed on the
	// managed exchange's native response, when any was reported.
	ProviderLimits *providerlimits.Limits `json:"provider_limits,omitempty"`
	// Hooks summarizes request-hook decisions on the exchange (hooks.go).
	// It never holds content or matched text.
	Hooks *HookSummary `json:"hooks,omitempty"`
	// ToolPolicyRule is the identifier of the tool policy rule that refused
	// the call (error_class tool_policy_denied or tool_policy_error). Empty
	// for a default deny and when no rule decided. Never arguments.
	ToolPolicyRule string `json:"tool_policy_rule,omitempty"`
	// PolicyID and PolicyRule identify the enforcing access policy and rule
	// that refused or decided the call. Empty when none decided. Never inputs/args.
	PolicyID         string   `json:"policy_id,omitempty"`
	PolicyRule       string   `json:"policy_rule,omitempty"`
	AuditPolicyRules []string `json:"audit_policy_rules,omitempty"`
	ApprovalID       string   `json:"approval_id,omitempty"`
	// Attempts, Backend and RoutingStrategy describe a routed access-point
	// exchange (routing.go): every attempt in order, the backend that
	// served, and the strategy. Provider, model and cost are those of the
	// backend that served.
	Attempts        []Attempt   `json:"attempts,omitempty"`
	Backend         *BackendRef `json:"backend,omitempty"`
	RoutingStrategy string      `json:"routing_strategy,omitempty"`
	// Cache is the response-cache outcome when the model has a cache.
	Cache *CacheInfo `json:"cache,omitempty"`
	// CachedResponseUsage is, on a cache hit, the usage of the original
	// exchange whose answer was replayed. It is not provider usage of this
	// exchange (Usage is zero and the cost basis is "cached") and summaries
	// do not add it to token totals.
	CachedResponseUsage *Usage `json:"cached_response_usage,omitempty"`

	// FinOps dimensions, gross/net cost attribution, and productivity signals.
	BillingTier  string               `json:"billing_tier,omitempty"`
	WorkflowLoop string               `json:"workflow_loop,omitempty"`
	ActorOrigin  string               `json:"actor_origin,omitempty"`
	GrossCostUSD string               `json:"gross_cost_usd,omitempty"`
	NetCostUSD   string               `json:"net_cost_usd,omitempty"`
	DiscountID   string               `json:"discount_id,omitempty"`
	DiscountPct  string               `json:"discount_pct,omitempty"`
	Productivity *ProductivityMetrics `json:"productivity,omitempty"`
}

// ProductivityMetrics holds metadata-only developer productivity counters and
// optional PR correlation metadata. Nil counters mean unknown, never zero.
type ProductivityMetrics struct {
	ToolCallsAccepted *int64 `json:"tool_calls_accepted,omitempty"`
	ToolCallsModified *int64 `json:"tool_calls_modified,omitempty"`
	ToolCallsRejected *int64 `json:"tool_calls_rejected,omitempty"`
	PRCorrelationID   string `json:"pr_correlation_id,omitempty"`
	PRState           string `json:"pr_state,omitempty"`
}

// EffectiveBillingTier returns BillingTier, normalizing "" on older records to BillingTierUnknown.
func (r Record) EffectiveBillingTier() string {
	if r.BillingTier == "" {
		return BillingTierUnknown
	}
	return r.BillingTier
}

// EffectiveWorkflowLoop returns WorkflowLoop, normalizing "" on older records to WorkflowLoopUnknown.
func (r Record) EffectiveWorkflowLoop() string {
	if r.WorkflowLoop == "" {
		return WorkflowLoopUnknown
	}
	return r.WorkflowLoop
}

// EffectiveActorOrigin returns ActorOrigin, normalizing "" on older records to ActorOriginUnknown.
func (r Record) EffectiveActorOrigin() string {
	if r.ActorOrigin == "" {
		return ActorOriginUnknown
	}
	return r.ActorOrigin
}

// NewID returns a random record identifier.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "ul_" + hex.EncodeToString(b[:])
}

func validText(v string, required bool) bool {
	if v == "" {
		return !required
	}
	if len(v) > MaxTextLength || !utf8.ValidString(v) {
		return false
	}
	for _, c := range v {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// ValidCurrency accepts three uppercase ASCII letters.
func ValidCurrency(v string) bool {
	if len(v) != 3 {
		return false
	}
	for _, c := range v {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Validate checks the record before it is stored.
func (r Record) Validate() error {
	return r.ValidateWith(ValidationOptions{})
}

// ValidateWith checks the record using optional configurable bounds.
func (r Record) ValidateWith(opts ValidationOptions) error {
	if err := r.validateCoreTextFields(); err != nil {
		return err
	}
	if err := r.validateCallerAndBounds(); err != nil {
		return err
	}
	if err := r.validateEnvelope(); err != nil {
		return err
	}
	if err := r.Usage.ValidateWith(opts); err != nil {
		return err
	}
	if err := r.validateTelemetryFields(); err != nil {
		return err
	}
	if err := r.Hooks.validate(); err != nil {
		return err
	}
	if err := validateServerTools(r.ServerTools); err != nil {
		return err
	}
	if err := r.validateRoutingWith(opts); err != nil {
		return err
	}
	if err := r.validateFinOpsAndProductivity(); err != nil {
		return err
	}
	return r.Cost.Validate()
}

// textField names one text field of a record for validation. Arrays of these
// are built on the stack, where a map literal would allocate on every check.
type textField struct {
	name, value string
}

func (r Record) validateCoreTextFields() error {
	for _, f := range [...]textField{{"id", r.ID}, {"tenant_id", r.TenantID}} {
		if !validText(f.value, true) {
			return invalid("%s required", f.name)
		}
	}
	for _, f := range [...]textField{
		{"provider", r.Provider}, {"resource_id", r.ResourceID}, {"resource_version", r.ResourceVersion},
		{"resource_digest", r.ResourceDigest}, {"operation", r.Operation}, {"model_id", r.ModelID},
		{"model_version", r.ModelVersion}, {"tool_name", r.ToolName}, {"skill_name", r.SkillName},
		{"principal_id", r.PrincipalID}, {"principal_display", r.PrincipalDisplay},
		{"actor_id", r.ActorID}, {"actor_display", r.ActorDisplay}, {"client_id", r.ClientID},
		{"access_point_id", r.AccessPointID}, {"request_id", r.RequestID}, {"parent_request_id", r.ParentRequestID}, {"root_request_id", r.RootRequestID}, {"delegation_run_id", r.DelegationRunID},
		{"trace_id", r.TraceID}, {"span_id", r.SpanID}, {"quota_attempt_id", r.QuotaAttemptID},
		{"error_class", r.ErrorClass}, {"tool_policy_rule", r.ToolPolicyRule},
		{"policy_id", r.PolicyID}, {"policy_rule", r.PolicyRule}, {"approval_id", r.ApprovalID},
		{"image_size", r.ImageSize}, {"image_quality", r.ImageQuality}, {"service_tier", r.ServiceTier},
	} {
		if !validText(f.value, false) {
			return invalid("%s is not bounded printable text", f.name)
		}
	}
	if len(r.PolicyID) > 128 {
		return invalid("policy_id is bounded to 128 bytes")
	}
	if len(r.PolicyRule) > 128 {
		return invalid("policy_rule is bounded to 128 bytes")
	}
	if len(r.AuditPolicyRules) > 16 {
		return invalid("audit_policy_rules is bounded to 16 entries")
	}
	for _, entry := range r.AuditPolicyRules {
		if entry == "" || len(entry) > 256 || !validText(entry, true) {
			return invalid("audit_policy_rules entries are bounded printable text")
		}
	}
	return nil
}

func (r Record) validateCallerAndBounds() error {
	switch r.CallerKind {
	case "", "agent", "user", "client":
	default:
		return invalid("caller_kind must be agent, user or client")
	}
	if len(r.CallerGroups) > MaxCallerGroups {
		return invalid("caller_groups is bounded to %d entries", MaxCallerGroups)
	}
	for _, grp := range r.CallerGroups {
		if !ValidCallerGroup(grp) {
			return invalid("caller_groups entries are bounded printable text")
		}
	}
	if len(r.BudgetIDs) > MaxBudgetIDs {
		return invalid("budget_ids is bounded to %d entries", MaxBudgetIDs)
	}
	for _, id := range r.BudgetIDs {
		if !validText(id, true) {
			return invalid("budget_ids entries are bounded printable text")
		}
	}
	switch r.UsageBound {
	case "", UsageLowerBound, UsageAmbiguous, UsagePartial:
	default:
		return invalid("usage_bound must be lower_bound, ambiguous or partial")
	}
	return nil
}

func (r Record) validateEnvelope() error {
	if !ValidPlane(r.Plane) {
		return invalid("plane must be llmplex, mcplex, a2aplex, skillsplex or memplex")
	}
	switch r.Status {
	case StatusOK, StatusError, StatusDenied, StatusUnknown:
	default:
		return invalid("status must be ok, error, denied or unknown")
	}
	if (r.DelegationRunID == "") != (r.RootRequestID == "") || r.DelegationRunID != "" && r.Source != SourceManaged {
		return invalid("managed delegation lineage requires a root request id and a run id on a managed record")
	}
	switch r.Source {
	case SourceManaged, SourceReported, SourceEgressCallout:
	default:
		return invalid("source must be managed, reported or egress_callout")
	}
	if r.StartedAt.IsZero() || r.FinishedAt.IsZero() || r.FinishedAt.Before(r.StartedAt) {
		return invalid("started_at and finished_at required in order")
	}
	if r.LatencyMS < 0 || r.Requests < 0 || r.HTTPStatus < 0 || r.HTTPStatus > 999 {
		return invalid("latency, requests and http_status must be nonnegative")
	}
	return nil
}

func validFinOpsID(v string, maxBytes int) bool {
	if v == "" {
		return true
	}
	if len(v) > maxBytes || strings.TrimSpace(v) != v || !utf8.ValidString(v) {
		return false
	}
	for _, c := range v {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// canonicalNonNegAmount reports whether v is a decimal integer that AmountInt
// accepts: digits only, with no sign and no leading zero, unless it is "0".
// It checks without allocating, so Cost.Validate can skip big.Int on the
// common path.
func canonicalNonNegAmount(v string) bool {
	if v == "" || (len(v) > 1 && v[0] == '0') {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

func validNonNegDecimal(v string) bool {
	if v == "" {
		return true
	}
	if len(v) > 64 {
		return false
	}
	whole, frac, hasDot := strings.Cut(v, ".")
	if whole == "" || (len(whole) > 1 && whole[0] == '0') {
		return false
	}
	for i := 0; i < len(whole); i++ {
		if whole[i] < '0' || whole[i] > '9' {
			return false
		}
	}
	if hasDot {
		if frac == "" {
			return false
		}
		for i := 0; i < len(frac); i++ {
			if frac[i] < '0' || frac[i] > '9' {
				return false
			}
		}
	}
	return true
}

func (r Record) validateFinOpsAndProductivity() error {
	switch r.BillingTier {
	case "", BillingTierIncludedPool, BillingTier1PPAYG, BillingTier3PPAYG, BillingTierPayGo, BillingTierUnknown:
	default:
		return invalid("billing_tier must be included_pool, 1p_payg, 3p_payg, paygo or unknown")
	}
	switch r.WorkflowLoop {
	case "", WorkflowLoopInner, WorkflowLoopOuter, WorkflowLoopUnknown:
	default:
		return invalid("workflow_loop must be inner_loop, outer_loop or unknown")
	}
	switch r.ActorOrigin {
	case "", ActorOriginHuman, ActorOriginAgent, ActorOriginUnknown:
	default:
		return invalid("actor_origin must be human, agent or unknown")
	}
	if !validFinOpsID(r.DiscountID, MaxFinOpsIDLength) {
		return invalid("discount_id must be bounded printable text up to %d bytes", MaxFinOpsIDLength)
	}
	if !validNonNegDecimal(r.GrossCostUSD) {
		return invalid("gross_cost_usd must be a canonical nonnegative decimal string")
	}
	if !validNonNegDecimal(r.NetCostUSD) {
		return invalid("net_cost_usd must be a canonical nonnegative decimal string")
	}
	if !validNonNegDecimal(r.DiscountPct) {
		return invalid("discount_pct must be a canonical nonnegative decimal string")
	}
	if r.DiscountPct != "" {
		pct, ok := new(big.Rat).SetString(r.DiscountPct)
		if !ok || pct.Sign() < 0 || pct.Cmp(big.NewRat(100, 1)) > 0 {
			return invalid("discount_pct must be between 0 and 100")
		}
	}
	return r.Productivity.validate()
}

func (p *ProductivityMetrics) validate() error {
	if p == nil {
		return nil
	}
	for name, v := range map[string]*int64{
		"tool_calls_accepted": p.ToolCallsAccepted,
		"tool_calls_modified": p.ToolCallsModified,
		"tool_calls_rejected": p.ToolCallsRejected,
	} {
		if v != nil && *v < 0 {
			return invalid("productivity.%s must be nonnegative", name)
		}
	}
	if !validFinOpsID(p.PRCorrelationID, MaxFinOpsIDLength) {
		return invalid("productivity.pr_correlation_id must be bounded printable text up to %d bytes", MaxFinOpsIDLength)
	}
	switch p.PRState {
	case "", PRStateOpen, PRStateMerged, PRStateClosed, PRStateUnknown:
	default:
		return invalid("productivity.pr_state must be open, merged, closed or unknown")
	}
	return nil
}

// DeduplicateCallerGroups returns nil when groups is nil (unknown membership),
// or a newly allocated deduplicated slice (preserving known-empty []string{}).
func DeduplicateCallerGroups(groups []string) []string {
	if groups == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(groups))
	out := make([]string, 0, len(groups))
	for _, g := range groups {
		if _, dup := seen[g]; !dup {
			seen[g] = struct{}{}
			out = append(out, g)
		}
	}
	return out
}

// ValidCallerGroup checks that a single group identifier is non-empty, bounded
// to MaxCallerGroupLength, trimmed, valid UTF-8, and free of control characters.
func ValidCallerGroup(value string) bool {
	if value == "" || len(value) > MaxCallerGroupLength || strings.TrimSpace(value) != value || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// SanitizeCallerGroups deduplicates groups and verifies every entry and total
// count fit ledger bounds. If groups is nil or exceeds ledger bounds, it
// returns nil (explicitly unknown, never truncated, so group-owner peer
// exclusion fails closed without discarding the exchange record).
func SanitizeCallerGroups(groups []string) []string {
	deduped := DeduplicateCallerGroups(groups)
	if deduped == nil || len(deduped) > MaxCallerGroups {
		return nil
	}
	for _, g := range deduped {
		if !ValidCallerGroup(g) {
			return nil
		}
	}
	return deduped
}

// Validate checks the cost basis and fixed-point amount.
func (c Cost) Validate() error {
	switch c.Basis {
	case BasisUnknown:
		if c.Currency != "" || c.Amount != "" || c.Scale != 0 || c.Exact != "" || c.PriceID != "" || c.BackfilledAt != nil || c.GrossAmount != "" || c.GrossExact != "" || c.DiscountBasisPoints != 0 || c.DiscountID != "" {
			return invalid("unknown cost cannot carry an amount")
		}
		return nil
	case BasisCached:
		if c.GrossAmount != "" || c.GrossExact != "" || c.DiscountBasisPoints != 0 || c.DiscountID != "" {
			return invalid("cached cost cannot carry gross or discount fields")
		}
		return validateCachedCost(c)
	case BasisSettled, BasisEstimated, BasisReported:
		if !ValidCurrency(c.Currency) || c.Scale > MaxScale {
			return invalid("cost needs a three-letter currency and scale up to %d", MaxScale)
		}
		if !canonicalNonNegAmount(c.Amount) || len(c.Amount) > 64 {
			return invalid("cost amount must be a nonnegative decimal integer")
		}
		if !validText(c.PriceID, false) {
			return invalid("cost price_id is not bounded printable text")
		}
		if c.Exact == "" && c.GrossAmount == "" && c.GrossExact == "" && c.DiscountBasisPoints == 0 && c.DiscountID == "" {
			// Nothing below can refuse this cost, so skip its big-number work.
			return nil
		}
		netAmt, ok := c.AmountInt()
		if !ok {
			return invalid("cost amount must be a nonnegative decimal integer")
		}
		var netRat *big.Rat
		if c.Exact != "" {
			exact, ok := new(big.Rat).SetString(c.Exact)
			if !ok || len(c.Exact) > 128 || exact.IsInt() || exact.Sign() < 0 || new(big.Rat).SetInt(netAmt).Cmp(exact) < 0 || new(big.Rat).SetInt(new(big.Int).Sub(netAmt, big.NewInt(1))).Cmp(exact) >= 0 {
				return invalid("cost exact must be a fraction rounded up to amount")
			}
			netRat = exact
		} else {
			netRat = new(big.Rat).SetInt(netAmt)
		}
		if c.GrossExact != "" && c.GrossAmount == "" {
			return invalid("cost gross_exact requires gross_amount")
		}
		if c.DiscountBasisPoints != 0 {
			if c.DiscountBasisPoints < 1 || c.DiscountBasisPoints > 10000 || c.GrossAmount == "" {
				return invalid("cost discount_basis_points must be between 1 and 10000 with gross_amount")
			}
		}
		if c.DiscountID != "" && (!validText(c.DiscountID, true) || c.GrossAmount == "") {
			return invalid("cost discount_id requires bounded printable text and gross_amount")
		}
		if c.GrossAmount != "" {
			grossAmt, ok := new(big.Int).SetString(c.GrossAmount, 10)
			if !ok || grossAmt.Sign() < 0 || grossAmt.String() != c.GrossAmount || len(c.GrossAmount) > 64 {
				return invalid("cost gross_amount must be a nonnegative decimal integer")
			}
			if grossAmt.Cmp(netAmt) < 0 {
				return invalid("cost gross_amount must not be less than net amount")
			}
			if c.GrossExact != "" {
				grossRat, ok := new(big.Rat).SetString(c.GrossExact)
				if !ok || len(c.GrossExact) > 128 || grossRat.IsInt() || grossRat.Sign() < 0 || new(big.Rat).SetInt(grossAmt).Cmp(grossRat) < 0 || new(big.Rat).SetInt(new(big.Int).Sub(grossAmt, big.NewInt(1))).Cmp(grossRat) >= 0 {
					return invalid("cost gross_exact must be a fraction rounded up to gross_amount")
				}
				if grossRat.Cmp(netRat) < 0 {
					return invalid("cost gross_exact must not be less than net cost")
				}
			}
		}
		return nil
	}
	return invalid("cost basis must be settled, estimated, reported, cached or unknown")
}

func copyInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	n := *v
	return &n
}

func cloneProductivity(p *ProductivityMetrics) *ProductivityMetrics {
	if p == nil {
		return nil
	}
	out := *p
	out.ToolCallsAccepted = copyInt64Ptr(p.ToolCallsAccepted)
	out.ToolCallsModified = copyInt64Ptr(p.ToolCallsModified)
	out.ToolCallsRejected = copyInt64Ptr(p.ToolCallsRejected)
	return &out
}

// Clone returns a deep copy so stores never share counter pointers.
func (r Record) Clone() Record {
	if r.Usage != nil {
		u := Usage{}
		u.InputTokens = copyInt64Ptr(r.Usage.InputTokens)
		u.OutputTokens = copyInt64Ptr(r.Usage.OutputTokens)
		u.CacheReadTokens = copyInt64Ptr(r.Usage.CacheReadTokens)
		u.CacheWriteTokens = copyInt64Ptr(r.Usage.CacheWriteTokens)
		u.ReasoningTokens = copyInt64Ptr(r.Usage.ReasoningTokens)
		u.TotalTokens = copyInt64Ptr(r.Usage.TotalTokens)
		u.UnitUsage = r.Usage.UnitUsage.clone()
		r.Usage = &u
	}
	r.ReportedAttributes, r.Tags = cloneLabels(r.ReportedAttributes), cloneLabels(r.Tags)
	r.Hooks = cloneHooks(r.Hooks)
	if r.ServerTools != nil {
		tools := make(map[string]int64, len(r.ServerTools))
		for k, v := range r.ServerTools {
			tools[k] = v
		}
		r.ServerTools = tools
	}
	if r.Cost.BackfilledAt != nil {
		at := *r.Cost.BackfilledAt
		r.Cost.BackfilledAt = &at
	}
	cloneRouting(&r)
	r.Productivity = cloneProductivity(r.Productivity)
	r.CallerGroups = DeduplicateCallerGroups(r.CallerGroups)
	r.BudgetIDs = append([]string(nil), r.BudgetIDs...)
	if len(r.BudgetIDs) == 0 {
		r.BudgetIDs = nil
	}
	r.AuditPolicyRules = append([]string(nil), r.AuditPolicyRules...)
	if len(r.AuditPolicyRules) == 0 {
		r.AuditPolicyRules = nil
	}
	return r
}

// Int64 returns a pointer to v, for building known counters.
func Int64(v int64) *int64 { return &v }
