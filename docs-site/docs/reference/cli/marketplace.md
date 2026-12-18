---
title: aiplex marketplace
sidebar_label: marketplace
description: "Browse shared skills, tools, agents, models and memory namespaces and inspect usage analytics"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Discover sanitized, sharing-authorized and policy-filtered skills, tool
connections, agents, models and memory namespaces in the tenant marketplace, and
inspect authoritative managed usage, latency, cost and version deltas.

Unknown trust scores, sample counts, adoption counts, success rates, latencies
and partial or mixed-currency costs are shown as "unknown", never as zero.

Usage:
  aiplex marketplace [flags]
  aiplex marketplace [command]

Examples:
  aiplex marketplace list
  aiplex marketplace list --plane skill --min-trust-tier trusted
  aiplex marketplace list --plane memory
  aiplex marketplace analytics --since 7d -o wide

Available Commands:
  list        Browse and filter shared skills, tool connections, agents, models and memory namespaces
  analytics   Show usage, latency, cost and version deltas for skills, tools, agents and models

Flags:
  -h, --help[=true|false]   help for marketplace

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex marketplace [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex marketplace list`

```text
List sanitized, sharing-authorized and policy-filtered marketplace assets across
skills, tool connections, agents, models and memory namespaces.

Unknown trust scores, sample counts, distinct principal counts, workforce user
counts and distinct group counts are shown as "unknown", never as zero.

Usage:
  aiplex marketplace list [flags]

Aliases:
  list, ls

Examples:
  aiplex marketplace list
  aiplex marketplace list --plane skill --min-trust-tier emerging --query review
  aiplex marketplace list --plane model -o wide
  aiplex marketplace list --tag env=prod --visibility tenant -o wide
  aiplex marketplace list --limit 20 --offset 20 -o json

Flags:
  -h, --help[=true|false]                 help for list
      --include-unadmitted[=true|false]   Include quarantined or policy-unadmitted assets (operators only)
      --limit int                         Page size, 1 to 200 (default 50)
      --min-trust-tier string             Minimum trust tier: unverified, emerging, trusted or verified
      --offset int                        Zero-based pagination offset
      --plane string                      Filter by plane: skill, tool, agent, model or memory
      --query string                      Substring match on ID, name, description or capabilities
      --tag string                        Filter by tag (key=value, key:value or tag key)
      --visibility string                 Filter by visibility: private, shared or tenant

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex marketplace analytics`

```text
Report authoritative managed usage, success rates, p50/p95 latencies, costs and
version deltas across marketplace skills, tool connections, agents and models.

Unknown success rates, latencies, reported counts and partial or mixed-currency
costs are shown as "unknown", never as zero. Pass --include-reported to show a
separate advisory reported count alongside authoritative managed metrics.

Usage:
  aiplex marketplace analytics [flags]

Examples:
  aiplex marketplace analytics
  aiplex marketplace analytics --plane skill --since 7d
  aiplex marketplace analytics --plane model --since 7d
  aiplex marketplace analytics --resource-id code-review --include-reported -o wide
  aiplex marketplace analytics --since 24h --limit 50 -o json

Flags:
  -h, --help[=true|false]               help for analytics
      --include-reported[=true|false]   Include separate advisory client-reported counts
      --limit int                       Max rows to return, 1 to 200 (default 50)
      --plane string                    Filter by plane: skill, tool, agent, model or memory
      --resource-id string              Filter by skill, tool connection, agent, model or memory namespace ID
      --since string                    Start of window: duration like 24h, 7d, or an RFC3339 time
      --until string                    End of window (exclusive): duration ago like 1h, or an RFC3339 time

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

