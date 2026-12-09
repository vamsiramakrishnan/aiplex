package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RunActionOptions configures optional headers for run operator actions
// (RedriveRun, ReconcileRun, CancelRun, SignalRun, CompensateRun, CompactRun).
type RunActionOptions struct {
	// IdempotencyKey is sent in the Idempotency-Key request header so callers
	// can safely retry operator actions without duplicate side effects.
	IdempotencyKey string
}

func runActionHeaders(opts []RunActionOptions) (map[string]string, error) {
	if len(opts) > 1 {
		return nil, inputErr("at most one RunActionOptions is allowed")
	}
	if len(opts) == 0 || opts[0].IdempotencyKey == "" {
		return nil, nil
	}
	key := opts[0].IdempotencyKey
	if len(key) > 256 || strings.ContainsAny(key, "\r\n\x00") || strings.TrimSpace(key) != key {
		return nil, inputErr("invalid idempotency key")
	}
	return map[string]string{"Idempotency-Key": key}, nil
}

// RunsPage is a paginated page of execution runs from GET /api/v1/runs.
type RunsPage struct {
	Runs       []ExecutionRun `json:"runs"`
	Scanned    int            `json:"scanned"`
	Truncated  bool           `json:"truncated"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

func buildRunsListPath(opts ListRunsOpts) (string, error) {
	if opts.Limit < 0 || opts.Limit > 1000 {
		return "", inputErr("limit must be between 1 and 1000")
	}
	q := url.Values{}
	if opts.TenantID != "" {
		q.Set("tenant_id", opts.TenantID)
	}
	if opts.AgentID != "" {
		q.Set("agent_id", opts.AgentID)
	}
	if opts.HasUnknownEffects {
		q.Set("has_unknown_effects", "true")
	}
	if opts.HasObligations {
		q.Set("has_obligations", "true")
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Cursor != "" {
		q.Set("cursor", opts.Cursor)
	}
	return withQuery("/api/v1/runs", q), nil
}

// ListRunsPage returns one page of execution runs along with scan and truncation
// metadata (H4). Callers must check Truncated and NextCursor instead of assuming
// an unfiltered or empty-filtered page exhausted all runs.
func (c *Client) ListRunsPage(ctx context.Context, opts ListRunsOpts) (*RunsPage, error) {
	path, err := buildRunsListPath(opts)
	if err != nil {
		return nil, err
	}
	var page RunsPage
	if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
		return nil, err
	}
	if page.Runs == nil {
		page.Runs = []ExecutionRun{}
	}
	return &page, nil
}

// RunsHealth is the answer of GET /api/v1/runs/_health. A nil field is
// unknown: the API omits a value it could not read, and omits the
// deployment-wide LastIngestAt and TapeInstancesCount for a caller confined
// to one tenant. Never read nil as zero or false. A non-nil LastIngestAt
// holding the zero time means no ingest has been recorded.
// OperatorActionsAvailable is false when the API has no Tape admin client;
// operator actions (redrive, reconcile, cancel, signal, compensate, compact)
// then answer 503 TAPE_UNAVAILABLE. Nil means unknown.
type RunsHealth struct {
	LastIngestAt             *time.Time `json:"last_ingest_at,omitempty"`
	HasRuns                  *bool      `json:"has_runs,omitempty"`
	TapeInstancesCount       *int       `json:"tape_instances_count,omitempty"`
	OperatorActionsAvailable *bool      `json:"operator_actions_available,omitempty"`
	Now                      time.Time  `json:"now"`
}

// GetRunsHealth reports whether the durable-run pipeline has delivered events.
func (c *Client) GetRunsHealth(ctx context.Context) (*RunsHealth, error) {
	var h RunsHealth
	if err := c.do(ctx, "GET", "/api/v1/runs/_health", nil, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

// ListRunEffects returns the run's effect.* events (begin, confirmed, failed,
// unknown, duplicate), in order. An effect.unknown event means the outcome is
// not known; callers must not read it as success, failure or zero. The route
// has no paging: the server reads at most the first 10000 events of the run.
func (c *Client) ListRunEffects(ctx context.Context, runID string) ([]ExecutionEvent, error) {
	return c.listRunKind(ctx, runID, "effects")
}

// ListRunObligations returns the run's obligation.created events, in order,
// with the same 10000-event read limit as ListRunEffects.
func (c *Client) ListRunObligations(ctx context.Context, runID string) ([]ExecutionEvent, error) {
	return c.listRunKind(ctx, runID, "obligations")
}

// ListRunBudgets returns the run's budget.charged events, in order, with the
// same 10000-event read limit as ListRunEffects. The amount is in
// PayloadJSON ("usd_charged"); a payload without it is an unknown amount.
func (c *Client) ListRunBudgets(ctx context.Context, runID string) ([]ExecutionEvent, error) {
	return c.listRunKind(ctx, runID, "budgets")
}

func (c *Client) listRunKind(ctx context.Context, runID, kind string) ([]ExecutionEvent, error) {
	var resp map[string][]ExecutionEvent
	if err := c.do(ctx, "GET", "/api/v1/runs/"+url.PathEscape(runID)+"/"+kind, nil, &resp); err != nil {
		return nil, err
	}
	return resp[kind], nil
}
