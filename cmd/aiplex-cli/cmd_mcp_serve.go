package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/mcpserve"
)

func mcpServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Run a read-only MCP server on stdio that lets a coding agent inspect AIPlex",
		Long: `Serves the Model Context Protocol on stdin and stdout. Point an MCP client
(Claude Code, Codex, Gemini CLI, Antigravity) at the command "aiplex mcp serve".

Tools, all read-only and made with your own token and context:
  whoami                  principal, delegated actor, OAuth client, tenant, roles and scopes
  list_access_points      cursor-paginated access points visible to you (operator or caller-scoped)
  get_connect_config      what "aiplex connect" prints, for an access point and client
  list_models             the models an access point offers
  list_model_surfaces     cursor-paginated saved LLM model surfaces (operators)
  list_tool_connections   cursor-paginated saved MCP tool connections (operators)
  usage_summary           totals of your own usage (including cache_hit_ratio and uncached_input_tokens)
  usage_records           a bounded page of your own usage records
  get_usage_record        full detail of one usage record (budget_ids, attempts, hooks, tool_policy_rule)
  get_usage_config        deployment usage settings, including allowed tag keys (e.g. by_dag, by_branch)
  budget_status           spent, reserved, remaining and window for one budget
  list_budgets            list tenant budgets (operators; members call budget_status directly)
  my_budgets              your effective direct budgets, current window headroom, and active top-ups
  my_usage                your own usage broken down by model, billing tier, workflow loop, and window
  list_top_up_requests    budget top-up requests visible to you (filterable by status, principal_id, budget_id)
  list_shared_skills      shared skills visible to you with trust summaries
  get_skill_trust         earned trust summary for a shared skill version or digest
  list_shared_agents      shared agents visible to you with trust summaries
  get_agent_trust         earned trust summary for a shared agent or access-point agent
  list_access_policies    saved access policies across models, tools, skills, and agents (operators)
  explain_access_policy   dry-run access policy evaluation without mutating state (operators)
  list_policy_denials     cursor-paginated recorded policy denials
  search_marketplace      search the marketplace catalog across skills, tools, agents, and models
  marketplace_analytics   managed usage, success rate, latency, cost, and version deltas
  list_audit_events       cursor-paginated tenant audit log (operators; fails closed when unavailable)
  list_alert_webhooks     configured alert webhooks and revisions (operators; secret references only)
  list_runs               paginated execution runs with scan/truncation metadata
  get_run                 projected summary for one execution run
  list_tenants            registered tenants (admins) or your verified tenant
  list_delegations        cursor-paginated reported A2A delegation history

Resources (read-only JSON snapshots):
  aiplex://whoami         signed-in caller identity and tenant posture
  aiplex://access-points  first page of visible access points
  aiplex://marketplace    tenant-scoped marketplace catalog

Nothing is changed through this server. Errors carry the API's message and next
steps; the token is never included. Diagnostics go to stderr, never to stdout.`,
		Example: "  claude mcp add aiplex -- aiplex mcp serve\n  codex mcp add aiplex -- aiplex mcp serve\n  aiplex --context prod mcp serve",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t := resolveTarget()
			s := &mcpserve.Server{Client: newClient(), Version: version, Log: os.Stderr}
			if t.Token != "" {
				s.Secrets = []string{t.Token}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			if err := s.Serve(ctx, os.Stdin, os.Stdout); err != nil && ctx.Err() == nil {
				return fmt.Errorf("mcp serve: %w", err)
			}
			return nil
		},
	}
}

// helperToken is the token a client's helper hands over: one that works now.
func helperToken() (string, error) {
	t := resolveTarget()
	switch {
	case t.Token == "":
		return "", newCLIError(exitAuth, "no access token: not signed in", "Sign in with: aiplex login", "or export AIPLEX_TOKEN")
	case t.RenewErr != nil:
		return "", renewalError(t)
	case !t.ExpiresAt.IsZero() && time.Now().After(t.ExpiresAt):
		return "", newCLIError(exitAuth, "the access token has expired", "Sign in again with: aiplex login")
	}
	return t.Token, nil
}

func authCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "auth",
		Short:   "Credential helpers for tools that fetch a token by running a command",
		Example: "  aiplex auth print-token",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "print-token",
		Short: "Print the access token this CLI would use, for a client's credential helper",
		Long: `Prints the current access token on stdout and nothing else, so a client can run
it as a credential helper: Claude Code's apiKeyHelper and Codex's
model_providers.<id>.auth.command do. "aiplex connect --write --token-helper"
configures exactly that, so the token never has to be written into a file.

The token comes from --token, AIPLEX_TOKEN or the current context, refreshed
when it is about to expire. Exits 3 when there is none or it has expired.
Treat the output as a secret.`,
		Example: "  aiplex auth print-token\n  aiplex --context prod auth print-token",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			tok, err := helperToken()
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), tok)
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "print-headers",
		Short: "Print the Authorization header as JSON, for a client's MCP headers helper",
		Long: `Prints {"Authorization": "Bearer <token>"} with the token of "aiplex auth
print-token" and nothing else. Claude Code runs it as the headersHelper of an
MCP server, and Codex as its http_headers_helper. "aiplex join" and
"aiplex connect --write --token-helper" configure exactly that.

Exits 3 when there is no token or it has expired. Treat the output as a secret.`,
		Example: "  aiplex auth print-headers\n  aiplex --context prod auth print-headers",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			tok, err := helperToken()
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"Authorization": "Bearer " + tok})
		},
	})
	cmd.AddCommand(authTokenProxyCmd())
	return cmd
}
