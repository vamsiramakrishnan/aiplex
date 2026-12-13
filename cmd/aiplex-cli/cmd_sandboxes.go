package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Match the API's top-level field checks before re-encoding. Otherwise a
// null storage cap or parent generation silently disappears via omitempty.
func readSandboxManifest(path string, in io.Reader, dst any) error {
	raw, err := spReadSpec(path, in)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for key, value := range fields {
		if strings.Trim(key, "abcdefghijklmnopqrstuvwxyz_") != "" || string(value) == "null" {
			return fmt.Errorf("use lowercase sandbox fields and omit unknown values")
		}
	}
	if err := spStrictDecode(raw, dst); err != nil {
		return err
	}
	if req, ok := dst.(*aiplex.SandboxRequest); ok && fields["parent_generation"] != nil && (req.ParentGeneration == 0 || req.ParentID == "") {
		return fmt.Errorf("parent_generation requires a positive generation and parent_id")
	}
	return nil
}

func sandboxesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "sandboxes", Aliases: []string{"sandbox"}, Short: shortDescriptions["sandboxes"],
		Long: `Manage compute reservations for the current tenant. The scheduler starts
and stops runtimes. AIPlex holds capacity until it has evidence that a
runtime stopped or never started. An expired deadline alone releases nothing.

Use list for outstanding reservations and get for one allocation, including
its final usage receipt. Use -o json to inspect all fields.`,
		Example: `  aiplex sandboxes policy get
  aiplex sandboxes admit -f request.json
  aiplex sandboxes list -o wide
  aiplex sandboxes get lease-id -o json`,
	}
	policy := &cobra.Command{Use: "policy", Short: "Inspect or apply tenant compute limits", Example: "  aiplex sandboxes policy get"}
	policy.AddCommand(&cobra.Command{
		Use: "get", Short: "Read the current capacity limits and revision",
		Example: "  aiplex sandboxes policy get -o json",
		Args:    cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := newClient().GetSandboxPolicy(cmd.Context())
			if err != nil {
				return fmt.Errorf("get sandbox policy: %w", err)
			}
			printSandboxPolicy(cmd, p)
			return nil
		},
	}, sandboxPolicyApplyCmd())
	cmd.AddCommand(policy, sandboxAdmitCmd(), sandboxListCmd(), sandboxGetCmd(), sandboxReconcileCmd())
	return cmd
}

func printSandboxPolicy(cmd *cobra.Command, p *aiplex.SandboxPolicy) {
	if spStructured(cmd, p) {
		return
	}
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "Sandbox policy (revision %d)\n", p.Revision)
	_, _ = fmt.Fprintf(out, "Concurrent slots:   %d\n", p.MaxConcurrent)
	if p.MaxPerActor > 0 {
		_, _ = fmt.Fprintf(out, "Slots per actor:    %d\n", p.MaxPerActor)
	}
	_, _ = fmt.Fprintf(out, "CPU capacity:       %d millicores\nMemory capacity:    %d MiB\n", p.MaxCPUMillis, p.MaxMemoryMiB)
	if p.MaxStorageMiB > 0 {
		_, _ = fmt.Fprintf(out, "Storage capacity:   %d MiB\n", p.MaxStorageMiB)
	}
	_, _ = fmt.Fprintf(out, "Maximum lifetime:   %d seconds\n", p.MaxLifetimeSeconds)
	_, _ = fmt.Fprintf(out, "Providers:          %s\n", strings.Join(p.Providers, ", "))
	if len(p.ImageDigests) > 0 {
		_, _ = fmt.Fprintf(out, "Image digests:      %s\n", strings.Join(p.ImageDigests, ", "))
	}
	if len(p.EgressDigests) > 0 {
		_, _ = fmt.Fprintf(out, "Egress digests:     %s\n", strings.Join(p.EgressDigests, ", "))
	}
}

