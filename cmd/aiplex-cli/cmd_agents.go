package main

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func agentsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agents",
		Short: "Manage OAuth agent registrations (not shared, deployed or connected agents)",
		Long: `An OAuth agent registration is the OAuth client a workload signs in as: its
client ID, auth method, grant types and the most scopes it may ever request
(its ceiling). Registrations are deployment-wide, not tenant resources.
Registering one deploys, runs and shares nothing. "identity" binds a
registration to a cloud workload identity so it can sign in without a stored
secret. List them with "aiplex list agents" and show one with
"aiplex get agent <client-id>".

Other commands manage the other things called agents:

  aiplex a2a shared        shared agents: versioned agents you share and invoke
  aiplex a2a agents        deployed A2A agent instances
  aiplex a2a connections   agent connections: saved endpoints of cloud agents
  aiplex who agent         callers of kind agent and what each can reach

"user-scopes" reads and replaces the manual grants of one principal, by
principal ID (a person or a workload). It does not change a registration's
ceiling.`,
	}

	cmd.AddCommand(registerAgentCmd(), deleteAgentCmd(), grantScopesCmd(), userScopesCmd(), agentIdentityCmd())
	return cmd
}

func registerAgentCmd() *cobra.Command {
	var (
		displayName string
		description string
		authMethod  string
		grantTypes  []string
		scopes      []string
	)

	cmd := &cobra.Command{
		Use:   "register <client-id>",
		Short: "Create an OAuth agent registration: the OAuth client a workload signs in as",
		Long: `Register an AI agent as an OAuth client. This creates an
OAuth agent registration; it does not deploy, run or share an agent.

Examples:
  aiplex agents register tutor-agent --name "Tutor Agent" --auth client_credentials \
    --scopes mcp:tools:search,a2a:task:research,llm:model:gemini-2.5-flash`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()

			agent, err := c.RegisterAgent(cmd.Context(), &aiplex.RegisterAgentRequest{
				ClientID:      args[0],
				DisplayName:   displayName,
				Description:   description,
				AuthMethod:    authMethod,
				GrantTypes:    grantTypes,
				AllowedScopes: scopes,
			})
			if err != nil {
				return fmt.Errorf("register agent: %w", err)
			}

			if spStructured(cmd, agent) {
				return nil
			}

			fmt.Printf("Registered agent: %s\n", agent.ClientID)
			fmt.Printf("  Name:   %s\n", agent.DisplayName)
			fmt.Printf("  Auth:   %s\n", agent.AuthMethod)
			fmt.Printf("  Status: %s\n", agent.Status)
			if len(agent.AllowedScopes) > 0 {
				fmt.Printf("  Scopes: %s\n", strings.Join(agent.AllowedScopes, ", "))
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&displayName, "name", "n", "", "Display name")
	cmd.Flags().StringVar(&description, "description", "", "Description")
	cmd.Flags().StringVar(&authMethod, "auth", "client_credentials", "Auth method: client_credentials, authorization_code, device_code")
	cmd.Flags().StringSliceVar(&grantTypes, "grants", nil, "Grant types (default derives from --auth)")
	cmd.Flags().StringSliceVar(&scopes, "scopes", nil, "Scopes this agent may ever request")
	return cmd
}

func deleteAgentCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <client-id>",
		Short: "Delete an OAuth agent registration",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			if err := c.DeleteAgent(cmd.Context(), args[0]); err != nil {
				return fmt.Errorf("delete agent: %w", err)
			}
			fmt.Printf("Deleted agent: %s\n", args[0])
			return nil
		},
	}
}

func grantScopesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "permissions <client-id>",
		Short: "Show the scopes an OAuth agent registration may be granted, grouped by module",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			perms, err := c.GetAgentPermissions(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get permissions: %w", err)
			}

			if spStructured(cmd, perms) {
				return nil
			}

			fmt.Printf("Agent: %s\n", perms.AgentID)
			fmt.Println()
			for plane, scopes := range perms.Ceiling {
				fmt.Printf("  %s:\n", plane)
				for _, s := range scopes {
					desc := ""
					if s.Description != "" {
						desc = " — " + s.Description
					}
					fmt.Printf("    %s%s\n", s.Scope, desc)
				}
			}
			return nil
		},
	}
}

func userScopesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "user-scopes",
		Short: "Show or replace the manual scopes granted to a principal",
	}

	getCmd := &cobra.Command{
		Use:   "get <principal-id>",
		Short: "Get user scopes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			us, err := c.GetUserScopes(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get user scopes: %w", err)
			}

			if spStructured(cmd, us) {
				return nil
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Principal: %s (revision %d)\n", us.UserID, us.Revision)
			for plane, scopes := range us.ByPlane {
				fmt.Fprintf(out, "  %s:\n", plane)
				for _, s := range scopes {
					fmt.Fprintf(out, "    - %s\n", s)
				}
			}
			return nil
		},
	}

	var (
		scopes   []string
		expected uint64
	)
	setCmd := &cobra.Command{
		Use:   "set <principal-id>",
		Short: "Replace a user's scopes",
		Long: `Replaces the whole list of manual grants for a user (it does not add to it).

Without --expected-revision the CLI reads the current list and its revision,
prints on stderr which grants the write removes and adds, then replaces the list
at that revision. A grant someone else added or revoked after you last looked is
replaced as well. To write only if the list is still the one you read, pass the
revision that get prints:

  aiplex agents user-scopes get principal-0123abcd
  aiplex agents user-scopes set principal-0123abcd --scopes llm:model:mock-gpt --expected-revision 4

That revision is sent as given and a newer one is never read: if the list has
changed, nothing is written and the command exits with code 5.
--expected-revision 0 writes only if no grant list is stored for the user yet.

Being admitted by an access point does not grant model access. A model call
through an access point needs both of:

  llm:model:<model>          the model, for example llm:model:mock-gpt
  llm:surface:<surface>:*    the model surface that serves it, for example
                             llm:surface:local-models:*

The 403 a caller gets without them names the missing grants. Find the
principal ID with: aiplex whoami (as that caller), or aiplex dev token --user NAME.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			principal := args[0]
			var revision int64
			if cmd.Flags().Changed("expected-revision") {
				// Pinned: send the revision the caller gave, never a newer one.
				if expected > math.MaxInt64 {
					return usageError("--expected-revision is too large")
				}
				revision = int64(expected)
			} else {
				// Apply (docs/naming.md): read the current list and its
				// revision, say what the write changes, then write at it.
				current, err := c.GetUserScopes(cmd.Context(), principal)
				if err != nil {
					return fmt.Errorf("set user scopes: %w", err)
				}
				revision = current.Revision
				describeGrantReplacement(cmd.ErrOrStderr(), principal, current, scopes)
			}
			us, err := c.SetUserScopesAtRevision(cmd.Context(), principal, scopes, revision)
			if err != nil {
				return fmt.Errorf("set user scopes: %w", err)
			}

			if spStructured(cmd, us) {
				return nil
			}

			// A write at a positive revision replaced a stored list.
			verb := "Created"
			if revision > 0 {
				verb = "Replaced"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s grants for %s (revision %d)\n", verb, us.UserID, us.Revision)
			return nil
		},
	}
	setCmd.Flags().StringSliceVar(&scopes, "scopes", nil, "Scopes to set (comma separated); replaces the current list")
	setCmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Write only if the grants are still at this revision (from get); without it the current revision is read (0: only if none are stored)")
	setCmd.MarkFlagRequired("scopes")

	cmd.AddCommand(getCmd, setCmd)
	return cmd
}

// describeGrantReplacement says, before a write that was not given a revision,
// which of the grants read just now the write removes and which it adds. The
// write replaces the list as read, so a change made after the caller's own
// earlier read is replaced too; when the write changes anything, the last line
// says so and names the flag that pins a revision instead.
func describeGrantReplacement(w io.Writer, principal string, current *aiplex.UserScopes, desired []string) {
	removed, added, kept := diffGrants(current.Scopes, desired)
	if current.Revision == 0 {
		fmt.Fprintf(w, "Creating the grants of %s (none stored, read just now):\n", principal)
		for _, s := range added {
			fmt.Fprintf(w, "  add     %s\n", s)
		}
		return
	}
	fmt.Fprintf(w, "Replacing the grants of %s (revision %d, read just now):\n", principal, current.Revision)
	for _, s := range removed {
		fmt.Fprintf(w, "  remove  %s\n", s)
	}
	for _, s := range added {
		fmt.Fprintf(w, "  add     %s\n", s)
	}
	switch {
	case kept == 1:
		fmt.Fprintln(w, "  1 grant unchanged")
	case kept > 1:
		fmt.Fprintf(w, "  %d grants unchanged\n", kept)
	}
	if len(removed) == 0 && len(added) == 0 {
		fmt.Fprintln(w, "  nothing is added or removed")
		return
	}
	fmt.Fprintln(w, "A grant added or revoked since you last read the list is replaced too; --expected-revision writes only at the revision you read.")
}

// diffGrants compares the stored grants with the requested ones, ignoring
// order and repeats as the server does.
func diffGrants(current, desired []string) (removed, added []string, kept int) {
	have := make(map[string]bool, len(current))
	for _, s := range current {
		have[s] = true
	}
	want := make(map[string]bool, len(desired))
	for _, s := range desired {
		want[s] = true
	}
	for s := range have {
		if want[s] {
			kept++
		} else {
			removed = append(removed, s)
		}
	}
	for s := range want {
		if !have[s] {
			added = append(added, s)
		}
	}
	sort.Strings(removed)
	sort.Strings(added)
	return removed, added, kept
}
