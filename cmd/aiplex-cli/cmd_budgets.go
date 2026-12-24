package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func budgetsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "budgets",
		Aliases: []string{"budget"},
		Short:   "Budgets: team and project limits above per-caller quota",
		Long: `A budget caps cost, tokens or requests for a team, project, access point or
other set of callers, over a calendar month, week or day (or tumbling N-hour
windows). Budgets form a tree: a request draws from its own budget and every
parent, and is refused when any one is exhausted. QuotaPlex enforces them, so
QuotaPlex must be enabled (aiplex dev --quota does this locally).

  aiplex budgets create platform --name "Platform team" --unit cost --currency USD --amount 250.00 --window month --group platform-eng
  aiplex budgets status platform
  aiplex budgets preview --group platform-eng --access-point ide

Cost budgets need a price for every model they count. A model with no price is
refused by default (--on-unknown-cost deny); allow_and_flag admits it and counts
it as unknown cost instead.

A cost budget counts model calls only, unless it is created or updated with
--include-tool-calls: then managed tool calls draw their price too, and a tool
call with no price is treated like a model with no price. Deployment actions are
not tool calls for this purpose: they are never charged or refused by it.`,
		Example:     "  aiplex budgets list\n  aiplex budgets status platform",
		Annotations: map[string]string{"kind": "budget"},
	}
	cmd.AddCommand(budgetsListCmd(), budgetsGetCmd(), budgetsCreateCmd(), budgetsUpdateCmd(), budgetsDeleteCmd(), budgetsStatusCmd(), budgetsPreviewCmd(), budgetsAdjustmentsCmd(), budgetsTopUpCmd(), budgetsBulkAdjustCmd(), budgetsReplayCmd())
	registerLister("budgets", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		return resourceIDs(ctx, c, aiplex.Budgets)
	})
	return cmd
}

var (
	budgetWindowHours   = regexp.MustCompile(`^([1-9][0-9]{0,3})h$`)
	budgetWindowMinutes = regexp.MustCompile(`^([1-9][0-9]{0,5})m$`)
)

// budgetLimitText renders "250.00 USD", "1000000 tokens" or "5000 requests".
func budgetLimitText(unit, currency, amount string) string {
	if unit == budgets.UnitCost {
		return amount + " " + currency
	}
	return amount + " " + unit
}

func budgetWindowText(w budgets.Window) string {
	switch w.Kind {
	case budgets.WindowTumbling:
		base := fmt.Sprintf("every %dh", w.Hours)
		if w.Minutes > 0 {
			base = fmt.Sprintf("every %dm", w.Minutes)
		}
		if w.Anchor != "" {
			return base + " (anchor " + w.Anchor + ")"
		}
		return base
	case budgets.WindowRolling:
		if w.Minutes > 0 {
			return fmt.Sprintf("rolling %dm", w.Minutes)
		}
		return fmt.Sprintf("rolling %dh", w.Hours)
	default:
		if w.Unit == "" && w.TimeZone == "" {
			return ""
		}
		return fmt.Sprintf("%s (%s)", w.Unit, w.TimeZone)
	}
}

func budgetSummaryLimitAndWindow(s budgets.Budget) (string, string) {
	if len(s.Windows) == 0 {
		return budgetLimitText(s.Limit.Unit, s.Limit.Currency, s.Limit.Amount), budgetWindowText(s.Window)
	}
	if len(s.Windows) == 1 {
		ws := s.Windows[0]
		return budgetLimitText(ws.Limit.Unit, ws.Limit.Currency, ws.Limit.Amount), budgetWindowText(ws.Window)
	}
	parts := make([]string, 0, len(s.Windows))
	winParts := make([]string, 0, len(s.Windows))
	for _, ws := range s.Windows {
		parts = append(parts, ws.ID+":"+budgetLimitText(ws.Limit.Unit, ws.Limit.Currency, ws.Limit.Amount))
		winParts = append(winParts, ws.ID+":"+budgetWindowText(ws.Window))
	}
	return strings.Join(parts, ", "), strings.Join(winParts, ", ")
}

func budgetsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List budgets (admin or deployer)",
		Example: "  aiplex budgets list\n  aiplex budgets list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			stored, err := newClient().ListResources(cmd.Context(), aiplex.Budgets)
			if err != nil {
				return fmt.Errorf("list budgets: %w", err)
			}
			list := make([]any, 0, len(stored))
			t := newTable(keyCol("ID"), col("NAME"), idCol("PARENT"), col("LIMIT"), col("WINDOW"), col("MEMBERS"), col("REV"))
			for _, rec := range stored {
				rev := strconv.FormatUint(rec.Revision, 10)
				r, err := typedBudget(&rec)
				if err != nil {
					// This budget can be the reason why somebody asks for the list.
					cmd.PrintErrf("Note: this release cannot read budget %s in full: %v. Print it with: aiplex budgets get %s -o yaml\n", rec.ID, err, rec.ID)
					list = append(list, rec)
					t.add(rec.ID, usageUnknown, usageUnknown, usageUnknown, usageUnknown, usageUnknown, rev)
					continue
				}
				list = append(list, r)
				s := r.Spec
				limitText, winText := budgetSummaryLimitAndWindow(s)
				t.add(r.ID, spDash(s.DisplayName), spDash(s.Parent), limitText, winText, strconv.Itoa(s.Members.SelectorCount()), rev)
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No budgets. Create one with: aiplex budgets create <id> --unit cost --currency USD --amount 100 --window month --group <group>")
				return nil
			}
			t.render(cmd.OutOrStdout())
			return nil
		},
	}
}

func budgetsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one budget and where it stands",
		Example: "  aiplex budgets get platform\n  aiplex budgets get platform -o yaml > budget.yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			stored, err := c.GetResource(cmd.Context(), aiplex.Budgets, args[0])
			if err != nil {
				return fmt.Errorf("get budget: %w", err)
			}
			r, err := typedBudget(stored)
			if err != nil {
				if spStructured(cmd, stored) {
					cmd.PrintErrf("Note: this is the record as it is stored. This release cannot read it in full: %v\n", err)
					return nil
				}
				return usageError(fmt.Sprintf("this release cannot read budget %s in full: %v", args[0], err),
					"Print it as it is stored with: aiplex budgets get "+args[0]+" -o yaml")
			}
			if spStructured(cmd, r) {
				return nil
			}
			renderBudgetRecord(cmd.Context(), cmd.OutOrStdout(), c, r)
			return nil
		},
	}
}

// typedBudget refuses a budget with a field that this release does not know.
func typedBudget(stored *resources.Record) (*aiplex.BudgetRecord, error) {
	raw, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	var budget aiplex.BudgetRecord
	if err := json.Unmarshal(raw, &budget); err != nil {
		var unknownField *aiplex.InputError
		if errors.As(err, &unknownField) {
			// The rest of the message tells programs which SDK method to use.
			problem, _, _ := strings.Cut(unknownField.Message, ";")
			return nil, errors.New(problem)
		}
		return nil, err
	}
	return &budget, nil
}

// warnUnreadBudget shows what a write replaces if this release cannot read it
// in full. Whoever wrote the new budget may not have seen the old one.
func warnUnreadBudget(cmd *cobra.Command, stored *resources.Record) {
	_, err := typedBudget(stored)
	if err == nil {
		return
	}
	cmd.PrintErrf("Warning: this release cannot read budget %s in full: %v\nRevision %d has:\n", stored.ID, err, stored.Revision)
	var spec map[string]json.RawMessage
	_ = json.Unmarshal(stored.Spec, &spec)
	for _, field := range []string{"limit", "window", "windows", "parent", "members"} {
		if value, ok := spec[field]; ok {
			cmd.PrintErrf("  %s: %s\n", field, value)
		}
	}
}

func renderBudgetRecord(ctx context.Context, out io.Writer, c *aiplex.Client, r *aiplex.BudgetRecord) {
	s := r.Spec
	_, _ = fmt.Fprintf(out, "Budget %s (revision %d)\n", r.ID, r.Revision)
	if s.DisplayName != "" {
		_, _ = fmt.Fprintf(out, "  Name:     %s\n", s.DisplayName)
	}
	if s.Parent != "" {
		_, _ = fmt.Fprintf(out, "  Parent:   %s\n", s.Parent)
	}
	if len(s.Windows) > 0 {
		for _, ws := range s.Windows {
			_, _ = fmt.Fprintf(out, "  Window %s: %s per %s\n", ws.ID, budgetLimitText(ws.Limit.Unit, ws.Limit.Currency, ws.Limit.Amount), budgetWindowText(ws.Window))
		}
	} else {
		_, _ = fmt.Fprintf(out, "  Limit:    %s per %s\n", budgetLimitText(s.Limit.Unit, s.Limit.Currency, s.Limit.Amount), budgetWindowText(s.Window))
	}
	if s.EffectivePartition() != budgets.PartitionShared {
		_, _ = fmt.Fprintf(out, "  Partition: %s\n", s.EffectivePartition())
	}
	if s.OverrideGroup != "" {
		_, _ = fmt.Fprintf(out, "  Override: group %s (precedence %d)\n", s.OverrideGroup, s.Precedence)
		if s.CounterScope != "" && s.CounterScope != budgets.CounterScopeBudget {
			_, _ = fmt.Fprintf(out, "  Counter scope: %s\n", s.CounterScope)
		}
	} else if s.Precedence != 0 {
		_, _ = fmt.Fprintf(out, "  Precedence: %d\n", s.Precedence)
	}
	if s.EffectiveUnit() == budgets.UnitCost {
		_, _ = fmt.Fprintf(out, "  Unknown cost: %s\n", s.EffectiveOnUnknownCost())
		if s.MeteringBasis != "" {
			_, _ = fmt.Fprintf(out, "  Metering:     %s\n", s.MeteringBasis)
		}
	}
	renderBudgetCountsLine(out, "  Counts:   ", s.IncludeToolCalls, s.IncludeAgentCalls)
	renderBudgetRecordMembers(out, s)
	_, _ = fmt.Fprintf(out, "  Alerts:   %s %%\n", intsText(s.EffectiveThresholds()))
	if !s.AllowsSelfServiceTopUp() {
		_, _ = fmt.Fprintln(out, "  Top-ups:  refusals show no link and members cannot request one (self_service_topup: false)")
	}
	if s.RefusalMessage != "" {
		_, _ = fmt.Fprintf(out, "  Refusal message: %s\n", s.RefusalMessage)
	}
	renderBudgetRecordCounters(ctx, out, c, r.ID)
	_, _ = fmt.Fprintf(out, "Next: aiplex budgets status %s    aiplex budgets preview --access-point <id>\n", r.ID)
}

func renderBudgetCountsLine(out io.Writer, prefix string, includeTools, includeAgents bool) {
	if includeTools && includeAgents {
		_, _ = fmt.Fprintf(out, "%smodel, tool and agent calls\n", prefix)
	} else if includeTools {
		_, _ = fmt.Fprintf(out, "%smodel and tool calls\n", prefix)
	} else if includeAgents {
		_, _ = fmt.Fprintf(out, "%smodel and agent calls\n", prefix)
	}
}

func warnBudgetMembership(out io.Writer, s budgets.Budget) {
	switch {
	case s.IsPartitioned() && s.Members.Empty():
		_, _ = fmt.Fprintf(out, "Warning: budget %s matches no requests. Add a member, for example: aiplex budgets update %s --add group=<group>\n", s.ID, s.ID)
	case s.Members.FiltersOnly():
		_, _ = fmt.Fprintf(out, "Warning: budget %s has filters but no direct members. Only child budgets can draw from it.\n", s.ID)
	}
}

func renderBudgetRecordMembers(out io.Writer, s budgets.Budget) {
	m := s.Members
	warnBudgetMembership(out, s)
	if m.Empty() && !s.IsPartitioned() && !m.FiltersOnly() {
		_, _ = fmt.Fprintln(out, "  Members:  none directly (draws only through child budgets)")
	}
	for _, g := range m.Groups {
		_, _ = fmt.Fprintf(out, "  Member:   group %s (source %s)\n", g.ID, g.Source)
	}
	printValues := func(label, kind string, values []string) {
		for _, v := range values {
			_, _ = fmt.Fprintf(out, "  %s:   %s %s\n", label, kind, v)
		}
	}
	printValues("Member", "principal", m.Principals)
	printValues("Member", "agent", m.Agents)
	printValues("Member", "client registration", m.ClientRegistrations)
	printValues("Member", "access point", m.AccessPoints)
	printValues("Member", "project", m.Projects)
	printValues("Filter", "provider", m.Providers)
	printValues("Filter", "surface", m.Surfaces)
	printValues("Filter", "model", m.Models)
	printValues("Filter", "model prefix", m.ModelPrefixes)
}

