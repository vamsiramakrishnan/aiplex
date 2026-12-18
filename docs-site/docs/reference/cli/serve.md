---
title: aiplex serve
sidebar_label: serve
description: "Run the AIPlex API server"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Run the AIPlex API server (control plane and managed gateway) from the
unified aiplex binary.

Configuration comes from the same environment variables as the standalone
aiplex-api binary (HOST, PORT, AIPLEX_STORAGE_BACKEND, AIPLEX_DEV_MODE, etc.).
Use --host and --port to override HOST and PORT on the command line.

For a zero-config local stack with built-in mock models, MCP tools and Console,
run 'aiplex dev' instead.

Usage:
  aiplex serve [flags]

Examples:
  aiplex serve
  aiplex serve --host 127.0.0.1 --port 8080
  AIPLEX_STORAGE_BACKEND=sqlite aiplex serve

Flags:
  -h, --help[=true|false]   help for serve
      --host string         Listen address (overrides HOST)
      --port int            Listen port (overrides PORT)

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

