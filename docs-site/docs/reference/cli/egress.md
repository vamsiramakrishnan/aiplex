---
title: aiplex egress
sidebar_label: egress
description: "Evaluate and settle outbound proxy egress callouts"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Test and inspect the outbound egress callout endpoints used by forward proxies
and browser companions:

  - evaluate: calls POST /api/v1/egress/evaluate (admission + reservation)
  - settle:   calls POST /api/v1/egress/settle (usage settlement + hooks)

Caller tenant and principal always come from the verified token. On settle,
omitted token flags remain unknown (nil) and are never sent as zero.

Usage:
  aiplex egress [flags]
  aiplex egress [command]

Examples:
  aiplex egress evaluate --proxy-id swp-1 --host api.openai.com --path /v1/chat/completions --method POST --wire-format openai
  aiplex egress evaluate -f evaluate.json -o json
  aiplex egress settle --reservation-id res-1 --status 200 --input-tokens 120 --output-tokens 45

Available Commands:
  evaluate    Evaluate an outbound proxy request against policies and budgets
  settle      Settle an evaluated egress reservation and record usage

Flags:
  -h, --help[=true|false]   help for egress

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex egress [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex egress evaluate`

```text
Calls POST /api/v1/egress/evaluate to check access-point admission, access
policies, request hooks and QuotaPlex reservations for an outbound proxy request.

Usage:
  aiplex egress evaluate [flags]

Examples:
  aiplex egress evaluate --proxy-id swp-1 --host api.openai.com --path /v1/chat/completions --method POST --wire-format openai --model gpt-4o
  aiplex egress evaluate -f evaluate.yaml -o json

Flags:
      --access-point string   Access point ID to evaluate against
      --body string           Request JSON body
      --body-file string      Read request JSON body from a file ('-' for stdin)
  -f, --file string           Full evaluate request (JSON or YAML; '-' for stdin) instead of flags
  -h, --help[=true|false]     help for evaluate
      --host string           Destination host (e.g. api.openai.com)
      --method string         HTTP method (default "POST")
      --model string          Explicit model ID hint
      --path string           Destination path (e.g. /v1/chat/completions)
      --proxy-id string       Proxy or companion identifier
      --wire-format string    Wire format: openai, anthropic, genai, businessaicode, cloudcode-pa or antigravity-web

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

### `aiplex egress settle`

```text
Calls POST /api/v1/egress/settle to settle a previously evaluated reservation,
record usage ledger entries and run response hooks.

Token flags that are omitted remain unknown (nil) rather than zero; pass an
explicit 0 only when the upstream reported zero tokens.

Usage:
  aiplex egress settle [flags]

Examples:
  aiplex egress settle --reservation-id res-1 --status 200 --input-tokens 120 --output-tokens 45
  aiplex egress settle --reservation-id res-1 --aborted --usage-unknown
  aiplex egress settle -f settle.json -o json

Flags:
      --aborted[=true|false]           Mark the upstream exchange as aborted before completion
      --cache-write-tokens int         Observed cache-write tokens (omitted means unknown)
      --cached-tokens int              Observed cached input tokens (omitted means unknown)
  -f, --file string                    Full settle request (JSON or YAML; '-' for stdin) instead of flags
  -h, --help[=true|false]              help for settle
      --input-tokens int               Observed input tokens (omitted means unknown)
      --latency-ms int                 Observed upstream latency in milliseconds
      --output-tokens int              Observed output tokens (omitted means unknown)
      --reservation-id string          Reservation ID returned by 'aiplex egress evaluate'
      --response-body string           Upstream response JSON body
      --response-body-file string      Read upstream response JSON body from a file ('-' for stdin)
      --response-content-type string   Upstream response Content-Type header
      --status int                     Upstream HTTP status code (100-599, or 0 with --aborted)
      --thought-tokens int             Observed reasoning/thought tokens (omitted means unknown)
      --total-tokens int               Observed total tokens (omitted means unknown)
      --usage-unknown[=true|false]     Explicitly flag observed usage as unknown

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

