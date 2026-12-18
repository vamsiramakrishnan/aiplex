---
title: aiplex sandboxes
sidebar_label: sandboxes
description: "Check sandbox capacity, set limits and reconcile outstanding leases"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Manage compute reservations for the current tenant. The scheduler starts
and stops runtimes. AIPlex holds capacity until it has evidence that a
runtime stopped or never started. An expired deadline alone releases nothing.

Use list for outstanding reservations and get for one allocation, including
its final usage receipt. Use -o json to inspect all fields.

Usage:
  aiplex sandboxes [flags]
  aiplex sandboxes [command]

Aliases:
  sandboxes, sandbox

Examples:
  aiplex sandboxes policy get
  aiplex sandboxes admit -f request.json
  aiplex sandboxes list -o wide
  aiplex sandboxes get lease-id -o json

Available Commands:
  policy      Inspect or apply tenant compute limits
  admit       Check a proposed sandbox without reserving capacity or starting it
  list        List reservations still holding capacity in this tenant
  get         Inspect an allocation, its generation and any usage receipt
  reconcile   Resolve an uncertain lease using verified termination evidence

Flags:
  -h, --help[=true|false]   help for sandboxes

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex sandboxes [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex sandboxes policy`

```text
Inspect or apply tenant compute limits

Usage:
  aiplex sandboxes policy [flags]
  aiplex sandboxes policy [command]

Examples:
  aiplex sandboxes policy get

Available Commands:
  get         Read the current capacity limits and revision
  apply       Create or replace the sandbox policy as an administrator

Flags:
  -h, --help[=true|false]   help for policy

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex sandboxes policy [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex sandboxes policy get`

```text
Read the current capacity limits and revision

Usage:
  aiplex sandboxes policy get [flags]

Aliases:
  get, show, describe

Examples:
  aiplex sandboxes policy get -o json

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

#### `aiplex sandboxes policy apply`

```text
Apply a tenant policy from JSON or YAML. Set --expected-revision 0 to
create only. For edits, start with the output of policy get -o json and
keep its revision. A stale revision fails without retrying. If neither
source pins a revision, the CLI reads the current revision before writing.

Usage:
  aiplex sandboxes policy apply [flags]

Examples:
  aiplex sandboxes policy apply -f policy.json --expected-revision 0
  aiplex sandboxes policy apply -f edited-policy.yaml

Flags:
      --expected-revision uint   Require this policy revision (0 creates only)
  -f, --file string              Policy file in JSON or YAML (- for stdin)
  -h, --help[=true|false]        help for apply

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

### `aiplex sandboxes admit`

```text
Check a proposed sandbox without reserving capacity or starting it

Usage:
  aiplex sandboxes admit [flags]

Examples:
  aiplex sandboxes admit -f request.json

Flags:
  -f, --file string         Proposed allocation in JSON or YAML (- for stdin)
  -h, --help[=true|false]   help for admit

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

### `aiplex sandboxes list`

```text
List reservations still holding capacity in this tenant

Usage:
  aiplex sandboxes list [flags]

Aliases:
  list, ls

Examples:
  aiplex sandboxes list -o wide

Flags:
  -h, --help[=true|false]   help for list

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

### `aiplex sandboxes get`

```text
Inspect an allocation, its generation and any usage receipt

Usage:
  aiplex sandboxes get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex sandboxes get lease-id -o json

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

### `aiplex sandboxes reconcile`

```text
An administrator can release a held reservation after checking the
runtime provider. Verify the lease ID, generation and runtime ID first.
Supply the ID, generation and a receipt reporting destroyed or not_started.
Omit unmeasured usage. An expired lease alone is insufficient evidence.

Usage:
  aiplex sandboxes reconcile [flags]

Examples:
  aiplex sandboxes reconcile -f receipt.json

Flags:
  -f, --file string         Lease ID, generation and evidence in JSON or YAML (- for stdin)
  -h, --help[=true|false]   help for reconcile
  -y, --yes[=true|false]    Do not ask for confirmation (required when there is no terminal)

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

