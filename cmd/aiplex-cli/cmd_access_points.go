package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/harness"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// spUnknown marks a value the platform does not know. It is never shown as 0.
const spUnknown = "unknown"

func spTable(out io.Writer, headers []string, rows [][]string) {
	tableFrom(headers, rows).render(out)
}

func spDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

func spJoin(values []string) string { return spDash(strings.Join(values, ",")) }

func spStrictDecode(raw []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if dec.More() {
		return fmt.Errorf("unexpected trailing content")
	}
	return nil
}

func accessPointsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "access-points",
		Aliases: []string{"access-point", "ap"},
		Short:   "Access points: one URL that enforces identity, access, QoS and quota",
		Long: `An access point is one stable URL (/ap/<id>/...) in front of models, tools and
skills. It decides which kinds of callers (agents, users, clients) may use it,
and carries a QoS class that is rendered into quota controls.

  aiplex access-points create ide --model gpt-4o-mini=openai --tool search --allow-groups eng
  aiplex access-points apply -f ide.yaml
  aiplex access-points quota-plan ide
  aiplex connect ide --client claude-code`,
		Example:     "  aiplex access-points list\n  aiplex access-points create team --model mock-gpt=local-models --tool local-tools",
		Annotations: map[string]string{"kind": "access point"},
	}
	cmd.AddCommand(spAPListCmd(), spAPGetCmd(), spAPCreateCmd(), spAPApplyCmd(), spAPDeleteCmd(), spAPQuotaPlanCmd(), spAPSimulateCmd(), spAPRoutingCmd(), spAPPurgeCacheCmd())
	registerLister("access-points", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		// Caller views carry the ID for every role.
		list, err := c.ListVisibleAccessPoints(ctx)
		ids := make([]string, 0, len(list))
		for _, r := range list {
			ids = append(ids, r.ID)
		}
		return ids, err
	})
	return cmd
}

func spAPQoS(ap aiplex.AccessPoint) string {
	if ap.QoS == nil {
		return "-"
	}
	return ap.QoS.Class
}

func spAPListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List access points (administrators see all; others see the ones that admit them)",
		Example: "  aiplex access-points list\n  aiplex access-points list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			list, err := c.ListAccessPoints(cmd.Context())
			var callerViews *aiplex.InputError
			if errors.As(err, &callerViews) {
				// Without an operator role the API answers with the access
				// points that admit the caller, without their configuration.
				// ListAccessPoints takes no input, so this is its only refusal.
				return spAPListCallerViews(cmd, c)
			}
			if err != nil {
				return fmt.Errorf("list access points: %w", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No access points are visible to you. An administrator creates one with: aiplex access-points create <id> --model <name=surface> --tool <connection>")
				return nil
			}
			rows := make([][]string, 0, len(list))
			for _, r := range list {
				s := r.Spec
				rows = append(rows, []string{r.ID, spDash(s.DisplayName), spJoin(s.CallerKinds), strconv.Itoa(len(s.Models)), strconv.Itoa(len(s.Tools)), strconv.Itoa(len(s.Skills)), spAPQoS(s), strconv.FormatUint(r.Revision, 10)})
			}
			spTable(cmd.OutOrStdout(), []string{"ID", "NAME", "CALLERS", "MODELS", "TOOLS", "SKILLS", "QOS", "REV"}, rows)
			return nil
		},
	}
}

// spAPListCallerViews lists the access points that admit a caller without an
// operator role: ID, name and URL, with no configuration or revision. JSON and
// YAML output carry the caller views themselves, never empty records.
func spAPListCallerViews(cmd *cobra.Command, c *aiplex.Client) error {
	views, err := c.ListVisibleAccessPoints(cmd.Context())
	if err != nil {
		return fmt.Errorf("list access points: %w", err)
	}
	if spStructured(cmd, views) {
		return nil
	}
	out := cmd.OutOrStdout()
	if len(views) == 0 {
		fmt.Fprintln(out, "No access point admits you. Ask an administrator to add you to one.")
		return nil
	}
	base := resolveAPIURL()
	t := newTable(keyCol("ID"), col("NAME"), col("URL"))
	for _, v := range views {
		t.add(v.ID, spDash(v.DisplayName), base+"/ap/"+v.ID)
	}
	t.render(out)
	fmt.Fprintln(out, "\nThese are the access points that admit you. Client configuration: aiplex connect <id>")
	return nil
}

func spAPGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one access point",
		Example: "  aiplex access-points get local\n  aiplex access-points get local -o yaml > ap.yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := newClient().GetAccessPoint(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get access point: %w", err)
			}
			if spStructured(cmd, r) {
				return nil
			}
			out, s := cmd.OutOrStdout(), r.Spec
			fmt.Fprintf(out, "Access point %s (revision %d)\n", r.ID, r.Revision)
			if s.DisplayName != "" {
				fmt.Fprintf(out, "  Name:      %s\n", s.DisplayName)
			}
			fmt.Fprintf(out, "  Callers:   %s\n", spJoin(s.CallerKinds))
			sub := s.Subjects
			if len(sub.Principals)+len(sub.Agents)+len(sub.Groups)+len(sub.ClientRegistrations) == 0 {
				fmt.Fprintln(out, "  Subjects:  every caller of an allowed kind")
			} else {
				fmt.Fprintf(out, "  Subjects:  %d principals, %d agents, %d groups, %d client registrations\n", len(sub.Principals), len(sub.Agents), len(sub.Groups), len(sub.ClientRegistrations))
			}
			for _, m := range s.Models {
				if len(m.Backends) == 0 {
					fmt.Fprintf(out, "  Model:     %s -> %s on %s\n", m.Name, m.NativeModel, m.SurfaceRef)
				} else {
					strategy := "priority"
					if m.Routing != nil && m.Routing.Strategy != "" {
						strategy = m.Routing.Strategy
					}
					fmt.Fprintf(out, "  Model:     %s (%s)\n", m.Name, strategy)
					for i, b := range m.Backends {
						fmt.Fprintf(out, "    %d. %s on %s (weight %d, priority %d)\n", i+1, b.NativeModel, b.SurfaceRef, b.EffectiveWeight(), b.Priority)
					}
				}
				if m.Cache != nil {
					scope := m.Cache.Scope
					if scope == "" {
						scope = "principal"
					}
					fmt.Fprintf(out, "    cache: ttl %s, scope %s\n", m.Cache.TTL, scope)
				}
			}
			for _, t := range s.Tools {
				expose := "all permitted tools"
				if len(t.Expose) > 0 {
					expose = strings.Join(t.Expose, ",")
				}
				fmt.Fprintf(out, "  Tools:     %s (%s)\n", t.ConnectionRef, expose)
			}
			for _, k := range s.Skills {
				fmt.Fprintf(out, "  Skills:    %s\n", k.InstanceRef)
			}
			if s.QoS != nil {
				fmt.Fprintf(out, "  QoS:       class %s weight %d\n", s.QoS.Class, s.QoS.Weight)
			}
			fmt.Fprintf(out, "Next: aiplex connect %s    aiplex who --kind user\n", r.ID)
			return nil
		},
	}
}

