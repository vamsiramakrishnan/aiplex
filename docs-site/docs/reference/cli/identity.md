---
title: aiplex identity
sidebar_label: identity
description: "Let people sign in with your corporate identity provider"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Inspect public AIPlex login discovery metadata and manage delegated user OAuth
profiles and sessions.

Examples:
  aiplex identity discover
  aiplex identity oauth-profiles list
  aiplex identity authorize google-ws
  aiplex identity status google-ws

Usage:
  aiplex identity [flags]
  aiplex identity [command]

Examples:
  aiplex identity discover
  aiplex identity oauth-profiles list
  aiplex identity authorize google-ws

Available Commands:
  user-providers     User identity providers (Okta, Entra ID, Google Workspace, any OIDC issuer)
  discover           Show public login discovery methods for this AIPlex instance
  oauth-profiles     Manage delegated OAuth client profiles
  authorize          Complete a delegated OAuth PKCE authorization for a profile
  status             Show delegated OAuth session status for a profile
  revoke             Revoke your delegated OAuth session for a profile
  reconcile-sessions Audit or retire superseded delegated OAuth session versions in Secret Manager

Flags:
  -h, --help[=true|false]   help for identity

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex identity [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex identity user-providers`

```text
A user identity provider pins the issuer, audience, subject claim and group
claim of a corporate identity provider. Verified people get canonical
principal IDs and, when the provider verifies groups, memberships usable by
role bindings and quota eligibility.

  aiplex identity user-providers presets
  aiplex identity user-providers apply -f okta.yaml
  aiplex identity user-providers plan okta
  aiplex identity user-providers verify --token-file token.txt

Usage:
  aiplex identity user-providers [flags]
  aiplex identity user-providers [command]

Aliases:
  user-providers, user-provider

Examples:
  aiplex identity user-providers presets
  aiplex identity user-providers apply -f okta.yaml

Available Commands:
  presets               List provider presets and the inputs each one needs
  list                  List user identity providers
  get                   Show one user identity provider
  apply                 Create or replace a user identity provider from a JSON or YAML file
  delete                Remove a user identity provider
  plan                  Show the setup steps for a user identity provider
  verify                Dry-run a user token against the identity providers
  invalidate-membership Make a person's directory groups be looked up again on their next request (admin)

Flags:
  -h, --help[=true|false]   help for user-providers

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex identity user-providers [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex identity user-providers presets`

```text
List provider presets and the inputs each one needs

Usage:
  aiplex identity user-providers presets [flags]

Examples:
  aiplex identity user-providers presets

Flags:
  -h, --help[=true|false]   help for presets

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

#### `aiplex identity user-providers list`

```text
List user identity providers

Usage:
  aiplex identity user-providers list [flags]

Aliases:
  list, ls

Examples:
  aiplex identity user-providers list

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

#### `aiplex identity user-providers get`

```text
Show one user identity provider

Usage:
  aiplex identity user-providers get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex identity user-providers get okta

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

#### `aiplex identity user-providers apply`

```text
The file holds the provider id and the request fields:

  id: okta
  preset: okta
  display_name: Acme Okta
  inputs:
    issuer: https://acme.okta.com/oauth2/default
    jwks_url: https://acme.okta.com/oauth2/default/v1/keys
    audience: api://aiplex
    groups_from: claim

Each preset's inputs are listed by: aiplex identity user-providers presets

Fields this CLI does not know about are sent to the server unchanged; for
example "acknowledge_overlap: true" saves a provider even though an agent
identity binding trusts the same issuer and audience (the server's warning is
printed). The
provider is created, or its whole definition is replaced at its current
revision when it exists: fields the file omits are removed, and the output says
Replaced. Use '-f -' to read stdin.

Usage:
  aiplex identity user-providers apply -f <file> [flags]

Examples:
  aiplex identity user-providers apply -f okta.yaml
  aiplex identity user-providers get okta -o yaml | aiplex identity user-providers apply -f -

Flags:
  -f, --file string         JSON or YAML file, or - for stdin
  -h, --help[=true|false]   help for apply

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

#### `aiplex identity user-providers delete`

```text
Remove a user identity provider

Usage:
  aiplex identity user-providers delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex identity user-providers delete okta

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

#### `aiplex identity user-providers plan`

```text
Show the setup steps for a user identity provider

Usage:
  aiplex identity user-providers plan <id> [flags]

Examples:
  aiplex identity user-providers plan okta

Flags:
  -h, --help[=true|false]   help for plan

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

#### `aiplex identity user-providers verify`

```text
Check what AIPlex would make of a token issued by your identity provider,
without authenticating anything. Every check is listed with its reason; the
exit status is non-zero when the token is not valid.

The token is read from a file or stdin only. It is never accepted as a flag,
never printed, and never logged. (The global --token flag is your own AIPlex
API bearer token, not the user token being tested.)

Examples:
  aiplex identity user-providers verify --token-file token.txt
  cat token.txt | aiplex identity user-providers verify --token-file - --provider okta

Usage:
  aiplex identity user-providers verify --token-file <path|-> [--provider <id>] [flags]

Examples:
  aiplex identity user-providers verify --provider okta --token-file token.jwt

Flags:
  -h, --help[=true|false]   help for verify
      --provider string     Provider ID to pin the check to
      --token-file string   File containing the token, or - for stdin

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

#### `aiplex identity user-providers invalidate-membership`

```text
Forces the next request of one person to resolve their groups from the
provider's directory again, no earlier than now, instead of using a cached
answer. Use it after removing someone from a group. The subject is the verified
subject claim value of the person's token. The provider needs a directory
block.

The cache is per server process: run this against every replica, or wait out the
cache lifetime.

Usage:
  aiplex identity user-providers invalidate-membership <id> --subject <subject> [flags]

Examples:
  aiplex identity user-providers invalidate-membership okta --subject 00u1abcd

Flags:
  -h, --help[=true|false]   help for invalidate-membership
      --subject string      The person's verified subject claim value (required)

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

### `aiplex identity discover`

```text
Show public login discovery methods for this AIPlex instance

Usage:
  aiplex identity discover [flags]

Examples:
  aiplex identity discover
  aiplex identity discover --tenant acme -o json

Flags:
  -h, --help[=true|false]   help for discover
      --tenant string       Optional tenant slug to query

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

### `aiplex identity oauth-profiles`

```text
Manage delegated OAuth client profiles

Usage:
  aiplex identity oauth-profiles [flags]
  aiplex identity oauth-profiles [command]

Aliases:
  oauth-profiles, oauth-profile

Examples:
  aiplex identity oauth-profiles list
  aiplex identity oauth-profiles get google-ws
  aiplex identity oauth-profiles set google-ws --file profile.yaml

Available Commands:
  list        List delegated OAuth profiles
  get         Show one delegated OAuth profile
  set         Create or replace a delegated OAuth profile from a JSON or YAML file
  delete      Delete a delegated OAuth profile

Flags:
  -h, --help[=true|false]   help for oauth-profiles

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex identity oauth-profiles [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

#### `aiplex identity oauth-profiles list`

```text
List delegated OAuth profiles

Usage:
  aiplex identity oauth-profiles list [flags]

Aliases:
  list, ls

Examples:
  aiplex identity oauth-profiles list
  aiplex identity oauth-profiles list -o json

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

#### `aiplex identity oauth-profiles get`

```text
Show one delegated OAuth profile

Usage:
  aiplex identity oauth-profiles get <id> [flags]

Aliases:
  get, show, describe

Examples:
  aiplex identity oauth-profiles get google-ws
  aiplex identity oauth-profiles get google-ws -o yaml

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

#### `aiplex identity oauth-profiles set`

```text
Create or replace a delegated OAuth profile from a JSON or YAML file.
Secrets are configured only by reference (client_secret_ref), never by value.

Examples:
  aiplex identity oauth-profiles set google-ws --file profile.yaml
  aiplex identity oauth-profiles set google-ws --file profile.yaml --if-match 1

Usage:
  aiplex identity oauth-profiles set <id> --file <path> [flags]

Examples:
  aiplex identity oauth-profiles set google-ws --file profile.yaml
  aiplex identity oauth-profiles set google-ws --file profile.yaml --if-match 1

Flags:
  -f, --file string         JSON or YAML profile file, or - for stdin
  -h, --help[=true|false]   help for set
      --if-match string     Expected revision for optimistic concurrency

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

#### `aiplex identity oauth-profiles delete`

```text
Delete a delegated OAuth profile

Usage:
  aiplex identity oauth-profiles delete <id> [flags]

Aliases:
  delete, rm, remove

Examples:
  aiplex identity oauth-profiles delete google-ws --if-match 1

Flags:
  -h, --help[=true|false]   help for delete
      --if-match string     Expected revision (defaults to current)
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

### `aiplex identity authorize`

```text
Starts a delegated OAuth PKCE S256 authorization flow for the named profile,
opens a browser (or prints the authorization URL), receives the loopback callback,
and exchanges the code server-side without ever printing tokens.

Examples:
  aiplex identity authorize google-ws
  aiplex identity authorize google-ws --redirect-uri http://127.0.0.1:9123/callback
  aiplex identity authorize google-ws --code <code> --state <state>

Usage:
  aiplex identity authorize <profile-id> [flags]

Examples:
  aiplex identity authorize google-ws
  aiplex identity authorize google-ws --redirect-uri http://127.0.0.1:9123/callback

Flags:
      --code string               Authorization code for manual callback completion
  -h, --help[=true|false]         help for authorize
      --no-browser[=true|false]   Do not attempt to open a browser automatically
      --no-listen[=true|false]    Do not start a local loopback callback listener
      --redirect-uri string       Registered OAuth redirect URI
      --state string              Authorization state for manual callback completion
      --timeout duration          Timeout waiting for loopback callback (default 5m0s)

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

### `aiplex identity status`

```text
Show delegated OAuth session status for a profile

Usage:
  aiplex identity status <profile-id> [flags]

Examples:
  aiplex identity status google-ws
  aiplex identity status google-ws -o json

Flags:
  -h, --help[=true|false]   help for status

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

### `aiplex identity revoke`

```text
Revoke your delegated OAuth session for a profile

Usage:
  aiplex identity revoke <profile-id> [flags]

Examples:
  aiplex identity revoke google-ws

Flags:
  -h, --help[=true|false]   help for revoke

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

### `aiplex identity reconcile-sessions`

```text
Audit delegated OAuth sessions across the specified Google Cloud project.
Use a separate operator identity with Application Default Credentials. This
command reads metadata directly from Secret Manager and prints counts only.

Active includes versions pending destruction. Inventory counts reflect the
state before cleanup. Destroyed and scheduled count changes in this run.

By default the audit makes no changes. After review, pass --apply and
--max-destroy together to request destruction without a prompt. A partial
scan or failed operation returns a nonzero exit code. Check skipped versions
even after a successful run, especially when the limit was reached.

Usage:
  aiplex identity reconcile-sessions [flags]

Examples:
  aiplex identity reconcile-sessions --project example-project -o json
  aiplex identity reconcile-sessions --project example-project --apply --max-destroy 25

Flags:
      --apply[=true|false]   Request destruction of eligible versions up to the explicit limit
  -h, --help[=true|false]    help for reconcile-sessions
      --max-destroy N        Cap destruction requests at N (1–10000, requires --apply)
      --project ID           Google Cloud project ID or number (required)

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

