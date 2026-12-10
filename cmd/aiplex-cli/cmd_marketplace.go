package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

var marketplacePlanes = []string{
	marketplace.PlaneSkill,
	marketplace.PlaneTool,
	marketplace.PlaneAgent,
	marketplace.PlaneModel,
	marketplace.PlaneMemory,
}

var marketplaceTrustTiers = []string{
	trust.TierUnverified,
	trust.TierEmerging,
	trust.TierTrusted,
	trust.TierVerified,
}

var marketplaceVisibilities = []string{
	string(sharing.VisibilityPrivate),
	string(sharing.VisibilityShared),
	string(sharing.VisibilityTenant),
}

func marketplaceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "marketplace",
		Short: "Browse shared skills, tools, agents, models and memory namespaces and inspect usage analytics",
		Long: `Discover sanitized, sharing-authorized and policy-filtered skills, tool
connections, agents, models and memory namespaces in the tenant marketplace, and
inspect authoritative managed usage, latency, cost and version deltas.

Unknown trust scores, sample counts, adoption counts, success rates, latencies
and partial or mixed-currency costs are shown as "unknown", never as zero.`,
		Example: `  aiplex marketplace list
  aiplex marketplace list --plane skill --min-trust-tier trusted
  aiplex marketplace list --plane memory
  aiplex marketplace analytics --since 7d -o wide`,
	}
	cmd.AddCommand(marketplaceListCmd(), marketplaceAnalyticsCmd())
	return cmd
}

