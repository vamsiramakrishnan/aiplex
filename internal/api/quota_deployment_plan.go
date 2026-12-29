package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// QuotaDeploymentPlan is a reviewable quota deployment for one tenant: the
// policy to activate next, with price books rendered from the tenant's saved
// model prices, and an operation binding for every operation of the tenant's
// saved model surfaces, tool connections and agent connections.
// It is never activated here; an operator writes it into the quota file every
// replica mounts.
type QuotaDeploymentPlan struct {
	TenantID         string                     `json:"tenant_id"`
	Policy           quotaplex.Policy           `json:"policy"`
	ExpectedDigest   string                     `json:"expected_digest,omitempty"`
	MaxMembershipAge time.Duration              `json:"max_membership_age"`
	Bindings         []QuotaBinding             `json:"bindings"`
	Generated        int                        `json:"generated"`   // bindings derived from saved resources
	Kept             int                        `json:"kept"`        // configured bindings carried over unchanged
	Dropped          []string                   `json:"dropped"`     // configured bindings whose resource is gone
	PriceBooks       []string                   `json:"price_books"` // price books rendered from saved model prices
	Unpriced         []QuotaUnpriced            `json:"unpriced"`    // models the price books do not price, and why
	Validation       AccessPointQuotaValidation `json:"validation"`
	Warnings         []string                   `json:"warnings"`
}

const (
	quotaPlanMembershipAge = time.Hour
	quotaPlanConcurrency   = 64 // concurrent calls across the tenant, in a first policy
)

// quotaPlanResources are the saved resources a deployment plan covers.
type quotaPlanResources struct {
	Surfaces []ModelConnection
	Tools    []ToolConnection
	Agents   map[string]cloudagents.Connection // by record id
	Prices   []usageledger.Price               // the tenant's valid model-price records
}

func quotaPlanID(parts ...string) string {
	id := strings.NewReplacer("/", "-", ":", "-", ".", "-", "@", "-", " ", "-").Replace(strings.Join(parts, "-"))
	return strings.TrimRight(id, "-")
}

