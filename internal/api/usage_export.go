package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	exportFormatCSV        = "csv"
	exportFormatJSONL      = "jsonl"
	exportHeaderStatus     = "X-Aiplex-Export-Status"
	exportHeaderZeroSeats  = "X-Aiplex-Zero-Usage-Seats"
	exportZeroSeatsMissing = "roster_unconfigured"
)

var usageExportParams = append(
	append([]string{}, usageFilterParams...),
	"format", "group", "group_by", "by", "bucket", "merge_sources", "include_zero_usage_seats",
)

// MountFinOps mounts FinOps export, productivity reporting, contract discount
// management, and licensed-seat roster routes under /api/v1/usage.
func (h *UsageHandler) MountFinOps(r chi.Router) {
	r.Get("/export", h.Export)
	r.Post("/productivity", h.PostProductivity)
	r.Route("/discounts", func(r chi.Router) {
		r.Get("/", h.ListDiscounts)
		r.Get("/{id}", h.GetDiscount)
		r.Put("/{id}", h.PutDiscount)
		r.Delete("/{id}", h.DeleteDiscount)
	})
	r.Route("/licensed-seats", func(r chi.Router) {
		r.Get("/", h.ListLicensedSeats)
		r.Put("/", h.PutLicensedSeats)
		r.Get("/{id}", h.GetLicensedSeat)
		r.Put("/{id}", h.PutLicensedSeats)
		r.Delete("/{id}", h.DeleteLicensedSeat)
	})
}

type usageExportOptions struct {
	format           string
	groupFilter      string
	groupBy          []string
	bucket           string
	mergeSources     bool
	includeZeroSeats bool
}

// Export streams tenant usage data in CSV (default) or JSONL format.
// Only undelegated RoleAdmin or RoleFinOpsViewer callers are permitted; all
// other callers are refused with 403 FINOPS_FORBIDDEN.
// GET /api/v1/usage/export
func (h *UsageHandler) Export(w http.ResponseWriter, r *http.Request) {
	tenant, visibility, masked, ok := h.finopsScope(w, r)
	if !ok {
		return
	}
	if visibility != nil {
		Error(w, r, http.StatusForbidden, "FINOPS_FORBIDDEN", "usage export requires the admin or finops_viewer role")
		return
	}
	filter, opts, err := parseUsageExportRequest(r)
	if err != nil {
		usageQueryError(w, r, err.Error())
		return
	}
	if h.rejectFinOpsIdentityFilter(w, r, masked, filter) {
		return
	}
	var payload []byte
	var truncated, rosterConfigured bool
	if len(opts.groupBy) > 0 || opts.bucket != "" {
		payload, truncated, rosterConfigured, err = h.buildGroupedExport(r.Context(), tenant, masked, filter, opts)
	} else {
		payload, truncated, rosterConfigured, err = h.buildRecordExport(r.Context(), tenant, masked, filter, opts)
	}
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	writeUsageExportResponse(w, opts, payload, truncated, rosterConfigured)
}

func parseUsageExportRequest(r *http.Request) (usageledger.Filter, usageExportOptions, error) {
	filter, err := parseUsageFilter(r, usageExportParams)
	if err != nil {
		return usageledger.Filter{}, usageExportOptions{}, err
	}
	q := r.URL.Query()
	opts := usageExportOptions{format: exportFormatCSV}
	switch rawFmt := strings.ToLower(strings.TrimSpace(q.Get("format"))); rawFmt {
	case "", exportFormatCSV:
		opts.format = exportFormatCSV
	case exportFormatJSONL:
		opts.format = exportFormatJSONL
	default:
		return filter, opts, errors.New("format must be csv or jsonl")
	}
	if err := parseExportGroupingOptions(q, filter, &opts); err != nil {
		return filter, opts, err
	}
	return filter, opts, nil
}

