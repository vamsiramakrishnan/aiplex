package main

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const tapeChargeDisclaimer = "reported by Tape, not QuotaPlex settlement"

// runsCmd is the AIPlex ↔ Tape run timeline + operator action surface.
// Subcommands:
//
//	aiplex runs list      [--tenant] [--agent] [--has-unknown] [--has-obligations] [--limit] [--cursor]
//	aiplex runs inspect   <run_id>
//	aiplex runs events    <run_id> [--from-seq N] [--limit N]
//	aiplex runs effects   <run_id>
//	aiplex runs obligations <run_id>
//	aiplex runs budgets   <run_id>
//	aiplex runs health
//	aiplex runs audit     <run_id>
//	aiplex runs redrive   <run_id> [--idempotency-key K]
//	aiplex runs reconcile <run_id> [--idempotency-key K]
//	aiplex runs cancel    <run_id> --reason "..." [--idempotency-key K]
//	aiplex runs signal    <run_id> --gate-name "..." --resolution "..." [--idempotency-key K]
//	aiplex runs compensate <run_id> [--idempotency-key K]
//	aiplex runs compact   <run_id> [--idempotency-key K]
func runsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "Inspect and operate agent runs",
		Long: `Browse, inspect, and operate on durable agent runs surfaced from
Tape's journal into AIPlex's audit projection. Operator actions
(redrive, reconcile, cancel, signal, compensate, compact) require the
corresponding aiplex:runs:{action} scope.`,
	}
	cmd.AddCommand(
		runsListCmd(),
		runsInspectCmd(),
		runsEventsCmd(),
		runsEffectsCmd(),
		runsObligationsCmd(),
		runsBudgetsCmd(),
		runsHealthCmd(),
		runsAuditCmd(),
		runsRedriveCmd(),
		runsReconcileCmd(),
		runsCancelCmd(),
		runsSignalCmd(),
		runsCompensateCmd(),
		runsCompactCmd(),
	)
	return cmd
}

func runsListContinueCommand(cmd *cobra.Command, next string) string {
	parts := []string{"aiplex runs list"}
	for _, name := range []string{"tenant", "agent", "limit"} {
		if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
			parts = append(parts, "--"+name, shellQuoteArg(f.Value.String()))
		}
	}
	for _, name := range []string{"has-unknown", "has-obligations"} {
		if f := cmd.Flags().Lookup(name); f != nil && f.Changed && f.Value.String() == "true" {
			parts = append(parts, "--"+name)
		}
	}
	parts = append(parts, "--cursor", shellQuoteArg(next))
	return strings.Join(parts, " ")
}

func runsListCmd() *cobra.Command {
	var (
		tenant, agent, cursor string
		hasUnknown, hasOblig  bool
		limit                 int
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the most recent runs",
		RunE: func(cmd *cobra.Command, args []string) error {
			page, err := newClient().ListRunsPage(cmd.Context(), aiplex.ListRunsOpts{
				TenantID:          tenant,
				AgentID:           agent,
				HasUnknownEffects: hasUnknown,
				HasObligations:    hasOblig,
				Limit:             limit,
				Cursor:            cursor,
			})
			if err != nil {
				return fmt.Errorf("list runs: %w", err)
			}
			if spStructured(cmd, page) {
				return nil
			}
			renderRunsListPage(cmd, page)
			return nil
		},
	}
	cmd.Flags().StringVar(&tenant, "tenant", "", "filter by tenant_id")
	cmd.Flags().StringVar(&agent, "agent", "", "filter by agent_id")
	cmd.Flags().BoolVar(&hasUnknown, "has-unknown", false, "only runs with UNKNOWN effects")
	cmd.Flags().BoolVar(&hasOblig, "has-obligations", false, "only runs with obligations")
	cmd.Flags().IntVar(&limit, "limit", 50, "result cap")
	cmd.Flags().StringVar(&cursor, "cursor", "", "continue from the next_cursor of a previous page")
	return cmd
}

