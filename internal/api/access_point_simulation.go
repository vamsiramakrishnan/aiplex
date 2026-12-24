package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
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
		Notes: []string{"Static checks for the signed-in caller. Dispatch still checks provider credentials, hooks, capacity, the request itself and what is left of budgets, rates and concurrency."},
	}
	if !ap.admits(identity, caller) {
		result.Notes = append(result.Notes, "The access point does not admit this caller kind or identity.")
	} else if !h.moduleEnabled("llmplex") {
		result.Notes = append(result.Notes, "Model endpoints are disabled in this deployment (module llmplex).")
	} else if ap.QoS != nil && h.Quota == nil {
		result.Notes = append(result.Notes, "This access point requires quota enforcement, which is disabled.")
	} else {
		call := ap.call(caller, record.Revision)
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
	surfaces := make(map[string]simulatedSurface, len(backends))
	var wires []string
	for i, b := range backends {
		loaded, ok := surfaces[b.SurfaceRef]
		if !ok {
			loaded.record, loaded.conn, err = h.loadNativeModel(ctx, tenant, b.SurfaceRef)
			if err != nil && !errors.As(err, &loaded.refused) {
				return false
			}
			surfaces[b.SurfaceRef] = loaded
		}
		s := loaded.conn.Surface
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
		// A served wire says that its path is well formed. Prefer one whose
		// operation every backend installs.
		serves := func(w string) bool {
			return !slices.ContainsFunc(backends, func(b routing.Backend) bool {
				s := surfaces[b.SurfaceRef].conn.Surface
				return len(simulationRequests(s, b.NativeModel, bridgedWire(s, effectiveBackendBridge(entry, b), w))) == 0
			})
		}
		wire = wires[max(0, slices.IndexFunc(wires, serves))]
		forms := "requests of each backend, plain and streaming"
		if accessPointWebSocket(wire) {
			forms = "session of each backend"
		}
		result.Notes = append(result.Notes, "The preview uses the smallest "+wire+" "+forms+". Budget matches do not reserve funds.")
	}
	if h.BAICProcess != nil && slices.ContainsFunc(backends, func(b routing.Backend) bool { return surfaces[b.SurfaceRef].conn.Surface.IsBusinessAICode() }) {
		result.Notes = append(result.Notes, "A Business AI Code call also needs an approved process. The preview does not check it.")
	}
	sim := routeSimulation{h: h, tenant: tenant, stack: stack}
	if h.Quota == nil {
		sim.tree, sim.facts = h.simulationBudgets(r, tenant)
	}
	route := &routeExchange{h: h, tenant: tenant, backends: backends}
	if slices.ContainsFunc(prices, func(p routing.Price) bool { return p.Known }) {
		result.Notes = append(result.Notes, fmt.Sprintf("Prices cover %d million input and %d million output tokens for comparison. Actual charges depend on usage.", policy.InputWeight, policy.OutputWeight))
	}
	choices := append(order, excluded...)
	stops := make([]bool, len(choices))
	for i, choice := range choices {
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
			attempt := r.WithContext(withRouteAttempt(ctx, &routeAttempt{route: route, backend: b}))
			refusal := sim.backend(attempt, surfaces[b.SurfaceRef], bridgedWire(surfaces[b.SurfaceRef].conn.Surface, effectiveBackendBridge(entry, b), wire), &c)
			stops[i] = c.Decision == routing.SimulationBlocked && !policy.FallsOver(refusal)
		}
		if c.Decision == routing.SimulationEligible && h.Quota != nil && expectedBAICVersion != "" {
			if why := h.Quota.checkBAICVersion(tenant, surfaces[b.SurfaceRef].conn.Surface, &c, expectedBAICVersion); why != "" {
				c.Decision, c.Explanation = routing.SimulationBlocked, why
			} else {
				c.VerifiedBAICVersion = expectedBAICVersion
			}
		}
		result.Candidates = append(result.Candidates, c)
	}
	for i, stop := range stops {
		if stop {
			simulateRouteStop(result.Candidates, i, dynamic, func(n int) bool { return backends[choices[n].Index].EffectiveWeight() > 0 })
		}
	}
	result.Outcome = result.Result()
	return true
}

