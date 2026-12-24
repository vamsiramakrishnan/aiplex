package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"weak"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

const quotaProfileRequests = "request-count"
const quotaProfileGemini = "gemini-text"

func quotaDigest(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// Only durable identities and configuration pins need a digest. Local
// lookups compare all five exact coordinates directly.
type quotaBindingCoordinate struct{ tenant, plane, resource, operation, model string }

func quotaBindingKey(tenant, plane, resource, operation, model string) quotaBindingCoordinate {
	return quotaBindingCoordinate{tenant, plane, resource, operation, model}
}

func quotaCloneBinding(in QuotaBinding) QuotaBinding {
	meters := make(map[string]string, len(in.Meters))
	limits := make(map[string]int64, len(in.Limits))
	maps.Copy(meters, in.Meters)
	maps.Copy(limits, in.Limits)
	in.Meters, in.Limits = meters, limits
	return in
}
func quotaText(value string, required bool) bool {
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
func quotaInterfacePresent(value any) bool {
	if value == nil {
		return false
	}
	r := reflect.ValueOf(value)
	switch r.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return !r.IsNil()
	}
	return true
}

// NewQuotaHost validates every item before explicit operator activation. Its
// persistent host configuration head prevents stale bindings across replicas.
func NewQuotaHost(ctx context.Context, cfg QuotaHostConfig, store quotaplex.Store, clock func() time.Time, actor QuotaActorResolver, bounds TrustedBoundsAuthority, options ...QuotaHostOption) (*QuotaHost, error) {
	if ctx == nil || !quotaInterfacePresent(store) || len(cfg.Tenants) == 0 || len(cfg.Tenants) > 64 || len(cfg.Bindings) == 0 || len(cfg.Bindings) > 1024 {
		return nil, fmt.Errorf("quota host needs bounded tenants, bindings and transactional storage")
	}
	if clock == nil {
		clock = time.Now
	}
	if cfg.MaxMembershipAge == 0 {
		cfg.MaxMembershipAge = 5 * time.Minute
	}
	if cfg.MaxMembershipAge < time.Second || cfg.MaxMembershipAge > 24*time.Hour {
		return nil, fmt.Errorf("quota membership age must be between one second and 24 hours")
	}
	h := &QuotaHost{tenants: map[string]quotaTenant{}, bindings: make(map[quotaBindingCoordinate]QuotaBinding, len(cfg.Bindings)), covered: map[quotaBindingCoordinate]bool{}, clock: clock, actor: actor, bounds: bounds, maxMembershipAge: cfg.MaxMembershipAge, store: store, configurationDigests: map[string]string{}}
	for _, option := range options {
		if option == nil {
			return nil, fmt.Errorf("quota host option is nil")
		}
		if err := option(h); err != nil {
			return nil, err
		}
	}
	// Policy() deep-copies the whole policy. Take one owned snapshot per
	// tenant for binding validation and retain only the runtime controls.
	policies := make(map[string]quotaplex.Policy, len(cfg.Tenants))
	for _, tenant := range cfg.Tenants {
		if cfg.Organization != nil {
			if tenant.Policy.Organization != nil {
				return nil, fmt.Errorf("declare organization policy on the host or tenant, not both")
			}
			tenant.Policy.Organization = cfg.Organization
		}
		compiled, err := quotaplex.Compile(tenant.Policy)
		if err != nil {
			return nil, err
		}
		policy := compiled.Policy()
		id := policy.TenantID
		if _, exists := h.tenants[id]; exists {
			return nil, fmt.Errorf("duplicate quota tenant")
		}
		engine, err := quotaplex.NewEngine(compiled, store, clock)
		if err != nil {
			return nil, err
		}
		engine.SetReplica(h.replica)
		var baic BAICSpendPolicy
		if tenant.BusinessAICode != nil {
			baic = tenant.BusinessAICode.clone()
			if err := baic.validate(); err != nil {
				return nil, err
			}
			if err := baic.validateNativeTariffs(policy); err != nil {
				return nil, err
			}
		}
		policies[id] = policy
		controls := &quotaplex.Policy{
			Meters: policy.Meters, Budgets: policy.Budgets, Rates: policy.Rates,
			Concurrency: policy.Concurrency, Organization: policy.Organization,
		}
		h.tenants[id] = quotaTenant{engine: engine, policy: compiled, controls: controls, baic: baic}
	}
	seenIDs := map[string]bool{}
	for _, input := range cfg.Bindings {
		binding := quotaCloneBinding(input)
		for _, value := range []string{binding.ID, binding.TenantID, binding.ResourceID, binding.OperationID, binding.Provider} {
			if !quotaText(value, true) {
				return nil, fmt.Errorf("quota binding requires bounded exact coordinates")
			}
		}
		for _, value := range []string{binding.Model, binding.FundingAccountID, binding.PoolID, binding.BillingAccount, binding.Region, binding.ModelVersion} {
			if !quotaText(value, false) {
				return nil, fmt.Errorf("quota binding has invalid metadata")
			}
		}
		for _, value := range []string{binding.ResourceID, binding.OperationID, binding.Model} {
			if strings.Contains(value, "*") {
				return nil, fmt.Errorf("quota bindings require exact selectors, not wildcard patterns")
			}
		}
		if binding.Plane != "llmplex" && binding.Plane != "mcplex" && binding.Plane != "a2aplex" && binding.Plane != "skillsplex" {
			return nil, fmt.Errorf("quota binding plane is unsupported")
		}
		idKey := binding.TenantID + "\x00" + binding.ID
		if seenIDs[idKey] {
			return nil, fmt.Errorf("duplicate quota binding identity")
		}
		seenIDs[idKey] = true
		policy, ok := policies[binding.TenantID]
		if !ok {
			return nil, fmt.Errorf("quota binding references an unconfigured tenant")
		}
		if binding.Profile != quotaProfileRequests && binding.Profile != quotaProfileToolUsage && !quotaStrictProfile(binding.Profile) && !quotaExtendedProfile(binding.Profile) {
			return nil, fmt.Errorf("quota binding profile is unsupported")
		}
		if quotaStrictProfile(binding.Profile) && ((!quotaInterfacePresent(bounds) && binding.Profile != quotaProfileLiveAllowance) || binding.Plane != "llmplex" || binding.Model == "" || binding.ModelVersion == "") {
			return nil, fmt.Errorf("Gemini quota profile needs a trusted bounds authority and exact model version")
		}
		if quotaStrictProfile(binding.Profile) && !quotaProfileOperation(binding) {
			return nil, fmt.Errorf("token quota profile does not support this native operation")
		}
		if len(binding.Limits) > 0 {
			return nil, fmt.Errorf("binding limits are not an exposure authority; configure provider-limit evidence")
		}
		if len(binding.Meters) == 0 || len(binding.Meters) > 12 || binding.Meters["requests"] == "" {
			return nil, fmt.Errorf("quota binding requires a request meter and bounded mappings")
		}
		if quotaExtendedProfile(binding.Profile) {
			if err := validateExtendedBinding(binding, policy); err != nil {
				return nil, err
			}
		}
		if binding.Profile == quotaProfileToolUsage {
			if err := validateToolUsageBinding(binding, policy); err != nil {
				return nil, err
			}
		}
		seenMeters := map[string]bool{}
		for native, meterID := range binding.Meters {
			unit := ""
			if quotaExtendedProfile(binding.Profile) {
				unit = quotaExtendedMeterUnit(binding, native)
			} else if binding.Profile == quotaProfileToolUsage {
				unit = quotaToolUsageMeterUnits[native]
			} else {
				switch native {
				case "requests":
					unit = "requests"
				case "tool_calls":
					if binding.Plane == "mcplex" {
						unit = "calls"
					}
				default:
					if quotaStrictProfile(binding.Profile) && quotaProfileTokenCounter(binding.Profile, native) {
						unit = "tokens"
					}
				}
			}
			meter, known := policy.Meters[meterID]
			if unit == "" || !known || meter.Unit != unit || seenMeters[meterID] {
				return nil, fmt.Errorf("quota binding has incompatible or overlapping meter mappings")
			}
			seenMeters[meterID] = true
		}
		if quotaStrictProfile(binding.Profile) {
			for _, native := range quotaProfileCounters(binding.Profile) {
				if binding.Meters[native] == "" {
					return nil, fmt.Errorf("Gemini profile requires complete disjoint token mappings")
				}
			}
			if binding.Profile == quotaProfileLiveAllowance && len(binding.Meters) < 2 {
				return nil, fmt.Errorf("Live allowance profile requires at least one token meter")
			}
			if _, ok := quotaBindingCacheWrites(binding); !ok {
				return nil, fmt.Errorf("cache-write meters must map either the total or the complete per-TTL breakdown")
			}
		}
		if binding.FundingAccountID != "" {
			found := false
			for _, account := range policy.Accounts {
				if account.ID == binding.FundingAccountID {
					found = true
				}
			}
			if !found {
				return nil, fmt.Errorf("quota binding names an unknown funding account")
			}
		}
		key := quotaBindingKey(binding.TenantID, binding.Plane, binding.ResourceID, binding.OperationID, binding.Model)
		if _, exists := h.bindings[key]; exists {
			return nil, fmt.Errorf("duplicate quota operation binding")
		}
		h.bindings[key] = binding
		h.covered[quotaBindingKey(binding.TenantID, binding.Plane, binding.ResourceID, "", binding.Model)] = true
	}
	if err := h.configureHeads(ctx, cfg); err != nil {
		return nil, err
	}
	return h, nil
}

func (h *QuotaHost) Engines() map[string]*quotaplex.Engine {
	out := map[string]*quotaplex.Engine{}
	if h != nil {
		for tenant, value := range h.tenants {
			out[tenant] = value.engine
		}
	}
	return out
}
func (h *QuotaHost) Ready(ctx context.Context) error {
	if h == nil {
		return fmt.Errorf("quota host unavailable")
	}
	ids := make([]string, 0, len(h.tenants))
	for id := range h.tenants {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := h.assertActive(ctx, id); err != nil {
			return err
		}
	}
	return nil
}
func quotaStatus(status int, code, message string) error {
	return &execution.StatusError{Status: status, Code: code, Message: message}
}

func (h *QuotaHost) subjects(ctx context.Context, r *http.Request, tenant string, now time.Time) (quotaplex.Subject, *quotaplex.Subject, error) {
	identity := GetWIFIdentity(r.Context())
	if identity == nil {
		return quotaplex.Subject{}, nil, quotaStatus(401, "QUOTA_IDENTITY_REQUIRED", "verified quota identity required")
	}
	if h.membership != nil {
		principal, err := h.membership.ResolveQuotaSubject(ctx, tenant, identity, "principal", now)
		now = h.clock().UTC()
		kind := "agent"
		if identity.IsWorkforce {
			kind = "human"
		}
		if err != nil || !quotaResolvedSubjectValid(principal, tenant, identity.PrincipalID, kind, now, h.maxMembershipAge) {
			return quotaplex.Subject{}, nil, quotaStatus(503, "QUOTA_MEMBERSHIP_UNAVAILABLE", "authoritative principal membership unavailable")
		}
		quotaClampSubjectExpiry(&principal, h.maxMembershipAge)
		if identity.ActorID == "" {
			return principal, nil, nil
		}
		actor, err := h.membership.ResolveQuotaSubject(ctx, tenant, identity, "actor", now)
		now = h.clock().UTC()
		if err != nil || !quotaResolvedSubjectValid(principal, tenant, identity.PrincipalID, kind, now, h.maxMembershipAge) || !quotaResolvedSubjectValid(actor, tenant, identity.ActorID, "agent", now, h.maxMembershipAge) {
			return quotaplex.Subject{}, nil, quotaStatus(503, "QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE", "independent agent membership unavailable")
		}
		quotaClampSubjectExpiry(&actor, h.maxMembershipAge)
		return principal, &actor, nil
	}
	snapshot, err := auth.PrincipalMembership(identity, tenant, now)
	if err != nil {
		return quotaplex.Subject{}, nil, quotaStatus(503, "QUOTA_MEMBERSHIP_UNAVAILABLE", "authoritative principal membership unavailable")
	}
	source := auth.MembershipSource(identity.Provider, identity.PoolID)
	groups := make([]quotaplex.GroupRef, 0, len(snapshot.Groups))
	for _, qualified := range snapshot.Groups {
		prefix := source + ":"
		if !strings.HasPrefix(qualified, prefix) || strings.TrimPrefix(qualified, prefix) == "" {
			return quotaplex.Subject{}, nil, quotaStatus(503, "QUOTA_MEMBERSHIP_UNAVAILABLE", "principal group source is unavailable")
		}
		groups = append(groups, quotaplex.GroupRef{Source: source, ID: strings.TrimPrefix(qualified, prefix)})
	}
	expires := snapshot.ExpiresAt
	maxExpiry := snapshot.IssuedAt.Add(h.maxMembershipAge)
	if maxExpiry.Before(expires) {
		expires = maxExpiry
	}
	if !expires.After(now) {
		return quotaplex.Subject{}, nil, quotaStatus(503, "QUOTA_MEMBERSHIP_STALE", "principal membership requires refresh")
	}
	kind := "agent"
	if identity.IsWorkforce {
		kind = "human"
	}
	principal := quotaplex.Subject{ID: identity.PrincipalID, Kind: kind, Membership: quotaplex.Membership{Ref: snapshot.Ref, TenantID: tenant, SubjectID: identity.PrincipalID, Groups: groups, IssuedAt: snapshot.IssuedAt, ExpiresAt: expires}}
	if identity.ActorID == "" {
		return principal, nil, nil
	}
	var actor quotaplex.Subject
	var actorErr error
	if quotaInterfacePresent(h.actor) {
		actor, actorErr = h.actor.ResolveActor(ctx, tenant, identity.ActorID, now)
	} else if fedSnapshot, err := auth.FederatedActorMembership(identity, tenant, now); err == nil {
		actor = quotaplex.Subject{
			ID:   identity.ActorID,
			Kind: "agent",
			Membership: quotaplex.Membership{
				Ref:       fedSnapshot.Ref,
				TenantID:  tenant,
				SubjectID: identity.ActorID,
				Groups:    []quotaplex.GroupRef{},
				IssuedAt:  fedSnapshot.IssuedAt,
				ExpiresAt: fedSnapshot.ExpiresAt,
			},
		}
	} else {
		return quotaplex.Subject{}, nil, quotaStatus(503, "QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE", "independent agent membership required")
	}
	if actorErr != nil || actor.ID != identity.ActorID || actor.Kind != "agent" || actor.Membership.TenantID != tenant || actor.Membership.SubjectID != actor.ID || actor.Membership.IssuedAt.IsZero() || actor.Membership.IssuedAt.After(now) || !actor.Membership.ExpiresAt.After(now) {
		return quotaplex.Subject{}, nil, quotaStatus(503, "QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE", "independent agent membership unavailable")
	}
	actorExpiry := actor.Membership.IssuedAt.Add(h.maxMembershipAge)
	if actorExpiry.Before(actor.Membership.ExpiresAt) {
		actor.Membership.ExpiresAt = actorExpiry
	}
	if !actor.Membership.ExpiresAt.After(now) {
		return quotaplex.Subject{}, nil, quotaStatus(503, "QUOTA_ACTOR_MEMBERSHIP_STALE", "agent membership requires refresh")
	}
	return principal, &actor, nil
}

func quotaHeader(headers http.Header, key string) (string, error) {
	values := headers.Values(key)
	if len(values) == 0 {
		return "", nil
	}
	if len(values) != 1 || len(values[0]) > 256 || !quotaText(values[0], true) {
		return "", quotaStatus(400, "QUOTA_INVALID_HEADER", "invalid quota request metadata")
	}
	return values[0], nil
}
func quotaAttempt(request contracts.RequestContext, operation string, headers http.Header) (string, string, error) {
	key, err := quotaHeader(headers, "Idempotency-Key")
	if err != nil {
		return "", "", err
	}
	if key == "" {
		var random [32]byte
		if _, err = rand.Read(random[:]); err != nil {
			return "", "", err
		}
		key = hex.EncodeToString(random[:])
	}
	digest, err := quotaDigest([]string{request.TenantID, request.PrincipalID, request.ActorID, request.ApplicationID, request.ResourceID, operation, key})
	if err != nil {
		return "", "", err
	}
	logicalKey, err := quotaHeader(headers, "X-Aiplex-Operation-Id")
	if err != nil {
		return "", "", err
	}
	logicalDigest := digest
	if logicalKey != "" {
		logicalDigest, err = quotaDigest([]string{request.TenantID, request.PrincipalID, request.ActorID, request.ApplicationID, logicalKey})
		if err != nil {
			return "", "", err
		}
	}
	return "attempt-" + digest, "operation-" + logicalDigest, nil
}
func quotaAdmissionError(err error) error {
	return accounting.AdmissionError(err)
}

// quotaPlan is everything admission decides before it compares the demand with
// what others have used: binding, verified subjects, bounds and draws. Making
// one writes and reserves nothing, so live calls and simulations share it. A
// refusal that needs neither a write nor a balance belongs in plan.
type quotaPlan struct {
	invocation   QuotaInvocation
	tenant       quotaTenant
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

func (h *QuotaHost) plan(ctx context.Context, r *http.Request, in QuotaInvocation) (p quotaPlan, err error) {
	if h == nil || r == nil {
		return p, quotaStatus(503, "QUOTA_UNAVAILABLE", "quota host unavailable")
	}
	// Re-proving exposure at dispatch must use the same native bytes admitted
	// here, even if an embedding reuses its request buffers or header map.
	in.Body = append([]byte(nil), in.Body...)
	in.Headers = in.Headers.Clone()
	if err := in.Context.Validate(); err != nil {
		return p, quotaStatus(401, "QUOTA_IDENTITY_REQUIRED", "verified execution context required")
	}
	lifecycle, hasLifecycle := tenantExecutionFenceFrom(r.Context())
	if ctx != nil {
		if callLifecycle, present := tenantExecutionFenceFrom(ctx); present {
			if hasLifecycle && callLifecycle != lifecycle {
				return p, quotaStatus(http.StatusConflict, tenants.CodeChanged, "tenant authority changed between request contexts")
			}
			lifecycle, hasLifecycle = callLifecycle, true
		}
	}
	if hasLifecycle && lifecycle.TenantID != in.Context.TenantID {
		return p, quotaStatus(http.StatusForbidden, tenants.CodeRequired, "tenant authority does not match verified execution context")
	}
	tenant, ok := h.tenants[in.Context.TenantID]
	if !ok {
		return p, quotaStatus(503, "QUOTA_TENANT_UNAVAILABLE", "quota tenant unavailable")
	}
	key := quotaBindingKey(in.Context.TenantID, in.Plane, in.ResourceID, in.OperationID, in.Model)
	binding, ok := h.bindings[key]
	if !ok && in.Plane == "a2aplex" && in.OperationID == "invoke" && in.Target.Provider == "aiplex-agent" && in.Model != "" {
		binding, ok = h.bindings[quotaBindingKey(in.Context.TenantID, in.Plane, in.ResourceID, in.OperationID, "")]
	}
	if !ok && in.Plane == "skillsplex" && (in.OperationID == "skills/bundle" || in.OperationID == "skills/mcp_read") && in.Model == "" {
		if reqMeter, hasMeter, _ := meterOfUnit(tenant.controls.Meters, "requests", "requests"); hasMeter {
			binding = QuotaBinding{
				ID:          "skillsplex:" + in.ResourceID + ":" + in.OperationID,
				TenantID:    in.Context.TenantID,
				Plane:       "skillsplex",
				ResourceID:  in.ResourceID,
				OperationID: in.OperationID,
				Profile:     quotaProfileRequests,
				Provider:    "aiplex-skills",
				Meters:      map[string]string{"requests": reqMeter},
			}
			ok = true
		}
	}
	if !ok && in.Plane == "a2aplex" && in.OperationID == "invoke" && in.Target.Provider == "aiplex-agent" {
		if reqMeter, hasMeter, _ := meterOfUnit(tenant.controls.Meters, "requests", "requests"); hasMeter {
			binding = QuotaBinding{
				ID:          "a2aplex:shared:" + in.ResourceID + ":" + in.OperationID,
				TenantID:    in.Context.TenantID,
				Plane:       "a2aplex",
				ResourceID:  in.ResourceID,
				OperationID: in.OperationID,
				Model:       in.Model,
				Profile:     quotaProfileRequests,
				Provider:    "aiplex-agent",
				Meters:      map[string]string{"requests": reqMeter},
			}
			ok = true
		}
	}
	if !ok {
		return p, quotaStatus(503, "QUOTA_COVERAGE_UNAVAILABLE", "operation has no protected quota binding")
	}
	fallback, err := h.bindingFallback(ctx, in.Context.TenantID, binding.ID)
	if err != nil {
		p.binding, p.unusable = binding, err
		return p, quotaStatus(503, "QUOTA_CONFIGURATION_INACTIVE", "quota binding is inactive or quarantined")
	}
	if in.Reauthorize == nil || in.Context.ResourceID != in.ResourceID {
		return p, quotaStatus(503, "QUOTA_BINDING_UNAVAILABLE", "trusted dispatch binding unavailable")
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID != in.Context.PrincipalID || identity.ActorID != in.Context.ActorID {
		return p, quotaStatus(401, "QUOTA_IDENTITY_REQUIRED", "execution identity does not match verified caller")
	}
	now := h.clock().UTC()
	principal, actor, err := h.subjects(ctx, r, in.Context.TenantID, now)
	if err != nil {
		return p, err
	}
	request := in.Context
	request.MembershipSnapshotRef = &principal.Membership.Ref
	request.ApplicationID = identity.AuthorizedParty
	request.Purpose = "native-execution"
	requestedFunding, err := quotaHeader(in.Headers, "X-Aiplex-Funding-Account")
	if err != nil {
		return p, err
	}
	if binding.FundingAccountID != "" && requestedFunding != "" && requestedFunding != binding.FundingAccountID {
		return p, quotaStatus(403, "QUOTA_FUNDING_DENIED", "funding account conflicts with operation policy")
	}
	if requestedFunding == "" {
		requestedFunding = binding.FundingAccountID
	}
	attempt, logical, err := quotaAttempt(request, in.OperationID, in.Headers)
	if err != nil {
		return p, err
	}
	target := in.Target
	if target.Provider == "" {
		target.Provider = binding.Provider
	}
	if target.Provider != binding.Provider || (target.ResourceID != "" && target.ResourceID != in.ResourceID) || (target.Operation != "" && target.Operation != in.OperationID) {
		return p, quotaStatus(503, "QUOTA_TARGET_UNAVAILABLE", "resolved quota target disagrees with binding")
	}
	target.Plane, target.ResourceID, target.Operation = in.Plane, in.ResourceID, in.OperationID
	if !binding.matchesBillingTarget(target) {
		return p, quotaStatus(503, "QUOTA_TARGET_UNAVAILABLE", "resolved provider authority disagrees with binding")
	}
	target.PoolID, target.ModelVersion = binding.PoolID, binding.ModelVersion
	accessPoint := accessPointCallFrom(r.Context())
	if err := accessPoint.applyQuotaTarget(*tenant.controls, &target); err != nil {
		return p, err
	}
	project := ""
	if accessPoint != nil {
		project = accessPoint.Project
	}
	facts := budgetFactsWithModel(principal, actor, identity, target, project, in.Model)
	if in.Plane == budgets.PlaneModels {
		facts.CanonicalModel, facts.ModelProvider = in.Model, target.Provider
	}
	budgetSet, err := h.resolveBudgets(ctx, in.Context.TenantID, tenant, facts, in.Plane, in.DeploymentAction)
	p.budgets = budgetSet
	if err != nil {
		return p, err
	}
	if err := tenant.baic.enforce(target, in.BAICBillingTier, budgetSet.Draws); err != nil {
		return p, err
	}
	if a := routeAttemptFrom(r.Context()); a != nil && tenant.baic.Mode != "" && target.Provider != modelapi.ProviderBusinessAICode && in.Plane == budgets.PlaneModels {
		mixed, err := a.route.hasBAIC(ctx)
		if err != nil {
			return p, err
		}
		if mixed {
			if refusal := requireSpendBudget(tenant.baic.FallbackBudgetID, budgetSet.Draws); refusal != nil {
				return p, refusal
			}
		}
	}
	configuration := struct {
		Binding       QuotaBinding
		Configuration any
		Target        quotaplex.Target
		MembershipAge time.Duration
	}{binding, in.Configuration, target, h.maxMembershipAge}
	baseDigest, err := quotaDigest(configuration)
	if err != nil {
		return p, quotaStatus(503, "QUOTA_CONFIGURATION_UNAVAILABLE", "quota configuration cannot be pinned")
	}
	if hasLifecycle {
		// A fresh HTTP request may otherwise replay an old admitted attempt or
		// queue entry after suspend/reactivate. Pin the original directory
		// generation before both replay fingerprints and bounds attestation.
		// Embedders without a lifecycle proof retain their existing digest.
		baseDigest, err = quotaDigest(struct {
			Configuration string               `json:"configuration"`
			Tenant        tenantExecutionFence `json:"tenant_lifecycle"`
		}{baseDigest, lifecycle})
		if err != nil {
			return p, quotaStatus(503, "QUOTA_CONFIGURATION_UNAVAILABLE", "quota configuration cannot be pinned")
		}
	}
	target.ConfigurationDigest = baseDigest
	nativeBounds, proof, err := h.nativeBounds(ctx, binding, target, in, now, fallback)
	if err != nil {
		return p, err
	}
	if proof != nil {
		target.ConfigurationDigest, err = quotaDigest(struct {
			Base  string
			Proof QuotaBoundsProof
		}{baseDigest, *proof})
		if err != nil {
			return p, err
		}
	}
	bounds := quotaplex.Vector{}
	for native, meter := range binding.Meters {
		quantity, present := nativeBounds[native]
		if !present || quantity < 0 {
			return p, quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "trusted quota exposure is incomplete")
		}
		bounds[meter] = quantity
	}
	payloadDigest, err := quotaDigest(struct {
		Method, Path, Query string
		Body                []byte
	}{in.Method, in.Path, in.RawQuery, in.Body})
	if err != nil {
		return p, err
	}
	parentAttempts := parentQuotaAttemptsFrom(ctx)
	if len(parentAttempts) == 0 && r != nil {
		parentAttempts = parentQuotaAttemptsFrom(r.Context())
	}
	var filteredParents []string
	for _, pid := range parentAttempts {
		if pid != "" && pid != attempt {
			filteredParents = append(filteredParents, pid)
		}
	}
	delegationDraws, err := delegationFrom(r.Context()).costDraws(in, tenant.controls.Meters)
	if err != nil {
		return p, err
	}
	budgetSet.Draws = append(budgetSet.Draws, delegationDraws...)
	task := mcpTaskDispatchFrom(r.Context())
	if task != nil {
		budgetSet.Draws = append(budgetSet.Draws, task.draws...)
	}
	demand := quotaplex.Demand{Version: quotaplex.Version, Context: request, Principal: principal, Actor: actor, LogicalOperationID: logical, AttemptID: attempt, ParentAttemptIDs: filteredParents, PayloadDigest: payloadDigest, Target: target, FundingAccountID: requestedFunding, Bounds: bounds, RequireModelVersion: quotaStrictProfile(binding.Profile), Budgets: budgetSet.Draws}
	if proof != nil && proof.CombinedTokenBounds {
		if binding.Provider != modelapi.ProviderBusinessAICode || (binding.Profile != quotaProfileGemini && binding.Profile != quotaProfileGeminiAgentic) {
			return p, quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "combined token bounds require a Business AI Code text binding")
		}
		// Derive groups from the validated binding, never request data. Other
		// meters (including optional cache writes) keep independent ceilings.
		demand.TokenBoundGroups = map[string]string{
			binding.Meters["uncached_input_tokens"]: "input",
			binding.Meters["cached_tokens"]:         "input",
			binding.Meters["output_tokens"]:         "output",
			binding.Meters["thought_tokens"]:        "output",
		}
	}
	if err := h.applyContractDiscount(ctx, in.Context.TenantID, target.Provider, target.ResourceID, in.Model, now, &demand); err != nil {
		return p, err
	}
	return quotaPlan{
		invocation: in, tenant: tenant, binding: binding, fallback: fallback, now: now, accessPoint: accessPoint,
		target: target, baseDigest: baseDigest, nativeBounds: nativeBounds, proof: proof, budgets: budgetSet, task: task, demand: demand,
	}, nil
}

func (h *QuotaHost) prepare(ctx context.Context, r *http.Request, in QuotaInvocation) (execution.Lease, error) {
	p, err := h.plan(ctx, r, in)
	if p.unusable != nil {
		category := accounting.ClassifyQuotaUnavailableError(p.unusable)
		log.Warn().Err(p.unusable).Str("tenant", in.Context.TenantID).Str("binding", p.binding.ID).Str("category", category).Msg("quota binding inactive or unavailable at admission")
		telemetry.Metrics().RecordQuotaUnavailableError(ctx, category)
	}
	if err != nil {
		return nil, err
	}
	in, tenant, binding, fallback, accessPoint := p.invocation, p.tenant, p.binding, p.fallback, p.accessPoint
	target, baseDigest, nativeBounds, proof := p.target, p.baseDigest, p.nativeBounds, p.proof
	budgetSet, task, demand, request := p.budgets, p.task, p.demand, p.demand.Context
	authorize := func(callCtx context.Context, pinned quotaplex.Demand) error {
		if accessPoint != nil && accessPoint.admission != nil && accessPoint.admission.handler != nil {
			callCtx = withCurrentAccessMemo(callCtx, accessPoint.admission.handler)
		}
		currentFallback, err := h.bindingFallback(callCtx, request.TenantID, binding.ID)
		if err != nil || currentFallback != fallback {
			if err != nil {
				category := accounting.ClassifyQuotaUnavailableError(err)
				log.Warn().Err(err).Str("tenant", request.TenantID).Str("binding", binding.ID).Str("category", category).Msg("quota binding inactive or unavailable before dispatch")
				telemetry.Metrics().RecordQuotaUnavailableError(callCtx, category)
			}
			return quotaStatus(503, "QUOTA_CONFIGURATION_INACTIVE", "quota host configuration changed")
		}
		if h.admission != nil {
			if err := h.admission.Recheck(callCtx, tenant.engine, pinned); err != nil {
				return quotaStatus(503, "QUOTA_SCHEDULER_INACTIVE", "assigned capacity or scheduling policy changed before dispatch")
			}
		}
		if err := in.Reauthorize(callCtx); err != nil {
			if isExecutionAuthorityError(err) || isPolicyOrApprovalStatusError(err) {
				return err
			}
			return quotaStatus(403, "QUOTA_EXECUTION_REVOKED", "execution authority or configuration changed")
		}
		if err := accessPoint.recheckCall(callCtx); err != nil {
			if isExecutionAuthorityError(err) {
				return err
			}
			var failure *execution.StatusError
			if errors.As(err, &failure) && failure.Status == http.StatusServiceUnavailable {
				return err
			}
			return quotaStatus(403, "QUOTA_ACCESS_POINT_CHANGED", "access point configuration or caller admission changed")
		}
		freshPrincipal, freshActor, err := h.subjects(callCtx, r, request.TenantID, h.clock().UTC())
		if err != nil {
			return err
		}
		sameMembership := reflect.DeepEqual(freshPrincipal, pinned.Principal) && reflect.DeepEqual(freshActor, pinned.Actor)
		if h.membership != nil {
			sameMembership = quotaSameSubjectEligibility(freshPrincipal, pinned.Principal) && quotaSameActorEligibility(freshActor, pinned.Actor)
		}
		if !sameMembership {
			return quotaStatus(409, "QUOTA_MEMBERSHIP_CHANGED", "execution membership changed after admission")
		}
		if proof != nil {
			baseTarget := target
			baseTarget.ConfigurationDigest = baseDigest
			freshBounds, freshProof, err := h.nativeBounds(callCtx, binding, baseTarget, in, h.clock().UTC(), fallback)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(freshBounds, nativeBounds) || !reflect.DeepEqual(freshProof, proof) {
				return quotaStatus(409, "QUOTA_BOUNDS_CHANGED", "provider exposure authority changed after admission")
			}
		}
		return nil
	}
	admit := tenant.engine.Admit
	if h.admission != nil {
		admit = func(callCtx context.Context, admitted quotaplex.Demand) (quotaplex.Decision, error) {
			return h.admission.Admit(callCtx, tenant.engine, admitted)
		}
	}
	alertSink := alertSinkFromContext(ctx)
	thresholdDraws := drawsWithAlertThresholds(budgetSet.Draws)
	var preCrossed map[budgetCrossedKey]bool
	if alertSink != nil && len(thresholdDraws) > 0 {
		preCrossed = snapshotCrossedDraws(ctx, tenant.engine, request.TenantID, thresholdDraws, h.now())
	}
	denial := func(err error) error {
		var denied *quotaplex.AdmissionDenied
		if errors.As(err, &denied) {
			if alertSink != nil && denied.Decision.Reason == quotaplex.ReasonBudgetExhausted && denied.Decision.BudgetID != "" {
				emitBudgetExhaustedAlert(alertSink, request.TenantID, denied.Decision, budgetSet)
			}
			return h.budgetAdmissionError(ctx, in.Context.TenantID, denied, budgetSet)
		}
		return quotaAdmissionError(err)
	}
	usagePolicy := quotaUsagePolicy(binding, proof, in.Body)
	if requiresPositiveCost(demand.Budgets) {
		usagePolicy.UnpricedOnRejection = true
	}
	// Persist the association before quota admission, including denials. A
	// lost acknowledgement must never leave a dispatched child untraceable.
	if task != nil {
		if err := task.record(ctx, demand); err != nil {
			return nil, err
		}
	}
	lease, err := accounting.Admit(ctx, accounting.Config{
		Engine: tenant.engine, Demand: demand, Policy: usagePolicy,
		Authorize: authorize, Admit: admit,
		Quarantine: func(callCtx context.Context, observed, reason string) error {
			return h.quarantineBinding(callCtx, binding, observed, reason)
		},
	})
	if err != nil {
		return nil, denial(err)
	}
	if alertSink != nil && len(thresholdDraws) > 0 {
		return &budgetAlertLease{
			inner:      lease,
			sink:       alertSink,
			tenantID:   request.TenantID,
			engine:     tenant.engine,
			now:        h.now,
			draws:      thresholdDraws,
			matches:    budgetSet.Matches,
			preCrossed: preCrossed,
		}, nil
	}
	return lease, nil
}

func drawsWithAlertThresholds(draws []quotaplex.BudgetDraw) []quotaplex.BudgetDraw {
	var out []quotaplex.BudgetDraw
	for _, d := range draws {
		if len(d.Thresholds) > 0 {
			out = append(out, d)
		}
	}
	return out
}

type budgetCrossedKey struct {
	budgetID string
	windowID string
	scopeKey string
	percent  int
}

func snapshotCrossedDraws(ctx context.Context, engine *quotaplex.Engine, tenantID string, draws []quotaplex.BudgetDraw, now time.Time) map[budgetCrossedKey]bool {
	if engine == nil || len(draws) == 0 {
		return nil
	}
	bals, err := engine.DrawBalances(ctx, tenantID, draws, now)
	if err != nil {
		return nil
	}
	out := make(map[budgetCrossedKey]bool)
	for i, d := range draws {
		if i >= len(bals) {
			break
		}
		for _, c := range bals[i].Crossed {
			out[budgetCrossedKey{budgetID: d.ID, windowID: d.WindowID, scopeKey: d.ScopeKey, percent: c.Percent}] = true
		}
	}
	return out
}

type budgetAlertLease struct {
	inner      execution.Lease
	sink       alerts.EventSink
	tenantID   string
	engine     *quotaplex.Engine
	now        func() time.Time
	draws      []quotaplex.BudgetDraw
	matches    []budgets.Match
	preCrossed map[budgetCrossedKey]bool
}

func (l *budgetAlertLease) BeforeDispatch(ctx context.Context) error {
	return l.inner.BeforeDispatch(ctx)
}

func (l *budgetAlertLease) Observe(ctx context.Context, obs execution.Observation) error {
	return l.inner.Observe(ctx, obs)
}

func (l *budgetAlertLease) Resource(ctx context.Context, res execution.Resource) error {
	return l.inner.Resource(ctx, res)
}

func (l *budgetAlertLease) Abort(ctx context.Context) error {
	return l.inner.Abort(ctx)
}

func (l *budgetAlertLease) AttemptID() string {
	if r, ok := l.inner.(execution.AttemptReceipt); ok {
		return r.AttemptID()
	}
	return ""
}

func (l *budgetAlertLease) MeteringProfile() string {
	if p, ok := l.inner.(interface{ MeteringProfile() string }); ok {
		return p.MeteringProfile()
	}
	return ""
}

func (l *budgetAlertLease) Finish(ctx context.Context, result execution.Result) error {
	err := l.inner.Finish(ctx, result)
	if l.sink != nil && l.engine != nil && len(l.draws) > 0 {
		l.checkCrossed(context.WithoutCancel(ctx))
	}
	return err
}

func (l *budgetAlertLease) checkCrossed(ctx context.Context) {
	now := l.now()
	matchByID := make(map[string]budgets.Budget, len(l.matches))
	for _, m := range l.matches {
		matchByID[m.ID] = m.Budget
	}
	bals, err := l.engine.DrawBalances(ctx, l.tenantID, l.draws, now)
	if err != nil {
		return
	}
	for i, d := range l.draws {
		if i >= len(bals) {
			break
		}
		b, ok := matchByID[d.ID]
		if !ok {
			continue
		}
		bal := bals[i]
		currency := budgetAlertCurrency(b)
		limitStr := budgetAmount(b, bal.Limit, d.Scale)
		for _, c := range bal.Crossed {
			if c.Percent < 50 {
				continue
			}
			k := budgetCrossedKey{budgetID: d.ID, windowID: d.WindowID, scopeKey: d.ScopeKey, percent: c.Percent}
			if l.preCrossed[k] {
				continue
			}
			if !markBudgetThresholdEmitted(l.engine, l.tenantID, k, c.At.UnixNano()) {
				continue
			}
			spentStr := budgetAmount(b, c.Consumed, d.Scale)
			emitBudgetThresholdAlert(l.sink, l.tenantID, d.ID, c.Percent, spentStr, limitStr, currency)
		}
	}
}

type thresholdEmittedKey struct {
	engine   weak.Pointer[quotaplex.Engine]
	tenantID string
	budgetID string
	windowID string
	scopeKey string
	percent  int
	atUnix   int64
}

var (
	thresholdEmittedMu   sync.Mutex
	thresholdEmittedSeen = map[thresholdEmittedKey]struct{}{}
)

func markBudgetThresholdEmitted(engine *quotaplex.Engine, tenantID string, k budgetCrossedKey, atUnix int64) bool {
	if engine == nil {
		return false
	}
	entry := thresholdEmittedKey{
		engine:   weak.Make(engine),
		tenantID: tenantID,
		budgetID: k.budgetID,
		windowID: k.windowID,
		scopeKey: k.scopeKey,
		percent:  k.percent,
		atUnix:   atUnix,
	}
	thresholdEmittedMu.Lock()
	defer thresholdEmittedMu.Unlock()
	if _, exists := thresholdEmittedSeen[entry]; exists {
		return false
	}
	if len(thresholdEmittedSeen) >= 1024 {
		for existing := range thresholdEmittedSeen {
			if existing.engine.Value() == nil {
				delete(thresholdEmittedSeen, existing)
			}
		}
		if len(thresholdEmittedSeen) >= 4096 {
			clear(thresholdEmittedSeen)
		}
	}
	thresholdEmittedSeen[entry] = struct{}{}
	return true
}

type parentQuotaAttemptKey struct{}

func withParentQuotaAttempts(ctx context.Context, attemptIDs ...string) context.Context {
	if ctx == nil || len(attemptIDs) == 0 {
		return ctx
	}
	existing := parentQuotaAttemptsFrom(ctx)
	merged := make([]string, 0, len(existing)+len(attemptIDs))
	seen := make(map[string]bool, len(existing)+len(attemptIDs))
	for _, id := range existing {
		if id != "" && !seen[id] {
			seen[id] = true
			merged = append(merged, id)
		}
	}
	for _, id := range attemptIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			merged = append(merged, id)
		}
	}
	if len(merged) == 0 {
		return ctx
	}
	return context.WithValue(ctx, parentQuotaAttemptKey{}, merged)
}

