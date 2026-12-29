package mcpserve

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const (
	defaultAccessPoints = 50
	maxRunsPage         = 1000
	maxDelegationsPage  = 1000
	maxDenialsPage      = 1000
)

type callerAccessPointsPage struct {
	AccessPoints []aiplex.AccessPointCallerView `json:"access_points"`
	CallerScoped bool                           `json:"caller_scoped"`
	NextCursor   string                         `json:"next_cursor,omitempty"`
	Scanned      int                            `json:"scanned,omitempty"`
}

type tenantListCallerScoped struct {
	Tenants      []aiplex.TenantView `json:"tenants"`
	TenancyMode  string              `json:"tenancy_mode,omitempty"`
	HomeTenant   string              `json:"home_tenant,omitempty"`
	CallerScoped bool                `json:"caller_scoped"`
}

type toolConnectionsPage struct {
	ToolConnections []resources.Record `json:"tool_connections"`
	NextCursor      string             `json:"next_cursor,omitempty"`
	Scanned         int                `json:"scanned,omitempty"`
}

type modelSurfacesPage struct {
	ModelSurfaces []resources.Record `json:"model_surfaces"`
	NextCursor    string             `json:"next_cursor,omitempty"`
	Scanned       int                `json:"scanned,omitempty"`
}

func intProp(minVal, maxVal int, desc string) map[string]any {
	return map[string]any{
		"type":        "integer",
		"minimum":     minVal,
		"maximum":     maxVal,
		"description": desc,
	}
}

func parseOptionalWindow(sinceRaw, untilRaw string, now time.Time) (time.Time, time.Time, error) {
	var sinceTime, untilTime time.Time
	if strings.TrimSpace(sinceRaw) != "" {
		var err error
		sinceTime, err = parseSince(sinceRaw, now)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
	}
	if strings.TrimSpace(untilRaw) != "" {
		var err error
		untilTime, err = parseSince(untilRaw, now)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("until %q is not a duration like 1h or an RFC 3339 time", untilRaw)
		}
	}
	if !sinceTime.IsZero() && !untilTime.IsZero() && untilTime.Before(sinceTime) {
		return time.Time{}, time.Time{}, fmt.Errorf("until must not precede since")
	}
	return sinceTime, untilTime, nil
}

func listAccessPoints(ctx context.Context, s *Server, limit int, cursor string) (any, error) {
	if limit < 0 || limit > maxAccessPoint {
		return nil, fmt.Errorf("limit must be between 1 and %d", maxAccessPoint)
	}
	list, err := s.Client.ListOverviewAccessPoints(ctx, limit, cursor)
	if err == nil {
		return list, nil
	}
	if !aiplex.IsForbidden(err) {
		return nil, err
	}
	pageLimit := limit
	if pageLimit == 0 {
		pageLimit = defaultAccessPoints
	}
	page, verr := s.Client.ListVisibleAccessPointsPage(ctx, aiplex.ResourcePageOptions{
		Limit:  pageLimit,
		Cursor: cursor,
	})
	if verr != nil {
		return nil, verr
	}
	recs := page.Records
	if recs == nil {
		recs = []aiplex.AccessPointCallerView{}
	}
	return callerAccessPointsPage{
		AccessPoints: recs,
		CallerScoped: true,
		NextCursor:   page.NextCursor,
		Scanned:      page.Scanned,
	}, nil
}

