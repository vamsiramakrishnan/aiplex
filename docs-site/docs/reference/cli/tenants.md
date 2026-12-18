---
title: aiplex tenants
sidebar_label: tenants
description: "Manage tenants in a single- or multi-tenant deployment"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Inspect, register, update, suspend, activate and remove tenants in the
deployment tenant directory (/api/v1/tenants).

Multi-tenant deployments derive every request's tenant strictly from verified
identity (explicit aiplex:tenant:<id> grants, configured workforce domains, or
federated agent/user bindings). Use 'aiplex org' to declare and render a full
multi-tenant AIPlex + Branchyard topology from one manifest.

Usage:
  aiplex tenants [flags]
  aiplex tenants [command]

Aliases:
  tenants, tenant

Examples:
  aiplex tenants list
  aiplex tenants create acme --display-name "Acme" --domain acme.example.com

Available Commands:
  current     Show the caller's verified tenant and tenancy posture
  list        List registered tenants
  get         Inspect one tenant
  create      Register or update a tenant
  suspend     Suspend a tenant (blocks new calls immediately)
  activate    Re-activate a suspended tenant
  delete      Delete a tenant directory entry

Flags:
  -h, --help[=true|false]   help for tenants

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex tenants [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex tenants current`

```text
Show the caller's verified tenant and tenancy posture

Usage:
  aiplex tenants current [flags]

Examples:
  aiplex tenants current

Flags:
  -h, --help[=true|false]   help for current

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

### `aiplex tenants list`

```text
List registered tenants

Usage:
  aiplex tenants list [flags]

Aliases:
  list, ls

Examples:
  aiplex tenants list

Flags:
  -h, --help[=true|false]   help for list
  -q, --query string        Filter tenants by ID, display name or description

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

### `aiplex tenants get`

```text
Inspect one tenant

Usage:
  aiplex tenants get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex tenants get acme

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

### `aiplex tenants create`

```text
Register or update a tenant

Usage:
  aiplex tenants create <id> [flags]

Examples:
  aiplex tenants create acme --display-name "Acme" --domain acme.example.com

Flags:
      --contact-email string        Tenant owner contact email
      --default-budget-usd string   Informational default USD budget for the tenant
      --description string          Short description of the tenant
      --display-name string         Human-readable tenant name
      --domain strings              Workforce email domain assigned to this tenant (repeatable)
      --expected-revision uint      Expected revision for updates (0 to create)
  -h, --help[=true|false]           help for create
      --isolation string            Isolation tier: shared, dedicated-schema, or dedicated-db (default "shared")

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

### `aiplex tenants suspend`

```text
Suspend a tenant (blocks new calls immediately)

Usage:
  aiplex tenants suspend <id> [flags]

Examples:
  aiplex tenants suspend acme

Flags:
  -h, --help[=true|false]   help for suspend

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

### `aiplex tenants activate`

```text
Re-activate a suspended tenant

Usage:
  aiplex tenants activate <id> [flags]

Examples:
  aiplex tenants activate acme

Flags:
  -h, --help[=true|false]   help for activate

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

### `aiplex tenants delete`

```text
Delete a tenant directory entry

Usage:
  aiplex tenants delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex tenants delete acme

Flags:
      --expected-revision uint   Expected revision (defaults to current)
  -h, --help[=true|false]        help for delete
  -y, --yes[=true|false]         Do not ask for confirmation (required when there is no terminal)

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

