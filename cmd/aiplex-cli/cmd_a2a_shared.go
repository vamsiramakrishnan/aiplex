package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// What a shared-agent version does when it is invoked, and what it only
// declares. The API reads delegate_connection_id at run time and invokes that
// connection on the managed path; tool_refs and subagent_refs are validated and
// stored with the version but nothing reads them when the agent runs.
const (
	delegateFlagHelp    = "Saved agent-connection ID this agent invokes when run (a managed invocation; records no delegation history)"
	toolRefFlagHelp     = "MCP tool name, stored with the version as a descriptive reference; not called at run time (repeatable)"
	subagentRefFlagHelp = "Shared agent ID, stored with the version as a descriptive reference (checked for cycles); not called or spawned at run time (repeatable)"

	sharedAgentRunNote = `With --model the version calls that model
through an access point. With --delegate it instead sends one managed invocation
to that saved agent connection, which the invoking caller must be allowed to
invoke. That is an invocation, not a delegation record: it records no
delegation history. A manifest with delegation.children runs its digest-pinned
shared agents in order through the same access point.

--tool-ref and --subagent-ref are descriptive references stored with the
version and shown by 'aiplex a2a shared get' as declared. Nothing calls those
tools or spawns those agents at run time, so no grant, budget or trust check
applies to them.`
)

func a2aSharedCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "shared",
		Short: "Create, share, fork, invoke and govern reusable agents",
		Example: `  aiplex a2a shared list
  aiplex a2a shared create pr-reviewer --model mock-gpt --instructions 'Review diffs carefully.' --visibility shared
  aiplex a2a shared invoke pr-reviewer --access-point local --input 'Review this patch'`,
	}
	cmd.AddCommand(
		a2aSharedCreateCmd(),
		a2aSharedListCmd(),
		a2aSharedGetCmd(),
		a2aSharedPublishCmd(),
		a2aSharedShareCmd(),
		a2aSharedForkCmd(),
		a2aSharedInvokeCmd(),
		a2aSharedTrustCmd(),
		a2aSharedAttestCmd(),
		a2aSharedQuarantineCmd(),
	)
	return cmd
}

// parseSkillPinFlag parses <skill-id>[@<version>][#<sha256:...>][|<min-tier>].
func parseSkillPins(specs []string) ([]aiplex.SkillPin, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	out := make([]aiplex.SkillPin, 0, len(specs))
	for _, raw := range specs {
		rest := strings.TrimSpace(raw)
		if rest == "" {
			return nil, usageError("empty --skill-pin value")
		}
		var pin aiplex.SkillPin
		if i := strings.Index(rest, "|"); i >= 0 {
			pin.MinTrustTier = strings.TrimSpace(rest[i+1:])
			rest = rest[:i]
			if r, ok := trust.TierRank(pin.MinTrustTier); !ok || r < 0 {
				return nil, usageError(fmt.Sprintf("invalid skill pin trust tier %q", pin.MinTrustTier))
			}
		}
		if i := strings.Index(rest, "#"); i >= 0 {
			pin.Digest = strings.TrimSpace(rest[i+1:])
			rest = rest[:i]
		}
		if i := strings.Index(rest, "@"); i >= 0 {
			pin.Version = strings.TrimSpace(rest[i+1:])
			rest = rest[:i]
		}
		pin.SkillID = strings.TrimSpace(rest)
		if pin.SkillID == "" {
			return nil, usageError(fmt.Sprintf("invalid --skill-pin %q: missing skill ID", raw))
		}
		out = append(out, pin)
	}
	return out, nil
}

