---
title: aiplex clients
sidebar_label: clients
description: "Register a coding harness or IDE and review its connection plan"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Register a coding harness or IDE and review its connection plan

Usage:
  aiplex clients [flags]
  aiplex clients [command]

Examples:
  aiplex clients profiles
  aiplex clients register --file cursor.json

Available Commands:
  profiles    List supported client profiles
  list        List registered clients
  get         Show one registered client
  plan        Render reviewed configuration fragments without applying them
  register    Create or replace a full client registration
  delete      Delete a client registration (needs its current revision)
  verify      Send one model request with a client's token and verify it in the usage ledger

Flags:
  -h, --help[=true|false]   help for clients

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex clients [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex clients profiles`

```text
List supported client profiles

Usage:
  aiplex clients profiles [flags]

Examples:
  aiplex clients profiles
  aiplex clients profiles -o json

Flags:
  -h, --help[=true|false]   help for profiles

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

### `aiplex clients list`

```text
List registered clients

Usage:
  aiplex clients list [flags]

Aliases:
  list, ls

Examples:
  aiplex clients list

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

### `aiplex clients get`

```text
Show one registered client

Usage:
  aiplex clients get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex clients get cursor-team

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

### `aiplex clients plan`

```text
Render reviewed configuration fragments without applying them

Usage:
  aiplex clients plan <id> [flags]

Examples:
  aiplex clients plan cursor-team

Flags:
  -h, --help[=true|false]   help for plan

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

### `aiplex clients register`

```text
Creates when --expected-revision is zero; otherwise replaces the full specification at that revision. Omitted fields are removed. The current revision is never fetched automatically.

Usage:
  aiplex clients register [flags]

Examples:
  aiplex clients register --file cursor.json

Flags:
      --expected-revision uint   Expected revision; zero creates a new registration
  -f, --file string              Registration JSON file
  -h, --help[=true|false]        help for register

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

### `aiplex clients delete`

```text
Delete a client registration (needs its current revision)

Usage:
  aiplex clients delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex clients delete cursor-team

Flags:
      --expected-revision uint   Required current revision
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

### `aiplex clients verify`

```text
Sends one small, billable model request with the client's token to the registration's access point, then asks the API to check the usage ledger for it. Name the client's token with --credential-env or --credential-context; the token_helper and credential_env of the registration are never run or read. The operator credential (--token, AIPLEX_TOKEN or the context) is used for the API.

It proves one request with that token; not that the installed client or other processes use AIPlex.

Usage:
  aiplex clients verify <id> [flags]

Examples:
  aiplex clients verify cursor-team --credential-env CURSOR_AIPLEX_TOKEN

Flags:
      --credential-context string   CLI context whose stored token is the client's
      --credential-env string       Environment variable holding the client's token
  -h, --help[=true|false]           help for verify
      --model string                Model to request (default: the registration's model)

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

