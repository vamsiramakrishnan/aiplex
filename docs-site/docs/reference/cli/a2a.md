---
title: aiplex a2a
sidebar_label: a2a
description: "Invoke connected agents, discover A2A agents and inspect delegations"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
A2APlex reaches agents two ways. Deployed A2A agents are listed with 'agents'
and 'card'. Cloud agents (Google, AWS, Foundry, Copilot Studio) are reached
through an agent connection, which pins the agent's endpoint and the identity
reference used to call it:

  aiplex resources apply agent-connection bedrock -f connection.yaml
  aiplex a2a connections list
  aiplex a2a invoke bedrock --operation invoke --payload '{"input":"hello"}'

Delegations are reported history: a record says that someone reported one agent
handing a task to another. The caller, callee and user it names are as reported
and not verified, and it does not show that the call happened or was authorized.
Only the reporter (reported_by) comes from a verified credential.

Usage:
  aiplex a2a [flags]
  aiplex a2a [command]

Examples:
  aiplex a2a agents
  aiplex a2a connections list
  aiplex a2a delegations list --agent research-agent

Available Commands:
  agents      List running A2A agents
  card        Get the Agent Card for a deployed A2A agent
  invoke      Invoke the cloud agent behind an agent connection
  delegations List, read and update the delegation history
  connections List, inspect and delete agent connections
  shared      Create, share, fork, invoke and govern reusable agents

