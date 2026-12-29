package api

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

// quotaPlan is everything admission decides before it compares the demand with
// what others have used: binding, verified subjects, bounds and draws. Making
// one writes and reserves nothing, so live calls and simulations share it. A
// refusal that needs neither a write nor a balance belongs in one of its steps.
type quotaPlan struct {
	invocation   QuotaInvocation
	tenant       quotaTenant
	lifecycle    *tenantExecutionFence // nil without a tenant directory
	binding      QuotaBinding
	fallback     bool
	unusable     error // why the binding is inactive, for the log
	now          time.Time
	accessPoint  *accessPointCall
	target       quotaplex.Target
	baseDigest   string
	nativeBounds map[string]int64
	proof        *QuotaBoundsProof
	budgets      budgetDraws
	task         *mcpTaskDispatch
	demand       quotaplex.Demand
}

// preflight reports the refusal a call gets whatever has been used so far. No
// refusal is not a promise of admission: remaining budget, rate and
// concurrency are compared only when a call is admitted.
func (h *QuotaHost) preflight(ctx context.Context, r *http.Request, in QuotaInvocation) (budgetDraws, error) {
	p, err := h.plan(ctx, r, in)
	if err != nil {
		return p.budgets, err
	}
	_, err = p.tenant.policy.Resolve(p.demand, p.now)
	var refused *quotaplex.ResolveError
	if errors.As(err, &refused) {
		denied := &quotaplex.AdmissionDenied{Decision: quotaplex.Decision{Reason: refused.Code, BudgetID: refused.BudgetID}}
		err = h.budgetAdmissionError(ctx, in.Context.TenantID, denied, p.budgets)
		var status *execution.StatusError
		if refused.BudgetID == "" && errors.As(err, &status) {
			status.Message = refused.Message // the caller of a live call is not told which rule
		}
		return p.budgets, err
	}
	if err != nil {
		return p.budgets, quotaStatus(503, "QUOTA_CONFIGURATION_UNAVAILABLE", "the quota policy cannot be evaluated")
	}
	return p.budgets, nil
}

// plan takes the steps in this order, so a call that several of them refuse
// always gets the same refusal. With an error it returns what it had.
func (h *QuotaHost) plan(ctx context.Context, r *http.Request, in QuotaInvocation) (quotaPlan, error) {
	var p quotaPlan
	if h == nil || r == nil {
		return p, quotaStatus(503, "QUOTA_UNAVAILABLE", "quota host unavailable")
	}
	// Re-proving exposure at dispatch must use the same native bytes admitted
	// here, even if an embedding reuses its request buffers or header map.
	in.Body = append([]byte(nil), in.Body...)
	in.Headers = in.Headers.Clone()
	p.invocation = in
	p.invocation.textCheck = new(quotaTextCheck)
	for _, step := range []func(context.Context, *http.Request, *quotaPlan) error{
		h.planTenant, h.planBinding, h.planCaller, h.planTarget, h.planBudgets, h.planBounds, h.planDemand,
	} {
		if err := step(ctx, r, &p); err != nil {
			return p, err
		}
	}
	return p, nil
}

func (h *QuotaHost) planTenant(ctx context.Context, r *http.Request, p *quotaPlan) error {
	if err := p.invocation.Context.Validate(); err != nil {
		return quotaStatus(401, "QUOTA_IDENTITY_REQUIRED", "verified execution context required")
	}
	tenant := p.invocation.Context.TenantID
	lifecycle, known := tenantExecutionFenceFrom(r.Context())
	if ctx != nil {
		if current, present := tenantExecutionFenceFrom(ctx); present {
			if known && current != lifecycle {
				return quotaStatus(http.StatusConflict, tenants.CodeChanged, "tenant authority changed between request contexts")
			}
			lifecycle, known = current, true
		}
	}
	if known {
		if lifecycle.TenantID != tenant {
			return quotaStatus(http.StatusForbidden, tenants.CodeRequired, "tenant authority does not match verified execution context")
		}
		p.lifecycle = &lifecycle
	}
	var ok bool
	if p.tenant, ok = h.tenants[tenant]; !ok {
		return quotaStatus(503, "QUOTA_TENANT_UNAVAILABLE", "quota tenant unavailable")
	}
	return nil
}

// errQuotaPolicyReplaced refuses a call on a replica whose policy is no longer the
// active one. A rollout replaces such a replica, so a later try reaches another.
var errQuotaPolicyReplaced = &execution.StatusError{
	Status: 503, Code: "QUOTA_CONFIGURATION_INACTIVE",
	Message:    "a newer quota policy is active and this replica is being replaced; the call was not sent and can be tried again",
	RetryAfter: 5 * time.Second,
}