// simulateRouteStop applies a refusal that does not fall over: a live call
// that comes to backend stop ends there, whatever the checks of the backends
// behind it say. In a fixed order those are the later ones. When weights or
// affinity choose the order, a weighted backend can come before any other and
// a backup only before later backups.
func simulateRouteStop(candidates []routing.SimulationCandidate, stop int, dynamic bool, weighted func(int) bool) {
	at := candidates[stop].SurfaceRef + "/" + candidates[stop].NativeModel
	for i := range candidates {
		c := &candidates[i]
		switch {
		case i == stop || c.Decision == routing.SimulationBlocked:
		case !dynamic && i > stop:
			c.Decision, c.Code, c.VerifiedBAICVersion = routing.SimulationBlocked, "", ""
			c.Explanation = "Not reached. The route stops at " + at + ", which refuses the request."
		case dynamic && c.Decision == routing.SimulationEligible && (weighted(stop) || i > stop && !weighted(i)):
			c.Decision, c.VerifiedBAICVersion = routing.SimulationUncertain, ""
			c.Explanation = "This backend passed, but the live order can ask " + at + " first, which refuses the request."
		}
	}
}

// checkBAICVersion compares a caller-supplied expectation with the active pins
// of both operations. Never learn a pin from a request, infer it from an
// experience suffix, or clear quarantine. Everything else about the bindings
// was checked by the shared preflight.
func (h *QuotaHost) checkBAICVersion(tenant string, s modelapi.Surface, c *routing.SimulationCandidate, expected string) string {
	model, err := s.ModelID(c.NativeModel)
	if !s.IsBusinessAICode() || err != nil {
		return "Select a Business AI Code gateway alias."
	}
	for _, id := range []string{modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation} {
		if !slices.ContainsFunc(s.Operations, func(op modelapi.Operation) bool { return op.ID == id }) {
			return "The surface does not install " + id + "."
		}
		if b, ok := h.bindings[quotaBindingKey(tenant, "llmplex", c.SurfaceRef, id, model)]; !ok || b.ModelVersion != expected {
			return "Check model_version for " + id + ". Pin the provider's modelVersion independently of the experience name."
		}
	}
	return ""
}

// simulationBudgets reads the saved budgets and the verified facts about the
// caller when no quota host enforces them.
func (h *ConnectedHandler) simulationBudgets(r *http.Request, tenant string) (*budgets.Tree, budgets.Facts) {
	id, call := GetWIFIdentity(r.Context()), accessPointCallFrom(r.Context())
	tree, err := h.budgetCache().Tree(r.Context(), tenant)
	if err != nil || tree == nil {
		return nil, budgets.Facts{}
	}
	view, known := auth.VerifiedIdentityGroups(id, h.now())
	if !known && slices.ContainsFunc(tree.All(), func(b budgets.Budget) bool { return len(b.Members.Groups) > 0 }) {
		return nil, budgets.Facts{}
	}
	principal := quotaplex.Subject{ID: id.PrincipalID}
	for _, g := range view.IDs {
		principal.Membership.Groups = append(principal.Membership.Groups, quotaplex.GroupRef{ID: g, Source: view.Source})
	}
	target := quotaplex.Target{AccessPointID: call.ID, ClientID: call.ClientID}
	return tree, budgetFacts(principal, nil, id, target, call.Project)
}

// simulatedSurface is one saved model surface, read once per simulation.
type simulatedSurface struct {
	record  resources.Record
	conn    ModelConnection
	refused *execution.StatusError // refusal of every call, whatever the request
}

// routeSimulation is what the backends of one simulated route share.
type routeSimulation struct {
	h      *ConnectedHandler
	tenant string
	stack  []*accesspolicy.CompiledPolicy
	tree   *budgets.Tree // saved budgets, read only without a quota host
	facts  budgets.Facts
}

// backend runs the checks of a live call that need neither a write nor
// a balance, in the live order, for the plain and the streaming form of the
// wire. The first refusal decides; otherwise the first open question does.
func (s *routeSimulation) backend(r *http.Request, surface simulatedSurface, wire string, c *routing.SimulationCandidate) (refusal string) {
	if surface.refused != nil {
		return simulationRefusal(c, surface.refused)
	}
	requests := simulationRequests(surface.conn.Surface, c.NativeModel, wire)
	if len(requests) == 0 {
		c.Decision, c.Explanation = routing.SimulationUncertain, "No representative stateless operation could be resolved for this wire."
		return ""
	}
	var open *routing.SimulationCandidate
	for _, input := range requests {
		next := *c
		refusal := s.call(r, surface, input, &next)
		if next.Decision == routing.SimulationBlocked {
			*c = next
			return refusal
		}
		if next.Decision == routing.SimulationUncertain && open == nil {
			open = &next
		}
		if c.Decision == "" {
			*c = next
		}
	}
	if open != nil {
		*c = *open
	}
	return ""
}

