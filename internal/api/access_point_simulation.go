package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// SimulateAccessPoint evaluates one stateless model call for the signed-in
// administrator. Do not run the live request pipeline: even a denied call can
// create an approval request, reserve a probe or emit a ledger record.
func (h *ConnectedHandler) SimulateAccessPoint(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" || GetWIFAccess(r.Context()) == nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "sign in to simulate a request")
		return
	}
	if !h.requireAdministrator(w, r) {
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	r, err := h.prepareTenantExecution(r, tenant)
	if err != nil {
		writeExecutionAdmissionError(w, r, err)
		return
	}
	// Distinguish omission from an explicit empty or null version. An invalid
	// preflight must never silently become an ordinary policy preview.
	var req struct {
		routing.SimulationRequest
		Version json.RawMessage `json:"expected_baic_version"`
	}
	limit := h.maxControlBodyBytes()
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(raw)) > limit || modelapi.ValidateJSON(raw) != nil || decodeSpec(raw, &req) != nil ||
		!accessPointModelPattern.MatchString(req.Model) || strings.Contains(req.Model, "..") {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "send a model alias and an optional candidate access policy")
		return
	}
	if req.Version != nil {
		if json.Unmarshal(req.Version, &req.ExpectedBAICVersion) != nil || !quotaText(req.ExpectedBAICVersion, true) {
			Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "provide a non-empty Business AI Code modelVersion")
			return
		}
		if _, _, _, ok := h.quotaAdministrator(w, r, "simulate", false); !ok {
			return
		}
	}
	record, ap, err := h.loadAccessPointRecord(r.Context(), tenant, idParam(r))
	if err != nil {
		accessPointLoadError(w, r, err, func(err error) bool { return errors.Is(err, resources.ErrNotFound) })
		return
	}
	caller, err := h.resolveAccessPointCaller(r.Context(), tenant, identity)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "CALLER_UNAVAILABLE", "caller resolution is unavailable")
		return
	}
	i := slices.IndexFunc(ap.Models, func(m AccessPointModel) bool { return m.Name == req.Model })
	if i < 0 {
		message := "select a model exposed by this access point"
		if req.ExpectedBAICVersion != "" {
			message = "configure the exact model name sent by the client as an alias, using --model CLIENT_NAME=SURFACE:EXPERIENCE on the access point"
		}
		Error(w, r, http.StatusNotFound, "MODEL_NOT_FOUND", message)
		return
	}
	if _, err := h.validateAccessPoint(r.Context(), tenant, ap.ID, record.Spec); err != nil {
		Error(w, r, http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE", "verify the access point configuration and its references")
		return
	}
	stack, ok := h.previewPolicyStack(w, r, tenant, req.Candidate)
	if !ok {
		return
	}
	entry := ap.Models[i]
	result := routing.Simulation{
		AccessPointID: ap.ID, Model: entry.Name, Strategy: entry.Routing.Effective().Strategy,
		Candidates: []routing.SimulationCandidate{}, Outcome: routing.SimulationBlocked,
		Notes: []string{"Static checks for the signed-in caller. Dispatch still checks credentials, hooks, capacity and available quota."},
	}
	if !ap.admits(identity, caller) {
		result.Notes = append(result.Notes, "The access point does not admit this caller kind or identity.")
	} else if ap.QoS != nil && h.Quota == nil {
		result.Notes = append(result.Notes, "This access point requires quota enforcement, which is disabled.")
	} else {
		call := &accessPointCall{ID: ap.ID, CallerKind: caller.Kind, ClientID: caller.ClientID, Project: ap.Project, labels: ap.Labels}
		ctx := withAccessPointModelAlias(withAccessPointCall(r.Context(), call), entry.Name)
		if !h.simulateRoutes(r.WithContext(ctx), tenant, entry, stack, req.ExpectedBAICVersion, &result) {
			Error(w, r, http.StatusServiceUnavailable, "SIMULATION_UNAVAILABLE", "check the model surfaces and price catalog before retrying")
			return
		}
	}
	JSON(w, http.StatusOK, result)
}

