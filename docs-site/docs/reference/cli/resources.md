---
title: aiplex resources
sidebar_label: resources
description: "Low-level access to any resource kind (prefer the guided commands)"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Read and write any connected module resource by kind and id. Kinds:
model-surface, tool-connection, agent-connection, agent-binding,
network-profile, client-destination, deployment-intent.

Prefer the guided commands where they exist: aiplex llm surfaces,
aiplex mcp connections, aiplex access-points. Revisions are handled for you:
apply reads the current revision and writes on top of it, so a concurrent
change fails with a conflict instead of being overwritten.

Usage:
  aiplex resources [flags]
  aiplex resources [command]

Examples:
  aiplex resources list tool-connection
  aiplex resources apply tool-connection docs -f docs.json

Available Commands:
  list        List resources of a kind (JSON or YAML)
  get         Show one resource and its revision
  apply       Create or replace a resource from a JSON or YAML file
  create      Create a resource only when it does not exist
  replace     Replace a full specification using its expected revision
  delete      Delete a resource (its current revision is read for you)
  plan        Show the deployment plan for a resource

Flags:
  -h, --help[=true|false]   help for resources

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex resources [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex resources list`

```text
List resources of a kind (JSON or YAML)

Usage:
  aiplex resources list <kind> [flags]

Aliases:
  list, ls

Examples:
  aiplex resources list tool-connection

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

### `aiplex resources get`

```text
Show one resource and its revision

Usage:
  aiplex resources get <kind> <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex resources get tool-connection local-tools -o yaml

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

### `aiplex resources apply`

```text
Creates the resource, or replaces it when it exists: the current revision is
read for you. This replaces the entire specification; omitted fields are removed.
--expected-revision pins the revision you expect (0 = must not exist).
--revision remains a compatibility alias. Use create to require absence, or
replace with a positive expected revision to require an existing resource.

The legacy form "resources put <kind> <id> <file> <revision>" still works and
prints a note on stderr; a revision given that way is pinned.

Usage:
  aiplex resources apply <kind> <id> -f <file> [flags]

Aliases:
  apply, put

Examples:
  aiplex resources apply tool-connection docs -f docs.json
  aiplex resources apply model-surface openai -f openai.yaml --expected-revision 3

Flags:
      --expected-revision uint   Expected current revision (apply reads it by default; zero requires absence)
  -f, --file string              JSON or YAML specification, or - for stdin
  -h, --help[=true|false]        help for apply
      --revision uint            Compatibility alias for --expected-revision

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

### `aiplex resources create`

```text
Create a resource with an absence precondition. No existing specification is replaced.

Usage:
  aiplex resources create <kind> <id> -f <file> [flags]

Examples:
  aiplex resources create tool-connection docs -f docs.json

Flags:
      --expected-revision uint   Expected current revision (apply reads it by default; zero requires absence)
  -f, --file string              JSON or YAML specification, or - for stdin
  -h, --help[=true|false]        help for create
      --revision uint            Compatibility alias for --expected-revision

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

### `aiplex resources replace`

```text
Replace an existing resource's entire specification. Omitted fields are removed. A positive --expected-revision is required; no revision is fetched automatically.

Usage:
  aiplex resources replace <kind> <id> -f <file> [flags]

Examples:
  aiplex resources replace tool-connection docs -f docs.json --expected-revision 3

Flags:
      --expected-revision uint   Expected current revision (apply reads it by default; zero requires absence)
  -f, --file string              JSON or YAML specification, or - for stdin
  -h, --help[=true|false]        help for replace
      --revision uint            Compatibility alias for --expected-revision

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

### `aiplex resources delete`

```text
Delete a resource (its current revision is read for you)

Usage:
  aiplex resources delete <kind> <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex resources delete tool-connection docs --yes

Flags:
  -h, --help[=true|false]   help for delete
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

### `aiplex resources plan`

```text
Show the deployment plan for a resource

Usage:
  aiplex resources plan <kind> <id> [flags]

Examples:
  aiplex resources plan deployment-intent web --idempotency-key web-v1

Flags:
  -h, --help[=true|false]        help for plan
      --idempotency-key string   Stable deployment planning key (required for deployment-intent)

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