func spAPApplyCmd() *cobra.Command {
	var file string
	var expected uint64
	cmd := &cobra.Command{
		Use:   "apply -f <file>",
		Short: "Create or replace an access point from a JSON or YAML file",
		Long: `Create the access point named by the file's id, or replace its whole
specification when it already exists. Fields the file omits are removed. The
output says Created or Replaced, and which revision the write expected.

The file may be the bare specification or the record printed by
'access-points get -o yaml'. A record's revision is pinned: the write succeeds
only while the access point is still at that revision, so changes made since
the record was read are refused (exit 5) rather than overwritten. A bare
specification has no revision, so the current one is read just before the
write, and a change made between that read and the write is refused.
--expected-revision pins a revision explicitly (0 requires that the access
point does not exist); with a record it must match the record's revision.
Use '-f -' to read stdin.`,
		Example: "  aiplex access-points apply -f ide.yaml\n  aiplex access-points get local -o yaml > ap.yaml   # edit, then:\n  aiplex access-points apply -f ap.yaml\n  aiplex access-points apply -f ide.yaml --expected-revision 3",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := spReadSpec(file, cmd.InOrStdin())
			if err != nil {
				return err
			}
			spec, fileRevision, err := spDecodeAccessPoint(raw)
			if err != nil {
				return fmt.Errorf("invalid access point: %w", err)
			}
			rev, err := spPinRevision(cmd, expected, fileRevision)
			if err != nil {
				return err
			}
			c := newClient()
			if !rev.pinned {
				existing, err := c.GetAccessPoint(cmd.Context(), spec.ID)
				switch {
				case err == nil:
					rev.read(existing.Revision)
				case spIsNotFound(err):
				default:
					return fmt.Errorf("read access point: %w", err)
				}
			}
			saved, err := c.PutAccessPoint(cmd.Context(), spec, rev.value)
			if err != nil {
				return spWriteError(cmd, "apply access point", spec.ID, err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			verb := "Created"
			if rev.value > 0 {
				verb = "Replaced"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s access point %s (revision %d)\n", verb, saved.ID, saved.Revision)
			rev.print(cmd.OutOrStdout())
			if saved.Spec.QoS != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "Next: aiplex access-points quota-plan %s\n", saved.ID)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "JSON or YAML file, or - for stdin")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Revision the access point must be at (pinned; 0 requires that it does not exist). Default: the revision of a record file, else the current one, read for you")
	return cmd
}

// spWriteError explains a refused write of the resource id. A revision
// conflict is explained here, with id, so the hint names the command that
// shows the current version even when the id came from a file; anything else
// is explained when it is reported.
func spWriteError(cmd *cobra.Command, action, id string, err error) error {
	wrapped := fmt.Errorf("%s: %w", action, err)
	if aiplex.IsRevisionConflict(err) {
		return explain(cmd, []string{id}, wrapped)
	}
	return wrapped
}

func spStrictDecodeAccessPointSpec(raw []byte) (aiplex.AccessPoint, error) {
	type strictAccessPoint aiplex.AccessPoint
	var strict strictAccessPoint
	if err := spStrictDecode(raw, &strict); err != nil {
		return aiplex.AccessPoint{}, err
	}
	var spec aiplex.AccessPoint
	if err := json.Unmarshal(raw, &spec); err != nil {
		return aiplex.AccessPoint{}, err
	}
	return spec, nil
}

// spDecodeAccessPoint accepts a bare specification or a record with "spec",
// and returns the record's revision when it has one.
func spDecodeAccessPoint(raw []byte) (aiplex.AccessPoint, *uint64, error) {
	file, err := spSplitRecord(raw)
	if err != nil {
		return aiplex.AccessPoint{}, nil, err
	}
	spec, err := spStrictDecodeAccessPointSpec(file.spec)
	if err != nil {
		return aiplex.AccessPoint{}, nil, err
	}
	if file.record && spec.ID != file.id {
		return aiplex.AccessPoint{}, nil, fmt.Errorf("record id %q differs from spec id %q", file.id, spec.ID)
	}
	if spec.ID == "" {
		return spec, nil, fmt.Errorf("id is required")
	}
	return spec, file.revision, nil
}

func spIsNotFound(err error) bool {
	var apiErr *aiplex.Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == 404
}

func spExplain(action string, err error) error {
	var apiErr *aiplex.Error
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Code == "REVISION_CONFLICT", apiErr.Code == "REVISION_REQUIRED", apiErr.Code == "ALREADY_EXISTS",
			apiErr.StatusCode == 412, apiErr.StatusCode == 428:
			return fmt.Errorf("%s: %w\n  The resource changed or already exists; re-run to pick up the latest revision.", action, err)
		}
	}
	return fmt.Errorf("%s: %w", action, err)
}

func spAPDeleteCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete an access point",
		Example: "  aiplex access-points delete team --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			current, err := c.GetAccessPoint(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("read access point: %w", err)
			}
			if err := confirm(cmd, yes, "Delete access point "+args[0]+"? Clients using /ap/"+args[0]+" stop working."); err != nil {
				return err
			}
			if err = c.DeleteAccessPoint(cmd.Context(), args[0], current.Revision); err != nil {
				return spExplain("delete access point", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted access point %s\n", args[0])
			return nil
		},
	}
	addYesFlag(cmd, &yes)
	return cmd
}

func spAPQuotaPlanCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "quota-plan <id>",
		Short:   "Render the access point's QoS block as quota controls for review",
		Long:    "Shows the quota controls and scheduler flow that the access point's qos block would add. Nothing is applied.",
		Example: "  aiplex access-points quota-plan ide",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			plan, err := newClient().PlanAccessPointQuota(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("quota plan: %w", err)
			}
			if spStructured(cmd, plan) {
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Quota plan for access point %s (not applied)\n", plan.AccessPointID)
			state := "valid"
			if !plan.Validation.Valid {
				state = "INVALID: " + plan.Validation.Error
			}
			fmt.Fprintf(out, "  Validation: %s (%s)\n", state, plan.Validation.Validator)
			for _, r := range plan.Fragment.Rates {
				fmt.Fprintf(out, "  Rate:        %s meter=%s %d per %s burst %d\n", r.ID, r.MeterID, r.Rate, r.Interval, r.Burst)
			}
			for _, r := range plan.Fragment.Concurrency {
				fmt.Fprintf(out, "  Concurrency: %s limit %d\n", r.ID, r.Limit)
			}
			for _, b := range plan.Fragment.BudgetRefs {
				fmt.Fprintf(out, "  Budget:      %s (existing, unchanged)\n", b.ID)
			}
			if plan.Scheduler != nil {
				fmt.Fprintf(out, "  Scheduler:   class %s flow %s weight %d (%d routes)\n", plan.Scheduler.Class, plan.Scheduler.FlowID, plan.Scheduler.Weight, len(plan.Scheduler.Routes))
			}
			for _, w := range plan.Warnings {
				fmt.Fprintf(out, "  Warning: %s\n", w)
			}
			return nil
		},
	}
}

// ---- connect --------------------------------------------------------------

