package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"

	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
)

var sessionProject = regexp.MustCompile(`^([a-z][a-z0-9-]{4,28}[a-z0-9]|[1-9][0-9]{0,18})$`)

// Keep creation inside the invocation. Help, completion and argument validation
// must never start Application Default Credentials discovery.
var reconcileSessions = func(ctx context.Context, project string, maxDestroy int) (secrets.SessionReport, error) {
	manager, err := secrets.NewManager(ctx, project)
	if err != nil {
		return secrets.SessionReport{}, err
	}
	defer func() { _ = manager.Close() }()
	return manager.ReconcileSessions(ctx, maxDestroy)
}

// failureReason names the failure kind and gRPC code only. Both come from
// fixed enumerations, so no provider message or identifier can reach output.
func failureReason(err error) string {
	var se *secrets.SessionError
	if !errors.As(err, &se) {
		return ""
	}
	if se.Code != codes.OK {
		return fmt.Sprintf(": %s (%s)", se.Kind, se.Code)
	}
	return ": " + se.Kind.String()
}

// failureRows breaks down failed sessions by kind, only when some failed.
func failureRows(r secrets.SessionReport) [][]string {
	if r.Failed == 0 {
		return nil
	}
	f := r.Failures
	return [][]string{
		{"Failed: list", strconv.Itoa(f.List)},
		{"Failed: read", strconv.Itoa(f.Read)},
		{"Failed: unexpected name", strconv.Itoa(f.Name)},
		{"Failed: ambiguous", strconv.Itoa(f.Ambiguous)},
		{"Failed: destroy", strconv.Itoa(f.Destroy)},
		{"Failed: other", strconv.Itoa(f.Other)},
	}
}

func identityReconcileSessionsCmd() *cobra.Command {
	var projects, limits []string
	var apply bool
	cmd := &cobra.Command{
		Use:   "reconcile-sessions",
		Short: "Audit or retire superseded delegated OAuth session versions in Secret Manager",
		Long: `Audit delegated OAuth sessions across the specified Google Cloud project.
Use a separate operator identity with Application Default Credentials. This
command reads metadata directly from Secret Manager and prints counts only.

Active includes versions pending destruction. Inventory counts reflect the
state before cleanup. Destroyed and scheduled count changes in this run.

By default the audit makes no changes. After review, pass --apply and
--max-destroy together to request destruction without a prompt. A partial
scan or failed operation returns a nonzero exit code. Check skipped versions
even after a successful run, especially when the limit was reached.`,
		Example: `  aiplex identity reconcile-sessions --project example-project -o json
  aiplex identity reconcile-sessions --project example-project --apply --max-destroy 25`,
		Args: cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(projects) != 1 || !sessionProject.MatchString(projects[0]) {
				return usageError("provide exactly one Google Cloud project ID or project number with --project")
			}
			mode, maxDestroy := "audit", 0
			if apply || len(limits) > 0 {
				if !apply || len(limits) != 1 {
					return usageError("to retire versions, pass --apply and exactly one --max-destroy limit together")
				}
				n, err := strconv.Atoi(limits[0])
				if err != nil || n < 1 || n > 10000 || strconv.Itoa(n) != limits[0] {
					return usageError("--max-destroy must be a decimal number from 1 to 10000")
				}
				mode, maxDestroy = "apply", n
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			report, err := reconcileSessions(ctx, projects[0], maxDestroy)
			if !spStructured(cmd, struct {
				Mode string `json:"mode"`
				secrets.SessionReport
			}{mode, report}) {
				spTable(cmd.OutOrStdout(), []string{"MODE", mode}, append([][]string{
					{"Sessions", strconv.Itoa(report.Sessions)},
					{"Empty", strconv.Itoa(report.Empty)},
					{"Active", strconv.Itoa(report.Active)},
					{"Pending", strconv.Itoa(report.Pending)},
					{"Eligible", strconv.Itoa(report.Eligible)},
					{"Destroyed", strconv.Itoa(report.Destroyed)},
					{"Scheduled", strconv.Itoa(report.Scheduled)},
					{"Skipped", strconv.Itoa(report.Skipped)},
					{"Failed", strconv.Itoa(report.Failed)},
					{"Complete", strconv.FormatBool(report.Complete)},
				}, failureRows(report)...))
			}
			// Provider errors can contain identifiers. Don't unwrap them even in debug mode.
			if ctx.Err() != nil {
				return newCLIError(exitError, "session reconciliation interrupted", "Rerun the audit to verify what changed.")
			}
			if err != nil || !report.Complete || report.Failed > 0 {
				return newCLIError(exitError, "session reconciliation did not finish successfully"+failureReason(err),
					"Check operator permissions and Secret Manager quotas, then rerun the audit before applying changes.")
			}
			return nil
		},
	}
	// Reject accidental overrides of the project or limit in composed arguments.
	cmd.Flags().StringArrayVar(&projects, "project", nil, "Google Cloud project `ID` or number (required)")
	cmd.Flags().BoolVar(&apply, "apply", false, "Request destruction of eligible versions up to the explicit limit")
	cmd.Flags().StringArrayVar(&limits, "max-destroy", nil, "Cap destruction requests at `N` (1–10000, requires --apply)")
	cmd.SetFlagErrorFunc(func(*cobra.Command, error) error {
		return usageError("invalid session reconciliation flags", "See aiplex identity reconcile-sessions --help")
	})
	return cmd
}
