package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// MarketplaceDeps holds narrow dependencies for MarketplaceHandler.
type MarketplaceDeps struct {
	Store       resources.Store
	Ledger      usageledger.Store
	Catalog     *marketplace.CatalogService
	Analytics   *marketplace.AnalyticsService
	Alerts      alerts.EventSink
	Development bool
	Now         func() time.Time

	ResolveTenant                func(w http.ResponseWriter, r *http.Request) (string, bool)
	SharingCaller                func(r *http.Request, tenant string) (sharing.Caller, error)
	CompiledAccessPolicies       func(ctx context.Context, tenant string) ([]*accesspolicy.CompiledPolicy, error)
	AccessPolicyCaller           func(r *http.Request) accesspolicy.Caller
	IsOperator                   func(r *http.Request) bool
	EvaluateSkillTrust           func(ctx context.Context, tenant string, sk *skillsplex.Skill, digest string) (trust.Summary, error)
	EvaluateAgentTrust           func(ctx context.Context, tenant string, ag *agentplex.SharedAgent, digest string) (trust.Summary, error)
	EvaluateConnectionTrust      func(ctx context.Context, tenant, connID, connDigest string) (trust.Summary, error)
	EvaluateAgentConnectionTrust func(ctx context.Context, tenant, connID, connDigest string, owner sharing.Owner) (trust.Summary, error)
	EvaluateToolTrust            func(ctx context.Context, tenant, connID, connDigest string, owner sharing.Owner) (trust.Summary, error)
	EvaluateModelTrust           func(ctx context.Context, tenant, surfaceID, surfaceDigest string) (trust.Summary, error)
	EvaluateMemoryTrust          func(ctx context.Context, tenant string, ns *memplex.NamespaceSpec, nsDigest string) (trust.Summary, error)
}

// MarketplaceHandler serves tenant-scoped catalog discovery (/api/v1/marketplace)
// and analytics (/api/v1/marketplace/analytics) independently of ConnectedHandler.
type MarketplaceHandler struct {
	deps MarketplaceDeps
}

// NewMarketplaceHandlerWithDeps constructs a MarketplaceHandler directly from
// narrow dependencies (useful for modular wiring and unit tests).
func NewMarketplaceHandlerWithDeps(deps MarketplaceDeps) *MarketplaceHandler {
	return &MarketplaceHandler{deps: deps}
}

func wireMarketplaceTrustEvaluators(ts *trust.Service, deps *MarketplaceDeps) {
	if ts == nil || deps == nil {
		return
	}
	deps.EvaluateAgentConnectionTrust = func(ctx context.Context, tenant, connID, connDigest string, owner sharing.Owner) (trust.Summary, error) {
		return ts.Evaluate(ctx, trust.Target{
			TenantID:     tenant,
			Plane:        usageledger.PlaneA2A,
			ResourceID:   connID,
			TargetDigest: connDigest,
			Owner:        owner,
		})
	}
	deps.EvaluateToolTrust = func(ctx context.Context, tenant, connID, connDigest string, owner sharing.Owner) (trust.Summary, error) {
		return ts.Evaluate(ctx, trust.Target{
			TenantID:     tenant,
			Plane:        usageledger.PlaneMCP,
			ResourceID:   connID,
			TargetDigest: connDigest,
			Owner:        owner,
		})
	}
	deps.EvaluateModelTrust = func(ctx context.Context, tenant, surfaceID, surfaceDigest string) (trust.Summary, error) {
		return ts.Evaluate(ctx, trust.Target{
			TenantID:     tenant,
			Plane:        usageledger.PlaneLLM,
			ResourceID:   surfaceID,
			TargetDigest: surfaceDigest,
		})
	}
	deps.EvaluateMemoryTrust = func(ctx context.Context, tenant string, ns *memplex.NamespaceSpec, nsDigest string) (trust.Summary, error) {
		var owner sharing.Owner
		var prov sharing.Provenance
		var nsID string
		if ns != nil {
			nsID = ns.ID
			owner = ns.Owner
			prov = ns.Provenance
		}
		return ts.Evaluate(ctx, trust.Target{
			TenantID:     tenant,
			Plane:        usageledger.PlaneMemory,
			ResourceID:   nsID,
			TargetDigest: nsDigest,
			Owner:        owner,
			Provenance:   prov,
		})
	}
}