func renderRunsListPage(cmd *cobra.Command, page *aiplex.RunsPage) {
	out := cmd.OutOrStdout()
	if len(page.Runs) == 0 && (page.Truncated || page.NextCursor != "") {
		if page.Scanned > 0 {
			_, _ = fmt.Fprintf(out, "No matching runs found among the %d run(s) scanned; scan stopped before reaching the end.\n", page.Scanned)
		} else {
			_, _ = fmt.Fprintln(out, "No matching runs found in the range scanned; scan stopped before reaching the end.")
		}
		if page.NextCursor != "" {
			_, _ = fmt.Fprintf(out, "Continue with: %s\n", runsListContinueCommand(cmd, page.NextCursor))
		}
		return
	}
	headers := []string{"RUN_ID", "STATUS", "TENANT", "AGENT", "DECISIONS", "EFFECTS", "UNKNOWN", "OBLIG"}
	rows := make([][]string, 0, len(page.Runs))
	for _, r := range page.Runs {
		rows = append(rows, []string{
			shorten(r.RunID, 16, truncEnd, false),
			r.Status,
			r.TenantID,
			r.AgentID,
			fmt.Sprintf("%d", r.DecisionsCount),
			fmt.Sprintf("%d", r.EffectsCount),
			fmt.Sprintf("%d", r.UnknownEffects),
			fmt.Sprintf("%d", r.Obligations),
		})
	}
	spTable(out, headers, rows)
	switch {
	case page.Truncated && page.Scanned > 0:
		_, _ = fmt.Fprintf(out, "\n%d run(s) (truncated after scanning %d run(s))\n", len(page.Runs), page.Scanned)
	case page.Truncated:
		_, _ = fmt.Fprintf(out, "\n%d run(s) (truncated)\n", len(page.Runs))
	default:
		_, _ = fmt.Fprintf(out, "\n%d run(s)\n", len(page.Runs))
	}
	if page.NextCursor != "" {
		_, _ = fmt.Fprintf(out, "Continue with: %s\n", runsListContinueCommand(cmd, page.NextCursor))
	}
}

func formatRunTapeCharge(run *aiplex.ExecutionRun) (string, bool) {
	if run.BudgetCharged != nil {
		return formatExactCostDecimal(run.BudgetCharged), true
	}
	if run.BudgetUSDCharged > 0 {
		return "USD " + strconv.FormatFloat(run.BudgetUSDCharged, 'f', -1, 64), true
	}
	return "", false
}

func runsInspectCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "inspect <run_id>",
		Short: "Show the summary of one run",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			run, err := newClient().GetRun(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("inspect run: %w", err)
			}
			if spStructured(cmd, run) {
				return nil
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Run %s\n", run.RunID)
			_, _ = fmt.Fprintf(out, "  Status:           %s\n", run.Status)
			_, _ = fmt.Fprintf(out, "  Tenant / Agent:   %s / %s\n", run.TenantID, run.AgentID)
			_, _ = fmt.Fprintf(out, "  Actor / Subject:  %s / %s\n", run.Actor, run.Subject)
			_, _ = fmt.Fprintf(out, "  Plane:            %s\n", run.Plane)
			_, _ = fmt.Fprintf(out, "  Started:          %s\n", run.StartedAt.Format(time.RFC3339))
			if run.EndedAt != nil {
				_, _ = fmt.Fprintf(out, "  Ended:            %s\n", run.EndedAt.Format(time.RFC3339))
			}
			_, _ = fmt.Fprintf(out, "\n  Decisions:        %d\n", run.DecisionsCount)
			_, _ = fmt.Fprintf(out, "  Effects:          %d  (UNKNOWN: %d)\n", run.EffectsCount, run.UnknownEffects)
			_, _ = fmt.Fprintf(out, "  Obligations:      %d\n", run.Obligations)
			_, _ = fmt.Fprintf(out, "  Policy denials:   %d\n", run.PolicyViolations)
			if charge, ok := formatRunTapeCharge(run); ok {
				_, _ = fmt.Fprintf(out, "  Tape charges:     %s (%s)\n", charge, tapeChargeDisclaimer)
			}
			return nil
		},
	}
}