func runListAuditEvents(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		ResourceKind string `json:"resource_kind"`
		ResourceID   string `json:"resource_id"`
		Action       string `json:"action"`
		PrincipalID  string `json:"principal_id"`
		Query        string `json:"query"`
		StatusCode   int    `json:"status_code"`
		Since        string `json:"since"`
		Until        string `json:"until"`
		Limit        int    `json:"limit"`
		Cursor       string `json:"cursor"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Limit < 0 || a.Limit > audit.MaxLimit {
		return nil, fmt.Errorf("limit must be between 1 and %d", audit.MaxLimit)
	}
	if a.StatusCode != 0 && (a.StatusCode < 100 || a.StatusCode > 599) {
		return nil, fmt.Errorf("status_code must be between 100 and 599")
	}
	sinceTime, untilTime, err := parseOptionalWindow(a.Since, a.Until, time.Now())
	if err != nil {
		return nil, err
	}
	return s.Client.ListAuditEvents(ctx, &aiplex.AuditListOptions{
		ResourceKind: a.ResourceKind,
		ResourceID:   a.ResourceID,
		Action:       a.Action,
		PrincipalID:  a.PrincipalID,
		Query:        a.Query,
		StatusCode:   a.StatusCode,
		Since:        sinceTime,
		Until:        untilTime,
		Limit:        a.Limit,
		Cursor:       a.Cursor,
	})
}

func runListAlertWebhooks(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var empty struct{}
	if err := decodeArgs(args, &empty); err != nil {
		return nil, err
	}
	webhooks, err := s.Client.ListAlertWebhooks(ctx)
	if err != nil {
		return nil, err
	}
	if webhooks == nil {
		webhooks = []aiplex.AlertWebhookRecord{}
	}
	return map[string]any{"webhooks": webhooks}, nil
}

func runListRuns(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		AgentID           string `json:"agent_id"`
		HasUnknownEffects bool   `json:"has_unknown_effects"`
		HasObligations    bool   `json:"has_obligations"`
		Limit             int    `json:"limit"`
		Cursor            string `json:"cursor"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Limit < 0 || a.Limit > maxRunsPage {
		return nil, fmt.Errorf("limit must be between 1 and %d", maxRunsPage)
	}
	return s.Client.ListRunsPage(ctx, aiplex.ListRunsOpts{
		AgentID:           a.AgentID,
		HasUnknownEffects: a.HasUnknownEffects,
		HasObligations:    a.HasObligations,
		Limit:             a.Limit,
		Cursor:            a.Cursor,
	})
}

func runGetRun(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct{ RunID string }
	if err := decodeArgsNamed(args, map[string]*string{"run_id": &a.RunID}); err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.RunID) == "" {
		return nil, fmt.Errorf("run_id is required")
	}
	return s.Client.GetRun(ctx, a.RunID)
}

func runListTenants(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct{ Query string }
	if err := decodeArgsNamed(args, map[string]*string{"query": &a.Query}); err != nil {
		return nil, err
	}
	list, err := s.Client.ListTenants(ctx, a.Query)
	if err == nil {
		if list.Tenants == nil {
			list.Tenants = []aiplex.TenantView{}
		}
		return list, nil
	}
	if !aiplex.IsForbidden(err) || strings.TrimSpace(a.Query) != "" {
		return nil, err
	}
	cur, cerr := s.Client.CurrentTenant(ctx)
	if cerr != nil {
		return nil, cerr
	}
	return tenantListCallerScoped{
		Tenants:      []aiplex.TenantView{cur.Tenant},
		TenancyMode:  cur.TenancyMode,
		HomeTenant:   cur.HomeTenant,
		CallerScoped: true,
	}, nil
}

func runListToolConnections(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Limit < 0 || a.Limit > maxAccessPoint {
		return nil, fmt.Errorf("limit must be between 1 and %d", maxAccessPoint)
	}
	limit := a.Limit
	if limit == 0 {
		limit = defaultAccessPoints
	}
	page, err := s.Client.ListResourcesPage(ctx, aiplex.ToolConnections, aiplex.ResourcePageOptions{
		Limit:  limit,
		Cursor: a.Cursor,
	})
	if err != nil {
		return nil, err
	}
	recs := page.Records
	if recs == nil {
		recs = []resources.Record{}
	}
	return toolConnectionsPage{
		ToolConnections: recs,
		NextCursor:      page.NextCursor,
		Scanned:         page.Scanned,
	}, nil
}

