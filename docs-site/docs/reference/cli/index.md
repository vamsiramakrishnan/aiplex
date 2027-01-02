---
title: CLI reference
sidebar_label: Overview
description: Every aiplex command, generated from the CLI's own help output.
---

## Commands

| Command | Purpose |
| --- | --- |
| [`aiplex agents`](./agents.md) | Manage OAuth agent registrations (not shared, deployed or connected agents) |
| [`aiplex a2a`](./a2a.md) | Invoke connected agents, discover A2A agents and inspect delegations |
| [`aiplex voice`](./voice.md) | Dictate a prompt or talk to Gemini Live through an access point |
| [`aiplex llm`](./llm.md) | Connect model providers (surfaces), and inspect routes, batches and capacity |
| [`aiplex mcp`](./mcp.md) | Connect MCP servers, list their tools and call them through the gateway |
| [`aiplex tools`](./tools.md) | Set a tool connection's credential type and which tools it allows |
| [`aiplex tool-auth`](./tool-auth.md) | Authorize a downstream tool for yourself (OAuth sign-in to the tool) |
| [`aiplex skills`](./skills.md) | Inspect skill servers and skill invocations |
| [`aiplex connect`](./connect.md) | Print an access point configuration for your coding harness or SDK |
| [`aiplex mdm`](./mdm.md) | Render zero-secret enterprise MDM bundles for developer fleets |
| [`aiplex fleet`](./fleet.md) | Fleet rollouts: stage an enrollment bundle across developer devices and see the evidence |
| [`aiplex clients`](./clients.md) | Register a coding harness or IDE and review its connection plan |
| [`aiplex dev`](./dev.md) | Start a local stack with a mock agent, models and MCP tools |
| [`aiplex join`](./join.md) | Connect Claude Code and Codex on this machine with the link you were sent |
| [`aiplex login`](./login.md) | Sign in to an AIPlex API and store the token for the current context |
| [`aiplex logout`](./logout.md) | Forget the stored token for the current context |
| [`aiplex auth`](./auth.md) | Credential helpers for tools that fetch a token by running a command |
| [`aiplex whoami`](./whoami.md) | Show which API and identity the CLI is using, and your roles |
| [`aiplex config`](./config.md) | Manage named contexts (API URL and credentials per environment) |
| [`aiplex ctx`](./ctx.md) | Switch to another context, or show the current one |
| [`aiplex doctor`](./doctor.md) | Diagnose your setup and say what to fix |
| [`aiplex health`](./health.md) | Check that the API and its components answer |
| [`aiplex version`](./version.md) | Show the CLI version, commit and whether the Console is built in |
| [`aiplex init`](./init.md) | Set up AIPlex on a Google Cloud project (guided) |
| [`aiplex quickstart`](./quickstart.md) | Deploy AIPlex and an example workload to Google Cloud |
| [`aiplex access-points`](./access-points.md) | Create and manage access points: one URL with identity, access and quota |
| [`aiplex policies`](./policies.md) | Access policies — group and context rules across models, tools, skills and agents |
| [`aiplex approvals`](./approvals.md) | Inspect and decide just-in-time step-up approval requests |
| [`aiplex who`](./who.md) | See every caller: how it signs in, what it can reach and its usage |
| [`aiplex identity`](./identity.md) | Let people sign in with your corporate identity provider |
| [`aiplex iam`](./iam.md) | Map identity-provider groups to roles (admin, deployer, viewer) with role bindings |
| [`aiplex tenants`](./tenants.md) | Manage tenants in a single- or multi-tenant deployment |
| [`aiplex usage`](./usage.md) | See what each request cost: records, totals and model prices |
| [`aiplex requests`](./requests.md) | Inspect managed request evidence |
| [`aiplex quota`](./quota.md) | Inspect quota policy, balances, loans and admission decisions |
| [`aiplex budgets`](./budgets.md) | Budgets: team and project limits above per-caller quota |
| [`aiplex sandboxes`](./sandboxes.md) | Check sandbox capacity, set limits and reconcile outstanding leases |
| [`aiplex hooks`](./hooks.md) | Request hooks — inspect, mask or refuse prompts, responses and tool calls |
| [`aiplex me`](./me.md) | Inspect your personal budgets, usage and top-up requests |
| [`aiplex top-ups`](./top-ups.md) | Review and decide self-service budget top-up requests |
| [`aiplex org`](./org.md) | Configure multi-tenant AIPlex organizations and Branchyard topologies |
| [`aiplex status`](./status.md) | Show a dashboard summary of the platform |
| [`aiplex resources`](./resources.md) | Low-level access to any resource kind (prefer the guided commands) |
| [`aiplex apply`](./apply.md) | Apply a declarative AIPlex configuration file |
| [`aiplex export`](./export.md) | Export tenant configuration as declarative JSON or YAML |
| [`aiplex import`](./import.md) | Restore a declarative tenant configuration bundle in dependency order |
| [`aiplex db`](./db.md) | Migrate AIPlex database state between SQLite and PostgreSQL |
| [`aiplex envoylite`](./envoylite.md) | Render standalone EnvoyLite or Envoy Gateway edge bundles |
| [`aiplex validate`](./validate.md) | Check an AIPlex configuration file without applying it |
| [`aiplex modules`](./modules.md) | List the modules this API has enabled |
| [`aiplex platform`](./platform.md) | Deploy, inspect or destroy the AIPlex platform on Google Cloud |
| [`aiplex upgrade`](./upgrade.md) | Upgrade a deployed AIPlex platform |
| [`aiplex infra`](./infra.md) | Review, execute and inspect saved infrastructure plans |
| [`aiplex native`](./native.md) | Read and apply native cloud governance plans |
| [`aiplex catalog`](./catalog.md) | Browse templates you can deploy |
| [`aiplex marketplace`](./marketplace.md) | Browse shared skills, tools, agents, models and memory namespaces and inspect usage analytics |
| [`aiplex memory`](./memory.md) | Manage governed MemPlex namespaces, entries and search |
| [`aiplex attestations`](./attestations.md) | Record, inspect and offline-verify workspace snapshot attestations |
| [`aiplex deploy`](./deploy.md) | Deploy an instance from a catalog template |
| [`aiplex undeploy`](./undeploy.md) | Remove a deployed instance |
| [`aiplex list`](./list.md) | List instances, agents, delegations or policy denials |
| [`aiplex get`](./get.md) | Show one instance, agent or delegation |
| [`aiplex logs`](./logs.md) | Stream logs from a deployed instance |
| [`aiplex runs`](./runs.md) | Inspect and operate agent runs |
| [`aiplex audit`](./audit.md) | Inspect, export and cryptographically verify tenant audit logs |
| [`aiplex alerts`](./alerts.md) | Manage alert webhooks and inspect supported alert event types |
| [`aiplex egress`](./egress.md) | Evaluate and settle outbound proxy egress callouts |
| [`aiplex serve`](./serve.md) | Run the AIPlex API server |
| [`aiplex console`](./console.md) | Serve the Console locally against the current context |
| [`aiplex tui`](./tui.md) | Open an interactive terminal dashboard |
| [`aiplex inspection`](./inspection.md) | Inspect managed content inspection capabilities |