func runsEventsCmd() *cobra.Command {
	var fromSeq int64
	var limit int
	cmd := &cobra.Command{
		Use:   "events <run_id>",
		Short: "Show the ordered timeline for a run",
		Long: `Show a run's journal events in sequence order, one page at a time.
--from-seq is inclusive. When a page is full the command prints the exact
command for the next page.`,
		Example: `  aiplex runs events RUN_ID
  aiplex runs events RUN_ID --from-seq 1000 --limit 500`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if fromSeq < 0 {
				return fmt.Errorf("--from-seq must be 0 or more")
			}
			if limit < 1 {
				return fmt.Errorf("--limit must be 1 or more")
			}
			events, err := newClient().ListRunEvents(cmd.Context(), args[0],
				aiplex.ListRunEventsOpts{FromSeq: fromSeq, Limit: limit})
			if err != nil {
				return fmt.Errorf("list events: %w", err)
			}
			if events == nil {
				events = []aiplex.ExecutionEvent{}
			}
			if spStructured(cmd, events) {
				return nil
			}
			out := cmd.OutOrStdout()
			rows := make([][]string, 0, len(events))
			for _, e := range events {
				rows = append(rows, []string{
					fmt.Sprintf("%d", e.Seq),
					runsTime(e.Timestamp),
					orUnknown(e.Kind),
					dashIfEmpty(e.Tool),
					dashIfEmpty(e.Scope),
				})
			}
			spTable(out, []string{"SEQ", "TS", "KIND", "TOOL", "SCOPE"}, rows)
			fmt.Fprintf(out, "\n%d event(s)\n", len(events))
			if len(events) >= limit {
				next := events[len(events)-1].Seq + 1
				fmt.Fprintf(out, "\nMore: %s\n", runsEventsNextCommand(args[0], next, limit))
			}
			return nil
		},
	}
	cmd.Flags().Int64Var(&fromSeq, "from-seq", 0, "first sequence number to return (inclusive)")
	cmd.Flags().IntVar(&limit, "limit", 1000, "page size")
	return cmd
}

// runsEffectsCmd lists a run's effect events. The outcome comes from the
// event kind; an effect the backend reported as unknown stays "unknown".
func runsEffectsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "effects <run_id>",
		Example: "  aiplex runs effects RUN_ID\n  aiplex runs effects RUN_ID -o json",
		Short:   "Show each action a run took on a tool, and how it ended",
		Long: `Show the run's effect events: started, confirmed, failed, duplicate, or
unknown. An unknown outcome means the backend could not tell whether the
effect happened; it is neither success nor failure. Resolve it with
'aiplex runs reconcile'. The API reads at most the first 10000 events of
the run for this view.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			events, err := newClient().ListRunEffects(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("list effects: %w", err)
			}
			if events == nil {
				events = []aiplex.ExecutionEvent{}
			}
			if spStructured(cmd, events) {
				return nil
			}
			out := cmd.OutOrStdout()
			unknown := 0
			rows := make([][]string, 0, len(events))
			for _, e := range events {
				outcome := runsEffectOutcome(e.Kind)
				if outcome == spUnknown {
					unknown++
				}
				rows = append(rows, []string{fmt.Sprintf("%d", e.Seq), runsTime(e.Timestamp), outcome, dashIfEmpty(e.Tool), dashIfEmpty(e.Scope)})
			}
			spTable(out, []string{"SEQ", "TS", "OUTCOME", "TOOL", "SCOPE"}, rows)
			fmt.Fprintf(out, "\n%d effect(s)", len(events))
			if unknown > 0 {
				fmt.Fprintf(out, ", %d with unknown outcome (see '%s')", unknown, runsRunCommand("reconcile", args[0]))
			}
			fmt.Fprintln(out)
			return nil
		},
	}
}

func runsObligationsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "obligations <run_id>",
		Example: "  aiplex runs obligations RUN_ID",
		Short:   "Show the follow-up work a run owes, such as undoing an action",
		Long: `Show the run's obligation events: follow-up work the run owes, such as
