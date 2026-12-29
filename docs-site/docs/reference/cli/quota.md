---
title: aiplex quota
sidebar_label: quota
description: "Inspect quota policy, balances, loans and admission decisions"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Inspect quota policy, balances, loans and admission decisions

Usage:
  aiplex quota [flags]
  aiplex quota [command]

Examples:
  aiplex quota policy
  aiplex quota attempt qa_0123

Available Commands:
  attempt         Read an owned or administratively visible quota attempt
  organization    Inspect and assign organization quota across tenants
  policy          Inspect the active and configured quota policy
  policy-validate Validate a policy export without activating it
  deployment-file Write the quota file for every saved model surface, tool and agent connection
  preview         Simulate admission without reserving or dispatching
  inventory       Read a bounded quota administration page (kinds: budgets, loans, attempts, reconciliations, audit, terminal-work, terminal-pending)
  unknown         Summarize attempts in the unknown state: count, oldest age and the exposure they hold
  balance         Read one budget counter of your tenant by its key (not a saved budget by ID)
  loan            Inspect a quota allocation loan
  loan-grant      Grant a policy-authorized allocation loan
  loan-return     Return only currently unused borrowed allocation
  evidence        Read immutable native terminal facts and resolution state
  reconcile-plan  Prepare an expiring terminal reconciliation for review
  reconcile       Inspect a reconciliation plan and immutable receipt
  reconcile-apply Apply the exact reviewed terminal reconciliation

