package billingreconcile

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Request is one reconciliation: the export table, the window and how the
// two sides are compared.
type Request struct {
	Table Table
	// JobProject runs the query; the table's project when empty.
	JobProject string
	// Service is the Cloud Billing service description of the unattributed
	// bucket (DefaultService when empty).
	Service string
	// Provider is the ledger provider of the compared records.
	Provider  string
	Since     time.Time
	Until     time.Time
	Tolerance Tolerance
	Compare   string
	// Now decides which days are incomplete.
	Now time.Time
}

// Summarizer reads the usage summary of managed model records of provider in
// [since, until), grouped by access_point_id and resource_id in day buckets.
// The CLI reads it through the API; the API reads its own ledger.
type Summarizer func(ctx context.Context, provider string, since, until time.Time) (*usageledger.Summary, error)

// SummaryQuery is the usage summary query a Summarizer runs.
func SummaryQuery(provider string, since, until time.Time) usageledger.SummaryQuery {
	return usageledger.SummaryQuery{
		Filter:  usageledger.Filter{Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged, Provider: provider, Since: since, Until: until},
		GroupBy: []string{"access_point_id", "resource_id"},
		Bucket:  usageledger.BucketDay,
	}
}

// RunReport is what `aiplex usage reconcile -o json` prints and what
// POST /api/v1/billing/reconcile answers.
type RunReport struct {
	Table      string `json:"table"`
	JobProject string `json:"job_project"`
	Service    string `json:"service"`
	Provider   string `json:"provider"`
	Since      string `json:"since"`
	Until      string `json:"until"`
	*Report
	LedgerRecordsScanned int64 `json:"ledger_records_scanned"`
}

// ErrSummary marks a failure to read the usage summary (as opposed to the
// billing export).
var ErrSummary = errors.New("usage summary")

// ErrSummaryTruncated is returned when the usage summary was truncated: the
// AIPlex totals would be low, so nothing is compared.
var ErrSummaryTruncated = errors.New("the usage summary was truncated, so AIPlex totals would be low; narrow the window")

// Run queries the export, reads the ledger summary and compares them. Known
// ledger write failures fail the report (they make AIPlex totals low); a
// truncated summary is an error.
func Run(ctx context.Context, bq *Client, summarize Summarizer, req Request) (RunReport, error) {
	if req.Service == "" {
		req.Service = DefaultService
	}
	if req.JobProject == "" {
		req.JobProject = req.Table.Project
	}
	if req.Provider == "" {
		return RunReport{}, errors.New("a provider is required")
	}
	if !req.Since.Before(req.Until) {
		return RunReport{}, errors.New("the window must start before it ends")
	}
	billed, err := bq.Run(ctx, req.JobProject, BuildQuery(req.Table, Window{Since: req.Since, Until: req.Until}, req.Service))
	if err != nil {
		return RunReport{}, err
	}
	summary, err := summarize(ctx, req.Provider, req.Since, req.Until)
	if err != nil {
		return RunReport{}, fmt.Errorf("%w: %w", ErrSummary, err)
	}
	if summary.Truncated {
		return RunReport{}, ErrSummaryTruncated
	}
	rep, err := Compare(billed, summary.Groups, Options{Tolerance: req.Tolerance, Compare: req.Compare, Now: req.Now})
	if err != nil {
		return RunReport{}, err
	}
	if c := summary.Completeness; c != nil && c.KnownWriteFailures > 0 {
		rep.Failures++
		rep.OK = false
		rep.Notes = append(rep.Notes, fmt.Sprintf("The usage ledger reports %d known write failures; AIPlex totals may be low.", c.KnownWriteFailures))
	}
	t := req.Table
	return RunReport{
		Table: t.Project + "." + t.Dataset + "." + t.Name, JobProject: req.JobProject, Service: req.Service, Provider: req.Provider,
		Since: req.Since.UTC().Format(time.RFC3339), Until: req.Until.UTC().Format(time.RFC3339), Report: rep, LedgerRecordsScanned: summary.RecordsScanned,
	}, nil
}