func a2aSharedCreateCmd() *cobra.Command {
	var (
		file, name, desc, instructions, model, delegateConn string
		version, notes, visibility, ownerGroup, accessPoint string
		skillPins, toolRefs, subagentRefs, grants, tags     []string
		maxTokens                                           int
	)
	cmd := &cobra.Command{
		Use:   "create [<id>] (-f <manifest> | --model <model> | --delegate <connection>)",
		Short: "Create a shared agent and publish its initial immutable version",
		Long:  "Creates a shared agent and publishes its first immutable version.\n\n" + sharedAgentRunNote,
		Example: `  aiplex a2a shared create pr-reviewer --model mock-gpt --instructions 'Review Go diffs.' --skill-pin 'go-review@1.0.0|emerging'
  aiplex a2a shared create -f shared-agent.yaml`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var in aiplex.CreateSharedAgentInput
			if file != "" {
				if err := spReadManifest(file, cmd.InOrStdin(), 1<<20, &in); err != nil {
					return fmt.Errorf("read shared agent manifest: %w", err)
				}
				if len(args) == 1 {
					in.ID = args[0]
				}
			} else {
				if len(args) != 1 {
					return usageError("missing <id>", "Example: aiplex a2a shared create pr-reviewer --model mock-gpt --instructions 'Review diffs.'")
				}
				in.ID = args[0]
			}
			if name != "" {
				in.Spec.Name = name
			} else if in.Spec.Name == "" {
				in.Spec.Name = in.ID
			}
			if desc != "" {
				in.Spec.Description = desc
			}
			if instructions != "" {
				in.Spec.Instructions = instructions
			}
			if model != "" {
				in.Spec.Model = model
			}
			if delegateConn != "" {
				in.Spec.DelegateConnectionID = delegateConn
			}
			if maxTokens > 0 {
				in.Spec.MaxTokens = maxTokens
			}
			if len(skillPins) > 0 {
				pins, err := parseSkillPins(skillPins)
				if err != nil {
					return err
				}
				in.Spec.SkillRefs = pins
			}
			if len(toolRefs) > 0 {
				in.Spec.ToolRefs = toolRefs
			}
			if len(subagentRefs) > 0 {
				in.Spec.SubagentRefs = subagentRefs
			}
			if len(tags) > 0 {
				tagMap, err := parseKeyValueTags(tags)
				if err != nil {
					return err
				}
				in.Spec.Tags = tagMap
			}
			if in.Spec.Model == "" && in.Spec.DelegateConnectionID == "" && in.Spec.Delegation == nil {
				return usageError("specify --model <model>, --delegate <connection>, or -f <manifest>")
			}
			if version != "" {
				in.Version = version
			}
			if notes != "" {
				in.Notes = notes
			}
			if accessPoint != "" {
				in.AccessPoint = accessPoint
				if in.Spec.AccessPointID == "" {
					in.Spec.AccessPointID = accessPoint
				}
			}
			if visibility != "" {
				vis, err := parseShareVisibility(visibility)
				if err != nil {
					return err
				}
				in.Visibility = vis
			}
			if ownerGroup != "" {
				in.Owner.Group = ownerGroup
			}
			if len(grants) > 0 {
				parsedGrants, err := parseShareGrants(grants)
				if err != nil {
					return err
				}
				in.Grants = parsedGrants
			}
			created, err := newClient().CreateSharedAgent(cmd.Context(), in)
			if err != nil {
				return a2aErr("create shared agent", err)
			}
			if spStructured(cmd, created) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created shared agent %s (version %s, digest %s, visibility %s, tier %s)\n",
				created.ID, created.LatestVersion, created.LatestDigest, created.Visibility, spDash(created.Trust.Tier))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&file, "file", "f", "", "Shared agent manifest file (JSON or YAML)")
	fl.StringVar(&name, "name", "", "Display name (defaults to <id>)")
	fl.StringVar(&desc, "description", "", "Short description")
	fl.StringVar(&instructions, "instructions", "", "System prompt / instructions for model-backed execution")
	fl.StringVar(&model, "model", "", "Model reference served by an access point")
	fl.StringVar(&delegateConn, "delegate", "", delegateFlagHelp)
	fl.IntVar(&maxTokens, "max-tokens", 0, "Maximum output tokens")
	fl.StringArrayVar(&skillPins, "skill-pin", nil, "Pin a skill as <id>[@<version>][#<sha256:...>][|<min-tier>] (repeatable)")
	fl.StringArrayVar(&toolRefs, "tool-ref", nil, toolRefFlagHelp)
	fl.StringArrayVar(&subagentRefs, "subagent-ref", nil, subagentRefFlagHelp)
	fl.StringArrayVar(&tags, "tag", nil, "Spec tag key=value (repeatable)")
	fl.StringVar(&version, "version", "", "Initial version label (default 1.0.0)")
	fl.StringVar(&notes, "notes", "", "Release notes")
	fl.StringVar(&visibility, "visibility", "", "Visibility: private, shared or tenant")
	fl.StringVar(&ownerGroup, "owner-group", "", "Owning workforce group")
	fl.StringArrayVar(&grants, "grant", nil, "Share grant <kind>:<subject>:<verbs> (repeatable)")
	fl.StringVar(&accessPoint, "access-point", "", "Publish through an access point")
	return cmd
}

