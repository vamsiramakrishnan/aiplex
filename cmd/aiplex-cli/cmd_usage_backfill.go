package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// usageServerTools renders a record's server-tool request counts.
func usageServerTools(tools map[string]int64) string {
	if len(tools) == 0 {
		return "—"
	}
	kinds := make([]string, 0, len(tools))
	for kind := range tools {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	parts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		parts = append(parts, fmt.Sprintf("%s=%d", kind, tools[kind]))
	}
	return strings.Join(parts, " ")
}

// backfillPass runs back-estimation page by page through the shared cursor
// pager until the cursor ends and sums totals exactly before rounding. On early
// stop (error, repeated cursor, or max-page cap) it still returns the exact
// partial totals accumulated so far together with the pagerState resume cursor.
func backfillPass(cmd *cobra.Command, client *aiplex.Client, req aiplex.UsageBackfillRequest) (aiplex.UsageBackfillResult, pagerState, error) {
	total := aiplex.UsageBackfillResult{DryRun: req.DryRun}
	var totals [][]usageledger.CostTotal
	state, err := paginateCursor(
		pagerOptions{InitialCursor: req.Cursor},
		func(cursor string) (*aiplex.UsageBackfillResult, string, error) {
			pageReq := req
			pageReq.Cursor = cursor
			res, callErr := client.BackfillUsageCosts(cmd.Context(), pageReq)
			if callErr != nil {
				return nil, "", callErr
			}
			return res, res.NextCursor, nil
		},
		func(res *aiplex.UsageBackfillResult) error {
			total.Scanned += res.Scanned
			total.Eligible += res.Eligible
			total.Updated += res.Updated
			total.Skipped.UsageNotFinal += res.Skipped.UsageNotFinal
			total.Skipped.NoPrice += res.Skipped.NoPrice
			total.Skipped.Changed += res.Skipped.Changed
			totals = append(totals, res.Totals)
			return nil
		},
	)
	total.Totals = usageledger.SumCostTotals(totals...)
	total.NextCursor = state.NextCursor
	return total, state, err
}

func reportBackfillPartial(w io.Writer, res aiplex.UsageBackfillResult, state pagerState) {
	if res.Scanned == 0 && state.NextCursor == "" {
		return
	}
	verb, count := "updated", res.Updated
	if res.DryRun {
		verb, count = "would be updated", res.Eligible
	}
	_, _ = fmt.Fprintf(w, "Partial progress across %d page(s) before stopping: scanned %d records; %d %s.\n", state.Pages, res.Scanned, count, verb)
	for _, t := range res.Totals {
		_, _ = fmt.Fprintf(w, "  %s\n", aiplex.FormatCostTotal(t))
	}
	if state.NextCursor != "" && state.Reason != "repeated_cursor" {
		_, _ = fmt.Fprintf(w, "Resume with: aiplex usage prices backfill --cursor %s\n", shellQuoteArg(state.NextCursor))
	}
}

func printBackfill(res aiplex.UsageBackfillResult) {
	verb := "updated"
	count := res.Updated
	if res.DryRun {
		verb, count = "would be updated", res.Eligible
	}
	fmt.Printf("Scanned %d records with unknown cost; %d %s.\n", res.Scanned, count, verb)
	if n := res.Skipped.NoPrice; n > 0 {
		fmt.Printf("  %d left unknown: no single price covers them at their own time, or a priced quantity is unknown.\n", n)
	}
	if n := res.Skipped.UsageNotFinal; n > 0 {
		fmt.Printf("  %d left unknown: usage is missing or not final (usage_bound).\n", n)
	}
	if n := res.Skipped.Changed; n > 0 {
		fmt.Printf("  %d skipped: another writer gave them a cost first.\n", n)
	}
	for _, t := range res.Totals {
		fmt.Printf("  %s %s\n", aiplex.FormatCostTotal(t), map[bool]string{true: "in total", false: "added to summaries"}[res.DryRun])
	}
	if count > 0 && !res.DryRun {
		fmt.Println("These costs have the basis estimated and a backfilled_at time; they were unknown when written. Summaries now include them.")
	}
}

