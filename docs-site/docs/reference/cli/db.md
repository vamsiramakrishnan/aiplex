---
title: aiplex db
sidebar_label: db
description: "Migrate AIPlex database state between SQLite and PostgreSQL"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Work on an AIPlex database directly, without the API. Stop every AIPlex
process that uses the databases first.

Usage:
  aiplex db [flags]
  aiplex db [command]

Examples:
  aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
  aiplex db migrate --from ./aiplex.db --to-env AIPLEX_DATABASE_URL --scope all

Available Commands:
  migrate     Copy one AIPlex database into another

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
Copy the tables of one AIPlex database into another, in any direction between
SQLite and PostgreSQL. Stop every AIPlex process that uses either database
first and keep them stopped until the command ends.

The source is opened for reading only. It has to exist, hold rows, and have the
schema of this version of AIPlex. The command reads it as of one moment, reads
it again before it commits, and stops if it changed.

The target is written in one transaction. If anything fails, it keeps what it
held. An empty target is created or upgraded when needed. A target that already
holds rows is refused without --overwrite, which replaces all copied tables.
Rows are compared by content before the commit.

--dry-run writes nothing. It prints the plan and, if the copy would be refused,
ends with the same error.

PostgreSQL cannot store a zero byte in text, or bytes that are not UTF-8.
SQLite can. A copy to PostgreSQL is refused if the source has such rows, and
--dry-run lists them. With --escape-text each such byte is copied as \x and two
hex digits. An audit event with escaped text no longer verifies in the copy, so
keep the source database as the proof.

--scope config copies the configuration: the stored resources, the registry,
and the active quota policies with their allocations. It leaves usage, quota
counters, runs and audit events behind. The report lists what is not copied.

An address is a file path, sqlite:<path>, postgres://user@host:5432/database or
"host=... dbname=...". Use --from-env and --to-env for an address that holds a
password, to keep it out of the shell history and the process list.

Usage:
  aiplex db migrate [flags]

Examples:
  aiplex db migrate --from sqlite:///var/lib/aiplex/aiplex.db --to-env AIPLEX_DATABASE_URL --dry-run
  aiplex db migrate --from sqlite:///var/lib/aiplex/aiplex.db --to-env AIPLEX_DATABASE_URL
  aiplex db migrate --from-env SRC_DATABASE_URL --to-env DST_DATABASE_URL --scope config --overwrite --yes

Flags:
      --dry-run[=true|false]       Check both databases and count rows without creating or writing anything
      --escape-text[=true|false]   Copy rows with text that PostgreSQL cannot store, with each such byte written as \x and two hex digits
      --from string                Source database: file path, sqlite:<path> or postgres://...
      --from-env string            Environment variable that holds the source address
  -h, --help[=true|false]          help for migrate
      --overwrite[=true|false]     Replace existing rows in a non-empty target database
      --scope string               What to copy: all, or config for the configuration without usage, quota counters, runs and audit events (default "all")
      --to string                  Target database: file path, sqlite:<path> or postgres://...
      --to-env string              Environment variable that holds the target address
  -y, --yes[=true|false]           Do not ask for confirmation (required when there is no terminal)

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

