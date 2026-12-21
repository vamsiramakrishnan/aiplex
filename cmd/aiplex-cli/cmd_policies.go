package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func policiesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "policies",
		Aliases: []string{"policy"},
		Short:   "Access policies — group and context rules across models, tools, skills and agents",
		Long: `Access policies govern who can reach models, MCP tools, shared skills and A2A
agents across access points, surfaces and connections.

Rules match source-qualified identity-provider groups ({source, id}), principals,
workloads, roles, scopes, model names/aliases, provider/protocol/labels, and
optional CEL expressions. Scopes compose monotonically (tenant -> access_point
-> model_surface / tool_connection): narrower scopes can only add restrictions.`,
		Example: `  aiplex policies list
  aiplex policies deny-model interns-no-opus --group interns --model "claude-opus-*"
  aiplex policies project --access-point ide --group interns --format claude-gateway`,
		Annotations: map[string]string{"kind": "access-policy"},
	}
	cmd.AddCommand(
		policiesListCmd(),
		policiesGetCmd(),
		policiesApplyCmd(),
		policiesDeleteCmd(),
		policyModelRuleCmd(accesspolicy.EffectDeny),
		policyModelRuleCmd(accesspolicy.EffectAllow),
		policiesExplainCmd(),
		policiesProjectCmd(),
		policiesTestCmd(),
		policiesMigrateCmd(),
	)
	registerLister("policies", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		list, err := c.ListPolicies(ctx)
		ids := make([]string, 0, len(list))
		for _, r := range list {
			ids = append(ids, r.ID)
		}
		return ids, err
	})
	return cmd
}

func policyScopeLabel(s accesspolicy.Scope) string {
	if s.ID == "" {
		return s.Kind
	}
	return s.Kind + ":" + s.ID
}

func policyMode(p accesspolicy.Policy) string {
	if p.Mode == "" {
		return accesspolicy.ModeEnforce
	}
	return p.Mode
}

func policiesListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List access policies",
		Example: "  aiplex policies list\n  aiplex policies list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := newClient().ListPolicies(cmd.Context())
			if err != nil {
				return fmt.Errorf("list access policies: %w", err)
			}
			if list == nil {
				list = []aiplex.AccessPolicyResource{}
			}
			if usageMachineOutput() {
				usagePrint(list)
				return nil
			}
			if len(list) == 0 {
				fmt.Println("No access policies. Configure one with `aiplex policies deny-model` or `aiplex policies apply`.")
				return nil
			}
			t := newTable(keyCol("ID"), col("SCOPE"), col("PLANES"), col("MODE"), wideCol("DEFAULT"), col("RULES"), wideCol("REVISION"))
			for _, item := range list {
				p := item.Policy
				planes := strings.Join(p.Planes, ",")
				if planes == "" {
					planes = "all"
				}
				t.add(item.ID, policyScopeLabel(p.Scope), planes, policyMode(p), p.EffectiveDefault(), strconv.Itoa(len(p.Rules)), strconv.FormatUint(item.Revision, 10))
			}
			t.render(os.Stdout)
			return nil
		},
	}
}

func policiesGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show an access policy and its current revision",
		Example: "  aiplex policies get interns-no-opus\n  aiplex policies get interns-no-opus -o yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			item, err := newClient().GetPolicy(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get access policy: %w", err)
			}
			if usageMachineOutput() {
				usagePrint(item)
				return nil
			}
			p := item.Policy
			fmt.Printf("Access policy %s (revision %d)\n", item.ID, item.Revision)
			if p.Description != "" {
				fmt.Printf("  Description: %s\n", p.Description)
			}
			fmt.Printf("  Scope:       %s\n", policyScopeLabel(p.Scope))
			planes := strings.Join(p.Planes, ",")
			if planes == "" {
				planes = "all"
			}
			fmt.Printf("  Planes:      %s\n", planes)
			fmt.Printf("  Mode:        %s\n", policyMode(p))
			fmt.Printf("  Default:     %s\n", p.EffectiveDefault())
			for i, r := range p.Rules {
				var groups []string
				for _, g := range r.Subjects.Groups {
					groups = append(groups, g.ID)
				}
				subj := "custom"
				if r.Subjects.Any {
					subj = "any"
				} else if len(groups) > 0 {
					subj = "groups:" + strings.Join(groups, ",")
				}
				fmt.Printf("  %d. %s  effect=%s subjects=%s models=%s\n", i+1, r.ID, r.Effect, subj, usageDash(strings.Join(r.Targets.Models, ",")))
			}
			return nil
		},
	}
}

