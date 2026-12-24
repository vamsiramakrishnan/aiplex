package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func meCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "me",
		Short: "Inspect your personal budgets, usage and top-up requests",
		Long: `Inspect your own budget headroom, personal usage breakdown, and
self-service budget top-up requests as the signed-in caller.`,
		Example: `  aiplex me budgets
  aiplex me usage --bucket day --since 7d
  aiplex me top-up-requests --status pending
  aiplex me top-up-request --budget eng-seat --amount 25.00 --justification "release sprint"`,
	}
	cmd.AddCommand(meBudgetsCmd(), meUsageCmd(), meTopUpRequestCmd(), meTopUpRequestsCmd())
	return cmd
}

func meBudgetsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "budgets",
		Short:   "Show your effective budgets, headroom and active top-ups",
		Example: "  aiplex me budgets\n  aiplex me budgets -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resp, err := newClient().GetMyBudgets(cmd.Context())
			if err != nil {
				return spExplain("read personal budgets", err)
			}
			if spStructured(cmd, resp) {
				return nil
			}
			renderMeBudgets(cmd.OutOrStdout(), resp)
			return nil
		},
	}
}

func meUsageCmd() *cobra.Command {
	var since, until, bucket, model, provider, billingTier, workflowLoop, source string
	var mergeSources bool
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Show your personal usage grouped by model, tier, workflow loop and window",
		Example: `  aiplex me usage --since 7d --bucket day
  aiplex me usage --billing-tier standard --workflow-loop coding --since 24h -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			now := time.Now()
			sinceTime, err := parseUsageTime(since, now)
			if err != nil {
				return usageError(fmt.Sprintf("--since: %v", err))
			}
			untilTime, err := parseUsageTime(until, now)
			if err != nil {
				return usageError(fmt.Sprintf("--until: %v", err))
			}
			if !sinceTime.IsZero() && !untilTime.IsZero() && !untilTime.After(sinceTime) {
				return usageError("--until must be after --since")
			}
			switch strings.TrimSpace(source) {
			case "", usageledger.SourceManaged, usageledger.SourceReported, usageledger.SourceEgressCallout:
			default:
				return usageError("--source must be managed, reported or egress_callout")
			}
			switch strings.TrimSpace(bucket) {
			case "", "hour", "day":
			default:
				return usageError("--bucket must be hour or day")
			}
			var mergePtr *bool
			if cmd.Flags().Changed("merge-sources") {
				mergePtr = &mergeSources
			}
			resp, err := newClient().GetMyUsage(cmd.Context(), &aiplex.MeUsageQuery{
				Since:        sinceTime,
				Until:        untilTime,
				Bucket:       strings.TrimSpace(bucket),
				ModelID:      strings.TrimSpace(model),
				Provider:     strings.TrimSpace(provider),
				BillingTier:  strings.TrimSpace(billingTier),
				WorkflowLoop: strings.TrimSpace(workflowLoop),
				Source:       strings.TrimSpace(source),
				MergeSources: mergePtr,
			})
			if err != nil {
				return spExplain("read personal usage", err)
			}
			if spStructured(cmd, resp) {
				return nil
			}
			renderMeUsage(cmd.OutOrStdout(), resp)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&since, "since", "", "Start of window: duration like 24h, 7d, or an RFC3339 time")
	fl.StringVar(&until, "until", "", "End of window (exclusive): duration ago like 1h, or an RFC3339 time")
	fl.StringVar(&bucket, "bucket", "", "Time bucket: hour or day")
	fl.StringVar(&model, "model", "", "Filter by model ID")
	fl.StringVar(&provider, "provider", "", "Filter by provider ID")
	fl.StringVar(&billingTier, "billing-tier", "", "Filter by billing tier")
	fl.StringVar(&workflowLoop, "workflow-loop", "", "Filter by workflow loop")
	fl.StringVar(&source, "source", "", "Filter by source: managed, reported or egress_callout")
	fl.BoolVar(&mergeSources, "merge-sources", false, "Merge managed and reported sources (--merge-sources=false keeps them separate)")
	return cmd
}

func meTopUpRequestCmd() *cobra.Command {
	var budgetID, windowID, amount, justification string
	var surveyPairs []string
	cmd := &cobra.Command{
		Use:     "top-up-request",
		Short:   "Submit a self-service budget top-up request",
		Example: `  aiplex me top-up-request --budget eng-seat --amount 25.00 --justification "migration sprint" --survey team=platform`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(budgetID) == "" {
				return usageError("--budget is required")
			}
			if strings.TrimSpace(amount) == "" {
				return usageError("--amount is required")
			}
			if strings.TrimSpace(justification) == "" {
				return usageError("--justification is required")
			}
			survey, err := parseSurveyPairs(surveyPairs)
			if err != nil {
				return err
			}
			req, err := newClient().CreateMyTopUpRequest(cmd.Context(), aiplex.CreateTopUpRequestBody{
				BudgetID:        strings.TrimSpace(budgetID),
				WindowID:        strings.TrimSpace(windowID),
				RequestedAmount: strings.TrimSpace(amount),
				Justification:   strings.TrimSpace(justification),
				SurveyResponses: survey,
			})
			if err != nil {
				return spExplain("submit top-up request", err)
			}
			if spStructured(cmd, req) {
				return nil
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Submitted top-up request %s (%s %s) on budget %s [%s].\n",
				req.ID, req.RequestedAmount, req.Unit, req.BudgetID, req.Status)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&budgetID, "budget", "", "Budget ID to request a top-up for (required)")
	fl.StringVar(&windowID, "window", "", "Optional window ID for multi-window budgets")
	fl.StringVar(&amount, "amount", "", "Requested top-up amount (required)")
	fl.StringVar(&justification, "justification", "", "Reason for requesting additional headroom (required)")
	fl.StringArrayVar(&surveyPairs, "survey", nil, "Survey answer in key=value form (repeatable)")
	return cmd
}

func meTopUpRequestsCmd() *cobra.Command {
	var status, budgetID string
	var limit int
	cmd := &cobra.Command{
		Use:     "top-up-requests",
		Short:   "List your self-service budget top-up requests",
		Example: "  aiplex me top-up-requests\n  aiplex me top-up-requests --status pending --budget eng-seat",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := newClient().ListMyTopUpRequests(cmd.Context(), &aiplex.TopUpRequestFilter{
				Status:   strings.TrimSpace(status),
				BudgetID: strings.TrimSpace(budgetID),
				Limit:    limit,
			})
			if err != nil {
				return spExplain("list your top-up requests", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			renderTopUpRequestsTable(cmd.OutOrStdout(), list.TopUpRequests, false)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&status, "status", "", "Filter by status (pending, approved, rejected, expired, canceled)")
	fl.StringVar(&budgetID, "budget", "", "Filter by budget ID")
	fl.IntVar(&limit, "limit", 0, "Maximum requests to return")
	return cmd
}

func topUpsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "top-ups",
		Aliases: []string{"top-up"},
		Short:   "Review and decide self-service budget top-up requests",
		Long:    "List, approve, or reject self-service budget top-up requests submitted by users (operators).",
		Example: `  aiplex top-ups list --status pending
  aiplex top-ups approve tur_0123456789abcdef01234567 --amount 25.00 --note "approved for sprint"
  aiplex top-ups reject tur_0123456789abcdef01234567 --note "outside quarterly cap"`,
	}
	cmd.AddCommand(topUpsListCmd(), topUpsApproveCmd(), topUpsRejectCmd())
	return cmd
}

func topUpsListCmd() *cobra.Command {
	var status, principalID, budgetID string
	var limit int
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List top-up requests in the tenant (operators)",
		Example: "  aiplex top-ups list\n  aiplex top-ups list --status pending --limit 50",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := newClient().ListTopUpRequests(cmd.Context(), &aiplex.TopUpRequestFilter{
				Status:      strings.TrimSpace(status),
				PrincipalID: strings.TrimSpace(principalID),
				BudgetID:    strings.TrimSpace(budgetID),
				Limit:       limit,
			})
			if err != nil {
				return spExplain("list top-up requests", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			renderTopUpRequestsTable(cmd.OutOrStdout(), list.TopUpRequests, true)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&status, "status", "", "Filter by status (pending, approved, rejected, expired, canceled)")
	fl.StringVar(&principalID, "principal", "", "Filter by requesting principal ID")
	fl.StringVar(&budgetID, "budget", "", "Filter by budget ID")
	fl.IntVar(&limit, "limit", 0, "Maximum requests to return")
	return cmd
}

func topUpsApproveCmd() *cobra.Command {
	var amount, note string
	cmd := &cobra.Command{
		Use:   "approve <id>",
		Short: "Approve a pending budget top-up request (operators)",
		Example: `  aiplex top-ups approve tur_0123456789abcdef01234567 --note "incident response"
  aiplex top-ups approve tur_0123456789abcdef01234567 --amount 20.00 --note "capped approval"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req, err := newClient().DecideTopUpRequest(cmd.Context(), args[0], aiplex.DecideTopUpRequestBody{
				Decision:       budgets.TopUpDecisionApprove,
				ApprovedAmount: strings.TrimSpace(amount),
				Note:           strings.TrimSpace(note),
			})
			if err != nil {
				return spExplain("approve top-up request", err)
			}
			if spStructured(cmd, req) {
				return nil
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Approved top-up request %s (%s %s) [%s].\n",
				req.ID, spDash(req.ApprovedAmount), req.Unit, req.Status)
			return nil
		},
	}
	cmd.Flags().StringVar(&amount, "amount", "", "Optional approved amount overriding requested amount")
	cmd.Flags().StringVar(&note, "note", "", "Optional reviewer note")
	return cmd
}