func a2aSharedListCmd() *cobra.Command {
	var (
		accessPoint, owner, ownerGroup, createdByKind, visibility, minTrustTier, query string
		tags                                                                           []string
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List shared agents visible to you and their earned trust tiers",
		Example: `  aiplex a2a shared list
  aiplex a2a shared list --access-point local --min-trust-tier emerging -o wide
  aiplex a2a shared list -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if minTrustTier != "" {
				if r, ok := trust.TierRank(minTrustTier); !ok || r < 0 {
					return usageError("invalid --min-trust-tier: must be unverified, emerging, trusted or verified")
				}
			}
			tagMap, err := parseKeyValueTags(tags)
			if err != nil {
				return err
			}
			agents, err := newClient().ListSharedAgents(cmd.Context(), aiplex.ListSharedAgentsOptions{
				AccessPoint:   accessPoint,
				Owner:         owner,
				OwnerGroup:    ownerGroup,
				CreatedByKind: createdByKind,
				Visibility:    visibility,
				MinTrustTier:  minTrustTier,
				Query:         query,
				Tags:          tagMap,
			})
			if err != nil {
				return a2aErr("list shared agents", err)
			}
			if spStructured(cmd, agents) {
				return nil
			}
			if len(agents) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No shared agents match.")
				return nil
			}
			t := newTable(
				keyCol("ID"), col("VERSION"), col("VISIBILITY"), idCol("OWNER"),
				col("TRUST TIER"), col("USES"), col("SUCCESS RATE"),
				wideCol("WILSON LB"), wideCol("SCORE"), wideCol("DIGEST").trunc(truncMiddle),
			)
			for _, a := range agents {
				t.add(
					a.ID,
					spDash(a.LatestVersion),
					string(a.Visibility),
					formatResourceOwner(a.Owner),
					spDash(a.Trust.Tier),
					strconv.FormatInt(a.Trust.TotalManagedUses, 10),
					formatTrustRatio(a.Trust.SuccessRate),
					formatTrustRatio(a.Trust.WilsonLowerBound),
					formatTrustScore(a.Trust.TrustScore),
					spDash(a.LatestDigest),
				)
			}
			t.render(cmd.OutOrStdout())
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&accessPoint, "access-point", "", "Discover through an access point (/ap/<id>/agents)")
	fl.StringVar(&owner, "owner", "", "Filter by owner principal ID")
	fl.StringVar(&ownerGroup, "owner-group", "", "Filter by owner group")
	fl.StringVar(&createdByKind, "created-by-kind", "", "Filter by creator kind: user, agent or client")
	fl.StringVar(&visibility, "visibility", "", "Filter by visibility: private, shared or tenant")
	fl.StringVar(&minTrustTier, "min-trust-tier", "", "Minimum trust tier: unverified, emerging, trusted or verified")
	fl.StringVar(&query, "query", "", "Substring match on ID, name or description")
	fl.StringArrayVar(&tags, "tag", nil, "Match metadata tag key=value (repeatable)")
	return cmd
}

func a2aSharedGetCmd() *cobra.Command {
	var accessPoint string
	cmd := &cobra.Command{
		Use:     "get <id>",
		Short:   "Show metadata, spec, versions, sharing grants and trust for one shared agent",
		Example: "  aiplex a2a shared get pr-reviewer\n  aiplex a2a shared get pr-reviewer -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ag, err := newClient().GetSharedAgent(cmd.Context(), args[0], accessPoint)
			if err != nil {
				return a2aErr("get shared agent", err)
			}
			if spStructured(cmd, ag) {
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Shared agent %s (revision %d)\n", ag.ID, ag.Revision)
			fmt.Fprintf(out, "  Name:           %s\n", spDash(ag.Name))
			fmt.Fprintf(out, "  Description:    %s\n", spDash(ag.Description))
			fmt.Fprintf(out, "  Owner:          %s\n", formatResourceOwner(ag.Owner))
			fmt.Fprintf(out, "  Visibility:     %s\n", spDash(string(ag.Visibility)))
			fmt.Fprintf(out, "  Latest version: %s (%s)\n", spDash(ag.LatestVersion), spDash(ag.LatestDigest))
			if ag.Spec != nil {
				if ag.Spec.Model != "" {
					fmt.Fprintf(out, "  Model:          %s\n", ag.Spec.Model)
				}
				if ag.Spec.DelegateConnectionID != "" {
					fmt.Fprintf(out, "  Invokes:        agent connection %s when run (managed invocation; records no delegation history)\n", ag.Spec.DelegateConnectionID)
				}
				if ag.Spec.Delegation != nil {
					for _, child := range ag.Spec.Delegation.Children {
						fmt.Fprintf(out, "  Invokes child:  %s %s\n", child.AgentID, child.Digest)
					}
				}
				if len(ag.Spec.SkillRefs) > 0 {
					fmt.Fprintln(out, "  Pinned skills:")
					for _, sp := range ag.Spec.SkillRefs {
						fmt.Fprintf(out, "    - %s (version=%s digest=%s min_tier=%s)\n",
							sp.SkillID, spDash(sp.Version), spDash(sp.Digest), spDash(sp.MinTrustTier))
					}
				}
				if len(ag.Spec.ToolRefs) > 0 {
					fmt.Fprintf(out, "  Tool refs:      %s (declared, not executed: no tool is called at run time)\n", strings.Join(ag.Spec.ToolRefs, ", "))
				}
				if len(ag.Spec.SubagentRefs) > 0 {
					fmt.Fprintf(out, "  Subagent refs:  %s (declared, not executed: no agent is spawned at run time)\n", strings.Join(ag.Spec.SubagentRefs, ", "))
				}
			}
			if ag.Provenance.ForkedFrom != nil {
				ff := ag.Provenance.ForkedFrom
				fmt.Fprintf(out, "  Forked from:    %s@%s (%s)\n", ff.ResourceID, ff.Version, ff.Digest)
			}
			fmt.Fprintln(out, "  Trust:")
			writeTrustSummary(out, "    ", ag.Trust)
			return nil
		},
	}
	cmd.Flags().StringVar(&accessPoint, "access-point", "", "Inspect through an access point")
	return cmd
}

func a2aSharedPublishCmd() *cobra.Command {
	var (
		file, name, desc, instructions, model, delegateConn, version, notes, accessPoint string
		skillPins, toolRefs, subagentRefs                                                []string
		revision                                                                         uint64
	)
	cmd := &cobra.Command{
		Use:     "publish <id> (-f <manifest> | --model <model> | --delegate <connection>) --version <ver>",
		Short:   "Publish a new immutable version of a shared agent",
		Long:    "Publishes a new immutable version of a shared agent.\n\n" + sharedAgentRunNote,
		Example: "  aiplex a2a shared publish pr-reviewer --model mock-gpt --instructions 'Updated prompt.' --version 1.1.0",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var in aiplex.PublishSharedAgentVersionInput
			if file != "" {
				if err := spReadManifest(file, cmd.InOrStdin(), 1<<20, &in); err != nil {
					return fmt.Errorf("read shared agent manifest: %w", err)
				}
			}
			if name != "" {
				in.Spec.Name = name
			} else if in.Spec.Name == "" {
				in.Spec.Name = args[0]
			}
			if desc != "" {
				in.Spec.Description = desc
			}
			if instructions != "" {
				in.Spec.Instructions = instructions
			}
			if model != "" {
				in.Spec.Model = model
			}
			if delegateConn != "" {
				in.Spec.DelegateConnectionID = delegateConn
			}
			if len(skillPins) > 0 {
				pins, err := parseSkillPins(skillPins)
				if err != nil {
					return err
				}
				in.Spec.SkillRefs = pins
			}
			if len(toolRefs) > 0 {
				in.Spec.ToolRefs = toolRefs
			}
			if len(subagentRefs) > 0 {
				in.Spec.SubagentRefs = subagentRefs
			}
			if in.Spec.Model == "" && in.Spec.DelegateConnectionID == "" && in.Spec.Delegation == nil {
				return usageError("specify --model <model>, --delegate <connection>, or -f <manifest>")
			}
			in.Version = version
			in.Notes = notes
			in.ExpectedRevision = revision
			in.AccessPoint = accessPoint
			res, err := newClient().PublishSharedAgentVersion(cmd.Context(), args[0], in)
			if err != nil {
				return a2aErr("publish shared agent version", err)
			}
			if spStructured(cmd, res) {
				return nil
			}
			ver, dig := res.LatestVersion, res.LatestDigest
			if res.PublishedVersion != nil {
				ver, dig = res.PublishedVersion.Version, res.PublishedVersion.Digest
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Published shared agent %s@%s (digest %s, tier %s)\n", res.ID, ver, dig, spDash(res.Trust.Tier))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&file, "file", "f", "", "Shared agent spec manifest (JSON or YAML)")
	fl.StringVar(&name, "name", "", "Display name")
	fl.StringVar(&desc, "description", "", "Description")
	fl.StringVar(&instructions, "instructions", "", "System prompt / instructions")
	fl.StringVar(&model, "model", "", "Model reference")
	fl.StringVar(&delegateConn, "delegate", "", delegateFlagHelp)
	fl.StringArrayVar(&skillPins, "skill-pin", nil, "Pin a skill as <id>[@<version>][#<sha256:...>][|<min-tier>] (repeatable)")
	fl.StringArrayVar(&toolRefs, "tool-ref", nil, toolRefFlagHelp)
	fl.StringArrayVar(&subagentRefs, "subagent-ref", nil, subagentRefFlagHelp)
	fl.StringVar(&version, "version", "", "New immutable version label (required)")
	fl.StringVar(&notes, "notes", "", "Release notes")
	fl.Uint64Var(&revision, "revision", 0, "Expected current revision (If-Match)")
	fl.StringVar(&accessPoint, "access-point", "", "Publish through an access point")
	_ = cmd.MarkFlagRequired("version")
	return cmd
}

func a2aSharedShareCmd() *cobra.Command {
	var (
		visibility, ownerGroup, ownerPrincipal, accessPoint string
		grants                                              []string
		clearGrants                                         bool
		revision                                            uint64
	)
	cmd := &cobra.Command{
		Use:   "share <id> [--visibility private|shared|tenant] [--grant <kind>:<subject>:<verbs> ...]",
		Short: "Update visibility, grants or ownership on a shared agent",
		Example: `  aiplex a2a shared share pr-reviewer --visibility shared --grant group:eng:read,invoke
  aiplex a2a shared share pr-reviewer --visibility tenant --clear-grants`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(grants) > 0 && clearGrants {
				return usageError("use --grant or --clear-grants, not both")
			}
			vis, err := parseShareVisibility(visibility)
			if err != nil {
				return err
			}
			parsedGrants, err := parseShareGrants(grants)
			if err != nil {
				return err
			}
			c := newClient()
			current, err := c.GetSharedAgent(cmd.Context(), args[0], accessPoint)
			if err != nil {
				return a2aErr("read shared agent", err)
			}
			if vis == "" {
				vis = current.Visibility
			}
			nextGrants := current.Grants
			if clearGrants {
				nextGrants = []aiplex.ResourceGrant{}
			} else if len(parsedGrants) > 0 {
				nextGrants = parsedGrants
			}
			rev := revision
			if rev == 0 {
				rev = current.Revision
			}
			in := aiplex.UpdateSharesInput{
				AccessPoint:      accessPoint,
				ExpectedRevision: rev,
				Visibility:       vis,
				Grants:           nextGrants,
			}
			if ownerGroup != "" || ownerPrincipal != "" {
				owner := current.Owner
				if ownerGroup != "" {
					owner.Group = ownerGroup
				}
				if ownerPrincipal != "" {
					owner.PrincipalID = ownerPrincipal
				}
				in.Owner = &owner
			}
			updated, err := c.UpdateSharedAgentShares(cmd.Context(), args[0], in)
			if err != nil {
				return a2aErr("share shared agent", err)
			}
			if spStructured(cmd, updated) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Updated sharing on shared agent %s (revision %d): visibility=%s grants=%d owner=%s\n",
				updated.ID, updated.Revision, updated.Visibility, len(updated.Grants), formatResourceOwner(updated.Owner))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&visibility, "visibility", "", "Visibility: private, shared or tenant")
	fl.StringArrayVar(&grants, "grant", nil, "Replace grants with <kind>:<subject>:<verbs> (repeatable)")
	fl.BoolVar(&clearGrants, "clear-grants", false, "Remove all explicit grants")
	fl.StringVar(&ownerGroup, "owner-group", "", "Set owning workforce group")
	fl.StringVar(&ownerPrincipal, "owner-principal", "", "Transfer owning principal ID")
	fl.Uint64Var(&revision, "revision", 0, "Expected revision (defaults to current revision)")
	fl.StringVar(&accessPoint, "access-point", "", "Update through an access point")
	return cmd
}

func a2aSharedForkCmd() *cobra.Command {
	var sourceVer, version, name, desc, visibility, ownerGroup, accessPoint string
	cmd := &cobra.Command{
		Use:     "fork <source-id> <new-id>",
		Short:   "Fork an authorized shared agent version into your ownership with lineage provenance",
		Example: "  aiplex a2a shared fork pr-reviewer my-reviewer --visibility private",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			vis, err := parseShareVisibility(visibility)
			if err != nil {
				return err
			}
			in := aiplex.ForkResourceInput{
				AccessPoint:    accessPoint,
				NewID:          args[1],
				NewName:        name,
				Description:    desc,
				SourceVersion:  sourceVer,
				InitialVersion: version,
				Visibility:     vis,
			}
			if ownerGroup != "" {
				in.Owner.Group = ownerGroup
			}
			forked, err := newClient().ForkSharedAgent(cmd.Context(), args[0], in)
			if err != nil {
				return a2aErr("fork shared agent", err)
			}
			if spStructured(cmd, forked) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Forked shared agent %s -> %s@%s (digest %s, tier %s)\n",
				args[0], forked.ID, forked.LatestVersion, forked.LatestDigest, spDash(forked.Trust.Tier))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&sourceVer, "source-version", "", "Source version to fork (default latest)")
	fl.StringVar(&version, "version", "", "Initial version on the fork (default 1.0.0)")
	fl.StringVar(&name, "name", "", "Name for the forked agent")
	fl.StringVar(&desc, "description", "", "Description override")
	fl.StringVar(&visibility, "visibility", "", "Visibility on the fork: private (default), shared or tenant")
	fl.StringVar(&ownerGroup, "owner-group", "", "Owning workforce group")
	fl.StringVar(&accessPoint, "access-point", "", "Fork through an access point")
	return cmd
}

func a2aSharedInvokeCmd() *cobra.Command {
	var input, payload, payloadFile, operation, session, version, digest, accessPoint string
	cmd := &cobra.Command{
		Use:   "invoke <id> (--input <text> | --payload '<json>' | --payload-file <file>|-)",
		Short: "Invoke a shared agent with pinned skills and trust policy enforcement",
		Example: `  aiplex a2a shared invoke pr-reviewer --access-point local --input 'Check this diff'
  aiplex a2a shared invoke pr-reviewer --input 'Check this diff' -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rawPayload, err := a2aPayload(cmd, payload, payloadFile)
			if err != nil {
				return err
			}
			if strings.TrimSpace(input) == "" && len(rawPayload) == 0 {
				return usageError("give --input <text>, --payload '<json>' or --payload-file <file>")
			}
			res, err := newClient().InvokeSharedAgent(cmd.Context(), args[0], aiplex.SharedAgentInvokeInput{
				AccessPoint: accessPoint,
				Input:       input,
				Operation:   operation,
				Payload:     rawPayload,
				SessionID:   session,
				Version:     version,
				Digest:      digest,
			})
			if err != nil {
				var apiErr *aiplex.Error
				if errors.As(err, &apiErr) && apiErr.Details["delegation_run_id"] != nil {
					code := exitError
					switch apiErr.StatusCode {
					case 401, 403:
						code = exitAuth
					case 409, 412, 428:
						code = exitConflict
					case 400, 422:
						code = exitUsage
					}
					return &cliError{code: code, msg: "invoke shared agent " + args[0] + ": " + apiErr.Code + ": " + apiErr.Message, err: err,
						hints: []string{"Earlier children may have completed. Inspect the root request and its children before running the agent again.", checkEarlierWork(apiErr.RequestID)}}
				}
				return a2aErr("invoke shared agent "+args[0], err)
			}
			if spStructured(cmd, res) {
				return nil
			}
			out := cmd.OutOrStdout()
			if res.Output != "" {
				fmt.Fprintln(out, res.Output)
			} else if len(res.Response) > 0 {
				fmt.Fprintln(out, string(res.Response))
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&input, "input", "", "Prompt text sent to the shared agent")
	fl.StringVar(&payload, "payload", "", "JSON payload (for versions that invoke an agent connection, --delegate)")
	fl.StringVar(&payloadFile, "payload-file", "", "Read JSON payload from file or - for stdin")
	fl.StringVar(&operation, "operation", "", "Operation for versions that invoke an agent connection (--delegate; default invoke)")
	fl.StringVar(&session, "session", "", "Optional session ID")
	fl.StringVar(&version, "version", "", "Immutable version to invoke (default latest)")
	fl.StringVar(&digest, "digest", "", "Expected canonical sha256:... digest")
	fl.StringVar(&accessPoint, "access-point", "", "Invoke through an access point")
	return cmd
}

func a2aSharedTrustCmd() *cobra.Command {
	var version, digest, accessPoint string
	cmd := &cobra.Command{
		Use:     "trust <id>",
		Short:   "Show the earned trust tier, Wilson lower bound and telemetry breakdown for a shared agent",
		Example: "  aiplex a2a shared trust pr-reviewer\n  aiplex a2a shared trust pr-reviewer -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			summary, err := newClient().GetSharedAgentTrust(cmd.Context(), args[0], aiplex.TrustTargetQuery{
				AccessPoint: accessPoint,
				Version:     version,
				Digest:      digest,
			})
			if err != nil {
				return a2aErr("get shared agent trust", err)
			}
			if spStructured(cmd, summary) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Trust for shared agent %s:\n", args[0])
			writeTrustSummary(cmd.OutOrStdout(), "  ", *summary)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&version, "version", "", "Inspect trust for a specific version")
	fl.StringVar(&digest, "digest", "", "Inspect trust for a specific sha256:... digest")
	fl.StringVar(&accessPoint, "access-point", "", "Inspect through an access point")
	return cmd
}

