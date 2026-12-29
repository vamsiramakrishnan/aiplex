package api

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// QuotaHostConfig is operator-owned deployment configuration. It is not accepted
// from native invocation bodies, funding headers, or unverified identity claims.
type QuotaHostConfig struct {
	Organization     *quotaplex.OrganizationPolicy `json:"organization,omitempty"`
	Tenants          []QuotaTenantConfig           `json:"tenants"`
	Bindings         []QuotaBinding                `json:"bindings"`
	MaxMembershipAge time.Duration                 `json:"max_membership_age"`
}

type QuotaTenantConfig struct {
	BusinessAICode *BAICSpendPolicy `json:"business_ai_code,omitempty"`
	Policy         quotaplex.Policy `json:"policy"`
	ExpectedDigest string           `json:"expected_digest,omitempty"`
	Activate       bool             `json:"activate,omitempty"`
}

type QuotaBinding struct {
	ID               string            `json:"id"`
	TenantID         string            `json:"tenant_id"`
	Plane            string            `json:"plane"`
	ResourceID       string            `json:"resource_id"`
	OperationID      string            `json:"operation_id"`
	Model            string            `json:"model,omitempty"`
	Profile          string            `json:"profile"` // request-count or gemini-text
	FundingAccountID string            `json:"funding_account_id,omitempty"`
	Provider         string            `json:"provider"`
	PoolID           string            `json:"pool_id,omitempty"`
	BillingAccount   string            `json:"billing_account,omitempty"`
	Region           string            `json:"region,omitempty"`
	ModelVersion     string            `json:"model_version,omitempty"`
	Meters           map[string]string `json:"meters"`           // normalized native counter -> policy meter
	Limits           map[string]int64  `json:"limits,omitempty"` // reserved; nonempty values are rejected
}

// QuotaActorResolver must independently establish the actor's membership view.
// A delegated principal's groups cannot be copied to this subject.
type QuotaActorResolver interface {
	ResolveActor(context.Context, string, string, time.Time) (quotaplex.Subject, error)
}

// QuotaMembershipResolver resolves principal and actor independently against
// an operator-pinned authoritative directory. Configuration is part of the
// durable host epoch, so an old replica cannot keep using replaced trust keys.
type QuotaMembershipResolver interface {
	ResolveQuotaSubject(context.Context, string, *models.WIFIdentity, string, time.Time) (quotaplex.Subject, error)
	ConfigurationDigest() string
}

type QuotaAdmissionController interface {
	Admit(context.Context, *quotaplex.Engine, quotaplex.Demand) (quotaplex.Decision, error)
	Recheck(context.Context, *quotaplex.Engine, quotaplex.Demand) error
	ConfigurationDigest() string
}

type QuotaHostOption func(*QuotaHost) error

func WithQuotaMembershipResolver(resolver QuotaMembershipResolver) QuotaHostOption {
	return func(h *QuotaHost) error {
		if !quotaInterfacePresent(resolver) || !quotaCanonicalDigest(resolver.ConfigurationDigest()) {
			return fmt.Errorf("authoritative membership resolver manifest required")
		}
		h.membership = resolver
		return nil
	}
}

func WithQuotaAdmissionController(controller QuotaAdmissionController) QuotaHostOption {
	return func(h *QuotaHost) error {
		if !quotaInterfacePresent(controller) || !quotaCanonicalDigest(controller.ConfigurationDigest()) {
			return fmt.Errorf("quota admission controller required")
		}
		h.admission = controller
		return nil
	}
}

// WithQuotaReplica names this process in the attempts that it dispatches, by its ID
// in the register of replicas.
func WithQuotaReplica(id string) QuotaHostOption {
	return func(h *QuotaHost) error {
		h.replica = id
		return nil
	}
}

// WithQuotaPolicyHandover lets replicas with the policy that this process replaces go on
// for that long. See quotaplex.Engine.SetHandover.
func WithQuotaPolicyHandover(d time.Duration) QuotaHostOption {
	return func(h *QuotaHost) error {
		if d < 0 || d > quotaplex.MaxHandover {
			return fmt.Errorf("quota policy handover must be between 0 and %s", quotaplex.MaxHandover)
		}
		h.handover = d
		return nil
	}
}

// WithQuotaConditionChange sets a function that is told which tenant a binding
// was quarantined for, so that the alert goes out at once. It must not block.
func WithQuotaConditionChange(fn func(tenant string)) QuotaHostOption {
	return func(h *QuotaHost) error {
		h.conditionChanged = fn
		return nil
	}
}

func WithQuotaAlertSink(sink alerts.EventSink) QuotaHostOption {
	return func(h *QuotaHost) error {
		h.alertSink = sink
		return nil
	}
}

type QuotaBoundsRequest struct {
	TenantID        string
	BindingID       string
	Target          quotaplex.Target
	Model           string
	Body            []byte
	RequestedOutput int64
	At              time.Time
}

