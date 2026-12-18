---
title: aiplex export
sidebar_label: export
description: "Export tenant configuration as declarative JSON for GitOps"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Snapshot the active tenant's control-plane resources (access points,
budgets, model surfaces, tool connections, agent connections, hook policies,
and alert webhooks) into a deterministic JSON bundle suitable for GitOps diffs.

Usage:
  aiplex export [flags]

Examples:
  aiplex export
  aiplex export --out ./tenant-snapshot.json

Flags:
  -h, --help[=true|false]   help for export
      --out string          Write exported JSON snapshot to file (defaults to stdout)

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

