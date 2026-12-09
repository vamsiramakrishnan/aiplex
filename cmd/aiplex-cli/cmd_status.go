package main

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show dashboard summary",
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			ctx := context.Background()

			stats, err := c.GetDashboardStats(ctx)
			if err != nil {
				return fmt.Errorf("get stats: %w", err)
			}

			// -o json stays the stats object exactly as before: scripts read it.
			if output == "json" {
				printJSON(stats)
				return nil
			}

			writeStatus(cmd.OutOrStdout(), stats, fetchManagedUsage(ctx, c, time.Now()))
			return nil
		},
	}
}

// writeStatus prints the dashboard. Each figure says what it counts and over
// which window: the usage block is managed usage on every plane in the last
// 24 hours, policy denials are the last 24 hours, and delegations are every
// recorded delegation, of any age.
func writeStatus(w io.Writer, s *aiplex.DashboardStats, u managedUsage) {
	fmt.Fprintln(w, "AIPlex Dashboard")
	fmt.Fprintln(w, "════════════════════════════════════════")
	fmt.Fprintf(w, "  Instances: %d total, %d running\n", s.TotalInstances, s.RunningInstances)
	fmt.Fprintf(w, "  Agents:    %d registered\n", s.RegisteredAgents)
	fmt.Fprintf(w, "  %s\n", dashPlanesLine(s))
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Per Plane:")
	for _, p := range dashPlaneCounts(s) {
		fmt.Fprintf(w, "  %-11s %d instances\n", p.name+":", p.count)
	}
	fmt.Fprintln(w)
	block := managedUsageBlock(s, u)
	fmt.Fprintln(w, block.heading)
	for _, row := range block.rows {
		fmt.Fprintf(w, "  %-13s %s\n", row[0]+":", row[1])
	}
	for _, note := range block.notes {
		fmt.Fprintf(w, "  NOTE: %s\n", note)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%s %d\n", dashDenialsLabel, s.PolicyDenials)
	fmt.Fprintln(w, dashDelegationsLine(s))
}

// Labels shared by `aiplex status` and the `aiplex tui` dashboard.
const (
	dashUsageHeading  = "Managed usage, all planes, last 24h:"
	dashLegacyHeading = "Legacy registry usage records, last 24h (no usage ledger is configured):"
	dashDenialsLabel  = "Policy denials, last 24h:"
	// dashUsageWindow is the window of the usage block.
	dashUsageWindow = 24 * time.Hour
)

// dashPlanesLine counts the planes that have at least one instance, of any
// status: a failed or stopped instance counts, so this is not "active".
func dashPlanesLine(s *aiplex.DashboardStats) string {
	return fmt.Sprintf("Planes with instances: %d", s.ActivePlanes)
}

// dashDelegationsLine reports the delegation count for what it is: every
// delegation recorded, with no time window (the stats field is named
// a2a_delegations_24h but the API counts all of them), and reported history
// that does not prove the work ran.
func dashDelegationsLine(s *aiplex.DashboardStats) string {
	count := s.DelegationsRecordedTotal
	if count == 0 && s.A2ADelegations != 0 {
		count = s.A2ADelegations
	}
	return fmt.Sprintf("Recorded delegations, all time: %d (reported history, not proof of execution)", count)
}

type dashPlaneCount struct {
	name  string
	count int
}

func dashPlaneCounts(s *aiplex.DashboardStats) []dashPlaneCount {
	return []dashPlaneCount{
		{"MCPlex", s.MCPlexInstances},
		{"A2APlex", s.A2APlexInstances},
		{"LLMPlex", s.LLMPlexInstances},
		{"SkillsPlex", s.SkillsPlexInstances},
	}
}

// managedUsage is the last 24 hours of managed usage on every plane, read from
// the usage ledger summary. err is set when the summary could not be read.
type managedUsage struct {
	summary *aiplex.UsageLedgerSummary
	err     error
}

// fetchManagedUsage reads GET /api/v1/usage/summary for managed records since
// now minus 24 hours, grouped by plane and tool name as the dashboard stats
// are, so requests, tokens, tool calls and cost all come from one answer. The
// text output takes cost only from here: the stats' daily_cost_usd is a float
// that mixes settled and estimated bases (-o json still prints it).
func fetchManagedUsage(ctx context.Context, c *aiplex.Client, now time.Time) managedUsage {
	summary, err := c.SummarizeUsage(ctx, aiplex.UsageSummaryQuery{
		UsageFilter: aiplex.UsageFilter{Source: usageledger.SourceManaged, Since: now.Add(-dashUsageWindow)},
		GroupBy:     []string{"plane", "tool_name"},
	})
	if err != nil {
		return managedUsage{err: err}
	}
	for _, g := range summary.Groups {
		for _, cost := range g.Cost {
			if _, err := aiplex.FormatMoney(cost.Amount, cost.Scale); err != nil {
				// An amount that cannot be added exactly is not dropped from the total.
				return managedUsage{err: fmt.Errorf("the usage summary carried an invalid %s amount", cost.Currency)}
			}
		}
	}
	return managedUsage{summary: summary}
}

// mergeDashGroups adds the plane and tool groups back into one total, as the
// dashboard stats do, and counts tool calls: MCPlex requests that name a tool
// (a tools/list exchange names none). Cost totals are added exactly, per
// currency and per basis; totals of different bases are kept apart.
func mergeDashGroups(groups []usageledger.SummaryGroup) (usageledger.SummaryGroup, int64) {
	total := usageledger.SummaryGroup{Tokens: map[string]int64{}, TokensUnknown: map[string]int64{}}
	var toolCalls int64
	byBasis := map[string][]usageledger.CostTotal{}
	for _, g := range groups {
		total.Records += g.Records
		total.Requests += g.Requests
		total.UnknownUsageRecords += g.UnknownUsageRecords
		total.UnknownCostRecords += g.UnknownCostRecords
		total.BoundedUsageRecords += g.BoundedUsageRecords
		total.CachedResponseRecords += g.CachedResponseRecords
		for name, v := range g.Tokens {
			total.Tokens[name] += v
		}
		for name, v := range g.TokensUnknown {
			total.TokensUnknown[name] += v
		}
		for _, c := range g.Cost {
			byBasis[c.Basis] = append(byBasis[c.Basis], c)
		}
		if g.Key["plane"] == usageledger.PlaneMCP && g.Key["tool_name"] != "" {
			toolCalls += g.Requests
		}
	}
	bases := make([]string, 0, len(byBasis))
	for basis := range byBasis {
		bases = append(bases, basis)
	}
	sort.Strings(bases)
	for _, basis := range bases {
		total.Cost = append(total.Cost, usageledger.SumCostTotals(byBasis[basis])...)
	}
	return total, toolCalls
}

// dashUsageBlock is the usage block: a heading, label/value rows and notes.
type dashUsageBlock struct {
	heading string
	rows    [][2]string
	notes   []string
}

func managedUsageBlock(s *aiplex.DashboardStats, u managedUsage) dashUsageBlock {
	if u.err == nil && u.summary != nil {
		return ledgerUsageBlock(u.summary)
	}
	return statsUsageBlock(s, u.err)
}

// ledgerUsageBlock shows the usage ledger summary. Requests, tokens, tool
// calls and cost all come from that one answer, so they describe the same
// records.
func ledgerUsageBlock(summary *aiplex.UsageLedgerSummary) dashUsageBlock {
	b := dashUsageBlock{heading: dashUsageHeading}
	if len(summary.Groups) == 0 {
		b.rows = [][2]string{
			{"Cost", "none (no managed records)"},
			{"Tokens", "none (no managed records)"},
			{"Requests", "0"},
			{"Tool calls", "0"},
		}
		b.notes = dashSummaryNotes(summary)
		return b
	}
	g, toolCalls := mergeDashGroups(summary.Groups)
	b.rows = append(b.rows, [2]string{"Cost", dashCostTotals(g)})
	if g.UnknownCostRecords > 0 {
		b.rows = append(b.rows, [2]string{"Unknown cost", fmt.Sprintf("%d of %d records (no price), not in the cost", g.UnknownCostRecords, g.Records)})
	}
	b.rows = append(b.rows,
		[2]string{"Tokens", dashLedgerTokens(g)},
		[2]string{"Requests", strconv.FormatInt(g.Requests, 10)},
		[2]string{"Tool calls", strconv.FormatInt(toolCalls, 10)},
	)
	if g.BoundedUsageRecords > 0 {
		b.notes = append(b.notes, fmt.Sprintf("%d records have bounded usage (lower_bound, ambiguous or partial); their token counts are not final.", g.BoundedUsageRecords))
	}
	b.notes = append(b.notes, dashSummaryNotes(summary)...)
	return b
}

// statsUsageBlock is shown when the usage summary could not be read. Cost is
// not shown at all, never as $0.00; requests and tokens are the dashboard
// stats' own counts.
func statsUsageBlock(s *aiplex.DashboardStats, err error) dashUsageBlock {
	b := dashUsageBlock{heading: dashUsageHeading}
	if s.UsageSource == "legacy-store" {
		b.heading = dashLegacyHeading
	}
	b.rows = [][2]string{
		{"Cost", dashSummaryUnavailable(err)},
		{"Tokens", dashStatsTokens(s)},
		{"Requests", dashCount(s.DailyRequests)},
		{"Tool calls", dashCount(s.ToolCalls)},
	}
	if err != nil {
		b.notes = append(b.notes, fmt.Sprintf("The usage summary could not be read (%v). Cost is read only from it; tokens, requests and tool calls are the dashboard stats' counts.", err))
	}
	return b
}

// dashSummaryUnavailable says why the cost is not shown.
func dashSummaryUnavailable(err error) string {
	if aiplex.IsForbidden(err) || aiplex.IsUnauthorized(err) {
		return "not visible to your roles"
	}
	return "unavailable"
}

// dashCostTotals lists each exact per-currency, per-basis total. Totals of
// different bases are not added together.
func dashCostTotals(g usageledger.SummaryGroup) string {
	if len(g.Cost) == 0 {
		if g.UnknownCostRecords == 0 && g.CachedResponseRecords > 0 {
			return fmt.Sprintf("none charged (%d cached responses)", g.CachedResponseRecords)
		}
		return usageUnknown
	}
	parts := make([]string, 0, len(g.Cost))
	for _, c := range g.Cost {
		parts = append(parts, aiplex.FormatCostTotal(c))
	}
	return strings.Join(parts, "; ")
}

// dashLedgerTokens adds input and output tokens over the records that
// reported them, and says per counter how many records did not. Tool and
// agent exchanges carry no token counts.
func dashLedgerTokens(g usageledger.SummaryGroup) string {
	in, hasIn := g.Tokens[usageledger.CounterInput]
	out, hasOut := g.Tokens[usageledger.CounterOutput]
	ui, uo := g.TokensUnknown[usageledger.CounterInput], g.TokensUnknown[usageledger.CounterOutput]
	switch {
	case !hasIn && !hasOut:
		return usageUnknown
	case !hasOut:
		return fmt.Sprintf("%d input, output unknown", in) + dashMissing(g.Records, "input", ui)
	case !hasIn:
		return fmt.Sprintf("%d output, input unknown", out) + dashMissing(g.Records, "output", uo)
	}
	text := strconv.FormatInt(in+out, 10) + " input + output"
	if ui > 0 || uo > 0 {
		text += fmt.Sprintf(" (of %d records, %d have no input count and %d no output count)", g.Records, ui, uo)
	}
	return text
}

// dashMissing says how many records have no count for one counter.
func dashMissing(records int64, counter string, missing int64) string {
	if missing == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d of %d records have no %s count)", missing, records, counter)
}

func dashStatsTokens(s *aiplex.DashboardStats) string {
	if s.DailyTokens == nil {
		return usageUnknown
	}
	text := strconv.FormatInt(*s.DailyTokens, 10) + " input + output"
	if s.DailyUnknownUsageRecords > 0 {
		text += fmt.Sprintf(" (%d records reported no usage)", s.DailyUnknownUsageRecords)
	}
	return text
}

func dashSummaryNotes(summary *aiplex.UsageLedgerSummary) []string {
	var notes []string
	if summary.Truncated {
		notes = append(notes, fmt.Sprintf("The usage summary was truncated after %d records: the figures cover only the newest records.", summary.RecordsScanned))
	}
	return append(notes, summary.Notes...)
}

// dashCount renders a nullable count.
func dashCount(v *int64) string {
	if v == nil {
		return usageUnknown
	}
	return fmt.Sprintf("%d", *v)
}
