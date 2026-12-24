package aiplex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Budgets: team and project limits above per-caller quota. A budget is
// enforced by QuotaPlex; see docs/budgets.md.

// Budget is the saved specification of a tenant budget.
type Budget = budgets.Budget

// BudgetRecord is a stored budget with its revision, the optimistic
// concurrency token for replace and delete.
type BudgetRecord struct {
	TenantID string `json:"tenant_id"`
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	Spec     Budget `json:"spec"`
}

// UnmarshalJSON refuses specifications the public Budget alias cannot retain.
// A typed read must not silently prepare a lossy replacement of a newer
// specification. GetResource and PutResource retain the complete raw JSON when
// the server supports fields this SDK version does not yet model.
func (r *BudgetRecord) UnmarshalJSON(data []byte) error {
	var raw resources.Record
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	unknown := make(map[string]json.RawMessage)
	collectUnknownNested(raw.Spec, reflect.TypeFor[Budget](), "spec", unknown)
	if len(unknown) > 0 {
		paths := make([]string, 0, len(unknown))
		for path := range unknown {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		path := paths[0]
		if len(path) > 180 {
			path = path[:180] + "…"
		}
		return inputErr("budget contains an unmodeled field at %q; a typed read would lose configuration. Upgrade the SDK or use GetResource/PutResource with the complete raw specification", path)
	}
	var spec Budget
	if len(raw.Spec) != 0 {
		if err := json.Unmarshal(raw.Spec, &spec); err != nil {
			return err
		}
	}
	*r = BudgetRecord{TenantID: raw.TenantID, Kind: raw.Kind, ID: raw.ID, Revision: raw.Revision, Spec: spec}
	return nil
}

func budgetPath(id string) (string, error) {
	if err := validateResourceID(id); err != nil {
		return "", err
	}
	return "/api/v1/budgets/" + url.PathEscape(id), nil
}

// ListBudgets returns every budget of the tenant (operators only).
func (c *Client) ListBudgets(ctx context.Context) ([]BudgetRecord, error) {
	out := []BudgetRecord{}
	if err := c.do(ctx, http.MethodGet, "/api/v1/budgets", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetBudget returns one budget including its current Revision (operators or a named budget adjuster).
func (c *Client) GetBudget(ctx context.Context, id string) (*BudgetRecord, error) {
	path, err := budgetPath(id)
	if err != nil {
		return nil, err
	}
	var out BudgetRecord
	if err = c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutBudget creates (expectedRevision 0) or replaces (expectedRevision equal
// to the stored revision) the budget named by spec.ID.
func (c *Client) PutBudget(ctx context.Context, spec Budget, expectedRevision uint64) (*BudgetRecord, error) {
	path, err := budgetPath(spec.ID)
	if err != nil {
		return nil, err
	}
	var out BudgetRecord
	if err = c.doWithHeaders(ctx, http.MethodPut, path, spec.Stored(), &out, map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteBudget removes a budget; the current revision is required. Its
// counters stay in the quota store until their windows end.
func (c *Client) DeleteBudget(ctx context.Context, id string, expectedRevision uint64) error {
	path, err := budgetPath(id)
	if err != nil {
		return err
	}
	if expectedRevision == 0 {
		return inputErr("positive expected revision required")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, path, nil, nil, map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)})
}

// BudgetWindow is the budget's current window.
type BudgetWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// BudgetThresholdEvent records that consumption reached a threshold.
type BudgetThresholdEvent struct {
	Percent  int       `json:"percent"`
	At       time.Time `json:"at"`
	Consumed string    `json:"consumed"`
}

// BudgetSpender is one principal's use of a budget in its window.
type BudgetSpender struct {
	PrincipalID        string                  `json:"principal_id"`
	Display            string                  `json:"display,omitempty"`
	Requests           int64                   `json:"requests"`
	Tokens             map[string]int64        `json:"tokens,omitempty"`
	Cost               []usageledger.CostTotal `json:"cost,omitempty"`
	UnknownCostRecords int64                   `json:"unknown_cost_records,omitempty"`
}

// BudgetChild is a child budget's own counters.
type BudgetChild struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	Unit        string `json:"unit"`
	Currency    string `json:"currency,omitempty"`
	Limit       string `json:"limit"`
	Spent       string `json:"spent"`
	Reserved    string `json:"reserved"`
	Remaining   string `json:"remaining"`
}

// BudgetWindowStatus reports one window's counters within a multi-window budget.
type BudgetWindowStatus struct {
	ID        string       `json:"id"`
	Limit     string       `json:"limit"`
	Spent     string       `json:"spent"`
	Reserved  string       `json:"reserved"`
	Remaining string       `json:"remaining"`
	OverLimit bool         `json:"over_limit,omitempty"`
	Window    BudgetWindow `json:"window"`
}

// BudgetZeroUsageSeat identifies an active licensed-roster principal with no
// ledger requests observed under the budget during the active window.
type BudgetZeroUsageSeat struct {
	PrincipalID string `json:"principal_id"`
	DisplayName string `json:"display_name,omitempty"`
	Email       string `json:"email,omitempty"`
	Department  string `json:"department,omitempty"`
	Tier        string `json:"tier,omitempty"`
}

// BudgetStatus is a budget's counters in its current window. Members see the
// first block (spent, reserved, remaining); operators see all of it.
type BudgetStatus struct {
	ID          string               `json:"id"`
	DisplayName string               `json:"display_name,omitempty"`
	Parent      string               `json:"parent,omitempty"`
	Unit        string               `json:"unit"`
	Currency    string               `json:"currency,omitempty"`
	Limit       string               `json:"limit,omitempty"`
	Spent       string               `json:"spent,omitempty"`
	Reserved    string               `json:"reserved,omitempty"`
	Remaining   string               `json:"remaining,omitempty"`
	OverLimit   bool                 `json:"over_limit,omitempty"`
	Window      BudgetWindow         `json:"window"`
	Windows     []BudgetWindowStatus `json:"windows,omitempty"`
	Partition   string               `json:"partition,omitempty"`
	ScopeKey    string               `json:"scope_key,omitempty"`
	// IncludeToolCalls is set on a cost budget that also counts tool calls.
	IncludeToolCalls  bool `json:"include_tool_calls,omitempty"`
	IncludeAgentCalls bool `json:"include_agent_calls,omitempty"`
	IncludeSkillCalls bool `json:"include_skill_calls,omitempty"`

	OverrideGroup           string                 `json:"override_group,omitempty"`
	Precedence              int                    `json:"precedence,omitempty"`
	UnknownCostRequests     *int64                 `json:"unknown_cost_requests,omitempty"`
	EstimatedRequests       *int64                 `json:"estimated_requests,omitempty"` // in Spent, but settled with an estimate
	OnUnknownCost           string                 `json:"on_unknown_cost,omitempty"`
	Thresholds              []int                  `json:"thresholds,omitempty"`
	ThresholdEvents         []BudgetThresholdEvent `json:"threshold_events,omitempty"`
	Children                []BudgetChild          `json:"children,omitempty"`
	TopSpenders             []BudgetSpender        `json:"top_spenders,omitzero"` // empty: nobody has spent; nil: not known, or not asked for
	LicensedRosterID        string                 `json:"licensed_roster_id,omitempty"`
	LicensedSeatsTotal      *int                   `json:"licensed_seats_total,omitempty"`
	ZeroUsageSeatsTotal     *int                   `json:"zero_usage_seats_total,omitempty"`
	ZeroUsageSeatsTruncated bool                   `json:"zero_usage_seats_truncated,omitempty"`
	ZeroUsageSeats          []BudgetZeroUsageSeat  `json:"zero_usage_seats,omitempty"`
	Notes                   []string               `json:"notes,omitempty"`
}

// BudgetStatusOptions scopes or filters a budget status query.
type BudgetStatusOptions struct {
	// ScopeKey selects one partition. Operators can inspect any partition.
	// Members can select their own compound partition on a matching route.
	ScopeKey string
	// Model filters model-scoped budget counters.
	Model string
	// IncludeTopSpenders adds the ten principals with the most usage in the
	// active window (admin only). They are summed from the usage ledger, so the
	// request takes longer the more calls the window holds.
	IncludeTopSpenders bool
	// IncludeZeroUsageSeats reconciles active licensed roster seats with zero
	// usage under the budget in the active window (admin only).
	IncludeZeroUsageSeats bool
	// RosterID selects the roster for zero-usage reconciliation (default "default").
	RosterID string
}

// GetBudgetStatus returns a budget's counters. A caller that is not a direct
// member of the budget (and is not an operator) gets a not-found answer.
func (c *Client) GetBudgetStatus(ctx context.Context, id string) (*BudgetStatus, error) {
	return c.GetBudgetStatusWithOptions(ctx, id, BudgetStatusOptions{})
}

// BudgetStatusWithScope returns a budget's counters, optionally scoped to one
// partition key. Members may select their own compound partition.
func (c *Client) BudgetStatusWithScope(ctx context.Context, id, scopeKey string) (*BudgetStatus, error) {
	return c.GetBudgetStatusWithOptions(ctx, id, BudgetStatusOptions{ScopeKey: scopeKey})
}

// GetBudgetStatusWithOptions returns a budget's counters, optionally scoped by
// ScopeKey, filtered by Model, and enriched with top spenders or zero-usage
// seats.
func (c *Client) GetBudgetStatusWithOptions(ctx context.Context, id string, opts BudgetStatusOptions) (*BudgetStatus, error) {
	path, err := budgetPath(id)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if opts.ScopeKey != "" {
		q.Set("scope_key", opts.ScopeKey)
	}
	if opts.Model != "" {
		q.Set("model", opts.Model)
	}
	if opts.IncludeTopSpenders {
		q.Set("include_top_spenders", "true")
	}
	if opts.IncludeZeroUsageSeats {
		q.Set("include_zero_usage_seats", "true")
		if opts.RosterID != "" {
			q.Set("roster_id", opts.RosterID)
		}
	} else if opts.RosterID != "" {
		return nil, inputErr("roster_id applies only when include_zero_usage_seats is true")
	}
	path = withQuery(path+"/status", q)
	var out BudgetStatus
	if err = c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BudgetPreviewSubject is a hypothetical caller; nothing in it is verified.
type BudgetPreviewSubject struct {
	Principal   string               `json:"principal,omitempty"`
	Groups      []quotaplex.GroupRef `json:"groups,omitempty"`
	ActorGroups []quotaplex.GroupRef `json:"actor_groups,omitempty"`
	Agent       string               `json:"agent,omitempty"`
	Client      string               `json:"client,omitempty"`
}

// BudgetPreviewRequest asks which budgets a request would draw from.
type BudgetPreviewRequest struct {
	Subject     BudgetPreviewSubject `json:"subject"`
	AccessPoint string               `json:"access_point,omitempty"`
	Plane       string               `json:"plane,omitempty"`
	Provider    string               `json:"provider,omitempty"`
	Surface     string               `json:"surface,omitempty"`
	Model       string               `json:"model,omitempty"`
	// Draft is a specification validated as if saved and included in the
	// answer; it is never stored.
	Draft *Budget `json:"draft,omitempty"`
}

// BudgetPreviewResolvedWindow is one concrete resolved window interval for a
// matched budget at the preview evaluation time.
type BudgetPreviewResolvedWindow struct {
	WindowID    string    `json:"window_id,omitempty"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	Unit        string    `json:"unit"`
	Currency    string    `json:"currency,omitempty"`
	Limit       string    `json:"limit"`
}

// BudgetPreviewDraw is one budget the hypothetical request would draw from.
type BudgetPreviewDraw struct {
	ID              string                        `json:"id"`
	DisplayName     string                        `json:"display_name,omitempty"`
	Parent          string                        `json:"parent,omitempty"`
	Direct          bool                          `json:"direct"`
	Reasons         []string                      `json:"reasons,omitempty"`
	ViaChild        string                        `json:"via_child,omitempty"`
	Unit            string                        `json:"unit"`
	Currency        string                        `json:"currency,omitempty"`
	Limit           string                        `json:"limit"`
	Window          budgets.Window                `json:"window"`
	Windows         []budgets.WindowSpec          `json:"windows,omitempty"`
	WindowStart     *time.Time                    `json:"window_start,omitempty"`
	WindowEnd       *time.Time                    `json:"window_end,omitempty"`
	ResolvedWindows []BudgetPreviewResolvedWindow `json:"resolved_windows,omitempty"`
	Partition       string                        `json:"partition,omitempty"`
	OverrideGroup   string                        `json:"override_group,omitempty"`
	CounterScope    string                        `json:"counter_scope,omitempty"`
	Precedence      int                           `json:"precedence,omitempty"`
	Draft           bool                          `json:"draft,omitempty"`
	// IncludeToolCalls is set on a cost budget that also counts tool calls.
	IncludeToolCalls  bool `json:"include_tool_calls,omitempty"`
	IncludeAgentCalls bool `json:"include_agent_calls,omitempty"`
	IncludeSkillCalls bool `json:"include_skill_calls,omitempty"`
}

// BudgetPreviewSkipped is a matched budget that does not count this plane.
type BudgetPreviewSkipped struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// BudgetPreviewDraft reports the draft's validation.
type BudgetPreviewDraft struct {
	Valid bool   `json:"valid"`
	Field string `json:"field,omitempty"`
	Error string `json:"error,omitempty"`
}

// BudgetPreview is the dry-run answer.
type BudgetPreview struct {
	Hypothetical   bool                            `json:"hypothetical"`
	Plane          string                          `json:"plane"`
	AccessPoint    string                          `json:"access_point,omitempty"`
	Project        string                          `json:"project,omitempty"`
	Surface        string                          `json:"surface,omitempty"`
	Draws          []BudgetPreviewDraw             `json:"draws"`
	Skipped        []BudgetPreviewSkipped          `json:"skipped"`
	Superseded     []budgets.SupersededBudget      `json:"superseded,omitempty"`
	OverrideGroups []budgets.OverrideGroupOutcome  `json:"override_groups,omitempty"`
	Conflicts      []budgets.OverrideGroupConflict `json:"conflicts,omitempty"`
	Draft          *BudgetPreviewDraft             `json:"draft,omitempty"`
	Notes          []string                        `json:"notes"`
}

// PreviewBudgets answers which budgets a hypothetical request would draw from
// and why (POST /budgets/preview, admin only). It changes nothing.
func (c *Client) PreviewBudgets(ctx context.Context, req BudgetPreviewRequest) (*BudgetPreview, error) {
	var out BudgetPreview
	if err := c.do(ctx, http.MethodPost, "/api/v1/budgets/preview", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OverviewBudget is a budget that applies to a subject or access point.
type OverviewBudget struct {
	ID              string        `json:"id"`
	DisplayName     string        `json:"display_name,omitempty"`
	Parent          string        `json:"parent,omitempty"`
	Direct          bool          `json:"direct"`
	MatchedBy       []string      `json:"matched_by,omitempty"`
	ViaChild        string        `json:"via_child,omitempty"`
	ViaAccessPoints []string      `json:"via_access_points,omitempty"`
	Unit            string        `json:"unit"`
	Currency        string        `json:"currency,omitempty"`
	Limit           string        `json:"limit"`
	Counters        string        `json:"counters"`
	Spent           string        `json:"spent,omitempty"`
	Reserved        string        `json:"reserved,omitempty"`
	Remaining       string        `json:"remaining,omitempty"`
	Window          *BudgetWindow `json:"window,omitempty"`
}

// OverviewBudgets lists the budgets that apply.
type OverviewBudgets struct {
	Applicable []OverviewBudget `json:"applicable"`
	Note       string           `json:"note,omitempty"`
}