func parseExportGroupingOptions(q map[string][]string, filter usageledger.Filter, opts *usageExportOptions) error {
	get := func(k string) string {
		if vals := q[k]; len(vals) > 0 {
			return vals[0]
		}
		return ""
	}
	opts.groupFilter = strings.TrimSpace(get("group"))
	if opts.groupFilter != "" && !usageledger.ValidCallerGroup(opts.groupFilter) {
		return errors.New("group must be bounded printable text")
	}
	rawGroupBy, rawBy := get("group_by"), get("by")
	if rawGroupBy != "" && rawBy != "" && rawGroupBy != rawBy {
		return errors.New("specify group_by or by, not conflicting values")
	}
	if rawGroupBy == "" {
		rawGroupBy = rawBy
	}
	groupBy, err := usageledger.ParseGroupBy(rawGroupBy)
	if err != nil {
		return errors.New("group_by must be a comma-separated subset of " + strings.Join(usageledger.GroupByFields, ",") + " or tag:<key>")
	}
	opts.groupBy = groupBy
	opts.bucket = get("bucket")
	if usageledger.ValidateBucket(opts.bucket) != nil {
		return errors.New("bucket must be hour or day")
	}
	switch get("merge_sources") {
	case "", "false":
	case "true":
		if filter.Source != "" {
			return errors.New("merge_sources applies only without a source filter")
		}
		opts.mergeSources = true
	default:
		return errors.New("merge_sources must be true or false")
	}
	switch get("include_zero_usage_seats") {
	case "", "false":
	case "true":
		opts.includeZeroSeats = true
	default:
		return errors.New("include_zero_usage_seats must be true or false")
	}
	return nil
}

func writeUsageExportResponse(w http.ResponseWriter, opts usageExportOptions, payload []byte, truncated, rosterConfigured bool) {
	status := "complete"
	if truncated {
		status = "truncated"
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set(exportHeaderStatus, status)
	if opts.includeZeroSeats && !rosterConfigured {
		w.Header().Set(exportHeaderZeroSeats, exportZeroSeatsMissing)
	}
	if opts.format == exportFormatJSONL {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="aiplex-usage-export.jsonl"`)
	} else {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="aiplex-usage-export.csv"`)
	}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(payload); err != nil {
		return
	}
}

type exportRecordRow struct {
	RecordID          string `json:"record_id,omitempty"`
	StartedAt         string `json:"started_at,omitempty"`
	FinishedAt        string `json:"finished_at,omitempty"`
	Plane             string `json:"plane,omitempty"`
	Provider          string `json:"provider,omitempty"`
	ResourceID        string `json:"resource_id,omitempty"`
	Operation         string `json:"operation,omitempty"`
	ModelID           string `json:"model_id,omitempty"`
	ToolName          string `json:"tool_name,omitempty"`
	SkillName         string `json:"skill_name,omitempty"`
	AccessPointID     string `json:"access_point_id,omitempty"`
	CallerKind        string `json:"caller_kind,omitempty"`
	PrincipalID       string `json:"principal_id,omitempty"`
	PrincipalDisplay  string `json:"principal_display,omitempty"`
	ActorID           string `json:"actor_id,omitempty"`
	ActorDisplay      string `json:"actor_display,omitempty"`
	BillingTier       string `json:"billing_tier,omitempty"`
	WorkflowLoop      string `json:"workflow_loop,omitempty"`
	ActorOrigin       string `json:"actor_origin,omitempty"`
	Status            string `json:"status,omitempty"`
	Source            string `json:"source,omitempty"`
	Requests          int64  `json:"requests"`
	InputTokens       *int64 `json:"input_tokens,omitempty"`
	OutputTokens      *int64 `json:"output_tokens,omitempty"`
	CacheReadTokens   *int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens  *int64 `json:"cache_write_tokens,omitempty"`
	ReasoningTokens   *int64 `json:"reasoning_tokens,omitempty"`
	TotalTokens       *int64 `json:"total_tokens,omitempty"`
	CostBasis         string `json:"cost_basis,omitempty"`
	CostCurrency      string `json:"cost_currency,omitempty"`
	CostAmountDecimal string `json:"cost_amount_decimal,omitempty"`
	GrossCostUSD      string `json:"gross_cost_usd,omitempty"`
	NetCostUSD        string `json:"net_cost_usd,omitempty"`
	DiscountID        string `json:"discount_id,omitempty"`
	DiscountPct       string `json:"discount_pct,omitempty"`
	ToolCallsAccepted *int64 `json:"tool_calls_accepted,omitempty"`
	ToolCallsModified *int64 `json:"tool_calls_modified,omitempty"`
	ToolCallsRejected *int64 `json:"tool_calls_rejected,omitempty"`
	PRCorrelationID   string `json:"pr_correlation_id,omitempty"`
	PRState           string `json:"pr_state,omitempty"`
	ZeroUsageSeat     bool   `json:"zero_usage_seat,omitempty"`
	LicenseTier       string `json:"license_tier,omitempty"`
}