func renderBudgetRecordCounters(ctx context.Context, out io.Writer, c *aiplex.Client, id string) {
	st, err := c.GetBudgetStatus(ctx, id)
	if err == nil {
		unit := st.Unit
		if st.Currency != "" {
			unit = st.Currency
		}
		_, _ = fmt.Fprintf(out, "\nThis window (%s to %s)\n", st.Window.Start.UTC().Format("2006-01-02 15:04Z"), st.Window.End.UTC().Format("2006-01-02 15:04Z"))
		_, _ = fmt.Fprintf(out, "  Spent %s, reserved %s, remaining %s of %s %s\n", st.Spent, st.Reserved, st.Remaining, st.Limit, unit)
		return
	}
	reason := err.Error()
	var apiErr *aiplex.Error
	if errors.As(err, &apiErr) {
		if apiErr.Message != "" {
			reason = apiErr.Message
		} else if apiErr.Code != "" {
			reason = apiErr.Code
		}
	}
	_, _ = fmt.Fprintf(out, "\nCounters are unavailable: %s\n", reason)
}

func intsText(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ", ")
}

// budgetSpecFlags are the flags that define a budget.
type budgetSpecFlags struct {
	name, parent, unit, currency, amount, window, timezone, anchor, onUnknown string
	meteringBasis, partition, overrideGroup, refusalMessage                   string
	hours, minutes, precedence                                                int
	groups, users, agents, clients, accessPoints, projects                    []string
	providers, surfaces, models, modelPrefixes                                []string
	thresholds                                                                []int
	update, includeToolCalls, includeAgentCalls, clearAnchor                  bool
	selfServiceTopUp                                                          bool
	// groupProvider is --group-provider; source is the member source resolved
	// from it (or from the caller's own identity), once per command, and
	// sourceUsed records whether a group or user was qualified with it.
	groupProvider string
	source        *memberSource
	sourceUsed    bool
}

type budgetMemberValues struct {
	groups, users, agents, clients, accessPoints, projects []string
	providers, surfaces, models, modelPrefixes             []string
}

func (f *budgetSpecFlags) bind(cmd *cobra.Command, forCreate bool) {
	fl := cmd.Flags()
	fl.StringVar(&f.name, "name", "", "Display name")
	fl.StringVar(&f.parent, "parent", "", "Parent budget ID (a request also draws from every ancestor)")
	fl.StringVar(&f.unit, "unit", "", "What the budget caps: cost, tokens or requests")
	fl.StringVar(&f.currency, "currency", "", "Currency for a cost budget (for example USD); must match a money meter of the quota policy")
	fl.StringVar(&f.amount, "amount", "", "Limit as an exact decimal, such as 250.00 (cost) or 1000000 (tokens, requests)")
	fl.StringVar(&f.window, "window", "", "month, week (starts Monday), day, rolling (with --hours or --minutes), or a tumbling window such as 6h")
	fl.IntVar(&f.hours, "hours", 0, "Window duration in hours for rolling (or tumbling) windows")
	fl.IntVar(&f.minutes, "minutes", 0, "Window duration in minutes for rolling (or tumbling) windows")
	fl.StringVar(&f.timezone, "timezone", "", "IANA time zone of a calendar window (default UTC)")
	fl.StringVar(&f.anchor, "anchor", "", "RFC 3339 UTC timestamp ending in Z anchoring tumbling windows (for example 2026-03-10T06:00:00Z)")
	fl.StringVar(&f.partition, "partition", "", "Counter partition mode: shared (default), per_principal, per_actor, per_principal_model or per_principal_project")
	fl.StringVar(&f.overrideGroup, "override-group", "", "Override group ID for partitioned precedence competition")
	fl.IntVar(&f.precedence, "precedence", 0, "Precedence within override-group (higher wins)")
	fl.StringVar(&f.onUnknown, "on-unknown-cost", "", "Cost budgets: deny (default) refuses a model with no price; allow_and_flag admits it and counts it as unknown cost")
	fl.StringVar(&f.meteringBasis, "metering-basis", "", "Cost budgets: net (default, after contract discounts) or gross spend")
	fl.IntSliceVar(&f.thresholds, "threshold", nil, "Alert threshold in percent, repeatable (default 50, 80, 100)")
	fl.BoolVar(&f.includeToolCalls, "include-tool-calls", false, "Cost budgets: also count managed tool calls at their price (off by default: model calls only; deployment actions are never counted by it); --include-tool-calls=false turns it off")
	fl.BoolVar(&f.includeAgentCalls, "include-agent-calls", false, "Cost and tokens budgets: also count agent-to-agent calls (a2aplex); --include-agent-calls=false turns it off")
	fl.BoolVar(&f.selfServiceTopUp, "self-service-topup", true, "Offer the self-service top-up link when this budget refuses a call, and accept top-up requests for it (--self-service-topup=false suits an emergency block)")
	fl.StringVar(&f.refusalMessage, "refusal-message", "", fmt.Sprintf("Your text for the callers this budget refuses once it is exhausted, those who reach it through a child budget included (at most %d characters)", budgets.MaxRefusalMessageLength))
	fl.StringVar(&f.groupProvider, "group-provider", "", groupProviderHelp)
	fl.StringSliceVar(&f.surfaces, "surface", nil, "Restrict matches to model-surface ID, repeatable")
	fl.StringSliceVar(&f.modelPrefixes, "model-prefix", nil, "Restrict matches to models starting with a case-sensitive prefix, repeatable")
	if forCreate {
		fl.StringSliceVar(&f.groups, "group", nil, "Member group name from your identity provider (or the one named by --group-provider), repeatable")
		fl.StringSliceVar(&f.users, "user", nil, "Member user (subject at the identity provider, principal id, or name@localhost in aiplex dev), repeatable")
		fl.StringSliceVar(&f.agents, "agent", nil, "Agent principal ID from aiplex agents identity get, repeatable")
		fl.StringSliceVar(&f.clients, "client", nil, "Member client registration ID, repeatable")
		fl.StringSliceVar(&f.accessPoints, "access-point", nil, "Member access point ID, repeatable")
		fl.StringSliceVar(&f.projects, "project", nil, "Member project label (set on an access point with its project field), repeatable")
		fl.StringSliceVar(&f.providers, "provider", nil, "Restrict matches to provider ID, repeatable")
		fl.StringSliceVar(&f.models, "model", nil, "Restrict matches to model ID, repeatable")
		fl.BoolVar(&f.update, "update", false, "If the budget exists, replace its whole specification at the current revision (fields you omit are removed)")
	} else {
		fl.BoolVar(&f.clearAnchor, "clear-anchor", false, "Remove the tumbling window anchor (reverts to the default UTC midnight anchor)")
	}
}

func isCalendarWindowArg(window string) bool {
	return window == "day" || window == "week" || window == "month"
}

func isTumblingWindowArg(window string) bool {
	return window == "tumbling" || budgetWindowHours.MatchString(window) || budgetWindowMinutes.MatchString(window)
}

func parseBudgetWindowWithDuration(window, zone, anchor string, hours, minutes int) (budgets.Window, error) {
	switch window {
	case "day", "week", "month":
		if hours != 0 || minutes != 0 {
			return budgets.Window{}, usageError("--hours and --minutes apply only to rolling or tumbling windows")
		}
		if anchor != "" {
			return budgets.Window{}, usageError("--anchor applies only to tumbling windows")
		}
		if zone == "" {
			zone = "UTC"
		}
		return budgets.Window{Kind: budgets.WindowCalendar, Unit: window, TimeZone: zone}, nil
	case "rolling":
		return parseRollingBudgetWindow(zone, anchor, hours, minutes)
	case "tumbling":
		return parseTumblingDurationWindow(zone, anchor, hours, minutes)
	}
	if strings.HasPrefix(window, "rolling-") || strings.HasPrefix(window, "rolling:") {
		return parsePrefixedRollingWindow(window[len("rolling")+1:], zone, anchor)
	}
	return parseLiteralTumblingWindow(window, zone, anchor, hours, minutes)
}

func parseRollingBudgetWindow(zone, anchor string, hours, minutes int) (budgets.Window, error) {
	if zone != "" {
		return budgets.Window{}, usageError("--timezone applies only to day, week and month windows")
	}
	if anchor != "" {
		return budgets.Window{}, usageError("--anchor applies only to tumbling windows")
	}
	if hours > 0 && minutes > 0 {
		return budgets.Window{}, usageError("--hours and --minutes are mutually exclusive")
	}
	if hours <= 0 && minutes <= 0 {
		return budgets.Window{}, usageError("rolling window requires --hours or --minutes", "Example: --window rolling --hours 5")
	}
	return budgets.Window{Kind: budgets.WindowRolling, Hours: hours, Minutes: minutes}, nil
}

func parsePrefixedRollingWindow(rest, zone, anchor string) (budgets.Window, error) {
	if zone != "" {
		return budgets.Window{}, usageError("--timezone applies only to day, week and month windows")
	}
	if anchor != "" {
		return budgets.Window{}, usageError("--anchor applies only to tumbling windows")
	}
	if m := budgetWindowHours.FindStringSubmatch(rest); m != nil {
		h, _ := strconv.Atoi(m[1])
		return budgets.Window{Kind: budgets.WindowRolling, Hours: h}, nil
	}
	if m := budgetWindowMinutes.FindStringSubmatch(rest); m != nil {
		mins, _ := strconv.Atoi(m[1])
		return budgets.Window{Kind: budgets.WindowRolling, Minutes: mins}, nil
	}
	return budgets.Window{}, usageError("invalid rolling window duration; use --window rolling --hours 5 or --minutes 15")
}

func parseTumblingDurationWindow(zone, anchor string, hours, minutes int) (budgets.Window, error) {
	if zone != "" {
		return budgets.Window{}, usageError("--timezone applies only to day, week and month windows")
	}
	if hours > 0 && minutes > 0 {
		return budgets.Window{}, usageError("--hours and --minutes are mutually exclusive")
	}
	if hours <= 0 && minutes <= 0 {
		return budgets.Window{}, usageError("tumbling window requires --hours or --minutes (or a duration like 6h)", "Example: --window 6h")
	}
	return validateTumblingWindow(budgets.Window{Kind: budgets.WindowTumbling, Hours: hours, Minutes: minutes, Anchor: anchor})
}

func parseLiteralTumblingWindow(window, zone, anchor string, hours, minutes int) (budgets.Window, error) {
	if m := budgetWindowHours.FindStringSubmatch(window); m != nil {
		if zone != "" {
			return budgets.Window{}, usageError("--timezone applies only to day, week and month windows")
		}
		if hours != 0 || minutes != 0 {
			return budgets.Window{}, usageError("--hours and --minutes cannot be combined with a duration in --window")
		}
		h, _ := strconv.Atoi(m[1])
		return validateTumblingWindow(budgets.Window{Kind: budgets.WindowTumbling, Hours: h, Anchor: anchor})
	}
	if m := budgetWindowMinutes.FindStringSubmatch(window); m != nil {
		if zone != "" {
			return budgets.Window{}, usageError("--timezone applies only to day, week and month windows")
		}
		if hours != 0 || minutes != 0 {
			return budgets.Window{}, usageError("--hours and --minutes cannot be combined with a duration in --window")
		}
		mins, _ := strconv.Atoi(m[1])
		return validateTumblingWindow(budgets.Window{Kind: budgets.WindowTumbling, Minutes: mins, Anchor: anchor})
	}
	return budgets.Window{}, usageError("--window must be month, week, day, rolling (with --hours/--minutes), or a tumbling window such as 6h")
}

func validateTumblingWindow(w budgets.Window) (budgets.Window, error) {
	check := budgets.Budget{
		ID:     "validate",
		Limit:  budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window: w,
	}
	if err := check.Validate(); err != nil {
		return budgets.Window{}, usageError(err.Error())
	}
	return w, nil
}

// memberSource resolves, once, the identity provider and pool that group and
// user members are qualified with (--group-provider, or the caller's own).
func (f *budgetSpecFlags) memberSource(ctx context.Context, c *aiplex.Client) (memberSource, error) {
	if f.source == nil {
		src, err := resolveMemberSource(ctx, c, f.groupProvider, "--group/--user")
		if err != nil {
			return memberSource{}, err
		}
		f.source = &src
	}
	return *f.source, nil
}

