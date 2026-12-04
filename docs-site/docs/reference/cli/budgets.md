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

Flags:
  -h, --help   help for budgets

Global Flags:
      --context string   Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug            Show debug output, including raw API errors
      --no-color         Disable colour (also: NO_COLOR=1)
  -o, --output string    Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string     Bearer token (env: AIPLEX_TOKEN)
      --url string       AIPlex API URL (env: AIPLEX_URL)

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
  -h, --help   help for list

Global Flags:
      --context string   Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug            Show debug output, including raw API errors
      --no-color         Disable colour (also: NO_COLOR=1)
  -o, --output string    Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string     Bearer token (env: AIPLEX_TOKEN)
      --url string       AIPlex API URL (env: AIPLEX_URL)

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
  -h, --help   help for get

Global Flags:
      --context string   Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug            Show debug output, including raw API errors
      --no-color         Disable colour (also: NO_COLOR=1)
  -o, --output string    Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string     Bearer token (env: AIPLEX_TOKEN)
      --url string       AIPlex API URL (env: AIPLEX_URL)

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
--amount, and --currency for cost), a window and, usually, members. Without
members a budget draws only through its child budgets.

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
  aiplex budgets create ci --unit requests --amount 5000 --window 6h --agent spiffe://example/ci
  aiplex budgets create seat --unit cost --currency USD --amount 10.00 --window rolling --hours 5 --partition per_principal
  aiplex budgets create entra-eng --unit tokens --amount 5000000 --window month --group eng --group-provider entra

Flags:
      --access-point strings     Member access point ID, repeatable
      --agent strings            Member agent ID, repeatable
      --amount string            Limit as an exact decimal, such as 250.00 (cost) or 1000000 (tokens, requests)
      --client strings           Member client registration ID, repeatable
      --currency string          Currency for a cost budget (for example USD); must match a money meter of the quota policy
      --expected-revision uint   Revision the budget must be at (pinned, not read for you; a positive one needs --update, 0 requires that it does not exist)
  -f, --file string              JSON or YAML specification or budget record, or - for stdin (instead of the flags)
      --group strings            Member group name from your identity provider (or the one named by --group-provider), repeatable
      --group-provider string    User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help                     help for create
      --hours int                Window duration in hours for rolling (or tumbling) windows
      --include-agent-calls      Cost and tokens budgets: also count agent-to-agent calls (a2aplex); --include-agent-calls=false turns it off
      --include-tool-calls       Cost budgets: also count managed tool calls at their price (off by default: model calls only; deployment actions are never counted by it); --include-tool-calls=false turns it off
      --minutes int              Window duration in minutes for rolling (or tumbling) windows
      --model strings            Restrict matches to model ID, repeatable
      --name string              Display name
      --on-unknown-cost string   Cost budgets: deny (default) refuses a model with no price; allow_and_flag admits it and counts it as unknown cost
      --override-group string    Override group ID for partitioned precedence competition
      --parent string            Parent budget ID (a request also draws from every ancestor)
      --partition string         Counter partition mode: shared (default), per_principal or per_actor
      --precedence int           Precedence within override-group (higher wins)
      --project strings          Member project label (set on an access point with its project field), repeatable
      --provider strings         Restrict matches to provider ID, repeatable
      --threshold ints           Alert threshold in percent, repeatable (default 50, 80, 100)
      --timezone string          IANA time zone of a calendar window (default UTC)
      --unit string              What the budget caps: cost, tokens or requests
      --update                   If the budget exists, replace its whole specification at the current revision (fields you omit are removed)
      --user strings             Member user (subject at the identity provider, principal id, or name@localhost in aiplex dev), repeatable
      --window string            month, week (starts Monday), day, rolling (with --hours or --minutes), or a tumbling window such as 6h

Global Flags:
      --context string   Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug            Show debug output, including raw API errors
      --no-color         Disable colour (also: NO_COLOR=1)
  -o, --output string    Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string     Bearer token (env: AIPLEX_TOKEN)
      --url string       AIPlex API URL (env: AIPLEX_URL)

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
KIND is group, user, agent, client, access-point, project, provider or model.
Groups and user subjects are qualified with the identity provider you are
signed in with; --group-provider <user-provider-id> names another configured
user identity provider for every group= and user= value.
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
  aiplex budgets get platform -o yaml > budget.yaml   # edit, then:
  aiplex budgets update platform -f budget.yaml

