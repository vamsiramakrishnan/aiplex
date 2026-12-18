---
title: aiplex org
sidebar_label: org
description: "Configure multi-tenant AIPlex organizations and Branchyard topologies"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Declare a multi-tenant organization in one reviewed manifest (version: aiplex.org/v1)
and converge AIPlex tenants alongside multi-tenant Branchyard server and project
configurations.

Typical flow:
  aiplex org init --out org.yaml
  aiplex org validate -f org.yaml
  aiplex org apply -f org.yaml --dry-run
  aiplex org apply -f org.yaml
  aiplex org render-branchyard -f org.yaml --out ./deploy/branchyard

Usage:
  aiplex org [flags]
  aiplex org [command]

Examples:
  aiplex org init --out org.yaml
  aiplex org validate -f org.yaml
  aiplex org render-branchyard -f org.yaml --out ./deploy/branchyard

Available Commands:
  init              Generate a starter multi-tenant organization manifest (org.yaml)
  validate          Validate a multi-tenant organization manifest offline
  apply             Converge tenant directory records from an organization manifest
  render-branchyard Render multi-tenant Branchyard server.json, per-tenant branchyard.toml and AIPlex federation bootstrap

Flags:
  -h, --help[=true|false]   help for org

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex org [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex org init`

```text
Generate a starter multi-tenant organization manifest (org.yaml)

Usage:
  aiplex org init [flags]

Examples:
  aiplex org init --out org.yaml --name acme

Flags:
      --aiplex-url string       Public AIPlex base URL (default "https://aiplex.example.com")
      --branchyard-url string   Public Branchyard server issuer URL (default "https://branchyard.example.com")
      --force[=true|false]      Overwrite an existing output file
  -h, --help[=true|false]       help for init
      --name string             Organization slug (default "acme")
      --out string              Output file path ('-' for stdout) (default "org.yaml")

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

### `aiplex org validate`

```text
Validate a multi-tenant organization manifest offline

Usage:
  aiplex org validate -f <file> [flags]

Examples:
  aiplex org validate -f org.yaml

Flags:
  -f, --file string         Organization manifest YAML/JSON file
  -h, --help[=true|false]   help for validate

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

### `aiplex org apply`

```text
Validates the organization manifest and converges each tenant in /api/v1/tenants
using optimistic concurrency (If-Match). Also prints the non-secret multi-tenant
environment variables and per-tenant Branchyard federation commands so operators
can keep deployment policy and tenant bindings aligned.

Usage:
  aiplex org apply -f <file> [flags]

Examples:
  aiplex org apply -f org.yaml --dry-run

Flags:
      --dry-run[=true|false]   Print planned tenant changes without writing
  -f, --file string            Organization manifest YAML/JSON file
  -h, --help[=true|false]      help for apply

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

### `aiplex org render-branchyard`

```text
Render multi-tenant Branchyard server.json, per-tenant branchyard.toml and AIPlex federation bootstrap

Usage:
  aiplex org render-branchyard -f <file> [flags]

Examples:
  aiplex org render-branchyard -f org.yaml --out ./deploy/branchyard

Flags:
  -f, --file string         Organization manifest YAML/JSON file
  -h, --help[=true|false]   help for render-branchyard
      --out string          Directory to write rendered files (prints to stdout when omitted)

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