// NewMarketplaceHandler constructs a standalone MarketplaceHandler adapting
// ConnectedHandler's tenant, sharing, trust, service, and access-policy
// evaluators via narrow callbacks without adding methods to ConnectedHandler.
func NewMarketplaceHandler(connected *ConnectedHandler, ledger usageledger.Store) *MarketplaceHandler {
	var deps MarketplaceDeps
	if connected != nil {
		deps.Store = connected.Store
		deps.Ledger = ledger
		deps.Alerts = connected.Alerts
		deps.Development = connected.Development
		deps.Now = connected.now
		deps.ResolveTenant = connected.tenant
		deps.SharingCaller = connected.sharingCaller
		deps.CompiledAccessPolicies = connected.compiledAccessPolicies
		deps.AccessPolicyCaller = connected.accessPolicyCaller
		deps.EvaluateSkillTrust = connected.evaluateSkillTrust
		deps.EvaluateAgentTrust = connected.evaluateAgentTrust
		deps.EvaluateConnectionTrust = connected.evaluateConnectionTrust
		wireMarketplaceTrustEvaluators(connected.trustService(), &deps)
		deps.IsOperator = func(r *http.Request) bool {
			return privilegedOrDevelopment(r, connected.Development, models.RoleAdmin, models.RoleDeployer)
		}
		if connected.Store != nil {
			opts := []marketplace.CatalogOption{
				marketplace.WithClock(connected.now),
			}
			if ts := connected.trustService(); ts != nil {
				opts = append(opts, marketplace.WithTrustService(ts))
			}
			if ss := connected.skillsPlexService(); ss != nil {
				opts = append(opts, marketplace.WithSkillsService(ss))
			}
			if as := connected.agentPlexService(); as != nil {
				opts = append(opts, marketplace.WithAgentsService(as))
			}
			if ms := connected.MemPlex; ms != nil {
				opts = append(opts, marketplace.WithMemPlexService(ms))
			}
			deps.Catalog = marketplace.NewCatalogService(connected.Store, opts...)
		}
	} else {
		deps.Ledger = ledger
		deps.IsOperator = func(r *http.Request) bool {
			return privilegedOrDevelopment(r, false, models.RoleAdmin, models.RoleDeployer)
		}
	}
	if ledger != nil {
		var aopts []marketplace.AnalyticsOption
		if deps.Store != nil {
			aopts = append(aopts, marketplace.WithAnalyticsResources(deps.Store))
		}
		deps.Analytics = marketplace.NewAnalyticsService(ledger, aopts...)
	}
	return &MarketplaceHandler{deps: deps}
}

// SetAlerts sets or replaces the content-free alert sink.
func (h *MarketplaceHandler) SetAlerts(sink alerts.EventSink) {
	if h != nil {
		h.deps.Alerts = sink
	}
}

// MountAPI mounts marketplace discovery and analytics routes on the /api/v1 router.
func (h *MarketplaceHandler) MountAPI(r chi.Router) {
	if h == nil || r == nil {
		return
	}
	r.Get("/marketplace", h.GetMarketplace)
	r.Get("/marketplace/analytics", h.GetAnalytics)
}

type marketplaceCatalogParams struct {
	plane             string
	queryText         string
	tag               string
	minTrustTier      string
	vis               string
	includeUnadmitted bool
	limit             int
	offset            int
}

