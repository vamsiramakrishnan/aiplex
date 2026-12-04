package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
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
	cmd.AddCommand(budgetsListCmd(), budgetsGetCmd(), budgetsCreateCmd(), budgetsUpdateCmd(), budgetsDeleteCmd(), budgetsStatusCmd(), budgetsPreviewCmd())
	registerLister("budgets", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		list, err := c.ListBudgets(ctx)
		ids := make([]string, 0, len(list))
		for _, r := range list {
			ids = append(ids, r.ID)
		}
		return ids, err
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
		if w.Minutes > 0 {
			return fmt.Sprintf("every %dm", w.Minutes)
		}
		return fmt.Sprintf("every %dh", w.Hours)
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

func budgetMemberCount(m budgets.Members) int {
	return len(m.Groups) + len(m.Principals) + len(m.Agents) + len(m.ClientRegistrations) + len(m.AccessPoints) + len(m.Projects) + len(m.Providers) + len(m.Models)
}

func budgetsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List budgets (admin or deployer)",
		Example: "  aiplex budgets list\n  aiplex budgets list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			list, err := newClient().ListBudgets(cmd.Context())
			if err != nil {
				return fmt.Errorf("list budgets: %w", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No budgets. Create one with: aiplex budgets create <id> --unit cost --currency USD --amount 100 --window month --group <group>")
				return nil
			}
			t := newTable(keyCol("ID"), col("NAME"), idCol("PARENT"), col("LIMIT"), col("WINDOW"), col("MEMBERS"), col("REV"))
			for _, r := range list {
				s := r.Spec
				limitText, winText := budgetSummaryLimitAndWindow(s)
				t.add(r.ID, spDash(s.DisplayName), spDash(s.Parent), limitText, winText, strconv.Itoa(budgetMemberCount(s.Members)), strconv.FormatUint(r.Revision, 10))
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
			r, err := c.GetBudget(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get budget: %w", err)
			}
			if spStructured(cmd, r) {
				return nil
			}
			out, s := cmd.OutOrStdout(), r.Spec
			fmt.Fprintf(out, "Budget %s (revision %d)\n", r.ID, r.Revision)
			if s.DisplayName != "" {
				fmt.Fprintf(out, "  Name:     %s\n", s.DisplayName)
			}
			if s.Parent != "" {
				fmt.Fprintf(out, "  Parent:   %s\n", s.Parent)
			}
			if len(s.Windows) > 0 {
				for _, ws := range s.Windows {
					fmt.Fprintf(out, "  Window %s: %s per %s\n", ws.ID, budgetLimitText(ws.Limit.Unit, ws.Limit.Currency, ws.Limit.Amount), budgetWindowText(ws.Window))
				}
			} else {
				fmt.Fprintf(out, "  Limit:    %s per %s\n", budgetLimitText(s.Limit.Unit, s.Limit.Currency, s.Limit.Amount), budgetWindowText(s.Window))
			}
			if s.EffectivePartition() != budgets.PartitionShared {
				fmt.Fprintf(out, "  Partition: %s\n", s.EffectivePartition())
			}
			if s.OverrideGroup != "" {
				fmt.Fprintf(out, "  Override: group %s (precedence %d)\n", s.OverrideGroup, s.Precedence)
			} else if s.Precedence != 0 {
				fmt.Fprintf(out, "  Precedence: %d\n", s.Precedence)
			}
			if s.EffectiveUnit() == budgets.UnitCost {
				fmt.Fprintf(out, "  Unknown cost: %s\n", s.EffectiveOnUnknownCost())
			}
			if s.IncludeToolCalls && s.IncludeAgentCalls {
				fmt.Fprintln(out, "  Counts:   model, tool and agent calls")
			} else if s.IncludeToolCalls {
				fmt.Fprintln(out, "  Counts:   model and tool calls")
			} else if s.IncludeAgentCalls {
				fmt.Fprintln(out, "  Counts:   model and agent calls")
			}
			m := s.Members
			if m.Empty() {
				fmt.Fprintln(out, "  Members:  none directly (draws only through child budgets)")
			}
			for _, g := range m.Groups {
				fmt.Fprintf(out, "  Member:   group %s (source %s)\n", g.ID, g.Source)
			}
			for _, kv := range []struct {
				kind   string
				values []string
			}{{"principal", m.Principals}, {"agent", m.Agents}, {"client registration", m.ClientRegistrations}, {"access point", m.AccessPoints}, {"project", m.Projects}, {"provider", m.Providers}, {"model", m.Models}} {
				for _, v := range kv.values {
					fmt.Fprintf(out, "  Member:   %s %s\n", kv.kind, v)
				}
			}
			fmt.Fprintf(out, "  Alerts:   %s %%\n", intsText(s.EffectiveThresholds()))
			if st, err := c.GetBudgetStatus(cmd.Context(), args[0]); err == nil {
				unit := st.Unit
				if st.Currency != "" {
					unit = st.Currency
				}
				fmt.Fprintf(out, "\nThis window (%s to %s)\n", st.Window.Start.UTC().Format("2006-01-02 15:04Z"), st.Window.End.UTC().Format("2006-01-02 15:04Z"))
				fmt.Fprintf(out, "  Spent %s, reserved %s, remaining %s of %s %s\n", st.Spent, st.Reserved, st.Remaining, st.Limit, unit)
			} else {
				reason := err.Error()
				var apiErr *aiplex.Error
				if errors.As(err, &apiErr) {
					if apiErr.Message != "" {
						reason = apiErr.Message
					} else if apiErr.Code != "" {
						reason = apiErr.Code
					}
				}
				fmt.Fprintf(out, "\nCounters are unavailable: %s\n", reason)
			}
			fmt.Fprintf(out, "Next: aiplex budgets status %s    aiplex budgets preview --access-point <id>\n", r.ID)
			return nil
		},
	}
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
	name, parent, unit, currency, amount, window, timezone, onUnknown string
	partition, overrideGroup                                          string
	hours, minutes, precedence                                        int
	groups, users, agents, clients, accessPoints, projects            []string
	providers, models                                                 []string
	thresholds                                                        []int
	update, includeToolCalls, includeAgentCalls                       bool
	// groupProvider is --group-provider; source is the member source resolved
	// from it (or from the caller's own identity), once per command, and
	// sourceUsed records whether a group or user was qualified with it.
	groupProvider string
	source        *memberSource
	sourceUsed    bool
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
	fl.StringVar(&f.partition, "partition", "", "Counter partition mode: shared (default), per_principal or per_actor")
	fl.StringVar(&f.overrideGroup, "override-group", "", "Override group ID for partitioned precedence competition")
	fl.IntVar(&f.precedence, "precedence", 0, "Precedence within override-group (higher wins)")
	fl.StringVar(&f.onUnknown, "on-unknown-cost", "", "Cost budgets: deny (default) refuses a model with no price; allow_and_flag admits it and counts it as unknown cost")
	fl.IntSliceVar(&f.thresholds, "threshold", nil, "Alert threshold in percent, repeatable (default 50, 80, 100)")
	fl.BoolVar(&f.includeToolCalls, "include-tool-calls", false, "Cost budgets: also count managed tool calls at their price (off by default: model calls only; deployment actions are never counted by it); --include-tool-calls=false turns it off")
	fl.BoolVar(&f.includeAgentCalls, "include-agent-calls", false, "Cost and tokens budgets: also count agent-to-agent calls (a2aplex); --include-agent-calls=false turns it off")
	fl.StringVar(&f.groupProvider, "group-provider", "", groupProviderHelp)
	if forCreate {
		fl.StringSliceVar(&f.groups, "group", nil, "Member group name from your identity provider (or the one named by --group-provider), repeatable")
		fl.StringSliceVar(&f.users, "user", nil, "Member user (subject at the identity provider, principal id, or name@localhost in aiplex dev), repeatable")
		fl.StringSliceVar(&f.agents, "agent", nil, "Member agent ID, repeatable")
		fl.StringSliceVar(&f.clients, "client", nil, "Member client registration ID, repeatable")
		fl.StringSliceVar(&f.accessPoints, "access-point", nil, "Member access point ID, repeatable")
		fl.StringSliceVar(&f.projects, "project", nil, "Member project label (set on an access point with its project field), repeatable")
		fl.StringSliceVar(&f.providers, "provider", nil, "Restrict matches to provider ID, repeatable")
		fl.StringSliceVar(&f.models, "model", nil, "Restrict matches to model ID, repeatable")
		fl.BoolVar(&f.update, "update", false, "If the budget exists, replace its whole specification at the current revision (fields you omit are removed)")
	}
}

