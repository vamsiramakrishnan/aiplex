---
title: aiplex import
sidebar_label: import
description: "Restore a declarative tenant configuration bundle in dependency order"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Save the resources of a bundle written by "aiplex export" (JSON or YAML) in the
active tenant.

The command first reads what the tenant holds, and does not write a resource
that is already equal. --on-conflict decides what happens to one that differs.
If a run ends early, run it again: it goes on with what is missing. A write is
refused if someone else changed the resource in the meantime. If the API's rate
limit is reached, the command says how long it waits and goes on.

A resource is saved after those that it refers to. An access point can be there
before the budgets and policies that limit it, so import into a tenant that does
not serve calls yet. An access point and a client registration can refer to each
other. Then the access point is first saved so that it admits nobody, and
completed after the registration.

--dry-run writes nothing. It says what the command would do, and which
references are neither in the bundle nor in the tenant. The command lists on
stderr what the bundle does not hold.

Usage:
  aiplex import -f <bundle.json> [flags]

Examples:
  aiplex import -f ./tenant-snapshot.json --dry-run
  aiplex import -f ./tenant-snapshot.json
  aiplex import -f ./tenant-snapshot.yaml --on-conflict update --yes

Flags:
      --dry-run[=true|false]   Plan changes without writing to the API
  -f, --file string            Export bundle file (JSON or YAML, or '-' for stdin)
  -h, --help[=true|false]      help for import
      --on-conflict string     How to handle existing differing resources: fail, skip, or update (default "fail")
  -y, --yes[=true|false]       Do not ask for confirmation (required when there is no terminal)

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