func (h *MarketplaceHandler) parseMarketplaceCatalogParams(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, isOperator bool) (marketplaceCatalogParams, bool) {
	q := r.URL.Query()
	plane := strings.TrimSpace(q.Get("plane"))
	if plane != "" {
		switch plane {
		case marketplace.PlaneSkill, marketplace.PlaneTool, marketplace.PlaneAgent, marketplace.PlaneModel, marketplace.PlaneMemory:
		default:
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "plane must be one of skill, tool, agent, model, memory")
			return marketplaceCatalogParams{}, false
		}
	}

	queryText := strings.TrimSpace(q.Get("q"))
	altQuery := strings.TrimSpace(q.Get("query"))
	if queryText != "" && altQuery != "" && queryText != altQuery {
		Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "conflicting q and query parameters")
		return marketplaceCatalogParams{}, false
	}
	if queryText == "" {
		queryText = altQuery
	}

	tag := strings.TrimSpace(q.Get("tag"))
	minTrustTier := strings.TrimSpace(q.Get("min_trust_tier"))
	if minTrustTier != "" {
		if rank, valid := trust.TierRank(minTrustTier); !valid || rank < 0 {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "min_trust_tier must be one of unverified, emerging, trusted, verified")
			return marketplaceCatalogParams{}, false
		}
	}

	vis := strings.TrimSpace(q.Get("visibility"))
	if vis != "" {
		switch sharing.Visibility(vis) {
		case sharing.VisibilityPrivate, sharing.VisibilityShared, sharing.VisibilityTenant:
		default:
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "visibility must be one of private, shared, tenant")
			return marketplaceCatalogParams{}, false
		}
	}

	includeUnadmitted := false
	if rawInc := strings.TrimSpace(q.Get("include_unadmitted")); rawInc != "" {
		parsed, pErr := strconv.ParseBool(rawInc)
		if pErr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "include_unadmitted must be a boolean")
			return marketplaceCatalogParams{}, false
		}
		includeUnadmitted = parsed
	}
	if includeUnadmitted && !isOperator {
		h.emitAlert(r.Context(), tenant, alerts.EventPolicyDenial, "marketplace", "catalog", "include_unadmitted_forbidden")
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "include_unadmitted requires an operator identity")
		return marketplaceCatalogParams{}, false
	}

	limit := 0
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		parsed, pErr := strconv.Atoi(rawLimit)
		if pErr != nil || parsed < 0 {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "limit must be a non-negative integer")
			return marketplaceCatalogParams{}, false
		}
		limit = parsed
	}

	offset := 0
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		parsed, pErr := strconv.Atoi(rawOffset)
		if pErr != nil || parsed < 0 {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "offset must be a non-negative integer")
			return marketplaceCatalogParams{}, false
		}
		offset = parsed
	}

	return marketplaceCatalogParams{
		plane:             plane,
		queryText:         queryText,
		tag:               tag,
		minTrustTier:      minTrustTier,
		vis:               vis,
		includeUnadmitted: includeUnadmitted,
		limit:             limit,
		offset:            offset,
	}, true
}

