---
title: aiplex audit
sidebar_label: audit
description: "Inspect, export and cryptographically verify tenant audit logs"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Browse, export, and offline-verify the content-free, hash-chained audit log
of configuration mutations. Audit entries store canonical identifiers and
routing metadata; prompts, tokens and secret values are never recorded.

When the API has no audit store configured, audit commands fail closed with
503 AUDIT_UNAVAILABLE rather than reporting an empty log.

Usage:
  aiplex audit [flags]
  aiplex audit [command]

Examples:
  aiplex audit list --limit 20
  aiplex audit list --resource-kind budget --since 24h
  aiplex audit export --since 7d > audit.ndjson
  aiplex audit checkpoint
  aiplex audit verify audit.ndjson

Available Commands:
  list        List tenant audit log events, newest first
  export      Export tenant audit events as NDJSON and verify the export trailer
  checkpoint  Fetch the signed per-tenant audit chain head checkpoint
  verify      Offline-verify an exported NDJSON audit stream hash chain and Ed25519 signature

Flags:
  -h, --help[=true|false]   help for audit

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex audit [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex audit list`

```text
List cursor-paginated audit events for the current tenant, newest first.
Pass --cursor with the previous page's next_cursor to fetch older events.

Usage:
  aiplex audit list [flags]

Aliases:
  list, ls

Examples:
  aiplex audit list
  aiplex audit list --resource-kind access-point --since 24h --limit 50
  aiplex audit list --cursor TOKEN -o json

Flags:
      --action string          Filter by audit action
      --cursor string          Continue from the next_cursor of a previous page or export
  -h, --help[=true|false]      help for list
      --limit int              Page size, 1 to 500 (default 50)
      --principal string       Filter by canonical principal ID
      --query string           Substring search across action, resource, path, principal, request ID and summary
      --resource-id string     Filter by resource ID
      --resource-kind string   Filter by resource kind (e.g. access-point, budget, role-binding)
      --since string           Start of window: duration like 24h, 7d, or an RFC3339 time
      --status-code int        Filter by HTTP status code (1-599)
      --until string           End of window: duration ago like 1h, or an RFC3339 time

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

### `aiplex audit export`

```text
Streams tenant audit events from GET /api/v1/audit/export and verifies the
terminating export trailer.

In default output mode, each event and the final trailer are written as NDJSON
lines to stdout, with status and any resume cursor written to stderr. With
-o json or -o yaml, one structured object {events, trailer, truncated, next_cursor}
is written to stdout.

Fail-closed exit status:
  - export_status "complete"  -> exits 0
  - export_status "truncated" -> writes received events and resume cursor, exits 1
  - export_status "error", missing trailer, or unknown status -> exits 1

Usage:
  aiplex audit export [flags]

Examples:
  aiplex audit export --since 24h
  aiplex audit export --resource-kind access-point --since 7d -o json
  aiplex audit export --cursor TOKEN

Flags:
      --action string          Filter by audit action
      --cursor string          Continue from the next_cursor of a previous page or export
  -h, --help[=true|false]      help for export
      --principal string       Filter by canonical principal ID
      --query string           Substring search across action, resource, path, principal, request ID and summary
      --resource-id string     Filter by resource ID
      --resource-kind string   Filter by resource kind (e.g. access-point, budget, role-binding)
      --since string           Start of window: duration like 24h, 7d, or an RFC3339 time
      --status-code int        Filter by HTTP status code (1-599)
      --until string           End of window: duration ago like 1h, or an RFC3339 time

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

### `aiplex audit checkpoint`

```text
Fetch the signed per-tenant audit chain head checkpoint

Usage:
  aiplex audit checkpoint [flags]

Examples:
  aiplex audit checkpoint
  aiplex audit checkpoint -o json

Flags:
  -h, --help[=true|false]   help for checkpoint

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

### `aiplex audit verify`

```text
Verify the SHA-256 hash chain, contiguous sequence numbers, terminating export
trailer, and Ed25519 signature of an exported audit NDJSON stream without calling
an API server.

Reads from stdin when no file or "-" is passed. Fails closed with exit code 1
on any broken link, sequence gap, missing/invalid signature, or trailing bytes.

Usage:
  aiplex audit verify [file] [flags]

Examples:
  aiplex audit export > audit.ndjson
  aiplex audit verify audit.ndjson
  aiplex audit export | aiplex audit verify --pubkey-pem audit-pub.pem

Flags:
  -h, --help[=true|false]      help for verify
      --pubkey-base64 string   Pinned base64-encoded 32-byte Ed25519 public key
      --pubkey-pem string      Path to pinned Ed25519 PKIX PEM public key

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