an undo for an effect. Drain them with 'aiplex runs compensate'. The API
reads at most the first 10000 events of the run for this view.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			events, err := newClient().ListRunObligations(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("list obligations: %w", err)
			}
			if events == nil {
				events = []aiplex.ExecutionEvent{}
			}
			if spStructured(cmd, events) {
				return nil
			}
			out := cmd.OutOrStdout()
			rows := make([][]string, 0, len(events))
			for _, e := range events {
				rows = append(rows, []string{fmt.Sprintf("%d", e.Seq), runsTime(e.Timestamp), dashIfEmpty(e.Tool), dashIfEmpty(e.Scope), dashIfEmpty(e.PayloadJSON)})
			}
			spTable(out, []string{"SEQ", "TS", "TOOL", "SCOPE", "DETAIL"}, rows)
			fmt.Fprintf(out, "\n%d obligation(s)\n", len(events))
			return nil
		},
	}
}

type runChargeTotal struct {
	sum   *big.Rat
	scale int
}

func runsBudgetsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "budgets <run_id>",
		Example: "  aiplex runs budgets RUN_ID",
		Short:   "Show the budget charges recorded on a run",
		Long: `Show the run's budget charge events (reported by Tape, not QuotaPlex
settlement). Amounts are rendered as exact decimals without rounding. A charge
whose amount is missing from the event is shown as unknown, and the total says
how many it leaves out. The API reads at most the first 10000 events of the run
for this view.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			events, err := newClient().ListRunBudgets(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("list budgets: %w", err)
			}
			if events == nil {
				events = []aiplex.ExecutionEvent{}
			}
			if spStructured(cmd, events) {
				return nil
			}
			renderRunsBudgets(cmd, events)
			return nil
		},
	}
}

func renderRunsBudgets(cmd *cobra.Command, events []aiplex.ExecutionEvent) {
	out := cmd.OutOrStdout()
	totals := map[string]*runChargeTotal{}
	unknown := 0
	rows := make([][]string, 0, len(events))
	for _, e := range events {
		amount := spUnknown
		if r, scale, currency, ok := runsChargedExact(e.PayloadJSON); ok {
			t := totals[currency]
			if t == nil {
				t = &runChargeTotal{sum: new(big.Rat)}
				totals[currency] = t
			}
			t.sum.Add(t.sum, r)
			if scale > t.scale {
				t.scale = scale
			}
			amount = currency + " " + formatRatExactDecimal(r, scale)
		} else {
			unknown++
		}
		rows = append(rows, []string{fmt.Sprintf("%d", e.Seq), runsTime(e.Timestamp), amount})
	}
	spTable(out, []string{"SEQ", "TS", "AMOUNT"}, rows)
	_, _ = fmt.Fprintf(out, "\n%d charge(s) (%s)\n", len(events), tapeChargeDisclaimer)
	switch {
	case len(events) == 0:
		_, _ = fmt.Fprintln(out, "No budget charges recorded; no total.")
	case unknown == len(events):
		_, _ = fmt.Fprintf(out, "Total charged: unknown (%d charge(s) with unknown amount; %s)\n", unknown, tapeChargeDisclaimer)
	case unknown > 0:
		_, _ = fmt.Fprintf(out, "Total charged: %s (excludes %d charge(s) with unknown amount; %s)\n", formatRunChargeTotals(totals), unknown, tapeChargeDisclaimer)
	default:
		_, _ = fmt.Fprintf(out, "Total charged: %s (%s)\n", formatRunChargeTotals(totals), tapeChargeDisclaimer)
	}
}

func formatRunChargeTotals(totals map[string]*runChargeTotal) string {
	currencies := make([]string, 0, len(totals))
	for c := range totals {
		currencies = append(currencies, c)
	}
	sort.Strings(currencies)
	parts := make([]string, 0, len(currencies))
	for _, c := range currencies {
		t := totals[c]
		parts = append(parts, c+" "+formatRatExactDecimal(t.sum, t.scale))
	}
	return strings.Join(parts, ", ")
}

func formatRatExactDecimal(r *big.Rat, scale int) string {
	if scale < 0 {
		scale = 0
	}
	s := r.FloatString(scale)
	if scale > 0 {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	return s
}

func decimalScaleOf(raw string) int {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		exp, err := strconv.Atoi(s[idx+1:])
		if err != nil {
			return 0
		}
		frac := 0
		if dot := strings.IndexByte(s[:idx], '.'); dot >= 0 {
			frac = idx - dot - 1
		}
		if frac-exp > 0 {
			return frac - exp
		}
		return 0
	}
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		return len(s) - dot - 1
	}
	return 0
}

// runsChargedExact reads an exact decimal charge from a budget event payload
// without floating-point rounding. Prefers H13 budget_charged, falling back to
// exact JSON number parsing of usd_charged. ok is false when absent/malformed.
func runsChargedExact(payload string) (*big.Rat, int, string, bool) {
	if strings.TrimSpace(payload) == "" {
		return nil, 0, "", false
	}
	var p struct {
		BudgetCharged *usageledger.Cost `json:"budget_charged"`
		USDCharged    json.RawMessage   `json:"usd_charged"`
	}
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return nil, 0, "", false
	}
	if p.BudgetCharged != nil {
		return costToExactRat(p.BudgetCharged)
	}
	raw := strings.TrimSpace(string(p.USDCharged))
	if raw == "" || raw == "null" {
		return nil, 0, "", false
	}
	if strings.HasPrefix(raw, `"`) {
		var s string
		if err := json.Unmarshal(p.USDCharged, &s); err != nil {
			return nil, 0, "", false
		}
		raw = strings.TrimSpace(s)
	}
	r, ok := new(big.Rat).SetString(raw)
	if !ok {
		return nil, 0, "", false
	}
	return r, decimalScaleOf(raw), "USD", true
}