func marketplaceListCmd() *cobra.Command {
	var (
		plane, query, tag, minTrustTier, visibility string
		includeUnadmitted                           bool
		limit, offset                               int
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "Browse and filter shared skills, tool connections, agents, models and memory namespaces",
		Long: `List sanitized, sharing-authorized and policy-filtered marketplace assets across
skills, tool connections, agents, models and memory namespaces.

Unknown trust scores, sample counts, distinct principal counts, workforce user
counts and distinct group counts are shown as "unknown", never as zero.`,
		Example: `  aiplex marketplace list
  aiplex marketplace list --plane skill --min-trust-tier emerging --query review
  aiplex marketplace list --plane model -o wide
  aiplex marketplace list --tag env=prod --visibility tenant -o wide
  aiplex marketplace list --limit 20 --offset 20 -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			plane = strings.TrimSpace(plane)
			if plane != "" && !marketplace.ValidPlane(plane) {
				return usageError(fmt.Sprintf("invalid --plane %q: must be skill, tool, agent, model or memory", plane))
			}
			minTrustTier = strings.TrimSpace(minTrustTier)
			if minTrustTier != "" {
				if r, ok := trust.TierRank(minTrustTier); !ok || r < 0 {
					return usageError(fmt.Sprintf("invalid --min-trust-tier %q: must be unverified, emerging, trusted or verified", minTrustTier))
				}
			}
			visibility = strings.TrimSpace(visibility)
			if visibility != "" && !sharing.ValidVisibility(sharing.Visibility(visibility)) {
				return usageError(fmt.Sprintf("invalid --visibility %q: must be private, shared or tenant", visibility))
			}
			if cmd.Flags().Changed("limit") && (limit < 1 || limit > marketplace.MaxLimit) {
				return usageError(fmt.Sprintf("--limit must be between 1 and %d", marketplace.MaxLimit))
			}
			if limit < 0 {
				return usageError(fmt.Sprintf("--limit must be between 1 and %d", marketplace.MaxLimit))
			}
			if offset < 0 {
				return usageError("--offset must be 0 or more")
			}

			page, err := newClient().ListMarketplace(cmd.Context(), &aiplex.MarketplaceListOptions{
				Plane:             plane,
				Query:             query,
				Tag:               tag,
				MinTrustTier:      minTrustTier,
				Visibility:        visibility,
				IncludeUnadmitted: includeUnadmitted,
				Limit:             limit,
				Offset:            offset,
			})
			if err != nil {
				return fmt.Errorf("list marketplace: %w", err)
			}
			if spStructured(cmd, page) {
				return nil
			}
			renderMarketplaceList(cmd.OutOrStdout(), page, plane, query, tag, minTrustTier, visibility, includeUnadmitted, limit)
			return nil
		},
	}

	fl := cmd.Flags()
	fl.StringVar(&plane, "plane", "", "Filter by plane: skill, tool, agent, model or memory")
	fl.StringVar(&query, "query", "", "Substring match on ID, name, description or capabilities")
	fl.StringVar(&tag, "tag", "", "Filter by tag (key=value, key:value or tag key)")
	fl.StringVar(&minTrustTier, "min-trust-tier", "", "Minimum trust tier: unverified, emerging, trusted or verified")
	fl.StringVar(&visibility, "visibility", "", "Filter by visibility: private, shared or tenant")
	fl.BoolVar(&includeUnadmitted, "include-unadmitted", false, "Include quarantined or policy-unadmitted assets (operators only)")
	fl.IntVar(&limit, "limit", 0, fmt.Sprintf("Page size, 1 to %d (default %d)", marketplace.MaxLimit, marketplace.DefaultLimit))
	fl.IntVar(&offset, "offset", 0, "Zero-based pagination offset")

	_ = cmd.RegisterFlagCompletionFunc("plane", cobra.FixedCompletions(marketplacePlanes, cobra.ShellCompDirectiveNoFileComp))
	_ = cmd.RegisterFlagCompletionFunc("min-trust-tier", cobra.FixedCompletions(marketplaceTrustTiers, cobra.ShellCompDirectiveNoFileComp))
	_ = cmd.RegisterFlagCompletionFunc("visibility", cobra.FixedCompletions(marketplaceVisibilities, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func renderMarketplaceList(out io.Writer, page *marketplace.CatalogPage, plane, query, tag, minTrustTier, visibility string, includeUnadmitted bool, limit int) {
	if len(page.Entries) == 0 {
		_, _ = fmt.Fprintln(out, "No marketplace assets match.")
		return
	}
	t := newTable(
		keyCol("ID"),
		col("PLANE"),
		wideCol("KIND"),
		col("NAME"),
		col("VERSION"),
		col("VISIBILITY"),
		idCol("OWNER"),
		col("TRUST TIER"),
		col("SCORE"),
		col("SAMPLES"),
		wideCol("PRINCIPALS"),
		wideCol("WORKFORCE USERS"),
		wideCol("GROUPS"),
		wideCol("CAPABILITIES"),
		wideCol("DIGEST").trunc(truncMiddle),
		wideCol("DESCRIPTION"),
	)
	for _, e := range page.Entries {
		t.add(
			e.ID,
			e.Plane,
			spDash(e.ResourceKind),
			spDash(e.Name),
			spDash(e.LatestVersion),
			spDash(string(e.Visibility)),
			formatResourceOwner(e.Owner),
			spDash(e.TrustTier),
			formatTrustScore(e.TrustScore),
			formatTrustInt64(e.SampleCount),
			formatTrustInt64(e.DistinctPrincipals),
			formatTrustInt64(e.DistinctWorkforceUsers),
			formatTrustInt64(e.DistinctGroups),
			spJoin(e.Capabilities),
			spDash(e.LatestDigest),
			spDash(e.Description),
		)
	}
	t.render(out)

	start := page.Offset + 1
	end := page.Offset + len(page.Entries)
	_, _ = fmt.Fprintf(out, "\nShowing %d-%d of %d asset(s)\n", start, end, page.Total)
	if end < page.Total {
		_, _ = fmt.Fprintf(out, "More: %s\n", marketplaceListNextCommand(plane, query, tag, minTrustTier, visibility, includeUnadmitted, limit, end))
	}
}

func marketplaceListNextCommand(plane, query, tag, minTrustTier, visibility string, includeUnadmitted bool, limit, nextOffset int) string {
	parts := []string{"aiplex marketplace list"}
	if plane != "" {
		parts = append(parts, "--plane "+runsShellArg(plane))
	}
	if query != "" {
		parts = append(parts, "--query "+runsShellArg(query))
	}
	if tag != "" {
		parts = append(parts, "--tag "+runsShellArg(tag))
	}
	if minTrustTier != "" {
		parts = append(parts, "--min-trust-tier "+runsShellArg(minTrustTier))
	}
	if visibility != "" {
		parts = append(parts, "--visibility "+runsShellArg(visibility))
	}
	if includeUnadmitted {
		parts = append(parts, "--include-unadmitted")
	}
	if limit > 0 {
		parts = append(parts, "--limit "+strconv.Itoa(limit))
	}
	parts = append(parts, "--offset "+strconv.Itoa(nextOffset))
	return strings.Join(parts, " ")
}

func marketplaceAnalyticsCmd() *cobra.Command {
	var (
		plane, resourceID, since, until string
		includeReported                 bool
		limit                           int
	)
	cmd := &cobra.Command{
		Use:   "analytics",
		Short: "Show usage, latency, cost and version deltas for skills, tools, agents and models",
		Long: `Report authoritative managed usage, success rates, p50/p95 latencies, costs and
version deltas across marketplace skills, tool connections, agents and models.

Unknown success rates, latencies, reported counts and partial or mixed-currency
costs are shown as "unknown", never as zero. Pass --include-reported to show a
separate advisory reported count alongside authoritative managed metrics.`,
		Example: `  aiplex marketplace analytics
  aiplex marketplace analytics --plane skill --since 7d
  aiplex marketplace analytics --plane model --since 7d
  aiplex marketplace analytics --resource-id code-review --include-reported -o wide
  aiplex marketplace analytics --since 24h --limit 50 -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			plane = strings.TrimSpace(plane)
			if plane != "" && !marketplace.ValidPlane(plane) {
				return usageError(fmt.Sprintf("invalid --plane %q: must be skill, tool, agent, model or memory", plane))
			}
			now := time.Now()
			sinceT, err := parseUsageTime(since, now)
			if err != nil {
				return usageError(fmt.Sprintf("--since: %v", err))
			}
			untilT, err := parseUsageTime(until, now)
			if err != nil {
				return usageError(fmt.Sprintf("--until: %v", err))
			}
			if !sinceT.IsZero() && !untilT.IsZero() && untilT.Before(sinceT) {
				return usageError("--until must not precede --since")
			}
			if cmd.Flags().Changed("limit") && (limit < 1 || limit > marketplace.MaxLimit) {
				return usageError(fmt.Sprintf("--limit must be between 1 and %d", marketplace.MaxLimit))
			}
			if limit < 0 {
				return usageError(fmt.Sprintf("--limit must be between 1 and %d", marketplace.MaxLimit))
			}

			report, err := newClient().GetMarketplaceAnalytics(cmd.Context(), &aiplex.MarketplaceAnalyticsOptions{
				Plane:           plane,
				ResourceID:      resourceID,
				Since:           sinceT,
				Until:           untilT,
				IncludeReported: includeReported,
				Limit:           limit,
			})
			if err != nil {
				return fmt.Errorf("marketplace analytics: %w", err)
			}
			if spStructured(cmd, report) {
				return nil
			}
			renderMarketplaceAnalytics(cmd.OutOrStdout(), report, includeReported)
			return nil
		},
	}

	fl := cmd.Flags()
	fl.StringVar(&plane, "plane", "", "Filter by plane: skill, tool, agent, model or memory")
	fl.StringVar(&resourceID, "resource-id", "", "Filter by skill, tool connection, agent, model or memory namespace ID")
	fl.StringVar(&since, "since", "", "Start of window: duration like 24h, 7d, or an RFC3339 time")
	fl.StringVar(&until, "until", "", "End of window (exclusive): duration ago like 1h, or an RFC3339 time")
	fl.BoolVar(&includeReported, "include-reported", false, "Include separate advisory client-reported counts")
	fl.IntVar(&limit, "limit", 0, fmt.Sprintf("Max rows to return, 1 to %d (default %d)", marketplace.MaxLimit, marketplace.DefaultLimit))

	_ = cmd.RegisterFlagCompletionFunc("plane", cobra.FixedCompletions(marketplacePlanes, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func renderMarketplaceAnalytics(out io.Writer, report *marketplace.AnalyticsReport, includeReported bool) {
	if len(report.Rows) == 0 {
		_, _ = fmt.Fprintln(out, "No marketplace analytics match.")
		if report.Truncated {
			_, _ = fmt.Fprintln(out, "WARNING: truncated - analytics scan or limit bound reached; narrow the window with --since/--until.")
		}
		return
	}

	showReported := includeReported
	hasActivations := false
	for _, r := range report.Rows {
		if r.ReportedCount != nil || r.ReportedUniquePrincipals != nil {
			showReported = true
		}
		if r.Activations != nil {
			hasActivations = true
		}
	}

	var unknownCostRows int
	var totalUnknownCostInvocations int64
	t := newTable(marketplaceAnalyticsColumns(showReported, hasActivations)...)
	for _, r := range report.Rows {
		hasCompleteCost := (len(r.Cost) > 0 || r.TotalCostMinor != nil) && r.UnknownCostCount == 0
		if !hasCompleteCost {
			unknownCostRows++
			totalUnknownCostInvocations += r.UnknownCostCount
		}
		t.add(marketplaceAnalyticsCells(r, showReported, hasActivations)...)
	}
	t.render(out)

	if unknownCostRows > 0 {
		_, _ = fmt.Fprintf(out, "\nNote: %d row(s) have unknown or partial unknown cost (%d invocation(s) with unknown cost); unknown values remain unknown, never 0.\n", unknownCostRows, totalUnknownCostInvocations)
	}
	if showReported {
		_, _ = fmt.Fprintln(out, "Note: REPORTED (ADVISORY) counts reflect client-reported telemetry and are kept separate from authoritative managed metrics.")
	}
	if hasActivations {
		_, _ = fmt.Fprintln(out, "Note: CORROBORATED counts reported skill activations matching an authoritative managed trace (same verified principal + W3C traceparent or request ID); attributed LLM totals may overlap across co-activated skills and unknown values remain unknown.")
	}
	renderMarketplaceDeltas(out, report.Deltas)
	if report.Truncated {
		_, _ = fmt.Fprintln(out, "\nWARNING: truncated - analytics scan or limit bound reached; narrow the window with --since/--until or adjust --limit.")
	}
}

func marketplaceAnalyticsColumns(showReported, hasActivations bool) []column {
	cols := []column{
		keyCol("RESOURCE"),
		col("PLANE"),
		wideCol("KIND"),
		col("VERSION"),
		wideCol("DIGEST").trunc(truncMiddle),
		col("INVOCATIONS"),
		wideCol("OK"),
		wideCol("ERR"),
		wideCol("DENIED"),
		col("SUCCESS"),
		col("P50"),
		col("P95"),
		wideCol("PRINCIPALS"),
		wideCol("GROUPS"),
		col("COST").trunc(truncNever),
		wideCol("UNKNOWN COST"),
	}
	if showReported {
		cols = append(cols, col("REPORTED (ADVISORY)"), wideCol("REPORTED PRINCIPALS"))
	}
	if hasActivations {
		cols = append(cols,
			col("CORROBORATED"),
			wideCol("TRIGGERS (E/P/N/U)"),
			wideCol("ATTR LLM COST").trunc(truncNever),
			wideCol("ATTR CACHE"),
		)
	}
	return cols
}

func marketplaceAnalyticsCells(r marketplace.AnalyticsRow, showReported, hasActivations bool) []string {
	cells := []string{
		r.ResourceID,
		r.Plane,
		spDash(r.ResourceKind),
		spDash(r.Version),
		spDash(r.Digest),
		strconv.FormatInt(r.Invocations, 10),
		strconv.FormatInt(r.OKCount, 10),
		strconv.FormatInt(r.ErrorCount, 10),
		strconv.FormatInt(r.DeniedCount, 10),
		formatTrustRatio(r.SuccessRate),
		formatLatencyMS(r.LatencyP50MS),
		formatLatencyMS(r.LatencyP95MS),
		strconv.FormatInt(r.UniquePrincipals, 10),
		strconv.FormatInt(r.UniqueGroups, 10),
		formatAnalyticsCost(r),
		strconv.FormatInt(r.UnknownCostCount, 10),
	}
	if showReported {
		cells = append(cells, formatTrustInt64(r.ReportedCount), formatTrustInt64(r.ReportedUniquePrincipals))
	}
	if hasActivations {
		cells = append(cells, formatAnalyticsActivationCells(r)...)
	}
	return cells
}

func formatAnalyticsActivationCells(r marketplace.AnalyticsRow) []string {
	if r.Activations == nil {
		if r.Plane == marketplace.PlaneSkill {
			return []string{spUnknown, spUnknown, spUnknown, spUnknown}
		}
		return []string{spDash(""), spDash(""), spDash(""), spDash("")}
	}
	a := r.Activations
	return []string{
		fmt.Sprintf("%d/%d", a.CorroboratedActivations, a.ReportedActivations),
		fmt.Sprintf("%d/%d/%d/%d", a.CorroboratedExplicit, a.CorroboratedProactive, a.CorroboratedNested, a.CorroboratedTriggerUnknown),
		formatAttributedLLMCost(a),
		formatTrustRatio(a.ManagedCacheHitRatio),
	}
}

func renderMarketplaceDeltas(out io.Writer, deltas []marketplace.VersionDelta) {
	if len(deltas) == 0 {
		return
	}
	_, _ = fmt.Fprintln(out, "\nVersion deltas")
	dt := newTable(
		keyCol("ASSET"),
		col("PLANE"),
		col("FROM"),
		col("TO"),
		col("SUCCESS DELTA"),
		col("P95 CHANGE"),
		wideCol("FROM DIGEST").trunc(truncMiddle),
		wideCol("TO DIGEST").trunc(truncMiddle),
		col("NOTES"),
	)
	for _, d := range deltas {
		dt.add(
			d.AssetID,
			d.Plane,
			spDash(d.FromVersion),
			spDash(d.ToVersion),
			formatSuccessDelta(d.SuccessRateDelta),
			formatLatencyMS(d.FromP95MS)+" -> "+formatLatencyMS(d.ToP95MS),
			spDash(d.FromDigest),
			spDash(d.ToDigest),
			spDash(d.Notes),
		)
	}
	dt.render(out)
}

func formatLatencyMS(v *int64) string {
	if v == nil {
		return spUnknown
	}
	return strconv.FormatInt(*v, 10) + "ms"
}

func formatAttributedLLMCost(a *marketplace.SkillActivationAnalytics) string {
	if a == nil || a.ManagedLLMRecords == 0 || len(a.ManagedCost) == 0 {
		return spUnknown
	}
	parts := make([]string, 0, len(a.ManagedCost))
	for _, c := range a.ManagedCost {
		parts = append(parts, aiplex.FormatCostTotal(c))
	}
	joined := strings.Join(parts, ", ")
	if a.ManagedUnknownCostRecords > 0 {
		return fmt.Sprintf("unknown (partial unknown: known %s, %d unknown)", joined, a.ManagedUnknownCostRecords)
	}
	return joined
}

func formatAnalyticsCost(r marketplace.AnalyticsRow) string {
	if len(r.Cost) > 0 {
		parts := make([]string, 0, len(r.Cost))
		for _, c := range r.Cost {
			parts = append(parts, aiplex.FormatCostTotal(c))
		}
		joined := strings.Join(parts, ", ")
		if r.UnknownCostCount > 0 {
			return fmt.Sprintf("unknown (partial unknown: known %s, %d unknown)", joined, r.UnknownCostCount)
		}
		return joined
	}
	if r.TotalCostMinor != nil {
		if r.Currency != "" {
			return r.Currency + " " + *r.TotalCostMinor
		}
		return *r.TotalCostMinor
	}
	if r.KnownCostMinor != nil {
		known := *r.KnownCostMinor
		if r.Currency != "" {
			known = r.Currency + " " + known
		}
		if r.UnknownCostCount > 0 {
			return fmt.Sprintf("unknown (partial unknown: known %s, %d unknown)", known, r.UnknownCostCount)
		}
		return fmt.Sprintf("unknown (partial unknown: known %s)", known)
	}
	if r.UnknownCostCount > 0 {
		return fmt.Sprintf("unknown (%d unknown)", r.UnknownCostCount)
	}
	return spUnknown
}

func formatSuccessDelta(v *float64) string {
	if v == nil {
		return spUnknown
	}
	return fmt.Sprintf("%+.1f%%", *v*100)
}
