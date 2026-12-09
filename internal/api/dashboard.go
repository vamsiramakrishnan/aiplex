package api

import (
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// DashboardHandler serves unified observability endpoints.
type DashboardHandler struct {
	store registry.DashboardStore
	// Ledger and Tenant, when set, make the 24-hour usage figures come from the
	// usage ledger (the source of the usage API); otherwise only the legacy
	// registry usage records are available.
	Ledger usageledger.Store
	Tenant func(*http.Request) (string, error)
	// Now is the clock; nil uses time.Now.
	Now func() time.Time

	denialMu    sync.Mutex
	denialLimit *rate.Limiter
}

// NewDashboardHandler creates a dashboard API handler.
func NewDashboardHandler(store registry.DashboardStore) *DashboardHandler {
	return &DashboardHandler{store: store}
}

// GetStats returns the unified dashboard overview.
// GET /api/v1/dashboard/stats
func (h *DashboardHandler) GetStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Derive every plane count from the same snapshot instead of issuing five
	// potentially inconsistent database reads. An unavailable source is not zero.
	allInstances, err := h.store.ListInstances(ctx, "")
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "STATS_UNAVAILABLE", "instance inventory unavailable")
		return
	}
	agents, err := h.store.ListAgents(ctx)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "STATS_UNAVAILABLE", "agent inventory unavailable")
		return
	}

	running := 0
	planes := map[models.Plane]bool{}
	counts := map[models.Plane]int{}
	for _, inst := range allInstances {
		if inst.Status == models.StatusRunning {
			running++
		}
		planes[inst.Plane] = true
		counts[inst.Plane]++
	}

	usage, ok := h.resolveStatsUsage(w, r)
	if !ok {
		return
	}

	// Delegations count (efficient — no full fetch)
	delegationCount, err := h.store.CountDelegations(ctx)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "STATS_UNAVAILABLE", "delegation reporting unavailable")
		return
	}

	// Policy denials in the last 24 hours (the field is policy_denials_24h).
	now := time.Now()
	if h.Now != nil {
		now = h.Now()
	}
	denialCount, err := h.store.CountPolicyDenialsSince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "STATS_UNAVAILABLE", "policy reporting unavailable")
		return
	}

	stats := models.DashboardStats{
		TotalInstances:           len(allInstances),
		RunningInstances:         running,
		RegisteredAgents:         len(agents),
		ActivePlanes:             len(planes),
		MCPlexInstances:          counts[models.PlaneMCPlex],
		A2APlexInstances:         counts[models.PlaneA2APlex],
		LLMPlexInstances:         counts[models.PlaneLLMPlex],
		SkillsPlexInstances:      counts[models.PlaneSkillsPlex],
		DailyCostUSD:             usage.DailyCostUSD,
		DailyCost:                usage.DailyCost,
		DailyTokens:              usage.DailyTokens,
		DailyRequests:            usage.DailyRequests,
		DailyUsageTruncated:      usage.DailyUsageTruncated,
		ToolCalls:                usage.ToolCalls,
		DailyUnknownCostRecords:  usage.DailyUnknownCostRecords,
		DailyUnknownUsageRecords: usage.DailyUnknownUsageRecords,
		UsageSource:              usage.UsageSource,
		DelegationsRecordedTotal: delegationCount,
		A2ADelegations:           delegationCount,
		PolicyDenials:            denialCount,
	}

	JSON(w, http.StatusOK, stats)
}

func (h *DashboardHandler) resolveStatsUsage(w http.ResponseWriter, r *http.Request) (models.DashboardStats, bool) {
	if h.Ledger != nil && h.Tenant != nil {
		tenant, terr := h.Tenant(r)
		if terr != nil || tenant == "" {
			Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
			return models.DashboardStats{}, false
		}
		u, lerr := h.ledgerUsage(r, tenant)
		if lerr != nil {
			Error(w, r, http.StatusServiceUnavailable, "STATS_UNAVAILABLE", "usage reporting unavailable")
			return models.DashboardStats{}, false
		}
		return u, true
	}
	legacy, uerr := h.store.GetUsageSummary(r.Context(), "", "", "day")
	if uerr != nil || legacy == nil {
		Error(w, r, http.StatusServiceUnavailable, "STATS_UNAVAILABLE", "usage reporting unavailable")
		return models.DashboardStats{}, false
	}
	if legacy.RequestCount == 0 {
		// Without a ledger or recorded legacy requests, usage figures are unknown (null), never zero.
		return models.DashboardStats{UsageSource: "legacy-store"}, true
	}
	cost, tokens, requests := legacy.TotalCostUSD, legacy.TotalTokens, legacy.RequestCount
	out := models.DashboardStats{DailyCostUSD: &cost, DailyTokens: &tokens, DailyRequests: &requests, UsageSource: "legacy-store"}
	if c := legacy.TotalCost; c != nil {
		out.DailyCost = []usageledger.CostTotal{{Currency: c.Currency, Basis: c.Basis, Amount: c.Amount, Scale: c.Scale, Records: requests}}
	} else if cost > 0 {
		if fc := floatToCostUSD(cost, usageledger.BasisReported); fc != nil {
			out.DailyCost = []usageledger.CostTotal{{Currency: fc.Currency, Basis: fc.Basis, Amount: fc.Amount, Scale: fc.Scale, Records: requests}}
		}
	}
	return out, true
}

