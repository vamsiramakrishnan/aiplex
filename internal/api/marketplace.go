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

	ResolveTenant           func(w http.ResponseWriter, r *http.Request) (string, bool)
	SharingCaller           func(r *http.Request, tenant string) (sharing.Caller, error)
	CompiledAccessPolicies  func(ctx context.Context, tenant string) ([]*accesspolicy.CompiledPolicy, error)
	AccessPolicyCaller      func(r *http.Request) accesspolicy.Caller
	IsOperator              func(r *http.Request) bool
	EvaluateSkillTrust      func(ctx context.Context, tenant string, sk *skillsplex.Skill, digest string) (trust.Summary, error)
	EvaluateAgentTrust      func(ctx context.Context, tenant string, ag *agentplex.SharedAgent, digest string) (trust.Summary, error)
	EvaluateConnectionTrust func(ctx context.Context, tenant, connID, connDigest string) (trust.Summary, error)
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

	q := r.URL.Query()
	plane := strings.TrimSpace(q.Get("plane"))
	if plane != "" {
		switch plane {
		case marketplace.PlaneSkill, marketplace.PlaneTool, marketplace.PlaneAgent:
		default:
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "plane must be one of skill, tool, agent")
			return
		}
	}

	queryText := strings.TrimSpace(q.Get("q"))
	altQuery := strings.TrimSpace(q.Get("query"))
	if queryText != "" && altQuery != "" && queryText != altQuery {
		Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "conflicting q and query parameters")
		return
	}
	if queryText == "" {
		queryText = altQuery
	}

	tag := strings.TrimSpace(q.Get("tag"))
	minTrustTier := strings.TrimSpace(q.Get("min_trust_tier"))
	if minTrustTier != "" {
		if rank, valid := trust.TierRank(minTrustTier); !valid || rank < 0 {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "min_trust_tier must be one of unverified, emerging, trusted, verified")
			return
		}
	}

	vis := strings.TrimSpace(q.Get("visibility"))
	if vis != "" {
		switch sharing.Visibility(vis) {
		case sharing.VisibilityPrivate, sharing.VisibilityShared, sharing.VisibilityTenant:
		default:
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "visibility must be one of private, shared, tenant")
			return
		}
	}

	includeUnadmitted := false
	if rawInc := strings.TrimSpace(q.Get("include_unadmitted")); rawInc != "" {
		parsed, pErr := strconv.ParseBool(rawInc)
		if pErr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "include_unadmitted must be a boolean")
			return
		}
		includeUnadmitted = parsed
	}

	isOperator := h.isOperatorCaller(r, caller)
	if includeUnadmitted && !isOperator {
		h.emitAlert(r.Context(), tenant, alerts.EventPolicyDenial, "marketplace", "catalog", "include_unadmitted_forbidden")
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "include_unadmitted requires an operator identity")
		return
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

	offset := 0
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		parsed, pErr := strconv.Atoi(rawOffset)
		if pErr != nil || parsed < 0 {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "offset must be a non-negative integer")
			return
		}
		offset = parsed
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

	now := h.now()
	var apCaller accesspolicy.Caller
	if h.deps.AccessPolicyCaller != nil {
		apCaller = h.deps.AccessPolicyCaller(r)
	} else {
		apCaller = accessPolicyCallerFromSharing(caller)
	}
	reqMethod, reqPath, reqTraceID := r.Method, r.URL.Path, GetRequestID(r.Context())

	policyFilter := func(ctx context.Context, assetPlane, id, kind string) (bool, error) {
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
				Tool: accesspolicy.ToolFacts{
					ConnectionID: id,
				},
			}), nil
		default:
			return false, nil
		}
	}

	page, err := h.deps.Catalog.List(r.Context(), marketplace.CatalogQuery{
		TenantID:          tenant,
		Caller:            caller,
		IsOperator:        isOperator,
		Plane:             plane,
		Query:             queryText,
		Tag:               tag,
		MinTrustTier:      minTrustTier,
		Visibility:        vis,
		IncludeUnadmitted: includeUnadmitted,
		PolicyFilter:      policyFilter,
		Limit:             limit,
		Offset:            offset,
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
		return facts, nil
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
		if err == nil {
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
		}
		return facts, nil
	}
	rec, err := h.deps.Store.Get(ctx, tenant, agentplex.KindAgentConnection, id)
	if err == nil {
		var conn struct {
			Provider string `json:"provider"`
		}
		if json.Unmarshal(rec.Spec, &conn) == nil {
			facts.Protocol = conn.Provider
		}
		if h.deps.EvaluateConnectionTrust != nil {
			sum, tErr := h.deps.EvaluateConnectionTrust(ctx, tenant, id, agentConnectionDigest(rec.Spec))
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

func (h *MarketplaceHandler) emitAlert(ctx context.Context, tenant, evType, kind, id, reason string) {
	if h.deps.Alerts == nil || tenant == "" || evType == "" {
		return
	}
	_ = h.deps.Alerts.Enqueue(alerts.Event{
		ID:           alerts.NewEventID(),
		Type:         evType,
		Timestamp:    h.now().UTC(),
		TenantID:     tenant,
		Severity:     "warning",
		Title:        fmt.Sprintf("Marketplace %s", evType),
		Summary:      fmt.Sprintf("Marketplace request denied (%s)", reason),
		ResourceKind: kind,
		ResourceID:   id,
		Reason:       reason,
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
