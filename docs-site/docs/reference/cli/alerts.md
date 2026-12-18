---
title: aiplex alerts
sidebar_label: alerts
description: "Manage alert webhooks and inspect supported alert event types"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Manage tenant-scoped proactive alert webhooks for budget thresholds,
budget exhaustion, unknown exposure, policy denials, trust quarantine and tool
schema drift.

Signing credentials are secret references (signing_secret_ref), never secret
values. Writes and deletes use If-Match revision checking so stale edits are
refused (exit 5).

Usage:
  aiplex alerts [flags]
  aiplex alerts [command]

Aliases:
  alerts, alert

Examples:
  aiplex alerts events
  aiplex alerts list
  aiplex alerts apply -f webhook.yaml
  aiplex alerts test ops-slack

Available Commands:
  events      List supported alert event types and payload formats
  list        List alert webhooks
  get         Show one alert webhook
  apply       Create or replace an alert webhook from a JSON or YAML file
  delete      Delete an alert webhook
  test        Send a synthetic test event to an alert webhook

Flags:
  -h, --help[=true|false]   help for alerts

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex alerts [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex alerts events`

```text
List supported alert event types and payload formats

Usage:
  aiplex alerts events [flags]

Examples:
  aiplex alerts events
  aiplex alerts events -o json

Flags:
  -h, --help[=true|false]   help for events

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

### `aiplex alerts list`

```text
List alert webhooks

Usage:
  aiplex alerts list [flags]

Aliases:
  list, ls

Examples:
  aiplex alerts list
  aiplex alerts list -o wide

Flags:
  -h, --help[=true|false]   help for list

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

### `aiplex alerts get`

```text
Show one alert webhook

Usage:
  aiplex alerts get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex alerts get ops-slack
  aiplex alerts get ops-slack -o yaml > webhook.yaml

Flags:
  -h, --help[=true|false]   help for get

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

### `aiplex alerts apply`

```text
Creates or replaces one alert webhook specification from a JSON or YAML file
(use '-f -' for stdin). Accepts either a bare webhook specification or the
record envelope printed by 'aiplex alerts get <id> -o yaml'.

When the file carries a revision or --expected-revision is set, that revision is
pinned and sent in If-Match (0 requires that no webhook with that ID exists).
Otherwise the current revision is read just before writing.

Usage:
  aiplex alerts apply [id] -f <file> [flags]

Aliases:
  apply, put

Examples:
  aiplex alerts apply -f webhook.yaml
  aiplex alerts apply ops-slack -f webhook.yaml --expected-revision 2
  aiplex alerts get ops-slack -o yaml | aiplex alerts apply -f -

Flags:
      --expected-revision uint   Pin the expected revision for If-Match (0 requires creating a new webhook)
  -f, --file string              Alert webhook specification or record (JSON or YAML; '-' for stdin)
  -h, --help[=true|false]        help for apply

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

### `aiplex alerts delete`

```text
Delete an alert webhook

Usage:
  aiplex alerts delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex alerts delete ops-slack --yes
  aiplex alerts delete ops-slack --expected-revision 3 --yes

Flags:
      --expected-revision uint   Pin the expected revision for If-Match
  -h, --help[=true|false]        help for delete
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

### `aiplex alerts test`

```text
Send a synthetic test event to an alert webhook

Usage:
  aiplex alerts test <id> [flags]

Examples:
  aiplex alerts test ops-slack
  aiplex alerts test ops-slack -o json

Flags:
  -h, --help[=true|false]   help for test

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

