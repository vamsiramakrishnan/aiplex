package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func spAPSimulateCmd() *cobra.Command {
	var model, candidate, expect, expectRule, baicVersion string
	cmd := &cobra.Command{
		Use:   "simulate <id> --model <name>",
		Short: "Check a model request against current or proposed policy as the signed-in admin",
		Long: `Check the backends for a model without sending a prompt, reserving quota or
changing configuration. The API uses your verified identity. A candidate
replaces the policy with the same ID for this check only.

The API builds the smallest plain and streaming request of the model and
applies the checks of a live call to both: grants, access policies, the quota
binding with its provider limits, and matching budgets. A blocked backend names
the error code a call would get. An eligible one can still refuse a call when a
budget is used up or the provider fails. Without an expectation all three
outcomes exit 0. A mismatch prints the result and exits 1, including with -o json.

To verify why a call is blocked, add --expect-rule policy-id/rule-id.
Every backend must report that exact denial. A block before backend
selection, for example a caller restriction, fails this check.

For a Business AI Code gateway, use the client alias as --model and the
provider's independently verified modelVersion as --expect-baic-version.
Every backend must pass the static checks and have matching active bindings
for both generation operations. Requires aiplex:quota:simulate.`,
		Example: "  aiplex access-points simulate local --model mock-gpt-ha\n  aiplex access-points simulate local --model mock-gpt-ha --candidate draft.yaml --expect blocked --expect-rule preview-model-block/block-model -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(model) == "" {
				return usageError("--model requires the name clients use on this access point", "List model names with aiplex access-points get "+args[0])
			}
			if cmd.Flags().Changed("expect") && expect != "eligible" && expect != "blocked" && expect != "uncertain" {
				return usageError("--expect must be eligible, blocked or uncertain")
			}
			if cmd.Flags().Changed("expect-rule") {
				policyID, ruleID, _ := strings.Cut(expectRule, "/")
				if expect != "blocked" || !accesspolicy.ValidRuleID(policyID) || !accesspolicy.ValidRuleID(ruleID) {
					return usageError("--expect-rule requires --expect blocked and a policy-id/rule-id pair", "Example: --expect blocked --expect-rule preview-model-block/block-model")
				}
			}
			if cmd.Flags().Changed("expect-baic-version") {
				if baicVersion == "" || strings.TrimSpace(baicVersion) != baicVersion || (expect != "" && expect != "eligible") {
					return usageError("--expect-baic-version requires a non-empty provider modelVersion and is compatible only with --expect eligible")
				}
			}
			req := aiplex.SimulationRequest{Model: model, ExpectedBAICVersion: baicVersion}
			if cmd.Flags().Changed("candidate") {
				if candidate == "" {
					return usageError("--candidate requires a file or - for stdin")
				}
				var policy aiplex.AccessPolicy
				if err := spReadManifest(candidate, cmd.InOrStdin(), 1<<20, &policy); err != nil {
					return usageError("read candidate policy: " + err.Error())
				}
				req.Candidate = &policy
			}
			result, err := newClient().SimulateAccessPoint(cmd.Context(), args[0], req)
			if err != nil {
				return fmt.Errorf("simulate model request: %w", err)
			}
			if err := writeSimulation(cmd.OutOrStdout(), result, req.Candidate); err != nil {
				return fmt.Errorf("write simulation result: %w", err)
			}
			if expect != "" && expect != result.Outcome {
				return newCLIError(exitError, fmt.Sprintf("expected %s, got %s for %s on %s", expect, result.Outcome, model, args[0]))
			}
			if baicVersion != "" {
				if result.Outcome != "eligible" || len(result.Candidates) == 0 {
					return newCLIError(exitError, "Business AI Code preflight requires an eligible gateway route")
				}
				for _, c := range result.Candidates {
					if c.Decision != "eligible" || c.VerifiedBAICVersion != baicVersion {
						return newCLIError(exitError, fmt.Sprintf("Business AI Code version check failed for %s/%s", c.SurfaceRef, c.NativeModel))
					}
				}
			}
			if expectRule != "" {
				if len(result.Candidates) == 0 {
					return newCLIError(exitError, "no backends were checked, so the expected denial could not be verified")
				}
				for _, c := range result.Candidates {
					if c.Decision != "blocked" || c.PolicyID+"/"+c.RuleID != expectRule {
						return newCLIError(exitError, fmt.Sprintf("%s/%s did not report a denial by %s", c.SurfaceRef, c.NativeModel, expectRule),
							"Review the backend explanation in the report.")
					}
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&model, "model", "", "Model name on this access point (required)")
	cmd.Flags().StringVar(&candidate, "candidate", "", "Unsaved access policy in JSON or YAML, or - for stdin")
	cmd.Flags().StringVar(&expect, "expect", "", "Exit 1 unless the outcome matches eligible, blocked or uncertain")
	cmd.Flags().StringVar(&expectRule, "expect-rule", "", "Require every backend to report this policy-id/rule-id with --expect blocked")
	cmd.Flags().StringVar(&baicVersion, "expect-baic-version", "", "Require every backend to match this Business AI Code modelVersion")
	return cmd
}

func writeSimulation(w io.Writer, result *aiplex.Simulation, draft *aiplex.AccessPolicy) error {
	switch output {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	case "yaml":
		return writeYAMLViaJSON(w, result)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s · %s on %s", result.Outcome, result.Model, result.AccessPointID)
	if result.Strategy != "" {
		fmt.Fprintf(&b, " · %s", result.Strategy)
	}
	if draft != nil {
		fmt.Fprintf(&b, " · draft %s", draft.ID)
	}
	b.WriteString("\n")
	for _, c := range result.Candidates {
		fmt.Fprintf(&b, "\n  %s/%s · %s", c.SurfaceRef, c.NativeModel, c.Decision)
		if c.Operation != "" {
			fmt.Fprintf(&b, " · %s", c.Operation)
		}
		fmt.Fprintf(&b, "\n    %s", c.Explanation)
		if c.Code != "" {
			fmt.Fprintf(&b, " (%s)", c.Code)
		}
		b.WriteString("\n")
		if c.VerifiedBAICVersion != "" {
			fmt.Fprintf(&b, "    Business AI Code modelVersion %s matches both generation bindings\n", c.VerifiedBAICVersion)
		}
		if c.PolicyID != "" {
			fmt.Fprintf(&b, "    Policy %s", c.PolicyID)
			if c.RuleID != "" {
				fmt.Fprintf(&b, " · rule %s", c.RuleID)
			}
			b.WriteString("\n")
		}
		budgets, price := spUnknown, spUnknown
		if c.BudgetKnown {
			budgets = "none matched"
			if len(c.BudgetIDs) > 0 {
				budgets = strings.Join(c.BudgetIDs, ", ")
			}
		}
		if c.PriceKnown {
			price = c.PriceCurrency + " " + c.PriceAmount
		}
		fmt.Fprintf(&b, "    Breaker %s · comparison price %s · budgets %s\n", c.Breaker, price, budgets)
	}
	for _, note := range result.Notes {
		fmt.Fprintf(&b, "\n%s\n", note)
	}
	_, err := io.WriteString(w, b.String())
	return err
}
