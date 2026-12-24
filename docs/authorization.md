# Authorization

This page states how an API request is allowed or refused. It covers the route policy,
roles, grants, tenant scope, the filtered views, rate limits and response headers.
The route classes below come from `internal/apiserver/route_policy.go`. The intended policy for
each mounted route is in `internal/apiserver/authz_policy_test.go`.

## Layers

A request passes these checks in order:

1. **Identity.** A bearer token is verified when present. A request whose token does not verify
   carries no identity, so every route that needs one answers `401`. `WIFAuthMode` sets the
   identity and the resolved roles and scopes on the request (`internal/api/middleware.go`).
2. **Route policy.** The route is classified by its mounted pattern, not its raw path. The first
   matching rule wins (`internal/api/route_policy.go`). A route with no rule is classed
   `operator` and is deployment-wide. A request that matches no route is passed on, so the router
   answers `404` or `405`.
3. **Handler checks.** Handlers apply finer checks: an action grant, ownership of the record, or
   admission to an access point. The route class is the first gate, not the only one.

The API's JWKS verifier (`internal/auth/jwks.go`) caches signing keys for one hour by default
(configurable from one second to 24 hours). A slow key refresh does not block verification with
a still-valid cached key. Once the cache expires, requests require a successful refresh; expired
keys are never used as a fallback. Unknown-key probes against a fresh cache and failed refreshes
are limited to one refresh per minute. A shorter configured cache TTL can refresh on expiry after
a successful fetch without weakening the failure backoff. Concurrent requests that need a refresh
share one fetch; a request that gives up stops waiting at its own deadline without cancelling
the fetch for the others. The fetch never follows redirects, times out after at most ten seconds
(five by default), accepts only HTTP 200 and reads at most 1 MiB. The key rules, algorithms and
claim checks are in [agent identity federation](agent-identity-federation.md#presets).

## Policy classes

The class names are the values the code prints (`RouteAccess.String()`). The intended-policy test
uses the short names in the last column.

| Class | Who passes | Test name |
| --- | --- | --- |
| `public` | Any caller. No identity is needed. | `public` |
| `internal` | Any caller. The route's own shared-secret guard decides. See [known limits](#known-limits). | `internal` |
| `authenticated` | Any verified identity, including a caller with no role. The handler scopes the data to the caller or checks a grant. | `auth` |
| `operator` | Roles `admin` or `deployer`. This is the default for any route without a rule. | `op` |
| `admin` | Role `admin` only. | `admin` |

Some named budget routes also admit a [budget adjuster](#budget-adjusters).
The route test marks this alternative with `adjust/t+grant`.

Every rule also has a scope:

- **Tenant-scoped** routes return data partitioned by the caller's tenant. A caller bound to another
  tenant sees only that tenant's data.
- **Deployment-wide** routes act on state shared by the whole deployment. An identity bound to a
  different tenant is refused with `403 DEPLOYMENT_SCOPE_REQUIRED`. See [tenant rules](#tenant-rules).

Refusals use these codes. An anonymous caller gets `401 UNAUTHENTICATED` on every class except
`public` and `internal`. A verified caller without the required role gets `403 ROLE_REQUIRED`.

## Route groups

The table groups routes by API area. It is not a full list. For the complete table, see
[the machine-readable route table](#the-machine-readable-table).

| API area | Class | Scope | Routes |
| --- | --- | --- | --- |
| Health, login, metadata | `public` | tenant | `/healthz`, `/readyz`, `/auth/login`, the RFC 9728 metadata under `/.well-known/oauth-protected-resource`, `/mcp/client-metadata/` |
| Shared-secret callbacks | `internal` | tenant | `POST /auth/token-hook` (guard `AUTH_HOOK_TOKEN`), `POST /internal/tape/events` and `POST /internal/projections/rebuild/{run_id}` (guard `TAPE_INGEST_TOKEN`) |
| Hydra consent | `authenticated` | tenant | `GET` and `POST /auth/consent`. The handler binds the consent to the caller. |
| User scopes | `admin` | deployment | `GET` and `PUT /auth/users/{userId}/scopes` |
| Access point clients | `authenticated` | tenant | `/ap/{id}/…`. The handler applies access point admission, then the model or tool checks. |
| Access point resource | reads `authenticated`; writes `admin` | tenant | `GET /api/v1/access-points`, `GET /api/v1/access-points/{id}`, `PUT` and `DELETE` on `{id}`, `POST {id}/quota-plan` (admin), `GET {id}/routing` (operator: admin or deployer), `POST {id}/cache/purge` (admin). See [filtered access-point view](#filtered-access-point-view). |
| Self-service and static metadata | `authenticated` | tenant | `/api/v1/iam/whoami`, `/api/v1/iam/roles`, `/api/v1/modules`, `/api/v1/agents/identity-presets`, `/api/v1/identity/user-provider-presets`, `/api/v1/mcp/auth-types`, `/api/v1/llm/operations`, `/api/v1/clients/profiles` |
| Usage ledger | reads `authenticated`; prices read `operator`; price writes `admin` | tenant | `/api/v1/usage/records` and `/api/v1/usage/summary` (own records unless admin). See [usage ledger](usage-ledger.md). |
| Named budgets | reads `operator`, writes `admin`, plus [budget adjusters](#budget-adjusters) for specific operations | tenant | Read one definition and manage its adjustments and top-ups. Only admins can change definitions. |
| Quota attempts | `authenticated` | tenant | `GET /api/v1/quota/attempts/{id}`. See [quota attempt reads](#quota-attempt-reads). |
| Invocation | `authenticated`, with a handler grant | tenant | `/api/v1/llm/native/{id}/*`, `/api/v1/llm/gateway/{id}/*`, `POST /api/v1/a2a/connections/{id}/invoke`, `POST /api/v1/mcp/connections/{id}/invoke`, the MCP authorization routes under `/api/v1/mcp/connections/{id}/authorization`, `POST /api/v1/iam/native/bindings/{id}/read` |
| Model batches and capacity | `admin` | tenant | `GET /api/v1/llm/batches`, `GET /api/v1/llm/surfaces/{id}/capacity`. See [model batches](model-batches.md). |
| Native governance writes | `admin` | tenant | Non-GET methods under `/api/v1/iam/native/`. Reads are `operator` with a grant; `admin` reads saved bindings without one. |
| Request-hook policies | `operator` | tenant | `/api/v1/hooks/policies` and `/{id}/test` |
| Tenant access policies | `operator` | tenant | `/api/v1/policies`, `/api/v1/policies/{id}`, `POST /api/v1/policies/explain`, `POST /api/v1/policies/project`, `POST /api/v1/policies/{id}/test` (plus handler-layer cross-plane enforcement on models, tools, skills, and agents). See [access policies](access-policies.md). |
| Tenant administration | `admin` | tenant | `PUT` and `DELETE` on `/api/v1/agents/{clientId}/identities/{id}` |
| Tenant configuration | `operator`, with handler grants | tenant | `/api/v1/agents` (`GET`/`POST`, `GET`/`DELETE /api/v1/agents/{clientId}`, `GET /api/v1/agents/{clientId}/permissions`), `/api/v1/agents/identities/verify`, `/api/v1/agents/{clientId}/identities` (`GET`, `GET /{id}`, `POST /{id}/plan`), `/api/v1/llm/surfaces`, `/api/v1/a2a/connections`, `/api/v1/mcp/` (other than the `authenticated` routes above), `/api/v1/clients/`, `/api/v1/network/`, `/api/v1/quota/` (each operation needs an `aiplex:quota:*` grant), `/api/v1/overview/` (usage withheld for deployers), `/api/v1/iam/native/` (reads) |
| Deployment-wide administration | `admin` | deployment | `/api/v1/iam/role-bindings` and `/{id}`, `POST /api/v1/iam/validate-principal`, `/api/v1/dashboard/`, `/api/v1/llm/usage` (all methods), `PUT` and `DELETE` on `/api/v1/identity/user-providers/{id}`, `POST /api/v1/identity/user-providers/{id}/membership/invalidate` |
| Deployment-wide reads and actions | `operator` | deployment | User identity providers (list and plan), catalog, instances, LLM routes and providers, A2A agents and delegations, skills, the runs API (with run grants), `GET /events/stream`, `GET /v0.1/servers` |
| Agent and skill discovery | `authenticated` | deployment | `GET /a2a/{instanceId}/.well-known/agent.json`, `GET /skills/{instanceId}/.well-known/skills.json` |

The intended class of every mounted route is listed in `intendedRoutePolicy` in
`internal/apiserver/authz_policy_test.go`. A route with a handler grant has an entry ending in `+grant`.

### The machine-readable table

`TestRouteTable` in `internal/apiserver/authz_harness_test.go` writes the mounted routes, with the class
and scope the policy enforces for each, when the environment variable `AIPLEX_ROUTE_TABLE` names a
file path:

```sh
AIPLEX_ROUTE_TABLE="$PWD/route-table.json" go test ./internal/apiserver -run TestRouteTable -count=1
```

The file is a JSON array. Each entry has `method`, `pattern`, `handler`, `middlewares`,
`enforced_policy` and `lane`. The value of `enforced_policy` is `<class>/<scope>`, for example
`authenticated/tenant` or `admin/deployment`. A `+budget_adjuster` suffix indicates an alternate grant for that route.
`lane` is the route's [load-shedding lane](high-availability.md#load-shedding). The test writes the file with mode `0600`. The Makefile
has no target for this.

Two tests check the policy:

- `TestEveryMountedRouteHasAnIntendedPolicy` fails when a mounted route has no entry in
  `intendedRoutePolicy`. A new route is refused to ordinary callers until it is classified.
- `TestRouteAuthorizationMatrix` sends every mounted route once for each caller: anonymous, no role,
  viewer, deployer, admin, a foreign-tenant admin, agent and budget adjuster. It compares each answer with the
  intended policy.

## Roles

The server lists roles and their defaults at `GET /api/v1/iam/roles`.
Omitting scopes selects the role defaults except for `budget_adjuster`, which requires explicit grants.

| Role | Default scopes |
| --- | --- |
| `admin` | `mcp:tools:*`, `mcp:server:*`, `a2a:task:*`, `a2a:agent:*`, `llm:model:*`, `llm:capability:*` |
| `deployer` | `mcp:tools:*`, `mcp:server:*`, `a2a:task:*`, `a2a:agent:*`, `llm:model:*` |
| `viewer` | None. The code comment says viewers read and do not execute. |
| `finops_viewer` | None. The role permits masked tenant usage and exports. |
| `budget_adjuster` | Explicit grants only. See [budget adjusters](#budget-adjusters). |
| `agent` | None by default. Scopes are set per agent at registration. |

### Budget adjusters

Use a dedicated `budget_adjuster` identity for a portal worker. An administrator can apply
the following binding with `aiplex iam role-bindings apply -f portal.yaml` or use the Console's
**Permissions → Role bindings** tab. Replace the issuer, pool, group, tenant and budget IDs.

```yaml
id: portal-worker
provider: https://idp.example.com
pool_id: workload
group: quota-portal-workers
role: budget_adjuster
scopes:
  - aiplex:budget:adjust:acme:third-party-usd
  - aiplex:budget:adjust:acme:third-party-switch
```

Each scope names one tenant and one budget. The server first resolves the [verified tenant](#tenant-rules)
independently. A grant for `acme` never selects that tenant or grants access to the same budget ID
elsewhere. The binding requires both issuer and pool pins, even with a single identity source.
It accepts only literal `aiplex:budget:adjust:<tenant>:<budget>` scopes. Delegated actors cannot use
the role. Manual scopes, wildcards and scopes from other roles cannot extend its list.

For each named budget the worker may read its definition, list adjustments, replace or delete
a partition's adjustment, submit bulk adjustments and post top-ups. This includes **all partitions**
of that budget, so give the worker only the budgets it manages. The role grants no tenant-wide
budget list, definition writes, preview, override-group operations, approval privileges, routing
changes or quota policy access. Other roles remain additive. Remove any old admin or deployer
binding from the worker and check its effective roles before rollout.

### Managing role bindings

A role binding maps an identity-provider group to a role, optionally restricted to one issuer (`provider`)
and pool (`pool_id`) in a single-source deployment. With multiple static identity sources or an enabled
agent or user federation fallback, both fields must be set for a group binding to grant access. A group
name such as `admins` from another identity provider must not inherit the first provider's privileges.
Add issuer and pool pins to existing bindings **before enabling federation**; bindings missing either
pin are ignored. `GET /api/v1/iam/whoami` reports this rule as `platform.role_binding_pins_required`, and the Console uses it to flag ignored bindings. Federated users use pool `user-federation/<tenant>` and agents use
`agent-federation/<tenant>`. Explicit grants to a canonical principal are unchanged.

All of `/api/v1/iam/role-bindings` and `POST /api/v1/iam/validate-principal` are
`admin` routes; `GET /api/v1/iam/roles` is open to any authenticated caller. The Go SDK
(`sdk/aiplex/iam.go`) and the CLI reach all of them:

| Route | CLI | Go SDK |
| --- | --- | --- |
| `GET /api/v1/iam/roles` | `aiplex iam roles` | `ListRoles` |
| `GET /api/v1/iam/role-bindings` (`?group=`) | `aiplex iam role-bindings list [--group g]` | `ListRoleBindings` |
| `GET /api/v1/iam/role-bindings/{id}` | `aiplex iam role-bindings get <id>` | `GetRoleBinding` |
| `POST /api/v1/iam/role-bindings` | `aiplex iam role-bindings apply -f binding.yaml` (new binding) | `CreateRoleBinding` |
| `PUT /api/v1/iam/role-bindings/{id}` | `aiplex iam role-bindings apply -f binding.yaml` (id exists) | `UpdateRoleBinding` |
| `DELETE /api/v1/iam/role-bindings/{id}` | `aiplex iam role-bindings delete <id> [--yes]` | `DeleteRoleBinding` |
| `POST /api/v1/iam/validate-principal` | `aiplex iam validate-principal <principal>` | `ValidatePrincipal` |
| `POST /api/v1/identity/user-providers/{id}/membership/invalidate` | `aiplex identity user-providers invalidate-membership <id> --subject <s>` | `InvalidateUserMembership` |

The Console reaches the same routes from the Permissions page, Role bindings tab (admins only; other
roles see no write controls and the tab makes no request). Edits and deletes send the revision the page
read and a conflict is reported with a reload, never overwritten. An edit always sends the scopes the
form shows, so it cannot widen or clear them by omission. Changing the role in the edit form resets the
selection to the new role's default scopes (shown, with a notice, and adjustable before saving); changing
it back restores nothing but that role's defaults; if the roles list could not be loaded no defaults are
guessed and scopes must be stated before Save. A binding whose stored scopes read back as
unknown cannot be saved until scopes are stated (the form offers "Grant no scopes" for none). On create, the form requires explicit scopes for a budget adjuster.
Other roles start with their defaults and allow an empty selection. The tab is covered by unit tests with the API
mocked; it has not been exercised against a running server.

```yaml
id: platform-admins        # optional on create; the server derives one from provider, pool, group and role
group: platform-eng
role: admin                # see aiplex iam roles
provider: https://idp.example.com
pool_id: workforce
description: Platform engineers
scopes: [mcp:tools:*]      # on create, omitted = the role's default scopes; on update it must be stated
```

Concurrency follows the handler, not the other configuration resources:

- Create sends `If-Match: 0`. An existing ID is `409 CONFLICT`; nothing is overwritten.
- Update and delete need the stored revision in `If-Match`. A missing header is `428`, a stale one is
  `412 REVISION_CONFLICT`. The CLI exits with code 5 for both (see [the CLI exit codes](cli.md)).
  `apply` reads the current revision and sends it, so a concurrent change between the read and the write
  is still refused. A file written by `get -o yaml` carries its `revision`; `apply` refuses it (exit 5)
  when the binding has moved on.
- Update replaces `group`, `role`, `provider`, `pool_id` and `description` with the file's values, so
  leaving one out clears it. The ID cannot change. The API itself keeps the stored scopes when `scopes`
  is omitted from an update (or takes the new role's defaults when the role changes), so the CLI does not
  rely on that: `apply` of an existing binding must state `scopes`, as a list or `[]` for none, and
  refuses a file that omits it or writes `null` (exit 2) instead of keeping scopes the file does not
  show. A budget adjuster always needs explicit scopes. For other roles, omitting `scopes` on
  create gives the role's default scopes and `scopes: []` grants none.
  `get` prints a binding with no stored scopes as `scopes: []`, so `get -o yaml | apply -f -` works for
  bindings from the bootstrap file too.
- Input the client refuses (unknown field, unknown role, bad ID) exits 2, as input the server rejects does.
- `apply` without an `id` always creates, so applying the same file twice is a conflict the second time.
- `delete` asks for confirmation on a terminal and refuses without `--yes` when there is none. People who
  held a role only through the binding lose it on their next request, which can include you; the
  bootstrap role bindings file is the way back.

The client refuses what the server would refuse (blank or over-long group, unknown role, control
characters, an ID with a path separator), but scope syntax is checked by the server only. The SDK and CLI
were checked against the real API with `aiplex dev` and `tests/e2e/iam_test.go`; they were not run against
a deployment backed by Firestore.

## What each caller can do

| Caller | Public and internal routes | Authenticated routes | Operator routes | Admin routes |
| --- | --- | --- | --- | --- |
| Anonymous | Public: yes. Internal: only with the route's secret. | No, `401 UNAUTHENTICATED` | No, `401` | No, `401` |
| No role, viewer or agent | Yes | Yes, scoped to the caller or to a grant | No, `403 ROLE_REQUIRED` | No, `403 ROLE_REQUIRED` |
| Budget adjuster | Yes | Yes | Read named definitions and adjustments only | Manage named adjustments and top-ups only |
| Deployer | Yes | Yes | Yes, in the caller's tenant, plus handler grants | No, `403 ROLE_REQUIRED` |
| Admin | Yes | Yes | Yes | Yes |
| Admin bound to another tenant | Yes | Yes, in its own tenant | Yes in its own tenant. Deployment-wide routes are refused with `403 DEPLOYMENT_SCOPE_REQUIRED`. | Same as the row above |

A caller with no role can invoke a model or tool only where a handler grant allows it. Being
authenticated is not enough.

Other codes a caller can see:

| Code | Source |
| --- | --- |
| `403 TENANT_REQUIRED` | No tenant can be resolved, or the identity holds more than one tenant grant on a tenant route. See [tenant rules](#tenant-rules). |
| `403 TENANT_AMBIGUOUS` | A runs route, for an identity whose scopes or domain mapping name more than one tenant. |
| `403 RUNS_SCOPE_REQUIRED` | A runs route without its `aiplex:runs:*` grant. |
| `403 FORBIDDEN`, `ADMIN_REQUIRED`, `RESOURCE_FORBIDDEN` | Handler-level checks, after the route class passed. |
| `404 NOT_FOUND` | A record that exists but is not visible to the caller. The response does not say which. |

## Tenant rules

Tenant-scoped routes share the startup-pinned `auth.TenantPolicy`:

1. Exactly one `aiplex:tenant:<id>` scope in the verified access. That tenant is used.
2. More than one `aiplex:tenant:<id>` scope. The request is refused with `403 TENANT_REQUIRED`.
3. No tenant scope. An operator mapping in `AIPLEX_DOMAIN_TENANT_MAP` selects the
   verified workforce domain's tenant. Workload `hd` claims cannot use this path;
   a conflicting mapping is refused.
4. No explicit or mapped tenant. The value of `AIPLEX_TENANT_ID` is used for a
   verified identity, or `development` in explicit local development mode.
5. Otherwise the request is refused with `403 TENANT_REQUIRED`.

Deployment-wide routes require the same selected tenant to equal the deployment's
home, in addition to the route's role/scope checks. An unbound verified deployment
administrator remains possible when the deployment has no home. The home tenant is
`AIPLEX_TENANT_ID`, or `development` in development mode when that variable is empty. Any other caller
gets `403 DEPLOYMENT_SCOPE_REQUIRED`.

The runs API resolves the tenant from the verified identity only (`TenantFromContext` in
`internal/api/middleware.go`, `runsTenant` in `internal/api/runs_access.go`). The same decision is made
on every runs route: `/api/v1/runs`, `/api/v1/runs/_health`, every `/api/v1/runs/{run_id}` read and
action, and the per-run mode of `GET /events/stream?run_id=`.

- The tenant comes from the same explicit grant, verified workforce-domain map,
  then home precedence used by connected execution. Repeats of the same tenant
  count as one. A home fallback is a tenant binding, not an all-tenants view.
- **Two tenants are always refused.** Scopes that name more than one distinct tenant, or a domain that
  the map sends to more than one tenant, get `403 TENANT_AMBIGUOUS`, whatever the configuration and
  even with the cross-tenant grant. Neither tenant is chosen. (An identity with
  two tenant scopes or a foreign/ambiguous domain mapping is usually stopped one step earlier by
  the route policy with `403 DEPLOYMENT_SCOPE_REQUIRED`, because
  the runs routes are deployment-wide; either way it sees no run.)
- `aiplex:runs:read:cross_tenant` sees the runs of every tenant.
- **A caller with no tenant is refused by default.** A verified caller with neither a tenant nor the
  cross-tenant grant gets `403 TENANT_REQUIRED`. No setting is needed for this.
- **The one opt-out** is `AIPLEX_REQUIRE_TENANT=0`, exactly. It is for single-tenant deployments: a
  verified caller with no tenant then sees every run. The server logs a warning at startup when it is
  set. It never admits an unauthenticated request and never resolves two tenants. Any other value,
  including the former `1`, an empty value, `true` or `yes`, means a tenant is required.
- **Development mode** (`AIPLEX_DEV_MODE=true`, loopback only) serves the local developer every run,
  with or without a token, as before. Ambiguous identities are refused there too.
- A run outside the caller's tenant is answered as `404 NOT_FOUND`, as if it did not exist, and an
  operator action on it does nothing. The list is filtered to the caller's tenant; a `tenant_id`
  query for another tenant returns an empty list. `GET /api/v1/runs/_health` reports `has_runs` for
  the caller's tenant only. Its `last_ingest_at` and `tape_instances_count` describe every tenant's
  ingestion pipeline, so they are returned only to the all-tenants view (development mode, the
  cross-tenant grant, or the opt-out with no tenant) and omitted, as unknown, for a confined caller.
- No header, query parameter or body field can name or widen the tenant.

**Migration:** connected execution and runs previously used separate domain/home
fallbacks. They now agree. Run readers with a configured home are confined to
that home unless they have the cross-tenant read grant. Foreign domain mappings
cannot bypass deployment-wide route isolation. Tenantless deployments still
need an explicit/mapped tenant, the cross-tenant grant, or their deliberate legacy
opt-out. See [tenant authority](tenant-authority.md) for the full selection and
lifecycle contract.

Registered tenant suspension is enforced at managed execution admission and
dispatch, independent of quotas and required access-point mode. The strict
registration flag additionally requires a home directory entry. This gate does
not disable administrator recovery or revoke work already dispatched.

`internal/apiserver/runs_tenant_test.go` walks every mounted `/api/v1/runs` route of the production router;
a runs route it cannot classify fails the test.

## Grants

A grant is a scope in the verified access. For action grants checked by `scopeAllowed` in
`internal/api/connected.go`, a grant `X:*` matches any scope that starts with `X:`.
Budget adjustment grants require exact names and a pinned role binding.

| Grant | Used for |
| --- | --- |
| `aiplex:budget:adjust:<tenant>:<budget>` | Read the named definition and manage its adjustments as a [budget adjuster](#budget-adjusters). |
| `aiplex:quota:read` | Quota reads, including other callers' attempts. See [quota attempt reads](#quota-attempt-reads). |
| `aiplex:quota:*` | Other quota operations. The list is in [QuotaPlex administration](quotaplex-administration.md). |
| `aiplex:runs:read` | Listing and reading runs, and the runs event stream. |
| `aiplex:runs:read:cross_tenant` | Seeing runs of every tenant. |
| `aiplex:runs:redrive`, `reconcile`, `cancel`, `signal`, `compensate`, `compact` | The matching run action. Each action is idempotent per caller, run and action, keyed by `Idempotency-Key` (or a hash of the body when absent). A repeat that arrives while the first is still running waits and gets the same response; a repeat within 5 minutes of a 2xx answer gets that answer replayed (`X-Idempotent-Replay: true`). Non-2xx answers are not kept. The action runs to completion even if its client disconnects. The cache is held in memory per API instance and capped at 10,000 answers; when full, the oldest is dropped early. |
| Handler action grants (for example on the invocation routes) | Checked by each handler before a provider or tool credential is used. |

Quota grants are checked again at the point of the operation, not only on the access that arrived with
the request.

### Quota attempt reads

`GET /api/v1/quota/attempts/{id}` returns one admission attempt when:

- the caller made the attempt, as the principal or as the delegated actor (`act`), or
- the caller holds `aiplex:quota:read`.

Otherwise the response is `404 NOT_FOUND`. A role alone does not grant the read. The route also answers
`403 TENANT_REQUIRED` without a verified tenant, `401 IDENTITY_REQUIRED` without a verified identity, and
`503 QUOTA_ATTEMPT_UNAVAILABLE` on a store failure.

### Filtered access-point view

Operators (admins and deployers) read the full access point resource. Any other verified caller gets:

- `GET /api/v1/access-points`: only the access points that admit the caller, each as a view with `id`,
  `display_name` and `endpoints`. The view has no subject lists and no model or tool lists.
- `GET /api/v1/access-points/{id}`: the same view for one access point. An access point that does not
  admit the caller answers `404`, the same as a missing one.

Admission is decided by the access point's `caller_kinds` and `subjects`. The code is in
`accessPointReads`, `accessPointCallerView` and `AccessPoint.admits` (`internal/api/access_point_view.go`,
`internal/api/access_point_caller.go`).

## Rate limits

| Limit | Value | Key | Response |
| --- | --- | --- | --- |
| Per caller, gateway routes | `AIPLEX_CALLER_RATE_LIMIT_RPM`, default 200 requests per minute. 1200 in development mode. | The verified principal. Anonymous requests use the client address (see the rule below), without a port. An IPv6 address counts as its /64 network. | `429 RATE_LIMITED` with `Retry-After`, the seconds until the caller's one-minute window ends. |
| Per caller, all other routes | `AIPLEX_ADMIN_RATE_LIMIT_RPM`, default 600 requests per minute, or the gateway limit if that is higher | The same key, counted separately. [Per-caller rate limits](high-availability.md#per-caller-rate-limits) lists the routes of each class and those without a limit. | The same. |
| Token verification dry runs | 20 requests per minute (`VerifyDryRunsPerMinute`) | The same key, counted separately. Applied to `POST /api/v1/agents/identities/verify` and `POST /api/v1/identity/user-providers/verify`. | The same. |
| Tape ingest and projection rebuild (`/internal/…`) | `TAPE_INGEST_RPS` events per second, default 1000. Burst `TAPE_INGEST_BURST`, default 1000. | The client address (see the rule below). | `429 RATE_LIMITED` with `Retry-After: 1`. |
| Authorization checks of Envoy (`/internal/envoy/authorize`) | `ENVOY_AUTHZ_RPS` per second and replica, default 500. Burst `ENVOY_AUTHZ_BURST`, default 1000. | The client address (see the rule below). | The same. |

**Forwarded addresses.** Forwarded-address headers (`X-Forwarded-For`, `Forwarded` and `X-Real-IP`) are ignored
unless `TRUSTED_PROXY_HOPS` is set to a number of reverse proxies greater than zero (the default is `0`). Then the
client address is the entry that many positions from the right of `X-Forwarded-For`, because each proxy appends the
address it received the request from. Entries further left were written by the client and are ignored, whatever they
hold. If there is no address at that position, the peer address counts. See
[server environment variables](helm-identity-config.md#server-environment-variables).

The number of requests one caller may run at the same time is limited too. See
[load shedding](high-availability.md#load-shedding).

## Request bodies

**Size.** Request bodies are capped at 1 MiB. Invocation routes are capped at 8 MiB. Those are the access point
routes, the MCP connection invoke and authorization routes, the A2A invoke route, the LLM native and
gateway routes, and `POST /api/v1/iam/native/bindings/{id}/read`.

**Time.** A client may keep the server waiting for its body for `AIPLEX_READ_HEADER_TIMEOUT` (default 10 seconds,
the same setting as for the request headers). Every 16 KiB received give it one second back, up to that
limit again. So a client that stops sending is given up after at most ten seconds, and an upload that keeps
16 KiB per second (128 kbit/s) may take as long as it needs: almost nine minutes for 8 MiB. Only waiting for the
body counts. The time the server works on the request and a long or streamed response do not.

A request whose body does not arrive in time is not executed and can be sent again. It gets
`408 REQUEST_BODY_TIMEOUT`, in the caller's own protocol on access point model routes. Answers of the control
plane, MCP and Gemini also say `"retryable": true`. The OpenAI and Anthropic formats have no such field. On
HTTP/1.1 the connection is closed; on HTTP/2 only the stream ends. A proxy in front can allow less: the chart's gateway allows 60 seconds
for a whole request (`requestReceivedTimeout`).

## Audit log

A request that asks a control-plane route to change something leaves one event in the audit log of its tenant,
also when it is refused or fails. The event names the principal and the actor, the action, the resource, the
status, the duration, and the request and trace IDs. It holds no body and no secret. Operators and administrators
read the log with `aiplex audit` or `GET /api/v1/audit`.

These requests leave no event:

- calls of models, tools and agents through `/ap/...`, `/otlp/...` and `/api/v1/egress/...`; the usage ledger has them,
- requests refused by a [rate limit](#rate-limits) or by [load shedding](high-availability.md#load-shedding); metrics count them and the server log names the caller,
- requests to a path that has no route, and callbacks that do not know their secret.

**When an event is stored.** A caller whose change succeeded gets the answer when the event is stored. If the
store does not take it within ten seconds, the caller gets the answer anyway and the event is stored later. The
events of requests that were refused or failed, and those of calls through `/api/v1` such as
`POST /api/v1/mcp/connections/{id}/invoke`, are stored in the background. A flood of refused requests therefore
takes one database connection of a replica at most, and does not hold up the changes of others. While the store
is away, a replica keeps up to 10,000 events and tries again.

**What can be lost.** Events that still wait in the background are lost when a replica is killed, when more than
comes at most once a minute, without their number. `aiplex_audit_events_lost_total` counts the loss by reason,
and the alert `AIPlexAuditEventsLost` fires. A Prometheus server that scrapes the replicas does not see the last
count of a replica that shuts down, so alert on the log line too. Every event is also a line in the server log
10,000 of them wait, or when a replica that shuts down cannot store them
[in time](production-qualification.md#graceful-shutdown-and-drain). The database can also reject an event.
Except for a killed replica, the log line `audit events lost` gives the reason and the number.
`aiplex_audit_events_lost_total` counts the loss by reason, and the alert `AIPlexAuditEventsLost` fires. A
Prometheus server that scrapes the replicas does not see the last count of a replica that shuts down, so alert
on the log line too. Every event is also a line in the server log (`audit event`, at level `info`), so collect
that log if you must keep refusals through a crash.

## Browser access and response headers

**CORS.** Allowed origins come only from `CONSOLE_ORIGINS`. See
[server environment variables](helm-identity-config.md#server-environment-variables).

- An explicitly listed origin takes precedence over a wildcard. A wildcard match returns
  the literal `*` in `Access-Control-Allow-Origin`.
- Cross-origin callers can supply a bearer token in `Authorization`. The API omits
  `Access-Control-Allow-Credentials`, so browsers cannot use credentials mode `include`.
- With no `CONSOLE_ORIGINS` and development mode off, no cross-origin read is allowed. With development mode on, `CONSOLE_ORIGINS` unset allows loopback HTTP origins (`http://localhost:*`, `http://127.0.0.1:*`, `http://[::1]:*`) and never defaults to `*`.
- Allowed methods: `GET, POST, PUT, PATCH, DELETE, OPTIONS`.
- Allowed request headers: `Authorization, Content-Type, X-Request-Id, Idempotency-Key,
  X-Aiplex-Funding-Account, X-Aiplex-Operation-Id, MCP-Protocol-Version`.
- Explicitly listed origins can also send `If-Match` for revision-checked edits
  and `X-Client-Request-Id`, `Traceparent` and `Tracestate` to correlate calls.
- Browsers can read `X-Request-Id`, `X-Aiplex-Request-Id`, `X-Aiplex-Error-Code`,
  `X-Aiplex-Attempt-ID`, `Retry-After` and `ETag` on allowed origins. For an
  access-point response, use `X-Aiplex-Request-Id` to find its ledger record
  and `X-Aiplex-Error-Code` to identify an AIPlex refusal.
- Preflight `Access-Control-Max-Age` is 86400 seconds.
- `OPTIONS` requests get `204 No Content` before authorization runs (except in development mode when the `Host` or `Origin` fails the dev-mode check, which returns `403`).

**Request IDs.** A client's `X-Request-Id` is kept only when it matches `^[A-Za-z0-9._:-]{1,128}$`.
Otherwise the server generates `req-<token>-<n>` (a random 16-hex token read when the process starts,
so ids differ across restarts and replicas); a caller's id of that form is ignored. The ID is echoed in the `X-Request-Id` response header and in
error bodies as `request_id`.

**Caching.** Every response on a route that is not `public` or `internal` carries `Cache-Control: no-store`,
including refusals. The access point's RFC 9728 metadata answers `Cache-Control: public, max-age=300`.
Some access point and MCP authorization responses set `no-store` themselves.

## Known limits

- **Rate limits are per replica by default.** Each replica counts in memory, so a caller can send up to
  the limit to every replica. With `AIPLEX_RATE_LIMIT_BACKEND=store` the replicas count verified callers
  together in the SQL store. The limit for dry runs and the ingest limit always stay per replica. See
  [per-caller rate limits](high-availability.md#per-caller-rate-limits).
- **Internal callbacks share the public listener.** `POST /auth/token-hook` is guarded by the bearer token
  in `AUTH_HOOK_TOKEN`. `POST /internal/tape/events` and `POST /internal/projections/rebuild/{run_id}` are
  guarded by `TAPE_INGEST_TOKEN`. When the variable is empty, the route answers `503 AUTH_DISABLED` and does
  not run. These guards sit outside the route policy.
- **The ingest rate limit trusts `X-Forwarded-For` only when told to.** It uses the client address from the rule
  under [rate limits](#rate-limits). With `TRUSTED_PROXY_HOPS` left at `0`, the header is ignored and the peer
  address is used. Set it to the number of proxies in front of the API, and only then. A caller that can reach the
  API without those proxies can send any value in the header.
- **Development mode.** `AIPLEX_DEV_MODE=true` admits requests with no verified identity to routes that
  need one. It raises the per-caller limits to 1200 per minute and allows HTTP loopback origins (`http://localhost:*`,
  `http://127.0.0.1:*`, `http://[::1]:*`) plus explicitly configured `CONSOLE_ORIGINS` (no wildcard `*` default).
  The server refuses a non-loopback `HOST` in this mode. Do not expose a development API.
  As additional guards, in development mode an anonymous request (one with no verified identity) is refused
  if it carries `X-Forwarded-For`, `Forwarded` or `X-Real-IP` (`403 PROXIED_DEVELOPMENT_REQUEST`), a non-loopback
  `Host` (`403 DEV_HOST_REFUSED`), or a disallowed browser `Origin` (`403 DEV_ORIGIN_REFUSED`). A request with a
  verified bearer token is not refused for these headers.
- **The route class is not the whole check.** A route classed `authenticated` depends on its handler for
  scoping and grants. The route table shows the class; it does not prove each handler is correct.
- **Two tenant grants are not resolved.** On tenant routes an identity with two `aiplex:tenant:<id>` scopes
  is refused with `403 TENANT_REQUIRED`; on the runs API it is refused with `403 TENANT_AMBIGUOUS` (or
  earlier by the route policy). There is no way to choose between two grants: do not grant two tenant
  scopes to one identity.
- **Runs routes are deployment-wide in the route policy.** A caller bound to a tenant other than the
  home tenant (`AIPLEX_TENANT_ID`) through an explicit grant or verified workforce-domain mapping is
  refused with `403 DEPLOYMENT_SCOPE_REQUIRED` before the runs tenant filter applies. The tenant
  filter itself is tested against the production router, not against a live identity provider.