func (h *MarketplaceHandler) buildCatalogPolicyFilter(
	tenant, reqMethod, reqPath, reqTraceID string,
	caller sharing.Caller,
	apCaller accesspolicy.Caller,
	compiledPolicies []*accesspolicy.CompiledPolicy,
	now time.Time,
) marketplace.PolicyChecker {
	return func(ctx context.Context, assetPlane, id, kind string) (bool, error) {
		if len(compiledPolicies) == 0 {
			return true, nil
		}
		switch assetPlane {
		case marketplace.PlaneSkill:
			facts, fErr := h.loadSkillFacts(ctx, tenant, id)
			if fErr != nil {
				return false, fErr
			}
			return skillVisibleCompiledByAccessPolicy(ctx, compiledPolicies, tenant, caller, facts, nil, now), nil
		case marketplace.PlaneAgent:
			facts, fErr := h.loadAgentFacts(ctx, tenant, id, kind)
			if fErr != nil {
				return false, fErr
			}
			return agentVisibleCompiledByAccessPolicy(ctx, compiledPolicies, tenant, caller, facts, nil, now), nil
		case marketplace.PlaneTool:
			toolFacts, trustFacts, fErr := h.loadToolFacts(ctx, tenant, id)
			if fErr != nil {
				return false, fErr
			}
			return accesspolicy.VisibleCompiled(ctx, compiledPolicies, accesspolicy.EvalInput{
				Plane:  accesspolicy.PlaneTool,
				Now:    now,
				Caller: apCaller,
				Request: accesspolicy.RequestFacts{
					TenantID: tenant,
					Method:   reqMethod,
					Path:     reqPath,
					TraceID:  reqTraceID,
				},
				Tool:  toolFacts,
				Trust: trustFacts,
			}), nil
		case marketplace.PlaneModel:
			modelFacts, surfaceFacts, trustFacts, fErr := h.loadModelFacts(ctx, tenant, id)
			if fErr != nil {
				return false, fErr
			}
			return accesspolicy.VisibleCompiled(ctx, compiledPolicies, accesspolicy.EvalInput{
				Plane:  accesspolicy.PlaneModel,
				Now:    now,
				Caller: apCaller,
				Request: accesspolicy.RequestFacts{
					TenantID: tenant,
					Method:   reqMethod,
					Path:     reqPath,
					Protocol: surfaceFacts.Protocol,
					TraceID:  reqTraceID,
				},
				Model:   modelFacts,
				Surface: surfaceFacts,
				Trust:   trustFacts,
			}), nil
		case marketplace.PlaneMemory:
			memFacts, trustFacts, fErr := h.loadMemoryFacts(ctx, tenant, id)
			if fErr != nil {
				return false, fErr
			}
			return accesspolicy.VisibleCompiled(ctx, compiledPolicies, accesspolicy.EvalInput{
				Plane:  accesspolicy.PlaneMemory,
				Now:    now,
				Caller: apCaller,
				Request: accesspolicy.RequestFacts{
					TenantID: tenant,
					Method:   reqMethod,
					Path:     reqPath,
					TraceID:  reqTraceID,
				},
				Memory: memFacts,
				Trust:  trustFacts,
			}), nil
		default:
			return false, nil
		}
	}
}

// GetMarketplace serves GET /api/v1/marketplace with verified caller sharing,
// fail-closed AccessPolicy filtering, strict query validation, and operator
// gating on include_unadmitted=true.
func (h *MarketplaceHandler) GetMarketplace(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.deps.Catalog == nil || h.deps.ResolveTenant == nil || h.deps.SharingCaller == nil {
		Error(w, r, http.StatusServiceUnavailable, "MARKETPLACE_UNAVAILABLE", "marketplace catalog unavailable")
		return
	}
	tenant, ok := h.deps.ResolveTenant(w, r)
	if !ok {
		return
	}
	caller, err := h.deps.SharingCaller(r, tenant)
	if err != nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}

	isOperator := h.isOperatorCaller(r, caller)
	params, ok := h.parseMarketplaceCatalogParams(w, r, tenant, caller, isOperator)
	if !ok {
		return
	}

	var compiledPolicies []*accesspolicy.CompiledPolicy
	if h.deps.CompiledAccessPolicies != nil {
		var polErr error
		compiledPolicies, polErr = h.deps.CompiledAccessPolicies(r.Context(), tenant)
		if polErr != nil {
			Error(w, r, http.StatusServiceUnavailable, "ACCESS_POLICY_UNAVAILABLE", "access policy could not be evaluated; the request was refused")
			return
		}
	}

	var apCaller accesspolicy.Caller
	if h.deps.AccessPolicyCaller != nil {
		apCaller = h.deps.AccessPolicyCaller(r)
	} else {
		apCaller = accessPolicyCallerFromSharing(caller)
	}
	policyFilter := h.buildCatalogPolicyFilter(tenant, r.Method, r.URL.Path, GetRequestID(r.Context()), caller, apCaller, compiledPolicies, h.now())

	page, err := h.deps.Catalog.List(r.Context(), marketplace.CatalogQuery{
		TenantID:          tenant,
		Caller:            caller,
		IsOperator:        isOperator,
		Plane:             params.plane,
		Query:             params.queryText,
		Tag:               params.tag,
		MinTrustTier:      params.minTrustTier,
		Visibility:        params.vis,
		IncludeUnadmitted: params.includeUnadmitted,
		PolicyFilter:      policyFilter,
		Limit:             params.limit,
		Offset:            params.offset,
	})
	if err != nil {
		switch {
		case errors.Is(err, sharing.ErrUnauthorized):
			Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		case errors.Is(err, sharing.ErrForbidden):
			h.emitAlert(r.Context(), tenant, alerts.EventPolicyDenial, "marketplace", "catalog", "marketplace_forbidden")
			Error(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
		case errors.Is(err, marketplace.ErrInvalidQuery):
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", err.Error())
		default:
			Error(w, r, http.StatusInternalServerError, "MARKETPLACE_FAILED", "failed to query marketplace catalog")
		}
		return
	}
	JSON(w, http.StatusOK, page)
}