func (h *UsageHandler) buildRecordExport(ctx context.Context, tenant string, masked bool, filter usageledger.Filter, opts usageExportOptions) ([]byte, bool, bool, error) {
	records, truncated, err := h.scanExportRecords(ctx, tenant, filter, opts.groupFilter)
	if err != nil {
		return nil, false, false, err
	}
	seenPrincipals := make(map[string]struct{}, len(records))
	rows := make([]exportRecordRow, 0, len(records))
	for _, rec := range records {
		if rec.PrincipalID != "" {
			seenPrincipals[rec.PrincipalID] = struct{}{}
		}
		if masked {
			rec = rec.Clone()
			h.maskRecord(tenant, &rec)
		}
		rows = append(rows, recordToExportRow(rec))
	}
	rosterConfigured := false
	if opts.includeZeroSeats {
		var seatRows []exportRecordRow
		seatRows, rosterConfigured, err = h.zeroUsageSeatRecordRows(ctx, tenant, masked, opts.groupFilter, seenPrincipals)
		if err != nil {
			return nil, false, false, err
		}
		rows = append(rows, seatRows...)
	}
	var payload []byte
	if opts.format == exportFormatJSONL {
		payload, err = encodeRecordExportJSONL(rows)
	} else {
		payload, err = encodeRecordExportCSV(rows)
	}
	return payload, truncated, rosterConfigured, err
}

func (h *UsageHandler) scanExportRecords(ctx context.Context, tenant string, filter usageledger.Filter, groupFilter string) ([]usageledger.Record, bool, error) {
	var out []usageledger.Record
	cursor := ""
	examined := 0
	for pageNum := 0; pageNum < usageledger.MaxSummaryPages; pageNum++ {
		page, err := h.Ledger.List(ctx, tenant, usageledger.Query{Filter: filter, Limit: usageledger.MaxLimit, Cursor: cursor})
		if err != nil {
			return nil, false, err
		}
		for _, rec := range page.Records {
			examined++
			if examined > usageledger.MaxSummaryScanned {
				return out, true, nil
			}
			if rec.TenantID != tenant || !filter.Matches(rec) {
				continue
			}
			if groupFilter != "" && !matchesCallerGroup(rec.CallerGroups, groupFilter) {
				continue
			}
			if len(out) >= usageledger.MaxSummaryRecords {
				return out, true, nil
			}
			out = append(out, rec)
		}
		if page.NextCursor == "" {
			return out, false, nil
		}
		if page.NextCursor == cursor {
			return out, true, nil
		}
		cursor = page.NextCursor
	}
	return out, true, nil
}

func recordToExportRow(rec usageledger.Record) exportRecordRow {
	row := exportRecordRow{
		RecordID:         rec.ID,
		StartedAt:        rec.StartedAt.UTC().Format(time.RFC3339Nano),
		FinishedAt:       rec.FinishedAt.UTC().Format(time.RFC3339Nano),
		Plane:            rec.Plane,
		Provider:         rec.Provider,
		ResourceID:       rec.ResourceID,
		Operation:        rec.Operation,
		ModelID:          rec.ModelID,
		ToolName:         rec.ToolName,
		SkillName:        rec.SkillName,
		AccessPointID:    rec.AccessPointID,
		CallerKind:       rec.CallerKind,
		PrincipalID:      rec.PrincipalID,
		PrincipalDisplay: rec.PrincipalDisplay,
		ActorID:          rec.ActorID,
		ActorDisplay:     rec.ActorDisplay,
		BillingTier:      rec.EffectiveBillingTier(),
		WorkflowLoop:     rec.EffectiveWorkflowLoop(),
		ActorOrigin:      rec.EffectiveActorOrigin(),
		Status:           rec.Status,
		Source:           rec.Source,
		Requests:         rec.Requests,
		CostBasis:        rec.Cost.Basis,
		CostCurrency:     rec.Cost.Currency,
		GrossCostUSD:     rec.GrossCostUSD,
		NetCostUSD:       rec.NetCostUSD,
		DiscountID:       rec.DiscountID,
		DiscountPct:      rec.DiscountPct,
	}
	if rec.Cost.Basis != "" && rec.Cost.Basis != usageledger.BasisUnknown {
		if dec, ok := usageledger.DecimalString(rec.Cost.Amount, rec.Cost.Scale); ok {
			row.CostAmountDecimal = dec
		}
	}
	if rec.Usage != nil {
		row.InputTokens = rec.Usage.InputTokens
		row.OutputTokens = rec.Usage.OutputTokens
		row.CacheReadTokens = rec.Usage.CacheReadTokens
		row.CacheWriteTokens = rec.Usage.CacheWriteTokens
		row.ReasoningTokens = rec.Usage.ReasoningTokens
		row.TotalTokens = rec.Usage.TotalTokens
	}
	if rec.Productivity != nil {
		row.ToolCallsAccepted = rec.Productivity.ToolCallsAccepted
		row.ToolCallsModified = rec.Productivity.ToolCallsModified
		row.ToolCallsRejected = rec.Productivity.ToolCallsRejected
		row.PRCorrelationID = rec.Productivity.PRCorrelationID
		row.PRState = rec.Productivity.PRState
	}
	return row
}