func runListDelegations(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		AgentID string `json:"agent_id"`
		Limit   int    `json:"limit"`
		Cursor  string `json:"cursor"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Limit < 0 || a.Limit > maxDelegationsPage {
		return nil, fmt.Errorf("limit must be between 1 and %d", maxDelegationsPage)
	}
	return s.Client.ListDelegationsPage(ctx, aiplex.ListDelegationsOptions{
		AgentID: a.AgentID,
		Limit:   a.Limit,
		Cursor:  a.Cursor,
	})
}

func runListModelSurfaces(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Limit < 0 || a.Limit > maxAccessPoint {
		return nil, fmt.Errorf("limit must be between 1 and %d", maxAccessPoint)
	}
	limit := a.Limit
	if limit == 0 {
		limit = defaultAccessPoints
	}
	page, err := s.Client.ListResourcesPage(ctx, aiplex.ModelSurfaces, aiplex.ResourcePageOptions{
		Limit:  limit,
		Cursor: a.Cursor,
	})
	if err != nil {
		return nil, err
	}
	recs := page.Records
	if recs == nil {
		recs = []resources.Record{}
	}
	return modelSurfacesPage{
		ModelSurfaces: recs,
		NextCursor:    page.NextCursor,
		Scanned:       page.Scanned,
	}, nil
}

func runListPolicyDenials(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Limit < 0 || a.Limit > maxDenialsPage {
		return nil, fmt.Errorf("limit must be between 1 and %d", maxDenialsPage)
	}
	return s.Client.ListPolicyDenialsPage(ctx, aiplex.ListPolicyDenialsOptions{
		Limit:  a.Limit,
		Cursor: a.Cursor,
	})
}

var planeTools = []tool{
	{
		name:        "list_audit_events",
		title:       "List audit events",
		description: "List cursor-paginated tenant control-plane audit events (operator role required). Fails closed with 503 AUDIT_UNAVAILABLE when no audit store is available; pass cursor from next_cursor to continue.",
		schema: objectSchema(nil, map[string]any{
			"resource_kind": str("Filter by resource kind (e.g. access-point, budget, access-policy)."),
			"resource_id":   str("Filter by resource ID."),
			"action":        str("Filter by audit action."),
			"principal_id":  str("Filter by verified actor principal ID."),
			"query":         str("Substring search on audit metadata."),
			"status_code":   intProp(100, 599, "Filter by HTTP status code (100-599)."),
			"since":         str("Start of window: a duration like 24h or 7d, or an RFC 3339 time."),
			"until":         str("End of window (exclusive): a duration like 1h or an RFC 3339 time."),
			"limit":         intProp(1, audit.MaxLimit, fmt.Sprintf("Page size (default %d, at most %d).", audit.DefaultLimit, audit.MaxLimit)),
			"cursor":        str("next_cursor from a previous page."),
		}),
		run: runListAuditEvents,
	},
	{
		name:        "list_alert_webhooks",
		title:       "List alert webhooks",
		description: "List configured alert webhooks and their revisions for the caller's tenant (operator role required). Secret signing keys are referenced by name only, never returned as values.",
		schema:      objectSchema(nil, map[string]any{}),
		run:         runListAlertWebhooks,
	},
	{
		name:        "list_runs",
		title:       "List execution runs",
		description: "List execution runs in the caller's verified tenant with scan, truncation, and cursor metadata. Check truncated and next_cursor instead of reading an empty filtered page as zero runs; terminal outcomes and unknown effects stay unknown, never zero or assumed succeeded.",
		schema: objectSchema(nil, map[string]any{
			"agent_id":            str("Filter by agent ID."),
			"has_unknown_effects": boolProp("Only runs with recorded effect.unknown events."),
			"has_obligations":     boolProp("Only runs with recorded obligations."),
			"limit":               intProp(1, maxRunsPage, fmt.Sprintf("Page size (default 50, at most %d).", maxRunsPage)),
			"cursor":              str("next_cursor from a previous page."),
		}),
		run: runListRuns,
	},
	{
		name:        "get_run",
		title:       "Get execution run",
		description: "Return the projected summary for one execution run by ID in the caller's verified tenant. Unknown outcomes, effects, and charges stay unknown, never zero.",
		schema: objectSchema([]string{"run_id"}, map[string]any{
			"run_id": str("Execution run ID."),
		}),
		run: runGetRun,
	},
	{
		name:        "list_tenants",
		title:       "List tenants",
		description: "List registered tenants, counts, 24h usage posture, and tenancy mode (deployment admins), or the caller's own verified tenant when not a deployment admin. Fails closed with 503 if tenant directory or usage summaries cannot be verified; missing usage is unknown, never zero.",
		schema: objectSchema(nil, map[string]any{
			"query": str("Optional substring filter on tenant ID or display name (deployment admins only)."),
		}),
		run: runListTenants,
	},
	{
		name:        "list_tool_connections",
		title:       "List tool connections",
		description: "List saved MCP tool connections and their revisions in the caller's tenant, one cursor-paginated page at a time (operator role required). Credentials are secret references only, never values.",
		schema: objectSchema(nil, map[string]any{
			"limit":  intProp(1, maxAccessPoint, fmt.Sprintf("Page size (default %d, at most %d).", defaultAccessPoints, maxAccessPoint)),
			"cursor": str("next_cursor from a previous page."),
		}),
		run: runListToolConnections,
	},
	{
		name:        "list_delegations",
		title:       "List A2A delegations",
		description: "List cursor-paginated A2A delegation records, newest first. Delegation records are reported history (not managed execution proof); pass cursor from next_cursor to read older records.",
		schema: objectSchema(nil, map[string]any{
			"agent_id": str("Optional agent ID where the agent is caller or callee."),
			"limit":    intProp(1, maxDelegationsPage, fmt.Sprintf("Page size (default 50, at most %d).", maxDelegationsPage)),
			"cursor":   str("next_cursor from a previous page."),
		}),
		run: runListDelegations,
	},
	{
		name:        "list_model_surfaces",
		title:       "List model surfaces",
		description: "List saved LLM model surfaces and their revisions in the caller's tenant, one cursor-paginated page at a time (operator role required). Upstream credentials are secret references only, never values.",
		schema: objectSchema(nil, map[string]any{
			"limit":  intProp(1, maxAccessPoint, fmt.Sprintf("Page size (default %d, at most %d).", defaultAccessPoints, maxAccessPoint)),
			"cursor": str("next_cursor from a previous page."),
		}),
		run: runListModelSurfaces,
	},
	{
		name:        "list_policy_denials",
		title:       "List policy denials",
		description: "List cursor-paginated recorded policy denials, newest first. Pass cursor from next_cursor to continue through older denials.",
		schema: objectSchema(nil, map[string]any{
			"limit":  intProp(1, maxDenialsPage, fmt.Sprintf("Page size (default 50, at most %d).", maxDenialsPage)),
			"cursor": str("next_cursor from a previous page."),
		}),
		run: runListPolicyDenials,
	},
	{
		name:        "get_audit_checkpoint",
		title:       "Get audit chain checkpoint",
		description: "Return the Ed25519-signed SHA-256 audit hash-chain head checkpoint for the caller's verified tenant.",
		schema:      objectSchema(nil, map[string]any{}),
		run: func(ctx context.Context, s *Server, _ json.RawMessage) (any, error) {
			return s.Client.GetAuditCheckpoint(ctx)
		},
	},
	{
		name:        "list_approvals",
		title:       "List step-up approval requests",
		description: "List visible JIT step-up elevation requests in the caller's verified tenant. Unknown or omitted counts stay null/omitted.",
		schema: objectSchema(nil, map[string]any{
			"status":       strEnum("Filter by approval status.", "pending", "approved", "denied", "expired", "consumed", "revoked"),
			"principal_id": str("Filter by requesting principal ID."),
			"plane":        strEnum("Filter by asset plane.", "model", "tool", "skill", "agent", "memory"),
			"limit":        intProp(1, maxDenialsPage, "Maximum approval requests to return (1 to 1000)."),
		}),
		run: runListApprovals,
	},
	{
		name:        "list_memory_namespaces",
		title:       "List MemPlex memory namespaces",
		description: "List governed MemPlex memory namespaces visible to the caller in the verified tenant.",
		schema: objectSchema(nil, map[string]any{
			"owner_principal_id": str("Filter by owner principal ID."),
			"owner_group":        str("Filter by owner group."),
			"visibility":         strEnum("Filter by visibility tier.", visibilityEnumVals...),
			"q":                  str("Substring search across namespace ID, display name, and description."),
		}),
		run: runListMemoryNamespaces,
	},
	{
		name:        "list_workspace_attestations",
		title:       "List workspace snapshot attestations",
		description: "List workspace snapshot and sandbox posture attestations visible to the caller. Omitted file counts and boolean posture flags stay unknown (null), never zero or false.",
		schema: objectSchema(nil, map[string]any{
			"run_id":       str("Filter by execution run ID."),
			"request_id":   str("Filter by request correlation ID."),
			"actor_id":     str("Filter by actor ID."),
			"principal_id": str("Filter by principal ID."),
			"limit":        intProp(1, maxDenialsPage, "Maximum attestations to return (1 to 1000)."),
		}),
		run: runListWorkspaceAttestations,
	},
	{
		name:        "my_budgets",
		title:       "Get my budgets",
		description: "List effective direct budgets, current window headroom, and active top-ups for the caller's verified principal. Unknown or missing amounts stay null/omitted, never zero.",
		schema:      objectSchema(nil, map[string]any{}),
		run:         runMyBudgets,
	},
	{
		name:        "my_usage",
		title:       "Get my usage summary",
		description: "Return the caller's own usage aggregated by model, billing tier, workflow loop, and time window. Use bucket day or hour to inspect daily or hourly windows.",
		schema: objectSchema(nil, map[string]any{
			"since":         str(sinceDesc),
			"until":         str(untilDesc),
			"bucket":        strEnum("Time bucket.", "hour", "day"),
			"model_id":      str("Filter by model ID."),
			"model":         str("Alias for model_id."),
			"provider":      str("Filter by provider ID."),
			"billing_tier":  str("Filter by billing tier (for example free, standard, batch, priority)."),
			"workflow_loop": str("Filter by workflow loop (for example interactive, coding, review, ci)."),
			"source":        strEnum("Filter by usage source.", sourceEnumVals...),
			"merge_sources": boolProp("When true, merge managed and reported records instead of keeping sources separated."),
		}),
		run: runMyUsage,
	},
	{
		name:        "list_top_up_requests",
		title:       "List top-up requests",
		description: "List budget top-up requests visible to the caller in the verified tenant (operators see tenant requests; optional filters narrow by status, principal_id, or budget_id).",
		schema: objectSchema(nil, map[string]any{
			"status":       strEnum("Filter by top-up request status.", "pending", "approving", "approved", "rejected", "expired", "canceled"),
			"principal_id": str("Filter by requesting principal ID."),
			"budget_id":    str("Filter by budget ID."),
			"limit":        intProp(1, maxDenialsPage, "Maximum top-up requests to return (1 to 1000)."),
		}),
		run: runListTopUpRequests,
	},
}

func runListApprovals(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		Status      string `json:"status"`
		PrincipalID string `json:"principal_id"`
		Plane       string `json:"plane"`
		Limit       int    `json:"limit"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Limit < 0 || a.Limit > maxDenialsPage {
		return nil, fmt.Errorf("limit must be between 1 and %d", maxDenialsPage)
	}
	list, err := s.Client.ListApprovals(ctx, &aiplex.ApprovalListOptions{
		Status:      strings.TrimSpace(a.Status),
		PrincipalID: strings.TrimSpace(a.PrincipalID),
		Plane:       strings.TrimSpace(a.Plane),
		Limit:       a.Limit,
	})
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []aiplex.ApprovalRequest{}
	}
	return map[string]any{"approvals": list}, nil
}

