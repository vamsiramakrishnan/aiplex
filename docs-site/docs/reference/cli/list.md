---
title: aiplex list
sidebar_label: list
description: "List instances, agents, delegations or policy denials"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
List instances, agents, delegations or policy denials

Usage:
  aiplex list [flags]
  aiplex list [command]

Aliases:
  list, ls

Examples:
  aiplex list instances
  aiplex list denials

Available Commands:
  instances   List deployed instances
  agents      List OAuth agent registrations
  delegations List recent A2A delegations (same as: aiplex a2a delegations list)
  denials     List policy denials

Flags:
  -h, --help[=true|false]   help for list

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex list [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex list instances`

```text
List deployed instances

Usage:
  aiplex list instances [flags]

Aliases:
  instances, inst, i

Examples:
  aiplex list instances --plane mcplex

Flags:
  -h, --help[=true|false]    help for instances
  -p, --plane string         Filter by plane
      --sort-by string       Sort results by field (id, plane, status, owner)
  -w, --watch[=true|false]   Watch for changes (refresh every 5s)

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

### `aiplex list agents`

```text
List OAuth agent registrations

Usage:
  aiplex list agents [flags]

Aliases:
  agents, agent, a

Examples:
  aiplex list agents

Flags:
  -h, --help[=true|false]    help for agents
      --sort-by string       Sort results by field (client_id, name, status)
  -w, --watch[=true|false]   Watch for changes (refresh every 5s)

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

### `aiplex list delegations`

```text
List recent A2A delegations (same as: aiplex a2a delegations list)

Usage:
  aiplex list delegations [flags]

Aliases:
  delegations, del, d

Examples:
  aiplex list delegations

Flags:
      --agent string         Only delegations where this agent is the caller or callee
      --cursor string        Continue from the next_cursor of a previous page (pass --cursor '' for page 1 with a cursor)
  -h, --help[=true|false]    help for delegations
      --limit int            How many of the most recent to list (1-1000; the API's default is 50)
      --sort-by string       Sort results by field (id, caller, callee, status, task)
  -w, --watch[=true|false]   Watch for changes (refresh every 5s)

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

### `aiplex list denials`

```text
List recent authorization denials: those the gateway's authz sidecar reports
(when it is deployed and configured) and those the API records itself. Each row
has the trace id of the refused request when the caller sent a traceparent.
Denials are deployment-wide and need the admin role. Pass --cursor '' to start
cursor pagination and receive next_cursor for older pages.

Usage:
  aiplex list denials [flags]

Aliases:
  denials, deny

Examples:
  aiplex list denials

Flags:
      --cursor string        Continue from the next_cursor of a previous page (pass --cursor '' for page 1 with a cursor)
  -h, --help[=true|false]    help for denials
      --limit int            How many of the most recent to list (1-1000; the API's default is 50)
      --sort-by string       Sort results by field (id, plane, agent, action, time)
  -w, --watch[=true|false]   Watch for changes (refresh every 5s)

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