func costToExactRat(c *usageledger.Cost) (*big.Rat, int, string, bool) {
	if c == nil || c.Basis == usageledger.BasisUnknown || strings.TrimSpace(c.Amount) == "" {
		return nil, 0, "", false
	}
	amt, ok := new(big.Int).SetString(c.Amount, 10)
	if !ok {
		return nil, 0, "", false
	}
	denom := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(c.Scale)), nil)
	currency := c.Currency
	if currency == "" {
		currency = "USD"
	}
	return new(big.Rat).SetFrac(amt, denom), int(c.Scale), currency, true
}

func runsHealthCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "health",
		Example: "  aiplex runs health",
		Short:   "Check that run events are arriving, and when the last one came in",
		Long: `Show when the API last ingested a run event, whether any run is known,
and how many agent instances use the Tape runtime. Runs need the durable-run
backend (Tape); with none connected the last ingest reads "none recorded".`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			h, err := newClient().GetRunsHealth(cmd.Context())
			if err != nil {
				return fmt.Errorf("runs health: %w", err)
			}
			if spStructured(cmd, h) {
				return nil
			}
			out := cmd.OutOrStdout()
			// An omitted value is unknown: the API could not read it, or it
			// describes the whole deployment and the caller is confined to
			// one tenant. It is never shown as zero.
			last, known, instances := "unknown", "unknown", "unknown"
			switch {
			case h.LastIngestAt == nil:
			case h.LastIngestAt.IsZero():
				last = "none recorded"
			default:
				last = h.LastIngestAt.UTC().Format(time.RFC3339)
			}
			if h.HasRuns != nil {
				known = map[bool]string{true: "yes", false: "no"}[*h.HasRuns]
			}
			if h.TapeInstancesCount != nil {
				instances = strconv.Itoa(*h.TapeInstancesCount)
			}
			fmt.Fprintf(out, "Last ingest:      %s\n", last)
			fmt.Fprintf(out, "Runs known:       %s\n", known)
			fmt.Fprintf(out, "Tape instances:   %s\n", instances)
			actions := "unknown"
			if h.OperatorActionsAvailable != nil {
				if *h.OperatorActionsAvailable {
					actions = "available"
				} else {
					actions = "unavailable (TAPE_URL not set)"
				}
			}
			fmt.Fprintf(out, "Operator actions: %s\n", actions)
			if !h.Now.IsZero() {
				fmt.Fprintf(out, "Server time:      %s\n", h.Now.UTC().Format(time.RFC3339))
			}
			return nil
		},
	}
}