func (h *QuotaHost) planBinding(ctx context.Context, _ *http.Request, p *quotaPlan) error {
	in := p.invocation
	var ok bool
	if p.binding, ok = h.bindingFor(p.tenant, in); !ok {
		return quotaStatus(503, "QUOTA_COVERAGE_UNAVAILABLE", "operation has no protected quota binding")
	}
	if p.fallback, p.unusable = h.bindingFallback(ctx, in.Context.TenantID, p.binding.ID); p.unusable != nil {
		if errors.Is(p.unusable, quotaplex.ErrConflict) {
			return errQuotaPolicyReplaced
		}
		return quotaStatus(503, "QUOTA_CONFIGURATION_INACTIVE", "quota binding is inactive or quarantined")
	}
	if in.Reauthorize == nil || in.Context.ResourceID != in.ResourceID {
		return quotaStatus(503, "QUOTA_BINDING_UNAVAILABLE", "trusted dispatch binding unavailable")
	}
	return nil
}

// bindingFor returns the configured binding of an operation. A shared agent or
// skill that has none is counted in requests, if the tenant has a request meter.
func (h *QuotaHost) bindingFor(tenant quotaTenant, in QuotaInvocation) (QuotaBinding, bool) {
	binding, ok := h.bindings[quotaBindingKey(in.Context.TenantID, in.Plane, in.ResourceID, in.OperationID, in.Model)]
	if ok {
		return binding, true
	}
	counted := QuotaBinding{
		TenantID: in.Context.TenantID, Plane: in.Plane, ResourceID: in.ResourceID, OperationID: in.OperationID,
		Model: in.Model, Profile: quotaProfileRequests,
	}
	switch {
	case in.Plane == "a2aplex" && in.OperationID == "invoke" && in.Target.Provider == "aiplex-agent":
		if binding, ok = h.bindings[quotaBindingKey(in.Context.TenantID, in.Plane, in.ResourceID, in.OperationID, "")]; ok {
			return binding, true
		}
		counted.ID, counted.Provider = "a2aplex:shared:"+in.ResourceID+":"+in.OperationID, "aiplex-agent"
	case in.Plane == "skillsplex" && (in.OperationID == "skills/bundle" || in.OperationID == "skills/mcp_read") && in.Model == "":
		counted.ID, counted.Provider = "skillsplex:"+in.ResourceID+":"+in.OperationID, "aiplex-skills"
	default:
		return QuotaBinding{}, false
	}
	meter, ok, _ := meterOfUnit(tenant.controls.Meters, "requests", "requests")
	if !ok {
		return QuotaBinding{}, false
	}
	counted.Meters = map[string]string{"requests": meter}
	return counted, true
}

func (h *QuotaHost) planCaller(ctx context.Context, r *http.Request, p *quotaPlan) error {
	in := p.invocation
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID != in.Context.PrincipalID || identity.ActorID != in.Context.ActorID {
		return quotaStatus(401, "QUOTA_IDENTITY_REQUIRED", "execution identity does not match verified caller")
	}
	p.now = h.clock().UTC()
	principal, actor, err := h.subjects(ctx, r, in.Context.TenantID, p.now)
	if err != nil {
		return err
	}
	request := in.Context
	request.MembershipSnapshotRef = &principal.Membership.Ref
	request.ApplicationID = identity.AuthorizedParty
	request.Purpose = "native-execution"
	funding, err := quotaHeader(in.Headers, "X-Aiplex-Funding-Account")
	if err != nil {
		return err
	}
	if configured := p.binding.FundingAccountID; configured != "" {
		if funding != "" && funding != configured {
			return quotaStatus(403, "QUOTA_FUNDING_DENIED", "funding account conflicts with operation policy")
		}
		funding = configured
	}
	attempt, logical, err := quotaAttempt(request, in.OperationID, in.Headers)
	if err != nil {
		return err
	}
	p.demand = quotaplex.Demand{
		Version: quotaplex.Version, Context: request, Principal: principal, Actor: actor,
		LogicalOperationID: logical, AttemptID: attempt, FundingAccountID: funding,
	}
	return nil
}

func (h *QuotaHost) planTarget(_ context.Context, r *http.Request, p *quotaPlan) error {
	in, binding, target := p.invocation, p.binding, p.invocation.Target
	if target.Provider == "" {
		target.Provider = binding.Provider
	}
	if target.Provider != binding.Provider || (target.ResourceID != "" && target.ResourceID != in.ResourceID) || (target.Operation != "" && target.Operation != in.OperationID) {
		return quotaStatus(503, "QUOTA_TARGET_UNAVAILABLE", "resolved quota target disagrees with binding")
	}
	target.Plane, target.ResourceID, target.Operation = in.Plane, in.ResourceID, in.OperationID
	if !binding.matchesBillingTarget(target) {
		return quotaStatus(503, "QUOTA_TARGET_UNAVAILABLE", "resolved provider authority disagrees with binding")
	}
	target.PoolID, target.ModelVersion = binding.PoolID, binding.ModelVersion
	p.accessPoint = accessPointCallFrom(r.Context())
	if err := p.accessPoint.applyQuotaTarget(*p.tenant.controls, &target); err != nil {
		return err
	}
	p.target = target
	return nil
}