// Read each surface once after the access-point validation pass. The wire,
// grant, policy, price and budget checks then use the same saved definition.
func (h *ConnectedHandler) simulateRoutes(r *http.Request, tenant string, entry AccessPointModel, stack []*accesspolicy.CompiledPolicy, expectedBAICVersion string, result *routing.Simulation) bool {
	ctx := r.Context()
	catalog, err := h.ModelPrices(ctx, tenant)
	if err != nil {
		return false
	}
	policy, backends, now := entry.Routing.Effective(), entry.allBackends(), h.now()
	prices := make([]routing.Price, len(backends))
	connections := make(map[string]ModelConnection, len(backends))
	var wires []string
	for i, b := range backends {
		conn, ok := connections[b.SurfaceRef]
		if !ok {
			conn, err = h.accessPointSurface(ctx, tenant, b.SurfaceRef)
			if err != nil {
				return false
			}
			connections[b.SurfaceRef] = conn
		}
		s := conn.Surface
		prices[i] = routingPrice(catalog, policy, s, b, now)
		served := accessPointServedWiresWithBridge(s, b.NativeModel, effectiveBackendBridge(entry, b))
		if i == 0 {
			wires = served
		} else {
			wires = intersectWires(wires, served)
		}
	}
	order, excluded := routing.Order(policy, backends, prices, nil)
	dynamic := policy.Strategy == routing.StrategyWeighted || policy.AffinityMode != ""
	if dynamic {
		// Never present a deterministic random pick or hash an invented prompt.
		slices.SortFunc(order, func(a, b routing.Choice) int { return a.Index - b.Index })
		result.Notes = append(result.Notes, "Weights or prompt affinity determine the live order. Candidates appear in configuration order.")
	}
	wires = filterAliasServedWires(entry.Name, wires)
	var wire string
	if len(wires) != 0 {
		wire = wires[0]
		result.Notes = append(result.Notes, "The preview uses a stateless, non-streaming "+wire+" operation. Budget matches do not reserve funds.")
	}
	tree, facts := h.simulationBudgets(r, tenant)
	if slices.ContainsFunc(prices, func(p routing.Price) bool { return p.Known }) {
		result.Notes = append(result.Notes, fmt.Sprintf("Prices cover %d million input and %d million output tokens for comparison. Actual charges depend on usage.", policy.InputWeight, policy.OutputWeight))
	}
	for _, choice := range append(order, excluded...) {
		b := backends[choice.Index]
		c := routing.SimulationCandidate{
			SurfaceRef: b.SurfaceRef, NativeModel: b.NativeModel, Reason: choice.Reason, Breaker: "disabled",
			BudgetIDs: []string{}, PriceKnown: prices[choice.Index].Known,
		}
		if p := prices[choice.Index]; p.Known {
			// Ledger prices have finite decimal scale bounded by MaxScale.
			c.PriceAmount = strings.TrimSuffix(strings.TrimRight(p.Amount.FloatString(usageledger.MaxScale), "0"), ".")
			c.PriceCurrency = p.Currency
		}
		if dynamic && c.Reason != routing.ReasonExcludedNoCost {
			c.Reason = "dynamic"
		}
		if entry.routed() && policy.Breaker {
			c.Breaker = h.routeBreakers().State(routing.BreakerKey(tenant, result.AccessPointID, entry.Name, b)).State
		}
		switch {
		case choice.Reason == routing.ReasonExcludedNoCost:
			c.Decision, c.Explanation = routing.SimulationBlocked, "Routing requires a known price. Check the model price."
			if c.PriceKnown {
				c.Explanation = "This price uses a different currency from the routing comparison."
			}
		case c.Breaker == routing.StateOpen:
			c.Decision, c.Explanation = routing.SimulationBlocked, "The circuit breaker is open on this replica."
		default:
			c.Decision, c.Explanation = h.simulateBackend(r, tenant, wire, effectiveBackendBridge(entry, b), connections[b.SurfaceRef].Surface, stack, tree, facts, &c)
		}
		if c.Decision == routing.SimulationEligible && h.Quota != nil {
			if expectedBAICVersion != "" {
				if why := h.Quota.checkBAICVersion(r, tenant, connections[b.SurfaceRef], &c, expectedBAICVersion); why != "" {
					c.Decision, c.Explanation = routing.SimulationBlocked, why
				} else {
					c.VerifiedBAICVersion = expectedBAICVersion
				}
			} else if why := h.Quota.checkBindingReadiness(r.Context(), tenant, connections[b.SurfaceRef], &c); why != "" {
				c.Decision, c.Explanation = routing.SimulationBlocked, why
			}
		}
		result.Candidates = append(result.Candidates, c)
	}
	result.Outcome = result.Result()
	return true
}

