---
title: aiplex budgets
sidebar_label: budgets
description: "Budgets: team and project limits above per-caller quota"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
A budget caps cost, tokens or requests for a team, project, access point or
other set of callers, over a calendar month, week or day (or tumbling N-hour
windows). Budgets form a tree: a request draws from its own budget and every
parent, and is refused when any one is exhausted. QuotaPlex enforces them, so
QuotaPlex must be enabled (aiplex dev --quota does this locally).

  aiplex budgets create platform --name "Platform team" --unit cost --currency USD --amount 250.00 --window month --group platform-eng
  aiplex budgets status platform
  aiplex budgets preview --group platform-eng --access-point ide

Cost budgets need a price for every model they count. A model with no price is
refused by default (--on-unknown-cost deny); allow_and_flag admits it and counts
it as unknown cost instead.

A cost budget counts model calls only, unless it is created or updated with
--include-tool-calls: then managed tool calls draw their price too, and a tool
call with no price is treated like a model with no price. Deployment actions are
not tool calls for this purpose: they are never charged or refused by it.

Usage:
  aiplex budgets [flags]
  aiplex budgets [command]

Aliases:
  budgets, budget

Examples:
  aiplex budgets list
  aiplex budgets status platform

Available Commands:
  list        List budgets (admin or deployer)
  get         Show one budget and where it stands
  create      Create (or with --update replace) a budget
  update      Change a budget's limit, window, parent or members
  delete      Delete a budget
  status      Show spent, reserved and remaining for the current window
  preview     Which budgets would a request draw from, and why (admin; changes nothing)
  adjustments Manage per-principal / per-actor budget overrides and adjustments
  top-up      Grant an expiring top-up to a principal or actor budget partition
  bulk-adjust Validate or apply per-principal budget adjustments from a file
  replay      Simulate budget changes against a local usage ledger snapshot