func policiesApplyCmd() *cobra.Command {
	var file string
	var revision uint64
	cmd := &cobra.Command{
		Use:     "apply <id> -f <policy.yaml>",
		Short:   "Create or replace an access policy from a YAML or JSON file",
		Example: "  aiplex policies apply interns-no-opus -f policy.yaml\n  aiplex policies apply interns-no-opus -f policy.json --revision 2",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return usageError("missing -f <policy.yaml>", "Example: aiplex policies apply "+args[0]+" -f policy.yaml")
			}
			var policy aiplex.AccessPolicy
			rf, err := readSpecEnvelope(file, cmd.InOrStdin(), &policy, "policy", "spec")
			if err != nil {
				return usageError("read access policy: "+err.Error(), "Check YAML/JSON syntax and allowed access-policy fields")
			}
			if rf.record && rf.id != "" && rf.id != args[0] {
				return usageError(fmt.Sprintf("record id %q in file does not match argument %q", rf.id, args[0]))
			}
			if policy.ID == "" {
				policy.ID = args[0]
			} else if policy.ID != args[0] {
				return usageError(fmt.Sprintf("policy id %q in file does not match argument %q", policy.ID, args[0]))
			}
			c := newClient()
			if !cmd.Flags().Changed("revision") {
				if current, err := c.GetPolicy(cmd.Context(), policy.ID); err == nil {
					revision = current.Revision
				} else if !spIsNotFound(err) {
					return fmt.Errorf("read access policy: %w", err)
				}
			}
			saved, err := c.PutPolicy(cmd.Context(), policy, revision)
			if err != nil {
				return accessPolicyWriteError(cmd, "apply access policy", policy.ID, err)
			}
			if usageMachineOutput() {
				usagePrint(saved)
				return nil
			}
			verb := "Created"
			if revision > 0 {
				verb = "Updated"
			}
			fmt.Printf("%s access policy %s (revision %d): scope=%s mode=%s rules=%d\n", verb, saved.ID, saved.Revision, policyScopeLabel(saved.Policy.Scope), policyMode(saved.Policy), len(saved.Policy.Rules))
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Access policy specification (YAML or JSON)")
	cmd.Flags().Uint64Var(&revision, "revision", 0, "Expected current revision (default: read it for you)")
	return cmd
}

func policiesDeleteCmd() *cobra.Command {
	var revision uint64
	var yes bool
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete an access policy",
		Example: "  aiplex policies delete interns-no-opus --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			if revision == 0 {
				current, err := c.GetPolicy(cmd.Context(), args[0])
				if err != nil {
					return fmt.Errorf("delete access policy: %w", err)
				}
				revision = current.Revision
			}
			if err := confirm(cmd, yes, "Delete access policy "+args[0]+"?"); err != nil {
				return err
			}
			if err := c.DeletePolicy(cmd.Context(), args[0], revision); err != nil {
				return accessPolicyWriteError(cmd, "delete access policy", args[0], err)
			}
			fmt.Printf("Deleted access policy %s (revision %d).\n", args[0], revision)
			return nil
		},
	}
	cmd.Flags().Uint64Var(&revision, "revision", 0, "Expected current revision")
	addYesFlag(cmd, &yes)
	return cmd
}