## Global flags

```text
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
  -h, --help[=true|false]       help for aiplex
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)
```

## Root help

```text
Set AI quotas once. Use them across providers.

Use one control plane for managed and self-hosted AI. Route calls to
models, MCP tools and agents. Keep provider keys on the server and
trace usage to each caller.

Give a team $500 a month, a developer 100 requests an hour and a CI agent
10 calls a minute. Limits apply to calls routed through AIPlex.

Try a one-request limit locally with mock services. The second call should
fail with QUOTA_BUDGET_EXHAUSTED while the team still has quota.

  aiplex dev --detach --quota --no-default-origins
  aiplex budgets create personal --user developer@localhost --unit requests --amount 1 --window rolling --hours 1
  aiplex dev try
  aiplex dev try
  aiplex budgets status personal
  aiplex budgets status dev-team-daily
  aiplex dev stop

Usage:
  aiplex [command]

Agents:
  agents        Manage OAuth agent registrations (not shared, deployed or connected agents)
  a2a           Invoke connected agents, discover A2A agents and inspect delegations

Models:
  voice         Dictate a prompt or talk to Gemini Live through an access point
  llm           Connect model providers (surfaces), and inspect routes, batches and capacity

Tools:
  mcp           Connect MCP servers, list their tools and call them through the gateway
  tools         Set a tool connection's credential type and which tools it allows
  tool-auth     Authorize a downstream tool for yourself (OAuth sign-in to the tool)
  skills        Inspect skill servers and skill invocations

Harnesses:
  connect       Print an access point configuration for your coding harness or SDK
  mdm           Render zero-secret enterprise MDM bundles for developer fleets
  fleet         Fleet rollouts: stage an enrollment bundle across developer devices and see the evidence
  clients       Register a coding harness or IDE and review its connection plan

Get started:
  dev           Start a local stack with a mock agent, models and MCP tools
  join          Connect Claude Code and Codex on this machine with the link you were sent
  login         Sign in to an AIPlex API and store the token for the current context
  logout        Forget the stored token for the current context
  auth          Credential helpers for tools that fetch a token by running a command
  whoami        Show which API and identity the CLI is using, and your roles
  config        Manage named contexts (API URL and credentials per environment)
  ctx           Switch to another context, or show the current one
  doctor        Diagnose your setup and say what to fix
  health        Check that the API and its components answer
  version       Show the CLI version, commit and whether the Console is built in
  init          Set up AIPlex on a Google Cloud project (guided)
  quickstart    Deploy AIPlex and an example workload to Google Cloud

Access and identity:
  access-points Create and manage access points: one URL with identity, access and quota
  policies      Access policies — group and context rules across models, tools, skills and agents
  approvals     Inspect and decide just-in-time step-up approval requests
  who           See every caller: how it signs in, what it can reach and its usage
  identity      Let people sign in with your corporate identity provider
  iam           Map identity-provider groups to roles (admin, deployer, viewer) with role bindings
  tenants       Manage tenants in a single- or multi-tenant deployment

Usage and quota:
  usage         See what each request cost: records, totals and model prices
  requests      Inspect managed request evidence
  quota         Inspect quota policy, balances, loans and admission decisions
  budgets       Budgets: team and project limits above per-caller quota
  sandboxes     Check sandbox capacity, set limits and reconcile outstanding leases
  hooks         Request hooks — inspect, mask or refuse prompts, responses and tool calls
  me            Inspect your personal budgets, usage and top-up requests
  top-ups       Review and decide self-service budget top-up requests

Operate:
  org           Configure multi-tenant AIPlex organizations and Branchyard topologies
  status        Show a dashboard summary of the platform
  resources     Low-level access to any resource kind (prefer the guided commands)
  apply         Apply a declarative AIPlex configuration file
  export        Export tenant configuration as declarative JSON or YAML
  import        Restore a declarative tenant configuration bundle in dependency order
  db            Migrate AIPlex database state between SQLite and PostgreSQL
  envoylite     Render standalone EnvoyLite or Envoy Gateway edge bundles
  validate      Check an AIPlex configuration file without applying it
  modules       List the modules this API has enabled
  platform      Deploy, inspect or destroy the AIPlex platform on Google Cloud
  upgrade       Upgrade a deployed AIPlex platform
  infra         Review, execute and inspect saved infrastructure plans
  native        Read and apply native cloud governance plans
  catalog       Browse templates you can deploy
  marketplace   Browse shared skills, tools, agents, models and memory namespaces and inspect usage analytics
  memory        Manage governed MemPlex namespaces, entries and search
  attestations  Record, inspect and offline-verify workspace snapshot attestations
  deploy        Deploy an instance from a catalog template
  undeploy      Remove a deployed instance
  list          List instances, agents, delegations or policy denials
  get           Show one instance, agent or delegation
  logs          Stream logs from a deployed instance
  runs          Inspect and operate agent runs
  audit         Inspect, export and cryptographically verify tenant audit logs
  alerts        Manage alert webhooks and inspect supported alert event types
  egress        Evaluate and settle outbound proxy egress callouts
  serve         Run the AIPlex API server
  console       Serve the Console locally against the current context
  tui           Open an interactive terminal dashboard
  inspection    Inspect managed content inspection capabilities

Additional Commands:
  completion    Print a shell completion script (commands, flags and resource ids)
  help          Help about any command

Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
  -h, --help[=true|false]       help for aiplex
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.