Flags:
  -h, --help[=true|false]   help for budgets

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex budgets [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex budgets list`

```text
List budgets (admin or deployer)

Usage:
  aiplex budgets list [flags]

Aliases:
  list, ls

Examples:
  aiplex budgets list
  aiplex budgets list -o json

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

### `aiplex budgets get`

```text
Show one budget and where it stands

Usage:
  aiplex budgets get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex budgets get platform
  aiplex budgets get platform -o yaml > budget.yaml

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

### `aiplex budgets create`

```text
Creates a budget, or replaces it with --update. A budget needs a limit (--unit,
--amount, and --currency for cost) and a window. Select members with --group,
--user, --agent, --client, --access-point or --project. Provider, surface and
model filters only narrow membership. Only shared budgets can draw through
child budgets. A partitioned budget with filters requires a member.

--update replaces the whole specification of an existing budget at its current
revision (the CLI reads it for you): members, the parent and any other field
you do not give again are removed, and a field with a default (such as the
alert thresholds) returns to it. The output says Replaced and which revision
the write expected. To change some fields and keep the rest, use
'aiplex budgets update'.

Group names and user subjects are qualified with the identity provider you are
signed in with, and the output names it. For the groups or users of another
configured user identity provider, name it with --group-provider
<user-provider-id> (see: aiplex identity user-providers list); a provider that
does not exist is refused before anything is written. Use
'aiplex budgets create -f budget.yaml' to give the full specification. The file
may be a bare specification or, with --update, the record printed by
'aiplex budgets get -o yaml'. A record's revision is pinned: the write is
refused (exit 5) if the budget has changed since the record was read, rather
than replacing that change. --expected-revision pins a revision explicitly; a
positive one needs --update, and 0 requires that the budget does not exist.

Usage:
  aiplex budgets create <id> [flags]

Examples:
  aiplex budgets create platform --name "Platform team" --unit cost --currency USD --amount 250.00 --window month --group platform-eng
  aiplex budgets create engineering --unit tokens --amount 50000000 --window month
  aiplex budgets create platform-chat --parent engineering --unit tokens --amount 10000000 --window week --access-point ide
  aiplex budgets create ci --unit requests --amount 5000 --window 6h --agent "${AGENT_PRINCIPAL:?set the agent principal ID}"
  aiplex budgets create seat --unit cost --currency USD --amount 10.00 --window rolling --hours 5 --group platform-eng --partition per_principal
  aiplex budgets create vertex-1p --unit cost --currency USD --amount 50.00 --window 336h --anchor 2026-03-10T06:00:00Z --surface vertex-shared --model-prefix gemini- --group platform-eng
  aiplex budgets create entra-eng --unit tokens --amount 5000000 --window month --group eng --group-provider entra

Flags:
      --access-point strings               Member access point ID, repeatable
      --agent strings                      Agent principal ID from aiplex agents identity get, repeatable
      --amount string                      Limit as an exact decimal, such as 250.00 (cost) or 1000000 (tokens, requests)
      --anchor string                      RFC 3339 UTC timestamp ending in Z anchoring tumbling windows (for example 2026-03-10T06:00:00Z)
      --client strings                     Member client registration ID, repeatable
      --currency string                    Currency for a cost budget (for example USD); must match a money meter of the quota policy
      --expected-revision uint             Revision the budget must be at (pinned, not read for you; a positive one needs --update, 0 requires that it does not exist)
  -f, --file string                        JSON or YAML specification or budget record, or - for stdin (instead of the flags)
      --group strings                      Member group name from your identity provider (or the one named by --group-provider), repeatable
      --group-provider string              User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]                  help for create
      --hours int                          Window duration in hours for rolling (or tumbling) windows
      --include-agent-calls[=true|false]   Cost and tokens budgets: also count agent-to-agent calls (a2aplex); --include-agent-calls=false turns it off
      --include-tool-calls[=true|false]    Cost budgets: also count managed tool calls at their price (off by default: model calls only; deployment actions are never counted by it); --include-tool-calls=false turns it off
      --metering-basis string              Cost budgets: net (default, after contract discounts) or gross spend
      --minutes int                        Window duration in minutes for rolling (or tumbling) windows
      --model strings                      Restrict matches to model ID, repeatable
      --model-prefix strings               Restrict matches to models starting with a case-sensitive prefix, repeatable
      --name string                        Display name
      --on-unknown-cost string             Cost budgets: deny (default) refuses a model with no price; allow_and_flag admits it and counts it as unknown cost
      --override-group string              Override group ID for partitioned precedence competition
      --parent string                      Parent budget ID (a request also draws from every ancestor)
      --partition string                   Counter partition mode: shared (default), per_principal, per_actor, per_principal_model or per_principal_project
      --precedence int                     Precedence within override-group (higher wins)
      --project strings                    Member project label (set on an access point with its project field), repeatable
      --provider strings                   Restrict matches to provider ID, repeatable
      --refusal-message string             Your text for the callers this budget refuses once it is exhausted, those who reach it through a child budget included (at most 512 characters)
      --self-service-topup[=true|false]    Offer the self-service top-up link when this budget refuses a call, and accept top-up requests for it (--self-service-topup=false suits an emergency block) (default true)
      --surface strings                    Restrict matches to model-surface ID, repeatable
      --threshold ints                     Alert threshold in percent, repeatable (default 50, 80, 100)
      --timezone string                    IANA time zone of a calendar window (default UTC)
      --unit string                        What the budget caps: cost, tokens or requests
      --update[=true|false]                If the budget exists, replace its whole specification at the current revision (fields you omit are removed)
      --user strings                       Member user (subject at the identity provider, principal id, or name@localhost in aiplex dev), repeatable
      --window string                      month, week (starts Monday), day, rolling (with --hours or --minutes), or a tumbling window such as 6h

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

### `aiplex budgets update`

