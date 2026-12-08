# AGENTS.md

Instructions for a coding agent, whatever harness it runs in. Two jobs: onboard a machine to AIPlex, and work in this repository.

## Onboard this machine to AIPlex

AIPlex connects agents, models, tools and harnesses. Configure your harness to call models and tools through a team access point (`/ap/<id>/...`). Use `aiplex a2a invoke` to call a connected agent. Follow the steps below to configure this machine.

1. Check the CLI is installed:

   ```bash
   aiplex version
   ```

   If it is missing, build it from this repository with `make build` (the binary is `bin/aiplex`), or ask the user. Do not install software without asking.

2. Pick an AIPlex. For a local one with mock models and no cloud account (add `--quota-tariff` to test shared USD budgets across seeded mock models and tools):

   ```bash
   aiplex dev --detach
   eval "$(aiplex dev env)"
   ```

   The access point is `local`. For a remote one, create a context and sign in (the user approves in a browser; never ask for a token in chat):

   ```bash
   aiplex config set-context prod --url https://aiplex.example.com
   aiplex login --context prod
   ```

3. Write the harness's own configuration. Supported `--write` clients are `claude-code`, `codex`, `gemini-cli`, `antigravity` and `branchyard`. Preview, then write:

   ```bash
   aiplex connect local --client claude-code --write --dry-run
   aiplex connect local --client claude-code --write
   ```

   It shows a diff, asks for confirmation (`--yes` when there is no terminal, only after the user agreed), backs up the original under `~/.aiplex/connect-backups`, merges rather than replaces, and refuses a file that is not valid JSON or TOML. It never writes a token value. Whatever it lists under "Still to do by hand" is shell environment the user must set, usually the access token. Undo with `aiplex connect --undo --client claude-code`. For `antigravity`, `--write` writes only its MCP server list (`aiplex mcp serve`); its model settings are print-only. For `branchyard`, `--write` merges `[models.backends]`, `[[models.routes]]`, optional `[models.telemetry]` (`--with-telemetry aiplex`), and optional `[skills]` (`--with-skills`) into `./branchyard.toml`, `~/.config/branchyard/config.toml` (`--scope user`), or `--file PATH`, with `--token-helper` (`auth = "token-proxy"`) or `--auth turn-token --audience <url>`. For multi-tenant organizations, use `aiplex tenants` and `aiplex org init|validate|apply|render-branchyard`. For infrastructure operations via [Anvil](docs/anvil-deployment-provider.md), use `aiplex infra`. `--with-telemetry aiplex` points the client's OpenTelemetry export at this deployment's receiver.

4. For the local mock stack, make one managed request and inspect its matching ledger entry:

   ```bash
   aiplex dev try
   ```

   On a remote deployment, use the configuration printed by `aiplex connect` to make the intended call, then find it with `aiplex usage records --request-id <X-Aiplex-Request-Id>`. Group spend and prompt-cache efficiency by workflow tags with `aiplex usage summary --by tag:by_dag --since 7d -o wide`.

5. Optional: give the agent read-only tools for inspecting AIPlex itself. `aiplex mcp serve` is a stdio MCP server exposing `whoami`, `list_access_points`, `get_connect_config`, `list_models`, `usage_summary`, `usage_records`, `get_usage_record`, `get_usage_config`, `budget_status`, `list_budgets`, `list_access_policies`, `explain_access_policy`, `list_shared_skills`, `get_skill_trust`, `list_shared_agents` and `get_agent_trust`. Wire it up with the Claude Code plugin in `integrations/claude-code`, the Gemini CLI extension in `integrations/gemini-cli`, `aiplex connect local --client antigravity --write`, or `codex mcp add aiplex -- aiplex mcp serve`.

A missing token count, price, cost, `cache_hit_ratio`, `uncached_input_tokens`, `success_rate`, `wilson_lower_bound`, `trust_score` or `distinct_groups` is unknown, not zero. Report it that way.

## Work in this repository

Read `CLAUDE.md` first; its conventions are binding and are not repeated here (fail closed, secrets are references, tenant comes from the verified identity, every new route needs a policy entry, docs change with behaviour).

```bash
make build
go build ./... && go vet ./...
go test ./... -count=1
```

The code is the source of truth. `docs/` holds the verified guides.
