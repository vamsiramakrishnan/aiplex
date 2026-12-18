---
title: aiplex me
sidebar_label: me
description: "Inspect your personal budgets, usage and top-up requests"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Inspect your own budget headroom, personal usage breakdown, and
self-service budget top-up requests as the signed-in caller.

Usage:
  aiplex me [flags]
  aiplex me [command]

Examples:
  aiplex me budgets
  aiplex me usage --bucket day --since 7d
  aiplex me top-up-requests --status pending
  aiplex me top-up-request --budget eng-seat --amount 25.00 --justification "release sprint"

Available Commands:
  budgets         Show your effective budgets, headroom and active top-ups
  usage           Show your personal usage grouped by model, tier, workflow loop and window
  top-up-request  Submit a self-service budget top-up request
  top-up-requests List your self-service budget top-up requests

Flags:
  -h, --help[=true|false]   help for me

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex me [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex me budgets`

```text
Show your effective budgets, headroom and active top-ups

Usage:
  aiplex me budgets [flags]

Examples:
  aiplex me budgets
  aiplex me budgets -o json

Flags:
  -h, --help[=true|false]   help for budgets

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

### `aiplex me usage`

```text
Show your personal usage grouped by model, tier, workflow loop and window

Usage:
  aiplex me usage [flags]

Examples:
  aiplex me usage --since 7d --bucket day
  aiplex me usage --billing-tier standard --workflow-loop coding --since 24h -o json

Flags:
      --billing-tier string          Filter by billing tier
      --bucket string                Time bucket: hour or day
  -h, --help[=true|false]            help for usage
      --merge-sources[=true|false]   Merge managed and reported sources (--merge-sources=false keeps them separate)
      --model string                 Filter by model ID
      --provider string              Filter by provider ID
      --since string                 Start of window: duration like 24h, 7d, or an RFC3339 time
      --source string                Filter by source: managed, reported or egress_callout
      --until string                 End of window (exclusive): duration ago like 1h, or an RFC3339 time
      --workflow-loop string         Filter by workflow loop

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

### `aiplex me top-up-request`

```text
Submit a self-service budget top-up request

Usage:
  aiplex me top-up-request [flags]

Examples:
  aiplex me top-up-request --budget eng-seat --amount 25.00 --justification "migration sprint" --survey team=platform

Flags:
      --amount string          Requested top-up amount (required)
      --budget string          Budget ID to request a top-up for (required)
  -h, --help[=true|false]      help for top-up-request
      --justification string   Reason for requesting additional headroom (required)
      --survey stringArray     Survey answer in key=value form (repeatable)
      --window string          Optional window ID for multi-window budgets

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

### `aiplex me top-up-requests`

```text
List your self-service budget top-up requests

Usage:
  aiplex me top-up-requests [flags]

Examples:
  aiplex me top-up-requests
  aiplex me top-up-requests --status pending --budget eng-seat

Flags:
      --budget string       Filter by budget ID
  -h, --help[=true|false]   help for top-up-requests
      --limit int           Maximum requests to return
      --status string       Filter by status (pending, approved, rejected, expired, canceled)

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