Flags:
  -h, --help[=true|false]   help for quota

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex quota [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex quota attempt`

```text
Read an owned or administratively visible quota attempt

Usage:
  aiplex quota attempt <attempt-id> [flags]

Examples:
  aiplex quota attempt qa_0123

Flags:
  -h, --help[=true|false]   help for attempt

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

### `aiplex quota organization`

```text
Inspect and assign organization quota across tenants

Usage:
  aiplex quota organization [flags]
  aiplex quota organization [command]

Examples:
  aiplex quota organization get displays

Available Commands:
  get         Inspect the tenant grant and unallocated organization capacity
  set         Assign an absolute allowance for one organization window

Flags:
  -h, --help[=true|false]     help for organization
      --window-start string   Exact window start in RFC3339 (get defaults to the current window)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex quota organization [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex quota organization get`

```text
Inspect the tenant grant and unallocated organization capacity

Usage:
  aiplex quota organization get <tenant> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex quota organization get displays

Flags:
  -h, --help[=true|false]   help for get

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)
      --window-start string     Exact window start in RFC3339 (get defaults to the current window)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex quota organization set`

```text
Assign an absolute allowance for one organization window

Usage:
  aiplex quota organization set <tenant> [flags]

Examples:
  aiplex quota organization set displays --window-start 2026-11-30T15:00:00Z --expected-revision 0 --amount 20000000000

Flags:
      --amount int              Absolute integer allowance in the configured unit and scale (default -1)
      --expected-revision int   Current tenant grant revision (0 for a new grant) (default -1)
  -h, --help[=true|false]       help for set

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)
      --window-start string     Exact window start in RFC3339 (get defaults to the current window)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex quota policy`

```text
Inspect the active and configured quota policy

Usage:
  aiplex quota policy [flags]

Examples:
  aiplex quota policy
  aiplex quota policy -o json

Flags:
  -h, --help[=true|false]   help for policy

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

### `aiplex quota policy-validate`

```text
Validate a policy export without activating it

Usage:
  aiplex quota policy-validate <policy.json> [flags]

Examples:
  aiplex quota policy-validate policy.json

Flags:
      --expected-digest string   Current active policy digest
  -h, --help[=true|false]        help for policy-validate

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

### `aiplex quota deployment-file`

```text
Write the quota file (AIPLEX_QUOTA_FILE) from the server's plan: the next policy revision and a
request-count binding for every operation of the tenant's saved model surfaces, tool connections and
agent connections. Bindings already configured for an operation are kept as they are. Price books are
rendered from the saved model prices for the bindings they can price exactly; the models they cannot
price are listed, with the reason, and their cost stays unknown. The server checks
the result the way a replica does at boot; nothing is written if it does not pass. Nothing is activated:
mount the file on every replica and restart them.

With --from, the rest of the current quota file (other tenants, actors, scheduling, provider limits) is
kept and only this tenant's policy and bindings are replaced.

Usage:
  aiplex quota deployment-file [flags]

Examples:
  aiplex quota deployment-file --from /etc/aiplex/quota.json --out quota.json

Flags:
      --concurrency int     In a first policy, the most concurrent calls across the tenant (default 64)
      --from string         Current quota file: keep its other sections and tenants
  -h, --help[=true|false]   help for deployment-file
      --out string          Write the quota file here (- for stdout) (default "-")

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

### `aiplex quota preview`

```text
Simulate admission without reserving or dispatching

Usage:
  aiplex quota preview <demand.json> [flags]

Examples:
  aiplex quota preview demand.json

Flags:
  -h, --help[=true|false]   help for preview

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

### `aiplex quota inventory`

```text
Read a bounded quota administration page (kinds: budgets, loans, attempts, reconciliations, audit, terminal-work, terminal-pending)

Usage:
  aiplex quota inventory <kind> [flags]

Examples:
  aiplex quota inventory budgets --limit 50
  aiplex quota inventory attempts --older-than 1h

Flags:
      --after string          Continue strictly after this record ID
  -h, --help[=true|false]     help for inventory
      --limit int             Page size, 1 to 64 (default 20)
      --older-than duration   attempts only: list open attempts, unknown ones unless --state says otherwise, that are at least this old (0s lists all of them)
      --state string          attempts only: list the open attempts in this state (admitted, dispatching or unknown)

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

### `aiplex quota unknown`

```text
Summarize attempts in the unknown state: count, oldest age and the exposure they hold

Usage:
  aiplex quota unknown [flags]

Examples:
  aiplex quota unknown
  aiplex quota unknown --older-than 1h -o json

Flags:
  -h, --help[=true|false]     help for unknown
      --older-than duration   Only attempts dispatched at least this long ago, for example 1h (0s counts all of them)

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

### `aiplex quota balance`

```text
Reads one committed budget counter of your verified tenant by its key: the
record ID that "aiplex quota inventory budgets" lists, or plan.budgets[].key of
an attempt. A counter belongs either to a budget rule of the operator's quota
policy or to one window of a saved budget (its rule_id is budget:<id>).

The key is not a saved budget's ID. To see a saved budget and where it stands,
use "aiplex budgets get <id>".

Usage:
  aiplex quota balance <key> [flags]

Examples:
  aiplex quota inventory budgets --limit 20
  aiplex quota balance 3f9c2b7e…

Flags:
  -h, --help[=true|false]   help for balance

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

### `aiplex quota loan`

```text
Inspect a quota allocation loan

Usage:
  aiplex quota loan <id> [flags]

Examples:
  aiplex quota loan loan-1

Flags:
  -h, --help[=true|false]   help for loan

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

### `aiplex quota loan-grant`

```text
Grant a policy-authorized allocation loan

Usage:
  aiplex quota loan-grant <loan.json> [flags]

Examples:
  aiplex quota loan-grant loan.json --idempotency-key loan-1-v1

Flags:
  -h, --help[=true|false]        help for loan-grant
      --idempotency-key string   Stable administration operation key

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

### `aiplex quota loan-return`

```text
Return only currently unused borrowed allocation

Usage:
  aiplex quota loan-return <id> [flags]

Examples:
  aiplex quota loan-return loan-1 --idempotency-key loan-1-return

Flags:
  -h, --help[=true|false]        help for loan-return
      --idempotency-key string   Stable administration operation key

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

### `aiplex quota evidence`

```text
Read immutable native terminal facts and resolution state

Usage:
  aiplex quota evidence <event-id> [flags]

Examples:
  aiplex quota evidence ev_0123

Flags:
  -h, --help[=true|false]   help for evidence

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

### `aiplex quota reconcile-plan`

```text
Prepare an expiring terminal reconciliation for review

Usage:
  aiplex quota reconcile-plan <proposal.json> [flags]

Examples:
  aiplex quota reconcile-plan proposal.json --idempotency-key rec-2026-11

Flags:
  -h, --help[=true|false]        help for reconcile-plan
      --idempotency-key string   Stable administration operation key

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

### `aiplex quota reconcile`

```text
Inspect a reconciliation plan and immutable receipt

Usage:
  aiplex quota reconcile <plan-id> [flags]

Examples:
  aiplex quota reconcile plan-0123

Flags:
  -h, --help[=true|false]   help for reconcile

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

### `aiplex quota reconcile-apply`

```text
Apply the exact reviewed terminal reconciliation

Usage:
  aiplex quota reconcile-apply <plan-id> [flags]

Examples:
  aiplex quota reconcile-apply plan-0123 --digest sha256:0123 --idempotency-key rec-2026-11-apply

Flags:
      --digest string            Exact reviewed plan digest
  -h, --help[=true|false]        help for reconcile-apply
      --idempotency-key string   Stable approval operation key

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