Flags:
      --add stringArray          Add a member: KIND=VALUE (group, user, agent, client, access-point, project, provider, model), repeatable
      --amount string            Limit as an exact decimal, such as 250.00 (cost) or 1000000 (tokens, requests)
      --currency string          Currency for a cost budget (for example USD); must match a money meter of the quota policy
      --expected-revision uint   With -f: revision the budget must be at (pinned, not read for you). Default: the revision of a record file, else the current one, read for you
  -f, --file string              Replace the whole specification from a JSON or YAML file or budget record (fields it omits are removed), or - for stdin
      --group-provider string    User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help                     help for update
      --hours int                Window duration in hours for rolling (or tumbling) windows
      --include-agent-calls      Cost and tokens budgets: also count agent-to-agent calls (a2aplex); --include-agent-calls=false turns it off
      --include-tool-calls       Cost budgets: also count managed tool calls at their price (off by default: model calls only; deployment actions are never counted by it); --include-tool-calls=false turns it off
      --minutes int              Window duration in minutes for rolling (or tumbling) windows
      --name string              Display name
      --on-unknown-cost string   Cost budgets: deny (default) refuses a model with no price; allow_and_flag admits it and counts it as unknown cost
      --override-group string    Override group ID for partitioned precedence competition
      --parent string            Parent budget ID (a request also draws from every ancestor)
      --partition string         Counter partition mode: shared (default), per_principal or per_actor
      --precedence int           Precedence within override-group (higher wins)
      --remove stringArray       Remove a member: KIND=VALUE, repeatable
      --threshold ints           Alert threshold in percent, repeatable (default 50, 80, 100)
      --timezone string          IANA time zone of a calendar window (default UTC)
      --unit string              What the budget caps: cost, tokens or requests
      --window string            month, week (starts Monday), day, rolling (with --hours or --minutes), or a tumbling window such as 6h

Global Flags:
      --context string   Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug            Show debug output, including raw API errors
      --no-color         Disable colour (also: NO_COLOR=1)
  -o, --output string    Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string     Bearer token (env: AIPLEX_TOKEN)
      --url string       AIPlex API URL (env: AIPLEX_URL)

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
  -h, --help   help for delete
  -y, --yes    Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string   Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug            Show debug output, including raw API errors
      --no-color         Disable colour (also: NO_COLOR=1)
  -o, --output string    Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string     Bearer token (env: AIPLEX_TOKEN)
      --url string       AIPlex API URL (env: AIPLEX_URL)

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
see unknown-cost requests, threshold events, each child budget and, with the
admin role, the top spenders by principal from the usage ledger.

Usage:
  aiplex budgets status <id> [flags]

Examples:
  aiplex budgets status platform
  aiplex budgets status seat-default --scope-key principal:alice
  aiplex budgets status platform -o json

Flags:
  -h, --help               help for status
      --scope-key string   Partition scope key (e.g. principal:<id> or actor:<id>; operators only)

Global Flags:
      --context string   Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug            Show debug output, including raw API errors
      --no-color         Disable colour (also: NO_COLOR=1)
  -o, --output string    Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string     Bearer token (env: AIPLEX_TOKEN)
      --url string       AIPlex API URL (env: AIPLEX_URL)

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
  aiplex budgets preview --group platform-eng -f new-budget.yaml

Flags:
      --access-point string     Access point the request enters through (its project label applies)
      --agent strings           Caller's agent ID
      --client string           Caller's client registration ID
  -f, --file string             A draft budget (JSON or YAML) to validate and include; not saved
      --group strings           Caller's group name, repeatable
      --group-provider string   User identity provider ID the caller's --group and --user belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help                    help for preview
      --model string            Target model ID
      --plane string            llmplex (default), mcplex or a2aplex
      --provider string         Target provider ID
      --user string             Caller's user (principal id or name@localhost)

Global Flags:
      --context string   Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug            Show debug output, including raw API errors
      --no-color         Disable colour (also: NO_COLOR=1)
  -o, --output string    Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string     Bearer token (env: AIPLEX_TOKEN)
      --url string       AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

