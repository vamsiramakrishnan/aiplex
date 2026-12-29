package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/billingreconcile"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Replaced in tests.
var (
	reconcileNow      = time.Now
	reconcileBigQuery = func(ctx context.Context, endpoint string) (*billingreconcile.Client, error) {
		return billingreconcile.NewClient(ctx, endpoint)
	}
)

// usageReconcileReport is what -o json prints.
type usageReconcileReport struct {
	Table      string `json:"table"`
	JobProject string `json:"job_project"`
	Service    string `json:"service"`
	Provider   string `json:"provider"`
	Since      string `json:"since"`
	Until      string `json:"until"`
	*billingreconcile.Report
	LedgerRecordsScanned int64 `json:"ledger_records_scanned"`
}

func usageReconcileCmd() *cobra.Command {
	var table, jobProject, since, until, tolerance, compare, service, provider, endpoint string
	var maxBytes int64
	cmd := &cobra.Command{
		Use:   "reconcile",
		Short: "Compare the usage ledger with the Cloud Billing export in BigQuery, per day",
		Long: `Compare AIPlex's cost with Google Cloud Billing, per UTC day, access point and
surface. The billing side is the Cloud Billing export (standard or detailed) in
BigQuery, grouped by the labels aiplex_access_point and aiplex_surface that
AIPlex stamps on Vertex AI pay-as-you-go requests. The AIPlex side is the usage
summary of managed model records (plane llmplex, provider --provider) grouped
by access point and surface in day buckets.

The export is read with BigQuery jobs.query using Application Default
Credentials (gcloud auth application-default login). The window and every
other value are query parameters; the table name is checked strictly.

Each row shows the billed amount (gross cost, or cost plus credits with
--compare net), AIPlex's settled plus estimated cost, how many AIPlex records
have unknown cost (never counted as zero), the difference and a status:
ok, outside_tolerance, unverified (AIPlex has unknown-cost records there),
currency_mismatch (amounts are never converted) or incomplete. The export lags
24 to 48 hours, so today and yesterday (UTC) are incomplete and never fail the
run. Export cost of the service without AIPlex labels is shown as unattributed
and not compared.

The command exits 1 when any complete row is not ok, so it can run from cron or
CI. It also fails when the ledger summary was truncated or reports lost writes.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if table == "" {
				return usageError("--bigquery-table is required", "Give the billing export table as project.dataset.table.")
			}
			tbl, err := billingreconcile.ParseTable(table)
			if err != nil {
				return usageError(err.Error())
			}
			if jobProject == "" {
				jobProject = tbl.Project
			}
			tol, err := billingreconcile.ParseTolerance(tolerance)
			if err != nil {
				return usageError(err.Error())
			}
			if compare != billingreconcile.CompareGross && compare != billingreconcile.CompareNet {
				return usageError("--compare must be gross or net")
			}
			if service == "" || provider == "" {
				return usageError("--service and --provider must not be empty")
			}
			now := reconcileNow().UTC()
			from, to, err := reconcileWindow(since, until, now)
			if err != nil {
				return err
			}
			bq, err := reconcileBigQuery(cmd.Context(), endpoint)
			if err != nil {
				return fmt.Errorf("usage reconcile: %w", err)
			}
			if maxBytes > 0 {
				bq.MaximumBytesBilled = maxBytes
			}
			billed, err := bq.Run(cmd.Context(), jobProject, billingreconcile.BuildQuery(tbl, billingreconcile.Window{Since: from, Until: to}, service))
			if err != nil {
				return fmt.Errorf("usage reconcile: %w", err)
			}
			summary, err := newClient().SummarizeUsage(cmd.Context(), aiplex.UsageSummaryQuery{
				UsageFilter: aiplex.UsageFilter{Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged, Provider: provider, Since: from, Until: to},
				GroupBy:     []string{"access_point_id", "resource_id"},
				Bucket:      usageledger.BucketDay,
			})
			if err != nil {
				return fmt.Errorf("usage reconcile: usage summary: %w", err)
			}
			if summary.Truncated {
				return fmt.Errorf("usage reconcile: the usage summary was truncated, so AIPlex totals would be low; narrow the window with --since/--until")
			}
			rep, err := billingreconcile.Compare(billed, summary.Groups, billingreconcile.Options{Tolerance: tol, Compare: compare, Now: now})
			if err != nil {
				return fmt.Errorf("usage reconcile: %w", err)
			}
			if c := summary.Completeness; c != nil && c.KnownWriteFailures > 0 {
				rep.Failures++
				rep.OK = false
				rep.Notes = append(rep.Notes, fmt.Sprintf("The usage ledger reports %d known write failures; AIPlex totals may be low.", c.KnownWriteFailures))
			}
			out := usageReconcileReport{
				Table: tbl.Project + "." + tbl.Dataset + "." + tbl.Name, JobProject: jobProject, Service: service, Provider: provider,
				Since: from.Format(time.RFC3339), Until: to.Format(time.RFC3339), Report: rep, LedgerRecordsScanned: summary.RecordsScanned,
			}
			if usageMachineOutput() {
				usagePrint(out)
			} else {
				renderReconcile(out)
			}
			if !rep.OK {
				return newCLIError(exitError, fmt.Sprintf("%d complete rows do not reconcile", rep.Failures), "Rows marked outside_tolerance, unverified or currency_mismatch need a look; see the NOTE column.")
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&table, "bigquery-table", "", "Cloud Billing export table: project.dataset.table")
	fl.StringVar(&jobProject, "job-project", "", "Project that runs the query job (default: the table's project)")
	fl.StringVar(&since, "since", "72h", "Start of window: duration like 72h, 7d, or an RFC3339 time")
	fl.StringVar(&until, "until", "", "End of window (exclusive): duration ago like 24h, or an RFC3339 time (default: now)")
	fl.StringVar(&tolerance, "tolerance", "2%", "Allowed difference: a percentage of the billed amount (2%) or an amount in the row's currency (0.50)")
	fl.StringVar(&compare, "compare", billingreconcile.CompareGross, "Billed amount to compare: gross (cost before credits) or net (cost plus credits)")
	fl.StringVar(&service, "service", billingreconcile.DefaultService, "Cloud Billing service description whose unlabelled rows are reported as unattributed")
	fl.StringVar(&provider, "provider", "google", "Ledger provider of the compared records")
	fl.Int64Var(&maxBytes, "maximum-bytes-billed", 0, "Refuse the query if it would bill more bytes than this (0: no limit)")
	fl.StringVar(&endpoint, "bigquery-endpoint", "", "Replace the BigQuery REST endpoint (https, or http on a loopback host for tests)")
	return cmd
}

// reconcileWindow reads --since and --until against now.
func reconcileWindow(since, until string, now time.Time) (from, to time.Time, err error) {
	from, err = parseUsageTime(since, now)
	if err != nil || from.IsZero() {
		return time.Time{}, time.Time{}, usageError("--since must be a duration like 72h or an RFC3339 time")
	}
	to = now
	if until != "" {
		if to, err = parseUsageTime(until, now); err != nil {
			return time.Time{}, time.Time{}, usageError("--until: " + err.Error())
		}
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, usageError("--since must be before --until")
	}
	return from, to, nil
}

func renderReconcile(r usageReconcileReport) {
	fmt.Printf("Billing export %s, %s to %s, compared %s with tolerance %s.\n\n", r.Table, r.Since, r.Until, r.Compare, r.Tolerance)
	if len(r.Rows) == 0 {
		fmt.Println("No labelled billing rows and no AIPlex records in the window.")
	} else {
		t := newTable(col("DAY"), keyCol("ACCESS POINT"), keyCol("SURFACE"), col("CUR"), col("BILLED"), col("AIPLEX"), col("UNKNOWN"), col("DIFF"), col("STATUS"), wideCol("CREDITS"), wideCol("SETTLED"), wideCol("ESTIMATED"), wideCol("NOTE"))
		for _, row := range r.Rows {
			t.add(row.Day, usageDash(row.AccessPoint), usageDash(row.Surface), usageDash(row.Currency), row.Billed, row.AIPlexCost,
				fmt.Sprint(row.AIPlexUnknownCostRecords), row.Difference, row.Status, row.BilledCredits, row.AIPlexSettled, row.AIPlexEstimated, usageDash(row.Note))
		}
		t.render(os.Stdout)
	}
	if len(r.Totals) > 0 {
		fmt.Println()
		t := newTable(col("CUR"), col("BILLED"), col("AIPLEX"), col("DIFF"), col("UNKNOWN"), col("UNATTRIBUTED"), col("INCLUDES"))
		for _, tot := range r.Totals {
			inc := "-"
			switch {
			case tot.IncludesUnknown && tot.IncludesIncomplete:
				inc = "unknown cost, incomplete days"
			case tot.IncludesUnknown:
				inc = "unknown cost"
			case tot.IncludesIncomplete:
				inc = "incomplete days"
			}
			t.add(tot.Currency, tot.Billed, tot.AIPlexCost, tot.Difference, fmt.Sprint(tot.AIPlexUnknownCostRecords), tot.Unattributed, inc)
		}
		t.render(os.Stdout)
	}
	fmt.Println()
	for _, n := range r.Notes {
		fmt.Println("NOTE: " + n)
	}
	if r.OK {
		fmt.Println("Every complete row is within tolerance.")
	}
}
