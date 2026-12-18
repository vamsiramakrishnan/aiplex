---
title: aiplex infra
sidebar_label: infra
description: "Review, execute and inspect saved infrastructure plans"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Approve, execute, inspect receipts and observe saved infrastructure deployment
plans produced by native networking or the Anvil deployment provider
(see docs/anvil-deployment-provider.md).

Usage:
  aiplex infra [flags]
  aiplex infra [command]

Examples:
  aiplex infra approve plan-0123 --digest sha256:0123
  aiplex infra receipt plan-0123

Available Commands:
  approve     Approve a reviewed infrastructure plan by its digest
  execute     Run an approved infrastructure plan
  receipt     Show the receipt of an executed infrastructure plan
  observe     Check what an executed infrastructure plan produced
  observation Show a saved observation of an executed infrastructure plan

Flags:
  -h, --help[=true|false]   help for infra

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex infra [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex infra approve`

```text
Approve a reviewed infrastructure plan by its digest

Usage:
  aiplex infra approve <plan-id> [flags]

Examples:
  aiplex infra approve plan-0123 --digest sha256:0123 --reason "reviewed"

Flags:
      --digest string       Exact reviewed plan digest
  -h, --help[=true|false]   help for approve
      --reason string       Approval reason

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

### `aiplex infra execute`

```text
Run an approved infrastructure plan

Usage:
  aiplex infra execute <plan-id> [flags]

Examples:
  aiplex infra execute plan-0123 --approval appr-1 --digest sha256:0123

Flags:
      --approval string     Saved approval record ID
      --digest string       Exact reviewed plan digest
  -h, --help[=true|false]   help for execute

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

### `aiplex infra receipt`

```text
Show the receipt of an executed infrastructure plan

Usage:
  aiplex infra receipt <plan-id> [flags]

Examples:
  aiplex infra receipt plan-0123

Flags:
  -h, --help[=true|false]   help for receipt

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

### `aiplex infra observe`

```text
Check what an executed infrastructure plan produced

Usage:
  aiplex infra observe <plan-id> [flags]

Examples:
  aiplex infra observe plan-0123 --idempotency-key obs-1

Flags:
  -h, --help[=true|false]        help for observe
      --idempotency-key string   Stable observation attempt ID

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

### `aiplex infra observation`

```text
Show a saved observation of an executed infrastructure plan

Usage:
  aiplex infra observation <plan-id> [flags]

Examples:
  aiplex infra observation plan-0123 --idempotency-key obs-1

Flags:
  -h, --help[=true|false]        help for observation
      --idempotency-key string   Stable observation attempt ID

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