func parentQuotaAttemptsFrom(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(parentQuotaAttemptKey{}).([]string)
	if len(v) == 0 {
		return nil
	}
	return append([]string(nil), v...)
}

func anthropicMessagesOperationID(s modelapi.Surface, stream bool) string {
	hasOp := func(id string) bool {
		for _, op := range s.Operations {
			if op.ID == id {
				return true
			}
		}
		return false
	}
	if s.Provider != nil {
		switch s.Provider.ID {
		case modelapi.ProviderAzureOpenAI:
			return modelapi.AzureAnthropicMessagesOperation
		case modelapi.ProviderBedrock:
			if s.BedrockMantle() || hasOp(modelapi.BedrockMantleMessagesOperation) {
				return modelapi.BedrockMantleMessagesOperation
			}
			if stream && hasOp("bedrock.invoke-stream") {
				return "bedrock.invoke-stream"
			}
			return "bedrock.invoke"
		case modelapi.ProviderAnthropic:
			return "anthropic.messages"
		}
	}
	if stream && hasOp("models.streamRawPredict") {
		return "models.streamRawPredict"
	}
	if !stream && hasOp("models.rawPredict") {
		return "models.rawPredict"
	}
	if hasOp("anthropic.messages") {
		return "anthropic.messages"
	}
	if hasOp("models.rawPredict") {
		return "models.rawPredict"
	}
	return "anthropic.messages"
}

func (h *QuotaHost) allowsAnthropicCacheControl(tenant string, surface modelapi.Surface, nativeModel string, stream bool) bool {
	if h == nil {
		return true
	}
	opID := anthropicMessagesOperationID(surface, stream)
	binding, ok := h.bindings[quotaBindingKey(tenant, "llmplex", surface.ID, opID, nativeModel)]
	if !ok && nativeModel != "" {
		binding, ok = h.bindings[quotaBindingKey(tenant, "llmplex", surface.ID, opID, "")]
	}
	if !ok {
		return true
	}
	if !quotaStrictProfile(binding.Profile) {
		return true
	}
	if binding.Profile == quotaProfileAnthropic || binding.Profile == quotaProfileAnthropicAgentic {
		writes, valid := quotaBindingCacheWrites(binding)
		return valid && len(writes) > 0
	}
	return true
}

func (b QuotaBinding) matchesBillingTarget(target quotaplex.Target) bool {
	return (b.BillingAccount == "" || b.BillingAccount == target.BillingAccount) &&
		(b.Region == "" || b.Region == target.Region)
}