func connectCmd() *cobra.Command {
	var (
		client        string
		group         string
		groupProvider string
		wf            connectWriteFlags
	)
	cmd := &cobra.Command{
		Use:   "connect [access-point]",
		Short: "Discover clients, preview configuration, apply it or check for changes",
		Long: `Run without arguments to find clients on PATH and existing settings files.
With an API selected, discovery lists up to 20 visible access points.

Preview changes with --dry-run, apply with --write, then compare the files
with --check. Each action can infer a single detected client and a single
visible access point. Unattended writes (--yes) require both IDs.

Add --all to plan, write or check every client detected on this machine for
one access point. It is not atomic across clients; with --all, --yes requires
the access point ID.

Check exits 5 if the files differ or cannot prove the configuration. Add
--request-id to check that a specific managed model request succeeded for
your principal through that access point. This reads the ledger and never
sends a model request. JSON and YAML previews and checks omit file contents.

AIPlex merges settings after confirmation and backs up the originals under
~/.aiplex/connect-backups. It refuses invalid JSON or TOML files. Use --undo
to restore the most recent backup. Files reference $AIPLEX_TOKEN or a stored
context via --token-helper. Complete any printed shell steps before use.

Claude Code, Codex and Gemini CLI support user settings. Branchyard uses
./branchyard.toml by default, or --scope user or --file PATH. Antigravity
support covers the MCP server list only. Model settings stay print-only.

For snippets, give an access point without an action. The default profile is
generic. Operators can use --group to preview a verified group's models.`,
		Example: `  aiplex connect
  aiplex connect --dry-run
  aiplex connect local --client codex --write
  aiplex connect local --all --dry-run
  aiplex connect local --all --check
  aiplex connect local --client codex --check -o json
  aiplex connect local --client codex --check --request-id req-0123456789abcdef
  aiplex connect --undo --client codex
  aiplex connect ide --client claude-code --group interns
  aiplex connect local --client gemini-cli --dry-run --with-telemetry aiplex
  aiplex connect ide --client branchyard --dry-run --scope user
  aiplex connect ide -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if groupProvider != "" && group == "" {
				return usageError("--group-provider applies to --group", "Pass --group <name> or omit --group-provider")
			}
			if wf.scope != "project" && wf.scope != "user" {
				return usageError("--scope must be project or user")
			}
			if cmd.Flags().Changed("request-id") && !wf.check {
				return usageError("--request-id requires --check")
			}
			if wf.check && (wf.write || wf.dryRun || wf.undo || wf.yes) {
				return usageError("--check cannot be combined with --write, --dry-run, --yes or --undo")
			}
			if wf.all {
				return runConnectAll(cmd, args, group, &wf)
			}
			if wf.undo {
				if group != "" {
					return usageError("--group cannot be combined with --undo")
				}
				if len(args) > 0 {
					return usageError("--undo does not take an access point ID", "Run: aiplex connect --undo [--client <client>]")
				}
				return runConnectUndo(cmd, client, &wf)
			}
			if wf.write || wf.dryRun || wf.check {
				if group != "" {
					return usageError("--group cannot be combined with --write, --dry-run or --check", "Run without these flags to preview the connect configuration for a group, or use: aiplex policies project")
				}
				ap := ""
				if len(args) == 1 {
					ap = args[0]
					if ap == "" {
						return usageError("access point ID cannot be empty")
					}
				}
				return runConnectWrite(cmd, ap, client, &wf)
			}
			if err := wf.rejectWriteOnly(cmd); err != nil {
				return err
			}
			if len(args) == 0 {
				if group != "" || cmd.Flags().Changed("client") {
					return usageError("choose an access point for client snippets and group previews", "Run aiplex connect to discover available choices, or add --dry-run for a client file preview.")
				}
				return discoverConnect(cmd, wf.discoveryScope(cmd))
			}
			if cmd.Flags().Changed("scope") {
				return usageError("--scope requires discovery, --write, --dry-run or --check")
			}
			apiClient, _, err := connectAPI(false, true)
			if err != nil {
				return err
			}
			var (
				c            *aiplex.AccessPointConnect
				ms           memberSource
				hasGroupNote bool
			)
			if group != "" {
				ms, err = resolveMemberSource(cmd.Context(), apiClient, groupProvider, "--group")
				if err != nil {
					return err
				}
				hasGroupNote = true
				ref := ms.group(group)
				c, err = apiClient.ConnectAccessPointForGroup(cmd.Context(), args[0], client, ref.Source, ref.ID)
			} else {
				c, err = apiClient.ConnectAccessPoint(cmd.Context(), args[0], client)
			}
			if err != nil {
				return fmt.Errorf("connect: %w", err)
			}
			c.Client = client
			if client == "branchyard" {
				plan, err := harness.BranchyardFragment(c, harness.Options{})
				if err != nil {
					return newCLIError(exitError, "connect: "+err.Error())
				}
				if machineOutput() {
					c.Snippets = []aiplex.ConnectSnippet{{Title: "Branchyard: branchyard.toml", Language: "toml", Content: plan.Print}}
					c.Notes = append([]string(nil), plan.Notes...)
					spStructured(cmd, c)
					return nil
				}
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "Add these tables to branchyard.toml:\n\n%s\n", plan.Print)
				for _, n := range plan.Notes {
					fmt.Fprintf(out, "Note: %s\n", n)
				}
				if hasGroupNote {
					fmt.Fprintln(out, ms.note("Groups"))
				}
				fmt.Fprintln(out, "\nStill to do by hand:")
				for _, r := range plan.Remaining {
					fmt.Fprintf(out, "  - %s\n", r)
				}
				if hint := connectWriteHint(args[0], client); hint != "" {
					fmt.Fprintln(out, "\n"+hint)
				}
				return nil
			}
			if spStructured(cmd, c) {
				return nil
			}
			spRenderConnect(cmd.OutOrStdout(), c)
			if hasGroupNote {
				fmt.Fprintln(cmd.OutOrStdout(), "\n"+ms.note("Groups"))
			}
			if hint := connectWriteHint(args[0], client); hint != "" {
				fmt.Fprintln(cmd.OutOrStdout(), "\n"+hint)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&client, "client", "generic", "Client profile ID, gemini-cli, branchyard, or generic")
	cmd.Flags().StringVar(&group, "group", "", "Preview effective models and snippets for one verified group (operator preview; cannot combine with --write)")
	cmd.Flags().StringVar(&groupProvider, "group-provider", "", groupProviderHelp)
	wf.bind(cmd)
	return cmd
}

// joinLinkFor is the link that connects other people's Claude Code and Codex to
// the access point, or "" if it serves neither. The addresses in the answer
// start with the public URL of the deployment.
func joinLinkFor(c *aiplex.AccessPointConnect) string {
	for _, family := range []string{"anthropic", "openai"} {
		if i := strings.LastIndex(c.BaseURLs[family], "/ap/"+c.AccessPointID); i > 0 {
			return c.BaseURLs[family][:i] + "/join/" + c.AccessPointID
		}
	}
	return ""
}

func spRenderConnect(out io.Writer, c *aiplex.AccessPointConnect) {
	fmt.Fprintf(out, "Connect to access point %s as %s\n\n", c.AccessPointID, c.Client)
	if link := joinLinkFor(c); link != "" {
		_, _ = fmt.Fprintf(out, "To connect other people, send them this link. It holds no secret: each signs in as themselves.\n  %s\n\n", link)
	}
	rows := [][]string{}
	for _, family := range []string{"openai", "anthropic", "genai", "businessaicode"} {
		if u, ok := c.BaseURLs[family]; ok {
			rows = append(rows, []string{family + " base URL", u})
		}
	}
	// Endpoints that do not fit a single base URL: Bedrock paths, embeddings,
	// moderations, images, audio and WebSocket sessions.
	for _, e := range c.Endpoints {
		label := e.Label
		if label == "" {
			label = e.Protocol
		}
		cell := e.URL
		if len(e.Query) > 0 {
			cell += " (requires ?" + strings.Join(e.Query, "&?") + "=…)"
		}
		rows = append(rows, []string{fmt.Sprintf("%s [%s, %s]", label, e.Protocol, e.Transport), cell})
	}
	if c.MCPURL != "" {
		rows = append(rows, []string{"MCP URL", c.MCPURL}, []string{"MCP catalog", c.MCPCatalogURL})
	}
	if c.SkillsURL != "" {
		rows = append(rows, []string{"Skills", c.SkillsURL})
	}
	if len(rows) == 0 {
		fmt.Fprintln(out, "This access point offers no model, tool or skill endpoint to connect to.")
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\n", r[0], r[1])
	}
	_ = w.Flush()
	fmt.Fprintf(out, "\nAuthentication (%s, token from $%s)\n", c.Auth.Scheme, c.Auth.TokenEnv)
	for i, s := range c.Auth.Steps {
		fmt.Fprintf(out, "  %d. %s\n", i+1, s)
	}
	for _, s := range c.Snippets {
		fmt.Fprintf(out, "\n%s [%s]\n", s.Title, s.Language)
		for _, line := range strings.Split(strings.TrimRight(s.Content, "\n"), "\n") {
			fmt.Fprintf(out, "    %s\n", line)
		}
	}
	if len(c.Notes) > 0 {
		fmt.Fprintln(out, "\nNotes")
		for _, n := range c.Notes {
			fmt.Fprintf(out, "  - %s\n", n)
		}
	}
}

// spCostCell renders cost totals; "unknown" when nothing priced the usage.
func spCostCell(u *aiplex.OverviewUsage) string {
	if u == nil {
		return spUnknown
	}
	parts := make([]string, 0, len(u.Cost)+1)
	for _, c := range u.Cost {
		parts = append(parts, aiplex.FormatCostTotal(usageledger.CostTotal{Currency: c.Currency, Basis: c.Basis, Amount: c.Amount, Scale: c.Scale}))
	}
	if u.UnknownCostRecords > 0 {
		if len(parts) == 0 {
			return spUnknown
		}
		parts = append(parts, fmt.Sprintf("+%d unknown", u.UnknownCostRecords))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, "; ")
}

// spTokensCell renders one token counter: unknown when never reported, and
// annotated when only some records reported it.
func spTokensCell(u *aiplex.OverviewUsage, name string) string {
	if u == nil {
		return spUnknown
	}
	sum, reported := u.Tokens[name]
	missing := u.TokensUnknown[name]
	switch {
	case !reported && missing == 0 && u.Records == 0:
		return "-"
	case !reported:
		return spUnknown
	case missing > 0:
		return fmt.Sprintf("%d (+%d unknown)", sum, missing)
	}
	return strconv.FormatInt(sum, 10)
}