func (s *routeSimulation) call(r *http.Request, surface simulatedSurface, input modelapi.ExecutionRequest, c *routing.SimulationCandidate) (refusal string) {
	h, op, m := s.h, input.Operation, input.Metadata
	c.Operation = op.ID
	native := r.Clone(r.Context())
	native.Method, native.URL.Path, native.URL.RawQuery = input.Method, "/api/v1/llm/native/"+c.SurfaceRef+input.Path, input.RawQuery
	missing, err := h.missingModelGrants(native, c.SurfaceRef, input.Surface, op, m)
	if err != nil {
		c.Decision, c.Explanation = routing.SimulationUncertain, "The surface could not resolve the native model."
		return ""
	}
	if len(missing) > 0 {
		c.Decision, c.Code, c.Explanation = routing.SimulationBlocked, "ACTION_DENIED", "Missing action grants: "+strings.Join(missing, ", ")
		return routing.OutcomeNotGranted
	}
	in := h.modelPolicyInput(native, s.tenant, c.SurfaceRef, input.Surface, op, m)
	dec := accesspolicy.EvaluateCompiledStack(r.Context(), s.stack, in)
	if !dec.Allowed {
		c.PolicyID, c.RuleID = dec.PolicyID, dec.RuleID
	}
	c.Decision, c.Explanation = routing.SimulationEligible, "Caller, action grants and enforced access policies passed."
	if h.Quota != nil {
		c.Explanation = "Caller, action grants, enforced access policies and quota configuration passed."
	}
	switch {
	case dec.Class == accesspolicy.ClassEvalError && dec.Reason == accesspolicy.ReasonGroupsUnknown:
		c.Decision, c.Explanation = routing.SimulationUncertain, "Access policy requires verified group membership."
		return ""
	case dec.Class == accesspolicy.ClassEvalError:
		c.Decision, c.Code, c.Explanation = routing.SimulationUncertain, "ACCESS_POLICY_UNAVAILABLE", "Access policy evaluation failed. Dispatch would refuse the request."
		return ""
	case dec.RequiresApproval:
		c.Decision, c.Explanation = routing.SimulationUncertain, "The policy requires approval. Simulation never opens or consumes an approval."
		return ""
	case !dec.Allowed:
		c.Decision, c.Code, c.Explanation = routing.SimulationBlocked, "ACCESS_POLICY_DENIED", "The access policy denies this operation."
		return routing.OutcomeNotGranted
	case len(dec.AuditHits) != 0:
		dec.PolicyID, dec.RuleID = dec.AuditHits[0].PolicyID, dec.AuditHits[0].RuleID
		c.Explanation = "An audit-only policy matched. Enforced access checks passed."
	}
	if h.Quota != nil {
		refusal = h.simulateQuota(native, surface, input, c)
	} else {
		simulateSavedBudgets(s.tree, s.facts, input.Surface, in.Model.ID, c)
	}
	if c.Decision == routing.SimulationEligible && c.Breaker == routing.StateHalfOpen {
		c.Decision, c.Explanation = routing.SimulationUncertain, "A half-open circuit requires a live probe. No probe was taken."
	}
	if c.Decision == routing.SimulationEligible {
		c.PolicyID, c.RuleID = dec.PolicyID, dec.RuleID
	}
	return refusal
}

// simulateQuota asks the quota host for the refusal a call would get.
func (h *ConnectedHandler) simulateQuota(r *http.Request, surface simulatedSurface, input modelapi.ExecutionRequest, c *routing.SimulationCandidate) string {
	var err error
	if input.Context, err = h.trusted(r, surface.record.ID); err == nil {
		var in QuotaInvocation
		if in, err = h.modelInvocation(r.Context(), r, surface.record, surface.conn, input); err == nil {
			var draws budgetDraws
			draws, err = h.Quota.preflight(r.Context(), r, in)
			c.BudgetIDs, c.BudgetKnown = []string{}, draws.resolved
			for _, match := range draws.Matches {
				if draws.resolved {
					c.BudgetIDs = append(c.BudgetIDs, match.ID)
				}
			}
		}
	}
	if err != nil {
		return simulationRefusal(c, err)
	}
	return ""
}