// sourceNote is the human-output line naming the identity provider members
// were resolved against, or "" when no group or user was qualified.
func (f *budgetSpecFlags) sourceNote(what string) string {
	if f.source == nil || !f.sourceUsed {
		return ""
	}
	return f.source.note(what)
}

// checkGroupProvider refuses a --group-provider that no group or user used.
func (f *budgetSpecFlags) checkGroupProvider() error {
	if f.groupProvider != "" && f.source == nil {
		return usageError("--group-provider applies to group and user members; none were given")
	}
	return nil
}

// addMembers qualifies and appends members. userFlag names the flag the
// users came from, for error messages ("--user", or "--add user").
func (f *budgetSpecFlags) addMembers(ctx context.Context, c *aiplex.Client, m *budgets.Members, userFlag string, vals budgetMemberValues) error {
	groups, users := nonEmpty(vals.groups), nonEmpty(vals.users)
	if len(groups)+len(users) > 0 {
		src, err := f.memberSource(ctx, c)
		if err != nil {
			return err
		}
		if len(groups) > 0 && src.issuer == "" {
			return usageError("--group needs a signed-in identity to know which identity provider the groups belong to", "Sign in (aiplex login, or eval \"$(aiplex dev env)\"), name the provider with --group-provider, or use a file with members.groups")
		}
		for _, g := range groups {
			m.Groups = append(m.Groups, src.group(g))
			f.sourceUsed = true
		}
		for _, u := range users {
			p, derived, err := resolveUserPrincipal(ctx, c, u, userFlag, src)
			if err != nil {
				return err
			}
			f.sourceUsed = f.sourceUsed || derived
			m.Principals = append(m.Principals, p)
		}
	}
	m.Agents = append(m.Agents, nonEmpty(vals.agents)...)
	m.ClientRegistrations = append(m.ClientRegistrations, nonEmpty(vals.clients)...)
	m.AccessPoints = append(m.AccessPoints, nonEmpty(vals.accessPoints)...)
	m.Projects = append(m.Projects, nonEmpty(vals.projects)...)
	m.Providers = append(m.Providers, nonEmpty(vals.providers)...)
	m.Surfaces = append(m.Surfaces, nonEmpty(vals.surfaces)...)
	m.Models = append(m.Models, nonEmpty(vals.models)...)
	m.ModelPrefixes = append(m.ModelPrefixes, nonEmpty(vals.modelPrefixes)...)
	return nil
}

func budgetsCreateCmd() *cobra.Command {
	var f budgetSpecFlags
	var file string
	var expected uint64
	cmd := &cobra.Command{
		Use:   "create <id>",
		Short: "Create (or with --update replace) a budget",
		Long: `Creates a budget, or replaces it with --update. A budget needs a limit (--unit,
--amount, and --currency for cost) and a window. Select members with --group,
--user, --agent, --client, --access-point or --project. Provider, surface and
model filters only narrow membership. Only shared budgets can draw through
child budgets. A partitioned budget with filters requires a member.

--update replaces the whole specification of an existing budget at its current
revision (the CLI reads it for you): members, the parent and any other field
you do not give again are removed, and a field with a default (such as the
alert thresholds) returns to it. The output says Replaced and which revision
the write expected. To change some fields and keep the rest, use
'aiplex budgets update'.

Group names and user subjects are qualified with the identity provider you are
signed in with, and the output names it. For the groups or users of another
configured user identity provider, name it with --group-provider
<user-provider-id> (see: aiplex identity user-providers list); a provider that
does not exist is refused before anything is written. Use
'aiplex budgets create -f budget.yaml' to give the full specification. The file
may be a bare specification or, with --update, the record printed by
'aiplex budgets get -o yaml'. A record's revision is pinned: the write is
refused (exit 5) if the budget has changed since the record was read, rather
than replacing that change. --expected-revision pins a revision explicitly; a
positive one needs --update, and 0 requires that the budget does not exist.`,
		Example: `  aiplex budgets create platform --name "Platform team" --unit cost --currency USD --amount 250.00 --window month --group platform-eng
  aiplex budgets create engineering --unit tokens --amount 50000000 --window month
  aiplex budgets create platform-chat --parent engineering --unit tokens --amount 10000000 --window week --access-point ide
  aiplex budgets create ci --unit requests --amount 5000 --window 6h --agent "${AGENT_PRINCIPAL:?set the agent principal ID}"
  aiplex budgets create seat --unit cost --currency USD --amount 10.00 --window rolling --hours 5 --group platform-eng --partition per_principal
  aiplex budgets create vertex-1p --unit cost --currency USD --amount 50.00 --window 336h --anchor 2026-03-10T06:00:00Z --surface vertex-shared --model-prefix gemini- --group platform-eng
  aiplex budgets create entra-eng --unit tokens --amount 5000000 --window month --group eng --group-provider entra`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBudgetsCreate(cmd, args[0], file, expected, &f)
		},
	}
	f.bind(cmd, true)
	cmd.Flags().StringVarP(&file, "file", "f", "", "JSON or YAML specification or budget record, or - for stdin (instead of the flags)")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Revision the budget must be at (pinned, not read for you; a positive one needs --update, 0 requires that it does not exist)")
	return cmd
}

func buildBudgetSpecFromFlags(cmd *cobra.Command, id string, f *budgetSpecFlags) (budgets.Budget, error) {
	if f.unit == "" || f.amount == "" || f.window == "" {
		return budgets.Budget{}, usageError("a budget needs --unit, --amount and --window", "Example: aiplex budgets create platform --unit cost --currency USD --amount 250.00 --window month --group platform-eng")
	}
	if cmd.Flags().Changed("anchor") && f.anchor == "" {
		return budgets.Budget{}, usageError("--anchor must be a non-empty RFC3339 UTC timestamp ending in Z (for example 2026-03-10T06:00:00Z)")
	}
	w, err := parseBudgetWindowWithDuration(f.window, f.timezone, f.anchor, f.hours, f.minutes)
	if err != nil {
		return budgets.Budget{}, err
	}
	if f.meteringBasis != "" && f.meteringBasis != budgets.MeteringBasisNet && f.meteringBasis != budgets.MeteringBasisGross {
		return budgets.Budget{}, usageError("--metering-basis must be net or gross")
	}
	var selfServiceTopUp *bool
	if cmd.Flags().Changed("self-service-topup") {
		v := f.selfServiceTopUp
		selfServiceTopUp = &v
	}
	return budgets.Budget{
		ID:                id,
		DisplayName:       f.name,
		Parent:            f.parent,
		Limit:             budgets.Limit{Unit: f.unit, Currency: f.currency, Amount: f.amount},
		Window:            w,
		Partition:         f.partition,
		OverrideGroup:     f.overrideGroup,
		Precedence:        f.precedence,
		OnUnknownCost:     f.onUnknown,
		MeteringBasis:     f.meteringBasis,
		Thresholds:        f.thresholds,
		IncludeToolCalls:  f.includeToolCalls,
		IncludeAgentCalls: f.includeAgentCalls,
		SelfServiceTopUp:  selfServiceTopUp,
		RefusalMessage:    f.refusalMessage,
	}, nil
}

func loadCreateBudgetSpec(cmd *cobra.Command, id, file string, f *budgetSpecFlags) (budgets.Budget, *uint64, error) {
	if file == "" {
		spec, err := buildBudgetSpecFromFlags(cmd, id, f)
		return spec, nil, err
	}
	raw, err := spReadSpec(file, cmd.InOrStdin())
	if err != nil {
		return budgets.Budget{}, nil, err
	}
	spec, fileRevision, err := spDecodeBudget(raw, id)
	if err != nil {
		return budgets.Budget{}, nil, err
	}
	if fileRevision != nil && *fileRevision > 0 && !f.update {
		return budgets.Budget{}, nil, usageError(
			fmt.Sprintf("the file is the record of budget %q at revision %d, and create only creates", id, *fileRevision),
			"To replace that revision, add --update, or run: aiplex budgets update "+id+" -f <file>",
			"To create it new (for example in another deployment), remove the revision from the file",
		)
	}
	return spec, fileRevision, nil
}

func runBudgetsCreate(cmd *cobra.Command, id, file string, expected uint64, f *budgetSpecFlags) error {
	spec, fileRevision, err := loadCreateBudgetSpec(cmd, id, file, f)
	if err != nil {
		return err
	}
	rev, err := spPinRevision(cmd, expected, fileRevision)
	if err != nil {
		return err
	}
	if rev.pinned && rev.value > 0 && !f.update {
		return usageError(fmt.Sprintf("--expected-revision %d names an existing budget, and create only creates", rev.value),
			"Add --update to replace its whole specification at that revision (fields you omit are removed)")
	}
	c := newClient()
	if file == "" {
		vals := budgetMemberValues{
			groups: f.groups, users: f.users, agents: f.agents, clients: f.clients,
			accessPoints: f.accessPoints, projects: f.projects, providers: f.providers,
			surfaces: f.surfaces, models: f.models, modelPrefixes: f.modelPrefixes,
		}
		if err := f.addMembers(cmd.Context(), c, &spec.Members, "--user", vals); err != nil {
			return err
		}
	}
	if err := f.checkGroupProvider(); err != nil {
		return err
	}
	if err := spec.ValidateText(); err != nil {
		return usageError(err.Error())
	}
	if err := spec.ValidateMemberSelection(); err != nil {
		return usageError(err.Error(), "For example, use --group <group> or set members.groups in the file")
	}
	if !rev.pinned {
		existing, err := c.GetResource(cmd.Context(), aiplex.Budgets, id)
		switch {
		case err == nil:
			if !f.update {
				return newCLIError(exitConflict, fmt.Sprintf("budget %q already exists (revision %d)", id, existing.Revision),
					"Replace its whole specification with the same command and --update (fields you omit are removed)",
					"Or change only some fields: aiplex budgets update "+id+" --amount ...")
			}
			warnUnreadBudget(cmd, existing)
			rev.read(existing.Revision)
		case spIsNotFound(err):
		default:
			return fmt.Errorf("read budget: %w", err)
		}
	}
	saved, err := c.PutBudget(cmd.Context(), spec, rev.value)
	if err != nil {
		return fmt.Errorf("save budget: %w", err)
	}
	warnBudgetMembership(cmd.ErrOrStderr(), spec)
	if spStructured(cmd, saved) {
		return nil
	}
	verb := "Created"
	if rev.value > 0 {
		verb = "Replaced"
	}
	limitText, winText := budgetSummaryLimitAndWindow(spec)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s budget %s (revision %d): %s per %s\n", verb, saved.ID, saved.Revision, limitText, winText)
	rev.print(cmd.OutOrStdout())
	if note := f.sourceNote("Group and user members were"); note != "" {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), note)
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Next: aiplex budgets preview --access-point <id>    aiplex budgets status %s\n", saved.ID)
	return nil
}

