package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func approvalsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "approvals",
		Aliases: []string{"approval"},
		Short:   "Inspect and decide just-in-time step-up approval requests",
		Long: `Inspect, approve, deny, and revoke tenant-scoped just-in-time (JIT) step-up
elevation requests triggered by rules with effect "require_approval".

Approvals are bound to a canonical resource URI, optional argument digest,
requesting principal, approver group/role eligibility, TTL, and max uses.`,
		Example: `  aiplex approvals list --status pending
  aiplex approvals get elev_0123456789abcdef01234567
  aiplex approvals approve elev_0123456789abcdef01234567 --reason "INC-42"
  aiplex approvals deny elev_0123456789abcdef01234567 --reason "Not authorized"
  aiplex approvals revoke elev_0123456789abcdef01234567 --reason "Task complete"`,
		Annotations: map[string]string{"kind": "elevation-request"},
	}
	cmd.AddCommand(
		approvalsListCmd(),
		approvalsGetCmd(),
		approvalsDecideCmd("approve", "Approve a pending step-up approval request"),
		approvalsDecideCmd("deny", "Deny a pending step-up approval request"),
		approvalsDecideCmd("revoke", "Revoke a pending or approved step-up grant"),
	)
	return cmd
}

func approvalsListCmd() *cobra.Command {
	var (
		status, principalID, plane string
		limit                      int
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List step-up approval requests",
		Example: `  aiplex approvals list
  aiplex approvals list --status pending --plane tool
  aiplex approvals list --principal user:alice -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("limit") && (limit < 1 || limit > 1000) {
				return usageError("--limit must be between 1 and 1000")
			}
			list, err := newClient().ListApprovals(cmd.Context(), &aiplex.ApprovalListOptions{
				Status:      strings.TrimSpace(status),
				PrincipalID: strings.TrimSpace(principalID),
				Plane:       strings.TrimSpace(plane),
				Limit:       limit,
			})
			if err != nil {
				return fmt.Errorf("list approvals: %w", err)
			}
			if list == nil {
				list = []aiplex.ApprovalRequest{}
			}
			if spStructured(cmd, map[string]any{"approvals": list}) {
				return nil
			}
			renderApprovalsTable(cmd.OutOrStdout(), list)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&status, "status", "", "Filter by status: pending, approved, denied, expired, consumed, or revoked")
	fl.StringVar(&principalID, "principal", "", "Filter by requesting principal ID")
	fl.StringVar(&plane, "plane", "", "Filter by plane: model, tool, skill, agent, or memory")
	fl.IntVar(&limit, "limit", 0, "Maximum requests to return (1 to 1000)")
	return cmd
}

func renderApprovalsTable(out io.Writer, list []aiplex.ApprovalRequest) {
	if len(list) == 0 {
		_, _ = fmt.Fprintln(out, "No step-up approval requests match.")
		return
	}
	t := newTable(
		keyCol("ID"),
		col("STATUS"),
		col("PLANE"),
		idCol("PRINCIPAL"),
		idCol("URI"),
		col("USES"),
		col("EXPIRES"),
		wideCol("ACTION"),
		wideCol("DECIDED BY"),
		wideCol("REASON"),
	)
	for _, a := range list {
		uses := fmt.Sprintf("%d/%d", a.UseCount, a.MaxUses)
		t.add(
			a.ID,
			orUnknown(a.Status),
			orUnknown(a.Plane),
			orUnknown(a.PrincipalID),
			spDash(a.CanonicalURI),
			uses,
			runsTime(a.ExpiresAt),
			spDash(a.Action),
			spDash(a.DecidedBy),
			spDash(a.DecisionReason),
		)
	}
	t.render(out)
	_, _ = fmt.Fprintf(out, "\n%d approval request(s)\n", len(list))
}

func approvalsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Inspect one step-up approval request",
		Example: "  aiplex approvals get elev_0123456789abcdef01234567",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			item, err := newClient().GetApproval(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get approval: %w", err)
			}
			if spStructured(cmd, item) {
				return nil
			}
			renderApprovalDetail(cmd.OutOrStdout(), item)
			return nil
		},
	}
}

func approvalsDecideCmd(action, short string) *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:     action + " <id>",
		Short:   short,
		Example: fmt.Sprintf("  aiplex approvals %s elev_0123456789abcdef01234567 --reason %q", action, "reviewed"),
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			var (
				out *aiplex.ApprovalRequest
				err error
			)
			switch action {
			case "approve":
				out, err = c.ApproveRequest(cmd.Context(), args[0], reason)
			case "deny":
				out, err = c.DenyRequest(cmd.Context(), args[0], reason)
			case "revoke":
				out, err = c.RevokeApproval(cmd.Context(), args[0], reason)
			default:
				return usageError("unsupported approval action %q", action)
			}
			if err != nil {
				return fmt.Errorf("%s approval: %w", action, err)
			}
			if spStructured(cmd, out) {
				return nil
			}
			renderApprovalDetail(cmd.OutOrStdout(), out)
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "Operator justification or decision reason")
	return cmd
}

func renderApprovalDetail(out io.Writer, a *aiplex.ApprovalRequest) {
	if a == nil {
		return
	}
	_, _ = fmt.Fprintf(out, "ID:             %s\n", a.ID)
	_, _ = fmt.Fprintf(out, "Status:         %s\n", orUnknown(a.Status))
	_, _ = fmt.Fprintf(out, "Plane:          %s\n", orUnknown(a.Plane))
	_, _ = fmt.Fprintf(out, "Canonical URI:  %s\n", spDash(a.CanonicalURI))
	_, _ = fmt.Fprintf(out, "Principal:      %s\n", orUnknown(a.PrincipalID))
	_, _ = fmt.Fprintf(out, "Actor:          %s\n", spDash(a.ActorID))
	_, _ = fmt.Fprintf(out, "Resource:       %s\n", spDash(a.ResourceID))
	_, _ = fmt.Fprintf(out, "Action:         %s\n", spDash(a.Action))
	_, _ = fmt.Fprintf(out, "Args Digest:    %s\n", spDash(a.ArgsDigest))
	_, _ = fmt.Fprintf(out, "Access Point:   %s\n", spDash(a.AccessPointID))
	_, _ = fmt.Fprintf(out, "Policy / Rule:  %s / %s\n", spDash(a.PolicyID), spDash(a.RuleID))
	if a.Justification != "" {
		_, _ = fmt.Fprintf(out, "Justification:  %s\n", a.Justification)
	}
	_, _ = fmt.Fprintf(out, "Uses:           %d / %d\n", a.UseCount, a.MaxUses)
	_, _ = fmt.Fprintf(out, "Grant TTL:      %ds\n", a.GrantTTLSeconds)
	_, _ = fmt.Fprintf(out, "Expires At:     %s\n", runsTime(a.ExpiresAt))
	if a.GrantExpiresAt != nil {
		_, _ = fmt.Fprintf(out, "Grant Expires:  %s\n", runsTime(*a.GrantExpiresAt))
	}
	if a.DecidedBy != "" {
		_, _ = fmt.Fprintf(out, "Decided By:     %s\n", a.DecidedBy)
	}
	if a.DecidedAt != nil {
		_, _ = fmt.Fprintf(out, "Decided At:     %s\n", runsTime(*a.DecidedAt))
	}
	if a.DecisionReason != "" {
		_, _ = fmt.Fprintf(out, "Decision Note:  %s\n", a.DecisionReason)
	}
}
