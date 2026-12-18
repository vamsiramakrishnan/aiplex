---
title: aiplex approvals
sidebar_label: approvals
description: "Inspect and decide just-in-time step-up approval requests"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Inspect, approve, deny, and revoke tenant-scoped just-in-time (JIT) step-up
elevation requests triggered by rules with effect "require_approval".

Approvals are bound to a canonical resource URI, optional argument digest,
requesting principal, approver group/role eligibility, TTL, and max uses.

Usage:
  aiplex approvals [flags]
  aiplex approvals [command]

Aliases:
  approvals, approval

Examples:
  aiplex approvals list --status pending
  aiplex approvals get elev_0123456789abcdef01234567
  aiplex approvals approve elev_0123456789abcdef01234567 --reason "INC-42"
  aiplex approvals deny elev_0123456789abcdef01234567 --reason "Not authorized"
  aiplex approvals revoke elev_0123456789abcdef01234567 --reason "Task complete"

Available Commands:
  list        List step-up approval requests
  get         Inspect one step-up approval request
  approve     Approve a pending step-up approval request
  deny        Deny a pending step-up approval request
  revoke      Revoke a pending or approved step-up grant

Flags:
  -h, --help[=true|false]   help for approvals

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex approvals [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex approvals list`

```text
List step-up approval requests

Usage:
  aiplex approvals list [flags]

Aliases:
  list, ls

Examples:
  aiplex approvals list
  aiplex approvals list --status pending --plane tool
  aiplex approvals list --principal user:alice -o json

Flags:
  -h, --help[=true|false]   help for list
      --limit int           Maximum requests to return (1 to 1000)
      --plane string        Filter by plane: model, tool, skill, agent, or memory
      --principal string    Filter by requesting principal ID
      --status string       Filter by status: pending, approved, denied, expired, consumed, or revoked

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

### `aiplex approvals get`

```text
Inspect one step-up approval request

Usage:
  aiplex approvals get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex approvals get elev_0123456789abcdef01234567

Flags:
  -h, --help[=true|false]   help for get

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

### `aiplex approvals approve`

```text
Approve a pending step-up approval request

Usage:
  aiplex approvals approve <id> [flags]

Examples:
  aiplex approvals approve elev_0123456789abcdef01234567 --reason "reviewed"

Flags:
  -h, --help[=true|false]   help for approve
      --reason string       Operator justification or decision reason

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

### `aiplex approvals deny`

```text
Deny a pending step-up approval request

Usage:
  aiplex approvals deny <id> [flags]

Examples:
  aiplex approvals deny elev_0123456789abcdef01234567 --reason "reviewed"

Flags:
  -h, --help[=true|false]   help for deny
      --reason string       Operator justification or decision reason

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

### `aiplex approvals revoke`

```text
Revoke a pending or approved step-up grant

Usage:
  aiplex approvals revoke <id> [flags]

Examples:
  aiplex approvals revoke elev_0123456789abcdef01234567 --reason "reviewed"

Flags:
  -h, --help[=true|false]   help for revoke
      --reason string       Operator justification or decision reason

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