func budgetsUpdateCmd() *cobra.Command {
	var f budgetSpecFlags
	var adds, removes []string
	var file string
	var expected uint64
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Change a budget's limit, window, parent or members",
		Long: `Reads the budget, applies the flags you give and saves it with the revision it
read, so a concurrent change is not overwritten. Fields you do not name are
kept. Members are changed with --add KIND=VALUE and --remove KIND=VALUE, where
KIND is group, user, agent, client, access-point, project, provider, surface,
model or model-prefix (--surface and --model-prefix can also replace those
selectors directly). Groups and user subjects are qualified with the identity
provider you are signed in with; --group-provider <user-provider-id> names
another configured user identity provider for every group= and user= value.
Changing the unit, currency, partition or window starts a new counter; changing
only the amount keeps the spend so far.

With -f the file replaces the whole specification instead (fields it omits are
removed), then any other flags are applied to it; the output says Replaced and
which revision the write expected. The file may be a bare specification or the
record printed by 'aiplex budgets get -o yaml'. A record's revision is pinned:
the write is refused (exit 5) if the budget has changed since the record was
read, rather than replacing that change. --expected-revision pins a revision
for -f explicitly. A bare specification is written at the revision read just
before the write.`,
		Example: `  aiplex budgets update platform --amount 400.00
  aiplex budgets update platform --add group=data-eng --remove project=old
  aiplex budgets update platform --add group=eng --group-provider entra
  aiplex budgets update platform --include-tool-calls
  aiplex budgets update platform --window 336h --anchor 2026-03-10T06:00:00Z
  aiplex budgets get platform -o yaml > budget.yaml   # edit, then:
  aiplex budgets update platform -f budget.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBudgetsUpdate(cmd, args[0], file, expected, &f, adds, removes)
		},
	}
	f.bind(cmd, false)
	cmd.Flags().StringArrayVar(&adds, "add", nil, "Add a member: KIND=VALUE (group, user, agent, client, access-point, project, provider, surface, model, model-prefix), repeatable")
	cmd.Flags().StringArrayVar(&removes, "remove", nil, "Remove a member: KIND=VALUE, repeatable")
	cmd.Flags().StringVarP(&file, "file", "f", "", "Replace the whole specification from a JSON or YAML file or budget record (fields it omits are removed), or - for stdin")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "With -f: revision the budget must be at (pinned, not read for you). Default: the revision of a record file, else the current one, read for you")
	return cmd
}

func runBudgetsUpdate(cmd *cobra.Command, id, file string, expected uint64, f *budgetSpecFlags, adds, removes []string) error {
	spec, rev, err := loadUpdateBudgetSpec(cmd, id, file, expected)
	if err != nil {
		return err
	}
	c := newClient()
	switch {
	case rev.pinned:
	case file != "":
		old, err := c.GetResource(cmd.Context(), aiplex.Budgets, id)
		if err != nil {
			return fmt.Errorf("read budget: %w", err)
		}
		warnUnreadBudget(cmd, old)
		rev.read(old.Revision)
	default:
		cur, err := c.GetBudget(cmd.Context(), id)
		if err != nil {
			return fmt.Errorf("read budget: %w", err)
		}
		spec = cur.Spec
		rev.read(cur.Revision)
	}
	if err := applyBudgetUpdateFlags(cmd.Context(), c, cmd.Flags(), f, &spec, adds, removes); err != nil {
		return err
	}
	if err := f.checkGroupProvider(); err != nil {
		return err
	}
	if err := spec.ValidateText(); err != nil {
		return usageError(err.Error())
	}
	if err := spec.ValidateMemberSelection(); err != nil {
		return usageError(err.Error(), "For example, use --add group=<group>")
	}
	saved, err := c.PutBudget(cmd.Context(), spec, rev.value)
	if err != nil {
		return fmt.Errorf("update budget: %w", err)
	}
	warnBudgetMembership(cmd.ErrOrStderr(), spec)
	if spStructured(cmd, saved) {
		return nil
	}
	verb := "Updated"
	if file != "" {
		verb = "Replaced"
	}
	limitText, winText := budgetSummaryLimitAndWindow(spec)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s budget %s (revision %d): %s per %s\n", verb, saved.ID, saved.Revision, limitText, winText)
	if file != "" {
		rev.print(cmd.OutOrStdout())
	}
	if note := f.sourceNote("Group and user members were"); note != "" {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), note)
	}
	return nil
}

func loadUpdateBudgetSpec(cmd *cobra.Command, id, file string, expected uint64) (budgets.Budget, spWriteRevision, error) {
	var spec budgets.Budget
	var rev spWriteRevision
	if file == "" {
		if cmd.Flags().Changed("expected-revision") {
			return spec, rev, usageError("--expected-revision applies to a whole specification given with -f",
				"Without -f, update changes the fields you name on the revision it reads just before the write")
		}
		return spec, rev, nil
	}
	raw, err := spReadSpec(file, cmd.InOrStdin())
	if err != nil {
		return spec, rev, err
	}
	var fileRevision *uint64
	if spec, fileRevision, err = spDecodeBudget(raw, id); err != nil {
		return spec, rev, err
	}
	if rev, err = spPinRevision(cmd, expected, fileRevision); err != nil {
		return spec, rev, err
	}
	if rev.pinned && rev.value == 0 {
		return spec, rev, usageError("update changes an existing budget, so its expected revision must be positive",
			"To create a budget, run: aiplex budgets create "+id+" -f <file>")
	}
	return spec, rev, nil
}

func applyBudgetUpdateFlags(ctx context.Context, c *aiplex.Client, fl *pflag.FlagSet, f *budgetSpecFlags, spec *budgets.Budget, adds, removes []string) error {
	if fl.Changed("name") {
		spec.DisplayName = f.name
	}
	if fl.Changed("parent") {
		spec.Parent = f.parent
	}
	if fl.Changed("partition") {
		spec.Partition = f.partition
	}
	if fl.Changed("override-group") {
		spec.OverrideGroup = f.overrideGroup
	}
	if fl.Changed("precedence") {
		spec.Precedence = f.precedence
	}
	if fl.Changed("on-unknown-cost") {
		spec.OnUnknownCost = f.onUnknown
	}
	if fl.Changed("metering-basis") {
		if f.meteringBasis != "" && f.meteringBasis != budgets.MeteringBasisNet && f.meteringBasis != budgets.MeteringBasisGross {
			return usageError("--metering-basis must be net or gross")
		}
		spec.MeteringBasis = f.meteringBasis
	}
	if fl.Changed("threshold") {
		spec.Thresholds = f.thresholds
	}
	if fl.Changed("include-tool-calls") {
		spec.IncludeToolCalls = f.includeToolCalls
	}
	if fl.Changed("include-agent-calls") {
		spec.IncludeAgentCalls = f.includeAgentCalls
	}
	if fl.Changed("self-service-topup") {
		v := f.selfServiceTopUp
		spec.SelfServiceTopUp = &v
	}
	if fl.Changed("refusal-message") {
		spec.RefusalMessage = f.refusalMessage
	}
	if err := applyBudgetLimitUpdate(fl, f, spec); err != nil {
		return err
	}
	if err := applyBudgetWindowUpdate(fl, f, spec); err != nil {
		return err
	}
	if err := applyBudgetDirectMemberSelectors(fl, f, &spec.Members, adds, removes); err != nil {
		return err
	}
	return budgetApplyMembers(ctx, c, f, &spec.Members, adds, removes)
}

func applyBudgetLimitUpdate(fl *pflag.FlagSet, f *budgetSpecFlags, spec *budgets.Budget) error {
	if fl.Changed("unit") {
		if len(spec.Windows) > 0 {
			for i := range spec.Windows {
				spec.Windows[i].Limit.Unit = f.unit
			}
		} else {
			spec.Limit.Unit = f.unit
		}
	}
	if fl.Changed("currency") {
		if len(spec.Windows) > 0 {
			for i := range spec.Windows {
				spec.Windows[i].Limit.Currency = f.currency
			}
		} else {
			spec.Limit.Currency = f.currency
		}
	}
	if fl.Changed("amount") {
		switch len(spec.Windows) {
		case 0:
			spec.Limit.Amount = f.amount
		case 1:
			spec.Windows[0].Limit.Amount = f.amount
		default:
			return usageError(fmt.Sprintf("budget %q has %d windows; edit multi-window amounts with -f <spec-file>", spec.ID, len(spec.Windows)))
		}
	}
	return nil
}

func anyFlagChanged(fl *pflag.FlagSet, names ...string) bool {
	for _, name := range names {
		if fl.Changed(name) {
			return true
		}
	}
	return false
}

func applyBudgetWindowUpdate(fl *pflag.FlagSet, f *budgetSpecFlags, spec *budgets.Budget) error {
	if fl.Changed("anchor") && f.clearAnchor {
		return usageError("use --anchor to set a tumbling window anchor or --clear-anchor to remove it, not both")
	}
	if fl.Changed("anchor") && f.anchor == "" {
		return usageError("--anchor cannot be empty; pass an RFC3339 UTC timestamp ending in Z or use --clear-anchor")
	}
	if !anyFlagChanged(fl, "window", "timezone", "hours", "minutes", "anchor", "clear-anchor") {
		return nil
	}
	if len(spec.Windows) > 1 {
		return usageError(fmt.Sprintf("budget %q has %d windows; edit multi-window schedules with -f <spec-file>", spec.ID, len(spec.Windows)))
	}
	targetWin := &spec.Window
	if len(spec.Windows) == 1 {
		targetWin = &spec.Windows[0].Window
	}
	window := resolveBudgetUpdateWindowArg(fl, f, *targetWin)
	zone, anchor, hours, minutes := resolveBudgetWindowDefaults(fl, f, *targetWin, window)
	parsed, err := parseBudgetWindowWithDuration(window, zone, anchor, hours, minutes)
	if err != nil {
		return err
	}
	if parsed.Kind == budgets.WindowCalendar && targetWin.Kind == budgets.WindowCalendar && parsed.Unit == targetWin.Unit {
		parsed.DayOfMonth = targetWin.DayOfMonth
		parsed.Weekday = targetWin.Weekday
		parsed.ResetHour = targetWin.ResetHour
	}
	*targetWin = parsed
	return nil
}

func resolveBudgetWindowDefaults(fl *pflag.FlagSet, f *budgetSpecFlags, cur budgets.Window, window string) (zone, anchor string, hours, minutes int) {
	zone = f.timezone
	if zone == "" && cur.Kind == budgets.WindowCalendar && (!fl.Changed("window") || isCalendarWindowArg(window)) {
		zone = cur.TimeZone
	}
	hours, minutes = f.hours, f.minutes
	if !fl.Changed("hours") && !fl.Changed("minutes") {
		if cur.Kind == budgets.WindowRolling || (cur.Kind == budgets.WindowTumbling && window == "tumbling") {
			hours, minutes = cur.Hours, cur.Minutes
		}
	}
	anchor = f.anchor
	if !fl.Changed("anchor") && !f.clearAnchor && cur.Kind == budgets.WindowTumbling && isTumblingWindowArg(window) {
		anchor = cur.Anchor
	}
	return zone, anchor, hours, minutes
}

func resolveBudgetUpdateWindowArg(fl *pflag.FlagSet, f *budgetSpecFlags, cur budgets.Window) string {
	if f.window != "" {
		return f.window
	}
	switch cur.Kind {
	case budgets.WindowTumbling:
		if fl.Changed("hours") || fl.Changed("minutes") {
			return "tumbling"
		}
		if cur.Minutes > 0 {
			return fmt.Sprintf("%dm", cur.Minutes)
		}
		return fmt.Sprintf("%dh", cur.Hours)
	case budgets.WindowRolling:
		return "rolling"
	default:
		return cur.Unit
	}
}

func hasMemberKindOp(kvs []string, target string) bool {
	for _, kv := range kvs {
		kind, _, ok := strings.Cut(kv, "=")
		if ok && kind == target {
			return true
		}
	}
	return false
}

func applyBudgetDirectMemberSelectors(fl *pflag.FlagSet, f *budgetSpecFlags, m *budgets.Members, adds, removes []string) error {
	if fl.Changed("surface") {
		if hasMemberKindOp(adds, "surface") || hasMemberKindOp(removes, "surface") {
			return usageError("use either --surface or --add/--remove surface=..., not both")
		}
		m.Surfaces = nonEmpty(f.surfaces)
	}
	if fl.Changed("model-prefix") {
		if hasMemberKindOp(adds, "model-prefix") || hasMemberKindOp(removes, "model-prefix") {
			return usageError("use either --model-prefix or --add/--remove model-prefix=..., not both")
		}
		m.ModelPrefixes = nonEmpty(f.modelPrefixes)
	}
	return nil
}

// spDecodeBudget reads a budget file: a bare specification or the record
// "budgets get -o yaml" prints. It returns the record's revision when it has
// one. The specification's id, and a record's, must be id.
func spDecodeBudget(raw []byte, id string) (budgets.Budget, *uint64, error) {
	var spec budgets.Budget
	file, err := spSplitRecord(raw)
	if err == nil {
		err = spStrictDecode(file.spec, &spec)
	}
	if err != nil {
		return spec, nil, fmt.Errorf("invalid budget: %w", err)
	}
	if file.record && file.id != spec.ID {
		return spec, nil, usageError(fmt.Sprintf("the record's id %q differs from its specification's id %q", file.id, spec.ID))
	}
	if spec.ID != id {
		return spec, nil, usageError(fmt.Sprintf("the file's id %q differs from %q", spec.ID, id))
	}
	return spec, file.revision, nil
}

const budgetMemberKindHelp = "KIND is group, user, agent, client, access-point, project, provider, surface, model or model-prefix"

func budgetApplyMembers(ctx context.Context, c *aiplex.Client, f *budgetSpecFlags, m *budgets.Members, adds, removes []string) error {
	split := func(kv string) (string, string, error) {
		kind, value, ok := strings.Cut(kv, "=")
		if !ok || kind == "" || value == "" {
			return "", "", usageError(fmt.Sprintf("%q is not KIND=VALUE", kv), budgetMemberKindHelp)
		}
		return kind, value, nil
	}
	var vals budgetMemberValues
	for _, kv := range adds {
		kind, value, err := split(kv)
		if err != nil {
			return err
		}
		if err := budgetAppendMember(&vals, kind, value); err != nil {
			return err
		}
	}
	for _, kv := range removes {
		kind, value, err := split(kv)
		if err != nil {
			return err
		}
		if err := budgetRemoveMember(ctx, c, f, m, kind, value); err != nil {
			return err
		}
	}
	return f.addMembers(ctx, c, m, "--add user", vals)
}

func budgetAppendMember(vals *budgetMemberValues, kind, value string) error {
	switch kind {
	case "group":
		vals.groups = append(vals.groups, value)
	case "user":
		vals.users = append(vals.users, value)
	case "agent":
		vals.agents = append(vals.agents, value)
	case "client":
		vals.clients = append(vals.clients, value)
	case "access-point":
		vals.accessPoints = append(vals.accessPoints, value)
	case "project":
		vals.projects = append(vals.projects, value)
	case "provider":
		vals.providers = append(vals.providers, value)
	case "surface":
		vals.surfaces = append(vals.surfaces, value)
	case "model":
		vals.models = append(vals.models, value)
	case "model-prefix":
		vals.modelPrefixes = append(vals.modelPrefixes, value)
	default:
		return usageError(fmt.Sprintf("unknown member kind %q", kind), budgetMemberKindHelp)
	}
	return nil
}

func budgetRemoveMember(ctx context.Context, c *aiplex.Client, f *budgetSpecFlags, m *budgets.Members, kind, value string) error {
	switch kind {
	case "group":
		src, err := f.memberSource(ctx, c)
		if err != nil {
			return err
		}
		m.Groups = removeGroup(m.Groups, src.group(value))
		f.sourceUsed = true
	case "user":
		src, err := f.memberSource(ctx, c)
		if err != nil {
			return err
		}
		p, derived, err := resolveUserPrincipal(ctx, c, value, "--remove user", src)
		if err != nil {
			return err
		}
		f.sourceUsed = f.sourceUsed || derived
		m.Principals = removeString(m.Principals, p)
	case "agent":
		m.Agents = removeString(m.Agents, value)
	case "client":
		m.ClientRegistrations = removeString(m.ClientRegistrations, value)
	case "access-point":
		m.AccessPoints = removeString(m.AccessPoints, value)
	case "project":
		m.Projects = removeString(m.Projects, value)
	case "provider":
		m.Providers = removeString(m.Providers, value)
	case "surface":
		m.Surfaces = removeString(m.Surfaces, value)
	case "model":
		m.Models = removeString(m.Models, value)
	case "model-prefix":
		m.ModelPrefixes = removeString(m.ModelPrefixes, value)
	default:
		return usageError(fmt.Sprintf("unknown member kind %q", kind), budgetMemberKindHelp)
	}
	return nil
}

func removeString(list []string, v string) []string {
	out := list[:0:0]
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

func removeGroup(list []quotaplex.GroupRef, v quotaplex.GroupRef) []quotaplex.GroupRef {
	out := list[:0:0]
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

func budgetsDeleteCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete a budget",
		Long:    "Stops the budget from being enforced. Its counters stay in the quota store until their windows end, so recreating it with the same unit and window resumes them. A budget with children cannot be deleted.",
		Example: "  aiplex budgets delete platform --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			// Not GetBudget, which refuses a budget that a newer release saved.
			stored, err := c.GetResource(cmd.Context(), aiplex.Budgets, args[0])
			if err != nil {
				return fmt.Errorf("read budget: %w", err)
			}
			if err := confirm(cmd, yes, "Delete budget "+args[0]+"? Its limit stops applying to its members."); err != nil {
				return err
			}
			if err = c.DeleteBudget(cmd.Context(), args[0], stored.Revision); err != nil {
				return spExplain("delete budget", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted budget %s\n", args[0])
			return nil
		},
	}
	addYesFlag(cmd, &yes)
	return cmd
}

func budgetsStatusCmd() *cobra.Command {
	var opts aiplex.BudgetStatusOptions
	cmd := &cobra.Command{
		Use:   "status <id>",
		Short: "Show spent, reserved and remaining for the current window",
		Long: `Members of a budget see its spent, reserved and remaining amounts. Operators also
see unknown-cost requests, threshold events and each child budget.

With the admin role, --top-spenders adds the ten principals with the most usage in
the window. The API sums them from the usage ledger, which takes longer the more
calls the window holds.`,
		Example: "  aiplex budgets status platform\n  aiplex budgets status seat-default --scope-key principal:alice\n  aiplex budgets status platform --top-spenders\n  aiplex budgets status platform -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := newClient().GetBudgetStatusWithOptions(cmd.Context(), args[0], opts)
			if err != nil {
				return fmt.Errorf("budget status: %w", err)
			}
			if spStructured(cmd, st) {
				return nil
			}
			renderBudgetStatus(cmd.OutOrStdout(), st)
			return nil
		},
	}
	cmd.Flags().StringVar(&opts.ScopeKey, "scope-key", "", "Partition scope key (e.g. principal-model:alice/google/gemini-2.5-pro); operators or members inspecting their own compound partition")
	cmd.Flags().BoolVar(&opts.IncludeTopSpenders, "top-spenders", false, "Add the principals with the most usage in the window (admin role)")
	return cmd
}

func renderBudgetStatus(out io.Writer, st *aiplex.BudgetStatus) {
	name := st.ID
	if st.DisplayName != "" {
		name = fmt.Sprintf("%s (%s)", st.DisplayName, st.ID)
	}
	unit := st.Unit
	if st.Currency != "" {
		unit = st.Currency
	}
	fmt.Fprintf(out, "Budget %s\n", name)
	if st.Partition != "" {
		fmt.Fprintf(out, "  Partition: %s", st.Partition)
		if st.ScopeKey != "" {
			fmt.Fprintf(out, " (scope %s)", st.ScopeKey)
		}
		fmt.Fprintln(out)
	}
	if st.OverrideGroup != "" {
		fmt.Fprintf(out, "  Override:  group %s (precedence %d)\n", st.OverrideGroup, st.Precedence)
	} else if st.Precedence != 0 {
		fmt.Fprintf(out, "  Precedence: %d\n", st.Precedence)
	}
	if len(st.Windows) > 0 {
		rows := make([][]string, 0, len(st.Windows))
		for _, w := range st.Windows {
			rows = append(rows, []string{
				w.ID,
				w.Limit + " " + unit,
				w.Spent,
				w.Reserved,
				w.Remaining,
				w.Window.Start.UTC().Format("2006-01-02 15:04Z") + " .. " + w.Window.End.UTC().Format("2006-01-02 15:04Z"),
			})
		}
		spTable(out, []string{"WINDOW", "LIMIT", "SPENT", "RESERVED", "REMAINING", "RANGE"}, rows)
	} else {
		fmt.Fprintf(out, "  Window:    %s to %s\n", st.Window.Start.UTC().Format("2006-01-02 15:04Z"), st.Window.End.UTC().Format("2006-01-02 15:04Z"))
		_, _ = fmt.Fprintf(out, "  Limit:     %s %s\n  Spent:     %s\n  Reserved:  %s (held by calls that run or whose outcome is unknown; see aiplex quota unknown)\n  Remaining: %s\n", st.Limit, unit, st.Spent, st.Reserved, st.Remaining)
	}
	if st.IncludeToolCalls && st.IncludeAgentCalls {
		fmt.Fprintln(out, "  Counts:    model, tool and agent calls")
	} else if st.IncludeToolCalls {
		fmt.Fprintln(out, "  Counts:    model and tool calls")
	} else if st.IncludeAgentCalls {
		fmt.Fprintln(out, "  Counts:    model and agent calls")
	}
	if st.OverLimit {
		fmt.Fprintln(out, "  Over limit: a settled request used more than its reservation; new requests are refused")
	}
	if st.UnknownCostRequests != nil {
		fmt.Fprintf(out, "  Unknown cost: %d request(s)", *st.UnknownCostRequests)
		if st.OnUnknownCost != "" {
			fmt.Fprintf(out, " (on_unknown_cost %s)", st.OnUnknownCost)
		}
		fmt.Fprintln(out)
	}
	if st.EstimatedRequests != nil && *st.EstimatedRequests > 0 {
		_, _ = fmt.Fprintf(out, "  Estimated: %d request(s) ended without a usage report; spent includes an estimate for them\n", *st.EstimatedRequests)
	}
	if len(st.ThresholdEvents) > 0 {
		fmt.Fprintln(out, "\nThresholds crossed")
		rows := [][]string{}
		for _, e := range st.ThresholdEvents {
			rows = append(rows, []string{strconv.Itoa(e.Percent) + "%", e.At.UTC().Format("2006-01-02 15:04Z"), e.Consumed})
		}
		spTable(out, []string{"THRESHOLD", "WHEN", "CONSUMED"}, rows)
	}
	if len(st.Children) > 0 {
		fmt.Fprintln(out, "\nChild budgets")
		rows := [][]string{}
		for _, ch := range st.Children {
			rows = append(rows, []string{ch.ID, spDash(ch.DisplayName), ch.Limit, ch.Spent, ch.Remaining})
		}
		spTable(out, []string{"ID", "NAME", "LIMIT", "SPENT", "REMAINING"}, rows)
	}
	if st.TopSpenders != nil && len(st.TopSpenders) == 0 {
		_, _ = fmt.Fprintln(out, "\nTop spenders (usage ledger): none in this window")
	}
	if len(st.TopSpenders) > 0 {
		fmt.Fprintln(out, "\nTop spenders (usage ledger)")
		rows := [][]string{}
		for _, s := range st.TopSpenders {
			who := s.PrincipalID
			if s.Display != "" {
				who = s.Display
			}
			cost := "—"
			if len(s.Cost) > 0 {
				parts := []string{}
				for _, c := range s.Cost {
					parts = append(parts, aiplex.FormatCostTotal(c))
				}
				cost = strings.Join(parts, "; ")
				if s.UnknownCostRecords > 0 {
					cost += fmt.Sprintf(" (+%d unknown)", s.UnknownCostRecords)
				}
			} else if s.UnknownCostRecords > 0 {
				noun := "records"
				if s.UnknownCostRecords == 1 {
					noun = "record"
				}
				cost = fmt.Sprintf("unknown (%d %s)", s.UnknownCostRecords, noun)
			}
			rows = append(rows, []string{who, strconv.FormatInt(s.Requests, 10), cost})
		}
		spTable(out, []string{"PRINCIPAL", "REQUESTS", "COST"}, rows)
	}
	for _, n := range st.Notes {
		fmt.Fprintf(out, "\nNote: %s", n)
	}
	if len(st.Notes) > 0 {
		fmt.Fprintln(out)
	}
}

type budgetPreviewOpts struct {
	groups, agents           []string
	user, client             string
	accessPoint, plane       string
	provider, surface, model string
	draft, groupProvider     string
}

func budgetsPreviewCmd() *cobra.Command {
	var opts budgetPreviewOpts
	cmd := &cobra.Command{
		Use:   "preview",
		Short: "Which budgets would a request draw from, and why (admin; changes nothing)",
		Long: `Answers, for a hypothetical caller and access point, which budgets a request would
draw from, whether each matches the caller directly or only through a child, and
which selector matched. With -f a draft budget is validated as if saved and
included, so you can review a change before applying it with create or update.

The caller is hypothetical: nothing in it is verified. A real request uses the
groups of its verified token. --group and --user are qualified with the
identity provider you are signed in with, or with the user identity provider
named by --group-provider, and the output names it.`,
		Example: "  aiplex budgets preview --group platform-eng --access-point ide\n  aiplex budgets preview --user alice@localhost --plane mcplex\n  aiplex budgets preview --group platform-eng --provider openai --model gpt-4o\n  aiplex budgets preview --group platform-eng --surface vertex-shared --model gemini-2.5-pro\n  aiplex budgets preview --group platform-eng -f new-budget.yaml",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBudgetsPreview(cmd, opts)
		},
	}
	fl := cmd.Flags()
	fl.StringSliceVar(&opts.groups, "group", nil, "Caller's group name, repeatable")
	fl.StringVar(&opts.user, "user", "", "Caller's user (principal id or name@localhost)")
	fl.StringSliceVar(&opts.agents, "agent", nil, "Caller's agent ID")
	fl.StringVar(&opts.client, "client", "", "Caller's client registration ID")
	fl.StringVar(&opts.accessPoint, "access-point", "", "Access point the request enters through (its project label applies)")
	fl.StringVar(&opts.plane, "plane", "", "llmplex (default), mcplex or a2aplex")
	fl.StringVar(&opts.provider, "provider", "", "Target provider ID")
	fl.StringVar(&opts.surface, "surface", "", "Target model-surface ID")
	fl.StringVar(&opts.model, "model", "", "Target model ID")
	fl.StringVarP(&opts.draft, "file", "f", "", "A draft budget (JSON or YAML) to validate and include; not saved")
	fl.StringVar(&opts.groupProvider, "group-provider", "", "User identity provider ID the caller's --group and --user belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with")
	return cmd
}

func runBudgetsPreview(cmd *cobra.Command, opts budgetPreviewOpts) error {
	c := newClient()
	req := aiplex.BudgetPreviewRequest{
		AccessPoint: opts.accessPoint,
		Plane:       opts.plane,
		Provider:    opts.provider,
		Surface:     opts.surface,
		Model:       opts.model,
	}
	var members budgets.Members
	var userList []string
	if opts.user != "" {
		userList = []string{opts.user}
	}
	sf := &budgetSpecFlags{groupProvider: opts.groupProvider}
	if err := sf.addMembers(cmd.Context(), c, &members, "--user", budgetMemberValues{groups: opts.groups, users: userList}); err != nil {
		return err
	}
	if err := sf.checkGroupProvider(); err != nil {
		return err
	}
	req.Subject.Groups = members.Groups
	if len(members.Principals) > 0 {
		req.Subject.Principal = members.Principals[0]
	}
	if len(opts.agents) > 0 {
		req.Subject.Agent = opts.agents[0]
	}
	req.Subject.Client = opts.client
	if opts.draft != "" {
		raw, err := spReadSpec(opts.draft, cmd.InOrStdin())
		if err != nil {
			return err
		}
		var b budgets.Budget
		if err = spStrictDecode(raw, &b); err != nil {
			return fmt.Errorf("invalid draft budget: %w", err)
		}
		req.Draft = &b
	}
	p, err := c.PreviewBudgets(cmd.Context(), req)
	if err != nil {
		return fmt.Errorf("budget preview: %w", err)
	}
	if spStructured(cmd, p) {
		return nil
	}
	renderBudgetPreview(cmd.OutOrStdout(), p, sf)
	return nil
}

func renderBudgetPreview(out io.Writer, p *aiplex.BudgetPreview, sf *budgetSpecFlags) {
	_, _ = fmt.Fprintf(out, "Preview for plane %s", p.Plane)
	if p.AccessPoint != "" {
		_, _ = fmt.Fprintf(out, ", access point %s", p.AccessPoint)
		if p.Project != "" {
			_, _ = fmt.Fprintf(out, " (project %s)", p.Project)
		}
	}
	if p.Surface != "" {
		_, _ = fmt.Fprintf(out, ", surface %s", p.Surface)
	}
	_, _ = fmt.Fprintln(out)
	if p.Draft != nil {
		if p.Draft.Valid {
			_, _ = fmt.Fprintln(out, "Draft: valid")
		} else {
			_, _ = fmt.Fprintf(out, "Draft: INVALID (%s): %s\n", spDash(p.Draft.Field), p.Draft.Error)
		}
	}
	renderPreviewConflicts(out, collectPreviewConflicts(p))
	renderPreviewDraws(out, p.Draws)
	renderPreviewResolvedWindows(out, p.Draws)
	renderPreviewOverrideGroups(out, p)
	for _, s := range p.Skipped {
		_, _ = fmt.Fprintf(out, "\nSkipped %s: %s\n", s.ID, s.Reason)
	}
	for _, n := range p.Notes {
		_, _ = fmt.Fprintf(out, "\nNote: %s\n", n)
	}
	if note := sf.sourceNote("The caller's groups and user were"); note != "" {
		_, _ = fmt.Fprintf(out, "\nNote: %s\n", note)
	}
}

func collectPreviewConflicts(p *aiplex.BudgetPreview) []budgets.OverrideGroupConflict {
	seen := make(map[string]bool, len(p.Conflicts))
	var out []budgets.OverrideGroupConflict
	for _, c := range p.Conflicts {
		seen[c.OverrideGroup] = true
		out = append(out, c)
	}
	for _, og := range p.OverrideGroups {
		if og.Conflict != nil && !seen[og.Conflict.OverrideGroup] {
			seen[og.Conflict.OverrideGroup] = true
			out = append(out, *og.Conflict)
		}
	}
	return out
}

func renderPreviewConflicts(out io.Writer, conflicts []budgets.OverrideGroupConflict) {
	if len(conflicts) == 0 {
		return
	}
	_, _ = fmt.Fprintln(out, "\nWARNING: Override group conflicts detected (real requests would fail closed with 409 QUOTA_BUDGET_AMBIGUOUS)")
	for _, c := range conflicts {
		ids := strings.Join(c.BudgetIDs, ", ")
		if c.Message != "" {
			_, _ = fmt.Fprintf(out, "  - override_group %s (precedence %d, budgets [%s]): %s\n", c.OverrideGroup, c.Precedence, ids, c.Message)
		} else {
			_, _ = fmt.Fprintf(out, "  - override_group %s (precedence %d, budgets [%s])\n", c.OverrideGroup, c.Precedence, ids)
		}
	}
}

func renderPreviewDraws(out io.Writer, draws []aiplex.BudgetPreviewDraw) {
	if len(draws) == 0 {
		_, _ = fmt.Fprintln(out, "\nThis request would draw from no budget.")
		return
	}
	_, _ = fmt.Fprintln(out, "\nWould draw from")
	t := newTable(keyCol("BUDGET"), col("NAME"), col("LIMIT"), col("WINDOW"), col("MATCH"), col("WHY"))
	for _, d := range draws {
		match, why := "direct", strings.Join(d.Reasons, ",")
		if !d.Direct {
			match, why = "parent", "via "+d.ViaChild
		}
		id := d.ID
		if d.Draft {
			id += " (draft)"
		}
		limitText, winText := budgetLimitText(d.Unit, d.Currency, d.Limit), budgetWindowText(d.Window)
		if len(d.Windows) > 0 {
			limitText, winText = budgetSummaryLimitAndWindow(budgets.Budget{Windows: d.Windows})
		}
		t.add(id, spDash(d.DisplayName), limitText, winText, match, spDash(why))
	}
	t.render(out)
}

func formatPreviewTimePtr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func renderPreviewResolvedWindows(out io.Writer, draws []aiplex.BudgetPreviewDraw) {
	t := newTable(keyCol("BUDGET"), col("WINDOW"), col("LIMIT"), col("WINDOW_START -> WINDOW_END (NEXT RESET)").trunc(truncNever))
	for _, d := range draws {
		id := d.ID
		if d.Draft {
			id += " (draft)"
		}
		if len(d.ResolvedWindows) > 0 {
			for _, rw := range d.ResolvedWindows {
				unit, currency, limit := rw.Unit, rw.Currency, rw.Limit
				if unit == "" {
					unit, currency, limit = d.Unit, d.Currency, d.Limit
				}
				interval := rw.WindowStart.UTC().Format(time.RFC3339) + " -> " + rw.WindowEnd.UTC().Format(time.RFC3339)
				t.add(id, spDash(rw.WindowID), budgetLimitText(unit, currency, limit), interval)
			}
			continue
		}
		if d.WindowStart != nil || d.WindowEnd != nil {
			interval := formatPreviewTimePtr(d.WindowStart) + " -> " + formatPreviewTimePtr(d.WindowEnd)
			t.add(id, "-", budgetLimitText(d.Unit, d.Currency, d.Limit), interval)
		}
	}
	if len(t.rows) == 0 {
		return
	}
	_, _ = fmt.Fprintln(out, "\nResolved windows (window_start -> window_end / next reset)")
	t.render(out)
}

func renderPreviewOverrideGroups(out io.Writer, p *aiplex.BudgetPreview) {
	drawReasons := make(map[string]string, len(p.Draws))
	drawByGroup := map[string][]aiplex.BudgetPreviewDraw{}
	for _, d := range p.Draws {
		if len(d.Reasons) > 0 {
			drawReasons[d.ID] = strings.Join(d.Reasons, ",")
		}
		if d.OverrideGroup != "" {
			drawByGroup[d.OverrideGroup] = append(drawByGroup[d.OverrideGroup], d)
		}
	}
	supByGroup := mergePreviewSuperseded(p)
	groupOrder, outcomeByGroup := collectPreviewOverrideGroupOrder(p, supByGroup, drawByGroup)
	if len(groupOrder) == 0 {
		return
	}
	t := newTable(keyCol("GROUP"), col("STATUS"), col("BUDGET"), col("PRECEDENCE"), col("WINNER"), col("WHY"))
	for _, grp := range groupOrder {
		og := outcomeByGroup[grp]
		if og.Conflict != nil {
			t.add(grp, "conflict", strings.Join(og.Conflict.BudgetIDs, ", "), strconv.Itoa(og.Conflict.Precedence), "-", spDash(og.Conflict.Message))
			continue
		}
		sup := supByGroup[grp]
		winID, winPrec := previewOverrideGroupWinner(og, drawByGroup[grp], sup)
		winLabel := "-"
		if winID != "" {
			winLabel = fmt.Sprintf("%s (precedence %d)", winID, winPrec)
			t.add(grp, "winner", winID, strconv.Itoa(winPrec), winLabel, spDash(drawReasons[winID]))
		}
		for _, s := range sup {
			sWinLabel := winLabel
			if s.WinnerID != "" {
				sWinLabel = fmt.Sprintf("%s (precedence %d)", s.WinnerID, s.WinnerPrecedence)
			}
			t.add(grp, "superseded", s.ID, strconv.Itoa(s.Precedence), sWinLabel, spDash(strings.Join(s.Reasons, ",")))
		}
	}
	if len(t.rows) == 0 {
		return
	}
	_, _ = fmt.Fprintln(out, "\nOverride groups")
	t.render(out)
}

func mergePreviewSuperseded(p *aiplex.BudgetPreview) map[string][]budgets.SupersededBudget {
	out := map[string][]budgets.SupersededBudget{}
	seen := map[string]bool{}
	add := func(s budgets.SupersededBudget) {
		key := s.OverrideGroup + "\x00" + s.ID
		if seen[key] {
			return
		}
		seen[key] = true
		out[s.OverrideGroup] = append(out[s.OverrideGroup], s)
	}
	for _, og := range p.OverrideGroups {
		for _, s := range og.Superseded {
			add(s)
		}
	}
	for _, s := range p.Superseded {
		add(s)
	}
	return out
}

func collectPreviewOverrideGroupOrder(p *aiplex.BudgetPreview, supByGroup map[string][]budgets.SupersededBudget, drawByGroup map[string][]aiplex.BudgetPreviewDraw) ([]string, map[string]budgets.OverrideGroupOutcome) {
	outcomeByGroup := make(map[string]budgets.OverrideGroupOutcome, len(p.OverrideGroups))
	order := make([]string, 0, len(p.OverrideGroups))
	for _, og := range p.OverrideGroups {
		if _, exists := outcomeByGroup[og.OverrideGroup]; !exists {
			order = append(order, og.OverrideGroup)
		}
		outcomeByGroup[og.OverrideGroup] = og
	}
	var extra []string
	seenExtra := map[string]bool{}
	for grp := range supByGroup {
		if _, exists := outcomeByGroup[grp]; !exists && !seenExtra[grp] {
			seenExtra[grp] = true
			extra = append(extra, grp)
		}
	}
	for grp := range drawByGroup {
		if _, exists := outcomeByGroup[grp]; !exists && !seenExtra[grp] {
			seenExtra[grp] = true
			extra = append(extra, grp)
		}
	}
	sort.Strings(extra)
	return append(order, extra...), outcomeByGroup
}

func previewOverrideGroupWinner(og budgets.OverrideGroupOutcome, draws []aiplex.BudgetPreviewDraw, sup []budgets.SupersededBudget) (string, int) {
	if og.WinnerID != "" {
		return og.WinnerID, og.WinnerPrecedence
	}
	if len(draws) > 0 {
		return draws[0].ID, draws[0].Precedence
	}
	if len(sup) > 0 {
		return sup[0].WinnerID, sup[0].WinnerPrecedence
	}
	return "", 0
}

// spRenderBudgets prints the budgets block of a subject or access point.
func spRenderBudgets(out io.Writer, b aiplex.OverviewBudgets) {
	fmt.Fprintln(out, "\nBudgets")
	if len(b.Applicable) == 0 {
		fmt.Fprintln(out, "  none apply")
	} else {
		t := newTable(keyCol("BUDGET"), col("LIMIT"), col("SPENT"), col("REMAINING"), col("WHY"))
		for _, item := range b.Applicable {
			spent, remaining := spUnknown, spUnknown
			if item.Counters == "available" {
				spent, remaining = item.Spent, item.Remaining
			}
			why := strings.Join(item.MatchedBy, ",")
			if len(item.ViaAccessPoints) > 0 {
				why = strings.TrimPrefix(why+",access point "+strings.Join(item.ViaAccessPoints, "+"), ",")
			}
			if !item.Direct && item.ViaChild != "" {
				why = "parent of " + item.ViaChild
			}
			t.add(item.ID, budgetLimitText(item.Unit, item.Currency, item.Limit), spent, remaining, spDash(why))
		}
		t.render(out)
	}
	if b.Note != "" {
		fmt.Fprintf(out, "  Note: %s\n", b.Note)
	}
}

type cliAdjustmentTarget struct {
	kind     string
	id       string
	basePath string
}

func resolveCLIAdjustmentTarget(args []string, overrideGroup string) (cliAdjustmentTarget, error) {
	group := strings.TrimSpace(overrideGroup)
	if group != "" {
		if len(args) > 0 {
			return cliAdjustmentTarget{}, usageError("specify either a budget ID argument or --override-group, not both")
		}
		return cliAdjustmentTarget{
			kind:     budgets.AdjustmentTargetOverrideGroup,
			id:       group,
			basePath: "/api/v1/budgets/override-groups/" + url.PathEscape(group),
		}, nil
	}
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return cliAdjustmentTarget{}, usageError("specify a budget ID argument or --override-group <group>")
	}
	id := strings.TrimSpace(args[0])
	return cliAdjustmentTarget{
		kind:     budgets.AdjustmentTargetBudget,
		id:       id,
		basePath: "/api/v1/budgets/" + url.PathEscape(id),
	}, nil
}

func budgetAdjustmentDo(ctx context.Context, method, path string, body any, out any, headers map[string]string) (http.Header, error) {
	c := newClient()
	u := strings.TrimRight(c.BaseURL, "/") + path

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request: %w", err)
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reqBody)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tok := resolveToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	hc := c.HTTPClient
	if hc == nil {
		hc = aiplex.NewNoRedirectHTTPClient(30 * time.Second)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if redirErr := aiplex.RefusedRedirect(req.URL, resp); redirErr != nil {
		return nil, redirErr
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		apiErr := &aiplex.Error{
			StatusCode: resp.StatusCode,
			Code:       http.StatusText(resp.StatusCode),
			Message:    strings.TrimSpace(string(raw)),
			ETag:       resp.Header.Get("ETag"),
		}
		var parsed struct {
			Code      string         `json:"code"`
			Message   string         `json:"message"`
			Details   map[string]any `json:"details"`
			RequestID string         `json:"request_id"`
			TraceID   string         `json:"trace_id"`
		}
		if json.Unmarshal(raw, &parsed) == nil && (parsed.Code != "" || parsed.Message != "") {
			if parsed.Code != "" {
				apiErr.Code = parsed.Code
			}
			if parsed.Message != "" {
				apiErr.Message = parsed.Message
			}
			apiErr.Details = parsed.Details
			apiErr.RequestID = parsed.RequestID
			apiErr.TraceID = parsed.TraceID
		}
		return nil, apiErr
	}
	if out != nil && resp.StatusCode != http.StatusNoContent {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return nil, fmt.Errorf("decode response: %w", err)
		}
	}
	return resp.Header, nil
}

func budgetsAdjustmentsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "adjustments",
		Aliases: []string{"adjustment", "adj"},
		Short:   "Manage per-principal / per-actor budget overrides and adjustments",
		Long: `Inspect, replace, or remove per-principal and per-actor limit overrides and
expiring top-ups targeting a partitioned budget or override_group.`,
		Example: `  aiplex budgets adjustments list seat-default
  aiplex budgets adjustments set seat-default --scope-key alice --override-limit 150.00 --unit cost --currency USD
  aiplex budgets adjustments delete --override-group dev-pool --scope-key principal:alice --yes`,
	}
	cmd.AddCommand(budgetsAdjustmentsListCmd(), budgetsAdjustmentsSetCmd(), budgetsAdjustmentsDeleteCmd())
	return cmd
}

func budgetsAdjustmentsListCmd() *cobra.Command {
	var (
		overrideGroup string
		scopeKey      string
	)
	cmd := &cobra.Command{
		Use:   "list [budget-id]",
		Short: "List adjustments for a budget or override group",
		Example: `  aiplex budgets adjustments list seat-default
  aiplex budgets adjustments list --override-group dev-pool --scope-key alice`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := resolveCLIAdjustmentTarget(args, overrideGroup)
			if err != nil {
				return err
			}
			path := target.basePath + "/adjustments"
			if sk := strings.TrimSpace(scopeKey); sk != "" {
				path += "?scope_key=" + url.QueryEscape(sk)
			}
			var recs []resources.Record
			if _, err := budgetAdjustmentDo(cmd.Context(), http.MethodGet, path, nil, &recs, nil); err != nil {
				return spExplain("list adjustments", err)
			}
			if spStructured(cmd, recs) {
				return nil
			}
			if len(recs) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No budget adjustments.")
				return nil
			}
			t := newTable(keyCol("ID"), col("TARGET"), col("SCOPE"), col("ENTRIES"), col("REV"))
			for _, rec := range recs {
				var adj budgets.Adjustment
				_ = json.Unmarshal(rec.Spec, &adj)
				t.add(rec.ID, adj.TargetKind+":"+adj.TargetID, spDash(adj.ScopeKey), strconv.Itoa(len(adj.Entries)), strconv.FormatUint(rec.Revision, 10))
			}
			t.render(cmd.OutOrStdout())
			return nil
		},
	}
	cmd.Flags().StringVar(&overrideGroup, "override-group", "", "Target override group instead of a single budget")
	cmd.Flags().StringVar(&scopeKey, "scope-key", "", "Filter by partition scope key (e.g. principal:<id> or actor:<id>)")
	return cmd
}

func budgetsAdjustmentsSetCmd() *cobra.Command {
	var (
		overrideGroup string
		scopeKey      string
		filePath      string
		overrideLimit string
		unit          string
		currency      string
		entryID       string
		model         string
		windowID      string
		expiresAt     string
		reason        string
		expected      uint64
	)
	cmd := &cobra.Command{
		Use:   "set [budget-id]",
		Short: "Update one limit override or replace the full adjustment from a file",
		Long: `Use --override-limit to set one override while preserving top-ups and other
selectors. The write uses the revision read from the server or the pinned
--expected-revision. Use -f only to replace the entire adjustment, including
its top-ups. A zero base limit still allows matching top-ups. To stop all
calls, set zero on a dedicated request budget without grants.`,
		Example: `  aiplex budgets adjustments set seat-default --scope-key alice --override-limit 50.00 --model gemini-2.5-pro --reason "launch week"
  aiplex budgets adjustments set --override-group dev-pool --scope-key principal:bob -f adjustment.json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := resolveCLIAdjustmentTarget(args, overrideGroup)
			if err != nil {
				return err
			}

			var adj budgets.Adjustment
			var fileRevision *uint64
			if filePath != "" {
				if cmd.Flags().Changed("override-limit") {
					return usageError("use either -f or --override-limit, not both")
				}
				raw, rerr := spReadSpec(filePath, cmd.InOrStdin())
				if rerr != nil {
					return rerr
				}
				split, serr := spSplitRecord(raw)
				if serr == nil {
					serr = spStrictDecode(split.spec, &adj)
				}
				if serr != nil {
					return usageError(fmt.Sprintf("invalid adjustment spec: %v", serr))
				}
				if split.record && adj.ID != "" && split.id != adj.ID {
					return usageError(fmt.Sprintf("record id %q differs from spec id %q", split.id, adj.ID))
				}
				fileRevision = split.revision
				if adj.ScopeKey == "" {
					adj.ScopeKey = strings.TrimSpace(scopeKey)
				} else if sk := strings.TrimSpace(scopeKey); sk != "" && sk != adj.ScopeKey {
					return usageError(fmt.Sprintf("--scope-key %q differs from file scope_key %q", sk, adj.ScopeKey))
				}
				if adj.TargetKind == "" {
					adj.TargetKind = target.kind
				} else if adj.TargetKind != target.kind {
					return usageError(fmt.Sprintf("file target_kind %q differs from target kind %q", adj.TargetKind, target.kind))
				}
				if adj.TargetID == "" {
					adj.TargetID = target.id
				} else if adj.TargetID != target.id {
					return usageError(fmt.Sprintf("file target_id %q differs from target %q", adj.TargetID, target.id))
				}
			} else {
				if strings.TrimSpace(scopeKey) == "" {
					return usageError("--scope-key is required when -f is not set")
				}
				if strings.TrimSpace(overrideLimit) == "" {
					return usageError("specify either -f <file> or --override-limit <amount>")
				}
				if strings.TrimSpace(unit) == "" && target.kind == budgets.AdjustmentTargetBudget {
					if bRec, berr := newClient().GetBudget(cmd.Context(), target.id); berr == nil {
						unit = bRec.Spec.EffectiveUnit()
						if currency == "" {
							currency = bRec.Spec.EffectiveCurrency()
						}
					}
				}
				if strings.TrimSpace(unit) == "" {
					return usageError("--unit is required with --override-limit (cost, tokens, or requests)")
				}
				var expPtr *time.Time
				if strings.TrimSpace(expiresAt) != "" {
					parsedExp, perr := time.Parse(time.RFC3339, strings.TrimSpace(expiresAt))
					if perr != nil {
						return usageError(fmt.Sprintf("invalid --expires-at: %v", perr))
					}
					expUTC := parsedExp.UTC()
					expPtr = &expUTC
				}
				eid := strings.TrimSpace(entryID)
				if eid == "" {
					eid = "override"
				}
				adj = budgets.Adjustment{
					TargetKind: target.kind,
					TargetID:   target.id,
					ScopeKey:   strings.TrimSpace(scopeKey),
					Entries: []budgets.AdjustmentEntry{{
						ID:        eid,
						Mode:      budgets.AdjustmentModeOverrideLimit,
						Unit:      strings.TrimSpace(unit),
						Currency:  strings.TrimSpace(currency),
						Amount:    strings.TrimSpace(overrideLimit),
						Model:     strings.TrimSpace(model),
						WindowID:  strings.TrimSpace(windowID),
						ExpiresAt: expPtr,
						Reason:    strings.TrimSpace(reason),
					}},
				}
			}

			if adj.ScopeKey == "" {
				return usageError("scope_key is required")
			}

			rev, err := spPinRevision(cmd, expected, fileRevision)
			if err != nil {
				return err
			}
			inline := filePath == ""
			if inline || !rev.pinned {
				var existing []resources.Record
				qPath := target.basePath + "/adjustments?scope_key=" + url.QueryEscape(adj.ScopeKey)
				if _, err := budgetAdjustmentDo(cmd.Context(), http.MethodGet, qPath, nil, &existing, nil); err != nil {
					return spExplain("read adjustment", err)
				}
				var current uint64
				switch len(existing) {
				case 0:
				case 1:
					current = existing[0].Revision
				default:
					return newCLIError(exitConflict, "multiple adjustments returned for one scope")
				}
				if rev.pinned && rev.value != current {
					return newCLIError(exitConflict, fmt.Sprintf("expected adjustment revision %d, found %d", rev.value, current),
						"Inspect the latest entries with aiplex budgets adjustments list before retrying.")
				}
				if !rev.pinned {
					rev.read(current)
				}
				if inline && len(existing) == 1 {
					if err := mergeInlineOverride(&adj, existing[0], strings.TrimSpace(entryID) != "", time.Now()); err != nil {
						return err
					}
				}
			}

			var saved resources.Record
			headers := map[string]string{"If-Match": strconv.FormatUint(rev.value, 10)}
			if _, err := budgetAdjustmentDo(cmd.Context(), http.MethodPut, target.basePath+"/adjustments", adj, &saved, headers); err != nil {
				return spExplain("set adjustment", err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Saved adjustment %s (revision %d)\n", saved.ID, saved.Revision)
			return nil
		},
	}
	cmd.Flags().StringVar(&overrideGroup, "override-group", "", "Target override group instead of a single budget")
	cmd.Flags().StringVar(&scopeKey, "scope-key", "", "Partition scope key (e.g. principal:<id>, actor:<id>, or <id>)")
	cmd.Flags().StringVarP(&filePath, "file", "f", "", "Adjustment specification file (JSON or YAML; use '-' for stdin)")
	cmd.Flags().StringVar(&overrideLimit, "override-limit", "", "Update the matching override and preserve all other entries")
	cmd.Flags().StringVar(&unit, "unit", "", "Unit for inline --override-limit: cost, tokens, or requests")
	cmd.Flags().StringVar(&currency, "currency", "", "ISO currency for inline cost --override-limit (e.g. USD)")
	cmd.Flags().StringVar(&entryID, "entry-id", "", "Entry ID for inline --override-limit (default: override)")
	cmd.Flags().StringVar(&model, "model", "", "Optional model selector for inline --override-limit")
	cmd.Flags().StringVar(&windowID, "window-id", "", "Optional window ID selector for inline --override-limit")
	cmd.Flags().StringVar(&expiresAt, "expires-at", "", "Optional RFC3339 expiry timestamp for inline --override-limit")
	cmd.Flags().StringVar(&reason, "reason", "", "Optional audit reason for inline --override-limit")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Expected revision (If-Match). Default: file revision or current server revision")
	return cmd
}