// runsEffectOutcome names an effect event's outcome from its kind. A missing
// kind is shown as unknown and an unrecognised one as itself, never blank.
func runsEffectOutcome(kind string) string {
	switch kind {
	case "effect.begin":
		return "started"
	case "effect.confirmed":
		return "confirmed"
	case "effect.failed":
		return "failed"
	case "effect.duplicate":
		return "duplicate"
	case "effect.unknown", "":
		return spUnknown
	}
	return kind
}

func runsTime(t time.Time) string {
	if t.IsZero() {
		return spUnknown
	}
	return t.UTC().Format(time.RFC3339)
}

func orUnknown(s string) string {
	if s == "" {
		return spUnknown
	}
	return s
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

var runsPlainArg = regexp.MustCompile(`^[A-Za-z0-9._:/@=-]+$`)

// runsShellArg quotes a run id only when the shell would need it, so the
// "More:" hint can be pasted as written.
func runsShellArg(s string) string {
	if runsPlainArg.MatchString(s) {
		return s
	}
	return shellQuote(s)
}

func runsAuditCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "audit <run_id>",
		Short: "Show the operator-action audit trail for a run",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rows, err := newClient().ListRunOperatorAudit(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("audit: %w", err)
			}
			if rows == nil {
				rows = []aiplex.OperatorAudit{}
			}
			if spStructured(cmd, rows) {
				return nil
			}
			out := cmd.OutOrStdout()
			headers := []string{"AT", "ACTION", "ACTOR", "STATUS", "DETAIL"}
			tableRows := make([][]string, 0, len(rows))
			for _, r := range rows {
				detail := r.Reason
				if r.GateName != "" {
					detail = "gate=" + r.GateName
				}
				if r.Error != "" {
					detail = "error: " + r.Error
				}
				tableRows = append(tableRows, []string{
					r.At.Format("15:04:05"),
					r.Action,
					r.Actor,
					r.Status,
					detail,
				})
			}
			spTable(out, headers, tableRows)
			_, _ = fmt.Fprintf(out, "\n%d audit row(s)\n", len(rows))
			return nil
		},
	}
}

func runActionOpts(idempotencyKey string) []aiplex.RunActionOptions {
	if idempotencyKey == "" {
		return nil
	}
	return []aiplex.RunActionOptions{{IdempotencyKey: idempotencyKey}}
}

