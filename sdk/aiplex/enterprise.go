package aiplex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Enterprise FinOps, self-service top-up, and usage export wire types.
type (
	TopUpRequest        = budgets.TopUpRequest
	TopUpReceipt        = budgets.TopUpReceipt
	TopUpSurveyQuestion = budgets.TopUpSurveyQuestion
	ContractDiscount    = pricecatalog.ContractDiscount
	LicensedSeat        = usageledger.LicensedSeat
)

// BulkAdjustmentItem is one per-principal or per-scope item in a bulk adjustment batch.
type BulkAdjustmentItem struct {
	PrincipalID      string  `json:"principal_id,omitempty"`
	ScopeKey         string  `json:"scope_key,omitempty"`
	Amount           string  `json:"amount"`
	EntryID          string  `json:"entry_id,omitempty"`
	ExpectedRevision *uint64 `json:"expected_revision,omitempty"`
}

// BulkAdjustmentRequest is the body sent to POST /api/v1/budgets/{id}/adjustments:bulk.
type BulkAdjustmentRequest struct {
	IdempotencyKey   string               `json:"idempotency_key"`
	DryRun           bool                 `json:"dry_run,omitempty"`
	Mode             string               `json:"mode"`
	Unit             string               `json:"unit"`
	Currency         string               `json:"currency,omitempty"`
	WindowID         string               `json:"window_id,omitempty"`
	Model            string               `json:"model,omitempty"`
	ExpiresAt        *time.Time           `json:"expires_at,omitempty"`
	ExpiresInSeconds int64                `json:"expires_in_seconds,omitempty"`
	Reason           string               `json:"reason,omitempty"`
	Items            []BulkAdjustmentItem `json:"items"`
}

// BulkAdjustmentRowResponse describes the per-row validation or apply outcome.
type BulkAdjustmentRowResponse struct {
	budgets.BulkAdjustmentRowResult
	Revision uint64 `json:"revision,omitempty"`
}

// BulkAdjustmentResponse is returned by POST /api/v1/budgets/{id}/adjustments:bulk.
type BulkAdjustmentResponse struct {
	ID               string                      `json:"id"`
	BudgetID         string                      `json:"budget_id"`
	IdempotencyKey   string                      `json:"idempotency_key"`
	RequestSHA256    string                      `json:"request_sha256"`
	DryRun           bool                        `json:"dry_run,omitempty"`
	Replayed         bool                        `json:"replayed,omitempty"`
	ResultsTruncated bool                        `json:"results_truncated,omitempty"`
	CreatedBy        string                      `json:"created_by,omitempty"`
	CreatedAt        time.Time                   `json:"created_at"`
	Total            int                         `json:"total"`
	Applied          int                         `json:"applied"`
	Failed           int                         `json:"failed"`
	Valid            int                         `json:"valid,omitempty"`
	Invalid          int                         `json:"invalid,omitempty"`
	Results          []BulkAdjustmentRowResponse `json:"results,omitempty"`
}

