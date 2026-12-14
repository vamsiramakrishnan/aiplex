package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type budgetReplayLedger struct {
	Records    []usageledger.Record `json:"records"`
	Truncated  *bool                `json:"truncated"`
	NextCursor string               `json:"next_cursor"`
}

type budgetReplayReport struct {
	TenantID     string                `json:"tenant_id,omitempty"`
	FirstStart   *time.Time            `json:"first_started_at,omitempty"`
	LastStart    *time.Time            `json:"last_started_at,omitempty"`
	Input        int                   `json:"input_records"`
	Replayed     int                   `json:"replayed_records"`
	Excluded     map[string]int        `json:"excluded_records"`
	Limitations  []string              `json:"limitations"`
	Candidate    budgetReplayScenario  `json:"candidate"`
	Baseline     *budgetReplayScenario `json:"baseline,omitempty"`
	NewlyAllowed *int                  `json:"newly_allowed,omitempty"`
	NewlyRefused *int                  `json:"newly_refused,omitempty"`
}

type budgetReplayScenario struct {
	Allowed   int                   `json:"allowed"`
	Unmatched int                   `json:"unmatched"`
	Refused   int                   `json:"refused"`
	Refusals  []budgetReplayRefusal `json:"refusals"`
}

type budgetReplayRefusal struct {
	Budget string `json:"budget_id,omitempty"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

func budgetsReplayCmd() *cobra.Command {
	var candidateFile, baselineFile, recordsFile string
	cmd := &cobra.Command{
		Use:   "replay",
		Short: "Simulate budget changes against a local usage ledger snapshot",
		Long: `Replay completed single-attempt managed model exchanges against a fixed
budget snapshot in memory. Supports requests and settled gross USD costs.
Historical observed costs stand in for admission bounds. Each simulation starts
with empty counters and uses only the eligible records in the file.`,
		Example: `  aiplex usage records --since 2026-04-01T00:00:00Z --until 2026-04-08T00:00:00Z --all -o json > ledger.json
  aiplex budgets replay --records ledger.json --budgets candidate.json --baseline baseline.json -o json`,
		Args: cobra.NoArgs,
		// This command reads only local files, irrespective of the active context.
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
			switch output {
			case "", "table", "wide", "json", "yaml":
				applyColorPolicy()
				return nil
			default:
				return usageError(fmt.Sprintf("--output %q is not a format", output), "Use one of: table, wide, json, yaml")
			}
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			candidate, err := loadBudgetReplayPolicy(candidateFile)
			if err != nil {
				return fmt.Errorf("candidate budgets: %w", err)
			}
			var baseline *budgetReplayPolicy
			if baselineFile != "" {
				baseline, err = loadBudgetReplayPolicy(baselineFile)
				if err != nil {
					return fmt.Errorf("baseline budgets: %w", err)
				}
			}
			var ledger budgetReplayLedger
			if err := decodeBudgetReplayFile(recordsFile, &ledger); err != nil {
				return fmt.Errorf("ledger snapshot: %w", err)
			}
			if ledger.Records == nil || ledger.Truncated == nil || *ledger.Truncated || ledger.NextCursor != "" {
				return usageError("replay needs a complete `aiplex usage records --all -o json` snapshot with truncated=false")
			}
			if len(ledger.Records) > usageAllRecordsCap {
				return usageError(fmt.Sprintf("ledger snapshot contains more than %d records", usageAllRecordsCap))
			}
			report, err := replayBudgets(cmd.Context(), ledger.Records, candidate, baseline)
			if err != nil {
				return err
			}
			if spStructured(cmd, report) {
				return nil
			}
			return renderBudgetReplay(cmd.OutOrStdout(), report)
		},
	}
	cmd.Flags().StringVar(&candidateFile, "budgets", "", "Candidate JSON array of budget specifications")
	cmd.Flags().StringVar(&baselineFile, "baseline", "", "Baseline JSON array of budget specifications")
	cmd.Flags().StringVar(&recordsFile, "records", "", "Complete JSON output of usage records --all")
	_ = cmd.MarkFlagRequired("budgets")
	_ = cmd.MarkFlagRequired("records")
	return cmd
}

func decodeBudgetReplayFile(path string, dst any) (err error) {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}()
	dec := json.NewDecoder(f)
	// Ledger exports include derived display fields (amount_decimal and
	// gross_amount_decimal). Decode them like the SDK. Keep policy input strict
	// so a misspelled limit or selector cannot change the simulation.
	if _, snapshot := dst.(*budgetReplayLedger); !snapshot {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("decode %s: trailing JSON data", path)
	}
	return nil
}

func loadBudgetReplayPolicy(path string) (*budgetReplayPolicy, error) {
	var specs []budgets.Budget
	if err := decodeBudgetReplayFile(path, &specs); err != nil {
		return nil, err
	}
	if specs == nil {
		return nil, fmt.Errorf("expected a JSON array of budget specifications")
	}
	return newBudgetReplayPolicy(specs)
}

func renderBudgetReplay(w io.Writer, report budgetReplayReport) error {
	// Flush reports the first write error, including writes from the table renderer.
	out := bufio.NewWriter(w)
	if report.TenantID != "" {
		_, _ = fmt.Fprintf(out, "Tenant %s\n", report.TenantID)
	}
	_, _ = fmt.Fprintf(out, "Replayed %d of %d ledger records.\n", report.Replayed, report.Input)
	if report.FirstStart != nil {
		_, _ = fmt.Fprintf(out, "Observed starts from %s to %s.\n", report.FirstStart.Format(time.RFC3339Nano), report.LastStart.Format(time.RFC3339Nano))
	}
	reasons := make([]string, 0, len(report.Excluded))
	for reason := range report.Excluded {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	for _, reason := range reasons {
		_, _ = fmt.Fprintf(out, "  Excluded %d · %s\n", report.Excluded[reason], reason)
	}
	table := newTable(keyCol("SCENARIO"), col("ALLOWED"), col("NO MATCH"), col("REFUSED"))
	add := func(label string, scenario budgetReplayScenario) {
		table.add(label, strconv.Itoa(scenario.Allowed), strconv.Itoa(scenario.Unmatched), strconv.Itoa(scenario.Refused))
	}
	if report.Baseline != nil {
		add("Baseline", *report.Baseline)
	}
	add("Candidate", report.Candidate)
	table.render(out)
	if report.Baseline != nil {
		_, _ = fmt.Fprintf(out, "Candidate newly allows %d and newly refuses %d.\n", *report.NewlyAllowed, *report.NewlyRefused)
	}
	printRefusals := func(label string, scenario budgetReplayScenario) {
		for _, refusal := range scenario.Refusals {
			_, _ = fmt.Fprintf(out, "  %s refused %d · %s %s\n", label, refusal.Count, refusal.Reason, refusal.Budget)
		}
	}
	if report.Baseline != nil {
		printRefusals("Baseline", *report.Baseline)
	}
	printRefusals("Candidate", report.Candidate)
	for _, limitation := range report.Limitations {
		_, _ = fmt.Fprintln(out, limitation)
	}
	return out.Flush()
}