func runUsagePricesBackfill(cmd *cobra.Command, since, until, model, provider, cursor string, dryRun, yes bool) error {
	now := time.Now().UTC()
	req := aiplex.UsageBackfillRequest{ModelID: model, Provider: provider, Cursor: cursor, DryRun: true}
	start, err := parseUsageTime(since, now)
	if err != nil {
		return usageError("--since: " + err.Error())
	}
	end, err := parseUsageTime(until, now)
	if err != nil {
		return usageError("--until: " + err.Error())
	}
	if !start.IsZero() {
		req.Since = &start
	}
	if !end.IsZero() {
		req.Until = &end
	}
	client := newClient()
	res, state, err := backfillPass(cmd, client, req)
	if err != nil {
		reportBackfillPartial(cmd.ErrOrStderr(), res, state)
		return fmt.Errorf("back-estimate costs: %w", err)
	}
	if dryRun || res.Eligible == 0 {
		if usageMachineOutput() {
			usagePrint(res)
		} else {
			printBackfill(res)
		}
		return nil
	}
	if !usageMachineOutput() {
		printBackfill(res)
	}
	if err := confirm(cmd, yes, fmt.Sprintf("Write the estimated cost of %d record(s)? Prices stay as they are; only unknown costs change.", res.Eligible)); err != nil {
		return err
	}
	req.DryRun = false
	done, writeState, err := backfillPass(cmd, client, req)
	if err != nil {
		reportBackfillPartial(cmd.ErrOrStderr(), done, writeState)
		return fmt.Errorf("back-estimate costs: %w", err)
	}
	if usageMachineOutput() {
		usagePrint(done)
	} else {
		fmt.Println()
		printBackfill(done)
	}
	return nil
}

func usagePricesBackfillCmd() *cobra.Command {
	var since, until, model, provider, cursor string
	var dryRun, yes bool
	cmd := &cobra.Command{
		Use:   "backfill [--since 7d] [--until 1h] [--model m] [--provider p] [--cursor c] [--dry-run] [--yes]",
		Short: "Price records that were written before a price existed (admin)",
		Long: `Records written when no price covered them have an unknown cost. This computes it
now, for records whose cost is unknown and whose usage is final and fully known,
using the price effective at each record's own start time (a price created later
with an effective window covering the record applies; a price outside its window
never does).

The cost becomes "estimated" and carries backfilled_at (the record was unknown
when written) and the id of the price used. A settled or estimated cost is never
changed, nothing is overwritten, and running it twice changes nothing. The
original usage and every other field stay as they were. Records that no single
price can cost exactly stay unknown.

--dry-run reports counts and the total per currency without writing. Without it
the command shows the dry-run result first and asks before writing (or needs
--yes when there is no terminal). The work is done in bounded batches.`,
		Example: `  aiplex usage prices backfill --dry-run
  aiplex usage prices backfill --since 30d --model gemini-2.5-flash --yes
  aiplex usage prices backfill --provider anthropic --until 2026-11-01T00:00:00Z --dry-run -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUsagePricesBackfill(cmd, since, until, model, provider, cursor, dryRun, yes)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&since, "since", "", "Start of window: duration like 24h, 7d, or an RFC3339 time")
	fl.StringVar(&until, "until", "", "End of window (exclusive): duration ago like 1h, or an RFC3339 time")
	fl.StringVar(&model, "model", "", "Only this model ID (model_id)")
	fl.StringVar(&provider, "provider", "", "Only this provider")
	fl.StringVar(&cursor, "cursor", "", "Resume from a previous backfill cursor")
	fl.BoolVar(&dryRun, "dry-run", false, "Report counts and totals and write nothing")
	addYesFlag(cmd, &yes)
	return cmd
}