// Merge by selector, never by ID alone. Reusing an ID for a different
// selector would silently remove the earlier override or a portal grant.
func mergeInlineOverride(next *budgets.Adjustment, record resources.Record, explicitID bool, now time.Time) error {
	current, err := budgets.DecodeAdjustment(record.ID, record.Spec)
	if err == nil {
		err = current.Validate()
	}
	if err != nil {
		return newCLIError(exitConflict, fmt.Sprintf("cannot merge the stored adjustment: %v", err))
	}
	scope := next.ScopeKey
	if record.Kind != budgets.KindAdjustment || record.Revision == 0 ||
		current.TargetKind != next.TargetKind || current.TargetID != next.TargetID ||
		(current.ScopeKey != scope && current.ScopeKey != "principal:"+scope && current.ScopeKey != "actor:"+scope) {
		return newCLIError(exitConflict, "the stored adjustment does not match the requested target and scope")
	}

	entry := next.Entries[0]
	match := -1
	for i, prior := range current.Entries {
		sameSelector := prior.Mode == budgets.AdjustmentModeOverrideLimit &&
			prior.Model == entry.Model && prior.WindowID == entry.WindowID && prior.WindowStart == nil
		if sameSelector {
			if match >= 0 || (explicitID && entry.ID != prior.ID) {
				return newCLIError(exitConflict, fmt.Sprintf("override %q already targets this selector", prior.ID),
					"Use its --entry-id or review the whole adjustment with aiplex budgets adjustments list.")
			}
			entry.ID = prior.ID
			match = i
			continue
		}
		if strings.Trim(entry.Amount, "0.") == "" && mayRaiseInlineLimit(entry, prior, now) {
			return newCLIError(exitConflict, fmt.Sprintf("a zero base limit could still allow calls through %s %q", prior.Mode, prior.ID),
				"To block calls, set zero on a separate request budget without grants.",
				"To keep these grants with a zero base, use -f with the complete adjustment and its revision.")
		}
	}
	if match >= 0 {
		current.Entries[match] = entry
	} else {
		for _, prior := range current.Entries {
			if prior.ID == entry.ID {
				return newCLIError(exitConflict, fmt.Sprintf("entry %q already belongs to another selector or top-up", entry.ID),
					"Choose a different --entry-id to keep that entry.")
			}
		}
		current.Entries = append(current.Entries, entry)
	}
	// The server verifies this ID against its own canonical scope key.
	next.ID = current.ID
	next.Entries = current.Entries
	next.PrincipalID = current.PrincipalID
	return nil
}

