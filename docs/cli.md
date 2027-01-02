# The aiplex command line

`aiplex` is one command for the AIPlex API. This page covers the parts every command shares: how it
finds the API and the token, output formats, exit codes, confirmation prompts, colour, shell completion
and `--debug`. The per-command reference is generated from the binary's help; run `aiplex <command> --help`
for flags and examples. For the local stack, see [local development](local-development.md).

The CLI is implemented in `cmd/aiplex-cli`. The resolution order below is from `resolveTarget` in
`cmd/aiplex-cli/target.go` and the context handling in `cmd/aiplex-cli/main.go`.

## Command groups

These are the groups `aiplex --help` lists, with the page that covers each. Every group also has
its own `--help`.

| Group | Commands | Covered in |
| --- | --- | --- |
| Get started | `dev`, `login`, `logout`, `auth`, `whoami`, `config`, `ctx`, `doctor`, `health`, `version`, `init`, `quickstart` | [local development](local-development.md), this page |
| Connect clients | `access-points`, `connect`, `who`, `clients` | [access points](access-points.md), [harness onboarding](harness-onboarding.md) |
| Models | `llm` (surfaces, routes, batches, capacity) | [model providers](model-providers.md), [model batches](model-batches.md) |
| Tools | `mcp` (connections, registry, serve), `tools`, `tool-auth`, `skills` | [tool connection auth](tool-connection-auth.md), [policy rules](tool-policy-rules.md), [MCP Registry import](mcp-registry-import.md) |
| Agents and identity | `agents`, `identity`, `a2a` | [agent identity federation](agent-identity-federation.md), [connected Plexes](connected-plexes.md) |
| Usage and quota | `usage` (records, summary, prices, backfill, feedback, config), `quota`, `budgets`, `hooks` | [usage ledger](usage-ledger.md), [QuotaPlex administration](quotaplex-administration.md), [budgets](budgets.md), [request hooks](request-hooks.md) |
| Operate | `status`, `resources`, `apply`, `validate`, `modules`, `platform`, `upgrade`, `infra`, `native`, `catalog`, `deploy`, `undeploy`, `list`, `get`, `logs`, `runs`, `console`, `tui` | [Google Cloud permissions](gcp-permissions.md), [modules](modules.md), [native agent governance](native-agent-governance.md) |
| Additional | `completion`, `help` | [shell completion](#shell-completion) |

Several commands manage different things called agents. `agents` (with `list agents` and `get agent`)
manages OAuth agent registrations, the OAuth clients workloads sign in as. `a2a shared` manages shared agents,
`a2a agents` lists deployed A2A agent instances, `a2a connections` lists agent connections, and `who agent`
shows callers of kind agent. [Naming](naming.md) defines each.

`aiplex access-points routing` shows the live routing and breaker state of an access point
([reliability and routing](reliability-and-routing.md)). The request order that hooks, routing, budgets
and tool rules apply is in [request lifecycle](request-lifecycle.md).

## Set up a workstation

For an existing deployment, save its API URL and check it before signing in.

```bash
aiplex config set-context prod --url https://aiplex.example.com
aiplex config check
aiplex login --context prod
aiplex doctor --client
```

On a managed workstation, start with `aiplex config check`. If the context and URL are correct,
sign in to that context. To try the built-in mocks, run `aiplex dev --detach` followed by
`aiplex doctor --client`. The local stack creates the context and credentials.

| Command | What it checks |
| --- | --- |
| `aiplex config show` | Lists saved contexts by name. A stored token still needs verification. |
| `aiplex --context prod config check -o json` | Reports the effective context, whether its settings are managed, the API URL, the sources of these settings and the token, any recorded expiry, problems and the next step. Also supports `-o yaml`. |
| `aiplex doctor --client` | Checks CLI settings, calls `/healthz` without credentials and asks `/api/v1/iam/whoami` to verify access. Skips cloud tools, cluster checks and operator diagnostics. |
| `aiplex doctor` | Adds platform checks for operators. |
| `aiplex doctor --setup` | Asks the API for setup mistakes that fail silently, each with the command that fixes it. Needs the admin role. See [Setup checks](#setup-checks). |

`config check` works offline. It never creates a profile, attempts a refresh or prints a token.
It exits 2 with `ok: false` for missing or invalid targets, unreadable settings or selected credentials,
a missing context selection by name, or a different URL overriding a context without an explicit token.
An explicitly configured URL can be valid before sign-in. Check `token_source` to see whether a token
is available. To verify it, run `doctor --client`. An identity response of 401 or 403 exits 3 in
client mode. Both modes require a 2xx health response and refuse redirects.

## Finding the API and the token

Every command resolves three things, in this order. The first source that is set wins.

| Setting | Order | Notes |
| --- | --- | --- |
| API URL | `--url`, then `AIPLEX_URL`, then the URL of the context, then `http://localhost:8080` | The last one is the default when nothing else is set. |
| Token | `--token`, then `AIPLEX_TOKEN`, then the token stored for the context if its URL matches | A stored token that is within five minutes of its recorded expiry is refreshed first, when it has a refresh token. The refresh prints nothing and keeps the stored refresh token when the token endpoint does not send a new one. |
| Context | `--context`, then `AIPLEX_CONTEXT`, then the current context | A name that does not exist stops the command with exit 2. |

For non-interactive sign-in, pipe the raw token from a secret manager or redirect a protected file.
For example, `aiplex login --context prod --token-stdin < /run/secrets/aiplex-token` keeps the token out of the
command line and shell history. Supply a single token up to 64 KiB with an optional final newline. Omit the
`Bearer` prefix. This stores the token without validating it online. Run `aiplex --context prod doctor --client`
to check the resulting identity.

A context is a named URL and credential pair. The CLI keeps contexts in `~/.aiplex/config.json` and tokens in
`~/.aiplex/credentials.json`. `aiplex login` signs in to the current context (`aiplex login --context prod` for
another) with the device grant and stores the token there. Switch contexts with `aiplex ctx <name>` or
`aiplex config use-context <name>`, and list them with `aiplex config show`.

The URL for a new context must use HTTPS or loopback HTTP. Keep credentials, queries and fragments out
of the URL. A path prefix such as `https://aiplex.example.com/team` is allowed. If `--url` or
`AIPLEX_URL` points to a different base URL, including a different prefix, the CLI skips stored
credentials and refresh. Trailing slashes do not affect this comparison. A token supplied by flag or
environment still takes precedence. When moving from a local dev shell to a remote context, clear
the shell overrides first.

```bash
unset AIPLEX_URL AIPLEX_TOKEN AIPLEX_CONTEXT
aiplex --context prod config check
aiplex --context prod doctor --client
```

`config set-context` preserves unspecified fields. Clear a field explicitly with
`aiplex config set-context prod --project=`. To change the URL of a signed-in context, pick a new
name or run `aiplex --context prod logout` before updating `prod`. A conflicting URL exits 5.
`login` honors `AIPLEX_CONTEXT` when `--context` is absent. If the device flow is unavailable,
the CLI prints manual steps and exits 3 without changing credentials.

The CLI writes configuration and credentials through separate private temporary files and renames
each into place. It reads legacy plaintext credentials and encrypts the next save. Deleting a local
context removes its credentials first. A managed context comes from the organization and can be
signed out locally.

`aiplex whoami` shows which of these the CLI is using. Against a local `aiplex dev`, after `eval "$(aiplex dev env)"`:

```text
Context:      local
API:          http://127.0.0.1:8080  (from AIPLEX_URL)
Token:        from AIPLEX_TOKEN, expires in 11h
Principal:    principal-3962fbf95aa914f120b3db67f2d5f5aac482b65d6e63475a80e231a19c65f093  (developer@localhost)
Subject:      developer
Tenant:       development  (the home tenant; tenancy: single)
Groups:       aiplex-local-admins
Roles:        admin
Grants:       a2a:* aiplex:* llm:* mcp:* skill:*
```

`whoami` names the source of each value. If the token is rejected, it says so and that the token came from
`AIPLEX_TOKEN`; unset that variable to use the stored token.

The identity lines come from the API's answer (`GET /api/v1/iam/whoami`), one fact per line:

| Line | Shows |
| --- | --- |
| `Principal` | The canonical principal ID. The email, else the display name, else the subject follows in parentheses as a label; it is not an identifier. |
| `Actor` | Only for a delegated call (a token with an `act` claim): the actor's ID and subject. The principal is the subject the actor acts for. |
| `OAuth client` | Only when the token names one: its authorized party (`azp`). |
| `Tenant` | The tenant this request resolved to, with the deployment's home tenant and tenancy mode. `unknown` when the API did not report one, for example when your grants name two tenants. The tenancy mode is left out when the API could not establish it; that is unknown, not single-tenant. |
| `Groups` | Verified group memberships, or `none reported`. The API does not distinguish no groups from an identity provider that did not report them. |
| `Roles` | Your roles. A delegated actor has none: it does not inherit the principal's roles. |
| `Grants` | The effective scopes of this request (`scopes`), after the server applies any limit on a delegated actor (see the IAM API's `scopes`). The principal's group grants (`group_scopes`) are not added. |

A delegated call looks like this:

```text
Principal:    principal-aaaa…  (alice@example.com)
Subject:      alice-sub
Actor:        principal-bbbb…  (subject agent-7, acting for the principal)
OAuth client: harness-client
Tenant:       acme  (home tenant: platform; tenancy: multi)
Groups:       eng
Roles:        none (a delegated actor does not inherit the principal's roles)
Grants:       llm:model:mock-gpt
```

`aiplex whoami --server -o json` (or `-o yaml`) prints the API's answer with every field it returned, including
`tenant_id`, `home_tenant`, `tenancy_mode`, `identity.actor_id` and `identity.authorized_party`. The fields are
described in the [IAM API](https://vamsiramakrishnan.github.io/aiplex/docs/api/iam#get-apiv1iamwhoami).

An unknown context stops before the command runs:

```text
Error: context "nope" does not exist
  List contexts with: aiplex config show
```

`aiplex doctor` looks at the token twice. Its CLI Configuration check reads only the configuration and
credentials files and does not call the API. It names where the token comes from (`--token`, `AIPLEX_TOKEN`
or the token stored for the context) and says it is not yet verified. For a stored token it adds the expiry
recorded in `credentials.json`:

| Recorded expiry | Doctor says |
| --- | --- |
| In the future | `[pass]` with the recorded expiry, not yet verified |
| Not recorded, or not an RFC 3339 time | `[pass]` with the expiry unknown, not yet verified. It does not call the token valid. |
| Past, with a refresh token stored and a URL on the context | `[INFO]` that the recorded expiry has passed and that the CLI will try to refresh the token on its next request, which is the identity check |
| Past, with no refresh token or no URL on the context | `[WARN]` that the recorded expiry has passed, with `aiplex login --context <name>` (for a loopback API, such as `aiplex dev`, restart `aiplex dev`) |

The recorded expiry is what the CLI wrote when it stored the token: the token's own `exp` claim when it is a JWT
(read without verifying it), else the `expires_in` the sign-in or refresh returned, else 24 hours after it was
stored. Credentials stored by an earlier CLI always recorded 24 hours. A recorded expiry in the future does not
mean the API still accepts the token. When the stored token is a JWT, doctor also reads its `exp` claim. If that
has passed while the recorded expiry is still more than five minutes away, or none is recorded, the CLI will not
refresh the token yet, so doctor warns and names `aiplex login` (or a restart of `aiplex dev`).

Only the API Server check says "Authenticated", after `GET /api/v1/iam/whoami` accepts the token. Doctor
resolves the API URL without refreshing the stored token, so a refresh happens once, just before that check.
The configuration check does not read the expiry inside a token from `--token` or `AIPLEX_TOKEN`, and neither
check prints any part of a token.

## Setup checks

Some setup mistakes produce no error until a call is refused, or never: a role binding that
matches nobody grants nothing, and a budget QuotaPlex cannot enforce stops nothing.
`GET /api/v1/setup/checks` looks for them in the saved configuration of the caller's tenant
(the tenant of the verified identity) and the deployment's identity configuration.
It is admin only and deployment-wide: it lists role bindings and identity sources, so other
tenants are refused. `aiplex doctor --setup` prints the findings with their fixes;
`-o json` prints the API's response. The command exits 1 when any finding is an error.

The API also runs the checks once at boot for the home tenant and logs each finding as a
structured warning (fields `code`, `severity`, `subject`, `fix`), then a summary line. Boot
waits at most 10 seconds for them. In a deployment without a home tenant they are not run at
boot. Findings name ids, issuers, pool ids and counts; they never contain a secret value.

| Code | Severity | What is wrong | Fix |
| --- | --- | --- | --- |
| `ROLE_BINDING_UNPINNED` | error | A role binding lacks `provider` or `pool_id` while several identity sources or identity federation are configured. Such a binding matches nobody. | `aiplex iam role-bindings get <id> -o yaml > binding.yaml`, set `provider` and `pool_id` to one of the configured sources (listed in the fix), then `aiplex iam role-bindings apply -f binding.yaml` |
| `ROLE_BINDING_UNKNOWN_SOURCE` | warning | A pinned role binding names an issuer and pool that no static identity source has, and federation is off. It matches nobody. | The same commands |
| `QUOTA_BINDINGS_MISSING` | error | QuotaPlex is on, but operations of saved model surfaces, tool connections or agent connections have no quota binding. Their calls are refused with 503 `QUOTA_COVERAGE_UNAVAILABLE`. The count comes from the plan `aiplex quota deployment-file` writes. | `aiplex quota deployment-file --from <current quota file> --out quota.json`, mount it as `AIPLEX_QUOTA_FILE` on every replica and restart them |
| `QUOTAPLEX_OFF_WITH_BUDGETS` | error | Budgets are saved but the `quotaplex` module is off. No budget is enforced and budget changes are refused. | Write the quota file as above, add `quotaplex` to `AIPLEX_MODULES`, restart every replica |
| `QUOTAPLEX_OFF_WITH_QOS` | error | An access point sets `qos` but the `quotaplex` module is off. Every call through it is refused with 503 `QUOTA_UNAVAILABLE`. | As above, or remove `qos` from the access point |
| `QUOTAPLEX_TENANT_MISSING` | error | QuotaPlex is on but the quota file has no policy for this tenant, which has budgets or access points with `qos`. | Write the quota file as above and restart every replica |
| `BUDGET_NO_MEMBERS` | warning | A budget names no group, principal, agent, client registration, access point or project, and no budget has it as parent. It matches no call. | `aiplex budgets get <id> -o yaml > budget.yaml`, add members, `aiplex budgets update <id> -f budget.yaml` |
| `BUDGET_UNMATCHABLE` | warning | A budget names an access point that does not exist, or a group whose source no configured identity source produces. | The same commands; the fix lists the group sources of the configured identity sources |
| `BUDGET_GROUPS_UNVERIFIED` | info | Identity federation or a directory membership resolver can supply group sources at runtime, so budget groups cannot be checked. Nothing is guessed. | None |
| `MODEL_UNPRICED` | warning | An access point model has no saved model price for a standard request now. Its cost is recorded as unknown, and a cost budget that applies refuses its calls unless `on_unknown_cost` is `allow_and_flag`. | `aiplex usage prices catalog import --all-for-access-point <ap>`, or `aiplex usage prices set <model> --provider <provider> --input-per-mtok <price> --output-per-mtok <price>` |
| `IDENTITY_SOURCE_MISSING` | error or warning | Outside development mode: no identity source at all (error), or no source identifies people (`is_workforce`) and federation is off, so access points that admit only users admit nobody (warning). | Set `JWT_ISSUER` or `AIPLEX_IDENTITY_PROVIDERS_FILE`; for people, `IDENTITY_WORKFORCE=true` or `is_workforce: true` on a source |
| `SIGN_IN_NOT_RENEWED` | warning | The `login` block of a user identity provider does not ask for `offline_access`, so people sign in again whenever a token runs out. The check reads the saved scopes; it cannot tell whether the provider issues refresh tokens. Google, which has no such scope, is left out. | Allow refresh tokens for the client at the provider, add `offline_access` to `login.scopes`, `aiplex identity user-providers apply -f provider.json` |
| `BILLING_NOT_CONFIGURED` | info | `AIPLEX_BILLING_ACCOUNT` or `AIPLEX_BILLING_EXPORT_TABLE` is not set, so the `/api/v1/billing` routes (price sync and reconciliation from the API and the Console) answer 503 for what needs it. The CLI commands, which use your own Google credentials, are not affected. | Set the missing settings on every replica, run the API with a Google identity that can read them, and restart; see [price sync](price-sync.md#from-the-api-and-console) |
| `SETUP_CHECK_UNAVAILABLE` | error | A check could not read what it needs, so its result is unknown. It is never reported as passing. | Check the store with `aiplex health`, then run `aiplex doctor --setup` again |

The Console's **Setup** page (administrators only; **Setup checks** on the Platform page, or the command palette) shows the same findings, grouped
by severity, with a Copy button for each `aiplex` command in a fix, and **Run checks again**.
**Download quota file** reads `GET /api/v1/quota/deployment-plan` and shows its warnings, unpriced
models and validation. If the plan validates, it downloads `quota.json`, in the shape
`aiplex quota deployment-file` writes. The file holds only this tenant and is not merged with an
existing file. To keep the other tenants and sections of a quota file, use
`aiplex quota deployment-file --from <current quota file>`. If the plan does not validate, nothing
is downloaded.

Limits: the checks read saved configuration only. They do not call providers, verify that a
price is correct, or prove that a group exists in the identity provider. `MODEL_UNPRICED`
looks at standard-tier, non-batch prices only. A missing surface or an access point that does
not decode is left to access point validation. Development mode (`aiplex dev`) skips
`IDENTITY_SOURCE_MISSING`, because running without identity sources there is by design.

## Output formats

`-o` (`--output`) takes one value for every command:

| Format | Shows |
| --- | --- |
| `table` (default) | A compact table. Long values are shortened. |
| `wide` | Every column, untruncated. Usage records add the record ID, plane, agent, principal ID, client, session, batch, cache, modality, units and latency columns. |
| `json` | The API's response as JSON. Use it in scripts. |
| `yaml` | The same data as YAML. |

Usage records show the default columns and the wide ones:

```text
TIME      MODEL/TOOL  CALLER               ACCESS POINT  STATUS  IN  OUT  COST
just now  mock-gpt    developer@localhost  local         ok      1   9    USD 0.000006 (estimated)

Record IDs and every counter: -o wide. One record in full: aiplex usage get <id>.
```

`-o yaml` on a single resource prints the resource as YAML:

```text
id: local
kind: access-point
revision: 1
spec:
  caller_kinds:
    - user
    - agent
    - client
  display_name: Local development
  id: local
```

Use `-o json` for scripts. The JSON carries the revision that the write commands need.
A record printed this way can be edited and given back with `-f` to `access-points apply`,
`budgets update` and `budgets create --update`: they send the record's revision as it is
(pinned), so the write is refused with exit 5 if someone changed the resource since it was
read. A bare specification is written at the revision the command reads just before the write.

## Colour

Colour is used only when standard output is a terminal and `NO_COLOR` is not set. Two ways to turn it off:

- `--no-color` on any command.
- `NO_COLOR=1` (any value) in the environment. This is the [no-color.org](https://no-color.org) convention.

## Exit codes

Every command exits with one of these codes. Scripts can branch on them.

| Code | Meaning |
| --- | --- |
| 0 | success |
| 1 | error (including server errors) |
| 2 | invalid input: bad flags or arguments, or a specification the server rejected |
| 3 | not signed in, token rejected, or not permitted |
| 4 | not found |
| 5 | conflict: the resource changed since it was read, already exists, needs its revision, or is in a state that refuses the change (the message says which, and whether running the command again can help) |
| 6 | the API could not be reached, or did not answer in time. After a write that timed out, the message says the outcome is unknown: the API may have carried it out |

A few examples. A mistyped access point ID exits 4:

```text
Error: access point "locl" not found
  Did you mean: local
  List them with: aiplex access-points list
  aiplex dev keeps state in memory: anything created before it restarted is gone.
```

An unreachable API exits 6, with the place it looked:

```text
Error: nothing is answering at http://127.0.0.1:1 (from --url)
  Start a local AIPlex with: aiplex dev   (or in the background: aiplex dev --detach)
  Or point the CLI elsewhere with --url, AIPLEX_URL or: aiplex config use-context <name>
```

A bad flag exits 2 and shows the usage:

```text
Error: unknown flag: --bogus
  Usage: aiplex usage summary [flags]
  Example: aiplex usage summary --by model,agent --since 7d
  More: aiplex usage summary --help
```

Errors that name a resource often add a `Did you mean` line for a close match, and a `List them with` line.

### Tenant authority refusals

The CLI explains the published [tenant authority codes](tenant-authority.md#stable-refusal-semantics) by code,
including on `aiplex mcp connections call` and `test`. None of them is fixed by granting a role on its own, and none
of them shows that earlier work did not run: before retrying a model, tool or agent call, check what the refused
request and any earlier attempt did. The CLI names the request's own records, `aiplex usage records --request-id
<id>` and `--parent-request-id <id>`, and `aiplex usage records --since 15m` for earlier attempts. The CLI has no
command that manages tenants. An authorized deployment administrator manages the tenant directory through
`PUT /api/v1/tenants/{id}`, which replaces the whole specification: to suspend or reactivate a tenant, read it and
write its full specification back with the new `status` ([register and suspend
tenants](tenant-authority.md#register-and-suspend-tenants)).

| HTTP and code | Exit | What it means and what to do |
| --- | --- | --- |
| 403 `TENANT_REQUIRED` | 3 | No valid trusted tenant context, or a missing or substituted internal admission proof. Reauthenticate and start a new request. |
| 403 `TENANT_NOT_REGISTERED` | 3 | The selected tenant has no directory record and this deployment requires one. An administrator registers it with its full specification; granting a role does not. |
| 403 `TENANT_SUSPENDED` | 3 | New managed execution is denied for the tenant. An administrator reactivates it by writing its full specification back with `status: active`; granting a role does not. Reads are not blanket-disabled. |
| 403 `AUTHORIZATION_CHANGED` | 3 | The credential expired, or the principal, actor, tenant, a captured role or a captured scope changed after admission. Reauthenticate and submit a new request. |
| 409 `TENANT_CHANGED` | 5 | The tenant's directory record changed after admission. Not a revision conflict on your resource: check what the request did, then start a new one; the conflict does not show that earlier provider work did not happen. |
| 503 `TENANT_UNAVAILABLE` | 1 | The tenant directory could not establish current state. Not a suspension, a revoked permission or empty data. Try again later. |
| 503 `AUTHORIZATION_UNAVAILABLE` | 1 | The current-access lookup failed. Not a revoked permission or empty data. Try again later. |
| 503 `TENANT_VIEW_UNAVAILABLE` | 1 | A tenant write committed but its detail view could not be read. The change was not undone; reload the tenant and send its current ETag with any further change. |

## Debugging

If a refusal or a tool's own JSON-RPC error comes with `X-Aiplex-Attempt-ID`,
the CLI prints the read-only `aiplex quota attempt <id>` lookup. It does not
print the receipt of a successful call. On errors, the Go, Python and TypeScript
SDK error types carry the receipt as `AttemptID`, `attempt_id` and `attemptId`;
the Go SDK's `ToolCallError` also has `AttemptID`. An attempt receipt identifies
one accounting attempt. Inspect its state before deciding whether to issue a
new call. If AIPlex cannot record a call that a tool has already answered, the
caller gets an error, usually a 503, with `dispatch: responded`. So the CLI says
of a `tools/call` 503 that the tool may already have completed. The exceptions
are the 503s with `dispatch: not_sent` and those the API sends only before
dispatch (`TOOL_CONFIGURATION_UNAVAILABLE`, `TOOL_EXECUTION_UNAVAILABLE`,
`HOOK_POLICY_UNAVAILABLE`, `QUOTA_UNAVAILABLE`, `QUOTA_BUSY`): they authorize no dispatch, but
do not show whether an earlier attempt ran. Tenant and current-access outages are
explained as in [tenant authority refusals](#tenant-authority-refusals), and a
credential failure as described below. Empty usage search results leave the
outcome unknown. A 409 `QUOTA_ATTEMPT_CONFLICT` can refer to a previous
dispatch. Check the original attempt before choosing a new key.

`DELEGATED_OAUTH_REQUIRED` (exit 3) is not about your AIPlex login. The
connection calls its provider as you, and the message has the
`aiplex identity authorize` command to run. A 503 `CREDENTIAL_UNAVAILABLE` that
names a reason in parentheses is a [temporary
failure](identityplex.md#recover-a-delegated-session) of that session. You do not
have to sign in again.

A `tools/call` 502 or 504 says that the tool server could not be reached, was too
slow or gave no valid answer. The CLI prints the `dispatch` the API reports.
`not_sent` means that AIPlex obtained no connection to the tool server. With
`unknown` or `responded` the tool may have run or may still be running, so check
before you call it again.

A tool server's own JSON-RPC error is not marked with `X-Aiplex-Error-Code`, so
the CLI shows it as the tool server's answer (exit 1): the call reached the tool,
even when the tool server uses a code or reason that looks like a quota refusal.
The gateway relays a tool server's `X-Request-ID` over AIPlex's own when the tool
server sends one, so the CLI cannot tell whose ID that header holds and shows no
request ID for such an error; the attempt lookup, when there is one, still
identifies the call. A 503 `CREDENTIAL_UNAVAILABLE` on a `tools/call` can follow
a first try that reached the tool, because the gateway fetches the credential
again when it retries a read-only-annotated tool.

The CLI shows the request and trace IDs when the API reports them. Send the request ID
when you report a problem. A 403 is explained by its code: a missing role, a tenant the verified identity does not
have (the tenant always comes from the verified identity), a suspended or unregistered tenant (see [tenant authority
refusals](#tenant-authority-refusals)), a trust or sharing decision, a pinned digest, or an access point that does
not admit you.

`--debug` prints the raw error after the friendly message, with the HTTP status, the API error code and the
request ID:

```text
Error: access point "locl" not found
  Did you mean: local
  List them with: aiplex access-points list
  aiplex dev keeps state in memory: anything created before it restarted is gone.
[DEBUG] *aiplex.Error: get access point: aiplex: NOT_FOUND (404): resource not found
[DEBUG] HTTP 404 code=NOT_FOUND request_id=req-25 details=map[]
```

## Confirmation prompts and `--yes`

Destructive commands ask first when standard input and standard error are both a terminal. The question ends
`[y/N]`, and anything but `y` or `yes` cancels with nothing deleted.

When there is no terminal, as in a script, a pipe or CI, the command **refuses** (exit 2) and deletes nothing,
unless `--yes` (or `-y`) is given. The refusal says to add `--yes`. The check is in `confirm` in
`cmd/aiplex-cli/cmd_mcp.go`. For example, `aiplex access-points delete local < /dev/null` exits 2 and leaves the
access point in place.

The commands that take `--yes` include:

- Subcommands named `delete`: `aiplex access-points delete`, `aiplex llm surfaces delete`, `aiplex mcp connections delete`,
  `aiplex usage prices delete`, `aiplex agents delete`, `aiplex clients delete` and `aiplex resources delete`. `rm` and `remove` are
  aliases of every `delete` ([verb aliases](#verb-aliases)).
- `aiplex undeploy`
- `aiplex config delete-context`
- `aiplex platform apply` (approves the Terraform changes) and `aiplex platform destroy`

The commands that write outside the API ask the same way, and refuse without a terminal unless `--yes` is given:

- `aiplex connect <access-point> --client <client> --write` (a diff of each client config file) and `aiplex connect --undo`
  ([harness onboarding](harness-onboarding.md))
- `aiplex usage prices catalog import` (creates price resources; `--dry-run` writes nothing)
- `aiplex usage prices backfill` (prices records whose cost was unknown; shows the dry-run result first, `--dry-run` writes nothing)

`aiplex platform preflight` only reads, and it changes nothing in Google Cloud.

`aiplex platform destroy` does not use the terminal check. Without `--yes` it reads a line from standard input
and proceeds only if that line is `destroy`. There is no top-level `aiplex delete`, `aiplex remove` or
`aiplex delete-context` command.

## Verb aliases

Three verbs have the same short names everywhere in the command tree:

| Command | Also answers to |
| --- | --- |
| `list` | `ls` |
| `get` | `show`, `describe` |
| `delete` | `rm`, `remove` |

`aiplex mcp connections ls`, `aiplex clients show local`, `aiplex budgets rm team-a` and `aiplex runs ls` all work. A
command named `remove` (it detaches an entry from a list, such as a tool-call rule) answers to `rm` and `delete`. The
aliases are decided in one function, `applyVerbAliases` in `cmd/aiplex-cli/aliases.go`, which walks the whole tree after
it is built, so a command added later has them without declaring anything. If a group already has a real subcommand
or alias with one of these names, that name is left off for the group and the subcommand keeps it. No group has such a
conflict today, and a test fails if one appears without being listed. Other aliases (`ap` for `access-points`,
`add` for `create`) are declared on their commands.

Every command has a one-line description, which `aiplex <group> --help` lists. A test fails when one is empty or uses
an internal word such as "plane" where [the glossary](naming.md) says "module".

## Shell completion

`aiplex completion <shell>` prints a completion script for `bash`, `zsh`, `fish` or `powershell`. It completes
commands and flags, and the ids a command takes, by asking the current API with one request and a 1.5 second
timeout. The ids are those of access points, model surfaces, tool connections, agent connections, budgets, prices,
identity providers, hook policies, clients, agents and their identity bindings, role bindings, delegations, runs,
deployed instances, catalog templates, modules, native governance bindings, model providers, callers (`aiplex who`
completes the kind, then the ids of that kind), canonical user principals (`agents user-scopes`), and quota and usage
ledger ids, for example `aiplex runs inspect <Tab>` or
`aiplex agents identity get <agent> <Tab>`. `aiplex resources get <Tab>` completes the resource kinds, then the ids of
the kind you typed. The names of your CLI contexts complete from the local configuration file.

Completion runs inside your shell on every Tab, so it is restricted:

- It sends one `GET` to a list route and nothing else, with the same URL and token as every other command.
- It offers nothing, and prints nothing, when the API cannot be reached, the API refuses the request (not signed in,
  or your role cannot read the list), or the list is empty. It sends no request when your stored login is known to be
  expired (it does not refresh it). Under `aiplex dev` an unauthenticated request is served as the local developer,
  so ids are offered there without signing in.
- Only one page of a paged list is offered: the first 64 ids of a quota inventory kind, the newest page of the usage
  ledger, and the first 50 callers of a kind. An id beyond the page still works when typed in full.
- It never prompts, never writes a file (an expired token is not refreshed, and `~/.aiplex` is not created), and
  never waits longer than the timeout.
- An id from the server is offered only if it is made of letters, digits and `. _ : / @ + = , -`, does not start with
  a dash and is at most 200 characters; anything else (white space, control characters, quotes, `$`, `;` and so on)
  is dropped, so a hostile id cannot add a flag, a second candidate or a command to your command line. At most 200
  ids are offered.

Each command's ids are one row in `completionTable` (`cmd/aiplex-cli/completion_ids.go`). Arguments that cannot be
completed are listed with the reason in `cannotCompleteIDs` (`completion_ids_test.go`): a new id you are about to
choose, a file, a plan id that no list route returns, search text, and names in the bundled price catalogues or the external MCP Registry. A test walks the command tree and fails for a command that takes an argument and is in
neither place. Flag values complete too for `--access-point`, `--tool`, `--context` and `--output`, through the same read-only client; other flags do not. Optional arguments written `[name]` in a command's usage are covered by the same test as required `<id>` ones.

```sh
# Bash (~/.bashrc or ~/.bash_profile)
echo 'source <(aiplex completion bash)' >> ~/.bashrc
source ~/.bashrc

# Zsh (~/.zshrc)
echo 'source <(aiplex completion zsh)' >> ~/.zshrc
source ~/.zshrc

# Fish
aiplex completion fish > ~/.config/fish/completions/aiplex.fish
```

The command's own help also gives the PowerShell line (`aiplex completion powershell | Out-String | Invoke-Expression`)
and a zsh form that writes to `fpath`. Run `aiplex completion --help` for them.

## Related pages

- [Local development](local-development.md): `aiplex dev`, its flags, background runs and the local stack.
- [Access points](access-points.md): `aiplex access-points create`, `apply` and the single pane.
- [Tool connection auth](tool-connection-auth.md): `aiplex mcp connections`.
- [Model providers](model-providers.md): `aiplex llm surfaces create`.
- [Usage ledger](usage-ledger.md#cli): `aiplex usage` and its columns.
- [Usage ledger, price catalogue](usage-ledger.md#price-catalogue): `aiplex usage prices catalog search|show|import`.
- [Harness onboarding](harness-onboarding.md): `aiplex connect --write` and `--undo`, `aiplex auth print-token` and `aiplex mcp serve`.
- [Observability](observability.md): `aiplex dev --otel`, and the telemetry variables the API reads.
- [Google Cloud permissions](gcp-permissions.md): `aiplex platform preflight`, and the upgrade steps.