// renderQuotaDeployment builds the plan. Every generated binding counts
// requests (tool calls too, for tools) against the tenant's request meter.
// A configured binding of the same operation is kept as it is, so a token
// profile an operator wrote by hand is never replaced by a request count.
// Price books come from the saved model prices (priceQuotaDeployment).
func renderQuotaDeployment(tenant string, base *quotaplex.Policy, current []QuotaBinding, saved quotaPlanResources, concurrency int64, now time.Time) (QuotaDeploymentPlan, error) {
	plan := QuotaDeploymentPlan{TenantID: tenant, Bindings: []QuotaBinding{}, Dropped: []string{}, PriceBooks: []string{}, Unpriced: []QuotaUnpriced{}, Warnings: []string{}}
	var policy quotaplex.Policy
	if base != nil {
		policy = *base
		policy.Revision++
		if policy.EffectiveAt.Before(now) {
			policy.EffectiveAt = now
		}
	} else {
		// A policy needs one control rule; the first one caps concurrent calls
		// across the tenant, which limits and never widens.
		policy = quotaplex.Policy{Version: quotaplex.Version, TenantID: tenant, ID: "tenant-quota", Revision: 1, EffectiveAt: now,
			Accounts:    []quotaplex.Account{{ID: "tenant", Priority: 1, TenantWide: true}},
			Concurrency: []quotaplex.ConcurrencyRule{{ID: "tenant-concurrency", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: concurrency}}}
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("no quota policy is active for this tenant: rendered a first policy with one tenant-wide account and at most %d concurrent calls across the tenant; budgets you create add the other limits", concurrency))
	}
	meters := map[string]quotaplex.Meter{}
	for id, m := range policy.Meters {
		meters[id] = m
	}
	meterFor := func(unit, preferred string) (string, error) {
		id, ok, ambiguous := meterOfUnit(meters, unit, preferred)
		if ambiguous {
			return "", fmt.Errorf("the policy has several %s meters and none is named %q", unit, preferred)
		}
		if !ok {
			if _, taken := meters[preferred]; taken {
				return "", fmt.Errorf("the policy's meter %q does not count %s", preferred, unit)
			}
			meters[preferred] = quotaplex.Meter{ID: preferred, Unit: unit}
		}
		return id, nil
	}
	requests, err := meterFor("requests", "requests")
	if err != nil {
		return plan, err
	}
	calls := ""
	if len(saved.Tools) > 0 {
		if calls, err = meterFor("calls", "tool_calls"); err != nil {
			return plan, err
		}
	}
	policy.Meters = meters

	generated, present, warnings := quotaPlanBindings(tenant, saved, requests, calls)
	plan.Warnings = append(plan.Warnings, warnings...)

	out := map[quotaBindingCoordinate]QuotaBinding{}
	usedIDs := map[string]bool{}
	for _, b := range current {
		if b.TenantID != tenant {
			continue
		}
		key := quotaBindingKey(tenant, b.Plane, b.ResourceID, b.OperationID, b.Model)
		_, regenerated := generated[key]
		derived := b.Plane == "llmplex" || b.Plane == "mcplex" || b.Plane == "a2aplex"
		if derived && !regenerated && !present[b.Plane+"\x00"+b.ResourceID] {
			plan.Dropped = append(plan.Dropped, b.ID)
			continue
		}
		out[key], usedIDs[b.ID] = quotaCloneBinding(b), true
		plan.Kept++
	}
	for key, b := range generated {
		if _, kept := out[key]; kept {
			continue
		}
		for base, n := b.ID, 2; usedIDs[b.ID]; n++ {
			b.ID = fmt.Sprintf("%s-%d", base, n)
		}
		out[key], usedIDs[b.ID] = b, true
		plan.Generated++
	}
	for _, b := range out {
		plan.Bindings = append(plan.Bindings, b)
	}
	sort.Slice(plan.Bindings, func(i, j int) bool { return plan.Bindings[i].ID < plan.Bindings[j].ID })
	sort.Strings(plan.Dropped)
	if len(plan.Bindings) == 0 {
		plan.Warnings = append(plan.Warnings, "the tenant has no saved model surface, tool connection or agent connection to cover")
	}
	priceQuotaDeployment(&plan, &policy, saved, now)
	plan.Policy = policy
	return plan, nil
}

// quotaPlanBindings derives a request-count binding for every operation of the
// saved resources, and the set of resources that are still saved.
func quotaPlanBindings(tenant string, saved quotaPlanResources, requests, calls string) (map[quotaBindingCoordinate]QuotaBinding, map[string]bool, []string) {
	var warnings []string
	generated := map[quotaBindingCoordinate]QuotaBinding{}
	add := func(b QuotaBinding) {
		b.TenantID, b.Profile = tenant, quotaProfileRequests
		key := quotaBindingKey(tenant, b.Plane, b.ResourceID, b.OperationID, b.Model)
		if _, seen := generated[key]; !seen {
			generated[key] = b
		}
	}
	present := map[string]bool{}
	for _, c := range saved.Surfaces {
		s := c.Surface
		present["llmplex\x00"+s.ID] = true
		models := []string{""}
		for _, native := range s.Models {
			if id, err := s.ModelID(native); err == nil {
				models = append(models, id)
			}
		}
		for _, op := range s.Operations {
			for _, model := range models {
				add(QuotaBinding{ID: quotaPlanID("llm", s.ID, op.ID, model), Plane: "llmplex", ResourceID: s.ID, OperationID: op.ID,
					Model: model, Provider: s.ProviderID(), Meters: map[string]string{"requests": requests}})
			}
		}
		if len(s.Models) == 0 {
			warnings = append(warnings, fmt.Sprintf("surface %s lists no models: only calls that name no model are covered", s.ID))
		}
	}
	for _, c := range saved.Tools {
		present["mcplex\x00"+c.ID] = true
		for _, name := range c.Execution.AllowedTools {
			add(QuotaBinding{ID: quotaPlanID("tool", c.ID, name), Plane: "mcplex", ResourceID: c.ID, OperationID: "tools/call:" + name,
				Provider: "mcp", Meters: map[string]string{"requests": requests, "tool_calls": calls}})
		}
	}
	agentIDs := make([]string, 0, len(saved.Agents))
	for id := range saved.Agents {
		agentIDs = append(agentIDs, id)
	}
	sort.Strings(agentIDs)
	for _, id := range agentIDs {
		c := saved.Agents[id]
		present["a2aplex\x00"+id] = true
		ops := agentConnectionOperations(c)
		if len(ops) == 0 {
			warnings = append(warnings, fmt.Sprintf("agent connection %s has a provider with no known operations: it is not covered", id))
		}
		target := quotaAgentTarget(c)
		for _, op := range ops {
			add(QuotaBinding{ID: quotaPlanID("agent", id, op), Plane: "a2aplex", ResourceID: id, OperationID: op,
				Provider: target.Provider, Meters: map[string]string{"requests": requests}})
		}
	}

	return generated, present, warnings
}