func a2aSharedAttestCmd() *cobra.Command {
	var version, digest, notes string
	var revoke bool
	cmd := &cobra.Command{
		Use:   "attest <id> [--version <ver>] [--notes <text>] [--revoke]",
		Short: "Attest a shared agent version to the verified trust tier or revoke an attestation (admins)",
		Example: `  aiplex a2a shared attest pr-reviewer --version 1.0.0 --notes 'Security approved'
  aiplex a2a shared attest pr-reviewer --version 1.0.0 --revoke`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			if revoke {
				summary, err := c.RevokeSharedAgentAttestation(cmd.Context(), args[0], aiplex.TrustTargetQuery{
					Version: version,
					Digest:  digest,
				})
				if err != nil {
					return a2aErr("revoke shared agent attestation", err)
				}
				if spStructured(cmd, summary) {
					return nil
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Revoked attestation on shared agent %s (current tier: %s)\n", args[0], spDash(summary.Tier))
				return nil
			}
			res, err := c.AttestSharedAgent(cmd.Context(), args[0], aiplex.TrustGovernanceInput{
				Version: version,
				Digest:  digest,
				Notes:   notes,
			})
			if err != nil {
				return a2aErr("attest shared agent", err)
			}
			if spStructured(cmd, res) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Attested shared agent %s (%s) -> tier %s\n", args[0], res.Trust.Digest, spDash(res.Trust.Tier))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&version, "version", "", "Agent version to attest or revoke (default latest)")
	fl.StringVar(&digest, "digest", "", "Exact sha256:... digest to attest or revoke")
	fl.StringVar(&notes, "notes", "", "Audit notes")
	fl.BoolVar(&revoke, "revoke", false, "Revoke an existing attestation")
	return cmd
}

func a2aSharedQuarantineCmd() *cobra.Command {
	var version, digest, reason string
	var clear, allVersions bool
	cmd := &cobra.Command{
		Use:   "quarantine <id> [--reason <text>] [--all-versions] [--clear]",
		Short: "Quarantine a shared agent digest or clear an active quarantine (operators)",
		Example: `  aiplex a2a shared quarantine pr-reviewer --reason 'Unexpected tool calls'
  aiplex a2a shared quarantine pr-reviewer --clear --reason 'Reviewed and cleared'`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in := aiplex.TrustGovernanceInput{
				Version:     version,
				Digest:      digest,
				Reason:      reason,
				AllVersions: allVersions,
			}
			c := newClient()
			if clear {
				res, err := c.ClearSharedAgentQuarantine(cmd.Context(), args[0], in)
				if err != nil {
					return a2aErr("clear shared agent quarantine", err)
				}
				if spStructured(cmd, res) {
					return nil
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Cleared quarantine on shared agent %s (current tier: %s)\n", args[0], spDash(res.Trust.Tier))
				return nil
			}
			res, err := c.QuarantineSharedAgent(cmd.Context(), args[0], in)
			if err != nil {
				return a2aErr("quarantine shared agent", err)
			}
			if spStructured(cmd, res) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Quarantined shared agent %s (%s): %s\n", args[0], spDash(res.Quarantine.Digest), spDash(res.Quarantine.Reason))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&version, "version", "", "Agent version to quarantine or clear (default latest)")
	fl.StringVar(&digest, "digest", "", "Exact sha256:... digest to quarantine or clear")
	fl.StringVar(&reason, "reason", "", "Reason recorded on the quarantine entry")
	fl.BoolVar(&allVersions, "all-versions", false, "Apply across all versions of the shared agent")
	fl.BoolVar(&clear, "clear", false, "Clear manual or automatic quarantine")
	return cmd
}

func a2aConnShareCmd() *cobra.Command {
	var (
		visibility, ownerGroup, ownerPrincipal string
		grants                                 []string
		clearGrants                            bool
		revision                               uint64
	)
	cmd := &cobra.Command{
		Use:   "share <id> [--visibility private|shared|tenant] [--grant <kind>:<subject>:<verbs> ...]",
		Short: "Configure sharing grants and visibility on a saved agent connection (operators)",
		Example: `  aiplex a2a connections share bedrock --visibility shared --grant group:eng:read,invoke
  aiplex a2a connections share bedrock --visibility tenant --clear-grants`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(grants) > 0 && clearGrants {
				return usageError("use --grant or --clear-grants, not both")
			}
			vis, err := parseShareVisibility(visibility)
			if err != nil {
				return err
			}
			if vis == "" {
				vis = sharing.VisibilityShared
			}
			parsedGrants, err := parseShareGrants(grants)
			if err != nil {
				return err
			}
			if clearGrants {
				parsedGrants = []aiplex.ResourceGrant{}
			}
			in := aiplex.UpdateSharesInput{
				ExpectedRevision: revision,
				Visibility:       vis,
				Grants:           parsedGrants,
			}
			if ownerGroup != "" || ownerPrincipal != "" {
				in.Owner = &aiplex.ResourceOwner{
					PrincipalID: ownerPrincipal,
					Group:       ownerGroup,
				}
			}
			res, err := newClient().UpdateAgentConnectionShares(cmd.Context(), args[0], in)
			if err != nil {
				return a2aErr("share agent connection", err)
			}
			if spStructured(cmd, res) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Updated sharing on agent connection %s (revision %d): visibility=%s grants=%d\n",
				res.ConnectionID, res.Revision, res.Visibility, len(res.Grants))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&visibility, "visibility", "", "Visibility: private, shared or tenant")
	fl.StringArrayVar(&grants, "grant", nil, "Share grant <kind>:<subject>:<verbs> (repeatable)")
	fl.BoolVar(&clearGrants, "clear-grants", false, "Remove all explicit grants")
	fl.StringVar(&ownerGroup, "owner-group", "", "Owning workforce group")
	fl.StringVar(&ownerPrincipal, "owner-principal", "", "Owning principal ID")
	fl.Uint64Var(&revision, "revision", 0, "Expected ACL revision (If-Match)")
	return cmd
}

func a2aConnTrustCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "trust <id>",
		Short:   "Show the earned trust summary for a saved agent connection",
		Example: "  aiplex a2a connections trust bedrock\n  aiplex a2a connections trust bedrock -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			summary, err := newClient().GetAgentConnectionTrust(cmd.Context(), args[0])
			if err != nil {
				return a2aErr("get agent connection trust", err)
			}
			if spStructured(cmd, summary) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Trust for agent connection %s:\n", args[0])
			writeTrustSummary(cmd.OutOrStdout(), "  ", *summary)
			return nil
		},
	}
}
