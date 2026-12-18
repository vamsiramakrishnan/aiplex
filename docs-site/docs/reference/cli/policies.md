---
title: aiplex policies
sidebar_label: policies
description: "Access policies — group and context rules across models, tools, skills and agents"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Access policies govern who can reach models, MCP tools, shared skills and A2A
agents across access points, surfaces and connections.

Rules match source-qualified identity-provider groups ({source, id}), principals,
workloads, roles, scopes, model names/aliases, provider/protocol/labels, and
optional CEL expressions. Scopes compose monotonically (tenant -> access_point
-> model_surface / tool_connection): narrower scopes can only add restrictions.

Usage:
  aiplex policies [flags]
  aiplex policies [command]

Aliases:
  policies, policy

Examples:
  aiplex policies list
  aiplex policies deny-model interns-no-opus --group interns --model "claude-opus-*"
  aiplex policies project --access-point ide --group interns --format claude-gateway

Available Commands:
  list        List access policies
  get         Show an access policy and its current revision
  apply       Create or replace an access policy from a YAML or JSON file
  delete      Delete an access policy
  deny-model  Upsert a rule denying model access for groups or all callers
  allow-model Upsert a default-deny allow rule granting model access to groups
  explain     Dry-run the full access-policy stack (and optional candidate) over synthetic request facts
  project     Project effective per-group model allowlists (summary, claude-gateway, or antigravity)
  test        Dry-run one saved or inline access policy against synthetic request facts
  migrate     Convert legacy connection or access-point tool/skill/agent rules into unified access policies

Flags:
  -h, --help[=true|false]   help for policies

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex policies [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex policies list`

```text
List access policies

Usage:
  aiplex policies list [flags]

Aliases:
  list, ls

Examples:
  aiplex policies list
  aiplex policies list -o json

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

### `aiplex policies get`

```text
Show an access policy and its current revision

Usage:
  aiplex policies get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex policies get interns-no-opus
  aiplex policies get interns-no-opus -o yaml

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

### `aiplex policies apply`

```text
Create or replace an access policy from a YAML or JSON file

Usage:
  aiplex policies apply <id> -f <policy.yaml> [flags]

Examples:
  aiplex policies apply interns-no-opus -f policy.yaml
  aiplex policies apply interns-no-opus -f policy.json --revision 2

Flags:
  -f, --file string         Access policy specification (YAML or JSON)
  -h, --help[=true|false]   help for apply
      --revision uint       Expected current revision (default: read it for you)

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

### `aiplex policies delete`

```text
Delete an access policy

Usage:
  aiplex policies delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex policies delete interns-no-opus --yes

Flags:
  -h, --help[=true|false]   help for delete
      --revision uint       Expected current revision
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

### `aiplex policies deny-model`

```text
Upsert a rule denying model access for groups or all callers

Usage:
  aiplex policies deny-model <id> [flags]

Examples:
  aiplex policies deny-model interns-no-opus --group interns --model "claude-opus-*"
  aiplex policies deny-model interns-no-opus --group interns --group-provider okta --label tier=frontier

Flags:
      --access-point string     Access point ID scope (new policy) or rule target filter
      --any[=true|false]        Match any caller
      --description string      Optional operator description
      --expires string          Optional RFC3339 rule expiry timestamp
      --group strings           Group ID from your identity provider (or --group-provider), repeatable
      --group-provider string   User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]       help for deny-model
      --label strings           Model label filter in key=pattern form (e.g. tier=frontier), repeatable
      --message string          Optional denial message returned to blocked callers
      --mode string             Policy mode: enforce or audit (default "enforce")
      --model strings           Canonical model ID or access-point alias pattern (glob supported), repeatable
      --protocol strings        Wire protocol pattern filter, repeatable
      --provider strings        Provider pattern filter, repeatable
      --revision uint           Expected current revision (default: read it for you)
      --rule-id string          Rule identifier (default: generated from effect and model)
      --scope string            Policy scope kind on creation: tenant, access_point, or model_surface
      --scope-id string         Policy scope ID when --scope is access_point or model_surface
      --surface strings         Model surface ID pattern filter, repeatable
      --when string             Optional CEL boolean predicate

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

### `aiplex policies allow-model`

```text
Upsert a default-deny allow rule granting model access to groups

Usage:
  aiplex policies allow-model <id> [flags]

Examples:
  aiplex policies allow-model eng-frontier --group eng --model "claude-opus-*"
  aiplex policies allow-model eng-sonnet --group eng --group-provider okta --model "claude-sonnet-*"

Flags:
      --access-point string     Access point ID scope (new policy) or rule target filter
      --any[=true|false]        Match any caller
      --description string      Optional operator description
      --expires string          Optional RFC3339 rule expiry timestamp
      --group strings           Group ID from your identity provider (or --group-provider), repeatable
      --group-provider string   User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]       help for allow-model
      --label strings           Model label filter in key=pattern form (e.g. tier=frontier), repeatable
      --message string          Optional denial message returned to blocked callers
      --mode string             Policy mode: enforce or audit (default "enforce")
      --model strings           Canonical model ID or access-point alias pattern (glob supported), repeatable
      --protocol strings        Wire protocol pattern filter, repeatable
      --provider strings        Provider pattern filter, repeatable
      --revision uint           Expected current revision (default: read it for you)
      --rule-id string          Rule identifier (default: generated from effect and model)
      --scope string            Policy scope kind on creation: tenant, access_point, or model_surface
      --scope-id string         Policy scope ID when --scope is access_point or model_surface
      --surface strings         Model surface ID pattern filter, repeatable
      --when string             Optional CEL boolean predicate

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

### `aiplex policies explain`

```text
Dry-run the full access-policy stack (and optional candidate) over synthetic request facts