func policyModelRuleCmd(effect string) *cobra.Command {
	var (
		groups, models, providers, protocols, surfaces, labels []string
		accessPoint, scopeKind, scopeID, ruleID, mode          string
		when, message, description, groupProvider, expires     string
		anyCaller                                              bool
		revision                                               uint64
	)
	use := "deny-model <id>"
	short := "Upsert a rule denying model access for groups or all callers"
	ex := "  aiplex policies deny-model interns-no-opus --group interns --model \"claude-opus-*\"\n  aiplex policies deny-model interns-no-opus --group interns --group-provider okta --label tier=frontier"
	if effect == accesspolicy.EffectAllow {
		use = "allow-model <id>"
		short = "Upsert a default-deny allow rule granting model access to groups"
		ex = "  aiplex policies allow-model eng-frontier --group eng --model \"claude-opus-*\"\n  aiplex policies allow-model eng-sonnet --group eng --group-provider okta --model \"claude-sonnet-*\""
	}
	cmd := &cobra.Command{
		Use:     use,
		Short:   short,
		Example: ex,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if groupProvider != "" && len(groups) == 0 {
				return usageError("--group-provider applies to --group members", "Pass --group <name> or omit --group-provider")
			}
			if !anyCaller && len(groups) == 0 {
				return usageError("specify --group <name> or --any")
			}
			if anyCaller && len(groups) > 0 {
				return usageError("--any and --group cannot be combined on the same rule")
			}
			modelLabels, err := parsePolicyLabelFlags(labels)
			if err != nil {
				return usageError(err.Error())
			}
			if len(models) == 0 && len(modelLabels) == 0 && len(providers) == 0 && len(protocols) == 0 && len(surfaces) == 0 {
				return usageError("specify at least one target flag (--model, --label, --provider, --protocol, or --surface)")
			}

			var expiresAt *time.Time
			if expires != "" {
				parsed, err := time.Parse(time.RFC3339, expires)
				if err != nil {
					return usageError("invalid --expires RFC3339 timestamp: " + err.Error())
				}
				utc := parsed.UTC()
				expiresAt = &utc
			}

			c := newClient()
			var ms *memberSource
			var subject accesspolicy.SubjectSpec
			if anyCaller {
				subject.Any = true
			} else {
				resolved, err := resolveMemberSource(cmd.Context(), c, groupProvider, "--group")
				if err != nil {
					return err
				}
				ms = &resolved
				refs := make([]accesspolicy.GroupRef, 0, len(groups))
				for _, g := range groups {
					if g == "" {
						return usageError("--group cannot be empty")
					}
					r := resolved.group(g)
					refs = append(refs, accesspolicy.GroupRef{Source: r.Source, ID: r.ID})
				}
				subject.Groups = refs
			}

			if ruleID == "" {
				ruleID = defaultModelRuleID(effect, models, modelLabels)
			}

			target := accesspolicy.TargetSpec{
				Models:      models,
				ModelLabels: modelLabels,
				Providers:   providers,
				Protocols:   protocols,
				Surfaces:    surfaces,
			}
			if accessPoint != "" && scopeKind != accesspolicy.ScopeAccessPoint {
				target.AccessPoints = []string{accessPoint}
			}

			rule := accesspolicy.Rule{
				ID:          ruleID,
				Description: description,
				Planes:      []string{accesspolicy.PlaneModel},
				Effect:      effect,
				Subjects:    subject,
				Targets:     target,
				When:        when,
				Message:     message,
				ExpiresAt:   expiresAt,
			}

			var rev uint64
			var policy aiplex.AccessPolicy
			create := false
			if cmd.Flags().Changed("revision") && revision == 0 {
				create = true
			} else {
				current, err := c.GetPolicy(cmd.Context(), args[0])
				if err != nil {
					if !spIsNotFound(err) {
						return fmt.Errorf("read access policy: %w", err)
					}
					if cmd.Flags().Changed("revision") && revision > 0 {
						return fmt.Errorf("policy %q not found (revision %d requested)", args[0], revision)
					}
					create = true
				} else {
					rev = current.Revision
					if cmd.Flags().Changed("revision") {
						rev = revision
					}
					policy = current.Policy
				}
			}

			if create {
				scope := accesspolicy.Scope{Kind: scopeKind, ID: scopeID}
				if scope.Kind == "" {
					if accessPoint != "" {
						scope = accesspolicy.Scope{Kind: accesspolicy.ScopeAccessPoint, ID: accessPoint}
						rule.Targets.AccessPoints = nil
					} else {
						scope = accesspolicy.Scope{Kind: accesspolicy.ScopeTenant}
					}
				}
				defEffect := accesspolicy.EffectAllow
				if effect == accesspolicy.EffectAllow {
					defEffect = accesspolicy.EffectDeny
				}
				policy = aiplex.AccessPolicy{
					ID:            args[0],
					Scope:         scope,
					Planes:        []string{accesspolicy.PlaneModel},
					Mode:          mode,
					DefaultEffect: defEffect,
					Rules:         []accesspolicy.Rule{rule},
				}
			} else {
				if cmd.Flags().Changed("mode") {
					policy.Mode = mode
				}
				if effect == accesspolicy.EffectAllow {
					policy.DefaultEffect = accesspolicy.EffectDeny
				}
				replaced := false
				for i := range policy.Rules {
					if policy.Rules[i].ID == rule.ID {
						policy.Rules[i] = rule
						replaced = true
						break
					}
				}
				if !replaced {
					policy.Rules = append(policy.Rules, rule)
				}
			}

			saved, err := c.PutPolicy(cmd.Context(), policy, rev)
			if err != nil {
				return accessPolicyWriteError(cmd, "save access policy", args[0], err)
			}
			if usageMachineOutput() {
				usagePrint(saved)
				return nil
			}
			verb := "Updated"
			if create {
				verb = "Created"
			}
			fmt.Printf("%s access policy %s (revision %d): rule %s (%s)\n", verb, saved.ID, saved.Revision, rule.ID, effect)
			if ms != nil {
				fmt.Println(ms.note("Groups"))
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringSliceVar(&groups, "group", nil, "Group ID from your identity provider (or --group-provider), repeatable")
	fl.StringVar(&groupProvider, "group-provider", "", groupProviderHelp)
	fl.BoolVar(&anyCaller, "any", false, "Match any caller")
	fl.StringSliceVar(&models, "model", nil, "Canonical model ID or access-point alias pattern (glob supported), repeatable")
	fl.StringSliceVar(&labels, "label", nil, "Model label filter in key=pattern form (e.g. tier=frontier), repeatable")
	fl.StringSliceVar(&providers, "provider", nil, "Provider pattern filter, repeatable")
	fl.StringSliceVar(&protocols, "protocol", nil, "Wire protocol pattern filter, repeatable")
	fl.StringSliceVar(&surfaces, "surface", nil, "Model surface ID pattern filter, repeatable")
	fl.StringVar(&accessPoint, "access-point", "", "Access point ID scope (new policy) or rule target filter")
	fl.StringVar(&scopeKind, "scope", "", "Policy scope kind on creation: tenant, access_point, or model_surface")
	fl.StringVar(&scopeID, "scope-id", "", "Policy scope ID when --scope is access_point or model_surface")
	fl.StringVar(&ruleID, "rule-id", "", "Rule identifier (default: generated from effect and model)")
	fl.StringVar(&mode, "mode", accesspolicy.ModeEnforce, "Policy mode: enforce or audit")
	fl.StringVar(&when, "when", "", "Optional CEL boolean predicate")
	fl.StringVar(&message, "message", "", "Optional denial message returned to blocked callers")
	fl.StringVar(&description, "description", "", "Optional operator description")
	fl.StringVar(&expires, "expires", "", "Optional RFC3339 rule expiry timestamp")
	fl.Uint64Var(&revision, "revision", 0, "Expected current revision (default: read it for you)")
	return cmd
}

func policiesExplainCmd() *cobra.Command {
	var (
		plane, model, alias, nativeModel, provider, protocol, operation, surface string
		toolName, connID, skillID, agentID, accessPoint, principal, callerKind   string
		memoryNamespace, memoryKey, memoryAction                                 string
		groupProvider, rawArgs, candidateFile                                    string
		groups, labels                                                           []string
	)
	cmd := &cobra.Command{
		Use:     "explain",
		Short:   "Dry-run the full access-policy stack (and optional candidate) over synthetic request facts",
		Example: "  aiplex policies explain --model claude-opus-4-6 --group interns --access-point ide\n  aiplex policies explain --model claude-opus-4-6 --group interns --candidate candidate.yaml",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if groupProvider != "" && len(groups) == 0 {
				return usageError("--group-provider applies to --group members", "Pass --group <name> or omit --group-provider")
			}
			in, ms, err := buildDryRunInput(cmd.Context(), newClient(), dryRunOpts{
				plane: plane, model: model, alias: alias, nativeModel: nativeModel,
				provider: provider, protocol: protocol, operation: operation, surface: surface,
				labels: labels, toolName: toolName, connID: connID, skillID: skillID, agentID: agentID,
				memoryNamespace: memoryNamespace, memoryKey: memoryKey, memoryAction: memoryAction,
				accessPoint: accessPoint, principal: principal, callerKind: callerKind,
				groups: groups, groupProvider: groupProvider, rawArgs: rawArgs,
			})
			if err != nil {
				return err
			}
			var candidate *aiplex.AccessPolicy
			if candidateFile != "" {
				var p aiplex.AccessPolicy
				if _, err := readSpecEnvelope(candidateFile, cmd.InOrStdin(), &p, "policy", "spec"); err != nil {
					return usageError("read candidate policy: " + err.Error())
				}
				candidate = &p
			}
			dec, err := newClient().ExplainPolicy(cmd.Context(), aiplex.AccessPolicyExplainRequest{
				Input:     in,
				Candidate: candidate,
			})
			if err != nil {
				return fmt.Errorf("explain access policy: %w", err)
			}
			if usageMachineOutput() {
				usagePrint(dec)
				return nil
			}
			fmt.Printf("Decision: %s (allowed=%t evaluated=%d)\n", dec.Decision, dec.Allowed, dec.Evaluated)
			if dec.RequiresApproval {
				_, _ = fmt.Println("Requires Approval: true")
			}
			if dec.PolicyID != "" || dec.RuleID != "" {
				fmt.Printf("Policy:   %s  Rule: %s\n", dec.PolicyID, dec.RuleID)
			}
			if dec.Message != "" {
				fmt.Printf("Message:  %s\n", dec.Message)
			}
			if len(dec.AuditHits) > 0 {
				fmt.Printf("Audit hits: %d\n", len(dec.AuditHits))
			}
			if ms != nil {
				fmt.Println(ms.note("Groups"))
			}
			return nil
		},
	}
	bindDryRunFlags(cmd, &plane, &model, &alias, &nativeModel, &provider, &protocol, &operation, &surface, &toolName, &connID, &skillID, &agentID, &memoryNamespace, &memoryKey, &memoryAction, &accessPoint, &principal, &callerKind, &groupProvider, &rawArgs, &groups, &labels)
	cmd.Flags().StringVar(&candidateFile, "candidate", "", "Optional unsaved YAML/JSON candidate policy file")
	return cmd
}

func policiesProjectCmd() *cobra.Command {
	var (
		accessPoint, groupProvider, format string
		groups                             []string
		desktop                            bool
	)
	cmd := &cobra.Command{
		Use:     "project --access-point <ap> --group <name> [--group <name>...]",
		Short:   "Project effective per-group model allowlists (summary, claude-gateway, or antigravity)",
		Example: "  aiplex policies project --access-point ide --group interns\n  aiplex policies project --access-point ide --group interns --group eng --format claude-gateway",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if groupProvider != "" && len(groups) == 0 {
				return usageError("--group-provider applies to --group members", "Pass --group <name> or omit --group-provider")
			}
			if strings.TrimSpace(accessPoint) == "" {
				return usageError("--access-point is required")
			}
			if len(groups) == 0 {
				return usageError("--group is required")
			}
			c := newClient()
			ms, err := resolveMemberSource(cmd.Context(), c, groupProvider, "--group")
			if err != nil {
				return err
			}
			projections := make([]accesspolicy.GroupProjection, 0, len(groups))
			for _, g := range groups {
				if g == "" {
					return usageError("--group cannot be empty")
				}
				ref := ms.group(g)
				proj, err := c.ProjectPolicies(cmd.Context(), aiplex.AccessPolicyProjectRequest{
					AccessPointID: accessPoint,
					Group:         accesspolicy.GroupRef{Source: ref.Source, ID: ref.ID},
				})
				if err != nil {
					return fmt.Errorf("project policies for group %q: %w", g, err)
				}
				projections = append(projections, *proj)
			}

			switch format {
			case "claude-gateway":
				rules, warnings := clientplex.ProjectClaudeGatewayPolicies(projections, desktop)
				if usageMachineOutput() {
					usagePrint(map[string]any{"policies": rules, "warnings": warnings})
					return nil
				}
				raw, err := yaml.Marshal(map[string]any{"policies": rules})
				if err != nil {
					return err
				}
				fmt.Print(string(raw))
				for _, w := range warnings {
					fmt.Fprintf(os.Stderr, "warning: %s\n", w)
				}
				fmt.Println(ms.note("Groups"))
				return nil
			case "antigravity":
				var items []clientplex.AntigravityModelProjection
				for _, p := range projections {
					items = append(items, clientplex.ProjectAntigravityModels(p))
				}
				if usageMachineOutput() {
					if len(items) == 1 {
						usagePrint(items[0])
					} else {
						usagePrint(items)
					}
					return nil
				}
				for i, item := range items {
					fmt.Printf("Group %s: default=%s allowed=%s\n", projections[i].Group.ID, usageDash(item.DefaultModel), usageDash(strings.Join(item.AllowedModels, ",")))
					for _, w := range item.Warnings {
						fmt.Fprintf(os.Stderr, "warning: %s\n", w)
					}
				}
				fmt.Println(ms.note("Groups"))
				return nil
			case "summary", "":
				if usageMachineOutput() {
					if len(projections) == 1 {
						usagePrint(projections[0])
					} else {
						usagePrint(projections)
					}
					return nil
				}
				t := newTable(keyCol("GROUP"), col("MODEL"), col("STATUS"), col("CONDITIONAL"), wideCol("RULE"), wideCol("REASON"))
				for _, p := range projections {
					for _, m := range p.Allowed {
						modelName := m.Model.Alias
						if modelName == "" {
							modelName = m.Model.ID
						}
						t.add(p.Group.ID, modelName, "allowed", strconv.FormatBool(m.Conditional), usageDash(m.RuleID), usageDash(m.Reason))
					}
					for _, m := range p.Denied {
						modelName := m.Model.Alias
						if modelName == "" {
							modelName = m.Model.ID
						}
						t.add(p.Group.ID, modelName, "denied", strconv.FormatBool(m.Conditional), usageDash(m.RuleID), usageDash(m.Reason))
					}
				}
				t.render(os.Stdout)
				fmt.Println(ms.note("Groups"))
				return nil
			default:
				return usageError(fmt.Sprintf("unsupported --format %q (use summary, claude-gateway, or antigravity)", format))
			}
		},
	}
	cmd.Flags().StringVar(&accessPoint, "access-point", "", "Access point ID to project models from")
	cmd.Flags().StringSliceVar(&groups, "group", nil, "Group ID to project, repeatable")
	cmd.Flags().StringVar(&groupProvider, "group-provider", "", groupProviderHelp)
	cmd.Flags().StringVar(&format, "format", "summary", "Output format: summary, claude-gateway, or antigravity")
	cmd.Flags().BoolVar(&desktop, "desktop", false, "For claude-gateway format: include desktop settings marker on emitted policies")
	return cmd
}