// GetAnalytics serves GET /api/v1/marketplace/analytics with operator gating,
// tenant scoping from verified identity, time/limit bounds validation, and
// unknown-vs-zero fidelity.
func (h *MarketplaceHandler) GetAnalytics(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.deps.Analytics == nil || h.deps.ResolveTenant == nil || h.deps.SharingCaller == nil {
		Error(w, r, http.StatusServiceUnavailable, "ANALYTICS_UNAVAILABLE", "marketplace analytics unavailable")
		return
	}
	tenant, ok := h.deps.ResolveTenant(w, r)
	if !ok {
		return
	}
	caller, err := h.deps.SharingCaller(r, tenant)
	if err != nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	if !h.isOperatorCaller(r, caller) {
		h.emitAlert(r.Context(), tenant, alerts.EventPolicyDenial, "marketplace", "analytics", "operator_required")
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "operator role required for marketplace analytics")
		return
	}

	q := r.URL.Query()
	plane := strings.TrimSpace(q.Get("plane"))
	resourceID := strings.TrimSpace(q.Get("resource_id"))

	var since, until time.Time
	if rawSince := strings.TrimSpace(q.Get("since")); rawSince != "" {
		parsed, pErr := parseAnalyticsTime(rawSince)
		if pErr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "since must be RFC3339 timestamp")
			return
		}
		since = parsed
	}
	if rawUntil := strings.TrimSpace(q.Get("until")); rawUntil != "" {
		parsed, pErr := parseAnalyticsTime(rawUntil)
		if pErr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "until must be RFC3339 timestamp")
			return
		}
		until = parsed
	}
	if !since.IsZero() && !until.IsZero() && !until.After(since) {
		Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "until must be strictly after since")
		return
	}

	includeReported := false
	if rawRep := strings.TrimSpace(q.Get("include_reported")); rawRep != "" {
		parsed, pErr := strconv.ParseBool(rawRep)
		if pErr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "include_reported must be a boolean")
			return
		}
		includeReported = parsed
	}

	limit := 0
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		parsed, pErr := strconv.Atoi(rawLimit)
		if pErr != nil || parsed < 0 {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "limit must be a non-negative integer")
			return
		}
		limit = parsed
	}

	report, err := h.deps.Analytics.Report(r.Context(), marketplace.AnalyticsQuery{
		TenantID:        tenant,
		Plane:           plane,
		ResourceID:      resourceID,
		Since:           since,
		Until:           until,
		IncludeReported: includeReported,
		Limit:           limit,
	})
	if err != nil {
		switch {
		case errors.Is(err, marketplace.ErrInvalidQuery):
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", err.Error())
		case errors.Is(err, marketplace.ErrLedgerUnavailable):
			Error(w, r, http.StatusServiceUnavailable, "LEDGER_UNAVAILABLE", err.Error())
		default:
			Error(w, r, http.StatusInternalServerError, "ANALYTICS_FAILED", "failed to compute marketplace analytics")
		}
		return
	}
	JSON(w, http.StatusOK, report)
}

