# AGENTS.md

Instructions for a coding agent, whatever harness it runs in. Two jobs: onboard a machine to AIPlex, and work in this repository.

## Onboard this machine to AIPlex

AIPlex connects agents, models, tools and harnesses. Configure your harness to call models and tools through a team access point (`/ap/<id>/...`). Use `aiplex a2a invoke` to call a connected agent. Follow the steps below to configure this machine.

1. Check the CLI is installed:

   ```bash
   aiplex version
   ```

   If it is missing, build it from this repository with `make build` (the binary is `bin/aiplex`), or ask the user. Do not install software without asking.

2. Pick an AIPlex. For a local one with mock models and no cloud account (add `--quota` for request-count budgets or `--quota-tariff` to test shared USD budgets across seeded mock model surfaces, tool connections, and `a2aplex:local-agent`):

   ```bash
   aiplex dev --detach
   eval "$(aiplex dev env)"
   ```

   The full-plex `aiplex dev` stack seeds home tenant `development`, access point `local`, mock model surfaces (`local-models` for `mock-gpt`, `local-models-b`, `local-messages`, `local-responses`, `local-gemini`, plus failover alias `mock-gpt-ha`), tool connections (`local-tools` and `local-tools-keyed`), agent connection `local-agent`, shared skill `dev-repo-audit`, shared agent `dev-local-assistant`, audit-mode access policy `dev-audit-destructive-tools`, ClientPlex registration `dev-cli`, and (with `--quota` or `--quota-tariff`) budget `dev-team-daily`. For a remote one, create a context and sign in (the user approves in a browser; never ask for a token in chat):

   ```bash
   aiplex config set-context prod --url https://aiplex.example.com
   aiplex login --context prod
   ```

3. Run `aiplex connect` to discover installed clients and visible access points. Confirm the deployment with `aiplex config check` and `aiplex doctor --client`. Supported `--write` clients are `claude-code`, `codex`, `gemini-cli`, `antigravity` and `branchyard`. Preview, then write:

   ```bash
   aiplex connect local --client claude-code --write --dry-run
   aiplex connect local --client claude-code --write
   aiplex connect local --client claude-code --check
   ```

   It shows a diff, asks for confirmation (`--yes` when there is no terminal, only after the user agreed), backs up the original under `~/.aiplex/connect-backups`, merges rather than replaces, and refuses a file that is not valid JSON or TOML. It never writes a token value. Whatever it lists under "Still to do by hand" is shell environment the user must set, usually the access token. Undo with `aiplex connect --undo --client claude-code`. For `antigravity`, `--write` writes only its MCP server list (`aiplex mcp serve`); its model settings are print-only. For `branchyard`, `--write` merges `[models.backends]`, `[[models.routes]]`, optional `[models.telemetry]` (`--with-telemetry aiplex`), and optional `[skills]` (`--with-skills`) into `./branchyard.toml`, `~/.config/branchyard/config.toml` (`--scope user`), or `--file PATH`, with `--token-helper` (`auth = "token-proxy"`) or `--auth turn-token --audience <url>`. For multi-tenant organizations, use `aiplex tenants` and `aiplex org init|validate|apply|render-branchyard`. For infrastructure operations via [Anvil](docs/anvil-deployment-provider.md), use `aiplex infra`. `--with-telemetry aiplex` points the client's OpenTelemetry export at this deployment's receiver.

4. On the local mock stack, check the primary route and fallback before making one managed request. Simulation uses the signed-in administrator's grants and spends no quota. `dev try` sends a mock request and reads its ledger entry.

   ```bash
   aiplex access-points simulate local --model mock-gpt-ha --expect eligible
   aiplex dev try
   ```

   On a remote deployment, use the configuration printed by `aiplex connect` to make the intended call, then find it with `aiplex usage records --request-id <X-Aiplex-Request-Id>`. Group spend and prompt-cache efficiency by workflow tags with `aiplex usage summary --by tag:by_dag --since 7d -o wide`. Use `aiplex audit` (`list`, `export`, `checkpoint`, `verify`), `aiplex approvals`, `aiplex memory`, `aiplex attestations`, `aiplex alerts` (`events`, `list`, `get`, `apply`, `delete`, `test`), and `aiplex egress` (`evaluate`, `settle`) to inspect verifiable tenant audit logs, decide JIT step-up elevation requests, manage MemPlex namespaces, inspect workspace snapshot attestations, manage alert webhooks, and test outbound proxy egress callouts. Inspect your own budgets, usage, and top-up requests with `aiplex me` (`budgets`, `usage`, `top-up-request`, `top-up-requests`), review team top-ups with `aiplex top-ups` (`list`, `approve`, `reject`), run idempotent bulk quota adjustments with `aiplex budgets bulk-adjust`, and manage FinOps reporting with `aiplex usage export`, `aiplex usage discounts`, and `aiplex usage licensed-seats`.

5. Optional: give the agent read-only tools for inspecting AIPlex itself. `aiplex mcp serve` is a stdio MCP server exposing 34 read-only tools (`whoami`, `list_access_points`, `get_connect_config`, `list_models`, `budget_status`, `list_budgets`, `my_budgets`, `my_usage`, `list_top_up_requests`, `get_usage_record`, `get_usage_config`, `usage_summary`, `usage_records`, `list_shared_skills`, `get_skill_trust`, `list_shared_agents`, `get_agent_trust`, `list_access_policies`, `explain_access_policy`, `search_marketplace`, `marketplace_analytics`, `list_audit_events`, `get_audit_checkpoint`, `list_approvals`, `list_memory_namespaces`, `list_workspace_attestations`, `list_alert_webhooks`, `list_runs`, `get_run`, `list_tenants`, `list_tool_connections`, `list_delegations`, `list_model_surfaces`, and `list_policy_denials`) and 3 read-only snapshot resources (`aiplex://whoami`, `aiplex://access-points`, and `aiplex://marketplace`). Wire it up with the Claude Code plugin in `integrations/claude-code`, the Gemini CLI extension in `integrations/gemini-cli`, `aiplex connect local --client antigravity --write`, or `codex mcp add aiplex -- aiplex mcp serve`.

A missing token count, price, cost, `cache_hit_ratio`, `uncached_input_tokens`, `success_rate`, `wilson_lower_bound`, `trust_score`, `distinct_groups`, or run outcome is unknown, not zero. Report it that way.

## Work in this repository

Read `CLAUDE.md` first; its conventions are binding and are not repeated here (fail closed, secrets are references, tenant comes from the verified identity, every new route needs a policy entry, docs change with behaviour).

```bash
make build
go build ./... && go vet ./...
go test ./... -count=1
```

The code is the source of truth. `docs/` holds the verified guides.