func runListMemoryNamespaces(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		OwnerPrincipalID string `json:"owner_principal_id"`
		OwnerGroup       string `json:"owner_group"`
		Visibility       string `json:"visibility"`
		Q                string `json:"q"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	list, err := s.Client.ListMemoryNamespaces(ctx, &aiplex.ListMemoryNamespacesOptions{
		OwnerPrincipalID: strings.TrimSpace(a.OwnerPrincipalID),
		OwnerGroup:       strings.TrimSpace(a.OwnerGroup),
		Visibility:       strings.TrimSpace(a.Visibility),
		Query:            strings.TrimSpace(a.Q),
	})
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []aiplex.MemoryNamespace{}
	}
	return map[string]any{"namespaces": list}, nil
}

func runListWorkspaceAttestations(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		RunID       string `json:"run_id"`
		RequestID   string `json:"request_id"`
		ActorID     string `json:"actor_id"`
		PrincipalID string `json:"principal_id"`
		Limit       int    `json:"limit"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Limit < 0 || a.Limit > maxDenialsPage {
		return nil, fmt.Errorf("limit must be between 1 and %d", maxDenialsPage)
	}
	list, err := s.Client.ListAttestations(ctx, &aiplex.AttestationListOptions{
		RunID:       strings.TrimSpace(a.RunID),
		RequestID:   strings.TrimSpace(a.RequestID),
		ActorID:     strings.TrimSpace(a.ActorID),
		PrincipalID: strings.TrimSpace(a.PrincipalID),
		Limit:       a.Limit,
	})
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []aiplex.WorkspaceAttestation{}
	}
	return map[string]any{"attestations": list}, nil
}