func sandboxPolicyApplyCmd() *cobra.Command {
	var file string
	var expected uint64
	cmd := &cobra.Command{
		Use: "apply", Short: "Create or replace the sandbox policy as an administrator",
		Long: `Apply a tenant policy from JSON or YAML. Set --expected-revision 0 to
create only. For edits, start with the output of policy get -o json and
keep its revision. A stale revision fails without retrying. If neither
source pins a revision, the CLI reads the current revision before writing.`,
		Example: `  aiplex sandboxes policy apply -f policy.json --expected-revision 0
  aiplex sandboxes policy apply -f edited-policy.yaml`,
		Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			// A pointer distinguishes a create-only revision of zero from a bare spec.
			var spec struct {
				aiplex.SandboxPolicy
				Revision *uint64 `json:"revision"`
			}
			if err := readSandboxManifest(file, cmd.InOrStdin(), &spec); err != nil {
				return usageError("read sandbox policy: " + err.Error())
			}
			rev, err := spPinRevision(cmd, expected, spec.Revision)
			if err != nil {
				return err
			}
			c := newClient()
			if !rev.pinned {
				current, err := c.GetSandboxPolicy(cmd.Context())
				switch {
				case err == nil:
					rev.read(current.Revision)
				case spIsNotFound(err):
					rev.read(0)
				default:
					return fmt.Errorf("read sandbox policy: %w", err)
				}
			}
			p, err := c.PutSandboxPolicy(cmd.Context(), spec.SandboxPolicy, rev.value)
			if err != nil {
				return spExplain("apply sandbox policy", err)
			}
			printSandboxPolicy(cmd, p)
			if !machineOutput() {
				rev.print(cmd.OutOrStdout())
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Policy file in JSON or YAML (- for stdin)")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Require this policy revision (0 creates only)")
	return cmd
}

func sandboxListCmd() *cobra.Command {
	return &cobra.Command{
		Use: "list", Short: "List reservations still holding capacity in this tenant",
		Example: "  aiplex sandboxes list -o wide", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			leases, err := newClient().ListSandboxLeases(cmd.Context())
			if err != nil {
				return fmt.Errorf("list sandbox leases: %w", err)
			}
			if spStructured(cmd, map[string]any{"leases": leases}) {
				return nil
			}
			out := cmd.OutOrStdout()
			if len(leases) == 0 {
				_, _ = fmt.Fprintln(out, "No outstanding sandbox reservations.")
				return nil
			}
			t := newTable(keyCol("ID"), col("STATE"), idCol("ACTOR"), col("PROVIDER"), col("CPU m"), col("MEM MiB"), col("STORAGE MiB"), wideCol("ATTEMPT"), wideCol("GENERATION"), wideCol("DEADLINE"), wideCol("PARENT"))
			for _, l := range leases {
				storage := spUnknown
				if l.StorageMiB > 0 {
					storage = strconv.FormatInt(l.StorageMiB, 10)
				}
				t.add(l.ID, l.State, l.Actor, l.Provider, strconv.FormatInt(l.CPUMillis, 10), strconv.FormatInt(l.MemoryMiB, 10), storage, l.AttemptID, strconv.FormatUint(l.Generation, 10), runsTime(l.ExpiresAt), l.ParentID)
			}
			t.render(out)
			_, _ = fmt.Fprintf(out, "\n%d outstanding reservation(s)\n", len(leases))
			return nil
		},
	}
}

func sandboxGetCmd() *cobra.Command {
	return &cobra.Command{Use: "get <id>", Short: "Inspect an allocation, its generation and any usage receipt",
		Example: "  aiplex sandboxes get lease-id -o json", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			l, err := newClient().GetSandboxLease(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get sandbox lease: %w", err)
			}
			if !spStructured(cmd, l) {
				renderSandboxLease(cmd.OutOrStdout(), l)
			}
			return nil
		},
	}
}