// checkBindingReadiness validates active quota binding state (quarantine /
// active policy digest) and provider_limits expiry during plain simulate
// calls without requiring --expect-baic-version.
func (h *QuotaHost) checkBindingReadiness(ctx context.Context, tenant string, conn ModelConnection, c *routing.SimulationCandidate) string {
	if h == nil || c == nil {
		return ""
	}
	if _, ok := h.tenants[tenant]; !ok {
		return ""
	}
	s := conn.Surface
	model, err := s.ModelID(c.NativeModel)
	if err != nil {
		return ""
	}
	var opIDs []string
	if s.IsBusinessAICode() {
		opIDs = []string{modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation}
	} else {
		for _, op := range s.Operations {
			if op.ID != "" {
				opIDs = append(opIDs, op.ID)
			}
		}
	}
	limits, hasLimits := h.bounds.(interface {
		CoversBinding(QuotaBinding, time.Time) bool
	})
	now := h.clock().UTC()
	for _, opID := range opIDs {
		b, ok := h.bindings[quotaBindingKey(tenant, "llmplex", c.SurfaceRef, opID, model)]
		if !ok {
			continue
		}
		if h.assertBindingActive(ctx, tenant, b.ID) != nil {
			return "Quota binding inactive or quarantined for " + opID + ". Check policy activation and reconcile outstanding attempts."
		}
		if hasLimits && quotaStrictProfile(b.Profile) {
			target := quotaModelTarget(conn, opID)
			b.BillingAccount, b.Region = target.BillingAccount, target.Region
			if !limits.CoversBinding(quotaCloneBinding(b), now) {
				return "Missing, expired or mismatched provider_limits for " + opID + ". Verify the model limits and activate a new policy revision."
			}
		}
	}
	return ""
}

// Compare a caller-supplied expectation with active pins. Never learn a pin
// from a request, infer it from an experience suffix, or clear quarantine.
func (h *QuotaHost) checkBAICVersion(r *http.Request, tenant string, conn ModelConnection, c *routing.SimulationCandidate, expected string) string {
	s := conn.Surface
	model, err := s.ModelID(c.NativeModel)
	if !s.IsBusinessAICode() || err != nil {
		return "Select a Business AI Code gateway alias."
	}
	for _, id := range []string{modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation} {
		if !slices.ContainsFunc(s.Operations, func(op modelapi.Operation) bool { return op.ID == id }) {
			return "The surface does not install " + id + "."
		}
		b, ok := h.bindings[quotaBindingKey(tenant, "llmplex", c.SurfaceRef, id, model)]
		target := quotaModelTarget(conn, id)
		switch {
		case !ok || b.Provider != target.Provider:
			return "Missing matching quota binding for " + id + ". Set model to the selected experience."
		case !b.matchesBillingTarget(target):
			return "Check the billing project and region for " + id + "."
		case b.ModelVersion != expected:
			return "Check model_version for " + id + ". Pin the provider's modelVersion independently of the experience name."
		case h.assertBindingActive(r.Context(), tenant, b.ID) != nil:
			return "Quota binding inactive or quarantined for " + id + ". Check policy activation and reconcile outstanding attempts."
		}
		// An omitted binding constraint still needs evidence for the exact
		// resolved target. Fill only this local copy of the binding.
		b.BillingAccount, b.Region = target.BillingAccount, target.Region
		if limits, ok := h.bounds.(interface {
			CoversBinding(QuotaBinding, time.Time) bool
		}); ok && quotaStrictProfile(b.Profile) && !limits.CoversBinding(quotaCloneBinding(b), h.clock().UTC()) {
			return "Missing, expired or mismatched provider_limits for " + id + ". Verify the model limits and activate a new policy revision."
		}
	}
	return ""
}

// simulationBudgets uses the live quota authority when configured. Without
// it we can preview saved selectors using verified identity facts only.
func (h *ConnectedHandler) simulationBudgets(r *http.Request, tenant string) (*budgets.Tree, budgets.Facts) {
	ctx := r.Context()
	id, call := GetWIFIdentity(ctx), accessPointCallFrom(ctx)
	var principal quotaplex.Subject
	var actor *quotaplex.Subject
	var source BudgetSource = h.budgetCache()
	if h.Quota != nil && h.Quota.budgets != nil {
		source = h.Quota.budgets
	}
	tree, err := source.Tree(ctx, tenant)
	if err != nil || tree == nil {
		return nil, budgets.Facts{}
	}
	all := tree.All()
	if len(all) == 0 {
		return tree, budgets.Facts{}
	}
	if h.Quota != nil {
		principal, actor, err = h.Quota.subjects(ctx, r, tenant, h.Quota.now())
		if err != nil {
			return nil, budgets.Facts{}
		}
	} else {
		principal.ID = id.PrincipalID
		view, known := auth.VerifiedIdentityGroups(id, h.now())
		if !known && slices.ContainsFunc(all, func(b budgets.Budget) bool { return len(b.Members.Groups) > 0 }) {
			return nil, budgets.Facts{}
		}
		for _, g := range view.IDs {
			principal.Membership.Groups = append(principal.Membership.Groups, quotaplex.GroupRef{ID: g, Source: view.Source})
		}
	}
	target := quotaplex.Target{AccessPointID: call.ID, ClientID: call.ClientID}
	return tree, budgetFacts(principal, actor, id, target, call.Project)
}