Usage:
  aiplex policies explain [flags]

Examples:
  aiplex policies explain --model claude-opus-4-6 --group interns --access-point ide
  aiplex policies explain --model claude-opus-4-6 --group interns --candidate candidate.yaml

Flags:
      --access-point string       Access point ID
      --agent string              Agent ID (agent plane)
      --alias string              Access point model alias (defaults to --model if unset)
      --args string               Optional JSON arguments payload
      --caller-kind string        Caller kind: user, agent, or client (default "user")
      --candidate string          Optional unsaved YAML/JSON candidate policy file
      --connection string         MCP tool connection ID (tool plane)
      --group strings             Verified caller group ID, repeatable
      --group-provider string     User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]         help for explain
      --label strings             Model labels as key=value, repeatable
      --memory-action string      Memory operation, e.g. memory.get, memory.put, memory.list, memory.search, or memory.delete (memory plane)
      --memory-key string         Memory entry key (memory plane)
      --memory-namespace string   Memory namespace ID (memory plane)
      --model string              Canonical model ID
      --native-model string       Upstream native model name
      --operation string          Operation ID
      --plane string              Plane: model, tool, skill, agent, or memory (default "model")
      --principal string          Caller principal ID
      --protocol string           Wire protocol
      --provider string           Provider ID
      --skill string              Skill ID (skill plane)
      --surface string            Model surface ID
      --tool string               MCP tool name (tool plane)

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

### `aiplex policies project`

```text
Project effective per-group model allowlists (summary, claude-gateway, or antigravity)

Usage:
  aiplex policies project --access-point <ap> --group <name> [--group <name>...] [flags]

Examples:
  aiplex policies project --access-point ide --group interns
  aiplex policies project --access-point ide --group interns --group eng --format claude-gateway

Flags:
      --access-point string     Access point ID to project models from
      --desktop[=true|false]    For claude-gateway format: include desktop settings marker on emitted policies
      --format string           Output format: summary, claude-gateway, or antigravity (default "summary")
      --group strings           Group ID to project, repeatable
      --group-provider string   User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]       help for project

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

### `aiplex policies test`

```text
Dry-run one saved or inline access policy against synthetic request facts

Usage:
  aiplex policies test <id> [flags]

Examples:
  aiplex policies test interns-no-opus --model claude-opus-4-6 --group interns
  aiplex policies test interns-no-opus -f draft.yaml --model claude-opus-4-6 --group interns

Flags:
      --access-point string       Access point ID
      --agent string              Agent ID (agent plane)
      --alias string              Access point model alias (defaults to --model if unset)
      --args string               Optional JSON arguments payload
      --caller-kind string        Caller kind: user, agent, or client (default "user")
      --connection string         MCP tool connection ID (tool plane)
  -f, --file string               Optional unsaved YAML/JSON policy file to evaluate instead of saved policy
      --group strings             Verified caller group ID, repeatable
      --group-provider string     User identity provider ID the group and user members belong to (see: aiplex identity user-providers list); default: the identity provider you are signed in with
  -h, --help[=true|false]         help for test
      --label strings             Model labels as key=value, repeatable
      --memory-action string      Memory operation, e.g. memory.get, memory.put, memory.list, memory.search, or memory.delete (memory plane)
      --memory-key string         Memory entry key (memory plane)
      --memory-namespace string   Memory namespace ID (memory plane)
      --model string              Canonical model ID
      --native-model string       Upstream native model name
      --operation string          Operation ID
      --plane string              Plane: model, tool, skill, agent, or memory (default "model")
      --principal string          Caller principal ID
      --protocol string           Wire protocol
      --provider string           Provider ID
      --skill string              Skill ID (skill plane)
      --surface string            Model surface ID
      --tool string               MCP tool name (tool plane)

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

### `aiplex policies migrate`

```text
Generate unified access-policy resources from legacy tool-connection allow/deny/read_only/rules
or access-point expose, skill_rules, and agent_rules definitions. Defaults to a dry run printing YAML
(or JSON with -o json); pass --apply to write the generated policies to /api/v1/policies/.

Usage:
  aiplex policies migrate [flags]

Examples:
  aiplex policies migrate --connection github
  aiplex policies migrate --access-point team-ap -o json
  aiplex policies migrate --connection github --access-point team-ap --apply

Flags:
      --access-point string   Migrate legacy tool/skill/agent rules from an access point ID
      --apply[=true|false]    Create or replace migrated access policies on the server (default prints dry-run output)
      --connection string     Migrate legacy tool policy from a tool connection ID
  -h, --help[=true|false]     help for migrate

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