var exportRecordCSVHeaders = []string{
	"record_id", "started_at", "finished_at", "plane", "provider", "resource_id",
	"operation", "model_id", "tool_name", "skill_name", "access_point_id", "caller_kind",
	"principal_id", "principal_display", "actor_id", "actor_display",
	"billing_tier", "workflow_loop", "actor_origin", "status", "source", "requests",
	"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens",
	"reasoning_tokens", "total_tokens", "cost_basis", "cost_currency", "cost_amount_decimal",
	"gross_cost_usd", "net_cost_usd", "discount_id", "discount_pct",
	"tool_calls_accepted", "tool_calls_modified", "tool_calls_rejected",
	"pr_correlation_id", "pr_state", "zero_usage_seat", "license_tier",
}

func encodeRecordExportCSV(rows []exportRecordRow) ([]byte, error) {
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	if err := cw.Write(exportRecordCSVHeaders); err != nil {
		return nil, err
	}
	for _, r := range rows {
		cells := []string{
			r.RecordID, r.StartedAt, r.FinishedAt, r.Plane, r.Provider, r.ResourceID,
			r.Operation, r.ModelID, r.ToolName, r.SkillName, r.AccessPointID, r.CallerKind,
			r.PrincipalID, r.PrincipalDisplay, r.ActorID, r.ActorDisplay,
			r.BillingTier, r.WorkflowLoop, r.ActorOrigin, r.Status, r.Source, strconv.FormatInt(r.Requests, 10),
			formatOptInt64(r.InputTokens), formatOptInt64(r.OutputTokens), formatOptInt64(r.CacheReadTokens),
			formatOptInt64(r.CacheWriteTokens), formatOptInt64(r.ReasoningTokens), formatOptInt64(r.TotalTokens),
			r.CostBasis, r.CostCurrency, r.CostAmountDecimal, r.GrossCostUSD, r.NetCostUSD, r.DiscountID, r.DiscountPct,
			formatOptInt64(r.ToolCallsAccepted), formatOptInt64(r.ToolCallsModified), formatOptInt64(r.ToolCallsRejected),
			r.PRCorrelationID, r.PRState, strconv.FormatBool(r.ZeroUsageSeat), r.LicenseTier,
		}
		if err := writeNeutralizedCSVRow(cw, cells); err != nil {
			return nil, err
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodeRecordExportJSONL(rows []exportRecordRow) ([]byte, error) {
	var buf bytes.Buffer
	for _, r := range rows {
		line, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		if _, err := buf.Write(line); err != nil {
			return nil, err
		}
		if err := buf.WriteByte('\n'); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

type exportGroupRow struct {
	Key                     map[string]string                `json:"key"`
	BucketStart             *time.Time                       `json:"bucket_start,omitempty"`
	Records                 int64                            `json:"records"`
	Requests                int64                            `json:"requests"`
	Errors                  int64                            `json:"errors"`
	Denied                  int64                            `json:"denied"`
	DistinctPrincipals      int                              `json:"distinct_principals"`
	Tokens                  map[string]int64                 `json:"tokens,omitempty"`
	TokensUnknown           map[string]int64                 `json:"tokens_unknown,omitempty"`
	GrossCostUSD            string                           `json:"gross_cost_usd,omitempty"`
	NetCostUSD              string                           `json:"net_cost_usd,omitempty"`
	UnknownGrossCostRecords int64                            `json:"unknown_gross_cost_records,omitempty"`
	UnknownNetCostRecords   int64                            `json:"unknown_net_cost_records,omitempty"`
	Productivity            *usageledger.SummaryProductivity `json:"productivity,omitempty"`
	ZeroUsageSeat           bool                             `json:"zero_usage_seat,omitempty"`
	LicenseTier             string                           `json:"license_tier,omitempty"`
}

func (h *UsageHandler) buildGroupedExport(ctx context.Context, tenant string, masked bool, filter usageledger.Filter, opts usageExportOptions) ([]byte, bool, bool, error) {
	store := h.Ledger
	if opts.groupFilter != "" {
		store = &groupFilteredLedgerStore{inner: h.Ledger, group: opts.groupFilter}
	}
	query := usageledger.SummaryQuery{
		Filter:       filter,
		GroupBy:      opts.groupBy,
		Bucket:       opts.bucket,
		MergeSources: opts.mergeSources,
		WriteLoss:    h.WriteLoss,
	}
	summary, err := usageledger.Summarize(ctx, store, tenant, query)
	if err != nil {
		return nil, false, false, err
	}
	if masked {
		h.maskSummary(tenant, &summary)
	}
	seenPrincipals := map[string]struct{}{}
	rows := make([]exportGroupRow, 0, len(summary.Groups))
	for _, g := range summary.Groups {
		if pid := g.Key["principal_id"]; pid != "" {
			seenPrincipals[pid] = struct{}{}
		}
		rows = append(rows, exportGroupRow{
			Key:                     g.Key,
			BucketStart:             g.BucketStart,
			Records:                 g.Records,
			Requests:                g.Requests,
			Errors:                  g.Errors,
			Denied:                  g.Denied,
			DistinctPrincipals:      g.DistinctPrincipals,
			Tokens:                  g.Tokens,
			TokensUnknown:           g.TokensUnknown,
			GrossCostUSD:            g.GrossCostUSD,
			NetCostUSD:              g.NetCostUSD,
			UnknownGrossCostRecords: g.UnknownGrossCostRecords,
			UnknownNetCostRecords:   g.UnknownNetCostRecords,
			Productivity:            g.Productivity,
		})
	}
	groupCols := append([]string(nil), summary.GroupBy...)
	rosterConfigured := false
	if opts.includeZeroSeats {
		if !containsStringValue(summary.GroupBy, "principal_id") {
			seenPrincipals, err = h.collectSeenPrincipals(ctx, tenant, masked, filter, opts.groupFilter)
			if err != nil {
				return nil, false, false, err
			}
		}
		var seatRows []exportGroupRow
		seatRows, rosterConfigured, err = h.zeroUsageSeatGroupRows(ctx, tenant, masked, opts.groupFilter, seenPrincipals)
		if err != nil {
			return nil, false, false, err
		}
		if len(seatRows) > 0 && !containsStringValue(groupCols, "principal_id") {
			groupCols = append(groupCols, "principal_id")
		}
		rows = append(rows, seatRows...)
	}
	var payload []byte
	if opts.format == exportFormatJSONL {
		payload, err = encodeGroupExportJSONL(rows)
	} else {
		payload, err = encodeGroupExportCSV(rows, groupCols, opts.bucket != "")
	}
	return payload, summary.Truncated, rosterConfigured, err
}

func (h *UsageHandler) collectSeenPrincipals(ctx context.Context, tenant string, masked bool, filter usageledger.Filter, groupFilter string) (map[string]struct{}, error) {
	recs, _, err := h.scanExportRecords(ctx, tenant, filter, groupFilter)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(recs))
	for _, rec := range recs {
		if rec.PrincipalID == "" {
			continue
		}
		pid := rec.PrincipalID
		if masked {
			pid = h.pseudonymizeID(tenant, pid)
		}
		seen[pid] = struct{}{}
	}
	return seen, nil
}

func encodeGroupExportCSV(rows []exportGroupRow, groupCols []string, hasBucket bool) ([]byte, error) {
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	headers := make([]string, 0, len(groupCols)+22)
	if hasBucket {
		headers = append(headers, "bucket_start")
	}
	headers = append(headers, groupCols...)
	headers = append(headers,
		"records", "requests", "errors", "denied", "distinct_principals",
		"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "reasoning_tokens", "total_tokens",
		"gross_cost_usd", "net_cost_usd", "unknown_gross_cost_records", "unknown_net_cost_records",
		"tool_calls_accepted", "tool_calls_modified", "tool_calls_rejected", "pr_correlated_events", "tool_acceptance_rate",
		"zero_usage_seat", "license_tier",
	)
	if err := cw.Write(headers); err != nil {
		return nil, err
	}
	for _, r := range rows {
		cells := formatGroupExportCSVRow(r, groupCols, hasBucket)
		if err := writeNeutralizedCSVRow(cw, cells); err != nil {
			return nil, err
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func formatGroupTokenCell(r exportGroupRow, counter string) string {
	if r.Records > 0 && r.TokensUnknown[counter] == r.Records {
		return ""
	}
	return strconv.FormatInt(r.Tokens[counter], 10)
}

func formatGroupExportCSVRow(r exportGroupRow, groupCols []string, hasBucket bool) []string {
	cells := make([]string, 0, len(groupCols)+22)
	if hasBucket {
		if r.BucketStart != nil {
			cells = append(cells, r.BucketStart.UTC().Format(time.RFC3339))
		} else {
			cells = append(cells, "")
		}
	}
	for _, col := range groupCols {
		cells = append(cells, r.Key[col])
	}
	cells = append(cells,
		strconv.FormatInt(r.Records, 10),
		strconv.FormatInt(r.Requests, 10),
		strconv.FormatInt(r.Errors, 10),
		strconv.FormatInt(r.Denied, 10),
		strconv.Itoa(r.DistinctPrincipals),
		formatGroupTokenCell(r, usageledger.CounterInput),
		formatGroupTokenCell(r, usageledger.CounterOutput),
		formatGroupTokenCell(r, usageledger.CounterCacheRead),
		formatGroupTokenCell(r, usageledger.CounterCacheWrite),
		formatGroupTokenCell(r, usageledger.CounterReasoning),
		formatGroupTokenCell(r, usageledger.CounterTotal),
		r.GrossCostUSD,
		r.NetCostUSD,
		strconv.FormatInt(r.UnknownGrossCostRecords, 10),
		strconv.FormatInt(r.UnknownNetCostRecords, 10),
	)
	if r.Productivity != nil {
		rate := ""
		if r.Productivity.ToolAcceptanceRate != nil {
			rate = strconv.FormatFloat(*r.Productivity.ToolAcceptanceRate, 'f', 6, 64)
		}
		cells = append(cells,
			strconv.FormatInt(r.Productivity.ToolCallsAccepted, 10),
			strconv.FormatInt(r.Productivity.ToolCallsModified, 10),
			strconv.FormatInt(r.Productivity.ToolCallsRejected, 10),
			strconv.FormatInt(r.Productivity.PRCorrelatedEvents, 10),
			rate,
		)
	} else {
		cells = append(cells, "", "", "", "", "")
	}
	cells = append(cells, strconv.FormatBool(r.ZeroUsageSeat), r.LicenseTier)
	return cells
}

func encodeGroupExportJSONL(rows []exportGroupRow) ([]byte, error) {
	var buf bytes.Buffer
	for _, r := range rows {
		line, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		if _, err := buf.Write(line); err != nil {
			return nil, err
		}
		if err := buf.WriteByte('\n'); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

func (h *UsageHandler) loadActiveLicensedSeats(ctx context.Context, tenant, groupFilter string) ([]usageledger.LicensedSeat, bool, error) {
	if h.Store == nil {
		return nil, false, nil
	}
	recs, err := h.Store.List(ctx, tenant, usageledger.KindLicensedSeat)
	if err != nil {
		return nil, false, err
	}
	if len(recs) == 0 {
		return nil, false, nil
	}
	seats := make([]usageledger.LicensedSeat, 0, len(recs))
	for _, rec := range recs {
		if rec.TenantID != tenant || rec.Kind != usageledger.KindLicensedSeat {
			continue
		}
		seat, derr := usageledger.DecodeLicensedSeat(rec.ID, rec.Spec)
		if derr != nil || !seat.Active {
			continue
		}
		if groupFilter != "" && !matchesCallerGroup(seat.Groups, groupFilter) {
			continue
		}
		seats = append(seats, seat)
	}
	return seats, true, nil
}

func (h *UsageHandler) zeroUsageSeatRecordRows(ctx context.Context, tenant string, masked bool, groupFilter string, seenRaw map[string]struct{}) ([]exportRecordRow, bool, error) {
	seats, configured, err := h.loadActiveLicensedSeats(ctx, tenant, groupFilter)
	if err != nil || !configured {
		return nil, configured, err
	}
	rows := make([]exportRecordRow, 0, len(seats))
	for _, seat := range seats {
		if _, used := seenRaw[seat.PrincipalID]; used {
			continue
		}
		pid := seat.PrincipalID
		display := seat.DisplayName
		if masked {
			pid = h.pseudonymizeID(tenant, pid)
			display = ""
		}
		rows = append(rows, exportRecordRow{
			PrincipalID:      pid,
			PrincipalDisplay: display,
			Requests:         0,
			ZeroUsageSeat:    true,
			LicenseTier:      seat.LicenseTier,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].PrincipalID < rows[j].PrincipalID })
	return rows, true, nil
}

func (h *UsageHandler) zeroUsageSeatGroupRows(ctx context.Context, tenant string, masked bool, groupFilter string, seenKeys map[string]struct{}) ([]exportGroupRow, bool, error) {
	seats, configured, err := h.loadActiveLicensedSeats(ctx, tenant, groupFilter)
	if err != nil || !configured {
		return nil, configured, err
	}
	rows := make([]exportGroupRow, 0, len(seats))
	for _, seat := range seats {
		pid := seat.PrincipalID
		if masked {
			pid = h.pseudonymizeID(tenant, pid)
		}
		if _, used := seenKeys[pid]; used {
			continue
		}
		rows = append(rows, exportGroupRow{
			Key:           map[string]string{"principal_id": pid},
			Records:       0,
			Requests:      0,
			ZeroUsageSeat: true,
			LicenseTier:   seat.LicenseTier,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Key["principal_id"] < rows[j].Key["principal_id"] })
	return rows, true, nil
}

// neutralizeCSVCell prevents spreadsheet formula injection by prefixing cells
// whose leading character (or first non-space character) is one of =, +, -, @, \t, or \r.
func neutralizeCSVCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	if trimmed := strings.TrimLeft(s, " "); len(trimmed) > 0 {
		switch trimmed[0] {
		case '=', '+', '-', '@', '\t', '\r':
			return "'" + s
		}
	}
	return s
}

func writeNeutralizedCSVRow(cw *csv.Writer, cells []string) error {
	safe := make([]string, len(cells))
	for i, cell := range cells {
		safe[i] = neutralizeCSVCell(cell)
	}
	return cw.Write(safe)
}

func formatOptInt64(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

func matchesCallerGroup(groups []string, want string) bool {
	if len(groups) == 0 || want == "" {
		return false
	}
	qualified := sharing.IsSourceQualifiedGroup(want)
	for _, g := range groups {
		if g == want {
			return true
		}
		if !qualified && sharing.StripGroupSource(g) == want {
			return true
		}
	}
	return false
}

func containsStringValue(items []string, target string) bool {
	for _, s := range items {
		if s == target {
			return true
		}
	}
	return false
}

type groupFilteredLedgerStore struct {
	inner usageledger.Store
	group string
}

func (s *groupFilteredLedgerStore) Append(ctx context.Context, r usageledger.Record) error {
	return fmt.Errorf("read-only export store")
}

func (s *groupFilteredLedgerStore) Get(ctx context.Context, tenant, id string) (usageledger.Record, error) {
	rec, err := s.inner.Get(ctx, tenant, id)
	if err != nil {
		return rec, err
	}
	if !matchesCallerGroup(rec.CallerGroups, s.group) {
		return usageledger.Record{}, usageledger.ErrNotFound
	}
	return rec, nil
}

func (s *groupFilteredLedgerStore) List(ctx context.Context, tenant string, q usageledger.Query) (usageledger.Page, error) {
	page, err := s.inner.List(ctx, tenant, q)
	if err != nil {
		return usageledger.Page{}, err
	}
	filtered := make([]usageledger.Record, 0, len(page.Records))
	for _, rec := range page.Records {
		if matchesCallerGroup(rec.CallerGroups, s.group) {
			filtered = append(filtered, rec)
		}
	}
	page.Records = filtered
	return page, nil
}
