---
title: aiplex top-ups
sidebar_label: top-ups
description: "Review and decide self-service budget top-up requests"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
List, approve, or reject self-service budget top-up requests submitted by users (operators).

Usage:
  aiplex top-ups [flags]
  aiplex top-ups [command]

Aliases:
  top-ups, top-up

Examples:
  aiplex top-ups list --status pending
  aiplex top-ups approve tur_0123456789abcdef01234567 --amount 25.00 --note "approved for sprint"
  aiplex top-ups reject tur_0123456789abcdef01234567 --note "outside quarterly cap"

Available Commands:
  list        List top-up requests in the tenant (operators)
  approve     Approve a pending budget top-up request (operators)
  reject      Reject a pending budget top-up request (operators)

Flags:
  -h, --help[=true|false]   help for top-ups

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex top-ups [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex top-ups list`

```text
List top-up requests in the tenant (operators)

Usage:
  aiplex top-ups list [flags]

Aliases:
  list, ls

Examples:
  aiplex top-ups list
  aiplex top-ups list --status pending --limit 50

Flags:
      --budget string       Filter by budget ID
  -h, --help[=true|false]   help for list
      --limit int           Maximum requests to return
      --principal string    Filter by requesting principal ID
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

### `aiplex top-ups approve`

```text
Approve a pending budget top-up request (operators)

Usage:
  aiplex top-ups approve <id> [flags]

Examples:
  aiplex top-ups approve tur_0123456789abcdef01234567 --note "incident response"
  aiplex top-ups approve tur_0123456789abcdef01234567 --amount 20.00 --note "capped approval"

Flags:
      --amount string       Optional approved amount overriding requested amount
  -h, --help[=true|false]   help for approve
      --note string         Optional reviewer note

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

### `aiplex top-ups reject`

```text
Reject a pending budget top-up request (operators)

Usage:
  aiplex top-ups reject <id> [flags]

Examples:
  aiplex top-ups reject tur_0123456789abcdef01234567 --note "use team pool instead"

Flags:
  -h, --help[=true|false]   help for reject
      --note string         Optional rejection note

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

