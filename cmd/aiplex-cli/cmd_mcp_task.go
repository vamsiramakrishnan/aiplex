package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/internal/mcpclient"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func mcpTaskCmd() *cobra.Command {
	var plan, run, key, get string
	cmd := &cobra.Command{
		Use:   "task <access-point>",
		Short: "Plan a read-only task, run it with a verification reserve or retrieve its receipt",
		Long: `Run two CEL expressions on the gateway. The task file specifies source,
verify, max_calls and verify_calls. The verifier gets input.value from
source and input.input from the original task. It must make a fresh read
and return true for the task to pass. The verification reserve is part
of the total limit. To cap gross USD, include max_usd and verify_usd as
decimal strings. Ordinary budgets still apply.

Use --plan to inspect the contract before running. Pin the returned
contract in the task file to refuse a changed dependency. Use a distinct
key for each intended run. After a lost reply, use --get with the same
key. A run prints its receipt and exits nonzero unless verification passed.`,
		Example: `  aiplex mcp task local --plan check.json
  aiplex mcp task local --run check.json --key build-42
  aiplex mcp task local --get build-42`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !anvilAccessPoint.MatchString(args[0]) {
				return usageError("invalid access point ID")
			}
			var req mcpcode.TaskRequest
			changed := cmd.Flags().Changed
			if changed("get") {
				key = get
			}
			if !changed("plan") && !mcpcode.ValidTaskKey(key) {
				return usageError("provide a key of 1–64 letters, digits, dots, underscores or hyphens starting with a letter or digit")
			}
			req.Key = key
			if !changed("get") {
				path := run
				if changed("plan") {
					path = plan
				}
				data, err := readMCPFile(cmd.InOrStdin(), path, "task")
				if err != nil {
					return err
				}
				spec, err := mcpcode.ParseTaskSpec(data)
				if err != nil {
					return usageError(err.Error())
				}
				req.Task = &spec
			}
			cfg, err := onboardingConfig()
			if err != nil {
				return err
			}
			t, err := resolveConfigTarget(cfg, true)
			if err != nil || !validAPIBase(t.URL) {
				return usageError("cannot resolve the gateway and credentials", "Run aiplex config check.")
			}
			receipt, err := mcpclient.Task(cmd.Context(), t.URL, args[0], t.Token, req)
			if err != nil {
				var refusal *aiplex.Error
				if !changed("run") || (errors.As(err, &refusal) && refusal.StatusCode < 500) {
					return err
				}
				return fmt.Errorf("check the receipt with aiplex mcp task %s --get %s: %w", args[0], key, err)
			}
			if err := json.NewEncoder(cmd.OutOrStdout()).Encode(receipt); err != nil {
				return err
			}
			if changed("run") && receipt.State != "passed" {
				return fmt.Errorf("task %s: verification did not pass", receipt.State)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&plan, "plan", "", "Inspect a JSON task file or - for stdin without invoking tools")
	cmd.Flags().StringVar(&run, "run", "", "Run a JSON task file or - for stdin")
	cmd.Flags().StringVar(&key, "key", "", "Idempotency key for --run")
	cmd.Flags().StringVar(&get, "get", "", "Read the receipt for a key without running the task")
	cmd.MarkFlagsOneRequired("plan", "run", "get")
	cmd.MarkFlagsMutuallyExclusive("plan", "run", "get")
	cmd.MarkFlagsRequiredTogether("run", "key")
	return cmd
}
