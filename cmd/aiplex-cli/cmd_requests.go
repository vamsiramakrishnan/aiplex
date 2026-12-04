package main

import (
	"fmt"

	"github.com/spf13/cobra"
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
				t := newTable(keyCol("REQUEST"), col("PARENT"), col("OPERATION"), col("DISPATCH"), col("USAGE"), col("DELIVERY"), col("QUOTA"), col("ATTEMPT"))
				for _, e := range view.Exchanges {
					t.add(e.RequestID, spDash(e.ParentRequestID), e.Operation, e.Dispatch, e.UsageBound, e.Delivery, e.QuotaState, spDash(e.AttemptID))
				}
				t.render(w)
			}
			if view.Truncated {
				fmt.Fprintln(w, "Partial results. Inspect a child request separately.")
			}
			return nil
		}})
	return root
}