// simulateSavedBudgets previews budget matches when no quota host enforces them.
func simulateSavedBudgets(tree *budgets.Tree, facts budgets.Facts, s modelapi.Surface, model string, c *routing.SimulationCandidate) {
	if tree == nil {
		c.Decision, c.Explanation = routing.SimulationUncertain, "Check saved budgets and verified quota membership. Budget matches are unavailable."
		return
	}
	facts.SurfaceID, facts.Model, facts.Provider = c.SurfaceRef, model, s.ProviderID()
	facts.CanonicalModel, facts.ModelProvider = facts.Model, facts.Provider
	matches, _, err := tree.ResolveStrictForPlane(facts, budgets.PlaneModels, false)
	if err != nil {
		c.Decision, c.Explanation = routing.SimulationBlocked, "Budget overrides conflict. Resolve equal precedence before dispatch."
		return
	}
	ids := []string{}
	for _, match := range matches {
		if _, err := match.Budget.ScopeKey(facts); err != nil {
			c.Decision, c.Explanation = routing.SimulationBlocked, "A matched budget partition requires a verified caller, model or project that is missing."
			return
		}
		ids = append(ids, match.ID)
	}
	c.BudgetIDs, c.BudgetKnown = ids, true
}

// simulationRefusal reports what a shared check refused, with the code the
// client of a live call gets. Two kinds of refusal say nothing about the saved
// configuration and leave the result open: evidence about this caller that
// cannot be read now, and a sample request outside a binding's request profile.
func simulationRefusal(c *routing.SimulationCandidate, err error) string {
	var refused *execution.StatusError
	if !errors.As(err, &refused) {
		c.Decision, c.Explanation = routing.SimulationUncertain, "The verified caller could not be bound to this surface. Dispatch would refuse the request."
		return ""
	}
	c.Decision, c.Code, c.Explanation = routing.SimulationBlocked, refused.Code, refused.Message+"."
	if hint := simulationHints[refused.Code]; hint != "" {
		c.Explanation = strings.ReplaceAll(hint, "{operation}", c.Operation)
	}
	switch refused.Code {
	case "QUOTA_MEMBERSHIP_UNAVAILABLE", "QUOTA_MEMBERSHIP_STALE", "QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE", "QUOTA_ACTOR_MEMBERSHIP_STALE", "QUOTA_BUDGETS_UNAVAILABLE":
		c.Decision = routing.SimulationUncertain
	default:
		if refused.Status == http.StatusBadRequest {
			c.Decision = routing.SimulationUncertain
		}
	}
	return refusalOutcome(refused.Code, refused.Status)
}

// simulationHints say what an administrator can do about a refusal whose live
// message is written for the caller.
var simulationHints = map[string]string{
	"QUOTA_COVERAGE_UNAVAILABLE":   "No quota binding covers {operation} for this surface and model. Add a binding for it.",
	"QUOTA_TENANT_UNAVAILABLE":     "The quota configuration has no entry for this tenant.",
	"QUOTA_CONFIGURATION_INACTIVE": "Quota binding inactive or quarantined for {operation}. Check policy activation and reconcile outstanding attempts.",
	"QUOTA_BOUNDS_UNAVAILABLE":     "Missing, expired or mismatched provider_limits for {operation}. Verify the model limits and activate a new policy revision.",
	"QUOTA_TARGET_UNAVAILABLE":     "The quota binding for {operation} names another provider, billing project or region than the model surface.",
	"QUOTA_ACCESS_POINT_UNCOVERED": "The access point has QoS limits, but no quota control matches it.",
	"QUOTA_MEMBERSHIP_UNAVAILABLE": "Quota membership of the signed-in caller cannot be verified. Budget matches are unavailable.",
}

// bridgedWire is the wire a surface receives for a client's wire.
func bridgedWire(s modelapi.Surface, bridgeName, wire string) string {
	if spec, ok := bridge.LookupSpec(bridgeName); ok && matchModelBridge(bridgeName, wire, s.Protocol) {
		return spec.TargetWire
	}
	return wire
}