func (h *QuotaHost) planBudgets(ctx context.Context, r *http.Request, p *quotaPlan) error {
	in, target := p.invocation, p.target
	project := ""
	if p.accessPoint != nil {
		project = p.accessPoint.Project
	}
	facts := budgetFactsWithModel(p.demand.Principal, p.demand.Actor, GetWIFIdentity(r.Context()), target, project, in.Model)
	if len(in.Models) == 1 {
		facts.Model = in.Models[0]
	} else {
		facts.Models = in.Models
	}
	if in.Plane == budgets.PlaneModels {
		facts.CanonicalModel, facts.ModelProvider = facts.Model, target.Provider
	}
	var err error
	if p.budgets, err = h.resolveBudgets(ctx, in.Context.TenantID, p.tenant, facts, in.Plane, in.DeploymentAction); err != nil {
		return err
	}
	if refusal := p.tenant.baic.enforce(target, in.BAICBillingTier, p.budgets.Draws); refusal != nil {
		return refusal
	}
	attempt := routeAttemptFrom(r.Context())
	if attempt == nil || p.tenant.baic.Mode == "" || target.Provider == modelapi.ProviderBusinessAICode || in.Plane != budgets.PlaneModels {
		return nil
	}
	mixed, err := attempt.route.hasBAIC(ctx)
	if err != nil {
		return err
	}
	if mixed {
		if refusal := requireSpendBudget(p.tenant.baic.FallbackBudgetID, p.budgets.Draws); refusal != nil {
			return refusal
		}
	}
	return nil
}

func (h *QuotaHost) planBounds(ctx context.Context, _ *http.Request, p *quotaPlan) error {
	var err error
	if p.baseDigest, err = h.configurationDigest(p); err != nil {
		return quotaStatus(503, "QUOTA_CONFIGURATION_UNAVAILABLE", "quota configuration cannot be pinned")
	}
	p.target.ConfigurationDigest = p.baseDigest
	if p.nativeBounds, p.proof, err = h.nativeBounds(ctx, p.binding, p.target, p.invocation, p.now, p.fallback); err != nil {
		return err
	}
	if p.proof != nil {
		p.target.ConfigurationDigest, err = quotaDigest(struct {
			Base  string
			Proof QuotaBoundsProof
		}{p.baseDigest, *p.proof})
		if err != nil {
			return err
		}
	}
	p.demand.Bounds = quotaplex.Vector{}
	for native, meter := range p.binding.Meters {
		quantity, present := p.nativeBounds[native]
		if !present || quantity < 0 {
			return quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "trusted quota exposure is incomplete")
		}
		p.demand.Bounds[meter] = quantity
	}
	return nil
}

// configurationDigest pins what must be the same when an attempt is replayed.
func (h *QuotaHost) configurationDigest(p *quotaPlan) (string, error) {
	digest, err := quotaDigest(struct {
		Binding       QuotaBinding
		Configuration any
		Target        quotaplex.Target
		MembershipAge time.Duration
	}{p.binding, p.invocation.Configuration, p.target, h.maxMembershipAge})
	if err != nil || p.lifecycle == nil {
		return digest, err
	}
	// A fresh HTTP request may otherwise replay an old admitted attempt or
	// queue entry after suspend/reactivate. Pin the original directory
	// generation before both replay fingerprints and bounds attestation.
	// Embedders without a lifecycle proof retain their existing digest.
	return quotaDigest(struct {
		Configuration string               `json:"configuration"`
		Tenant        tenantExecutionFence `json:"tenant_lifecycle"`
	}{digest, *p.lifecycle})
}

