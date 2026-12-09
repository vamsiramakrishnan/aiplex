package main

import (
	"context"
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func skillsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skills",
		Short: "SkillsPlex — create, share, pull and govern skills, servers and invocations",
	}
	cmd.AddCommand(skillsServersCmd(), skillsInvokeCmd(), skillsInvocationsCmd())
	addSharedSkillSubcommands(cmd)
	return cmd
}

func skillsServersCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "servers",
		Short: "List running SkillsPlex servers",
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			servers, err := c.ListSkillServers(context.Background())
			if err != nil {
				return fmt.Errorf("list skill servers: %w", err)
			}

			if output == "json" {
				printJSON(servers)
				return nil
			}

			headers := []string{"INSTANCE", "NAME", "BUNDLE", "SKILLS", "STATUS"}
			var rows [][]string
			for _, s := range servers {
				skillCount := fmt.Sprintf("%d", len(s.Skills))
				rows = append(rows, []string{s.InstanceID, s.Name, s.SkillBundle, skillCount, s.Status})
			}
			printTable(headers, rows)
			fmt.Printf("\n%d skill server(s)\n", len(servers))
			if len(servers) == 0 {
				emptyInstancesHint(cmd.ErrOrStderr())
			}
			return nil
		},
	}
}

// skillInvocationStatuses are the statuses POST /api/v1/skills/invocations
// accepts. Anything else is refused with 400 INVALID_STATUS.
var skillInvocationStatuses = []string{"success", "failed"}

// skillStatusFlag holds --status and refuses, while the flags are parsed and
// so before any request, a value the API would not accept. An explicit empty
// value is refused too: omit --status when the outcome is unknown.
type skillStatusFlag struct{ value string }

func (f *skillStatusFlag) String() string { return f.value }
func (f *skillStatusFlag) Type() string   { return "string" }
func (f *skillStatusFlag) Set(s string) error {
	if !slices.Contains(skillInvocationStatuses, s) {
		return fmt.Errorf("must be success or failed")
	}
	f.value = s
	return nil
}

// skillInvocationCaveat says what a record is. It follows every human-readable
// record printed by record-invocation.
const skillInvocationCaveat = "This records reported history: it does not run the skill or prove that it ran, succeeded or was authorized."

