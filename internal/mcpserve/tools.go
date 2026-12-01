package mcpserve

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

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
	sinceDesc      = "Start of the window: a duration such as 24h or 7d, or an RFC 3339 time. Default 7d (omitted automatically when an exact request_id, client_request_id, or trace_id is given)."
	untilDesc      = "End of the window (exclusive): a duration such as 1h or an RFC 3339 time."
	clientEnumVals = []string{"generic", "claude-code", "codex", "gemini-cli", "antigravity", "antigravity-acp", "branchyard"}
	planeEnumVals  = []string{"llmplex", "mcplex", "a2aplex"}
	statusEnumVals = []string{"ok", "error", "denied", "unknown"}
	bucketEnumVals = []string{"hour", "day"}
	sourceEnumVals = []string{"managed", "reported"}
	costEnumVals   = []string{"settled", "estimated", "reported", "cached", "unknown"}
	boundEnumVals  = []string{"lower_bound", "ambiguous", "partial", "none"}
)

var tools = []tool{
	{
		name: "whoami", title: "Who am I",
		description: "Show the identity AIPlex sees for this session: principal, email, provider, groups, roles and scopes.",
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
		description: "List the access points visible to the caller (operator summary when permitted, or caller-scoped endpoints for non-operators).",
		schema:      objectSchema(nil, map[string]any{"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": maxAccessPoint, "description": "Page size (default 50)."}}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				Limit int `json:"limit"`
			}
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			if a.Limit < 0 || a.Limit > maxAccessPoint {
				return nil, fmt.Errorf("limit must be between 1 and %d", maxAccessPoint)
			}
			list, err := s.Client.ListOverviewAccessPoints(ctx, a.Limit, "")
			if err == nil {
				return list, nil
			}
			if !aiplex.IsForbidden(err) {
				return nil, err
			}
			views, verr := s.Client.ListVisibleAccessPoints(ctx)
			if verr != nil {
				return nil, verr
			}
			if a.Limit > 0 && len(views) > a.Limit {
				views = views[:a.Limit]
			}
			return map[string]any{"access_points": views, "caller_scoped": true}, nil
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
		description: "Show spend, reserved balance, remaining allowance, window, thresholds, and top spenders for one tenant budget (available to direct members and operators).",
		schema: objectSchema([]string{"budget_id"}, map[string]any{
			"budget_id": str("Budget ID."),
			"scope_key": str("Optional partition scope key (for example principal:<id> or actor:<id>; operators only)."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct{ BudgetID, ScopeKey string }
			if err := decodeArgsNamed(args, map[string]*string{"budget_id": &a.BudgetID, "scope_key": &a.ScopeKey}); err != nil {
				return nil, err
			}
			if a.BudgetID == "" {
				return nil, fmt.Errorf("budget_id is required")
			}
			return s.Client.BudgetStatusWithScope(ctx, a.BudgetID, a.ScopeKey)
		},
	},
	{
		name: "list_budgets", title: "List budgets",
		description: "List tenant budgets (operators). Non-operator budget members should call budget_status with their budget_id.",
		schema:      objectSchema(nil, map[string]any{}),
		run: func(ctx context.Context, s *Server, _ json.RawMessage) (any, error) {
			budgets, err := s.Client.ListBudgets(ctx)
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
		description: "Totals of requests, tokens, cache_hit_ratio, uncached_input_tokens, and cost for the caller's own usage, optionally grouped (including tag:by_dag, tag:by_branch, budget). Unknown counts, costs, cache_hit_ratio, and uncached_input_tokens are omitted/unknown, never zero; window defaults to since=7d.",
		schema: objectSchema(nil, map[string]any{
			"since":           str(sinceDesc),
			"until":           str(untilDesc),
			"group_by":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Dimensions: model, provider, tool, access-point, status, error-class, caller-kind, source, bound, budget, plane, harness, hook_decision, or tag:<key> (e.g. tag:by_dag, tag:by_branch)."},
			"bucket":          strEnum("Time bucket.", bucketEnumVals...),
			"model_id":        str("Only this model ID."),
			"model":           str("Alias for model_id."),
			"access_point_id": str("Only this access point ID."),
			"access_point":    str("Alias for access_point_id."),
			"status":          strEnum("Only this status.", statusEnumVals...),
			"source":          strEnum("Only this record source.", sourceEnumVals...),
			"error_class":     str("Only this error class."),
			"harness":         str("Only reported records from this harness."),
			"tags":            map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Match records carrying all given tag key/value pairs (e.g. {\"by_dag\": \"dag-1\", \"by_branch\": \"main\"})."},
			"budget_id":       str("Only records that drew from this budget ID."),
			"plane":           strEnum("Only this plane.", planeEnumVals...),
			"merge_sources":   boolProp("Combine managed and reported records into one group instead of splitting by source."),
			"feedback":        boolProp("Include feedback counts and average_score per group."),
		}),
		run: func(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
			var a struct {
				Since         string            `json:"since"`
				Until         string            `json:"until"`
				GroupBy       []string          `json:"group_by"`
				Bucket        string            `json:"bucket"`
				ModelID       string            `json:"model_id"`
				Model         string            `json:"model"`
				AccessPointID string            `json:"access_point_id"`
				AccessPoint   string            `json:"access_point"`
				Status        string            `json:"status"`
				Source        string            `json:"source"`
				ErrorClass    string            `json:"error_class"`
				Harness       string            `json:"harness"`
				Tags          map[string]string `json:"tags"`
				BudgetID      string            `json:"budget_id"`
				Plane         string            `json:"plane"`
				MergeSources  bool              `json:"merge_sources"`
				Feedback      bool              `json:"feedback"`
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
			f.ErrorClass, f.Harness = a.ErrorClass, a.Harness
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
		description: "List the caller's own usage ledger records, newest first, one bounded page at a time. Useful for finding why a request failed or was denied (filter by status denied or error and read error_class, or look up by exact request_id/client_request_id/trace_id without a since window).",
		schema: objectSchema(nil, map[string]any{
			"since":             str(sinceDesc),
			"until":             str(untilDesc),
			"limit":             map[string]any{"type": "integer", "minimum": 1, "maximum": maxRecordsPage, "description": fmt.Sprintf("Page size (default %d, at most %d).", defaultRecords, maxRecordsPage)},
			"cursor":            str("next_cursor from a previous page."),
			"access_point":      str("Only this access point ID."),
			"access_point_id":   str("Alias for access_point."),
			"model":             str("Only this model ID."),
			"model_id":          str("Alias for model."),
			"status":            strEnum("Only this status.", statusEnumVals...),
			"error_class":       str("Only this error class."),
			"source":            strEnum("Only this record source.", sourceEnumVals...),
			"harness":           str("Only reported records from this harness."),
			"cost_basis":        strEnum("Only records with this cost basis.", costEnumVals...),
			"usage_bound":       strEnum("Only records with this usage bound.", boundEnumVals...),
			"batch":             boolProp("Select batch (true) or non-batch (false) records."),
			"hook_decision":     str("Only records with this request-hook decision (allow, deny, transform, error, skipped, none)."),
			"tags":              map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Match records carrying all given tag key/value pairs (e.g. {\"by_dag\": \"dag-1\", \"by_branch\": \"main\"})."},
			"trace_id":          str("Only records with this W3C trace ID."),
			"request_id":        str("Only records with this AIPlex request ID (X-Aiplex-Request-Id)."),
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
				Status          string            `json:"status"`
				ErrorClass      string            `json:"error_class"`
				Source          string            `json:"source"`
				Harness         string            `json:"harness"`
				CostBasis       string            `json:"cost_basis"`
				UsageBound      string            `json:"usage_bound"`
				Batch           *bool             `json:"batch"`
				HookDecision    string            `json:"hook_decision"`
				Tags            map[string]string `json:"tags"`
				TraceID         string            `json:"trace_id"`
				RequestID       string            `json:"request_id"`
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
			hasExactID := a.RequestID != "" || a.ClientRequestID != "" || a.TraceID != ""
			f, err := s.ownFilter(ctx, a.Since, a.Until, hasExactID)
			if err != nil {
				return nil, err
			}
			f.AccessPointID, f.ModelID, f.Status, f.ErrorClass = apID, modelID, a.Status, a.ErrorClass
			f.Source, f.Harness, f.CostBasis, f.UsageBound = a.Source, a.Harness, a.CostBasis, a.UsageBound
			f.Batch, f.HookDecision = a.Batch, a.HookDecision
			f.Tags, f.TraceID, f.RequestID, f.ClientRequestID = a.Tags, a.TraceID, a.RequestID, a.ClientRequestID
			f.BudgetID, f.Plane, f.ToolName = a.BudgetID, a.Plane, a.ToolName
			return s.Client.QueryUsageRecords(ctx, aiplex.UsageRecordsQuery{UsageFilter: f, Limit: a.Limit, Cursor: a.Cursor})
		},
	},
}

func toolByName(name string) (tool, bool) {
	for _, t := range tools {
		if t.name == name {
			return t, true
		}
	}
	return tool{}, false
}

func toolDefinitions() []any {
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		out = append(out, map[string]any{
			"name":        t.name,
			"title":       t.title,
			"description": t.description,
			"inputSchema": t.schema,
			"annotations": map[string]any{
				"title":           t.title,
				"readOnlyHint":    true,
				"destructiveHint": false,
				"idempotentHint":  true,
				"openWorldHint":   false,
			},
		})
	}
	return out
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
	v = strings.TrimSpace(v)
	if v == "" {
		v = "7d"
	}
	if n, ok := strings.CutSuffix(v, "d"); ok {
		if days, err := strconv.Atoi(n); err == nil && days > 0 {
			return now.Add(-time.Duration(days) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("since %q is not a duration like 24h or 7d, or an RFC 3339 time", v)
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