func policiesTestCmd() *cobra.Command {
	var (
		plane, model, alias, nativeModel, provider, protocol, operation, surface string
		toolName, connID, skillID, agentID, accessPoint, principal, callerKind   string
		memoryNamespace, memoryKey, memoryAction                                 string
		groupProvider, rawArgs, policyFile                                       string
		groups, labels                                                           []string
	)
	cmd := &cobra.Command{
		Use:     "test <id>",
		Short:   "Dry-run one saved or inline access policy against synthetic request facts",
		Example: "  aiplex policies test interns-no-opus --model claude-opus-4-6 --group interns\n  aiplex policies test interns-no-opus -f draft.yaml --model claude-opus-4-6 --group interns",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if groupProvider != "" && len(groups) == 0 {
				return usageError("--group-provider applies to --group members", "Pass --group <name> or omit --group-provider")
			}
			in, ms, err := buildDryRunInput(cmd.Context(), newClient(), dryRunOpts{
				plane: plane, model: model, alias: alias, nativeModel: nativeModel,
				provider: provider, protocol: protocol, operation: operation, surface: surface,
				labels: labels, toolName: toolName, connID: connID, skillID: skillID, agentID: agentID,
				memoryNamespace: memoryNamespace, memoryKey: memoryKey, memoryAction: memoryAction,
				accessPoint: accessPoint, principal: principal, callerKind: callerKind,
				groups: groups, groupProvider: groupProvider, rawArgs: rawArgs,
			})
			if err != nil {
				return err
			}
			var pol *aiplex.AccessPolicy
			if policyFile != "" {
				var p aiplex.AccessPolicy
				if _, err := readSpecEnvelope(policyFile, cmd.InOrStdin(), &p, "policy", "spec"); err != nil {
					return usageError("read policy file: " + err.Error())
				}
				pol = &p
			}
			dec, err := newClient().TestPolicy(cmd.Context(), args[0], aiplex.AccessPolicyTestRequest{
				Policy: pol,
				Input:  in,
			})
			if err != nil {
				return fmt.Errorf("test access policy: %w", err)
			}
			if usageMachineOutput() {
				usagePrint(dec)
				return nil
			}
			fmt.Printf("Decision: %s (allowed=%t rule=%s reason=%s)\n", dec.Decision, dec.Allowed, usageDash(dec.RuleID), usageDash(dec.Reason))
			if dec.RequiresApproval {
				_, _ = fmt.Println("Requires Approval: true")
			}
			if dec.Message != "" {
				fmt.Printf("Message:  %s\n", dec.Message)
			}
			if ms != nil {
				fmt.Println(ms.note("Groups"))
			}
			return nil
		},
	}
	bindDryRunFlags(cmd, &plane, &model, &alias, &nativeModel, &provider, &protocol, &operation, &surface, &toolName, &connID, &skillID, &agentID, &memoryNamespace, &memoryKey, &memoryAction, &accessPoint, &principal, &callerKind, &groupProvider, &rawArgs, &groups, &labels)
	cmd.Flags().StringVarP(&policyFile, "file", "f", "", "Optional unsaved YAML/JSON policy file to evaluate instead of saved policy")
	return cmd
}