func (h *MarketplaceHandler) isOperatorCaller(r *http.Request, caller sharing.Caller) bool {
	if caller.CallerKind == CallerAgent {
		return false
	}
	if h.deps.IsOperator != nil {
		return h.deps.IsOperator(r)
	}
	return privilegedOrDevelopment(r, h.deps.Development, models.RoleAdmin, models.RoleDeployer)
}

func (h *MarketplaceHandler) loadSkillFacts(ctx context.Context, tenant, id string) (accesspolicy.SkillFacts, error) {
	facts := accesspolicy.SkillFacts{
		ID:       id,
		Name:     id,
		TenantID: tenant,
	}
	if h.deps.Store == nil {
		return facts, nil
	}
	rec, err := h.deps.Store.Get(ctx, tenant, skillsplex.KindSkill, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return facts, nil
		}
		return facts, err
	}
	var sk skillsplex.Skill
	if json.Unmarshal(rec.Spec, &sk) == nil {
		if sk.Name != "" {
			facts.Name = sk.Name
		}
		facts.Owner = sk.Owner.PrincipalID
		facts.Visibility = string(sk.Visibility)
		facts.Tags = accessPolicyMapTags(sk.Tags)
		if h.deps.EvaluateSkillTrust != nil {
			sum, tErr := h.deps.EvaluateSkillTrust(ctx, tenant, &sk, sk.LatestDigest)
			if tErr != nil {
				return facts, tErr
			}
			if ptr := accessPolicyTrustFacts(sum); ptr != nil {
				facts.Trust = *ptr
			}
		}
	}
	return facts, nil
}

func (h *MarketplaceHandler) loadAgentFacts(ctx context.Context, tenant, id, kind string) (accesspolicy.AgentFacts, error) {
	facts := accesspolicy.AgentFacts{
		ID:       id,
		Name:     id,
		TenantID: tenant,
	}
	if h.deps.Store == nil {
		return facts, nil
	}
	if kind == agentplex.KindSharedAgent {
		rec, err := h.deps.Store.Get(ctx, tenant, agentplex.KindSharedAgent, id)
		if err != nil {
			if errors.Is(err, resources.ErrNotFound) {
				return facts, nil
			}
			return facts, err
		}
		var ag agentplex.SharedAgent
		if json.Unmarshal(rec.Spec, &ag) == nil {
			if ag.Name != "" {
				facts.Name = ag.Name
			}
			facts.Owner = ag.Owner.PrincipalID
			facts.Visibility = string(ag.Visibility)
			facts.Protocol = "aiplex"
			if h.deps.EvaluateAgentTrust != nil {
				sum, tErr := h.deps.EvaluateAgentTrust(ctx, tenant, &ag, ag.LatestDigest)
				if tErr != nil {
					return facts, tErr
				}
				if ptr := accessPolicyTrustFacts(sum); ptr != nil {
					facts.Trust = *ptr
				}
			}
		}
		return facts, nil
	}
	return h.loadAgentConnectionFacts(ctx, tenant, id, facts)
}