// Catch overlapping positive grants and more-specific overrides in this
// record before an operator mistakes a zero base limit for a hard stop.
func mayRaiseInlineLimit(entry, prior budgets.AdjustmentEntry, now time.Time) bool {
	if strings.Trim(prior.Amount, "0.") == "" || prior.ExpiresAt != nil && !prior.ExpiresAt.After(now) {
		return false
	}
	if entry.Model != "" && prior.Model != "" && entry.Model != prior.Model {
		return false
	}
	if entry.WindowID != "" && prior.WindowID != "" && entry.WindowID != prior.WindowID {
		return false
	}
	if prior.Mode == budgets.AdjustmentModeTopUp {
		return true
	}
	// Model has precedence over the window start, then the window ID.
	if prior.Model != entry.Model {
		return prior.Model != ""
	}
	return prior.WindowStart != nil || prior.WindowID != "" && entry.WindowID == ""
}

func budgetsAdjustmentsDeleteCmd() *cobra.Command {
	var (
		overrideGroup string
		adjID         string
		scopeKey      string
		expected      uint64
		yes           bool
	)
	cmd := &cobra.Command{
		Use:   "delete [budget-id]",
		Short: "Delete an adjustment for a principal or actor",
		Example: `  aiplex budgets adjustments delete seat-default --scope-key alice --yes
  aiplex budgets adjustments delete --override-group dev-pool --adj-id adj-123 --expected-revision 2 --yes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := resolveCLIAdjustmentTarget(args, overrideGroup)
			if err != nil {
				return err
			}
			adjID = strings.TrimSpace(adjID)
			scopeKey = strings.TrimSpace(scopeKey)
			if adjID == "" && scopeKey == "" {
				return usageError("specify either --adj-id or --scope-key")
			}
			if adjID != "" && scopeKey != "" {
				return usageError("specify either --adj-id or --scope-key, not both")
			}

			rev := expected
			revPinned := cmd.Flags().Changed("expected-revision")
			if adjID == "" {
				var existing []resources.Record
				qPath := target.basePath + "/adjustments?scope_key=" + url.QueryEscape(scopeKey)
				_, gerr := budgetAdjustmentDo(cmd.Context(), http.MethodGet, qPath, nil, &existing, nil)
				if gerr == nil && len(existing) == 1 {
					adjID = existing[0].ID
					if !revPinned {
						rev = existing[0].Revision
					}
				} else if (gerr == nil && len(existing) == 0) || spIsNotFound(gerr) {
					if revPinned && (strings.HasPrefix(scopeKey, "principal:") || strings.HasPrefix(scopeKey, "actor:")) {
						adjID = budgets.AdjustmentResourceID(target.kind, target.id, scopeKey)
					} else {
						return newCLIError(exitNotFound, fmt.Sprintf("no adjustment found for %s %s scope %q", target.kind, target.id, scopeKey))
					}
				} else {
					return spExplain("read adjustment", gerr)
				}
			} else if !revPinned {
				var list []resources.Record
				if _, lerr := budgetAdjustmentDo(cmd.Context(), http.MethodGet, target.basePath+"/adjustments", nil, &list, nil); lerr != nil {
					return spExplain("list adjustments", lerr)
				}
				found := false
				for _, rec := range list {
					if rec.ID == adjID {
						rev = rec.Revision
						found = true
						break
					}
				}
				if !found {
					return newCLIError(exitNotFound, fmt.Sprintf("adjustment %q not found on %s %s", adjID, target.kind, target.id))
				}
			}

			if rev == 0 {
				return usageError("could not determine non-zero revision for adjustment delete; pass --expected-revision")
			}
			if err := confirm(cmd, yes, "Delete budget adjustment "+adjID+"?"); err != nil {
				return err
			}
			delPath := target.basePath + "/adjustments/" + url.PathEscape(adjID)
			if _, err := budgetAdjustmentDo(cmd.Context(), http.MethodDelete, delPath, nil, nil, map[string]string{"If-Match": strconv.FormatUint(rev, 10)}); err != nil {
				return spExplain("delete adjustment", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted adjustment %s\n", adjID)
			return nil
		},
	}
	cmd.Flags().StringVar(&overrideGroup, "override-group", "", "Target override group instead of a single budget")
	cmd.Flags().StringVar(&adjID, "adj-id", "", "Canonical adjustment resource ID to delete")
	cmd.Flags().StringVar(&scopeKey, "scope-key", "", "Partition scope key (e.g. principal:<id> or actor:<id>)")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Expected revision (If-Match)")
	addYesFlag(cmd, &yes)
	return cmd
}

func budgetsTopUpCmd() *cobra.Command {
	var (
		overrideGroup string
		scopeKey      string
		entryID       string
		amount        string
		unit          string
		currency      string
		model         string
		windowID      string
		windowStart   string
		expiresIn     string
		expiresAt     string
		reason        string
	)
	cmd := &cobra.Command{
		Use:   "top-up [budget-id]",
		Short: "Grant an expiring top-up to a principal or actor budget partition",
		Example: `  aiplex budgets top-up seat-default --scope-key alice --amount 25.00 --expires-in 24h --reason "incident response"
  aiplex budgets top-up --override-group dev-pool --scope-key principal:bob --amount 100.00 --expires-at 2026-12-31T23:59:59Z`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := resolveCLIAdjustmentTarget(args, overrideGroup)
			if err != nil {
				return err
			}
			if strings.TrimSpace(scopeKey) == "" {
				return usageError("--scope-key is required")
			}
			if strings.TrimSpace(amount) == "" {
				return usageError("--amount is required")
			}
			hasIn := strings.TrimSpace(expiresIn) != ""
			hasAt := strings.TrimSpace(expiresAt) != ""
			if hasIn == hasAt {
				return usageError("specify exactly one of --expires-in or --expires-at")
			}

			payload := map[string]any{
				"scope_key": strings.TrimSpace(scopeKey),
				"amount":    strings.TrimSpace(amount),
			}
			if v := strings.TrimSpace(entryID); v != "" {
				payload["entry_id"] = v
			}
			if v := strings.TrimSpace(unit); v != "" {
				payload["unit"] = v
			}
			if v := strings.TrimSpace(currency); v != "" {
				payload["currency"] = v
			}
			if v := strings.TrimSpace(model); v != "" {
				payload["model"] = v
			}
			if v := strings.TrimSpace(windowID); v != "" {
				payload["window_id"] = v
			}
			if v := strings.TrimSpace(reason); v != "" {
				payload["reason"] = v
			}
			if v := strings.TrimSpace(windowStart); v != "" {
				ws, perr := time.Parse(time.RFC3339, v)
				if perr != nil {
					return usageError(fmt.Sprintf("invalid --window-start: %v", perr))
				}
				payload["window_start"] = ws.UTC()
			}
			if hasIn {
				d, derr := time.ParseDuration(strings.TrimSpace(expiresIn))
				if derr != nil || d < time.Second {
					return usageError("--expires-in must be a positive duration of at least 1s (e.g. 1h, 30m)")
				}
				payload["expires_in_seconds"] = int64(d.Seconds())
			}
			if hasAt {
				exp, perr := time.Parse(time.RFC3339, strings.TrimSpace(expiresAt))
				if perr != nil {
					return usageError(fmt.Sprintf("invalid --expires-at: %v", perr))
				}
				payload["expires_at"] = exp.UTC()
			}

			var saved resources.Record
			header, err := budgetAdjustmentDo(cmd.Context(), http.MethodPost, target.basePath+"/top-ups", payload, &saved, nil)
			if err != nil {
				return spExplain("grant budget top-up", err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			message := "Granted top-up"
			if header.Get("X-Aiplex-Top-Up-Status") == "unchanged" {
				message = "Top-up unchanged"
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s on %s (revision %d)\n", message, saved.ID, saved.Revision)
			return err
		},
	}
	cmd.Flags().StringVar(&overrideGroup, "override-group", "", "Target override group instead of a single budget")
	cmd.Flags().StringVar(&scopeKey, "scope-key", "", "Partition scope key (e.g. principal:<id>, actor:<id>, or <id>)")
	cmd.Flags().StringVar(&entryID, "entry-id", "", "Stable ID for safe retries of this grant (auto-generated if omitted)")
	cmd.Flags().StringVar(&amount, "amount", "", "Positive top-up amount in the budget's unit")
	cmd.Flags().StringVar(&unit, "unit", "", "Optional unit check (cost, tokens, or requests)")
	cmd.Flags().StringVar(&currency, "currency", "", "Optional ISO currency check for cost budgets")
	cmd.Flags().StringVar(&model, "model", "", "Optional model selector")
	cmd.Flags().StringVar(&windowID, "window-id", "", "Optional window ID selector")
	cmd.Flags().StringVar(&windowStart, "window-start", "", "Optional RFC3339 window start pin")
	cmd.Flags().StringVar(&expiresIn, "expires-in", "", "Top-up lifetime duration (e.g. 24h, 30m)")
	cmd.Flags().StringVar(&expiresAt, "expires-at", "", "Top-up RFC3339 expiration timestamp")
	cmd.Flags().StringVar(&reason, "reason", "", "Optional audit reason")
	return cmd
}