func renderSandboxLease(out io.Writer, l *aiplex.SandboxLease) {
	_, _ = fmt.Fprintf(out, "Sandbox %s (generation %d)\nState:        %s\nActor:        %s\nAttempt:      %s\n", l.ID, l.Generation, l.State, l.Actor, l.AttemptID)
	if l.ParentID != "" {
		_, _ = fmt.Fprintf(out, "Parent:       %s\n", l.ParentID)
		if l.ParentGeneration > 0 {
			_, _ = fmt.Fprintf(out, "Parent generation: %d\n", l.ParentGeneration)
		}
	}
	_, _ = fmt.Fprintf(out, "Provider:     %s\nRuntime:      %s\nReservation:  %d millicores, %d MiB memory\n", l.Provider, orUnknown(l.RuntimeID), l.CPUMillis, l.MemoryMiB)
	if l.StorageMiB > 0 {
		_, _ = fmt.Fprintf(out, "Storage cap:  %d MiB\n", l.StorageMiB)
	}
	_, _ = fmt.Fprintf(out, "Deadline:     %s\n", runsTime(l.ExpiresAt))
	if l.UnknownReceipt != nil {
		_, _ = fmt.Fprintf(out, "Uncertain receipt: %s\n", l.UnknownReceipt.ID)
	}
	if r := l.Receipt; r != nil {
		_, _ = fmt.Fprintf(out, "Receipt:      %s (%s)\n", r.ID, r.Outcome)
		_, _ = fmt.Fprintf(out, "Wall seconds: %s\nCPU millicore-seconds: %s\nStorage byte-seconds: %s\n", formatTrustInt64(l.WallSeconds), formatTrustInt64(r.CPUMillisSeconds), formatTrustInt64(r.StorageBytesSeconds))
	}
}

func sandboxAdmitCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{Use: "admit", Short: "Check a proposed sandbox without reserving capacity or starting it",
		Example: "  aiplex sandboxes admit -f request.json", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var req aiplex.SandboxRequest
			if err := readSandboxManifest(file, cmd.InOrStdin(), &req); err != nil {
				return usageError("read sandbox request: " + err.Error())
			}
			l, err := newClient().AdmitSandbox(cmd.Context(), req)
			if err != nil {
				return fmt.Errorf("check sandbox admission: %w", err)
			}
			if !spStructured(cmd, l) {
				if l.State == "admitted" {
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Eligible at the time of this check. No capacity reserved.")
				} else {
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), "This attempt already has a lease.")
					renderSandboxLease(cmd.OutOrStdout(), l)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Proposed allocation in JSON or YAML (- for stdin)")
	return cmd
}

func sandboxReconcileCmd() *cobra.Command {
	var file string
	var yes bool
	cmd := &cobra.Command{Use: "reconcile", Short: "Resolve an uncertain lease using verified termination evidence",
		Long: `An administrator can release a held reservation after checking the
runtime provider. Verify the lease ID, generation and runtime ID first.
Supply the ID, generation and a receipt reporting destroyed or not_started.
Omit unmeasured usage. An expired lease alone is insufficient evidence.`,
		Example: "  aiplex sandboxes reconcile -f receipt.json", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var req struct {
				ID         string                `json:"id"`
				Generation uint64                `json:"generation"`
				Receipt    aiplex.SandboxReceipt `json:"receipt"`
			}
			if err := readSandboxManifest(file, cmd.InOrStdin(), &req); err != nil {
				return usageError("read sandbox receipt: " + err.Error())
			}
			r := req.Receipt
			if req.ID == "" || req.Generation == 0 || r.ID == "" || (r.Outcome != "destroyed" && r.Outcome != "not_started") || (r.Outcome == "destroyed" && r.RuntimeID == "") {
				return usageError("supply a lease id, positive generation and receipt with id and outcome (destroyed requires runtime_id, or not_started)")
			}
			question := fmt.Sprintf("Resolve lease %q generation %d as %q for runtime %q and release capacity?", req.ID, req.Generation, r.Outcome, r.RuntimeID)
			if err := confirmWith(cmd, yes, question, "reconciliation can release capacity", "cancelled, no receipt submitted"); err != nil {
				return err
			}
			l, err := newClient().ReconcileSandboxLease(cmd.Context(), aiplex.SandboxRequest{ID: req.ID, Generation: req.Generation, Receipt: &r})
			if err != nil {
				return fmt.Errorf("reconcile sandbox lease: %w", err)
			}
			if !spStructured(cmd, l) {
				renderSandboxLease(cmd.OutOrStdout(), l)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Lease ID, generation and evidence in JSON or YAML (- for stdin)")
	addYesFlag(cmd, &yes)
	return cmd
}