```text
Reads the budget, applies the flags you give and saves it with the revision it
read, so a concurrent change is not overwritten. Fields you do not name are
kept. Members are changed with --add KIND=VALUE and --remove KIND=VALUE, where
KIND is group, user, agent, client, access-point, project, provider, surface,
model or model-prefix (--surface and --model-prefix can also replace those
selectors directly). Groups and user subjects are qualified with the identity
provider you are signed in with; --group-provider <user-provider-id> names
another configured user identity provider for every group= and user= value.
Changing the unit, currency, partition or window starts a new counter; changing
only the amount keeps the spend so far.

With -f the file replaces the whole specification instead (fields it omits are
removed), then any other flags are applied to it; the output says Replaced and
which revision the write expected. The file may be a bare specification or the
record printed by 'aiplex budgets get -o yaml'. A record's revision is pinned:
the write is refused (exit 5) if the budget has changed since the record was
read, rather than replacing that change. --expected-revision pins a revision
for -f explicitly. A bare specification is written at the revision read just
before the write.

Usage:
  aiplex budgets update <id> [flags]

Examples:
  aiplex budgets update platform --amount 400.00
  aiplex budgets update platform --add group=data-eng --remove project=old
  aiplex budgets update platform --add group=eng --group-provider entra
  aiplex budgets update platform --include-tool-calls
  aiplex budgets update platform --window 336h --anchor 2026-03-10T06:00:00Z
  aiplex budgets get platform -o yaml > budget.yaml   # edit, then:
  aiplex budgets update platform -f budget.yaml

Flags:
      --add stringArray                    Add a member: KIND=VALUE (group, user, agent, client, access-point, project, provider, surface, model, model-prefix), repeatable
      --amount string                      Limit as an exact decimal, such as 250.00 (cost) or 1000000 (tokens, requests)
      --anchor string                      RFC 3339 UTC timestamp ending in Z anchoring tumbling windows (for example 2026-03-10T06:00:00Z)
      --clear-anchor[=true|false]          Remove the tumbling window anchor (reverts to the default UTC midnight anchor)
      --currency string                    Currency for a cost budget (for example USD); must match a money meter of the quota policy
      --expected-revision uint             With -f: revision the budget must be at (pinned, not read for you). Default: the revision of a record file, else the current one, read for you
  -f, --file string                        Replace the whole specification from a JSON or YAML file or budget record (fields it omits are removed), or - for stdin
      --group-provider string              User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]                  help for update
      --hours int                          Window duration in hours for rolling (or tumbling) windows
      --include-agent-calls[=true|false]   Cost and tokens budgets: also count agent-to-agent calls (a2aplex); --include-agent-calls=false turns it off
      --include-tool-calls[=true|false]    Cost budgets: also count managed tool calls at their price (off by default: model calls only; deployment actions are never counted by it); --include-tool-calls=false turns it off
      --metering-basis string              Cost budgets: net (default, after contract discounts) or gross spend
      --minutes int                        Window duration in minutes for rolling (or tumbling) windows
      --model-prefix strings               Restrict matches to models starting with a case-sensitive prefix, repeatable
      --name string                        Display name
      --on-unknown-cost string             Cost budgets: deny (default) refuses a model with no price; allow_and_flag admits it and counts it as unknown cost
      --override-group string              Override group ID for partitioned precedence competition
      --parent string                      Parent budget ID (a request also draws from every ancestor)
      --partition string                   Counter partition mode: shared (default), per_principal, per_actor, per_principal_model or per_principal_project
      --precedence int                     Precedence within override-group (higher wins)
      --refusal-message string             Your text for the callers this budget refuses once it is exhausted, those who reach it through a child budget included (at most 512 characters)
      --remove stringArray                 Remove a member: KIND=VALUE, repeatable
      --self-service-topup[=true|false]    Offer the self-service top-up link when this budget refuses a call, and accept top-up requests for it (--self-service-topup=false suits an emergency block) (default true)
      --surface strings                    Restrict matches to model-surface ID, repeatable
      --threshold ints                     Alert threshold in percent, repeatable (default 50, 80, 100)
      --timezone string                    IANA time zone of a calendar window (default UTC)
      --unit string                        What the budget caps: cost, tokens or requests
      --window string                      month, week (starts Monday), day, rolling (with --hours or --minutes), or a tumbling window such as 6h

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

### `aiplex budgets delete`

```text
Stops the budget from being enforced. Its counters stay in the quota store until their windows end, so recreating it with the same unit and window resumes them. A budget with children cannot be deleted.

Usage:
  aiplex budgets delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex budgets delete platform --yes

Flags:
  -h, --help[=true|false]   help for delete
  -y, --yes[=true|false]    Do not ask for confirmation (required when there is no terminal)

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

### `aiplex budgets status`

```text
Members of a budget see its spent, reserved and remaining amounts. Operators also
see unknown-cost requests, threshold events and each child budget.

With the admin role, --top-spenders adds the ten principals with the most usage in
the window. The API sums them from the usage ledger, which takes longer the more
calls the window holds.

Usage:
  aiplex budgets status <id> [flags]

Examples:
  aiplex budgets status platform
  aiplex budgets status seat-default --scope-key principal:alice
  aiplex budgets status platform --top-spenders
  aiplex budgets status platform -o json

Flags:
  -h, --help[=true|false]           help for status
      --scope-key string            Partition scope key (e.g. principal-model:alice/google/gemini-2.5-pro); operators or members inspecting their own compound partition
      --top-spenders[=true|false]   Add the principals with the most usage in the window (admin role)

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

### `aiplex budgets preview`

```text
Answers, for a hypothetical caller and access point, which budgets a request would
draw from, whether each matches the caller directly or only through a child, and
which selector matched. With -f a draft budget is validated as if saved and
included, so you can review a change before applying it with create or update.

