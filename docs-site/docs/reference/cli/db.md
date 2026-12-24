---
title: aiplex db
sidebar_label: db
description: "Migrate AIPlex database state between SQLite and PostgreSQL"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Direct database operations for moving persisted AIPlex state between
SQLite and PostgreSQL stores without losing revisions, tombstones, usage
history, or verifiable audit hash chains.

Usage:
  aiplex db [flags]
  aiplex db [command]

Examples:
  aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
  aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --scope all

Available Commands:
  migrate     Copy persisted state directly between SQLite and PostgreSQL

Flags:
  -h, --help[=true|false]   help for db

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex db [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex db migrate`

```text
Copy persisted AIPlex tables directly between SQLite and PostgreSQL.

Both databases are opened and migrated to the current schema before any rows
are copied. Ephemeral PKCE pending OAuth states, expired replay nonces and the
counters of the per-caller rate limit are left out. Revisions, deletion
tombstones, configuration_head generation, usage ledger tags/budgets, and
verifiable audit hash chains are preserved and verified by row count and
content digest after commit.

Use --from-env / --to-env instead of --from / --to when a PostgreSQL URI
contains credentials so passwords never appear in shell history or process
arguments.

By default, migration fails closed if the target database already contains
rows. Pass --overwrite (with --yes when non-interactive) to replace target
tables atomically inside a transaction.

Usage:
  aiplex db migrate [flags]

Examples:
  aiplex db migrate --from sqlite:///var/lib/aiplex/aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
  aiplex db migrate --from sqlite:///var/lib/aiplex/aiplex.db --to-env AIPLEX_DATABASE_URL
  aiplex db migrate --from-env SRC_DATABASE_URL --to-env DST_DATABASE_URL --scope config --overwrite --yes

Flags:
      --dry-run[=true|false]     Inspect source and target row counts without writing
      --from string              Source database path or URI (sqlite://... or postgres://...)
      --from-env string          Environment variable holding the source database URI
  -h, --help[=true|false]        help for migrate
      --overwrite[=true|false]   Replace existing rows in a non-empty target database
      --scope string             Tables to migrate: all or config (default "all")
      --to string                Target database path or URI (sqlite://... or postgres://...)
      --to-env string            Environment variable holding the target database URI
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