// MeActiveTopUp summarizes one active top-up on a caller's personal budget view.
type MeActiveTopUp struct {
	ID        string     `json:"id"`
	Amount    string     `json:"amount"`
	Unit      string     `json:"unit"`
	Currency  string     `json:"currency,omitempty"`
	WindowID  string     `json:"window_id,omitempty"`
	Model     string     `json:"model,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	GrantedBy string     `json:"granted_by,omitempty"`
	CreatedAt time.Time  `json:"created_at,omitempty"`
}

// MeBudgetWindow summarizes headroom for one window of a multi-window personal budget.
type MeBudgetWindow struct {
	ID                string     `json:"id"`
	Limit             *string    `json:"limit"`
	Spent             *string    `json:"spent"`
	Held              *string    `json:"held"`
	UnknownHeld       *string    `json:"unknown_held,omitempty"`
	UnknownAttempts   int        `json:"unknown_attempts,omitempty"`
	EstimatedRequests int64      `json:"estimated_requests,omitempty"` // in Spent, but settled with an estimate
	Remaining         *string    `json:"remaining"`
	OverLimit         bool       `json:"over_limit,omitempty"`
	WindowStart       *time.Time `json:"window_start,omitempty"`
	WindowEnd         *time.Time `json:"window_end,omitempty"`
}

// MeBudget describes one effective direct budget for the caller.
type MeBudget struct {
	ID                string           `json:"id"`
	DisplayName       string           `json:"display_name,omitempty"`
	TierCategory      string           `json:"tier_category"`
	Partition         string           `json:"partition,omitempty"`
	ScopeKey          string           `json:"scope_key,omitempty"`
	OverrideGroup     string           `json:"override_group,omitempty"`
	Unit              string           `json:"unit"`
	Currency          string           `json:"currency,omitempty"`
	Counters          string           `json:"counters"`
	Limit             *string          `json:"limit"`
	Spent             *string          `json:"spent"`
	Held              *string          `json:"held"`
	UnknownHeld       *string          `json:"unknown_held,omitempty"`
	UnknownAttempts   int              `json:"unknown_attempts,omitempty"`
	EstimatedRequests int64            `json:"estimated_requests,omitempty"` // in Spent, but settled with an estimate
	Remaining         *string          `json:"remaining"`
	OverLimit         bool             `json:"over_limit,omitempty"`
	WindowID          string           `json:"window_id,omitempty"`
	WindowStart       *time.Time       `json:"window_start,omitempty"`
	WindowEnd         *time.Time       `json:"window_end,omitempty"`
	Windows           []MeBudgetWindow `json:"windows,omitempty"`
	ActiveTopUps      []MeActiveTopUp  `json:"active_top_ups,omitempty"`
	CanRequestTopUp   bool             `json:"can_request_top_up"`
}

// MeBudgetCategoryRollup rolls up caller headroom by tier category, unit, and currency.
type MeBudgetCategoryRollup struct {
	TierCategory string  `json:"tier_category"`
	Unit         string  `json:"unit"`
	Currency     string  `json:"currency,omitempty"`
	BudgetCount  int     `json:"budget_count"`
	Limit        *string `json:"limit"`
	Spent        *string `json:"spent"`
	Held         *string `json:"held"`
	Remaining    *string `json:"remaining"`
	HasUnknown   bool    `json:"has_unknown"`
}

// MeBudgetsResponse is returned by GET /api/v1/me/budgets.
type MeBudgetsResponse struct {
	PrincipalID      string                   `json:"principal_id"`
	PrincipalDisplay string                   `json:"principal_display,omitempty"`
	AsOf             time.Time                `json:"as_of"`
	Budgets          []MeBudget               `json:"budgets"`
	Summary          []MeBudgetCategoryRollup `json:"summary"`
	SurveyQuestions  []TopUpSurveyQuestion    `json:"survey_questions,omitempty"`
	TopUpURL         string                   `json:"top_up_url,omitempty"`
	// UnknownIncomplete is set when UnknownHeld and UnknownAttempts are lower
	// bounds because not every open request of the caller could be read.
	UnknownIncomplete bool `json:"unknown_incomplete,omitempty"`
}

// MeUsageQuery filters GET /api/v1/me/usage.
type MeUsageQuery struct {
	PrincipalID  string
	Since        time.Time
	Until        time.Time
	Bucket       string
	ModelID      string
	Provider     string
	BillingTier  string
	WorkflowLoop string
	Source       string
	MergeSources *bool
}

// MeUsageResponse is returned by GET /api/v1/me/usage.
type MeUsageResponse struct {
	PrincipalID      string                          `json:"principal_id"`
	PrincipalDisplay string                          `json:"principal_display,omitempty"`
	Bucket           string                          `json:"bucket"`
	Since            *time.Time                      `json:"since,omitempty"`
	Until            *time.Time                      `json:"until,omitempty"`
	ByModel          []usageledger.SummaryGroup      `json:"by_model"`
	ByBillingTier    []usageledger.SummaryGroup      `json:"by_billing_tier"`
	ByWorkflowLoop   []usageledger.SummaryGroup      `json:"by_workflow_loop"`
	ByWindow         []usageledger.SummaryGroup      `json:"by_window"`
	Totals           usageledger.SummaryGroup        `json:"totals"`
	Completeness     usageledger.SummaryCompleteness `json:"completeness"`
	RecordsScanned   int64                           `json:"records_scanned"`
	Truncated        bool                            `json:"truncated"`
}

// TopUpRequestList is returned by GET /api/v1/me/top-up-requests and
// GET /api/v1/top-up-requests.
type TopUpRequestList struct {
	TopUpRequests []TopUpRequest `json:"top_up_requests"`
}

// TopUpRequestFilter filters top-up request list endpoints.
type TopUpRequestFilter struct {
	PrincipalID string
	Status      string
	BudgetID    string
	Limit       int
}

// CreateTopUpRequestBody is sent to POST /api/v1/me/top-up-requests.
type CreateTopUpRequestBody struct {
	BudgetID        string            `json:"budget_id"`
	WindowID        string            `json:"window_id,omitempty"`
	RequestedAmount string            `json:"requested_amount"`
	Justification   string            `json:"justification"`
	SurveyResponses map[string]string `json:"survey_responses,omitempty"`
}

// DecideTopUpRequestBody is sent to POST /api/v1/top-up-requests/{id}/decide.
type DecideTopUpRequestBody struct {
	Decision       string `json:"decision"`
	ApprovedAmount string `json:"approved_amount,omitempty"`
	Note           string `json:"note,omitempty"`
}

// UsageExportOptions configures GET /api/v1/usage/export.
type UsageExportOptions struct {
	UsageFilter
	Format                string
	Group                 string
	GroupBy               []string
	Bucket                string
	MergeSources          bool
	IncludeZeroUsageSeats bool
}

// UsageExportResult carries the exported bytes and response metadata headers
// returned by GET /api/v1/usage/export.
type UsageExportResult struct {
	Data                 []byte
	ContentType          string
	ContentDisposition   string
	ExportStatus         string
	ZeroUsageSeatsStatus string
}

// ProductivityReportRequest is sent to POST /api/v1/usage/productivity.
type ProductivityReportRequest struct {
	Plane             string                           `json:"plane,omitempty"`
	Provider          string                           `json:"provider,omitempty"`
	ModelID           string                           `json:"model_id,omitempty"`
	AccessPointID     string                           `json:"access_point_id,omitempty"`
	RequestID         string                           `json:"request_id,omitempty"`
	ParentRequestID   string                           `json:"parent_request_id,omitempty"`
	ClientRequestID   string                           `json:"client_request_id,omitempty"`
	TraceID           string                           `json:"trace_id,omitempty"`
	SessionID         string                           `json:"session_id,omitempty"`
	Harness           string                           `json:"harness,omitempty"`
	HarnessVersion    string                           `json:"harness_version,omitempty"`
	WorkflowLoop      string                           `json:"workflow_loop,omitempty"`
	StartedAt         *time.Time                       `json:"started_at,omitempty"`
	FinishedAt        *time.Time                       `json:"finished_at,omitempty"`
	Productivity      *usageledger.ProductivityMetrics `json:"productivity,omitempty"`
	ToolCallsAccepted *int64                           `json:"tool_calls_accepted,omitempty"`
	ToolCallsModified *int64                           `json:"tool_calls_modified,omitempty"`
	ToolCallsRejected *int64                           `json:"tool_calls_rejected,omitempty"`
	PRCorrelationID   string                           `json:"pr_correlation_id,omitempty"`
	PRState           string                           `json:"pr_state,omitempty"`
}

// ContractDiscountRecord is a stored contract discount resource and its ETag.
type ContractDiscountRecord struct {
	TenantID string           `json:"tenant_id"`
	Kind     string           `json:"kind"`
	ID       string           `json:"id"`
	Revision uint64           `json:"revision"`
	Spec     ContractDiscount `json:"spec"`
	ETag     string           `json:"-"`
}

// LicensedSeatRecord is a stored licensed seat resource and its ETag.
type LicensedSeatRecord struct {
	TenantID string       `json:"tenant_id"`
	Kind     string       `json:"kind"`
	ID       string       `json:"id"`
	Revision uint64       `json:"revision"`
	Spec     LicensedSeat `json:"spec"`
	ETag     string       `json:"-"`
}

// BulkLicensedSeatsRequest is sent to PUT /api/v1/usage/licensed-seats.
type BulkLicensedSeatsRequest struct {
	Seats []LicensedSeat `json:"seats"`
}

// BulkLicensedSeatRowError describes one invalid seat row during bulk upsert.
type BulkLicensedSeatRowError struct {
	Index  int    `json:"index"`
	SeatID string `json:"seat_id,omitempty"`
	Error  string `json:"error"`
}

// BulkLicensedSeatsResponse is returned by PUT /api/v1/usage/licensed-seats.
type BulkLicensedSeatsResponse struct {
	Total   int                        `json:"total"`
	Created int                        `json:"created"`
	Updated int                        `json:"updated"`
	Failed  int                        `json:"failed"`
	Errors  []BulkLicensedSeatRowError `json:"errors,omitempty"`
}

const maxUsageExportBytes int64 = 128 << 20

func (c *Client) doWithResponseHeaders(ctx context.Context, method, path string, body, out any, headers map[string]string) (http.Header, error) {
	if err := validateAPIPath(path); err != nil {
		return nil, err
	}
	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("aiplex: marshal request: %w", err)
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reqBody)
	if err != nil {
		return nil, fmt.Errorf("aiplex: create request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", c.userAgent)
	if tok := c.getToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := c.standardHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("aiplex: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if isRedirectStatus(resp.StatusCode) {
		return nil, redirectRefused(req.URL, resp)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, decodeAPIError(resp, raw)
	}
	if out != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return nil, fmt.Errorf("aiplex: decode response: %w", err)
		}
	}
	return resp.Header, nil
}

func (c *Client) doRawGet(ctx context.Context, path string) ([]byte, http.Header, error) {
	if err := validateAPIPath(path); err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("aiplex: create request: %w", err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	if tok := c.getToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.standardHTTPClient().Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("aiplex: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if isRedirectStatus(resp.StatusCode) {
		return nil, nil, redirectRefused(req.URL, resp)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, nil, decodeAPIError(resp, raw)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxUsageExportBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("aiplex: read response: %w", err)
	}
	if int64(len(raw)) > maxUsageExportBytes {
		return nil, nil, fmt.Errorf("aiplex: response exceeded %d bytes", maxUsageExportBytes)
	}
	return raw, resp.Header, nil
}

func revisionIfMatch(expectedRevision uint64) map[string]string {
	return map[string]string{"If-Match": strconv.FormatUint(expectedRevision, 10)}
}

func topUpFilterQuery(f *TopUpRequestFilter) (url.Values, error) {
	q := url.Values{}
	if f == nil {
		return q, nil
	}
	if f.Limit < 0 {
		return nil, inputErr("limit must not be negative")
	}
	if v := strings.TrimSpace(f.PrincipalID); v != "" {
		q.Set("principal_id", v)
	}
	if v := strings.TrimSpace(f.Status); v != "" {
		q.Set("status", v)
	}
	if v := strings.TrimSpace(f.BudgetID); v != "" {
		q.Set("budget_id", v)
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	return q, nil
}

// BulkBudgetAdjustments validates or applies per-principal budget adjustments on
// POST /api/v1/budgets/{id}/adjustments:bulk. One request holds up to 20,000
// rows and 16 MiB.
//
// The API carries an accepted request out even if the caller gives up. Send
// about 1,000 rows at a time, or raise the 30 s client timeout with WithTimeout,
// and repeat a request that got no answer unchanged: the API applies an
// IdempotencyKey once and answers a repeat with the first result. Until there is
// one, a repeat gets 409 BULK_ADJUSTMENT_PENDING. After the RetryAfter of that
// error, a repeat finishes a request that a stopped server left undone.
func (c *Client) BulkBudgetAdjustments(ctx context.Context, budgetID string, req BulkAdjustmentRequest) (*BulkAdjustmentResponse, error) {
	if err := validateResourceID(budgetID); err != nil {
		return nil, err
	}
	path := "/api/v1/budgets/" + url.PathEscape(budgetID) + "/adjustments:bulk"
	var out BulkAdjustmentResponse
	if err := c.do(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetMyBudgets returns effective direct budgets, current window headroom, and
// active top-ups for the verified caller principal.
func (c *Client) GetMyBudgets(ctx context.Context) (*MeBudgetsResponse, error) {
	var out MeBudgetsResponse
	if err := c.do(ctx, http.MethodGet, "/api/v1/me/budgets", nil, &out); err != nil {
		return nil, err
	}
	if out.Budgets == nil {
		out.Budgets = []MeBudget{}
	}
	if out.Summary == nil {
		out.Summary = []MeBudgetCategoryRollup{}
	}
	return &out, nil
}

// GetMyUsage returns the caller's usage aggregated by model, billing tier,
// workflow loop, and time window.
func (c *Client) GetMyUsage(ctx context.Context, query *MeUsageQuery) (*MeUsageResponse, error) {
	q := url.Values{}
	if query != nil {
		for k, v := range map[string]string{
			"principal_id":  query.PrincipalID,
			"bucket":        query.Bucket,
			"model_id":      query.ModelID,
			"provider":      query.Provider,
			"billing_tier":  query.BillingTier,
			"workflow_loop": query.WorkflowLoop,
			"source":        query.Source,
		} {
			if strings.TrimSpace(v) != "" {
				q.Set(k, strings.TrimSpace(v))
			}
		}
		if !query.Since.IsZero() {
			q.Set("since", query.Since.UTC().Format(time.RFC3339Nano))
		}
		if !query.Until.IsZero() {
			q.Set("until", query.Until.UTC().Format(time.RFC3339Nano))
		}
		if query.MergeSources != nil {
			q.Set("merge_sources", strconv.FormatBool(*query.MergeSources))
		}
	}
	var out MeUsageResponse
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/me/usage", q), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListMyTopUpRequests lists self-service top-up requests for the caller principal.
func (c *Client) ListMyTopUpRequests(ctx context.Context, filter *TopUpRequestFilter) (*TopUpRequestList, error) {
	q, err := topUpFilterQuery(filter)
	if err != nil {
		return nil, err
	}
	var out TopUpRequestList
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/me/top-up-requests", q), nil, &out); err != nil {
		return nil, err
	}
	if out.TopUpRequests == nil {
		out.TopUpRequests = []TopUpRequest{}
	}
	return &out, nil
}

// CreateMyTopUpRequest submits a self-service budget top-up request.
func (c *Client) CreateMyTopUpRequest(ctx context.Context, body CreateTopUpRequestBody) (*TopUpRequest, error) {
	var out TopUpRequest
	if err := c.do(ctx, http.MethodPost, "/api/v1/me/top-up-requests", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListTopUpRequests lists tenant top-up requests for operators and approvers.
func (c *Client) ListTopUpRequests(ctx context.Context, filter *TopUpRequestFilter) (*TopUpRequestList, error) {
	q, err := topUpFilterQuery(filter)
	if err != nil {
		return nil, err
	}
	var out TopUpRequestList
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/top-up-requests", q), nil, &out); err != nil {
		return nil, err
	}
	if out.TopUpRequests == nil {
		out.TopUpRequests = []TopUpRequest{}
	}
	return &out, nil
}

// GetTopUpRequest fetches one top-up request by ID.
func (c *Client) GetTopUpRequest(ctx context.Context, id string) (*TopUpRequest, error) {
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	var out TopUpRequest
	if err := c.do(ctx, http.MethodGet, "/api/v1/top-up-requests/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DecideTopUpRequest approves or rejects a pending top-up request.
func (c *Client) DecideTopUpRequest(ctx context.Context, id string, body DecideTopUpRequestBody) (*TopUpRequest, error) {
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	var out TopUpRequest
	if err := c.do(ctx, http.MethodPost, "/api/v1/top-up-requests/"+url.PathEscape(id)+"/decide", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ExportUsage exports usage records or grouped summaries as CSV or JSONL.
func (c *Client) ExportUsage(ctx context.Context, opts UsageExportOptions) (*UsageExportResult, error) {
	q := opts.UsageFilter.values()
	if v := strings.TrimSpace(opts.Format); v != "" {
		q.Set("format", v)
	}
	if v := strings.TrimSpace(opts.Group); v != "" {
		q.Set("group", v)
	}
	if len(opts.GroupBy) > 0 {
		fields, err := NormalizeUsageGroupBy(opts.GroupBy)
		if err != nil {
			return nil, err
		}
		if len(fields) > 0 {
			q.Set("by", strings.Join(fields, ","))
		}
	}
	if v := strings.TrimSpace(opts.Bucket); v != "" {
		q.Set("bucket", v)
	}
	if opts.MergeSources {
		q.Set("merge_sources", "true")
	}
	if opts.IncludeZeroUsageSeats {
		q.Set("include_zero_usage_seats", "true")
	}
	raw, hdr, err := c.doRawGet(ctx, withQuery("/api/v1/usage/export", q))
	if err != nil {
		return nil, err
	}
	return &UsageExportResult{
		Data:                 raw,
		ContentType:          hdr.Get("Content-Type"),
		ContentDisposition:   hdr.Get("Content-Disposition"),
		ExportStatus:         hdr.Get("X-Aiplex-Export-Status"),
		ZeroUsageSeatsStatus: hdr.Get("X-Aiplex-Zero-Usage-Seats"),
	}, nil
}

// RecordUsageProductivity records a harness productivity/PR telemetry event.
func (c *Client) RecordUsageProductivity(ctx context.Context, req ProductivityReportRequest) (*UsageLedgerRecord, error) {
	var out UsageLedgerRecord
	if err := c.do(ctx, http.MethodPost, "/api/v1/usage/productivity", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListContractDiscounts lists tenant contract discounts.
func (c *Client) ListContractDiscounts(ctx context.Context) ([]ContractDiscountRecord, error) {
	var out []ContractDiscountRecord
	if err := c.do(ctx, http.MethodGet, "/api/v1/usage/discounts", nil, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return []ContractDiscountRecord{}, nil
	}
	return out, nil
}

// GetContractDiscount returns one contract discount and preserves its ETag.
func (c *Client) GetContractDiscount(ctx context.Context, id string) (*ContractDiscountRecord, error) {
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	var out ContractDiscountRecord
	hdr, err := c.doWithResponseHeaders(ctx, http.MethodGet, "/api/v1/usage/discounts/"+url.PathEscape(id), nil, &out, nil)
	if err != nil {
		return nil, err
	}
	out.ETag = hdr.Get("ETag")
	return &out, nil
}

// PutContractDiscount creates (expectedRevision 0) or replaces a contract
// discount using If-Match CAS revision checking and preserves the response ETag.
func (c *Client) PutContractDiscount(ctx context.Context, spec ContractDiscount, expectedRevision uint64) (*ContractDiscountRecord, error) {
	if err := validateResourceID(spec.ID); err != nil {
		return nil, err
	}
	var out ContractDiscountRecord
	hdr, err := c.doWithResponseHeaders(ctx, http.MethodPut, "/api/v1/usage/discounts/"+url.PathEscape(spec.ID), spec, &out, revisionIfMatch(expectedRevision))
	if err != nil {
		return nil, err
	}
	out.ETag = hdr.Get("ETag")
	return &out, nil
}

// DeleteContractDiscount deletes a contract discount at expectedRevision (> 0).
func (c *Client) DeleteContractDiscount(ctx context.Context, id string, expectedRevision uint64) error {
	if err := validateResourceID(id); err != nil {
		return err
	}
	if expectedRevision == 0 {
		return inputErr("expected revision must be positive")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, "/api/v1/usage/discounts/"+url.PathEscape(id), nil, nil, revisionIfMatch(expectedRevision))
}

// ListLicensedSeats lists tenant licensed seat records. When activeOnly is
// non-nil, only active (true) or inactive (false) seats are requested.
func (c *Client) ListLicensedSeats(ctx context.Context, activeOnly *bool) ([]LicensedSeatRecord, error) {
	q := url.Values{}
	if activeOnly != nil {
		q.Set("active", strconv.FormatBool(*activeOnly))
	}
	var out []LicensedSeatRecord
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/usage/licensed-seats", q), nil, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return []LicensedSeatRecord{}, nil
	}
	return out, nil
}

// BulkPutLicensedSeats creates or replaces up to 20,000 licensed seat records.
func (c *Client) BulkPutLicensedSeats(ctx context.Context, req BulkLicensedSeatsRequest) (*BulkLicensedSeatsResponse, error) {
	var out BulkLicensedSeatsResponse
	if err := c.do(ctx, http.MethodPut, "/api/v1/usage/licensed-seats", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetLicensedSeat fetches one licensed seat record and preserves its ETag.
func (c *Client) GetLicensedSeat(ctx context.Context, id string) (*LicensedSeatRecord, error) {
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	var out LicensedSeatRecord
	hdr, err := c.doWithResponseHeaders(ctx, http.MethodGet, "/api/v1/usage/licensed-seats/"+url.PathEscape(id), nil, &out, nil)
	if err != nil {
		return nil, err
	}
	out.ETag = hdr.Get("ETag")
	return &out, nil
}

// PutLicensedSeat creates or updates one licensed seat using If-Match CAS
// revision checking and preserves the response ETag. If id is empty and
// spec.PrincipalID is set, id is derived via usageledger.SeatResourceID.
func (c *Client) PutLicensedSeat(ctx context.Context, id string, spec LicensedSeat, expectedRevision uint64) (*LicensedSeatRecord, error) {
	if strings.TrimSpace(id) == "" && strings.TrimSpace(spec.PrincipalID) != "" {
		id = usageledger.SeatResourceID(spec.PrincipalID)
	}
	if err := validateResourceID(id); err != nil {
		return nil, err
	}
	var out LicensedSeatRecord
	hdr, err := c.doWithResponseHeaders(ctx, http.MethodPut, "/api/v1/usage/licensed-seats/"+url.PathEscape(id), spec, &out, revisionIfMatch(expectedRevision))
	if err != nil {
		return nil, err
	}
	out.ETag = hdr.Get("ETag")
	return &out, nil
}

// DeleteLicensedSeat deletes a licensed seat at expectedRevision (> 0).
func (c *Client) DeleteLicensedSeat(ctx context.Context, id string, expectedRevision uint64) error {
	if err := validateResourceID(id); err != nil {
		return err
	}
	if expectedRevision == 0 {
		return inputErr("expected revision must be positive")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, "/api/v1/usage/licensed-seats/"+url.PathEscape(id), nil, nil, revisionIfMatch(expectedRevision))
}
