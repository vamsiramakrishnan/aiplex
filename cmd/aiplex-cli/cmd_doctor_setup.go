package main

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// executeDoctorSetup prints the API's setup checks with their fixes. It fails
// when any check is an error, so scripts can gate on it.
func executeDoctorSetup(cmd *cobra.Command) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	report, err := newClient().GetSetupChecks(ctx)
	if err != nil {
		return err
	}
	if printStructured(cmd, report) {
		return setupChecksResult(report)
	}
	writeSetupChecks(cmd, report)
	return setupChecksResult(report)
}

func writeSetupChecks(cmd *cobra.Command, report *aiplex.SetupReport) {
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintln(out, "AIPlex Doctor · setup checks")
	_, _ = fmt.Fprintln(out, "════════════════════════════════════════")
	if report.TenantID != "" {
		_, _ = fmt.Fprintf(out, "Tenant %s\n", report.TenantID)
	}
	_, _ = fmt.Fprintln(out)
	for _, c := range report.Checks {
		label := "[INFO]"
		switch c.Severity {
		case "error":
			label = "[FAIL]"
		case "warning":
			label = "[WARN]"
		}
		_, _ = fmt.Fprintf(out, "  %s %s: %s\n", label, c.Code, c.Message)
		if c.Fix != "" {
			_, _ = fmt.Fprintf(out, "    Fix: %s\n", c.Fix)
		}
	}
	if len(report.Checks) > 0 {
		_, _ = fmt.Fprintln(out)
	}
	_, _ = fmt.Fprintln(out, "════════════════════════════════════════")
	switch {
	case report.Errors == 0 && report.Warnings == 0:
		_, _ = fmt.Fprintln(out, "No setup problems found.")
	case report.Errors == 0:
		_, _ = fmt.Fprintf(out, "%d warning(s), no errors.\n", report.Warnings)
	default:
		_, _ = fmt.Fprintf(out, "%d error(s), %d warning(s) found.\n", report.Errors, report.Warnings)
	}
}

func setupChecksResult(report *aiplex.SetupReport) error {
	if report.Errors > 0 {
		return &cliError{msg: fmt.Sprintf("%d setup error(s) found", report.Errors), code: exitError}
	}
	return nil
}
