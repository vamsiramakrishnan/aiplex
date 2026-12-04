package main

import (
	"github.com/spf13/cobra"
	"time"
)

func quotaOrganizationCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "organization", Example: "  aiplex quota organization get displays", Short: "Inspect and assign organization quota across tenants"}
	var windowStart string
	var amount, revision int64
	get := &cobra.Command{Use: "get <tenant>", Example: "  aiplex quota organization get displays", Short: "Inspect the tenant grant and unallocated organization capacity", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		var at time.Time
		if windowStart != "" {
			var err error
			at, err = time.Parse(time.RFC3339Nano, windowStart)
			if err != nil {
				return usageError("--window-start needs an RFC3339 timestamp")
			}
		}
		value, err := newClient().GetOrganizationAllocation(cmd.Context(), args[0], at)
		if err != nil {
			return err
		}
		quotaPrint(value)
		return nil
	}}
	set := &cobra.Command{Use: "set <tenant>", Example: "  aiplex quota organization set displays --window-start 2026-11-30T15:00:00Z --expected-revision 0 --amount 20000000000", Short: "Assign an absolute allowance for one organization window", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		at, err := time.Parse(time.RFC3339Nano, windowStart)
		if err != nil || at.IsZero() {
			return usageError("--window-start needs an RFC3339 timestamp")
		}
		if amount < 0 || revision < 0 {
			return usageError("amount and expected revision must be nonnegative")
		}
		value, err := newClient().SetOrganizationAllocation(cmd.Context(), args[0], at, revision, amount)
		if err != nil {
			return err
		}
		quotaPrint(value)
		return nil
	}}
	cmd.PersistentFlags().StringVar(&windowStart, "window-start", "", "Exact window start in RFC3339 (get defaults to the current window)")
	set.Flags().Int64Var(&revision, "expected-revision", -1, "Current tenant grant revision (0 for a new grant)")
	set.Flags().Int64Var(&amount, "amount", -1, "Absolute integer allowance in the configured unit and scale")
	_ = set.MarkFlagRequired("amount")
	_ = set.MarkFlagRequired("expected-revision")
	cmd.AddCommand(get, set)
	return cmd
}