func (h *MarketplaceHandler) loadAgentConnectionFacts(ctx context.Context, tenant, id string, facts accesspolicy.AgentFacts) (accesspolicy.AgentFacts, error) {
	rec, err := h.deps.Store.Get(ctx, tenant, agentplex.KindAgentConnection, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return facts, nil
		}
		return facts, err
	}
	var owner sharing.Owner
	var conn struct {
		Name       string             `json:"name"`
		Provider   string             `json:"provider"`
		Owner      sharing.Owner      `json:"owner"`
		Visibility sharing.Visibility `json:"visibility"`
	}
	if json.Unmarshal(rec.Spec, &conn) == nil {
		if name := strings.TrimSpace(conn.Name); name != "" {
			facts.Name = name
		}
		facts.Protocol = conn.Provider
		owner = conn.Owner
		vis := conn.Visibility
		aclRec, aclErr := h.deps.Store.Get(ctx, tenant, marketplace.KindAgentConnectionACL, id)
		if aclErr != nil {
			if !errors.Is(aclErr, resources.ErrNotFound) {
				return facts, aclErr
			}
		} else {
			var acl AgentConnectionACL
			if json.Unmarshal(aclRec.Spec, &acl) == nil && acl.TenantID == tenant && acl.ConnectionID == id {
				owner = acl.Owner
				vis = acl.Visibility
			}
		}
		facts.Owner = owner.PrincipalID
		if vis == "" {
			vis = sharing.VisibilityPrivate
		}
		facts.Visibility = string(vis)
	}
	if h.deps.EvaluateAgentConnectionTrust != nil {
		sum, tErr := h.deps.EvaluateAgentConnectionTrust(ctx, tenant, id, agentConnectionDigest(rec.Spec), owner)
		if tErr != nil {
			return facts, tErr
		}
		if ptr := accessPolicyTrustFacts(sum); ptr != nil {
			facts.Trust = *ptr
		}
	} else if h.deps.EvaluateConnectionTrust != nil {
		sum, tErr := h.deps.EvaluateConnectionTrust(ctx, tenant, id, agentConnectionDigest(rec.Spec))
		if tErr != nil {
			return facts, tErr
		}
		if ptr := accessPolicyTrustFacts(sum); ptr != nil {
			facts.Trust = *ptr
		}
	}
	return facts, nil
}

func (h *MarketplaceHandler) loadToolFacts(ctx context.Context, tenant, id string) (accesspolicy.ToolFacts, *accesspolicy.TrustFacts, error) {
	facts := accesspolicy.ToolFacts{
		ConnectionID: id,
		Name:         id,
	}
	if h.deps.Store == nil {
		return facts, nil, nil
	}
	rec, err := h.deps.Store.Get(ctx, tenant, marketplace.KindToolConnection, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return facts, nil, nil
		}
		return facts, nil, err
	}
	var spec struct {
		Name       string        `json:"name"`
		Owner      sharing.Owner `json:"owner"`
		Provenance *struct {
			Name string `json:"name"`
		} `json:"provenance"`
	}
	var trustFacts *accesspolicy.TrustFacts
	if json.Unmarshal(rec.Spec, &spec) == nil {
		name := strings.TrimSpace(spec.Name)
		if name == "" && spec.Provenance != nil {
			name = strings.TrimSpace(spec.Provenance.Name)
		}
		if name != "" {
			facts.Name = name
		}
		owner := spec.Owner
		aclRec, aclErr := h.deps.Store.Get(ctx, tenant, marketplace.KindToolConnectionACL, id)
		if aclErr != nil {
			if !errors.Is(aclErr, resources.ErrNotFound) {
				return facts, nil, aclErr
			}
		} else {
			var acl struct {
				ConnectionID string        `json:"connection_id"`
				TenantID     string        `json:"tenant_id"`
				Owner        sharing.Owner `json:"owner"`
			}
			if json.Unmarshal(aclRec.Spec, &acl) == nil && acl.TenantID == tenant && acl.ConnectionID == id {
				owner = acl.Owner
			}
		}
		if h.deps.EvaluateToolTrust != nil {
			sum, tErr := h.deps.EvaluateToolTrust(ctx, tenant, id, agentConnectionDigest(rec.Spec), owner)
			if tErr != nil {
				return facts, nil, tErr
			}
			trustFacts = accessPolicyTrustFacts(sum)
		}
	}
	return facts, trustFacts, nil
}

