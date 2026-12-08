package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func toLegacyRules(rules []aiplex.ToolRule) []accesspolicy.LegacyToolRule {
	out := make([]accesspolicy.LegacyToolRule, 0, len(rules))
	for _, r := range rules {
		out = append(out, accesspolicy.LegacyToolRule{
			ID:          r.ID,
			Description: r.Description,
			When:        r.When,
			Effect:      r.Effect,
			Message:     r.Message,
		})
	}
	return out
}

func policiesMigrateCmd() *cobra.Command {
	var (
		connID string
		apID   string
		apply  bool
	)
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Convert legacy connection or access-point tool/skill/agent rules into unified access policies",
		Long: `Generate unified access-policy resources from legacy tool-connection allow/deny/read_only/rules
or access-point expose, skill_rules, and agent_rules definitions. Defaults to a dry run printing YAML
(or JSON with -o json); pass --apply to write the generated policies to /api/v1/policies/.`,
		Example: `  aiplex policies migrate --connection github
  aiplex policies migrate --access-point team-ap -o json
  aiplex policies migrate --connection github --access-point team-ap --apply`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			connID = strings.TrimSpace(connID)
			apID = strings.TrimSpace(apID)
			if connID == "" && apID == "" {
				return usageError("provide --connection <id> and/or --access-point <id>", "Example: aiplex policies migrate --connection github")
			}
			c := newClient()
			ctx := cmd.Context()
			var result accesspolicy.MigrationResult
			appendRes := func(part accesspolicy.MigrationResult) {
				result.Policies = append(result.Policies, part.Policies...)
				for _, w := range part.Warnings {
					found := false
					for _, existing := range result.Warnings {
						if existing == w {
							found = true
							break
						}
					}
					if !found {
						result.Warnings = append(result.Warnings, w)
					}
				}
			}

			if connID != "" {
				rec, err := c.GetToolConnection(ctx, connID)
				if err != nil {
					return fmt.Errorf("read tool connection %q: %w", connID, err)
				}
				if rec.Tools != nil {
					part, err := accesspolicy.MigrateToolConnectionPolicy(rec.ID, accesspolicy.LegacyToolPolicySpec{
						Allow:    rec.Tools.Allow,
						Deny:     rec.Tools.Deny,
						ReadOnly: rec.Tools.ReadOnly,
						Rules:    toLegacyRules(rec.Tools.Rules),
					})
					if err != nil {
						return fmt.Errorf("migrate tool connection %q: %w", connID, err)
					}
					appendRes(part)
				}
			}

			if apID != "" {
				apRec, err := c.GetAccessPoint(ctx, apID)
				if err != nil {
					return fmt.Errorf("read access point %q: %w", apID, err)
				}
				for _, tool := range apRec.Spec.Tools {
					if len(tool.Expose) == 0 && len(tool.Rules) == 0 {
						continue
					}
					part, err := accesspolicy.MigrateAccessPointToolRules(apRec.ID, tool.ConnectionRef, tool.Expose, toLegacyRules(tool.Rules))
					if err != nil {
						return fmt.Errorf("migrate access point %q tool %q: %w", apID, tool.ConnectionRef, err)
					}
					appendRes(part)
				}
				if len(apRec.Spec.SkillRules) > 0 {
					part, err := accesspolicy.MigrateAccessPointRules(apRec.ID, accesspolicy.PlaneSkill, toLegacyRules(apRec.Spec.SkillRules))
					if err != nil {
						return fmt.Errorf("migrate access point %q skill rules: %w", apID, err)
					}
					appendRes(part)
				}
				if len(apRec.Spec.AgentRules) > 0 {
					part, err := accesspolicy.MigrateAccessPointRules(apRec.ID, accesspolicy.PlaneAgent, toLegacyRules(apRec.Spec.AgentRules))
					if err != nil {
						return fmt.Errorf("migrate access point %q agent rules: %w", apID, err)
					}
					appendRes(part)
				}
			}

			var applied []aiplex.AccessPolicyResource
			if apply {
				for _, pol := range result.Policies {
					var rev uint64
					if current, err := c.GetPolicy(ctx, pol.ID); err == nil {
						rev = current.Revision
					} else if !spIsNotFound(err) {
						return fmt.Errorf("check access policy %q: %w", pol.ID, err)
					}
					saved, err := c.PutPolicy(ctx, pol, rev)
					if err != nil {
						return accessPolicyWriteError(cmd, "apply migrated access policy", pol.ID, err)
					}
					applied = append(applied, *saved)
				}
			}

			switch output {
			case "json":
				payload := map[string]any{
					"policies": result.Policies,
				}
				if len(result.Warnings) > 0 {
					payload["warnings"] = result.Warnings
				}
				if apply {
					payload["applied"] = applied
				}
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(payload)
			case "yaml", "table", "":
				if len(result.Policies) == 0 {
					fmt.Fprintln(cmd.OutOrStdout(), "No legacy rules or allow/deny lists found to migrate.")
					return nil
				}
				for _, w := range result.Warnings {
					fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", w)
				}
				if apply {
					for _, saved := range applied {
						fmt.Fprintf(cmd.OutOrStdout(), "Applied access policy %s (revision %d)\n", saved.ID, saved.Revision)
					}
					if output != "yaml" {
						return nil
					}
				}
				return writeYAMLViaJSON(cmd.OutOrStdout(), result.Policies)
			default:
				return usageError(fmt.Sprintf("unsupported output format %q for policies migrate (use json or yaml)", output))
			}
		},
	}
	cmd.Flags().StringVar(&connID, "connection", "", "Migrate legacy tool policy from a tool connection ID")
	cmd.Flags().StringVar(&apID, "access-point", "", "Migrate legacy tool/skill/agent rules from an access point ID")
	cmd.Flags().BoolVar(&apply, "apply", false, "Create or replace migrated access policies on the server (default prints dry-run output)")
	return cmd
}