func topUpsRejectCmd() *cobra.Command {
	var note string
	cmd := &cobra.Command{
		Use:     "reject <id>",
		Short:   "Reject a pending budget top-up request (operators)",
		Example: `  aiplex top-ups reject tur_0123456789abcdef01234567 --note "use team pool instead"`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req, err := newClient().DecideTopUpRequest(cmd.Context(), args[0], aiplex.DecideTopUpRequestBody{
				Decision: budgets.TopUpDecisionReject,
				Note:     strings.TrimSpace(note),
			})
			if err != nil {
				return spExplain("reject top-up request", err)
			}
			if spStructured(cmd, req) {
				return nil
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Rejected top-up request %s [%s].\n", req.ID, req.Status)
			return nil
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "Optional rejection note")
	return cmd
}

func parseSurveyPairs(pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(pairs))
	for _, raw := range pairs {
		k, v, ok := strings.Cut(raw, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !ok || k == "" || v == "" {
			return nil, usageError(fmt.Sprintf("--survey %q must be key=value", raw))
		}
		out[k] = v
	}
	return out, nil
}

func meOptAmount(v *string) string {
	if v == nil {
		return usageUnknown
	}
	return *v
}

func renderMeBudgets(out io.Writer, resp *aiplex.MeBudgetsResponse) {
	who := resp.PrincipalID
	if resp.PrincipalDisplay != "" {
		who = resp.PrincipalDisplay + " (" + resp.PrincipalID + ")"
	}
	_, _ = fmt.Fprintf(out, "Principal: %s\n", spDash(who))
	if len(resp.Summary) > 0 {
		rows := make([][]string, 0, len(resp.Summary))
		for _, r := range resp.Summary {
			unit := r.Unit
			if r.Currency != "" {
				unit = r.Unit + " (" + r.Currency + ")"
			}
			completeness := "complete"
			if r.HasUnknown {
				completeness = "partial (unknown)"
			}
			rows = append(rows, []string{
				r.TierCategory, unit, fmt.Sprintf("%d", r.BudgetCount),
				meOptAmount(r.Limit), meOptAmount(r.Spent), meOptAmount(r.Held), meOptAmount(r.Remaining),
				completeness,
			})
		}
		spTable(out, []string{"CATEGORY", "UNIT", "BUDGETS", "LIMIT", "SPENT", "HELD", "REMAINING", "COMPLETENESS"}, rows)
	}
	if len(resp.Budgets) == 0 {
		_, _ = fmt.Fprintln(out, "No direct budgets apply to your principal.")
	} else {
		rows := make([][]string, 0, len(resp.Budgets))
		for _, b := range resp.Budgets {
			unit := b.Unit
			if b.Currency != "" {
				unit = b.Unit + " (" + b.Currency + ")"
			}
			topUp := "no"
			if b.CanRequestTopUp {
				topUp = "yes"
			}
			held := meOptAmount(b.Held)
			if b.UnknownAttempts > 0 && b.UnknownHeld != nil {
				held = fmt.Sprintf("%s (%s unknown / %d open)", held, *b.UnknownHeld, b.UnknownAttempts)
			}
			rows = append(rows, []string{
				b.ID, b.TierCategory, unit,
				meOptAmount(b.Limit), meOptAmount(b.Spent), held, meOptAmount(b.Remaining),
				fmt.Sprintf("%d active", len(b.ActiveTopUps)), topUp,
			})
		}
		spTable(out, []string{"ID", "CATEGORY", "UNIT", "LIMIT", "SPENT", "HELD", "REMAINING", "TOP-UPS", "REQUESTABLE"}, rows)
	}
	for _, b := range resp.Budgets {
		if b.EstimatedRequests > 0 {
			_, _ = fmt.Fprintf(out, "%s: %d request(s) ended without a usage report; spent includes an estimate for them.\n", b.ID, b.EstimatedRequests)
		}
	}
	if resp.UnknownIncomplete {
		_, _ = fmt.Fprintln(out, "Not every open request could be read: the unknown amounts are lower bounds.")
	}
	if resp.TopUpURL != "" {
		_, _ = fmt.Fprintf(out, "Top-up URL: %s\n", resp.TopUpURL)
	}
}

func renderMeUsage(out io.Writer, resp *aiplex.MeUsageResponse) {
	_, _ = fmt.Fprintf(out, "Principal: %s (bucket: %s, records scanned: %d)\n", spDash(resp.PrincipalID), spDash(resp.Bucket), resp.RecordsScanned)
	if resp.Truncated {
		_, _ = fmt.Fprintln(out, "WARNING: truncated — narrow the window with --since/--until.")
	}
	if !resp.Completeness.Complete {
		_, _ = fmt.Fprintf(out, "WARNING: usage ledger incomplete (%d known write failures).\n", resp.Completeness.KnownWriteFailures)
	}
	_, _ = fmt.Fprintf(out, "Totals: %d requests (%d errors, %d denied), cost: %s\n",
		resp.Totals.Requests, resp.Totals.Errors, resp.Totals.Denied, usageCostTotals(resp.Totals))
	renderMeUsageBreakdown(out, "By model", "MODEL", "model_id", resp.ByModel)
	renderMeUsageBreakdown(out, "By billing tier", "BILLING TIER", "billing_tier", resp.ByBillingTier)
	renderMeUsageBreakdown(out, "By workflow loop", "WORKFLOW LOOP", "workflow_loop", resp.ByWorkflowLoop)
}

func renderMeUsageBreakdown(out io.Writer, title, header, key string, groups []usageledger.SummaryGroup) {
	if len(groups) == 0 {
		return
	}
	_, _ = fmt.Fprintf(out, "\n%s:\n", title)
	rows := make([][]string, 0, len(groups))
	for _, g := range groups {
		rows = append(rows, []string{
			spDash(g.Key[key]),
			fmt.Sprintf("%d", g.Requests),
			usageTokens(g, "total"),
			usageCostTotals(g),
		})
	}
	spTable(out, []string{header, "REQUESTS", "TOKENS", "COST"}, rows)
}

func renderTopUpRequestsTable(out io.Writer, list []aiplex.TopUpRequest, showPrincipal bool) {
	if len(list) == 0 {
		_, _ = fmt.Fprintln(out, "No top-up requests found.")
		return
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		unit := r.Unit
		if r.Currency != "" {
			unit = r.Unit + " (" + r.Currency + ")"
		}
		if showPrincipal {
			rows = append(rows, []string{
				r.ID, r.Status, r.BudgetID, spDash(r.PrincipalID),
				r.RequestedAmount, spDash(r.ApprovedAmount), unit, spDash(r.WindowID),
			})
		} else {
			rows = append(rows, []string{
				r.ID, r.Status, r.BudgetID,
				r.RequestedAmount, spDash(r.ApprovedAmount), unit, spDash(r.WindowID),
			})
		}
	}
	if showPrincipal {
		spTable(out, []string{"ID", "STATUS", "BUDGET", "PRINCIPAL", "REQUESTED", "APPROVED", "UNIT", "WINDOW"}, rows)
		return
	}
	spTable(out, []string{"ID", "STATUS", "BUDGET", "REQUESTED", "APPROVED", "UNIT", "WINDOW"}, rows)
}
