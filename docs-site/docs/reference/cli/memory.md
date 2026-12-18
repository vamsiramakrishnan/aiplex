---
title: aiplex memory
sidebar_label: memory
description: "Manage governed MemPlex namespaces, entries and search"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Manage durable, ACL-governed MemPlex memory namespaces and entries.

Namespaces enforce sharing visibility (private, shared, tenant), bounded
entry/value/TTL quotas, optimistic-concurrency revisions (If-Match), and
pre-write secret/PII hooks.

Usage:
  aiplex memory [flags]
  aiplex memory [command]

Aliases:
  memory, mem, memplex

Examples:
  aiplex memory namespaces list
  aiplex memory namespaces create team-notes --visibility tenant
  aiplex memory entries put team-notes runbook/deploy --text "Use canary ring first"
  aiplex memory entries get team-notes runbook/deploy
  aiplex memory search team-notes --query "canary ring"

Available Commands:
  namespaces  Manage MemPlex namespaces and sharing ACLs
  entries     Read, write, list, and delete MemPlex entries
  search      Search entries in a MemPlex namespace

Flags:
  -h, --help[=true|false]   help for memory

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex memory [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex memory namespaces`

```text
Manage MemPlex namespaces and sharing ACLs

Usage:
  aiplex memory namespaces [flags]
  aiplex memory namespaces [command]

Aliases:
  namespaces, ns

Examples:
  aiplex memory namespaces list
  aiplex memory namespaces create team-notes --visibility tenant

Available Commands:
  list        List MemPlex namespaces visible to the caller
  create      Create a MemPlex namespace
  get         Inspect a MemPlex namespace
  update      Update MemPlex namespace metadata or quotas
  share       Update visibility and sharing grants on a MemPlex namespace
  delete      Delete a MemPlex namespace

Flags:
  -h, --help[=true|false]   help for namespaces

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex memory namespaces [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex memory namespaces list`

```text
List MemPlex namespaces visible to the caller

Usage:
  aiplex memory namespaces list [flags]

Aliases:
  list, ls

Examples:
  aiplex memory namespaces list
  aiplex memory namespaces list --visibility tenant -o json

Flags:
  -h, --help[=true|false]        help for list
      --owner-group string       Filter by owner group
      --owner-principal string   Filter by owner principal ID
      --query string             Substring search across namespace ID, display name, and description
      --tag strings              Filter by tag in key=value form, repeatable
      --visibility string        Filter by visibility: private, shared, or tenant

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

#### `aiplex memory namespaces create`

```text
Create a MemPlex namespace

Usage:
  aiplex memory namespaces create <id> [flags]

Examples:
  aiplex memory namespaces create team-notes --visibility tenant --display-name "Team Notes"

Flags:
      --default-ttl-seconds int     Default entry TTL in seconds
      --description string          Namespace description
      --display-name string         Human-readable display name
      --enable-hooks[=true|false]   Run secret/PII redaction hooks before storing entries (default true)
      --grant strings               Sharing grant in kind:subject=verb1,verb2 form, repeatable
  -h, --help[=true|false]           help for create
      --max-entries int             Maximum entries quota
      --max-ttl-seconds int         Maximum entry TTL in seconds
      --max-value-bytes int         Maximum value/text size in bytes
      --owner-group string          Owner group override
      --owner-principal string      Owner principal override
      --tag strings                 Tag in key=value form, repeatable
      --visibility string           Visibility: private, shared, or tenant (default "private")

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

#### `aiplex memory namespaces get`

```text
Inspect a MemPlex namespace

Usage:
  aiplex memory namespaces get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex memory namespaces get team-notes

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

#### `aiplex memory namespaces update`

```text
Update MemPlex namespace metadata or quotas

Usage:
  aiplex memory namespaces update <id> [flags]

Examples:
  aiplex memory namespaces update team-notes --max-entries 500 --revision 1

Flags:
      --clear-tags[=true|false]     Remove all tags
      --default-ttl-seconds int     Updated default TTL in seconds
      --description string          Updated description
      --display-name string         Updated display name
      --enable-hooks[=true|false]   Enable pre-write secret/PII hooks (default true)
  -h, --help[=true|false]           help for update
      --max-entries int             Updated maximum entries
      --max-ttl-seconds int         Updated maximum TTL in seconds
      --max-value-bytes int         Updated maximum value bytes
      --revision uint               Expected current revision for optimistic concurrency
      --tag strings                 Replacement tag in key=value form, repeatable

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

#### `aiplex memory namespaces share`

```text
Update visibility and sharing grants on a MemPlex namespace

Usage:
  aiplex memory namespaces share <id> [flags]

Examples:
  aiplex memory namespaces share team-notes --visibility shared --grant group:eng=read,use

Flags:
      --grant strings            Grant in kind:subject=verb1,verb2 form (e.g. group:eng=read,use)
  -h, --help[=true|false]        help for share
      --owner-group string       Updated owner group
      --owner-principal string   Updated owner principal ID
      --revision uint            Expected current revision
      --visibility string        Visibility: private, shared, or tenant (required)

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

#### `aiplex memory namespaces delete`

```text
Delete a MemPlex namespace

Usage:
  aiplex memory namespaces delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex memory namespaces delete team-notes --revision 1

Flags:
  -h, --help[=true|false]   help for delete
      --revision uint       Expected current revision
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

### `aiplex memory entries`

```text
Read, write, list, and delete MemPlex entries

Usage:
  aiplex memory entries [flags]
  aiplex memory entries [command]

Aliases:
  entries, entry

Examples:
  aiplex memory entries list team-notes
  aiplex memory entries put team-notes runbook/deploy --text "Use canary ring"

Available Commands:
  list        List live entries in a MemPlex namespace
  get         Get a single memory entry by namespace and key
  put         Create or update a MemPlex entry
  delete      Delete a MemPlex entry

Flags:
  -h, --help[=true|false]   help for entries

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex memory entries [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex memory entries list`

```text
List live entries in a MemPlex namespace

Usage:
  aiplex memory entries list <namespace> [flags]

Aliases:
  list, ls

Examples:
  aiplex memory entries list team-notes --prefix runbook/

Flags:
      --cursor string       Pagination cursor
  -h, --help[=true|false]   help for list
      --limit int           Page size (1 to 1000)
      --prefix string       Filter by key prefix
      --tag string          Filter by tag presence or key=value
      --tags strings        Filter by key=value tag pairs, repeatable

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

#### `aiplex memory entries get`

```text
Get a single memory entry by namespace and key

Usage:
  aiplex memory entries get <namespace> <key> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex memory entries get team-notes runbook/deploy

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

#### `aiplex memory entries put`

```text
Create or update a MemPlex entry

Usage:
  aiplex memory entries put <namespace> <key> [flags]

Examples:
  aiplex memory entries put team-notes runbook/deploy --text "Roll out via canary"

Flags:
      --expires string      Explicit RFC3339 expiration timestamp
  -h, --help[=true|false]   help for put
      --revision uint       Expected current entry revision
      --tag strings         Entry tag in key=value form, repeatable
      --text string         Plaintext memory content (subject to pre-write hooks)
      --ttl-seconds int     Entry TTL in seconds
      --value-json string   Structured JSON value payload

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

#### `aiplex memory entries delete`

```text
Delete a MemPlex entry

Usage:
  aiplex memory entries delete <namespace> <key> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex memory entries delete team-notes runbook/deploy

Flags:
  -h, --help[=true|false]   help for delete
      --revision uint       Expected current revision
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

### `aiplex memory search`

```text
Search entries in a MemPlex namespace

Usage:
  aiplex memory search <namespace> [flags]

Examples:
  aiplex memory search team-notes --query "canary" --limit 10

Flags:
  -h, --help[=true|false]   help for search
      --limit int           Maximum results to return
      --prefix string       Filter results by key prefix
      --query string        Search query text
      --tag string          Filter results by tag
      --tags strings        Filter results by key=value tags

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