func (h *QuotaHost) planDemand(ctx context.Context, r *http.Request, p *quotaPlan) error {
	in, demand := p.invocation, &p.demand
	var err error
	demand.PayloadDigest, err = quotaDigest(struct {
		Method, Path, Query string
		Body                []byte
	}{in.Method, in.Path, in.RawQuery, in.Body})
	if err != nil {
		return err
	}
	parents := parentQuotaAttemptsFrom(ctx)
	if len(parents) == 0 {
		parents = parentQuotaAttemptsFrom(r.Context())
	}
	for _, id := range parents {
		if id != "" && id != demand.AttemptID {
			demand.ParentAttemptIDs = append(demand.ParentAttemptIDs, id)
		}
	}
	delegated, err := delegationFrom(r.Context()).costDraws(in, p.tenant.controls.Meters)
	if err != nil {
		return err
	}
	p.budgets.Draws = append(p.budgets.Draws, delegated...)
	if p.task = mcpTaskDispatchFrom(r.Context()); p.task != nil {
		p.budgets.Draws = append(p.budgets.Draws, p.task.draws...)
	}
	demand.Target, demand.Budgets = p.target, p.budgets.Draws
	demand.RequireModelVersion = quotaStrictProfile(p.binding.Profile)
	if p.proof != nil && p.proof.CombinedTokenBounds {
		if demand.TokenBoundGroups, err = combinedTokenGroups(p.binding); err != nil {
			return err
		}
	}
	return h.applyContractDiscount(ctx, in.Context.TenantID, p.target.Provider, p.target.ResourceID, in.Model, p.now, demand)
}

// combinedTokenGroups names the meters that share one ceiling. They come from
// the validated binding, never from request data. Other meters, optional cache
// writes included, keep independent ceilings.
func combinedTokenGroups(b QuotaBinding) (map[string]string, error) {
	if b.Provider != modelapi.ProviderBusinessAICode || (b.Profile != quotaProfileGemini && b.Profile != quotaProfileGeminiAgentic) {
		return nil, quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "combined token bounds require a Business AI Code text binding")
	}
	return map[string]string{
		b.Meters["uncached_input_tokens"]: "input",
		b.Meters["cached_tokens"]:         "input",
		b.Meters["output_tokens"]:         "output",
		b.Meters["thought_tokens"]:        "output",
	}, nil
}

// recheckPlan runs right before dispatch, when the call may have waited in a
// queue. It repeats what can have changed since the plan was made: the binding,
// the schedule, the caller's rights, the access point, memberships and the
// proof behind the bounds.
func (h *QuotaHost) recheckPlan(ctx context.Context, r *http.Request, p *quotaPlan, pinned quotaplex.Demand) error {
	if p.accessPoint != nil && p.accessPoint.admission != nil && p.accessPoint.admission.handler != nil {
		ctx = withCurrentAccessMemo(ctx, p.accessPoint.admission.handler)
	}
	tenant := p.demand.Context.TenantID
	fallback, err := h.bindingFallback(ctx, tenant, p.binding.ID)
	if err != nil {
		reportUnusableBinding(ctx, p, err, "quota binding inactive or unavailable before dispatch")
	}
	if errors.Is(err, quotaplex.ErrConflict) {
		return errQuotaPolicyReplaced
	}
	if err != nil || fallback != p.fallback {
		return quotaStatus(503, "QUOTA_CONFIGURATION_INACTIVE", "quota host configuration changed")
	}
	if h.admission != nil {
		if err := h.admission.Recheck(ctx, p.tenant.engine, pinned); err != nil {
			return quotaStatus(503, "QUOTA_SCHEDULER_INACTIVE", "assigned capacity or scheduling policy changed before dispatch")
		}
	}
	if err := p.invocation.Reauthorize(ctx); err != nil {
		if isExecutionAuthorityError(err) || isPolicyOrApprovalStatusError(err) {
			return err
		}
		return quotaStatus(403, "QUOTA_EXECUTION_REVOKED", "execution authority or configuration changed")
	}
	if err := p.accessPoint.recheckCall(ctx); err != nil {
		if isExecutionAuthorityError(err) {
			return err
		}
		var failure *execution.StatusError
		if errors.As(err, &failure) && failure.Status == http.StatusServiceUnavailable {
			return err
		}
		return quotaStatus(403, "QUOTA_ACCESS_POINT_CHANGED", "access point configuration or caller admission changed")
	}
	principal, actor, err := h.subjects(ctx, r, tenant, h.clock().UTC())
	if err != nil {
		return err
	}
	sameMembership := reflect.DeepEqual(principal, pinned.Principal) && reflect.DeepEqual(actor, pinned.Actor)
	if h.membership != nil {
		sameMembership = quotaSameSubjectEligibility(principal, pinned.Principal) && quotaSameActorEligibility(actor, pinned.Actor)
	}
	if !sameMembership {
		return quotaStatus(409, "QUOTA_MEMBERSHIP_CHANGED", "execution membership changed after admission")
	}
	if p.proof == nil {
		return nil
	}
	target := p.target
	target.ConfigurationDigest = p.baseDigest
	bounds, proof, err := h.nativeBounds(ctx, p.binding, target, p.invocation, h.clock().UTC(), p.fallback)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(bounds, p.nativeBounds) || !reflect.DeepEqual(proof, p.proof) {
		return quotaStatus(409, "QUOTA_BOUNDS_CHANGED", "provider exposure authority changed after admission")
	}
	return nil
}