func runMyBudgets(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var empty struct{}
	if err := decodeArgs(args, &empty); err != nil {
		return nil, err
	}
	return s.Client.GetMyBudgets(ctx)
}

func runMyUsage(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		Since        string `json:"since"`
		Until        string `json:"until"`
		Bucket       string `json:"bucket"`
		ModelID      string `json:"model_id"`
		Model        string `json:"model"`
		Provider     string `json:"provider"`
		BillingTier  string `json:"billing_tier"`
		WorkflowLoop string `json:"workflow_loop"`
		Source       string `json:"source"`
		MergeSources *bool  `json:"merge_sources"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	sinceTime, untilTime, err := parseOptionalWindow(a.Since, a.Until, time.Now())
	if err != nil {
		return nil, err
	}
	modelID := strings.TrimSpace(a.ModelID)
	if modelID == "" {
		modelID = strings.TrimSpace(a.Model)
	}
	return s.Client.GetMyUsage(ctx, &aiplex.MeUsageQuery{
		Since:        sinceTime,
		Until:        untilTime,
		Bucket:       strings.TrimSpace(a.Bucket),
		ModelID:      modelID,
		Provider:     strings.TrimSpace(a.Provider),
		BillingTier:  strings.TrimSpace(a.BillingTier),
		WorkflowLoop: strings.TrimSpace(a.WorkflowLoop),
		Source:       strings.TrimSpace(a.Source),
		MergeSources: a.MergeSources,
	})
}

func runListTopUpRequests(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		Status      string `json:"status"`
		PrincipalID string `json:"principal_id"`
		BudgetID    string `json:"budget_id"`
		Limit       int    `json:"limit"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Limit < 0 || a.Limit > maxDenialsPage {
		return nil, fmt.Errorf("limit must be between 1 and %d", maxDenialsPage)
	}
	return s.Client.ListTopUpRequests(ctx, &aiplex.TopUpRequestFilter{
		Status:      strings.TrimSpace(a.Status),
		PrincipalID: strings.TrimSpace(a.PrincipalID),
		BudgetID:    strings.TrimSpace(a.BudgetID),
		Limit:       a.Limit,
	})
}

func allTools() []tool {
	out := make([]tool, 0, len(tools)+len(planeTools)+len(adminTools))
	out = append(out, tools...)
	out = append(out, planeTools...)
	out = append(out, adminTools...)
	return out
}