// simulationRequests builds the smallest requests of a wire, plain and
// streaming, resolved in memory as the client facade resolves a client's
// request. They are never sent. A form the surface does not install is left
// out, and so is a streaming form served by the operation of the plain one.
func simulationRequests(s modelapi.Surface, native, wire string) []modelapi.ExecutionRequest {
	if wire == "" {
		return nil
	}
	if accessPointWebSocket(wire) {
		session, ok := simulationRequest(s, native, wire, http.MethodGet, accessPointWireSample(wire, native), url.Values{"model": {native}}.Encode(), nil)
		if !ok {
			return nil
		}
		return []modelapi.ExecutionRequest{session}
	}
	var out []modelapi.ExecutionRequest
	for _, stream := range []bool{false, true} {
		sample, query := accessPointWireSample(wire, native), ""
		if stream {
			switch wire {
			case WireGenAI, WireBusinessAICode, WireCloudCodePA:
				sample, query = strings.Replace(sample, ":generateContent", ":streamGenerateContent", 1), "alt=sse"
			case WireBedrockConverse:
				sample += "-stream"
			case WireBedrockInvoke:
				sample += "-with-response-stream"
			}
		}
		request, ok := simulationRequest(s, native, wire, http.MethodPost, sample, query, simulationBody(s, wire, native, stream))
		if ok && (len(out) == 0 || out[0].Operation.ID != request.Operation.ID) {
			out = append(out, request)
		}
	}
	return out
}

func simulationRequest(s modelapi.Surface, native, wire, method, sample, query string, body []byte) (modelapi.ExecutionRequest, bool) {
	var none modelapi.ExecutionRequest
	path, err := accessPointFacadePath(s, wire, native, sample)
	if err != nil {
		return none, false
	}
	req, err := http.NewRequest(method, "/", bytes.NewReader(body))
	if err != nil {
		return none, false
	}
	path, translated, err := clientNativePath(s, req, path)
	if err != nil {
		return none, false
	}
	if translated != nil {
		body = translated
	}
	op, _, ok := s.OperationFor(method, path)
	return modelapi.ExecutionRequest{
		Surface: s, Operation: op, Metadata: modelapi.Metadata{Model: native}, Body: body,
		Headers: http.Header{}, Method: method, Path: path, RawQuery: query,
	}, ok
}

// simulationBody is one short inline prompt with one output token, which every
// token-metered quota profile of the wire accepts.
func simulationBody(s modelapi.Surface, wire, native string, stream bool) []byte {
	type object = map[string]any
	messages := []object{{"role": "user", "content": "hi"}}
	genai := object{"contents": []object{{"role": "user", "parts": []object{{"text": "hi"}}}}, "generationConfig": object{"maxOutputTokens": 1}}
	body := object{"model": native}
	switch wire {
	case WireOpenAIChat:
		body["messages"], body["max_completion_tokens"] = messages, 1
		if stream {
			body["stream"], body["stream_options"] = true, object{"include_usage": true}
		}
	case WireOpenAICompletions:
		body["prompt"], body["max_tokens"] = "hi", 1
	case WireOpenAIResponses:
		body["input"], body["max_output_tokens"], body["store"] = "hi", 1, false
	case WireAnthropic:
		body["messages"], body["max_tokens"] = messages, 1
		if stream {
			body["stream"] = true
		}
	case WireGenAI:
		body = genai
	case WireBusinessAICode:
		body = genai
		body["aicode"] = object{"experience": native}
	case WireCloudCodePA:
		body["request"] = genai
	case WireBedrockConverse:
		body = object{"messages": []object{{"role": "user", "content": []object{{"text": "hi"}}}}, "inferenceConfig": object{"maxTokens": 1}}
	case WireBedrockInvoke:
		body = object{"anthropic_version": "bedrock-2023-05-31", "messages": messages, "max_tokens": 1}
	case WireOpenAIImages:
		body["prompt"], body["n"] = "hi", 1
	default:
		body["input"] = "hi"
	}
	if s.IsBusinessAICode() && s.BusinessAICode != nil && s.BusinessAICode.UserTier == "" && len(s.BusinessAICode.AllowedUserTiers) > 0 {
		body["entitlement"] = object{"userTier": s.BusinessAICode.AllowedUserTiers[0]}
	}
	raw, _ := json.Marshal(body)
	return raw
}