func (h *MarketplaceHandler) loadModelFacts(ctx context.Context, tenant, id string) (accesspolicy.ModelFacts, accesspolicy.SurfaceFacts, *accesspolicy.TrustFacts, error) {
	modelFacts := accesspolicy.ModelFacts{SurfaceID: id}
	surfaceFacts := accesspolicy.SurfaceFacts{ID: id}
	if h.deps.Store == nil {
		return modelFacts, surfaceFacts, nil, nil
	}
	rec, err := h.deps.Store.Get(ctx, tenant, marketplace.KindModelSurface, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return modelFacts, surfaceFacts, nil, nil
		}
		return modelFacts, surfaceFacts, nil, err
	}
	var conn ModelConnection
	var trustFacts *accesspolicy.TrustFacts
	if json.Unmarshal(rec.Spec, &conn) == nil {
		provider := conn.Surface.EffectiveProvider()
		modelFacts.Provider = provider
		modelFacts.Protocol = conn.Surface.Protocol
		surfaceFacts.Provider = provider
		surfaceFacts.Protocol = conn.Surface.Protocol
		surfaceFacts.Origin = conn.Surface.Origin
		surfaceFacts.Location = conn.Surface.Location
		surfaceFacts.Publisher = conn.Surface.Publisher
		if h.deps.EvaluateModelTrust != nil {
			sum, tErr := h.deps.EvaluateModelTrust(ctx, tenant, id, agentConnectionDigest(rec.Spec))
			if tErr != nil {
				return modelFacts, surfaceFacts, nil, tErr
			}
			trustFacts = accessPolicyTrustFacts(sum)
		}
	}
	return modelFacts, surfaceFacts, trustFacts, nil
}

func (h *MarketplaceHandler) loadMemoryFacts(ctx context.Context, tenant, id string) (accesspolicy.MemoryFacts, *accesspolicy.TrustFacts, error) {
	facts := accesspolicy.MemoryFacts{Namespace: id}
	if h.deps.Store == nil {
		return facts, nil, nil
	}
	rec, err := h.deps.Store.Get(ctx, tenant, memplex.KindNamespace, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return facts, nil, nil
		}
		return facts, nil, err
	}
	var ns memplex.NamespaceSpec
	var trustFacts *accesspolicy.TrustFacts
	if json.Unmarshal(rec.Spec, &ns) == nil {
		if ns.TenantID == "" {
			ns.TenantID = tenant
		}
		vis := ns.Visibility
		if vis == "" {
			vis = sharing.VisibilityPrivate
		}
		facts.Visibility = string(vis)
		facts.Tags = accessPolicyMapTags(ns.Tags)
		if h.deps.EvaluateMemoryTrust != nil {
			cp := ns.Clone()
			cp.Revision = 0
			rawNS, mErr := json.Marshal(cp)
			if mErr != nil {
				return facts, nil, mErr
			}
			sum, tErr := h.deps.EvaluateMemoryTrust(ctx, tenant, &ns, agentConnectionDigest(rawNS))
			if tErr != nil {
				return facts, nil, tErr
			}
			trustFacts = accessPolicyTrustFacts(sum)
		}
	}
	return facts, trustFacts, nil
}

func (h *MarketplaceHandler) emitAlert(_ context.Context, tenant, evType, kind, id, reason string) {
	if h == nil || h.deps.Alerts == nil || tenant == "" || evType == "" {
		return
	}
	ts := h.now().UTC()
	if evType == alerts.EventPolicyDenial {
		emitMarketplacePolicyDenialAlert(h.deps.Alerts, tenant, kind, id, reason, ts)
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	et := sanitizeAlertField(evType, 128, false, alerts.EventPolicyDenial)
	rk := sanitizeAlertField(kind, 128, false, "marketplace")
	ri := sanitizeAlertField(id, 512, false, "unknown")
	rs := sanitizeAlertField(reason, 256, true, "marketplace alert")
	enqueueValidatedAlert(h.deps.Alerts, alerts.Event{
		Type:         et,
		Timestamp:    ts,
		TenantID:     t,
		Severity:     "warning",
		Title:        sanitizeAlertField("Marketplace "+et, 256, true, "Marketplace alert"),
		Summary:      sanitizeAlertField(fmt.Sprintf("%s %s (%s)", rk, ri, rs), 1024, true, "Marketplace alert"),
		ResourceKind: rk,
		ResourceID:   ri,
		Reason:       rs,
	})
}

func (h *MarketplaceHandler) now() time.Time {
	if h.deps.Now != nil {
		return h.deps.Now()
	}
	return time.Now()
}

func parseAnalyticsTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, errors.New("invalid RFC3339 timestamp")
}
