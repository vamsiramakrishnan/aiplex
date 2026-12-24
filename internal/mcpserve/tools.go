package mcpserve

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const (
	maxRecordsPage = 100
	defaultRecords = 20
	maxAccessPoint = 200
)

type tool struct {
	name, title, description string
	schema                   map[string]any
	run                      func(ctx context.Context, s *Server, args json.RawMessage) (any, error)
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func strEnum(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": desc}
}

func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func objectSchema(required []string, props map[string]any) map[string]any {
	m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

var (
	sinceDesc                = "Start of the window: a duration such as 24h or 7d, or an RFC 3339 time. Default 7d (omitted automatically when an exact request_id, client_request_id, or trace_id is given)."
	untilDesc                = "End of the window (exclusive): a duration such as 1h or an RFC 3339 time."
	clientEnumVals           = []string{"generic", "claude-code", "codex", "gemini-cli", "antigravity", "antigravity-acp", "branchyard"}
	planeEnumVals            = []string{"llmplex", "mcplex", "a2aplex", "skillsplex", "memplex"}
	marketplacePlaneEnumVals = []string{marketplace.PlaneSkill, marketplace.PlaneTool, marketplace.PlaneAgent, marketplace.PlaneModel, marketplace.PlaneMemory}
	statusEnumVals           = []string{"ok", "error", "denied", "unknown"}
	bucketEnumVals           = []string{"hour", "day"}
	sourceEnumVals           = []string{"managed", "reported", "egress_callout"}
	costEnumVals             = []string{"settled", "estimated", "reported", "cached", "unknown"}
	boundEnumVals            = []string{"lower_bound", "ambiguous", "partial", "none"}
	visibilityEnumVals       = []string{"private", "shared", "tenant"}
	trustTierEnumVals        = []string{"unverified", "emerging", "trusted", "verified"}
)

var tools = []tool{
	{
		name: "whoami", title: "Who am I",
		description: "Show the identity AIPlex sees for this session: principal, delegated actor, OAuth client, tenant, email, provider, groups, roles and scopes.",
		schema:      objectSchema(nil, map[string]any{}),
		run: func(ctx context.Context, s *Server, _ json.RawMessage) (any, error) {
			id, err := s.Client.GetIdentity(ctx)
			if err != nil {
				return nil, err
			}
			return id, nil
		},
	},
	{
		name: "list_access_points", title: "List access points",
		description: "List the access points visible to the caller, one page at a time (operator summary when permitted, or caller-scoped endpoints for non-operators). Pass cursor from next_cursor to continue.",
		schema: objectSchema(nil, map[string]any{
			"limit":  intProp(1, maxAccessPoint, fmt.Sprintf("Page size (default %d, at most %d).", defaultAccessPoints, maxAccessPoint)),
			"cursor": str("next_cursor from a previous page."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				Limit  int    `json:"limit"`
				Cursor string `json:"cursor"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			return listAccessPoints(ctx, s, a.Limit, a.Cursor)
		},
	},
	{
		name: "get_connect_config", title: "Get client configuration",
		description: "Return what `aiplex connect` prints for an access point and client profile: base URLs, MCP URL, authentication steps, snippets and notes. No token is included.",
		schema: objectSchema([]string{"access_point"}, map[string]any{
			"access_point": str("Access point ID."),
			"client":       strEnum("Client profile or generic (default).", clientEnumVals...),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct{ AccessPoint, Client string }
			if err := decodeArgsNamed(args, map[string]*string{"access_point": &a.AccessPoint, "client": &a.Client}); err != nil {
				return nil, err
			}
			if a.AccessPoint == "" {
				return nil, fmt.Errorf("access_point is required")
			}
			return s.Client.ConnectAccessPoint(ctx, a.AccessPoint, a.Client)
		},
	},
	{
		name: "list_models", title: "List models of an access point",
		description: "List the models an access point offers, with the wire protocols each speaks and the access point's base URLs.",
		schema:      objectSchema([]string{"access_point"}, map[string]any{"access_point": str("Access point ID.")}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct{ AccessPoint string }
			if err := decodeArgsNamed(args, map[string]*string{"access_point": &a.AccessPoint}); err != nil {
				return nil, err
			}
			if a.AccessPoint == "" {
				return nil, fmt.Errorf("access_point is required")
			}
			c, err := s.Client.ConnectAccessPoint(ctx, a.AccessPoint, "")
			if err != nil {
				return nil, err
			}
			return map[string]any{"access_point": c.AccessPointID, "models": c.Models, "base_urls": c.BaseURLs, "endpoints": c.Endpoints}, nil
		},
	},
	{
		name: "budget_status", title: "Inspect budget status",
		description: "Show spend, reserved balance, remaining allowance, window and thresholds for one tenant budget (available to direct members and operators). Admins can ask for its top spenders.",
		schema: objectSchema([]string{"budget_id"}, map[string]any{
			"budget_id":            str("Budget ID."),
			"scope_key":            str("Optional partition scope key (for example principal:<id> or actor:<id>; operators only)."),
			"include_top_spenders": boolProp("Add the principals with the most usage in the window (admin role). Summed from the usage ledger, so slow for budgets with many calls."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				BudgetID           string `json:"budget_id"`
				ScopeKey           string `json:"scope_key"`
				IncludeTopSpenders bool   `json:"include_top_spenders"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			if a.BudgetID == "" {
				return nil, fmt.Errorf("budget_id is required")
			}
			return s.Client.GetBudgetStatusWithOptions(ctx, a.BudgetID, aiplex.BudgetStatusOptions{ScopeKey: a.ScopeKey, IncludeTopSpenders: a.IncludeTopSpenders})
		},
	},
	{
		name: "list_budgets", title: "List budgets",
		description: "List tenant budgets (operators). Non-operator budget members should call budget_status with their budget_id.",
		schema:      objectSchema(nil, map[string]any{}),
		run: func(ctx context.Context, s *Server, _ json.RawMessage) (any, error) {
			budgets, err := s.Client.ListResources(ctx, aiplex.Budgets)
			if err != nil {
				if aiplex.IsForbidden(err) {
					return nil, fmt.Errorf("listing all tenant budgets requires an operator role; budget members can inspect their own budget by calling budget_status with the budget_id (from usage_records budget_ids or your operator)")
				}
				return nil, err
			}
			return map[string]any{"budgets": budgets}, nil
		},
	},
	{
		name: "get_usage_record", title: "Get one usage record",
		description: "Return full detail for one usage ledger record by ID, including budget_ids, routing attempts, request hooks, tool_policy_rule, tags, and feedback.",
		schema: objectSchema([]string{"record_id"}, map[string]any{
			"record_id": str("Usage record ID (e.g. ul_...)."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct{ RecordID string }
			if err := decodeArgsNamed(args, map[string]*string{"record_id": &a.RecordID}); err != nil {
				return nil, err
			}
			if a.RecordID == "" {
				return nil, fmt.Errorf("record_id is required")
			}
			return s.Client.GetUsageRecordDetail(ctx, a.RecordID)
		},
	},
	{
		name: "get_usage_config", title: "Get usage configuration",
		description: "Show deployment usage settings visible to callers, including tag_keys_allowed (such as by_dag, by_branch, by_turn, by_harness, sj_run), feedback settings, and trace viewer template.",
		schema:      objectSchema(nil, map[string]any{}),
		run: func(ctx context.Context, s *Server, _ json.RawMessage) (any, error) {
			return s.Client.GetUsageConfig(ctx)
		},
	},
	{
		name: "usage_summary", title: "Summarize my usage",
		description: "Totals of requests, tokens, cache_hit_ratio, uncached_input_tokens, and cost for the caller's own usage, optionally grouped (including skill, resource_digest, tag:by_dag, tag:by_branch, budget). Unknown counts, costs, cache_hit_ratio, and uncached_input_tokens are omitted/unknown, never zero; window defaults to since=7d.",
		schema: objectSchema(nil, map[string]any{
			"since":           str(sinceDesc),
			"until":           str(untilDesc),
			"group_by":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Dimensions: model, provider, tool, skill, resource_id, operation, resource_digest, access-point, status, error-class, policy_id, policy_rule, caller-kind, source, bound, budget, plane, harness, hook_decision, or tag:<key> (e.g. tag:by_dag, tag:by_branch)."},
			"bucket":          strEnum("Time bucket.", bucketEnumVals...),
			"model_id":        str("Only this model ID."),
			"model":           str("Alias for model_id."),
			"skill":           str("Only records for this skill ID or name."),
			"resource_id":     str("Only records for this resource ID."),
			"operation":       str("Only records for this operation (e.g. skills/bundle, tools/call, invoke)."),
			"resource_digest": str("Only records for this canonical sha256:... resource digest."),
			"access_point_id": str("Only this access point ID."),
			"access_point":    str("Alias for access_point_id."),
			"status":          strEnum("Only this status.", statusEnumVals...),
			"source":          strEnum("Only this record source.", sourceEnumVals...),
			"error_class":     str("Only this error class."),
			"policy_id":       str("Only records decided or audited by this access policy ID."),
			"policy_rule":     str("Only records decided by this access policy rule ID."),
			"harness":         str("Only reported records from this harness."),
			"tags":            map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Match records carrying all given tag key/value pairs (e.g. {\"by_dag\": \"dag-1\", \"by_branch\": \"main\"})."},
			"budget_id":       str("Only records that drew from this budget ID."),
			"plane":           strEnum("Only this plane.", planeEnumVals...),
			"merge_sources":   boolProp("Combine managed and reported records into one group instead of splitting by source."),
			"feedback":        boolProp("Include feedback counts and average_score per group."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				Since          string            `json:"since"`
				Until          string            `json:"until"`
				GroupBy        []string          `json:"group_by"`
				Bucket         string            `json:"bucket"`
				ModelID        string            `json:"model_id"`
				Model          string            `json:"model"`
				Skill          string            `json:"skill"`
				ResourceID     string            `json:"resource_id"`
				Operation      string            `json:"operation"`
				ResourceDigest string            `json:"resource_digest"`
				AccessPointID  string            `json:"access_point_id"`
				AccessPoint    string            `json:"access_point"`
				Status         string            `json:"status"`
				Source         string            `json:"source"`
				ErrorClass     string            `json:"error_class"`
				PolicyID       string            `json:"policy_id"`
				PolicyRule     string            `json:"policy_rule"`
				Harness        string            `json:"harness"`
				Tags           map[string]string `json:"tags"`
				BudgetID       string            `json:"budget_id"`
				Plane          string            `json:"plane"`
				MergeSources   bool              `json:"merge_sources"`
				Feedback       bool              `json:"feedback"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			if a.ModelID != "" && a.Model != "" && a.ModelID != a.Model {
				return nil, fmt.Errorf("specify model_id or model, not conflicting values")
			}
			if a.AccessPointID != "" && a.AccessPoint != "" && a.AccessPointID != a.AccessPoint {
				return nil, fmt.Errorf("specify access_point_id or access_point, not conflicting values")
			}
			modelID := a.ModelID
			if modelID == "" {
				modelID = a.Model
			}
			apID := a.AccessPointID
			if apID == "" {
				apID = a.AccessPoint
			}
			f, err := s.ownFilter(ctx, a.Since, a.Until, false)
			if err != nil {
				return nil, err
			}
			f.ModelID, f.AccessPointID, f.Status, f.Source = modelID, apID, a.Status, a.Source
			f.SkillName, f.ResourceID, f.Operation, f.ResourceDigest = a.Skill, a.ResourceID, a.Operation, a.ResourceDigest
			f.ErrorClass, f.PolicyID, f.PolicyRule, f.Harness = a.ErrorClass, a.PolicyID, a.PolicyRule, a.Harness
			f.Tags, f.BudgetID, f.Plane = a.Tags, a.BudgetID, a.Plane
			return s.Client.SummarizeUsage(ctx, aiplex.UsageSummaryQuery{
				UsageFilter:  f,
				GroupBy:      a.GroupBy,
				Bucket:       a.Bucket,
				MergeSources: a.MergeSources,
				Feedback:     a.Feedback,
			})
		},
	},
	{
		name: "usage_records", title: "List my usage records",
		description: "List the caller's own usage ledger records, newest first, one bounded page at a time. Useful for finding why a request failed or was denied (filter by status denied or error and read error_class, or look up by exact request_id/parent_request_id/client_request_id/trace_id without a since window). A page can be empty and still carry next_cursor: that means nothing matched in the range scanned so far, not that there are no results. Keep calling with cursor set to next_cursor until next_cursor is absent.",
		schema: objectSchema(nil, map[string]any{
			"since":             str(sinceDesc),
			"until":             str(untilDesc),
			"limit":             map[string]any{"type": "integer", "minimum": 1, "maximum": maxRecordsPage, "description": fmt.Sprintf("Page size (default %d, at most %d).", defaultRecords, maxRecordsPage)},
			"cursor":            str("next_cursor from a previous page."),
			"access_point":      str("Only this access point ID."),
			"access_point_id":   str("Alias for access_point."),
			"model":             str("Only this model ID."),
			"model_id":          str("Alias for model."),
			"skill":             str("Only records for this skill ID or name."),
			"resource_id":       str("Only records for this resource ID."),
			"operation":         str("Only records for this operation."),
			"resource_digest":   str("Only records for this canonical sha256:... resource digest."),
			"status":            strEnum("Only this status.", statusEnumVals...),
			"error_class":       str("Only this error class."),
			"policy_id":         str("Only records decided or audited by this access policy ID."),
			"policy_rule":       str("Only records decided by this access policy rule ID."),
			"source":            strEnum("Only this record source.", sourceEnumVals...),
			"harness":           str("Only reported records from this harness."),
			"cost_basis":        strEnum("Only records with this cost basis.", costEnumVals...),
			"usage_bound":       strEnum("Only records with this usage bound.", boundEnumVals...),
			"batch":             boolProp("Select batch (true) or non-batch (false) records."),
			"hook_decision":     str("Only records with this request-hook decision (allow, deny, transform, error, skipped, none)."),
			"tags":              map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Match records carrying all given tag key/value pairs (e.g. {\"by_dag\": \"dag-1\", \"by_branch\": \"main\"})."},
			"trace_id":          str("Only records with this W3C trace ID."),
			"request_id":        str("Only records with this AIPlex request ID (X-Aiplex-Request-Id)."),
			"parent_request_id": str("Only child records correlated to this parent request ID."),
			"client_request_id": str("Only records with this caller request ID (X-Client-Request-Id)."),
			"budget_id":         str("Only records that drew from this budget ID."),
			"plane":             strEnum("Only this plane.", planeEnumVals...),
			"tool_name":         str("Only records for this MCP tool name."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				Since           string            `json:"since"`
				Until           string            `json:"until"`
				Limit           int               `json:"limit"`
				Cursor          string            `json:"cursor"`
				AccessPoint     string            `json:"access_point"`
				AccessPointID   string            `json:"access_point_id"`
				Model           string            `json:"model"`
				ModelID         string            `json:"model_id"`
				Skill           string            `json:"skill"`
				ResourceID      string            `json:"resource_id"`
				Operation       string            `json:"operation"`
				ResourceDigest  string            `json:"resource_digest"`
				Status          string            `json:"status"`
				ErrorClass      string            `json:"error_class"`
				PolicyID        string            `json:"policy_id"`
				PolicyRule      string            `json:"policy_rule"`
				Source          string            `json:"source"`
				Harness         string            `json:"harness"`
				CostBasis       string            `json:"cost_basis"`
				UsageBound      string            `json:"usage_bound"`
				Batch           *bool             `json:"batch"`
				HookDecision    string            `json:"hook_decision"`
				Tags            map[string]string `json:"tags"`
				TraceID         string            `json:"trace_id"`
				RequestID       string            `json:"request_id"`
				ParentRequestID string            `json:"parent_request_id"`
				ClientRequestID string            `json:"client_request_id"`
				BudgetID        string            `json:"budget_id"`
				Plane           string            `json:"plane"`
				ToolName        string            `json:"tool_name"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			if a.Limit < 0 || a.Limit > maxRecordsPage {
				return nil, fmt.Errorf("limit must be between 1 and %d", maxRecordsPage)
			}
			if a.Limit == 0 {
				a.Limit = defaultRecords
			}
			if a.ModelID != "" && a.Model != "" && a.ModelID != a.Model {
				return nil, fmt.Errorf("specify model or model_id, not conflicting values")
			}
			if a.AccessPointID != "" && a.AccessPoint != "" && a.AccessPointID != a.AccessPoint {
				return nil, fmt.Errorf("specify access_point or access_point_id, not conflicting values")
			}
			modelID := a.Model
			if modelID == "" {
				modelID = a.ModelID
			}
			apID := a.AccessPoint
			if apID == "" {
				apID = a.AccessPointID
			}
			hasExactID := a.RequestID != "" || a.ParentRequestID != "" || a.ClientRequestID != "" || a.TraceID != ""
			f, err := s.ownFilter(ctx, a.Since, a.Until, hasExactID)
			if err != nil {
				return nil, err
			}
			f.AccessPointID, f.ModelID, f.Status, f.ErrorClass = apID, modelID, a.Status, a.ErrorClass
			f.PolicyID, f.PolicyRule = a.PolicyID, a.PolicyRule
			f.SkillName, f.ResourceID, f.Operation, f.ResourceDigest = a.Skill, a.ResourceID, a.Operation, a.ResourceDigest
			f.Source, f.Harness, f.CostBasis, f.UsageBound = a.Source, a.Harness, a.CostBasis, a.UsageBound
			f.Batch, f.HookDecision = a.Batch, a.HookDecision
			f.Tags, f.TraceID, f.RequestID, f.ParentRequestID, f.ClientRequestID = a.Tags, a.TraceID, a.RequestID, a.ParentRequestID, a.ClientRequestID
			f.BudgetID, f.Plane, f.ToolName = a.BudgetID, a.Plane, a.ToolName
			return s.Client.QueryUsageRecords(ctx, aiplex.UsageRecordsQuery{UsageFilter: f, Limit: a.Limit, Cursor: a.Cursor})
		},
	},
	{
		name: "list_shared_skills", title: "List shared skills",
		description: "List shared skills visible to the caller with their versions, ownership, visibility, and digest-pinned earned trust summaries.",
		schema: objectSchema(nil, map[string]any{
			"access_point":   str("Optional access point ID to apply access-point trust and CEL rules."),
			"owner":          str("Filter by owner principal ID."),
			"owner_group":    str("Filter by owner workforce group."),
			"visibility":     strEnum("Filter by visibility.", visibilityEnumVals...),
			"min_trust_tier": strEnum("Only skills meeting at least this trust tier.", trustTierEnumVals...),
			"query":          str("Substring search on ID, name, or description."),
			"tags":           map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Match skill metadata tags."},
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				AccessPoint  string            `json:"access_point"`
				Owner        string            `json:"owner"`
				OwnerGroup   string            `json:"owner_group"`
				Visibility   string            `json:"visibility"`
				MinTrustTier string            `json:"min_trust_tier"`
				Query        string            `json:"query"`
				Tags         map[string]string `json:"tags"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			skills, err := s.Client.ListSharedSkills(ctx, aiplex.ListSharedSkillsOptions{
				AccessPoint:  a.AccessPoint,
				Owner:        a.Owner,
				OwnerGroup:   a.OwnerGroup,
				Visibility:   a.Visibility,
				MinTrustTier: a.MinTrustTier,
				Query:        a.Query,
				Tags:         a.Tags,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"shared_skills": skills}, nil
		},
	},
	{
		name: "get_skill_trust", title: "Inspect skill trust",
		description: "Return the earned trust summary (tier, attestation, quarantine, deduplicated uses, distinct non-owner principals, Wilson 95% lower bound, feedback) for a shared skill version or digest. Unknown ratios on zero attempts are omitted, never zero.",
		schema: objectSchema([]string{"skill_id"}, map[string]any{
			"skill_id":     str("Shared skill ID."),
			"access_point": str("Optional access point ID."),
			"version":      str("Optional immutable version label (defaults to latest)."),
			"digest":       str("Optional canonical sha256:... digest."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct{ SkillID, AccessPoint, Version, Digest string }
			if err := decodeArgsNamed(args, map[string]*string{
				"skill_id":     &a.SkillID,
				"access_point": &a.AccessPoint,
				"version":      &a.Version,
				"digest":       &a.Digest,
			}); err != nil {
				return nil, err
			}
			if strings.TrimSpace(a.SkillID) == "" {
				return nil, fmt.Errorf("skill_id is required")
			}
			return s.Client.GetSharedSkillTrust(ctx, a.SkillID, aiplex.TrustTargetQuery{
				AccessPoint: a.AccessPoint,
				Version:     a.Version,
				Digest:      a.Digest,
			})
		},
	},
	{
		name: "list_shared_agents", title: "List shared agents",
		description: "List shared agents visible to the caller with their versions, ownership, visibility, and digest-pinned earned trust summaries.",
		schema: objectSchema(nil, map[string]any{
			"access_point":   str("Optional access point ID to apply access-point trust and CEL rules."),
			"owner":          str("Filter by owner principal ID."),
			"owner_group":    str("Filter by owner workforce group."),
			"visibility":     strEnum("Filter by visibility.", visibilityEnumVals...),
			"min_trust_tier": strEnum("Only agents meeting at least this trust tier.", trustTierEnumVals...),
			"query":          str("Substring search on ID, name, or description."),
			"tags":           map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Match agent metadata tags."},
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				AccessPoint  string            `json:"access_point"`
				Owner        string            `json:"owner"`
				OwnerGroup   string            `json:"owner_group"`
				Visibility   string            `json:"visibility"`
				MinTrustTier string            `json:"min_trust_tier"`
				Query        string            `json:"query"`
				Tags         map[string]string `json:"tags"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			agents, err := s.Client.ListSharedAgents(ctx, aiplex.ListSharedAgentsOptions{
				AccessPoint:  a.AccessPoint,
				Owner:        a.Owner,
				OwnerGroup:   a.OwnerGroup,
				Visibility:   a.Visibility,
				MinTrustTier: a.MinTrustTier,
				Query:        a.Query,
				Tags:         a.Tags,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"shared_agents": agents}, nil
		},
	},
	{
		name: "get_agent_trust", title: "Inspect agent trust",
		description: "Return the earned trust summary (tier, attestation, quarantine, deduplicated uses, distinct non-owner principals, Wilson 95% lower bound, feedback) for a shared agent or access-point agent. Unknown ratios on zero attempts are omitted, never zero.",
		schema: objectSchema([]string{"agent_id"}, map[string]any{
			"agent_id":     str("Shared agent or access-point agent ID."),
			"access_point": str("Optional access point ID."),
			"version":      str("Optional immutable version label (defaults to latest)."),
			"digest":       str("Optional canonical sha256:... digest."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct{ AgentID, AccessPoint, Version, Digest string }
			if err := decodeArgsNamed(args, map[string]*string{
				"agent_id":     &a.AgentID,
				"access_point": &a.AccessPoint,
				"version":      &a.Version,
				"digest":       &a.Digest,
			}); err != nil {
				return nil, err
			}
			if strings.TrimSpace(a.AgentID) == "" {
				return nil, fmt.Errorf("agent_id is required")
			}
			return s.Client.GetSharedAgentTrust(ctx, a.AgentID, aiplex.TrustTargetQuery{
				AccessPoint: a.AccessPoint,
				Version:     a.Version,
				Digest:      a.Digest,
			})
		},
	},
	{
		name: "list_access_policies", title: "List access policies",
		description: "List the tenant's saved access policies (models, tools, skills, agents, and memory namespaces) with scopes, enforcement modes, rules, and revisions. Operator role required on the API.",
		schema:      objectSchema(nil, map[string]any{}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var empty struct{}
			if err := decodeArgs(args, &empty); err != nil {
				return nil, err
			}
			policies, err := s.Client.ListPolicies(ctx)
			if err != nil {
				return nil, err
			}
			if policies == nil {
				policies = []aiplex.AccessPolicyResource{}
			}
			return map[string]any{"policies": policies}, nil
		},
	},
	{
		name: "explain_access_policy", title: "Explain access policy decision",
		description: "Dry-run the full hierarchical access-policy stack against synthetic caller, group, model/tool/skill/agent/memory, and access-point facts without mutating state or ledger records. Operator role required on the API.",
		schema: objectSchema(nil, map[string]any{
			"plane":            strEnum("Target plane (default model).", "model", "tool", "skill", "agent", "memory"),
			"access_point":     str("Access point ID."),
			"model":            str("Canonical model ID."),
			"alias":            str("Access-point model alias (defaults to model if omitted)."),
			"native_model":     str("Upstream surface native model name."),
			"provider":         str("Provider ID."),
			"protocol":         str("Wire protocol."),
			"surface_id":       str("Model surface ID."),
			"connection_id":    str("MCP tool connection ID (tool plane)."),
			"tool_name":        str("MCP tool name (tool plane)."),
			"skill_id":         str("Shared skill ID (skill plane)."),
			"agent_id":         str("Agent ID (agent plane)."),
			"memory_namespace": str("Memory namespace ID (memory plane)."),
			"memory_key":       str("Memory entry key (memory plane)."),
			"memory_action":    str("Memory operation, such as memory.get, memory.put, memory.list, memory.search, or memory.delete (memory plane)."),
			"principal":        str("Caller principal ID."),
			"caller_kind":      strEnum("Caller kind (default user).", "user", "agent", "client"),
			"groups":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Verified caller group IDs."},
			"group_source":     str("Optional group source ID qualifying groups."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				Plane           string   `json:"plane"`
				AccessPoint     string   `json:"access_point"`
				Model           string   `json:"model"`
				Alias           string   `json:"alias"`
				NativeModel     string   `json:"native_model"`
				Provider        string   `json:"provider"`
				Protocol        string   `json:"protocol"`
				SurfaceID       string   `json:"surface_id"`
				ConnectionID    string   `json:"connection_id"`
				ToolName        string   `json:"tool_name"`
				SkillID         string   `json:"skill_id"`
				AgentID         string   `json:"agent_id"`
				MemoryNamespace string   `json:"memory_namespace"`
				MemoryKey       string   `json:"memory_key"`
				MemoryAction    string   `json:"memory_action"`
				Principal       string   `json:"principal"`
				CallerKind      string   `json:"caller_kind"`
				Groups          []string `json:"groups"`
				GroupSource     string   `json:"group_source"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			plane := a.Plane
			if plane == "" {
				plane = accesspolicy.PlaneModel
			}
			callerKind := a.CallerKind
			if callerKind == "" {
				callerKind = "user"
			}
			alias := a.Alias
			if alias == "" {
				alias = a.Model
			}
			caller := accesspolicy.Caller{
				Principal: a.Principal,
				Subject:   a.Principal,
				Kind:      callerKind,
			}
			if len(a.Groups) > 0 {
				caller.GroupsKnown = true
				caller.Groups = append([]string(nil), a.Groups...)
				refs := make([]accesspolicy.GroupRef, 0, len(a.Groups))
				for _, gid := range a.Groups {
					refs = append(refs, accesspolicy.GroupRef{Source: a.GroupSource, ID: gid})
				}
				caller.GroupRefs = refs
			}
			return s.Client.ExplainPolicy(ctx, aiplex.AccessPolicyExplainRequest{
				Input: accesspolicy.EvalInput{
					Plane:       plane,
					Now:         time.Now().UTC(),
					Caller:      caller,
					AccessPoint: accesspolicy.AccessPoint{ID: a.AccessPoint},
					Model: accesspolicy.ModelFacts{
						ID:          a.Model,
						Alias:       alias,
						NativeModel: a.NativeModel,
						Provider:    a.Provider,
						Protocol:    a.Protocol,
						SurfaceID:   a.SurfaceID,
					},
					Surface: accesspolicy.SurfaceFacts{
						ID:       a.SurfaceID,
						Provider: a.Provider,
						Protocol: a.Protocol,
					},
					Tool: accesspolicy.ToolFacts{
						ConnectionID: a.ConnectionID,
						Name:         a.ToolName,
					},
					Skill: accesspolicy.SkillFacts{
						ID:   a.SkillID,
						Name: a.SkillID,
					},
					Agent: accesspolicy.AgentFacts{
						ID:       a.AgentID,
						Name:     a.AgentID,
						Protocol: a.Protocol,
					},
					Memory: accesspolicy.MemoryFacts{
						Namespace: a.MemoryNamespace,
						Key:       a.MemoryKey,
						Operation: a.MemoryAction,
					},
				},
			})
		},
	},
	{
		name:        "search_marketplace",
		title:       "Search marketplace",
		description: "Search the tenant-scoped marketplace catalog across shared skills, tool connections, agents, model surfaces, and memory namespaces (sanitized, sharing-authorized, and policy-filtered). Unknown trust scores, sample counts, and distinct groups are omitted, never zero.",
		schema: objectSchema(nil, map[string]any{
			"plane":              strEnum("Filter by asset plane (skill, tool, agent, model, or memory).", marketplacePlaneEnumVals...),
			"query":              str("Substring search across ID, name, description, and capabilities."),
			"tag":                str("Filter by metadata tag (key=value, key:value, or tag key)."),
			"min_trust_tier":     strEnum("Only assets meeting at least this trust tier.", trustTierEnumVals...),
			"visibility":         strEnum("Filter by visibility.", visibilityEnumVals...),
			"include_unadmitted": boolProp("Include quarantined or policy-unadmitted assets (operators only)."),
			"limit":              intProp(1, marketplace.MaxLimit, fmt.Sprintf("Page size (default %d, at most %d).", marketplace.DefaultLimit, marketplace.MaxLimit)),
			"offset":             map[string]any{"type": "integer", "minimum": 0, "description": "Zero-based pagination offset."},
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				Plane             string `json:"plane"`
				Query             string `json:"query"`
				Tag               string `json:"tag"`
				MinTrustTier      string `json:"min_trust_tier"`
				Visibility        string `json:"visibility"`
				IncludeUnadmitted bool   `json:"include_unadmitted"`
				Limit             int    `json:"limit"`
				Offset            int    `json:"offset"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			plane := strings.TrimSpace(a.Plane)
			if plane != "" && !marketplace.ValidPlane(plane) {
				return nil, fmt.Errorf("plane must be skill, tool, agent, model, or memory")
			}
			minTier := strings.TrimSpace(a.MinTrustTier)
			if minTier != "" {
				if r, ok := trust.TierRank(minTier); !ok || r < 0 {
					return nil, fmt.Errorf("min_trust_tier must be unverified, emerging, trusted, or verified")
				}
			}
			vis := strings.TrimSpace(a.Visibility)
			if vis != "" && !sharing.ValidVisibility(sharing.Visibility(vis)) {
				return nil, fmt.Errorf("visibility must be private, shared, or tenant")
			}
			if a.Limit < 0 || a.Limit > marketplace.MaxLimit {
				return nil, fmt.Errorf("limit must be between 1 and %d", marketplace.MaxLimit)
			}
			if a.Offset < 0 {
				return nil, fmt.Errorf("offset must be 0 or more")
			}
			return s.Client.ListMarketplace(ctx, &aiplex.MarketplaceListOptions{
				Plane:             plane,
				Query:             a.Query,
				Tag:               a.Tag,
				MinTrustTier:      minTier,
				Visibility:        vis,
				IncludeUnadmitted: a.IncludeUnadmitted,
				Limit:             a.Limit,
				Offset:            a.Offset,
			})
		},
	},
	{
		name:        "marketplace_analytics",
		title:       "Inspect marketplace analytics",
		description: "Return authoritative managed usage, success rate, p50/p95 latency, cost, and version deltas for marketplace skills, tools, agents, model surfaces, and memory namespaces. Unknown rates, latencies, and partial or mixed-currency costs are omitted, never zero; optional reported_count is strictly advisory.",
		schema: objectSchema(nil, map[string]any{
			"plane":            strEnum("Filter by asset plane (skill, tool, agent, model, or memory).", marketplacePlaneEnumVals...),
			"resource_id":      str("Filter to a specific skill, tool connection, agent, model surface, or memory namespace ID."),
			"since":            str("Start of the window: a duration such as 24h or 7d, or an RFC 3339 time."),
			"until":            str("End of the window (exclusive): a duration such as 1h or an RFC 3339 time."),
			"include_reported": boolProp("Include separate advisory reported_count alongside authoritative managed metrics."),
			"limit":            intProp(1, marketplace.MaxLimit, fmt.Sprintf("Max rows (default %d, at most %d).", marketplace.DefaultLimit, marketplace.MaxLimit)),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				Plane           string `json:"plane"`
				ResourceID      string `json:"resource_id"`
				Since           string `json:"since"`
				Until           string `json:"until"`
				IncludeReported bool   `json:"include_reported"`
				Limit           int    `json:"limit"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			plane := strings.TrimSpace(a.Plane)
			if plane != "" && !marketplace.ValidPlane(plane) {
				return nil, fmt.Errorf("plane must be skill, tool, agent, model, or memory")
			}
			if a.Limit < 0 || a.Limit > marketplace.MaxLimit {
				return nil, fmt.Errorf("limit must be between 1 and %d", marketplace.MaxLimit)
			}
			sinceTime, untilTime, err := parseOptionalWindow(a.Since, a.Until, time.Now())
			if err != nil {
				return nil, err
			}
			return s.Client.GetMarketplaceAnalytics(ctx, &aiplex.MarketplaceAnalyticsOptions{
				Plane:           plane,
				ResourceID:      a.ResourceID,
				Since:           sinceTime,
				Until:           untilTime,
				IncludeReported: a.IncludeReported,
				Limit:           a.Limit,
			})
		},
	},
}

// ownFilter scopes a usage query to the caller's own principal and window.
// When allowOmitSince is true (exact ID lookup) and since is empty, Since is
// left zero so older matching records are still found.
func (s *Server) ownFilter(ctx context.Context, since, until string, allowOmitSince bool) (aiplex.UsageFilter, error) {
	now := time.Now()
	var start, end time.Time
	var err error
	if strings.TrimSpace(since) != "" || !allowOmitSince {
		start, err = parseSince(since, now)
		if err != nil {
			return aiplex.UsageFilter{}, err
		}
	}
	if strings.TrimSpace(until) != "" {
		end, err = parseSince(until, now)
		if err != nil {
			return aiplex.UsageFilter{}, fmt.Errorf("until %q is not a duration like 1h or an RFC 3339 time", until)
		}
		if !start.IsZero() && !end.After(start) {
			return aiplex.UsageFilter{}, fmt.Errorf("until must be after since")
		}
	}
	id, err := s.Client.GetIdentity(ctx)
	if err != nil {
		return aiplex.UsageFilter{}, err
	}
	if id.Identity.PrincipalID == "" {
		return aiplex.UsageFilter{}, fmt.Errorf("the API did not return a principal ID for this caller, so usage cannot be limited to it")
	}
	return aiplex.UsageFilter{PrincipalID: id.Identity.PrincipalID, Since: start, Until: end}, nil
}

// parseSince accepts a Go duration, an Nd day count, or an RFC 3339 time.
func parseSince(v string, now time.Time) (time.Time, error) {
	return usageledger.ParseSince(v, now, usageledger.ParseSinceOptions{
		DefaultRaw:    "7d",
		RFC3339Layout: time.RFC3339,
	})
}

func decodeArgs(raw json.RawMessage, into any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("invalid arguments: %v", err)
	}
	return nil
}

// decodeArgsNamed fills string fields by JSON name and rejects other keys.
func decodeArgsNamed(raw json.RawMessage, fields map[string]*string) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("invalid arguments: %v", err)
	}
	for k, v := range m {
		dst, ok := fields[k]
		if !ok {
			return fmt.Errorf("invalid arguments: unknown field %q", k)
		}
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("invalid arguments: %q must be a string", k)
		}
		*dst = s
	}
	return nil
}
