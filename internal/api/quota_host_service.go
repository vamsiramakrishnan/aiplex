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
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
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
		engine.SetHandover(h.handover)
		engine.OnThresholdCrossed(h.budgetThresholdCrossed)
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

// Unreported returns the ends of calls that the store has not taken yet.
func (h *QuotaHost) Unreported() *accounting.Unreported {
	if h == nil {
		return nil
	}
	return &h.unreported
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

// prepare admits one call. Whatever else can refuse a call belongs in a step of
// plan, which simulations run too.
func (h *QuotaHost) prepare(ctx context.Context, r *http.Request, in QuotaInvocation) (execution.Lease, error) {
	p, err := h.plan(ctx, r, in)
	if p.unusable != nil {
		reportUnusableBinding(ctx, &p, p.unusable, "quota binding inactive or unavailable at admission")
	}
	if err != nil {
		return nil, err
	}
	admit := p.tenant.engine.Admit
	if h.admission != nil {
		admit = func(callCtx context.Context, admitted quotaplex.Demand) (quotaplex.Decision, error) {
			return h.admission.Admit(callCtx, p.tenant.engine, admitted)
		}
	}
	usagePolicy := quotaUsagePolicy(p.binding, p.proof, p.invocation.Body)
	if requiresPositiveCost(p.demand.Budgets) {
		usagePolicy.UnpricedOnRejection = true
	}
	// Persist the association before quota admission, including denials. A
	// lost acknowledgement must never leave a dispatched child untraceable.
	if p.task != nil {
		if err := p.task.record(ctx, p.demand); err != nil {
			return nil, err
		}
	}
	binding := p.binding // Unreported may keep the quarantine, but not the request in p
	lease, err := accounting.Admit(ctx, accounting.Config{
		Engine: p.tenant.engine, Demand: p.demand, Policy: usagePolicy, Admit: admit, Unreported: &h.unreported,
		Authorize: func(callCtx context.Context, pinned quotaplex.Demand) error {
			return h.recheckPlan(callCtx, r, &p, pinned)
		},
		Quarantine: func(callCtx context.Context, observed, reason string) error {
			return h.quarantineBinding(callCtx, binding, observed, reason)
		},
	})
	var denied *quotaplex.AdmissionDenied
	if errors.As(err, &denied) {
		tenant := p.demand.Context.TenantID
		h.budgetExhausted(ctx, tenant, denied.Decision, p.budgets)
		return nil, h.budgetAdmissionError(ctx, tenant, denied, p.budgets)
	}
	if err != nil {
		return nil, quotaAdmissionError(err)
	}
	return lease, nil
}

func reportUnusableBinding(ctx context.Context, p *quotaPlan, err error, msg string) {
	category := accounting.ClassifyQuotaUnavailableError(err)
	log.Warn().Err(err).Str("tenant", p.invocation.Context.TenantID).Str("binding", p.binding.ID).Str("category", category).Msg(msg)
	telemetry.Metrics().RecordQuotaUnavailableError(ctx, category)
}

func (h *QuotaHost) budgetThresholdCrossed(c quotaplex.ThresholdCrossing) {
	telemetry.Metrics().RecordBudgetThresholdCross(context.Background(), strconv.Itoa(c.Cross.Percent))
	emitBudgetThresholdAlert(h.alertSink, c)
}

func (h *QuotaHost) budgetExhausted(ctx context.Context, tenant string, dec quotaplex.Decision, bd budgetDraws) {
	if dec.Reason != quotaplex.ReasonBudgetExhausted || dec.BudgetID == "" {
		return
	}
	telemetry.Metrics().RecordBudgetThresholdCross(ctx, "exhausted")
	emitBudgetExhaustedAlert(h.alertSink, tenant, dec, bd)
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