// ledgerUsage totals the last 24 hours of the tenant's ledger. Unknown stays
// unknown: tokens and cost are null when no record carried them, and the
// records that lacked them are counted separately.
func (h *DashboardHandler) ledgerUsage(r *http.Request, tenant string) (models.DashboardStats, error) {
	now := time.Now()
	if h.Now != nil {
		now = h.Now()
	}
	summary, err := usageledger.Summarize(r.Context(), h.Ledger, tenant, usageledger.SummaryQuery{
		// Managed exchanges only: harness-reported records can describe the
		// same requests, so they are not added to these totals.
		Filter:  usageledger.Filter{Since: now.Add(-24 * time.Hour), Source: usageledger.SourceManaged},
		GroupBy: []string{"plane", "tool_name"},
	})
	if err != nil {
		return models.DashboardStats{}, err
	}
	var requests, toolCalls, tokens, unknownUsage, unknownCost int64
	tokensReported := false
	for _, g := range summary.Groups {
		requests += g.Requests
		if g.Key["plane"] == usageledger.PlaneMCP && g.Key["tool_name"] != "" {
			toolCalls += g.Requests
		}
		unknownUsage += g.UnknownUsageRecords
		unknownCost += g.UnknownCostRecords
		for _, name := range []string{"input_tokens", "output_tokens"} {
			if v, ok := g.Tokens[name]; ok {
				tokens += v
				tokensReported = true
			}
		}
	}
	costTotals, dailyUSD := sumCostTotalsByCurrencyBasis(summary.Groups)
	out := models.DashboardStats{
		DailyRequests:            &requests,
		ToolCalls:                &toolCalls,
		DailyCost:                costTotals,
		DailyCostUSD:             dailyUSD,
		DailyUsageTruncated:      summary.Truncated,
		DailyUnknownCostRecords:  unknownCost,
		DailyUnknownUsageRecords: unknownUsage,
		UsageSource:              "ledger",
	}
	if tokensReported {
		out.DailyTokens = &tokens
	}
	return out, nil
}

// ListPolicyDenials returns recent authorization denials, newest first.
// GET /api/v1/dashboard/denials?limit=50 (default 50, at most 1000)
func (h *DashboardHandler) ListPolicyDenials(w http.ResponseWriter, r *http.Request) {
	limit, err := telemetryLimit(r, 50)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_LIMIT", err.Error())
		return
	}
	cursorRaw := r.URL.Query().Get("cursor")
	hasCursorParam := r.URL.Query().Has("cursor")
	var afterTS time.Time
	var afterID string
	fetchLimit := limit + 1
	if hasCursorParam {
		if cursorRaw != "" {
			afterTS, afterID, err = decodeTSIDCursor(cursorRaw)
			if err != nil {
				Error(w, r, http.StatusBadRequest, "INVALID_CURSOR", "invalid cursor")
				return
			}
		}
		fetchLimit = 2001
	}
	denials, err := h.store.ListPolicyDenials(r.Context(), fetchLimit)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "policy denials unavailable")
		return
	}
	if denials == nil {
		denials = []models.PolicyDenial{}
	}
	denials = sliceAfterCursor(denials, afterTS, afterID, func(d models.PolicyDenial) time.Time { return d.Timestamp }, func(d models.PolicyDenial) string { return d.ID })
	nextCursor := ""
	if len(denials) > limit {
		denials = denials[:limit]
		last := denials[len(denials)-1]
		nextCursor = encodeTSIDCursor(last.Timestamp, last.ID)
	}
	if nextCursor != "" {
		w.Header().Set("X-Next-Cursor", nextCursor)
	}
	if hasCursorParam {
		resp := map[string]any{"denials": denials}
		if nextCursor != "" {
			resp["next_cursor"] = nextCursor
		}
		JSON(w, http.StatusOK, resp)
		return
	}
	JSON(w, http.StatusOK, denials)
}
