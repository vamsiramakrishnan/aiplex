---
title: aiplex export
sidebar_label: export
description: "Export tenant configuration as declarative JSON or YAML"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Write the configuration of the active tenant to a bundle that "aiplex import"
can restore. This needs the admin role.

A bundle is not a backup. It leaves out budget overrides and top-ups, people's
sign-ins, secret values, settings of the whole deployment, and all usage, quota
and audit records. It also leaves out alert webhooks whose URL can hold a
credential: those for Slack and PagerDuty, and those with a query string. The
command lists what is in the bundle and what is not on stderr, and the bundle
names what it leaves out in skipped_sections. To copy everything, use
"aiplex db migrate".

The command fails if any section cannot be read, so that a partial bundle is
never taken for a complete one. If the API's rate limit is reached, the command
says how long it waits and goes on.

Usage:
  aiplex export [flags]

Examples:
  aiplex export
  aiplex export --out ./tenant-snapshot.json
  aiplex export -o yaml --out ./tenant-snapshot.yaml

Flags:
  -h, --help[=true|false]                 help for export
      --include-deployment[=true|false]   Also export deployment intents
      --out string                        Write the bundle to a file instead of stdout
      --skip-unavailable[=true|false]     Leave out sections whose module is switched off on this deployment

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