type QuotaBoundsProof struct {
	// Optional independently attested full ceilings for use after a primary
	// exposure violation. These share the target, digest and expiry of the proof.
	FallbackInput  int64 `json:"fallback_input,omitempty"`
	FallbackOutput int64 `json:"fallback_output,omitempty"`
	// CombinedTokenBounds attests that uncached and cached input jointly fit
	// the input ceiling, and candidates and thoughts jointly fit the request cap.
	CombinedTokenBounds bool `json:"combined_token_bounds,omitempty"`
	NativeBounds        map[string]int64
	EvidenceRef         string
	ExpiresAt           time.Time
	ConfigurationDigest string
	ModelVersion        string
}

// TrustedBoundsAuthority attests provider-enforced exposure limits. Estimates,
// caller-declared token counts and unconstrained operator maxima are not proof.
// Gemini deployment authorities must also expose ConfigurationDigest() string,
// a canonical SHA-256 manifest digest pinned by the versioned host configuration.
type TrustedBoundsAuthority interface {
	Bounds(context.Context, QuotaBoundsRequest) (QuotaBoundsProof, error)
}

type quotaTenant struct {
	baic   BAICSpendPolicy
	engine *quotaplex.Engine
	policy *quotaplex.CompiledPolicy
	// controls contains only the immutable admission metadata for this policy
	// generation. Never expose its maps or slices to callers. Live policy,
	// membership and budget checks still run at admission and dispatch.
	controls *quotaplex.Policy
}

type QuotaHost struct {
	tenants              map[string]quotaTenant
	bindings             map[quotaBindingCoordinate]QuotaBinding
	covered              map[quotaBindingCoordinate]bool // coordinates of bindings without their operation
	clock                func() time.Time
	actor                QuotaActorResolver
	membership           QuotaMembershipResolver
	admission            QuotaAdmissionController
	bounds               TrustedBoundsAuthority
	maxMembershipAge     time.Duration
	store                quotaplex.Store
	configurationDigests map[string]string
	alertSink            alerts.EventSink
	replica              string
	handover             time.Duration
	unreported           accounting.Unreported
	conditionChanged     func(tenant string)
	// budgets resolves a tenant's budget tree; nil means no tenant budgets.
	budgets BudgetSource
	// adjustments resolves per-principal / per-actor budget overrides and top-ups.
	adjustmentsMu sync.RWMutex
	adjustments   AdjustmentSource
	// MaxBudgetDraws bounds the budget windows one request may draw from;
	// <= 0 defaults to quotaplex.MaxDrawsPerDemand (256).
	MaxBudgetDraws int
}

// QuotaInvocation is constructed by a trusted model/tool adapter. BeforeDispatch
// must recheck the saved configuration and current execution grants.
type QuotaInvocation struct {
	// BAICBillingTier is resolved from the saved model surface, never the native request.
	BAICBillingTier string
	Context         contracts.RequestContext
	Plane           string
	ResourceID      string
	OperationID     string
	Model           string
	Models          []string // those that a batch without a single Model runs on
	Target          quotaplex.Target
	Body            []byte
	Method          string
	Path            string
	RawQuery        string
	Headers         http.Header
	Configuration   any
	Reauthorize     func(context.Context) error
	// SessionAllowance is the per-meter Live allowance window from the
	// saved surface configuration (websocket.token_allowance); 0 when the
	// surface does not meter sessions by token.
	SessionAllowance int64
	// UsageSemantics is the saved surface's declaration of a generic
	// compatible server's usage contract (provider.usage_semantics).
	UsageSemantics string
	// SessionMaxSeconds is the saved surface's maximum session length when
	// it meters OpenAI Live voice by seconds (websocket.metering "seconds");
	// 0 otherwise. A voice-seconds binding reserves it.
	SessionMaxSeconds int64
	// ToolMaxResponseBytes and ToolMaxDurationMilliseconds are the saved
	// tool connection's own bounds (0 when it sets none). A tool-usage
	// binding reserves them (quota_tool.go).
	ToolMaxResponseBytes        int64
	ToolMaxDurationMilliseconds int64
	// textCheck keeps what the text profile found in Body, so that the check just
	// before dispatch need not read a long prompt again (quota_text_check.go).
	textCheck *quotaTextCheck
	// DeploymentAction is set by the managed deployment path (never from a
	// request). A deployment action runs on the tool plane but is not a tool
	// call for budgets: a cost budget's include_tool_calls does not count it.
	DeploymentAction bool
}

// Prepare builds one typed, admitted execution lease shared by native model and
// tool transports. Its implementation also pins trusted membership and prices.
func (h *QuotaHost) Prepare(ctx context.Context, r *http.Request, invocation QuotaInvocation) (execution.Lease, error) {
	return h.prepare(ctx, r, invocation)
}