The caller is hypothetical: nothing in it is verified. A real request uses the
groups of its verified token. --group and --user are qualified with the
identity provider you are signed in with, or with the user identity provider
named by --group-provider, and the output names it.

Usage:
  aiplex budgets preview [flags]

Examples:
  aiplex budgets preview --group platform-eng --access-point ide
  aiplex budgets preview --user alice@localhost --plane mcplex
  aiplex budgets preview --group platform-eng --provider openai --model gpt-4o
  aiplex budgets preview --group platform-eng --surface vertex-shared --model gemini-2.5-pro
  aiplex budgets preview --group platform-eng -f new-budget.yaml

Flags:
      --access-point string     Access point the request enters through (its project label applies)
      --agent strings           Caller's agent ID
      --client string           Caller's client registration ID
  -f, --file string             A draft budget (JSON or YAML) to validate and include; not saved
      --group strings           Caller's group name, repeatable
      --group-provider string   User identity provider ID the caller's --group and --user belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]       help for preview
      --model string            Target model ID
      --plane string            llmplex (default), mcplex or a2aplex
      --provider string         Target provider ID
      --surface string          Target model-surface ID
      --user string             Caller's user (principal id or name@localhost)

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

### `aiplex budgets adjustments`

```text
Inspect, replace, or remove per-principal and per-actor limit overrides and
expiring top-ups targeting a partitioned budget or override_group.

Usage:
  aiplex budgets adjustments [flags]
  aiplex budgets adjustments [command]

Aliases:
  adjustments, adjustment, adj

Examples:
  aiplex budgets adjustments list seat-default
  aiplex budgets adjustments set seat-default --scope-key alice --override-limit 150.00 --unit cost --currency USD
  aiplex budgets adjustments delete --override-group dev-pool --scope-key principal:alice --yes

Available Commands:
  list        List adjustments for a budget or override group
  set         Update one limit override or replace the full adjustment from a file
  delete      Delete an adjustment for a principal or actor

Flags:
  -h, --help[=true|false]   help for adjustments

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex budgets adjustments [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex budgets adjustments list`

```text
List adjustments for a budget or override group

Usage:
  aiplex budgets adjustments list [budget-id] [flags]

Aliases:
  list, ls

Examples:
  aiplex budgets adjustments list seat-default
  aiplex budgets adjustments list --override-group dev-pool --scope-key alice

Flags:
  -h, --help[=true|false]       help for list
      --override-group string   Target override group instead of a single budget
      --scope-key string        Filter by partition scope key (e.g. principal:<id> or actor:<id>)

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

#### `aiplex budgets adjustments set`

```text
Use --override-limit to set one override while preserving top-ups and other
selectors. The write uses the revision read from the server or the pinned
--expected-revision. Use -f only to replace the entire adjustment, including
its top-ups. A zero base limit still allows matching top-ups. To stop all
calls, set zero on a dedicated request budget without grants.

Usage:
  aiplex budgets adjustments set [budget-id] [flags]

Examples:
  aiplex budgets adjustments set seat-default --scope-key alice --override-limit 50.00 --model gemini-2.5-pro --reason "launch week"
  aiplex budgets adjustments set --override-group dev-pool --scope-key principal:bob -f adjustment.json

Flags:
      --currency string          ISO currency for inline cost --override-limit (e.g. USD)
      --entry-id string          Entry ID for inline --override-limit (default: override)
      --expected-revision uint   Expected revision (If-Match). Default: file revision or current server revision
      --expires-at string        Optional RFC3339 expiry timestamp for inline --override-limit
  -f, --file string              Adjustment specification file (JSON or YAML; use '-' for stdin)
  -h, --help[=true|false]        help for set
      --model string             Optional model selector for inline --override-limit
      --override-group string    Target override group instead of a single budget
      --override-limit string    Update the matching override and preserve all other entries
      --reason string            Optional audit reason for inline --override-limit
      --scope-key string         Partition scope key (e.g. principal:<id>, actor:<id>, or <id>)
      --unit string              Unit for inline --override-limit: cost, tokens, or requests
      --window-id string         Optional window ID selector for inline --override-limit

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

#### `aiplex budgets adjustments delete`