func runsRedriveCmd() *cobra.Command {
	var idempotencyKey string
	cmd := &cobra.Command{
		Use:   "redrive <run_id>",
		Short: "Re-drive a stuck or finished run: ask it to continue",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := newClient().RedriveRun(cmd.Context(), args[0], runActionOpts(idempotencyKey)...); err != nil {
				return fmt.Errorf("redrive: %w", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ redrive accepted for %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key sent in Idempotency-Key header for safe retries")
	return cmd
}

func runsReconcileCmd() *cobra.Command {
	var idempotencyKey string
	cmd := &cobra.Command{
		Use:   "reconcile <run_id>",
		Short: "Re-check the actions of a run whose outcome is unknown",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := newClient().ReconcileRun(cmd.Context(), args[0], runActionOpts(idempotencyKey)...); err != nil {
				return fmt.Errorf("reconcile: %w", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ reconcile accepted for %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key sent in Idempotency-Key header for safe retries")
	return cmd
}

func runsCancelCmd() *cobra.Command {
	var reason, idempotencyKey string
	cmd := &cobra.Command{
		Use:   "cancel <run_id>",
		Short: "Cancel a run (cooperative — agent checks at next boundary)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := newClient().CancelRun(cmd.Context(), args[0], reason, runActionOpts(idempotencyKey)...); err != nil {
				return fmt.Errorf("cancel: %w", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ cancel accepted for %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "human-readable cancellation reason")
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key sent in Idempotency-Key header for safe retries")
	return cmd
}

func runsSignalCmd() *cobra.Command {
	var gateName, resolution, idempotencyKey string
	cmd := &cobra.Command{
		Use:   "signal <run_id>",
		Short: "Send a signal to a parked run (releases the named gate)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if gateName == "" {
				return fmt.Errorf("--gate-name is required")
			}
			if err := newClient().SignalRun(cmd.Context(), args[0], gateName, resolution, runActionOpts(idempotencyKey)...); err != nil {
				return fmt.Errorf("signal: %w", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ signal accepted for %s on gate %s\n", args[0], gateName)
			return nil
		},
	}
	cmd.Flags().StringVar(&gateName, "gate-name", "", "name of the gate to signal (required)")
	cmd.Flags().StringVar(&resolution, "resolution", "", "JSON-encoded resolution payload")
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key sent in Idempotency-Key header for safe retries")
	return cmd
}

func runsCompensateCmd() *cobra.Command {
	var idempotencyKey string
	cmd := &cobra.Command{
		Use:   "compensate <run_id>",
		Short: "Carry out the follow-up work a run still owes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := newClient().CompensateRun(cmd.Context(), args[0], runActionOpts(idempotencyKey)...); err != nil {
				return fmt.Errorf("compensate: %w", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ compensate accepted for %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key sent in Idempotency-Key header for safe retries")
	return cmd
}

func runsCompactCmd() *cobra.Command {
	var idempotencyKey string
	cmd := &cobra.Command{
		Use:   "compact <run_id>",
		Short: "Clear a settled run's stored payloads now, keeping its audit summary",
		Long: `compact triggers Tape's CompactRun out of band. The retention reactor
handles the scheduled, policy-driven path; this command is the manual
override for ops who want to reclaim payload bytes before the window
expires. Tape will refuse if the run isn't yet settled (open obligations
or UNKNOWN effects).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := newClient().CompactRun(cmd.Context(), args[0], runActionOpts(idempotencyKey)...); err != nil {
				return fmt.Errorf("compact: %w", err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "✓ compact accepted for %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&idempotencyKey, "idempotency-key", "", "idempotency key sent in Idempotency-Key header for safe retries")
	return cmd
}

// runsRunCommand renders "aiplex runs <verb> <run_id>" so the shell hands the
// id to the command as a positional argument even when it starts with "-".
func runsRunCommand(verb, runID string) string {
	if strings.HasPrefix(runID, "-") {
		return "aiplex runs " + verb + " -- " + runsShellArg(runID)
	}
	return "aiplex runs " + verb + " " + runsShellArg(runID)
}

func runsEventsNextCommand(runID string, fromSeq int64, limit int) string {
	if strings.HasPrefix(runID, "-") {
		return fmt.Sprintf("aiplex runs events --from-seq %d --limit %d -- %s", fromSeq, limit, runsShellArg(runID))
	}
	return fmt.Sprintf("aiplex runs events %s --from-seq %d --limit %d", runsShellArg(runID), fromSeq, limit)
}