// savedQuotaResources reads every saved resource a deployment plan covers. A
// record that does not parse is reported, not skipped silently: its calls
// would have no binding.
func (h *ConnectedHandler) savedQuotaResources(ctx context.Context, tenant string) (quotaPlanResources, []string, error) {
	saved := quotaPlanResources{Agents: map[string]cloudagents.Connection{}}
	var warnings []string
	list := func(kind string) ([]resources.Record, error) {
		records, err := h.Store.List(ctx, tenant, kind)
		if err != nil {
			return nil, referenceUnavailable(err)
		}
		sort.Slice(records, func(i, j int) bool { return records[i].ID < records[j].ID })
		return records, nil
	}
	surfaces, err := list("model-surface")
	if err != nil {
		return saved, nil, err
	}
	for _, record := range surfaces {
		var c ModelConnection
		if json.Unmarshal(record.Spec, &c) != nil || c.Surface.ID != record.ID || c.Surface.Validate() != nil {
			warnings = append(warnings, fmt.Sprintf("model surface %s is invalid: it is not covered", record.ID))
			continue
		}
		saved.Surfaces = append(saved.Surfaces, c)
	}
	tools, err := list("tool-connection")
	if err != nil {
		return saved, nil, err
	}
	for _, record := range tools {
		var c ToolConnection
		if json.Unmarshal(record.Spec, &c) != nil || c.ID != record.ID {
			warnings = append(warnings, fmt.Sprintf("tool connection %s is invalid: it is not covered", record.ID))
			continue
		}
		if c.Execution == nil {
			continue // not a managed execution connection: no metered calls
		}
		saved.Tools = append(saved.Tools, c)
	}
	agents, err := list("agent-connection")
	if err != nil {
		return saved, nil, err
	}
	for _, record := range agents {
		var c cloudagents.Connection
		if json.Unmarshal(record.Spec, &c) != nil {
			warnings = append(warnings, fmt.Sprintf("agent connection %s is invalid: it is not covered", record.ID))
			continue
		}
		saved.Agents[record.ID] = c
	}
	prices, err := list(usageledger.PriceKind)
	if err != nil {
		return saved, nil, err
	}
	for _, record := range prices {
		price, err := usageledger.DecodePrice(record.ID, record.Spec)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("saved price %s is invalid: it prices nothing", record.ID))
			continue
		}
		saved.Prices = append(saved.Prices, price)
	}
	return saved, warnings, nil
}

// QuotaDeploymentPlan renders and validates the tenant's quota deployment. It
// reads only, and never activates.
func (h *ConnectedHandler) QuotaDeploymentPlan(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdministrator(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	concurrency := int64(quotaPlanConcurrency)
	if raw := r.URL.Query().Get("concurrency"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 || n > 100000 {
			Error(w, r, http.StatusBadRequest, "INVALID_CONCURRENCY", "concurrency must be between 1 and 100000")
			return
		}
		concurrency = n
	}
	plan, engine, err := h.planQuotaDeployment(r.Context(), tenant, concurrency)
	var refused *quotaPlanRefusal
	if errors.As(err, &refused) {
		Error(w, r, refused.status, refused.code, refused.message)
		return
	} else if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "quota policy is unavailable")
		return
	}
	plan.Validation = h.validateQuotaDeployment(r.Context(), plan, engine, plan.ExpectedDigest)
	JSON(w, http.StatusOK, plan)
}