Flags:
  -h, --help[=true|false]   help for a2a

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex a2a [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex a2a agents`

```text
List running A2A agents

Usage:
  aiplex a2a agents [flags]

Examples:
  aiplex a2a agents

Flags:
  -h, --help[=true|false]   help for agents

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

### `aiplex a2a card`

```text
Get the Agent Card for a deployed A2A agent

Usage:
  aiplex a2a card <instance-id> [flags]

Examples:
  aiplex a2a card research-agent

Flags:
  -h, --help[=true|false]   help for card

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

### `aiplex a2a invoke`

```text
Sends one invocation through the gateway to the agent an agent connection
points at, with the connection's identity reference. The reply is the provider's
own and is written to stdout as it arrives, so a streamed (server-sent events)
reply appears incrementally. The payload is sent as given and is not logged.

The operation is the provider's: 'invoke' for Google Agent Runtime and AWS
AgentCore Runtime, 'agent-responses' for Foundry agents, 'start-conversation'
and others for Copilot Studio. The caller needs the grant
a2a:agent:<connection>:<operation> (or an authorized share grant on the
connection when invoked through --access-point); without it the call is refused
(exit 3).

With -o json (or yaml) the whole reply is read first and printed as one object
with the HTTP status, content type, request id, upstream request id (when
present) and body.

Usage:
  aiplex a2a invoke <connection> --operation <operation> [--access-point <ap>] [--payload '<json>' | --payload-file <file>|-] [flags]

Examples:
  aiplex a2a invoke bedrock --operation invoke --payload '{"input":"hello"}'
  aiplex a2a invoke bedrock --access-point local --operation invoke --payload '{"input":"hello"}'
  aiplex a2a invoke vertex --operation invoke --session s-1 --payload-file request.json
  echo '{"input":"hi"}' | aiplex a2a invoke bedrock --operation invoke --payload-file - -o json

Flags:
      --accept string         Reply type to ask the provider for
      --access-point string   Invoke through an access point (/ap/<id>/agents/<agent>/invoke)
      --content-type string   Content type of the payload, when the provider needs one
  -h, --help[=true|false]     help for invoke
      --operation string      The provider's operation, such as invoke (required)
      --payload string        JSON payload, sent as given
      --payload-file string   Read the JSON payload from a file, or - for stdin
      --qualifier string      Provider qualifier, such as an AgentCore runtime version
      --session string        Provider session ID to continue
      --tags string           Comma-separated correlation tags sent in X-AIPlex-Tags (key=value,...)
      --watermark string      Provider watermark to resume a conversation from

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

### `aiplex a2a delegations`

```text
Delegations are reported history, not proof: the caller, callee and user are as reported and not verified, and a record does not show that the call happened or was authorized. Reported by is the verified principal of the request that recorded it.

Usage:
  aiplex a2a delegations [flags]
  aiplex a2a delegations [command]

Aliases:
  delegations, delegation, del

Examples:
  aiplex a2a delegations list --agent research-agent --limit 20
  aiplex a2a delegations chain d-1

Available Commands:
  record      Record reported delegation history; does not invoke an agent
  list        List recent delegations, optionally for one agent
  get         Show one delegation
  chain       Show a delegation and every delegation made under it
  update      Move a reported delegation to a new status

Flags:
  -h, --help[=true|false]   help for delegations

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex a2a delegations [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex a2a delegations record`

```text
Record reported delegation history; does not invoke an agent

Usage:
  aiplex a2a delegations record [flags]

Examples:
  aiplex a2a delegations record --caller orchestrator --callee researcher --task research

Flags:
      --callee string       Callee agent ID as reported; not verified (required)
      --caller string       Caller agent ID as reported; not verified (required)
  -h, --help[=true|false]   help for record
  -t, --task string         Task type as reported (required)
  -u, --user string         User ID as reported; not verified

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

#### `aiplex a2a delegations list`

```text
List recent delegations, optionally for one agent

Usage:
  aiplex a2a delegations list [--agent <id>] [--limit N] [--cursor <token>] [flags]

Aliases:
  list, ls

Examples:
  aiplex a2a delegations list
  aiplex a2a delegations list --agent research-agent --limit 20 -o json

Flags:
      --agent string        Only delegations where this agent is the caller or callee
      --cursor string       Continue from the next_cursor of a previous page (pass --cursor '' for page 1 with a cursor)
  -h, --help[=true|false]   help for list
      --limit int           How many to list (1-1000; the API's default is 50)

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

#### `aiplex a2a delegations get`

```text
Show one delegation

Usage:
  aiplex a2a delegations get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex a2a delegations get d-1
  aiplex a2a delegations get d-1 -o yaml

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

#### `aiplex a2a delegations chain`

```text
Shows the delegation and all its descendants, parents before children. The
API refuses a chain it cannot return whole (more than 10,000 spans, or a loop)
instead of returning part of it. Delegations are reported history, not proof: the caller, callee and user are as reported and not verified, and a record does not show that the call happened or was authorized. Reported by is the verified principal of the request that recorded it.

Usage:
  aiplex a2a delegations chain <id> [flags]

Examples:
  aiplex a2a delegations chain d-1 -o json

Flags:
  -h, --help[=true|false]   help for chain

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

#### `aiplex a2a delegations update`

```text
Sets the status of a delegation record. Pending or running records may move to
a later state; a completed or failed record is final (exit 5 if you try to change
it). Completing or failing a record also stamps its end time and duration.

The update replaces the record's error text. A record that already has one is
therefore refused until you say what to do with it: --error <text> to set new
text, or --clear-error to remove it. Delegations are reported history, not proof: the caller, callee and user are as reported and not verified, and a record does not show that the call happened or was authorized. Reported by is the verified principal of the request that recorded it.

Usage:
  aiplex a2a delegations update <id> --status <pending|running|completed|failed> [--error <text> | --clear-error] [flags]

Examples:
  aiplex a2a delegations update d-1 --status completed
  aiplex a2a delegations update d-2 --status failed --error 'upstream timeout'

Flags:
      --clear-error[=true|false]   Remove the stored error text
      --error string               Error text to store with the record
  -h, --help[=true|false]          help for update
      --status string              New status: pending, running, completed or failed (required)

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

### `aiplex a2a connections`

```text
An agent connection pins a cloud agent's endpoint and the identity reference
used to call it. Create or replace one with the generic resource command, then
invoke it with 'aiplex a2a invoke':

  aiplex resources apply agent-connection bedrock -f connection.yaml

Usage:
  aiplex a2a connections [flags]
  aiplex a2a connections [command]

Aliases:
  connections, connection, conn

Examples:
  aiplex a2a connections list
  aiplex a2a connections get bedrock

Available Commands:
  list        List agent connections
  get         Show one agent connection
  delete      Delete an agent connection
  share       Configure sharing grants and visibility on a saved agent connection (operators)
  trust       Show the earned trust summary for a saved agent connection
  quarantine  Refuse all calls until the quarantine is cleared (operators)

Flags:
  -h, --help[=true|false]   help for connections

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex a2a connections [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex a2a connections list`

```text
List agent connections

Usage:
  aiplex a2a connections list [flags]

Aliases:
  list, ls

Examples:
  aiplex a2a connections list
  aiplex a2a connections list -o json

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

#### `aiplex a2a connections get`

```text
Show one agent connection

Usage:
  aiplex a2a connections get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex a2a connections get bedrock
  aiplex a2a connections get bedrock -o yaml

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

#### `aiplex a2a connections delete`

```text
Delete an agent connection

Usage:
  aiplex a2a connections delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex a2a connections delete bedrock --yes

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

#### `aiplex a2a connections share`

```text
Configure sharing grants and visibility on a saved agent connection (operators)

Usage:
  aiplex a2a connections share <id> [--visibility private|shared|tenant] [--grant <kind>:<subject>:<verbs> ...] [flags]

Examples:
  aiplex a2a connections share bedrock --visibility shared --grant group:eng:read,invoke
  aiplex a2a connections share bedrock --visibility tenant --clear-grants

Flags:
      --clear-grants[=true|false]   Remove all explicit grants
      --grant stringArray           Share grant <kind>:<subject>:<verbs> (repeatable)
  -h, --help[=true|false]           help for share
      --owner-group string          Owning workforce group
      --owner-principal string      Owning principal ID
      --revision uint               Expected ACL revision (If-Match)
      --visibility string           Visibility: private, shared or tenant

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

#### `aiplex a2a connections trust`

```text
Show the earned trust summary for a saved agent connection

Usage:
  aiplex a2a connections trust <id> [flags]

Examples:
  aiplex a2a connections trust bedrock
  aiplex a2a connections trust bedrock -o json

Flags:
  -h, --help[=true|false]   help for trust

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

#### `aiplex a2a connections quarantine`

```text
Refuse all calls until the quarantine is cleared (operators)

Usage:
  aiplex a2a connections quarantine <id> [--reason <text>] [--clear] [flags]

Examples:
  aiplex a2a connections quarantine bedrock --reason 'Unexpected tool calls'
  aiplex a2a connections quarantine bedrock --clear --reason 'Reviewed'

Flags:
      --clear[=true|false]   Clear the quarantine, whether an operator or negative feedback caused it
  -h, --help[=true|false]    help for quarantine
      --reason string        Reason recorded with the quarantine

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

### `aiplex a2a shared`

```text
Create, share, fork, invoke and govern reusable agents

Usage:
  aiplex a2a shared [flags]
  aiplex a2a shared [command]

Examples:
  aiplex a2a shared list
  aiplex a2a shared create pr-reviewer --model mock-gpt --instructions 'Review diffs carefully.' --visibility shared
  aiplex a2a shared invoke pr-reviewer --access-point local --input 'Review this patch'

Available Commands:
  create      Create a shared agent and publish its initial immutable version
  list        List shared agents visible to you and their earned trust tiers
  get         Show metadata, spec, versions, sharing grants and trust for one shared agent
  publish     Publish a new immutable version of a shared agent
  share       Update visibility, grants or ownership on a shared agent
  fork        Fork an authorized shared agent version into your ownership with lineage provenance
  invoke      Invoke a shared agent with pinned skills and trust policy enforcement
  trust       Show the earned trust tier, Wilson lower bound and telemetry breakdown for a shared agent
  attest      Attest a shared agent version to the verified trust tier or revoke an attestation (admins)
  quarantine  Refuse all calls until the quarantine is cleared (operators)

Flags:
  -h, --help[=true|false]   help for shared

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex a2a shared [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex a2a shared create`

```text
Creates a shared agent and publishes its first immutable version.

With --model the version calls that model
through an access point. With --delegate it instead sends one managed invocation
to that saved agent connection, which the invoking caller must be allowed to
invoke. That is an invocation, not a delegation record: it records no
delegation history. A manifest with delegation.children runs its digest-pinned
shared agents in order through the same access point.

--tool-ref and --subagent-ref are descriptive references stored with the
version and shown by 'aiplex a2a shared get' as declared. Nothing calls those
tools or spawns those agents at run time, so no grant, budget or trust check
applies to them.

Usage:
  aiplex a2a shared create [<id>] (-f <manifest> | --model <model> | --delegate <connection>) [flags]

Examples:
  aiplex a2a shared create pr-reviewer --model mock-gpt --instructions 'Review Go diffs.' --skill-pin 'go-review@1.0.0|emerging'
  aiplex a2a shared create -f shared-agent.yaml

Flags:
      --access-point string        Publish through an access point
      --delegate string            Saved agent-connection ID this agent invokes when run (a managed invocation; records no delegation history)
      --description string         Short description
  -f, --file string                Shared agent manifest file (JSON or YAML)
      --grant stringArray          Share grant <kind>:<subject>:<verbs> (repeatable)
  -h, --help[=true|false]          help for create
      --instructions string        System prompt / instructions for model-backed execution
      --max-tokens int             Maximum output tokens
      --model string               Model reference served by an access point
      --name string                Display name (defaults to <id>)
      --notes string               Release notes
      --owner-group string         Owning workforce group
      --skill-pin stringArray      Pin a skill as <id>[@<version>][#<sha256:...>][|<min-tier>] (repeatable)
      --subagent-ref stringArray   Shared agent ID, stored with the version as a descriptive reference (checked for cycles); not called or spawned at run time (repeatable)
      --tag stringArray            Spec tag key=value (repeatable)
      --tool-ref stringArray       MCP tool name, stored with the version as a descriptive reference; not called at run time (repeatable)
      --version string             Initial version label (default 1.0.0)
      --visibility string          Visibility: private, shared or tenant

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

#### `aiplex a2a shared list`

```text
List shared agents visible to you and their earned trust tiers

Usage:
  aiplex a2a shared list [flags]

Aliases:
  list, ls

Examples:
  aiplex a2a shared list
  aiplex a2a shared list --access-point local --min-trust-tier emerging -o wide
  aiplex a2a shared list -o json

Flags:
      --access-point string      Discover through an access point (/ap/<id>/agents)
      --created-by-kind string   Filter by creator kind: user, agent or client
  -h, --help[=true|false]        help for list
      --min-trust-tier string    Minimum trust tier: unverified, emerging, trusted or verified
      --owner string             Filter by owner principal ID
      --owner-group string       Filter by owner group
      --query string             Substring match on ID, name or description
      --tag stringArray          Match metadata tag key=value (repeatable)
      --visibility string        Filter by visibility: private, shared or tenant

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

#### `aiplex a2a shared get`

```text
Show metadata, spec, versions, sharing grants and trust for one shared agent

Usage:
  aiplex a2a shared get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex a2a shared get pr-reviewer
  aiplex a2a shared get pr-reviewer -o json

Flags:
      --access-point string   Inspect through an access point
  -h, --help[=true|false]     help for get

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

#### `aiplex a2a shared publish`

```text
Publishes a new immutable version of a shared agent.

With --model the version calls that model
through an access point. With --delegate it instead sends one managed invocation
to that saved agent connection, which the invoking caller must be allowed to
invoke. That is an invocation, not a delegation record: it records no
delegation history. A manifest with delegation.children runs its digest-pinned
shared agents in order through the same access point.

--tool-ref and --subagent-ref are descriptive references stored with the
version and shown by 'aiplex a2a shared get' as declared. Nothing calls those
tools or spawns those agents at run time, so no grant, budget or trust check
applies to them.

Usage:
  aiplex a2a shared publish <id> (-f <manifest> | --model <model> | --delegate <connection>) --version <ver> [flags]

Examples:
  aiplex a2a shared publish pr-reviewer --model mock-gpt --instructions 'Updated prompt.' --version 1.1.0

Flags:
      --access-point string        Publish through an access point
      --delegate string            Saved agent-connection ID this agent invokes when run (a managed invocation; records no delegation history)
      --description string         Description
  -f, --file string                Shared agent spec manifest (JSON or YAML)
  -h, --help[=true|false]          help for publish
      --instructions string        System prompt / instructions
      --model string               Model reference
      --name string                Display name
      --notes string               Release notes
      --revision uint              Expected current revision (If-Match)
      --skill-pin stringArray      Pin a skill as <id>[@<version>][#<sha256:...>][|<min-tier>] (repeatable)
      --subagent-ref stringArray   Shared agent ID, stored with the version as a descriptive reference (checked for cycles); not called or spawned at run time (repeatable)
      --tool-ref stringArray       MCP tool name, stored with the version as a descriptive reference; not called at run time (repeatable)
      --version string             New immutable version label (required)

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

#### `aiplex a2a shared share`

```text
Update visibility, grants or ownership on a shared agent

Usage:
  aiplex a2a shared share <id> [--visibility private|shared|tenant] [--grant <kind>:<subject>:<verbs> ...] [flags]

Examples:
  aiplex a2a shared share pr-reviewer --visibility shared --grant group:eng:read,invoke
  aiplex a2a shared share pr-reviewer --visibility tenant --clear-grants

Flags:
      --access-point string         Update through an access point
      --clear-grants[=true|false]   Remove all explicit grants
      --grant stringArray           Replace grants with <kind>:<subject>:<verbs> (repeatable)
  -h, --help[=true|false]           help for share
      --owner-group string          Set owning workforce group
      --owner-principal string      Transfer owning principal ID
      --revision uint               Expected revision (defaults to current revision)
      --visibility string           Visibility: private, shared or tenant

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

#### `aiplex a2a shared fork`

```text
Fork an authorized shared agent version into your ownership with lineage provenance

Usage:
  aiplex a2a shared fork <source-id> <new-id> [flags]

Examples:
  aiplex a2a shared fork pr-reviewer my-reviewer --visibility private

Flags:
      --access-point string     Fork through an access point
      --description string      Description override
  -h, --help[=true|false]       help for fork
      --name string             Name for the forked agent
      --owner-group string      Owning workforce group
      --source-version string   Source version to fork (default latest)
      --version string          Initial version on the fork (default 1.0.0)
      --visibility string       Visibility on the fork: private (default), shared or tenant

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

#### `aiplex a2a shared invoke`

```text
Invoke a shared agent with pinned skills and trust policy enforcement

Usage:
  aiplex a2a shared invoke <id> (--input <text> | --payload '<json>' | --payload-file <file>|-) [flags]

Examples:
  aiplex a2a shared invoke pr-reviewer --access-point local --input 'Check this diff'
  aiplex a2a shared invoke pr-reviewer --input 'Check this diff' -o json

Flags:
      --access-point string   Invoke through an access point
      --digest string         Expected canonical sha256:... digest
  -h, --help[=true|false]     help for invoke
      --input string          Prompt text sent to the shared agent
      --operation string      Operation for versions that invoke an agent connection (--delegate; default invoke)
      --payload string        JSON payload (for versions that invoke an agent connection, --delegate)
      --payload-file string   Read JSON payload from file or - for stdin
      --session string        Optional session ID
      --version string        Immutable version to invoke (default latest)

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

#### `aiplex a2a shared trust`

```text
Show the earned trust tier, Wilson lower bound and telemetry breakdown for a shared agent

Usage:
  aiplex a2a shared trust <id> [flags]

Examples:
  aiplex a2a shared trust pr-reviewer
  aiplex a2a shared trust pr-reviewer -o json

Flags:
      --access-point string   Inspect through an access point
      --digest string         Inspect trust for a specific sha256:... digest
  -h, --help[=true|false]     help for trust
      --version string        Inspect trust for a specific version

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

#### `aiplex a2a shared attest`

```text
Attest a shared agent version to the verified trust tier or revoke an attestation (admins)

Usage:
  aiplex a2a shared attest <id> [--version <ver>] [--notes <text>] [--revoke] [flags]

Examples:
  aiplex a2a shared attest pr-reviewer --version 1.0.0 --notes 'Security approved'
  aiplex a2a shared attest pr-reviewer --version 1.0.0 --revoke

Flags:
      --digest string         Exact sha256:... digest to attest or revoke
  -h, --help[=true|false]     help for attest
      --notes string          Audit notes
      --revoke[=true|false]   Revoke an existing attestation
      --version string        Agent version to attest or revoke (default latest)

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

#### `aiplex a2a shared quarantine`

```text
Refuse all calls until the quarantine is cleared (operators)

Usage:
  aiplex a2a shared quarantine <id> [--reason <text>] [--clear] [flags]

Examples:
  aiplex a2a shared quarantine pr-reviewer --reason 'Unexpected tool calls'
  aiplex a2a shared quarantine pr-reviewer --clear --reason 'Reviewed'

Flags:
      --all-versions[=true|false]   Quarantine all versions, or clear all
      --clear[=true|false]          Clear the quarantine, whether an operator or negative feedback caused it
      --digest string               Exact sha256:... digest to quarantine or clear
  -h, --help[=true|false]           help for quarantine
      --reason string               Reason recorded with the quarantine
      --version string              Version to quarantine or clear (default latest)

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