func skillsInvokeCmd() *cobra.Command {
	var (
		agentID    string
		instanceID string
		skill      string
		userID     string
		traceID    string
		errText    string
		status     skillStatusFlag
	)

	cmd := &cobra.Command{
		Use:   "record-invocation",
		Short: "Record a reported skill invocation; does not run the skill",
		Long: `Records one reported skill invocation in SkillsPlex history. Recording does
not run the skill, and a record does not prove that the skill ran, succeeded or
was authorized: it holds what the reporter said.

--status is the reported outcome, success or failed. Without it no status is
sent, and the API records the invocation as unknown; the command notes this on
stderr. For a failed record whose --error contains "missing scope:", the API
also records, best effort, a policy denial with reason reported_scope_missing.`,
		Example: `  aiplex skills record-invocation --agent tutor-agent --instance skills-abc --skill summarize --status success
  aiplex skills record-invocation --agent tutor-agent --instance skills-abc --skill summarize --status failed --error 'upstream timeout'`,
		RunE: func(cmd *cobra.Command, args []string) error {
			statusGiven := cmd.Flags().Changed("status")
			c := newClient()
			inv, err := c.RecordSkillInvocation(cmd.Context(), &aiplex.RecordSkillInvocationRequest{
				AgentID:    agentID,
				InstanceID: instanceID,
				SkillName:  skill,
				UserID:     userID,
				TraceID:    traceID,
				Status:     status.value,
				Error:      errText,
			})
			if err != nil {
				return fmt.Errorf("record invocation: %w", err)
			}
			if !statusGiven {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Note: --status was not given, so no status was sent; the API records an invocation without a status as unknown (this record: %s). Pass --status success or --status failed to record the reported outcome.\n", unknownIfEmpty(inv.Status))
			}

			if spStructured(cmd, inv) {
				return nil
			}

			reported := "(as reported)"
			if !statusGiven {
				reported = "(set by the API: no status was sent)"
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Recorded reported skill invocation %s\n", inv.ID)
			fmt.Fprintf(out, "  Status:   %s %s\n", unknownIfEmpty(inv.Status), reported)
			fmt.Fprintf(out, "  Agent:    %s\n", inv.AgentID)
			fmt.Fprintf(out, "  Skill:    %s\n", inv.SkillName)
			fmt.Fprintf(out, "  Instance: %s\n", spDash(inv.InstanceID))
			if inv.Error != "" {
				fmt.Fprintf(out, "  Error:    %s\n", inv.Error)
			}
			fmt.Fprintf(out, "  Trace:    %s\n", spDash(inv.TraceID))
			fmt.Fprintln(out, skillInvocationCaveat)
			return nil
		},
	}

	cmd.Flags().StringVar(&agentID, "agent", "", "Agent ID (required)")
	cmd.Flags().StringVar(&instanceID, "instance", "", "Skill server instance ID (required)")
	cmd.Flags().StringVarP(&skill, "skill", "s", "", "Skill name (required)")
	cmd.Flags().StringVarP(&userID, "user", "u", "", "User ID")
	cmd.Flags().StringVar(&traceID, "trace", "", "W3C trace id (optional)")
	cmd.Flags().Var(&status, "status", "Reported outcome: success or failed (without it the API records unknown)")
	cmd.Flags().StringVar(&errText, "error", "", "Reported error text, for --status failed")
	cmd.MarkFlagRequired("agent")
	cmd.MarkFlagRequired("instance")
	cmd.MarkFlagRequired("skill")
	_ = cmd.RegisterFlagCompletionFunc("status", cobra.FixedCompletions(skillInvocationStatuses, cobra.ShellCompDirectiveNoFileComp))

	return cmd
}

func skillsInvocationsCmd() *cobra.Command {
	var (
		agentID string
		skill   string
		limit   int
	)
	cmd := &cobra.Command{
		Use:     "invocations",
		Short:   "List recent skill invocations",
		Long:    "List recent skill invocations. --limit caps how many are returned (1 to 1000, default 100).",
		Example: "  aiplex skills invocations\n  aiplex skills invocations --agent tutor-agent --limit 20\n  aiplex skills invocations -o json",
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit < 1 || limit > 1000 {
				return usageError("--limit must be between 1 and 1000")
			}
			c := newClient()
			invs, err := c.ListSkillInvocations(cmd.Context(), agentID, skill, aiplex.ListSkillInvocationsOpts{Limit: limit})
			if err != nil {
				return fmt.Errorf("list invocations: %w", err)
			}
			if invs == nil {
				invs = []aiplex.SkillInvocation{}
			}

			if spStructured(cmd, invs) {
				return nil
			}

			headers := []string{"ID", "AGENT", "SKILL", "STATUS", "DURATION", "TRACE"}
			var rows [][]string
			for _, inv := range invs {
				dur := "-"
				if inv.DurationMs > 0 {
					dur = fmt.Sprintf("%dms", inv.DurationMs)
				}
				trace := inv.TraceID
				if len(trace) > 8 {
					trace = trace[:8]
				}
				rows = append(rows, []string{inv.ID, inv.AgentID, inv.SkillName, unknownIfEmpty(inv.Status), dur, trace})
			}
			spTable(cmd.OutOrStdout(), headers, rows)
			fmt.Fprintf(cmd.OutOrStdout(), "\n%d invocation(s)\n", len(invs))
			return nil
		},
	}
	cmd.Flags().StringVar(&agentID, "agent", "", "Filter by agent ID")
	cmd.Flags().StringVarP(&skill, "skill", "s", "", "Filter by skill name")
	cmd.Flags().IntVar(&limit, "limit", 100, "Most invocations to return (1 to 1000)")
	return cmd
}

// emptyInstancesHint explains, for a local development API only, why a list of
// deployed instances is empty. It goes to stderr and is not printed for -o json.
func emptyInstancesHint(w io.Writer) {
	if isLoopbackURL(resolveAPIURL()) {
		fmt.Fprintln(w, "Deployed skill servers and A2A agent instances need a cluster; aiplex dev has none, so these lists stay empty. To try agents locally use: aiplex a2a connections list. See docs/local-development.md, \"Skills and deployed instances\".")
	}
}
