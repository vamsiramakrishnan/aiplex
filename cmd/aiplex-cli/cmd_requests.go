package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func requestsCmd() *cobra.Command {
	root := &cobra.Command{Use: "requests", Example: "  aiplex requests explain req-123", Short: "Inspect managed request evidence"}
	root.AddCommand(&cobra.Command{Use: "explain <request-id>", Example: "  aiplex requests explain req-123 -o json", Short: "Show visible exchanges, provider evidence and quota attempt states", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			view, err := newClient().ExplainRequest(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if printStructured(cmd, view) {
				return nil
			}
			w := cmd.OutOrStdout()
			if len(view.Exchanges) == 0 {
				fmt.Fprintln(w, "No visible managed exchange was found. Execution and delivery are unknown.")
			} else {
				t := newTable(keyCol("REQUEST"), col("PARENT"), col("OPERATION"), col("DISPATCH"), col("USAGE"), col("DELIVERY"), col("INSPECTION"), col("QUOTA"), col("ATTEMPT"))
				for _, e := range view.Exchanges {
					inspection := "unknown"
					if e.Inspection != nil && e.Inspection.Decision != "" {
						inspection = e.Inspection.Decision
					}
					t.add(e.RequestID, spDash(e.ParentRequestID), e.Operation, e.Dispatch, e.UsageBound, e.Delivery, inspection, e.QuotaState, spDash(e.AttemptID))
				}
				t.render(w)
				for _, e := range view.Exchanges {
					if e.Inspection != nil {
						writeInspectionDetails(w, e.RequestID, e.RecordID, e.Inspection)
					}
				}
			}
			if view.Truncated {
				fmt.Fprintln(w, "Partial results. Inspect a child request separately.")
			}
			return nil
		}})
	return root
}

func writeInspectionDetails(w io.Writer, requestID, recordID string, inspection *usageledger.HookSummary) {
	fmt.Fprintf(w, "\nInspection for %s (record %s)\n", requestID, recordID)
	if inspection.FailOpenUsed {
		fmt.Fprintln(w, "A hook failed open.")
	}
	if inspection.UninspectedParts > 0 {
		fmt.Fprintln(w, "Uninspected parts:", inspection.UninspectedParts)
	}
	if inspection.OmittedResults > 0 {
		fmt.Fprintln(w, "Hook results omitted:", inspection.OmittedResults)
	}
	if len(inspection.Results) == 0 {
		fmt.Fprintln(w, "No individual hook results were recorded.")
		return
	}
	t := newTable(keyCol("HOOK"), col("REVISION"), col("PHASE"), col("DECISION"), col("RULES"))
	for _, hook := range inspection.Results {
		revision := "unknown"
		if hook.PolicyRevision != 0 {
			revision = strconv.FormatUint(hook.PolicyRevision, 10)
		}
		var rules []string
		for _, rule := range hook.Rules {
			rules = append(rules, fmt.Sprintf("%s (%d)", rule.ID, rule.Count))
		}
		decision := hook.Decision
		if hook.Shadow {
			decision = "shadow " + decision
		}
		if hook.FailOpenUsed {
			decision += " (failed open)"
		}
		t.add(hook.ID, revision, hook.Phase, decision, spDash(strings.Join(rules, ", ")))
	}
	t.render(w)
}