func (h *ConnectedHandler) simulateBackend(r *http.Request, tenant, wire, bridgeName string, s modelapi.Surface, stack []*accesspolicy.CompiledPolicy, tree *budgets.Tree, facts budgets.Facts, c *routing.SimulationCandidate) (string, string) {
	if spec, ok := bridge.LookupSpec(bridgeName); ok && matchModelBridge(bridgeName, wire, s.Protocol) {
		wire = spec.TargetWire
	}
	op, path, ok := simulationOperation(s, c.NativeModel, wire)
	if !ok {
		return routing.SimulationUncertain, "No representative stateless operation could be resolved for this wire."
	}
	c.Operation = op.ID
	native := r.Clone(r.Context())
	native.URL.Path = "/api/v1/llm/native/" + c.SurfaceRef + path
	m := modelapi.Metadata{Model: c.NativeModel}
	missing, err := h.missingModelGrants(native, c.SurfaceRef, s, op, m)
	if err != nil {
		return routing.SimulationUncertain, "The surface could not resolve the native model."
	}
	if len(missing) > 0 {
		return routing.SimulationBlocked, "Missing action grants: " + strings.Join(missing, ", ")
	}
	in := h.modelPolicyInput(native, tenant, c.SurfaceRef, s, op, m)
	dec := accesspolicy.EvaluateCompiledStack(r.Context(), stack, in)
	if !dec.Allowed {
		c.PolicyID, c.RuleID = dec.PolicyID, dec.RuleID
	}
	switch {
	case dec.Class == accesspolicy.ClassEvalError:
		if dec.Reason == accesspolicy.ReasonGroupsUnknown {
			return routing.SimulationUncertain, "Access policy requires verified group membership."
		}
		return routing.SimulationUncertain, "Access policy evaluation failed. Dispatch would refuse the request."
	case dec.RequiresApproval:
		return routing.SimulationUncertain, "The policy requires approval. Simulation never opens or consumes an approval."
	case !dec.Allowed:
		return routing.SimulationBlocked, "The access policy denies this operation."
	case tree == nil:
		return routing.SimulationUncertain, "Check saved budgets and verified quota membership. Budget matches are unavailable."
	}
	facts.SurfaceID, facts.Model, facts.Provider = c.SurfaceRef, in.Model.ID, s.ProviderID()
	facts.CanonicalModel, facts.ModelProvider = facts.Model, facts.Provider
	matches, _, err := tree.ResolveStrictForPlane(facts, budgets.PlaneModels, false)
	if err != nil {
		return routing.SimulationBlocked, "Budget overrides conflict. Resolve equal precedence before dispatch."
	}
	for _, match := range matches {
		if _, err := match.Budget.ScopeKey(facts); err != nil {
			c.BudgetIDs = []string{}
			return routing.SimulationBlocked, "A matched budget partition requires a verified caller, model or project that is missing."
		}
		c.BudgetIDs = append(c.BudgetIDs, match.ID)
	}
	c.BudgetKnown = true
	if c.Breaker == routing.StateHalfOpen {
		return routing.SimulationUncertain, "A half-open circuit requires a live probe. No probe was taken."
	}
	if len(dec.AuditHits) != 0 {
		c.PolicyID, c.RuleID = dec.AuditHits[0].PolicyID, dec.AuditHits[0].RuleID
		return routing.SimulationEligible, "An audit-only policy matched. Enforced access checks passed."
	}
	c.PolicyID, c.RuleID = dec.PolicyID, dec.RuleID
	return routing.SimulationEligible, "Caller, action grants and enforced access policies passed."
}

// Resolve the installed operation exactly as the client facade does. The
// synthetic body is consumed in memory and is never sent to a gateway.
func simulationOperation(s modelapi.Surface, native, wire string) (modelapi.Operation, string, bool) {
	if wire == "" || accessPointWebSocket(wire) {
		return modelapi.Operation{}, "", false
	}
	path, err := accessPointFacadePath(s, wire, native, accessPointWireSample(wire, native))
	if err != nil {
		return modelapi.Operation{}, "", false
	}
	body, _ := json.Marshal(map[string]string{"model": native})
	if wire == WireGenAI {
		body = []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	}
	req, _ := http.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	path, _, err = clientNativePath(s, req, path)
	if err != nil {
		return modelapi.Operation{}, "", false
	}
	op, _, ok := s.OperationFor(http.MethodPost, path)
	return op, path, ok
}