```text
Delete an adjustment for a principal or actor

Usage:
  aiplex budgets adjustments delete [budget-id] [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex budgets adjustments delete seat-default --scope-key alice --yes
  aiplex budgets adjustments delete --override-group dev-pool --adj-id adj-123 --expected-revision 2 --yes

Flags:
      --adj-id string            Canonical adjustment resource ID to delete
      --expected-revision uint   Expected revision (If-Match)
  -h, --help[=true|false]        help for delete
      --override-group string    Target override group instead of a single budget
      --scope-key string         Partition scope key (e.g. principal:<id> or actor:<id>)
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

### `aiplex budgets top-up`

```text
Grant an expiring top-up to a principal or actor budget partition

Usage:
  aiplex budgets top-up [budget-id] [flags]

Examples:
  aiplex budgets top-up seat-default --scope-key alice --amount 25.00 --expires-in 24h --reason "incident response"
  aiplex budgets top-up --override-group dev-pool --scope-key principal:bob --amount 100.00 --expires-at 2026-12-31T23:59:59Z

Flags:
      --amount string           Positive top-up amount in the budget's unit
      --currency string         Optional ISO currency check for cost budgets
      --entry-id string         Stable ID for safe retries of this grant (auto-generated if omitted)
      --expires-at string       Top-up RFC3339 expiration timestamp
      --expires-in string       Top-up lifetime duration (e.g. 24h, 30m)
  -h, --help[=true|false]       help for top-up
      --model string            Optional model selector
      --override-group string   Target override group instead of a single budget
      --reason string           Optional audit reason
      --scope-key string        Partition scope key (e.g. principal:<id>, actor:<id>, or <id>)
      --unit string             Optional unit check (cost, tokens, or requests)
      --window-id string        Optional window ID selector
      --window-start string     Optional RFC3339 window start pin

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

### `aiplex budgets bulk-adjust`

```text
Apply per-principal or per-scope budget adjustments from a JSON or YAML file of
up to 16 MiB. The file is either a full bulk adjustment object or a plain list
of items combined with flags. Use --dry-run to validate every row without
changing anything.

The command sends 1,000 rows per request, in file order, and stops at the first
request without a definite answer. To continue, run the same command with the
same --idempotency-key: rows that were applied are not applied again. The key is
printed before the first request. Never reuse a key for other rows. If the API's
rate limit is reached, the command says how long it waits and goes on.

A file with two rows for one scope is refused. Only top-ups can repeat a scope,
if every row for it has its own entry_id.

Rows count from 0. The command exits with 1 if any row was not applied or, in a
dry run, is not valid.

Usage:
  aiplex budgets bulk-adjust <budget-id> [flags]

Examples:
  aiplex budgets bulk-adjust seat-default --file adjustments.yaml --mode top_up --unit cost --currency USD --expires-in-seconds 86400 --dry-run
  aiplex budgets bulk-adjust seat-default -f adjustments.json --mode override_limit --unit cost --currency USD --idempotency-key batch-2026-12

Flags:
      --currency string          ISO currency code for cost adjustments (e.g. USD)
      --dry-run[=true|false]     Validate all rows without applying changes
      --expires-at string        RFC3339 expiration timestamp for top-ups
      --expires-in-seconds int   Top-up lifetime in seconds
  -f, --file string              JSON or YAML bulk adjustments file, or - for stdin
  -h, --help[=true|false]        help for bulk-adjust
      --idempotency-key string   Names this set of rows, so that a repeat applies nothing twice (generated and printed if omitted)
      --mode string              Adjustment mode: top_up or override_limit
      --model string             Optional model selector
      --reason string            Optional audit reason
      --unit string              Budget unit: cost, tokens, or requests
      --window string            Target window ID for multi-window budgets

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

### `aiplex budgets replay`

```text
Replay completed single-attempt managed model exchanges against a fixed
budget snapshot in memory. Supports requests and settled gross USD costs.
Historical observed costs stand in for admission bounds. Each simulation starts
with empty counters and uses only the eligible records in the file.

Usage:
  aiplex budgets replay [flags]

Examples:
  aiplex usage records --since 2026-04-01T00:00:00Z --until 2026-04-08T00:00:00Z --all -o json > ledger.json
  aiplex budgets replay --records ledger.json --budgets candidate.json --baseline baseline.json -o json

Flags:
      --baseline string     Baseline JSON array of budget specifications
      --budgets string      Candidate JSON array of budget specifications
  -h, --help[=true|false]   help for replay
      --records string      Complete JSON output of usage records --all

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