type dryRunOpts struct {
	plane, model, alias, nativeModel, provider, protocol, operation, surface string
	toolName, connID, skillID, agentID, accessPoint, principal, callerKind   string
	memoryNamespace, memoryKey, memoryAction                                 string
	groupProvider, rawArgs                                                   string
	groups, labels                                                           []string
}

func bindDryRunFlags(
	cmd *cobra.Command,
	plane, model, alias, nativeModel, provider, protocol, operation, surface *string,
	toolName, connID, skillID, agentID, memoryNamespace, memoryKey, memoryAction, accessPoint, principal, callerKind, groupProvider, rawArgs *string,
	groups, labels *[]string,
) {
	fl := cmd.Flags()
	fl.StringVar(plane, "plane", accesspolicy.PlaneModel, "Plane: model, tool, skill, agent, or memory")
	fl.StringVar(model, "model", "", "Canonical model ID")
	fl.StringVar(alias, "alias", "", "Access point model alias (defaults to --model if unset)")
	fl.StringVar(nativeModel, "native-model", "", "Upstream native model name")
	fl.StringVar(provider, "provider", "", "Provider ID")
	fl.StringVar(protocol, "protocol", "", "Wire protocol")
	fl.StringVar(operation, "operation", "", "Operation ID")
	fl.StringVar(surface, "surface", "", "Model surface ID")
	fl.StringSliceVar(labels, "label", nil, "Model labels as key=value, repeatable")
	fl.StringVar(toolName, "tool", "", "MCP tool name (tool plane)")
	fl.StringVar(connID, "connection", "", "MCP tool connection ID (tool plane)")
	fl.StringVar(skillID, "skill", "", "Skill ID (skill plane)")
	fl.StringVar(agentID, "agent", "", "Agent ID (agent plane)")
	fl.StringVar(memoryNamespace, "memory-namespace", "", "Memory namespace ID (memory plane)")
	fl.StringVar(memoryKey, "memory-key", "", "Memory entry key (memory plane)")
	fl.StringVar(memoryAction, "memory-action", "", "Memory operation, e.g. memory.get, memory.put, memory.list, memory.search, or memory.delete (memory plane)")
	fl.StringVar(accessPoint, "access-point", "", "Access point ID")
	fl.StringVar(principal, "principal", "", "Caller principal ID")
	fl.StringVar(callerKind, "caller-kind", "user", "Caller kind: user, agent, or client")
	fl.StringSliceVar(groups, "group", nil, "Verified caller group ID, repeatable")
	fl.StringVar(groupProvider, "group-provider", "", groupProviderHelp)
	fl.StringVar(rawArgs, "args", "", "Optional JSON arguments payload")
}