// quotaPlanRefusal is why a deployment plan could not be rendered, as the
// plan endpoint answers it.
type quotaPlanRefusal struct {
	status        int
	code, message string
}

func (e *quotaPlanRefusal) Error() string { return e.message }

// planQuotaDeployment renders the tenant's deployment plan, without
// validating it. The setup checks use it to find operations without a binding.
func (h *ConnectedHandler) planQuotaDeployment(ctx context.Context, tenant string, concurrency int64) (QuotaDeploymentPlan, *quotaplex.Engine, error) {
	clock := time.Now
	if h.Quota != nil && h.Quota.clock != nil {
		clock = h.Quota.clock
	}
	now := clock().UTC().Truncate(time.Second)
	var base *quotaplex.Policy
	var engine *quotaplex.Engine
	var current []QuotaBinding
	expected, age := "", quotaPlanMembershipAge
	if h.Quota != nil {
		engine = h.Quota.Engines()[tenant]
		age = h.Quota.maxMembershipAge
		for _, b := range h.Quota.bindings {
			current = append(current, b)
		}
	}
	if engine != nil {
		inspection, err := engine.InspectPolicy(ctx, tenant)
		if err != nil && !errors.Is(err, quotaplex.ErrNotFound) {
			return QuotaDeploymentPlan{}, nil, &quotaPlanRefusal{http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "quota policy is unavailable"}
		}
		policy := inspection.Policy
		if inspection.Active.Revision > policy.Revision {
			policy.Revision = inspection.Active.Revision
		}
		base, expected = &policy, inspection.Active.Digest
	}
	saved, warnings, err := h.savedQuotaResources(ctx, tenant)
	if err != nil {
		return QuotaDeploymentPlan{}, nil, &quotaPlanRefusal{http.StatusServiceUnavailable, "RESOURCES_UNAVAILABLE", "saved resources are unavailable"}
	}
	plan, err := renderQuotaDeployment(tenant, base, current, saved, concurrency, now)
	if err != nil {
		return QuotaDeploymentPlan{}, nil, &quotaPlanRefusal{http.StatusConflict, "QUOTA_PLAN_CONFLICT", err.Error()}
	}
	plan.ExpectedDigest, plan.MaxMembershipAge = expected, age
	plan.Warnings = append(warnings, plan.Warnings...)
	return plan, engine, nil
}

// validateQuotaDeployment runs the checks a replica runs at boot on the
// rendered host configuration, against a scratch store, and the active
// engine's lineage check when there is one.
func (h *ConnectedHandler) validateQuotaDeployment(ctx context.Context, plan QuotaDeploymentPlan, engine *quotaplex.Engine, expected string) AccessPointQuotaValidation {
	if len(plan.Bindings) == 0 {
		return AccessPointQuotaValidation{Validator: "host", Error: "no bindings to configure"}
	}
	var bounds TrustedBoundsAuthority
	if h.Quota != nil {
		bounds = h.Quota.bounds
	}
	cfg := QuotaHostConfig{
		Tenants:          []QuotaTenantConfig{{Policy: plan.Policy, Activate: true}},
		Bindings:         plan.Bindings,
		MaxMembershipAge: plan.MaxMembershipAge,
	}
	host, err := NewQuotaHost(ctx, cfg, quotaplex.NewMemoryStore(), func() time.Time { return plan.Policy.EffectiveAt }, nil, bounds)
	if err != nil {
		return AccessPointQuotaValidation{Validator: "host", Error: err.Error()}
	}
	ref := host.tenants[plan.TenantID].policy.Reference()
	if engine == nil {
		return AccessPointQuotaValidation{Valid: true, Validator: "host", Reference: &ref}
	}
	artifact, err := engine.ValidatePolicy(ctx, plan.Policy, expected)
	if err != nil {
		return AccessPointQuotaValidation{Validator: "engine", Error: err.Error()}
	}
	return AccessPointQuotaValidation{Valid: true, Validator: "engine", Reference: &artifact.Reference}
}
