---
title: aiplex mcp
sidebar_label: mcp
description: "Connect MCP servers, list their tools and call them through the gateway"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
An MCP tool connection pins one MCP server URL, the credential the gateway
uses to call it (a secret reference, never a value) and which of its tools
callers may use. Expose it to callers by adding it to an access point:

  aiplex mcp connections add search --url https://mcp.example.com/mcp --auth bearer --secret-ref search-token
  aiplex mcp connections test search
  aiplex access-points create team --tool search --allow-groups eng

Usage:
  aiplex mcp [flags]
  aiplex mcp [command]

Examples:
  aiplex mcp connections list
  aiplex mcp connections add docs --url http://127.0.0.1:3000/mcp

Available Commands:
  connections Add, list, inspect, test and delete MCP tool connections
  registry    Search the MCP Registry and import a remote server as a tool connection
  anvil       Preview or connect read tools from an Anvil SDK manifest
  serve       Run a read-only MCP server on stdio that lets a coding agent inspect AIPlex
  code        Compose governed reads with search and execute over MCP or run a CEL expression
  sdk         Generate or watch one composable SDK for the caller's read tools
  task        Plan a read-only task, run it with a verification reserve or retrieve its receipt

Flags:
  -h, --help[=true|false]   help for mcp

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex mcp [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex mcp connections`

```text
Add, list, inspect, test and delete MCP tool connections

Usage:
  aiplex mcp connections [flags]
  aiplex mcp connections [command]

Aliases:
  connections, connection, conn

Examples:
  aiplex mcp connections list
  aiplex mcp connections test local-tools

Available Commands:
  list          List MCP tool connections
  get           Show one MCP tool connection
  create        Add an MCP tool connection from flags (or -f for a full spec)
  delete        Delete an MCP tool connection
  test          Send a real tools/list through the gateway and print the tools
  call          Call one tool through the gateway and print the result
  rules         Policy rules on a connection's tool calls
  schema        Show the tools quarantined because their schema drifted
  accept-schema Accept a schema digest for a quarantined tool (administrator)

Flags:
  -h, --help[=true|false]   help for connections

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex mcp connections [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex mcp connections list`

```text
List MCP tool connections

Usage:
  aiplex mcp connections list [flags]

Aliases:
  list, ls

Examples:
  aiplex mcp connections list
  aiplex mcp connections list -o json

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

#### `aiplex mcp connections get`

```text
Show one MCP tool connection

Usage:
  aiplex mcp connections get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex mcp connections get local-tools
  aiplex mcp connections get local-tools -o yaml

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

#### `aiplex mcp connections create`

```text
Adds a tool connection that the gateway uses to call one MCP server.

Credentials are secret REFERENCES (--secret-ref, --client-secret-ref): names in
the tenant secret namespace, never secret values. With aiplex dev, a reference
NAME resolves from the environment variable AIPLEX_TOOL_SECRET_<NAME> of the
local API process.

--tools lists the tools callers may use. Without it, the tools are discovered
by calling tools/list on the server from this machine (only for --auth none;
pass --tools for a server that needs a credential).

After the connection is written, a tools/list is sent through the gateway to
check it works (skip with --no-test). With --update an existing connection is
replaced (the revision is read for you); without it the id must be new.

Usage:
  aiplex mcp connections create <id> --url <mcp-url> [--auth none|api-key|bearer|basic|oauth-client-credentials] [flags]

Aliases:
  create, add

Examples:
  aiplex mcp connections add docs --url http://127.0.0.1:3000/mcp
  aiplex mcp connections add search --url https://mcp.example.com/mcp --auth bearer --secret-ref search-token --tools search,fetch
  aiplex mcp connections add crm --url https://crm.example.com/mcp --auth api-key --header-name X-Api-Key --secret-ref crm-key --tools lookup
  aiplex mcp connections add files --url https://files.example.com/mcp --auth oauth-client-credentials --token-endpoint https://idp.example.com/oauth2/token --client-id svc-files --client-secret-ref files-secret --scope files.read --tools list_files
  aiplex mcp connections add search -f search.yaml

Flags:
      --allow strings               Tools policy: only these tools or prefixes ending in '*'
      --auth string                 How the gateway authenticates to the server: none, api-key, bearer, basic or oauth-client-credentials (default "none")
      --auth-in string              api-key: header or query (default "header")
      --auth-prefix string          api-key: scheme written before the key, e.g. Token
      --client-auth-method string   oauth-client-credentials: client_secret_basic or client_secret_post (default "client_secret_basic")
      --client-id string            oauth-client-credentials: client ID
      --client-secret-ref string    oauth-client-credentials: client secret REFERENCE name
      --deny strings                Tools policy: never these tools or prefixes ending in '*'
  -f, --file string                 Full tool-connection specification (JSON or YAML; '-' for stdin) instead of flags
      --header-name string          api-key: header (or query parameter) that carries the key (default "X-Api-Key")
  -h, --help[=true|false]           help for create
      --mode string                 Server transport: streamable-http, json or isolated-session (one MCP handshake per operation) (default "streamable-http")
      --no-test[=true|false]        Do not run tools/list through the gateway after writing
      --protocol-version string     MCP protocol version to send (default "2025-06-18")
      --read-only[=true|false]      Tools policy: only tools annotated readOnlyHint=true
      --scope strings               oauth-client-credentials: scope to request (repeatable)
      --secret-ref string           Secret REFERENCE name holding the API key, bearer token or password (never the value)
      --token-endpoint string       oauth-client-credentials: token endpoint URL
      --tools strings               Tools callers may use (comma separated); default: discovered from the server
      --update[=true|false]         Replace the whole connection at its current revision if it exists; fields you omit are removed
      --url string                  MCP server URL (streamable HTTP endpoint, e.g. https://host/mcp)
      --username string             basic: username

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex mcp connections delete`

```text
Delete an MCP tool connection

Usage:
  aiplex mcp connections delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex mcp connections delete docs --yes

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

#### `aiplex mcp connections test`

```text
Calls tools/list on the connection's server through the gateway, with the
connection's credential and tools policy applied, and prints the tools callers
can see. A failure here is what a client would hit.

Usage:
  aiplex mcp connections test <id> [flags]

Examples:
  aiplex mcp connections test local-tools
  aiplex mcp connections test local-tools --timeout 30s -o json

Flags:
      --client-request-id string   Client correlation ID sent in X-Client-Request-Id and X-Request-Id (generated when omitted)
  -h, --help[=true|false]          help for test
      --timeout duration           Cancel the tools/list request after this duration (0 waits until the server answers or the context ends)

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

#### `aiplex mcp connections call`

```text
Sends one tools/call through the gateway with the connection's credential and
policy rules applied, and the caller's mcp:tools:<tool> grant checked, exactly
as a client's call would be. Text content prints as text; other content prints
as its type. -o json prints the raw result.

Arguments are a JSON (or YAML) object from --args, or from --args-file (use -
for stdin). A policy denial exits 3 and names the rule. A tool that ran and
reported a failure prints its text and exits 1, as does a tool server error.

Calls are real: a tool with side effects runs. Bound long-running calls with
--timeout; the client imposes no hidden 30-second timeout of its own.

Usage:
  aiplex mcp connections call <id> <tool> [--args JSON | --args-file <file>|-] [flags]

Examples:
  aiplex mcp connections call local-tools echo --args '{"text":"hi"}'
  aiplex mcp connections call search query --args-file query.json --timeout 2m -o json
  echo '{"a":1,"b":2}' | aiplex mcp connections call local-tools add --args-file -

Flags:
      --args string                Tool arguments as a JSON object
      --args-file string           Read the tool arguments from a JSON or YAML file ('-' for stdin)
      --client-request-id string   Client correlation ID sent in X-Client-Request-Id and X-Request-Id (generated when omitted)
  -h, --help[=true|false]          help for call
      --timeout duration           Cancel the tools/call request after this duration (0 waits until the server answers or the context ends)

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

#### `aiplex mcp connections rules`

```text
Rules decide allow or deny on a tool call from structured facts: the tool and
its annotations, the call's arguments, the caller and the request time. They
are CEL boolean expressions, type-checked when saved.

Order: the connection's tools allow and deny lists, the caller's mcp:tools
scope and read_only are checked first. Then the rules run in order. The first
matching deny refuses. If the connection has any allow rule, a call that
matches none of them is refused. A rule that cannot be evaluated refuses the
call (tool_policy_error). Rules never change a call's content.

Variables: tool.name, tool.connection, tool.annotations (read_only,
destructive, idempotent, open_world; absent when unknown), args, caller.kind,
caller.principal, caller.groups (absent unless caller.groups_known),
caller.agent, caller.client, access_point.id, access_point.labels,
request.time. Helpers: path_under, url_host, any_in, lower, matches (literal
RE2 pattern), startsWith, endsWith.

Usage:
  aiplex mcp connections rules [flags]
  aiplex mcp connections rules [command]

Examples:
  aiplex mcp connections rules list search
  aiplex mcp connections rules add search --id no-etc --effect deny --when "path_under(args.path, '/etc')" --message "files under /etc are off limits"
  aiplex mcp connections rules test search --tool read_file --args '{"path":"/etc/hosts"}' --group eng

Available Commands:
  list        List a connection's policy rules in evaluation order
  add         Add a policy rule (appended; use --before to place it earlier)
  remove      Remove a policy rule
  set         Replace all of a connection's rules from a JSON or YAML file
  test        Dry-run the rules against a sample call (nothing is stored)

Flags:
  -h, --help[=true|false]   help for rules

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex mcp connections rules [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

##### `aiplex mcp connections rules list`

```text
List a connection's policy rules in evaluation order

Usage:
  aiplex mcp connections rules list <connection> [flags]

Aliases:
  list, ls

Examples:
  aiplex mcp connections rules list search
  aiplex mcp connections rules list search -o yaml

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

##### `aiplex mcp connections rules add`

```text
Adds a rule to the connection's tools policy. The expression is compiled and
type-checked by the gateway when the connection is saved; an expression that
does not check is rejected and nothing changes. Test candidates first with:

  aiplex mcp connections rules test search --tool read_file --args '{"path":"/tmp/a"}'

Usage:
  aiplex mcp connections rules add <connection> --id <rule-id> --effect deny|allow --when <expression> [flags]

Examples:
  aiplex mcp connections rules add search --id no-etc --effect deny --when "path_under(args.path, '/etc')" --message "files under /etc are off limits"
  aiplex mcp connections rules add search --id eng-only --effect allow --when "caller.groups_known && 'eng' in caller.groups"
  aiplex mcp connections rules add search --id no-force --effect deny --when "has(args.force) && args.force == true" --before eng-only

Flags:
      --before string          Insert before this rule id instead of appending
      --description string     What the rule is for (operators only)
      --effect string          deny or allow
  -h, --help[=true|false]      help for add
      --id string              Rule id: lower-case letters, digits, '-' or '_'
      --message string         Message shown to the caller when the rule refuses a call (safe to publish)
      --replace[=true|false]   Replace a rule with the same id
      --when string            CEL boolean expression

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

##### `aiplex mcp connections rules remove`

```text
Remove a policy rule

Usage:
  aiplex mcp connections rules remove <connection> <rule-id> [flags]

Aliases:
  remove, rm, delete

Examples:
  aiplex mcp connections rules remove search no-etc --yes

Flags:
  -h, --help[=true|false]   help for remove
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

##### `aiplex mcp connections rules set`

```text
Replaces the whole rules list from a file: a list of rules, or an object with a
"rules" member. Replacing removes rules that are not in the file, so it asks
for confirmation (--yes without a terminal). An empty list removes every rule.

Usage:
  aiplex mcp connections rules set <connection> -f <file> [flags]

Examples:
  aiplex mcp connections rules set search -f rules.yaml --yes
  aiplex mcp connections rules list search -o yaml > rules.yaml

Flags:
  -f, --file string         Rules as JSON or YAML ('-' for stdin)
  -h, --help[=true|false]   help for set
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

##### `aiplex mcp connections rules test`

```text
Evaluates the connection's rules against a sample call and prints each rule's
result (matched, not_matched, error, not_evaluated) and the decision. Only
rules are evaluated: the tool name lists, the caller's scope, read_only, quota
and request hooks are not part of this test. The sample is not stored or
recorded, and arguments are not logged. Operators only.

--rules-file tries candidate rules in place of the saved ones, without saving.
Without --group the subject's group membership is unknown (caller.groups_known
is false); pass --group for each group, or --groups-known=false to be explicit.

Usage:
  aiplex mcp connections rules test <connection> --tool <name> [--args JSON] [--group g ...] [flags]

Examples:
  aiplex mcp connections rules test search --tool read_file --args '{"path":"/etc/hosts"}' --group eng
  aiplex mcp connections rules test search --tool delete --annotation destructive=true --kind agent
  aiplex mcp connections rules test search --tool read_file --args-file call.json --rules-file candidate.yaml

Flags:
      --access-point string           Also apply this access point's rules for the connection
      --agent string                  Caller agent id
      --annotation strings            Simulated tool annotation, name=true|false (read_only, destructive, idempotent, open_world; repeatable)
      --args string                   Sample arguments, a JSON object
      --args-file string              Sample arguments from a JSON or YAML file ('-' for stdin)
      --client string                 Caller client registration id
      --group strings                 Caller group (repeatable); sets caller.groups_known
      --groups-unknown[=true|false]   The caller's group membership is unknown
  -h, --help[=true|false]             help for test
      --kind string                   Caller kind: user, agent or client
      --principal string              Caller principal id
      --rules-file string             Candidate rules (JSON or YAML) used instead of the saved ones
      --time string                   request.time as RFC 3339 (default: now)
      --tool string                   Tool name of the sample call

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

#### `aiplex mcp connections schema`

```text
With schema_pin in enforce mode, a tools/list that sees a changed tool schema
quarantines the tool: its calls are refused until an administrator accepts a
digest with accept-schema.

Usage:
  aiplex mcp connections schema <id> [flags]

Examples:
  aiplex mcp connections schema docs
  aiplex mcp connections schema docs -o json

Flags:
  -h, --help[=true|false]   help for schema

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

#### `aiplex mcp connections accept-schema`

```text
Accept a schema digest for a quarantined tool (administrator)

Usage:
  aiplex mcp connections accept-schema <id> <tool> --digest sha256:<hex> [flags]

Examples:
  aiplex mcp connections accept-schema docs search --digest sha256:<hex> --yes

Flags:
      --digest string       Digest to pin: the observed one, or the current pin to keep it (required)
  -h, --help[=true|false]   help for accept-schema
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

### `aiplex mcp registry`

```text
Reads the official MCP Registry (https://registry.modelcontextprotocol.io) or
a private registry that implements its API, and imports a server's remote
endpoint as an ordinary tool connection.

The registry is fetched by this command, from this machine. The AIPlex API
never contacts a registry, so the registry host must be reachable from here,
not from the API. Set another registry with --registry or AIPLEX_MCP_REGISTRY.

Registry content is untrusted input. It is validated strictly, redirects are
not followed, and nothing it says is approved for you: the server's origin
must still be approved by the API's network policy, secrets are references you
create, and the imported connection starts read-only.

Only remote servers using Streamable HTTP can be imported. Servers that are
local packages (npm, pypi, oci, nuget, mcpb) run on the user's machine; the
gateway cannot run them, so they are listed as not importable.

Usage:
  aiplex mcp registry [flags]
  aiplex mcp registry [command]

Examples:
  aiplex mcp registry search github
  aiplex mcp registry show ai.adside/adside
  aiplex mcp registry import ai.adside/adside --allow-tools list_campaigns --dry-run

Available Commands:
  search      Search the registry by server name
  show        Show a registry server: remotes, packages and what is importable
  import      Create a tool connection from a registry server's remote endpoint

Flags:
  -h, --help[=true|false]   help for registry
      --registry string     Registry base URL (default https://registry.modelcontextprotocol.io; or AIPLEX_MCP_REGISTRY)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex mcp registry [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex mcp registry search`

```text
Lists the latest version of registry servers whose name contains the text.
IMPORT says what AIPlex can do with the entry: "remote" can be imported;
local packages and legacy SSE servers cannot.

Usage:
  aiplex mcp registry search <text> [flags]

Examples:
  aiplex mcp registry search github --limit 10
  aiplex mcp registry search '' --limit 5 -o json

Flags:
      --cursor string       Continue from a cursor printed by an earlier search
  -h, --help[=true|false]   help for search
      --limit int           Number of results (1 to 100) (default 20)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --registry string         Registry base URL (default https://registry.modelcontextprotocol.io; or AIPLEX_MCP_REGISTRY)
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

#### `aiplex mcp registry show`

```text
Prints a server.json: its remotes with the headers and variables they declare,
and its packages. Remotes using Streamable HTTP are importable; everything
else is marked "not importable" with the reason. The registry's text is
printed with control characters removed.

Usage:
  aiplex mcp registry show <name>[@version] [flags]

Examples:
  aiplex mcp registry show ai.adside/adside
  aiplex mcp registry show ai.adside/adside@1.0.0 -o json

Flags:
  -h, --help[=true|false]   help for show

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --registry string         Registry base URL (default https://registry.modelcontextprotocol.io; or AIPLEX_MCP_REGISTRY)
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

#### `aiplex mcp registry import`

```text
Creates an ordinary tool connection through the API from a server's remote
endpoint (Streamable HTTP only; local packages cannot be imported).

What is proposed from the registry entry, and what is not:
  URL        the remote's URL, with its variables filled from --var, fixed values
             or defaults (values are checked for the part of the URL they land in)
  Auth       a proposal mapped from the declared headers: a secret Authorization
             header becomes bearer, another secret header becomes api_key. Secrets
             are REFERENCES you create; the command prints which. Fixed header
             values and headers that are not secret are not imported and are listed.
             --auth none drops the declared credential
  Provenance registry, name, version, retrieval time and the SHA-256 of the
             server.json, stored on the connection

What it does not do: it does not approve the server's origin (the API's network
policy decides which origins it calls; the command prints the origin and how to
approve it), does not create secrets, and does not expose the connection on any
access point.

The registry does not list a server's tools. Choose them with --allow-tools, or
with --probe, which sends tools/list to the server from this machine without a
credential (only for servers that need none) and shows what it found. The
connection is saved read-only: only tools annotated readOnlyHint=true can be
called, after the tools are listed through the gateway once. --read-write
removes that restriction.

Use --dry-run to see everything above without creating anything.

Usage:
  aiplex mcp registry import <name>[@version] [--id <connection>] --allow-tools <tools> | --probe [flags]

Examples:
  aiplex mcp registry import ai.adside/adside --allow-tools list_campaigns,get_report --dry-run
  aiplex mcp registry import ai.adside/adside --id adside --allow-tools list_campaigns --secret-ref adside-token --yes
  aiplex mcp registry import ai.biel/biel-ai --var project_slug=my-docs --probe

Flags:
      --allow-tools strings       Tools the connection may call (comma separated)
      --auth string               auto (map the declared credential) or none (send no credential) (default "auto")
      --dry-run[=true|false]      Show the proposed connection, origin and secrets; create nothing
  -h, --help[=true|false]         help for import
      --id string                 Connection id (default: derived from the server name)
      --probe[=true|false]        Discover the tools by sending tools/list to the server from this machine (no credential is sent)
      --read-write[=true|false]   Do not restrict the connection to tools annotated readOnlyHint=true
      --remote int                Which remote of the entry to import (index from 'registry show'; default: the first importable) (default -1)
      --secret-ref string         Secret REFERENCE name for the credential (never the value); default: proposed
      --update[=true|false]       Replace the connection if it exists
      --var stringArray           URL template variable, name=value (repeatable)
  -y, --yes[=true|false]          Do not ask for confirmation (required when there is no terminal)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --registry string         Registry base URL (default https://registry.modelcontextprotocol.io; or AIPLEX_MCP_REGISTRY)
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

### `aiplex mcp anvil`

```text
Read a generated Anvil SDK manifest locally. Without --tools, list eligible
MCP names. With --tools and --endpoint, preview the exact read-only connection.
--apply creates it once. It never updates an existing connection, grants
access, runs a bundle, or sends the manifest to a server.

Use a single-bundle MCP endpoint. AIPlex creates a fresh upstream session
for each operation. Run --check through the access point before calling a
generated Python or TypeScript SDK. This refreshes read-only annotations
and tests discovery as the current caller without invoking any tool.

Usage:
  aiplex mcp anvil <connection> (--manifest <sdk/manifest.json> | --check <access-point>) [flags]

Examples:
  aiplex mcp anvil payments --manifest payments/sdk/manifest.json
  aiplex mcp anvil payments --manifest payments/sdk/manifest.json --tools payments_get_payment --endpoint https://payments.example.com/mcp --apply
  aiplex mcp anvil payments --check finance --tools payments_get_payment

Flags:
      --apply[=true|false]    Create the selected connection in the current AIPlex context
      --check string          Verify selected read tools through this access point in the current context
      --endpoint string       Single-bundle MCP endpoint ending in /mcp
  -h, --help[=true|false]     help for anvil
      --identity-ref string   Operator identity for Anvil, such as the chart's projected token (default "anvil")
      --manifest string       Local Anvil sdk/manifest.json
      --secret-ref string     Use this tenant bearer secret reference instead of an operator identity
      --tools strings         Exact MCP names to include, comma separated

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

### `aiplex mcp serve`

```text
Serves the Model Context Protocol on stdin and stdout. Point an MCP client
(Claude Code, Codex, Gemini CLI, Antigravity) at the command "aiplex mcp serve".

Tools, all read-only and made with your own token and context:
  whoami                  principal, delegated actor, OAuth client, tenant, roles and scopes
  list_access_points      cursor-paginated access points visible to you (operator or caller-scoped)
  get_connect_config      what "aiplex connect" prints, for an access point and client
  list_models             the models an access point offers
  list_model_surfaces     cursor-paginated saved LLM model surfaces (operators)
  list_tool_connections   cursor-paginated saved MCP tool connections (operators)
  usage_summary           totals of your own usage (including cache_hit_ratio and uncached_input_tokens)
  usage_records           a bounded page of your own usage records
  get_usage_record        full detail of one usage record (budget_ids, attempts, hooks, tool_policy_rule)
  get_usage_config        deployment usage settings, including allowed tag keys (e.g. by_dag, by_branch)
  budget_status           spent, reserved, remaining and window for one budget
  list_budgets            list tenant budgets (operators; members call budget_status directly)
  my_budgets              your effective direct budgets, current window headroom, and active top-ups
  my_usage                your own usage broken down by model, billing tier, workflow loop, and window
  list_top_up_requests    budget top-up requests visible to you (filterable by status, principal_id, budget_id)
  list_shared_skills      shared skills visible to you with trust summaries
  get_skill_trust         earned trust summary for a shared skill version or digest
  list_shared_agents      shared agents visible to you with trust summaries
  get_agent_trust         earned trust summary for a shared agent or access-point agent
  list_access_policies    saved access policies across models, tools, skills, and agents (operators)
  explain_access_policy   dry-run access policy evaluation without mutating state (operators)
  list_policy_denials     cursor-paginated recorded policy denials
  search_marketplace      search the marketplace catalog across skills, tools, agents, and models
  marketplace_analytics   managed usage, success rate, latency, cost, and version deltas
  list_audit_events       cursor-paginated tenant audit log (operators; fails closed when unavailable)
  list_alert_webhooks     configured alert webhooks and revisions (operators; secret references only)
  list_runs               paginated execution runs with scan/truncation metadata
  get_run                 projected summary for one execution run
  list_tenants            registered tenants (admins) or your verified tenant
  list_delegations        cursor-paginated reported A2A delegation history

Resources (read-only JSON snapshots):
  aiplex://whoami         signed-in caller identity and tenant posture
  aiplex://access-points  first page of visible access points
  aiplex://marketplace    tenant-scoped marketplace catalog

Nothing is changed through this server. Errors carry the API's message and next
steps; the token is never included. Diagnostics go to stderr, never to stdout.

Usage:
  aiplex mcp serve [flags]

Examples:
  claude mcp add aiplex -- aiplex mcp serve
  codex mcp add aiplex -- aiplex mcp serve
  aiplex --context prod mcp serve

Flags:
  -h, --help[=true|false]   help for serve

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

### `aiplex mcp code`

```text
With no flags, start a stdio MCP server exposing search and execute.
Search returns read tools, their schemas and a catalog digest. Execute requires
that digest. Call names are literal, fully qualified connection__tool names.
Each call goes through the same access point with the caller's own grants and
budget. Programs have no shell, filesystem or arbitrary network access.

Use --eval for a single expression, or --run FILE for a JSON object with
source, optional input and optional catalog. Use --run - for standard input.
Both write one JSON result with value, calls and catalog. Programs stop at
the first tool failure. Previously dispatched calls can still incur charges.

Usage:
  aiplex mcp code <access-point> [flags]

Examples:
  aiplex mcp code local --eval 'call("local-tools__echo", {"text":"hello"}).content[0].text'
  aiplex mcp code finance --run report.json
  codex mcp add finance -- aiplex mcp code finance

Flags:
      --eval string         Evaluate one CEL expression and exit
  -h, --help[=true|false]   help for code
      --max-calls int       Maximum managed calls per expression (1–32) (default 8)
      --run string          Read a JSON program from a file or - for stdin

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

### `aiplex mcp sdk`

```text
Print a caller-scoped JSON catalog, or write one Python (.py) or TypeScript
(.ts) module with --out. Python generation is built in. TypeScript uses
Anvil's connectors sdk command. Both clients pin the catalog and run through
aiplex mcp code. A changed catalog requires a fresh client import.

With --watch, poll the gateway and atomically replace the generated file
after a complete change. Keep the previous file on incomplete discovery.
Use a private output directory and a separate file per caller and access point.

Usage:
  aiplex mcp sdk <access-point> [flags]

Examples:
  aiplex mcp sdk local
  aiplex mcp sdk local --out team.py --watch
  aiplex mcp sdk finance --out finance.ts --anvil /opt/anvil/bin/anvil

Flags:
      --anvil string         Trusted Anvil executable for TypeScript (default anvil on PATH)
  -h, --help[=true|false]    help for sdk
      --interval duration    Time between completed discovery attempts (default 30s)
      --out string           Generate one .py or .ts file instead of printing the catalog
      --watch[=true|false]   Refresh the generated SDK when discovery changes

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

### `aiplex mcp task`

```text
Run two CEL expressions on the gateway. The task file specifies source,
verify, max_calls and verify_calls. The verifier gets input.value from
source and input.input from the original task. It must make a fresh read
and return true for the task to pass. The verification reserve is part
of the total limit. To cap gross USD, include max_usd and verify_usd as
decimal strings. Ordinary budgets still apply.

Use --plan to inspect the contract before running. Pin the returned
contract in the task file to refuse a changed dependency. Use a distinct
key for each intended run. After a lost reply, use --get with the same
key. A run prints its receipt and exits nonzero unless verification passed.

Usage:
  aiplex mcp task <access-point> [flags]

Examples:
  aiplex mcp task local --plan check.json
  aiplex mcp task local --run check.json --key build-42
  aiplex mcp task local --get build-42

Flags:
      --get string          Read the receipt for a key without running the task
  -h, --help[=true|false]   help for task
      --key string          Idempotency key for --run
      --plan string         Inspect a JSON task file or - for stdin without invoking tools
      --run string          Run a JSON task file or - for stdin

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