func buildDryRunInput(ctx context.Context, c *aiplex.Client, o dryRunOpts) (accesspolicy.EvalInput, *memberSource, error) {
	if !accesspolicy.ValidPlane(o.plane) {
		return accesspolicy.EvalInput{}, nil, usageError("invalid --plane %q (must be model, tool, skill, agent, or memory)", o.plane)
	}
	modelLabels, err := parseExactLabelFlags(o.labels)
	if err != nil {
		return accesspolicy.EvalInput{}, nil, usageError(err.Error())
	}
	caller := accesspolicy.Caller{
		Principal: o.principal,
		Subject:   o.principal,
		Kind:      o.callerKind,
	}
	var ms *memberSource
	if len(o.groups) > 0 {
		resolved, err := resolveMemberSource(ctx, c, o.groupProvider, "--group")
		if err != nil {
			return accesspolicy.EvalInput{}, nil, err
		}
		ms = &resolved
		caller.GroupsKnown = true
		caller.Groups = append([]string(nil), o.groups...)
		refs := make([]accesspolicy.GroupRef, 0, len(o.groups))
		for _, g := range o.groups {
			if g == "" {
				return accesspolicy.EvalInput{}, nil, usageError("--group cannot be empty")
			}
			r := resolved.group(g)
			refs = append(refs, accesspolicy.GroupRef{Source: r.Source, ID: r.ID})
		}
		caller.GroupRefs = refs
	}
	alias := o.alias
	if alias == "" {
		alias = o.model
	}
	var argsJSON json.RawMessage
	if strings.TrimSpace(o.rawArgs) != "" {
		if !json.Valid([]byte(o.rawArgs)) {
			return accesspolicy.EvalInput{}, nil, usageError("--args must be valid JSON")
		}
		argsJSON = json.RawMessage(o.rawArgs)
	}
	return accesspolicy.EvalInput{
		Plane:       o.plane,
		Now:         time.Now().UTC(),
		Caller:      caller,
		AccessPoint: accesspolicy.AccessPoint{ID: o.accessPoint},
		Model: accesspolicy.ModelFacts{
			ID:          o.model,
			Alias:       alias,
			NativeModel: o.nativeModel,
			Provider:    o.provider,
			Protocol:    o.protocol,
			Operation:   o.operation,
			SurfaceID:   o.surface,
			Labels:      modelLabels,
		},
		Surface: accesspolicy.SurfaceFacts{
			ID:       o.surface,
			Provider: o.provider,
			Protocol: o.protocol,
		},
		Tool: accesspolicy.ToolFacts{
			ConnectionID: o.connID,
			Name:         o.toolName,
		},
		Skill: accesspolicy.SkillFacts{
			ID:   o.skillID,
			Name: o.skillID,
		},
		Agent: accesspolicy.AgentFacts{
			ID:       o.agentID,
			Name:     o.agentID,
			Protocol: o.protocol,
		},
		Memory: accesspolicy.MemoryFacts{
			Namespace: o.memoryNamespace,
			Key:       o.memoryKey,
			Operation: o.memoryAction,
		},
		Args: argsJSON,
	}, ms, nil
}

