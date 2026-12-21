---
title: aiplex export
sidebar_label: export
description: "Export tenant configuration as declarative JSON or YAML"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Snapshot the active tenant's declarative configuration (network profiles,
OAuth profiles, model surfaces, tool and agent connections, client registrations,
access points, budgets, model prices, discounts, licensed seats, access and hook
policies, alert webhooks, and role bindings) into a deterministic, zero-secret
bundle that can be restored with "aiplex import".

Export fails closed on any API error so a partial snapshot is never mistaken for
a complete backup. Pass --skip-unavailable only when targeting a deployment with
optional modules intentionally disabled; skipped sections are recorded in the
bundle's skipped_sections field.

Usage:
  aiplex export [flags]

Examples:
  aiplex export
  aiplex export --out ./tenant-snapshot.json
  aiplex export -o yaml --out ./tenant-snapshot.yaml

Flags:
  -h, --help[=true|false]                 help for export
      --include-deployment[=true|false]   Also export deployment intents
      --out string                        Write exported snapshot to file (defaults to stdout)
      --skip-unavailable[=true|false]     Record and skip optional endpoints returning HTTP 404 (disabled modules)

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