func parseBudgetWindowWithDuration(window, zone string, hours, minutes int) (budgets.Window, error) {
	switch window {
	case "day", "week", "month":
		if hours != 0 || minutes != 0 {
			return budgets.Window{}, usageError("--hours and --minutes apply only to rolling or tumbling windows")
		}
		if zone == "" {
			zone = "UTC"
		}
		return budgets.Window{Kind: budgets.WindowCalendar, Unit: window, TimeZone: zone}, nil
	case "rolling":
		if zone != "" {
			return budgets.Window{}, usageError("--timezone applies only to day, week and month windows")
		}
		if hours > 0 && minutes > 0 {
			return budgets.Window{}, usageError("--hours and --minutes are mutually exclusive")
		}
		if hours <= 0 && minutes <= 0 {
			return budgets.Window{}, usageError("rolling window requires --hours or --minutes", "Example: --window rolling --hours 5")
		}
		return budgets.Window{Kind: budgets.WindowRolling, Hours: hours, Minutes: minutes}, nil
	}
	if strings.HasPrefix(window, "rolling-") || strings.HasPrefix(window, "rolling:") {
		rest := window[len("rolling")+1:]
		if zone != "" {
			return budgets.Window{}, usageError("--timezone applies only to day, week and month windows")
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
	if m := budgetWindowHours.FindStringSubmatch(window); m != nil {
		if zone != "" {
			return budgets.Window{}, usageError("--timezone applies only to day, week and month windows")
		}
		h, _ := strconv.Atoi(m[1])
		return budgets.Window{Kind: budgets.WindowTumbling, Hours: h}, nil
	}
	if m := budgetWindowMinutes.FindStringSubmatch(window); m != nil {
		if zone != "" {
			return budgets.Window{}, usageError("--timezone applies only to day, week and month windows")
		}
		mins, _ := strconv.Atoi(m[1])
		return budgets.Window{Kind: budgets.WindowTumbling, Minutes: mins}, nil
	}
	return budgets.Window{}, usageError("--window must be month, week, day, rolling (with --hours/--minutes), or a tumbling window such as 6h")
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
func (f *budgetSpecFlags) addMembers(ctx context.Context, c *aiplex.Client, m *budgets.Members, userFlag string, groups, users, agents, clients, aps, projects, providers, models []string) error {
	if len(nonEmpty(groups))+len(nonEmpty(users)) > 0 {
		src, err := f.memberSource(ctx, c)
		if err != nil {
			return err
		}
		if len(nonEmpty(groups)) > 0 && src.issuer == "" {
			return usageError("--group needs a signed-in identity to know which identity provider the groups belong to", "Sign in (aiplex login, or eval \"$(aiplex dev env)\"), name the provider with --group-provider, or use a file with members.groups")
		}
		for _, g := range nonEmpty(groups) {
			m.Groups = append(m.Groups, src.group(g))
			f.sourceUsed = true
		}
		for _, u := range nonEmpty(users) {
			p, derived, err := resolveUserPrincipal(ctx, c, u, userFlag, src)
			if err != nil {
				return err
			}
			f.sourceUsed = f.sourceUsed || derived
			m.Principals = append(m.Principals, p)
		}
	}
	m.Agents = append(m.Agents, nonEmpty(agents)...)
	m.ClientRegistrations = append(m.ClientRegistrations, nonEmpty(clients)...)
	m.AccessPoints = append(m.AccessPoints, nonEmpty(aps)...)
	m.Projects = append(m.Projects, nonEmpty(projects)...)
	m.Providers = append(m.Providers, nonEmpty(providers)...)
	m.Models = append(m.Models, nonEmpty(models)...)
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
--amount, and --currency for cost), a window and, usually, members. Without
members a budget draws only through its child budgets.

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
  aiplex budgets create ci --unit requests --amount 5000 --window 6h --agent spiffe://example/ci
  aiplex budgets create seat --unit cost --currency USD --amount 10.00 --window rolling --hours 5 --partition per_principal
  aiplex budgets create entra-eng --unit tokens --amount 5000000 --window month --group eng --group-provider entra`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			spec := budgets.Budget{ID: id}
			var fileRevision *uint64
			if file != "" {
				raw, err := spReadSpec(file, cmd.InOrStdin())
				if err != nil {
					return err
				}
				if spec, fileRevision, err = spDecodeBudget(raw, id); err != nil {
					return err
				}
				if fileRevision != nil && *fileRevision > 0 && !f.update {
					return usageError(fmt.Sprintf("the file is the record of budget %q at revision %d, and create only creates", id, *fileRevision),
						"To replace that revision, add --update, or run: aiplex budgets update "+id+" -f <file>",
						"To create it new (for example in another deployment), remove the revision from the file")
				}
			} else {
				if f.unit == "" || f.amount == "" || f.window == "" {
					return usageError("a budget needs --unit, --amount and --window", "Example: aiplex budgets create platform --unit cost --currency USD --amount 250.00 --window month --group platform-eng")
				}
				w, err := parseBudgetWindowWithDuration(f.window, f.timezone, f.hours, f.minutes)
				if err != nil {
					return err
				}
				spec = budgets.Budget{
					ID:                id,
					DisplayName:       f.name,
					Parent:            f.parent,
					Limit:             budgets.Limit{Unit: f.unit, Currency: f.currency, Amount: f.amount},
					Window:            w,
					Partition:         f.partition,
					OverrideGroup:     f.overrideGroup,
					Precedence:        f.precedence,
					OnUnknownCost:     f.onUnknown,
					Thresholds:        f.thresholds,
					IncludeToolCalls:  f.includeToolCalls,
					IncludeAgentCalls: f.includeAgentCalls,
				}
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
				if err := f.addMembers(cmd.Context(), c, &spec.Members, "--user", f.groups, f.users, f.agents, f.clients, f.accessPoints, f.projects, f.providers, f.models); err != nil {
					return err
				}
			}
			if err := f.checkGroupProvider(); err != nil {
				return err
			}
			if !rev.pinned {
				existing, err := c.GetBudget(cmd.Context(), id)
				switch {
				case err == nil:
					if !f.update {
						return newCLIError(exitConflict, fmt.Sprintf("budget %q already exists (revision %d)", id, existing.Revision),
							"Replace its whole specification with the same command and --update (fields you omit are removed)",
							"Or change only some fields: aiplex budgets update "+id+" --amount ...")
					}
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
			if spStructured(cmd, saved) {
				return nil
			}
			// A write at a positive revision replaced the whole specification.
			verb := "Created"
			if rev.value > 0 {
				verb = "Replaced"
			}
			limitText, winText := budgetSummaryLimitAndWindow(spec)
			fmt.Fprintf(cmd.OutOrStdout(), "%s budget %s (revision %d): %s per %s\n", verb, saved.ID, saved.Revision, limitText, winText)
			rev.print(cmd.OutOrStdout())
			if note := f.sourceNote("Group and user members were"); note != "" {
				fmt.Fprintln(cmd.OutOrStdout(), note)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Next: aiplex budgets preview --access-point <id>    aiplex budgets status %s\n", saved.ID)
			return nil
		},
	}
	f.bind(cmd, true)
	cmd.Flags().StringVarP(&file, "file", "f", "", "JSON or YAML specification or budget record, or - for stdin (instead of the flags)")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Revision the budget must be at (pinned, not read for you; a positive one needs --update, 0 requires that it does not exist)")
	return cmd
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
KIND is group, user, agent, client, access-point, project, provider or model.
Groups and user subjects are qualified with the identity provider you are
signed in with; --group-provider <user-provider-id> names another configured
user identity provider for every group= and user= value.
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
  aiplex budgets get platform -o yaml > budget.yaml   # edit, then:
  aiplex budgets update platform -f budget.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var spec budgets.Budget
			var rev spWriteRevision
			if file == "" && cmd.Flags().Changed("expected-revision") {
				return usageError("--expected-revision applies to a whole specification given with -f",
					"Without -f, update changes the fields you name on the revision it reads just before the write")
			}
			if file != "" {
				raw, err := spReadSpec(file, cmd.InOrStdin())
				if err != nil {
					return err
				}
				var fileRevision *uint64
				if spec, fileRevision, err = spDecodeBudget(raw, args[0]); err != nil {
					return err
				}
				if rev, err = spPinRevision(cmd, expected, fileRevision); err != nil {
					return err
				}
				if rev.pinned && rev.value == 0 {
					return usageError("update changes an existing budget, so its expected revision must be positive",
						"To create a budget, run: aiplex budgets create "+args[0]+" -f <file>")
				}
			}
			c := newClient()
			if !rev.pinned {
				cur, err := c.GetBudget(cmd.Context(), args[0])
				if err != nil {
					return fmt.Errorf("read budget: %w", err)
				}
				if file == "" {
					spec = cur.Spec
				}
				rev.read(cur.Revision)
			}
			var err error
			fl := cmd.Flags()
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
			if fl.Changed("on-unknown-cost") {
				spec.OnUnknownCost = f.onUnknown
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
			if fl.Changed("window") || fl.Changed("timezone") || fl.Changed("hours") || fl.Changed("minutes") {
				if len(spec.Windows) > 1 {
					return usageError(fmt.Sprintf("budget %q has %d windows; edit multi-window schedules with -f <spec-file>", spec.ID, len(spec.Windows)))
				}
				targetWin := &spec.Window
				if len(spec.Windows) == 1 {
					targetWin = &spec.Windows[0].Window
				}
				window := f.window
				if window == "" {
					window = targetWin.Unit
					if targetWin.Kind == budgets.WindowTumbling {
						if targetWin.Minutes > 0 {
							window = fmt.Sprintf("%dm", targetWin.Minutes)
						} else {
							window = fmt.Sprintf("%dh", targetWin.Hours)
						}
					} else if targetWin.Kind == budgets.WindowRolling {
						window = "rolling"
					}
				}
				zone := f.timezone
				if zone == "" && targetWin.Kind == budgets.WindowCalendar {
					zone = targetWin.TimeZone
				}
				hours := f.hours
				minutes := f.minutes
				if !fl.Changed("hours") && !fl.Changed("minutes") && targetWin.Kind == budgets.WindowRolling {
					hours = targetWin.Hours
					minutes = targetWin.Minutes
				}
				*targetWin, err = parseBudgetWindowWithDuration(window, zone, hours, minutes)
				if err != nil {
					return err
				}
			}
			if err = budgetApplyMembers(cmd.Context(), c, &f, &spec.Members, adds, removes); err != nil {
				return err
			}
			if err = f.checkGroupProvider(); err != nil {
				return err
			}
			saved, err := c.PutBudget(cmd.Context(), spec, rev.value)
			if err != nil {
				return fmt.Errorf("update budget: %w", err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			// -f sends the file's whole specification; without it only the
			// named fields of the budget just read changed.
			verb := "Updated"
			if file != "" {
				verb = "Replaced"
			}
			limitText, winText := budgetSummaryLimitAndWindow(spec)
			fmt.Fprintf(cmd.OutOrStdout(), "%s budget %s (revision %d): %s per %s\n", verb, saved.ID, saved.Revision, limitText, winText)
			if file != "" {
				rev.print(cmd.OutOrStdout())
			}
			if note := f.sourceNote("Group and user members were"); note != "" {
				fmt.Fprintln(cmd.OutOrStdout(), note)
			}
			return nil
		},
	}
	f.bind(cmd, false)
	cmd.Flags().StringArrayVar(&adds, "add", nil, "Add a member: KIND=VALUE (group, user, agent, client, access-point, project, provider, model), repeatable")
	cmd.Flags().StringArrayVar(&removes, "remove", nil, "Remove a member: KIND=VALUE, repeatable")
	cmd.Flags().StringVarP(&file, "file", "f", "", "Replace the whole specification from a JSON or YAML file or budget record (fields it omits are removed), or - for stdin")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "With -f: revision the budget must be at (pinned, not read for you). Default: the revision of a record file, else the current one, read for you")
	return cmd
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

func budgetApplyMembers(ctx context.Context, c *aiplex.Client, f *budgetSpecFlags, m *budgets.Members, adds, removes []string) error {
	split := func(kv string) (string, string, error) {
		kind, value, ok := strings.Cut(kv, "=")
		if !ok || kind == "" || value == "" {
			return "", "", usageError(fmt.Sprintf("%q is not KIND=VALUE", kv), "KIND is group, user, agent, client, access-point, project, provider or model")
		}
		return kind, value, nil
	}
	var groups, users, agents, clients, aps, projects, providers, models []string
	for _, kv := range adds {
		kind, value, err := split(kv)
		if err != nil {
			return err
		}
		switch kind {
		case "group":
			groups = append(groups, value)
		case "user":
			users = append(users, value)
		case "agent":
			agents = append(agents, value)
		case "client":
			clients = append(clients, value)
		case "access-point":
			aps = append(aps, value)
		case "project":
			projects = append(projects, value)
		case "provider":
			providers = append(providers, value)
		case "model":
			models = append(models, value)
		default:
			return usageError(fmt.Sprintf("unknown member kind %q", kind), "KIND is group, user, agent, client, access-point, project, provider or model")
		}
	}
	if len(removes) > 0 {
		var src memberSource
		for _, kv := range removes {
			kind, value, err := split(kv)
			if err != nil {
				return err
			}
			switch kind {
			case "group", "user":
				if src, err = f.memberSource(ctx, c); err != nil {
					return err
				}
			}
			switch kind {
			case "group":
				m.Groups = removeGroup(m.Groups, src.group(value))
				f.sourceUsed = true
			case "user":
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
			case "model":
				m.Models = removeString(m.Models, value)
			default:
				return usageError(fmt.Sprintf("unknown member kind %q", kind), "KIND is group, user, agent, client, access-point, project, provider or model")
			}
		}
	}
	return f.addMembers(ctx, c, m, "--add user", groups, users, agents, clients, aps, projects, providers, models)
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
			cur, err := c.GetBudget(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("read budget: %w", err)
			}
			if err := confirm(cmd, yes, "Delete budget "+args[0]+"? Its limit stops applying to its members."); err != nil {
				return err
			}
			if err = c.DeleteBudget(cmd.Context(), args[0], cur.Revision); err != nil {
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
	var scopeKey string
	cmd := &cobra.Command{
		Use:   "status <id>",
		Short: "Show spent, reserved and remaining for the current window",
		Long: `Members of a budget see its spent, reserved and remaining amounts. Operators also
see unknown-cost requests, threshold events, each child budget and, with the
admin role, the top spenders by principal from the usage ledger.`,
		Example: "  aiplex budgets status platform\n  aiplex budgets status seat-default --scope-key principal:alice\n  aiplex budgets status platform -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := newClient().BudgetStatusWithScope(cmd.Context(), args[0], scopeKey)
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
	cmd.Flags().StringVar(&scopeKey, "scope-key", "", "Partition scope key (e.g. principal:<id> or actor:<id>; operators only)")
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
		fmt.Fprintf(out, "  Limit:     %s %s\n  Spent:     %s\n  Reserved:  %s (held by requests in flight)\n  Remaining: %s\n", st.Limit, unit, st.Spent, st.Reserved, st.Remaining)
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

func budgetsPreviewCmd() *cobra.Command {
	var (
		groups, agents  []string
		user, client    string
		accessPoint     string
		plane           string
		provider, model string
		draft           string
		groupProvider   string
	)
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
		Example: "  aiplex budgets preview --group platform-eng --access-point ide\n  aiplex budgets preview --user alice@localhost --plane mcplex\n  aiplex budgets preview --group platform-eng --provider openai --model gpt-4o\n  aiplex budgets preview --group platform-eng -f new-budget.yaml",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			req := aiplex.BudgetPreviewRequest{AccessPoint: accessPoint, Plane: plane, Provider: provider, Model: model}
			var members budgets.Members
			var userList []string
			if user != "" {
				userList = []string{user}
			}
			sf := &budgetSpecFlags{groupProvider: groupProvider}
			if err := sf.addMembers(cmd.Context(), c, &members, "--user", groups, userList, nil, nil, nil, nil, nil, nil); err != nil {
				return err
			}
			if err := sf.checkGroupProvider(); err != nil {
				return err
			}
			req.Subject.Groups = members.Groups
			if len(members.Principals) > 0 {
				req.Subject.Principal = members.Principals[0]
			}
			if len(agents) > 0 {
				req.Subject.Agent = agents[0]
			}
			req.Subject.Client = client
			if draft != "" {
				raw, err := spReadSpec(draft, cmd.InOrStdin())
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
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Preview for plane %s", p.Plane)
			if p.AccessPoint != "" {
				fmt.Fprintf(out, ", access point %s", p.AccessPoint)
				if p.Project != "" {
					fmt.Fprintf(out, " (project %s)", p.Project)
				}
			}
			fmt.Fprintln(out)
			if p.Draft != nil {
				if p.Draft.Valid {
					fmt.Fprintln(out, "Draft: valid")
				} else {
					fmt.Fprintf(out, "Draft: INVALID (%s): %s\n", spDash(p.Draft.Field), p.Draft.Error)
				}
			}
			if len(p.Draws) == 0 {
				fmt.Fprintln(out, "\nThis request would draw from no budget.")
			} else {
				fmt.Fprintln(out, "\nWould draw from")
				t := newTable(keyCol("BUDGET"), col("NAME"), col("LIMIT"), col("WINDOW"), col("MATCH"), col("WHY"))
				for _, d := range p.Draws {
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
			for _, s := range p.Skipped {
				fmt.Fprintf(out, "\nSkipped %s: %s\n", s.ID, s.Reason)
			}
			for _, n := range p.Notes {
				fmt.Fprintf(out, "\nNote: %s\n", n)
			}
			if note := sf.sourceNote("The caller's groups and user were"); note != "" {
				fmt.Fprintf(out, "\nNote: %s\n", note)
			}
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&groups, "group", nil, "Caller's group name, repeatable")
	cmd.Flags().StringVar(&user, "user", "", "Caller's user (principal id or name@localhost)")
	cmd.Flags().StringSliceVar(&agents, "agent", nil, "Caller's agent ID")
	cmd.Flags().StringVar(&client, "client", "", "Caller's client registration ID")
	cmd.Flags().StringVar(&accessPoint, "access-point", "", "Access point the request enters through (its project label applies)")
	cmd.Flags().StringVar(&plane, "plane", "", "llmplex (default), mcplex or a2aplex")
	cmd.Flags().StringVar(&provider, "provider", "", "Target provider ID")
	cmd.Flags().StringVar(&model, "model", "", "Target model ID")
	cmd.Flags().StringVarP(&draft, "file", "f", "", "A draft budget (JSON or YAML) to validate and include; not saved")
	cmd.Flags().StringVar(&groupProvider, "group-provider", "", "User identity provider ID the caller's --group and --user belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with")
	return cmd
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
