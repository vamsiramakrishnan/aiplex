---
title: aiplex runs
sidebar_label: runs
description: "Inspect and operate agent runs"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Browse, inspect, and operate on durable agent runs surfaced from
Tape's journal into AIPlex's audit projection. Operator actions
(redrive, reconcile, cancel, signal, compensate, compact) require the
corresponding aiplex:runs:{action} scope.

Usage:
  aiplex runs [flags]
  aiplex runs [command]

Examples:
  aiplex runs list --limit 20
  aiplex runs inspect run-0123

Available Commands:
  list        List the most recent runs
  inspect     Show the summary of one run
  events      Show the ordered timeline for a run
  effects     Show each action a run took on a tool, and how it ended
  obligations Show the follow-up work a run owes, such as undoing an action
  budgets     Show the budget charges recorded on a run
  health      Check that run events are arriving, and when the last one came in
  audit       Show the operator-action audit trail for a run
  redrive     Re-drive a stuck or finished run: ask it to continue
  reconcile   Re-check the actions of a run whose outcome is unknown
  cancel      Cancel a run (cooperative — agent checks at next boundary)
  signal      Send a signal to a parked run (releases the named gate)
  compensate  Carry out the follow-up work a run still owes
  compact     Clear a settled run's stored payloads now, keeping its audit summary

Flags:
  -h, --help[=true|false]   help for runs

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex runs [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex runs list`

```text
List the most recent runs

Usage:
  aiplex runs list [flags]

Aliases:
  list, ls

Examples:
  aiplex runs list --limit 20
  aiplex runs list --has-unknown

Flags:
      --agent string                   filter by agent_id
      --cursor string                  continue from the next_cursor of a previous page
      --has-obligations[=true|false]   only runs with obligations
      --has-unknown[=true|false]       only runs with UNKNOWN effects
  -h, --help[=true|false]              help for list
      --limit int                      result cap (default 50)
      --tenant string                  filter by tenant_id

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

### `aiplex runs inspect`

```text
Show the summary of one run

Usage:
  aiplex runs inspect <run_id> [flags]

Examples:
  aiplex runs inspect run-0123

Flags:
  -h, --help[=true|false]   help for inspect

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

### `aiplex runs events`

```text
Show a run's journal events in sequence order, one page at a time.
--from-seq is inclusive. When a page is full the command prints the exact
command for the next page.

Usage:
  aiplex runs events <run_id> [flags]

Examples:
  aiplex runs events RUN_ID
  aiplex runs events RUN_ID --from-seq 1000 --limit 500

Flags:
      --from-seq int        first sequence number to return (inclusive)
  -h, --help[=true|false]   help for events
      --limit int           page size (default 1000)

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

### `aiplex runs effects`

```text
Show the run's effect events: started, confirmed, failed, duplicate, or
unknown. An unknown outcome means the backend could not tell whether the
effect happened; it is neither success nor failure. Resolve it with
'aiplex runs reconcile'. The API reads at most the first 10000 events of
the run for this view.

Usage:
  aiplex runs effects <run_id> [flags]

Examples:
  aiplex runs effects RUN_ID
  aiplex runs effects RUN_ID -o json

Flags:
  -h, --help[=true|false]   help for effects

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

### `aiplex runs obligations`

```text
Show the run's obligation events: follow-up work the run owes, such as
an undo for an effect. Drain them with 'aiplex runs compensate'. The API
reads at most the first 10000 events of the run for this view.

Usage:
  aiplex runs obligations <run_id> [flags]

Examples:
  aiplex runs obligations RUN_ID

Flags:
  -h, --help[=true|false]   help for obligations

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

### `aiplex runs budgets`

```text
Show the run's budget charge events (reported by Tape, not QuotaPlex
settlement). Amounts are rendered as exact decimals without rounding. A charge
whose amount is missing from the event is shown as unknown, and the total says
how many it leaves out. The API reads at most the first 10000 events of the run
for this view.

Usage:
  aiplex runs budgets <run_id> [flags]

Examples:
  aiplex runs budgets RUN_ID

Flags:
  -h, --help[=true|false]   help for budgets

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

### `aiplex runs health`

```text
Show when the API last ingested a run event, whether any run is known,
and how many agent instances use the Tape runtime. Runs need the durable-run
backend (Tape); with none connected the last ingest reads "none recorded".

Usage:
  aiplex runs health [flags]

Examples:
  aiplex runs health

Flags:
  -h, --help[=true|false]   help for health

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

### `aiplex runs audit`

```text
Show the operator-action audit trail for a run

Usage:
  aiplex runs audit <run_id> [flags]

Examples:
  aiplex runs audit run-0123

Flags:
  -h, --help[=true|false]   help for audit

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

### `aiplex runs redrive`

```text
Re-drive a stuck or finished run: ask it to continue

Usage:
  aiplex runs redrive <run_id> [flags]

Examples:
  aiplex runs redrive run-0123

Flags:
  -h, --help[=true|false]        help for redrive
      --idempotency-key string   idempotency key sent in Idempotency-Key header for safe retries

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

### `aiplex runs reconcile`

```text
Re-check the actions of a run whose outcome is unknown

Usage:
  aiplex runs reconcile <run_id> [flags]

Examples:
  aiplex runs reconcile run-0123

Flags:
  -h, --help[=true|false]        help for reconcile
      --idempotency-key string   idempotency key sent in Idempotency-Key header for safe retries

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

### `aiplex runs cancel`

```text
Cancel a run (cooperative — agent checks at next boundary)

Usage:
  aiplex runs cancel <run_id> [flags]

Examples:
  aiplex runs cancel run-0123 --reason "superseded"

Flags:
  -h, --help[=true|false]        help for cancel
      --idempotency-key string   idempotency key sent in Idempotency-Key header for safe retries
      --reason string            human-readable cancellation reason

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

### `aiplex runs signal`

```text
Send a signal to a parked run (releases the named gate)

Usage:
  aiplex runs signal <run_id> [flags]

Examples:
  aiplex runs signal run-0123 --gate-name approval --resolution approved

Flags:
      --gate-name string         name of the gate to signal (required)
  -h, --help[=true|false]        help for signal
      --idempotency-key string   idempotency key sent in Idempotency-Key header for safe retries
      --resolution string        JSON-encoded resolution payload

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

### `aiplex runs compensate`

```text
Carry out the follow-up work a run still owes

Usage:
  aiplex runs compensate <run_id> [flags]

Examples:
  aiplex runs compensate run-0123

Flags:
  -h, --help[=true|false]        help for compensate
      --idempotency-key string   idempotency key sent in Idempotency-Key header for safe retries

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

### `aiplex runs compact`

```text
compact triggers Tape's CompactRun out of band. The retention reactor
handles the scheduled, policy-driven path; this command is the manual
override for ops who want to reclaim payload bytes before the window
expires. Tape will refuse if the run isn't yet settled (open obligations
or UNKNOWN effects).

Usage:
  aiplex runs compact <run_id> [flags]

Examples:
  aiplex runs compact run-0123

Flags:
  -h, --help[=true|false]        help for compact
      --idempotency-key string   idempotency key sent in Idempotency-Key header for safe retries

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