func parsePolicyLabelFlags(flags []string) (map[string][]string, error) {
	if len(flags) == 0 {
		return nil, nil
	}
	out := make(map[string][]string, len(flags))
	for _, raw := range flags {
		k, v, ok := strings.Cut(raw, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("--label %q must be key=pattern", raw)
		}
		out[k] = append(out[k], v)
	}
	return out, nil
}

func parseExactLabelFlags(flags []string) (map[string]string, error) {
	if len(flags) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(flags))
	for _, raw := range flags {
		k, v, ok := strings.Cut(raw, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("--label %q must be key=value", raw)
		}
		out[k] = v
	}
	return out, nil
}

func defaultModelRuleID(effect string, models []string, labels map[string][]string) string {
	seed := "models"
	if len(models) > 0 {
		seed = models[0]
	} else {
		for k := range labels {
			seed = k
			break
		}
	}
	var b strings.Builder
	b.WriteString(effect)
	b.WriteByte('-')
	for _, r := range strings.ToLower(seed) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= 60 {
			break
		}
	}
	id := strings.Trim(b.String(), "-_")
	if id == "" {
		return effect + "-rule"
	}
	return id
}

func accessPolicyWriteError(cmd *cobra.Command, action, id string, err error) error {
	if aiplex.IsRevisionConflict(err) {
		return &cliError{
			msg:  fmt.Sprintf("%s: access policy %q was changed by someone else since it was read", action, id),
			code: exitConflict,
			err:  err,
			hints: []string{
				"Nothing was changed.",
				"See the current policy with: aiplex policies get " + id,
				rerunHint(cmd),
			},
		}
	}
	return fmt.Errorf("%s: %w", action, err)
}
