# Compatibility and upgrades

AIPlex 1.0 establishes a compatibility policy for teams that upgrade servers and clients separately. Start with the [control-plane contract](control-plane-contract.md). The v1.0 baseline covers 183 operations on 142 paths and 218 named schemas. The [OpenAPI document](https://github.com/vamsiramakrishnan/aiplex/blob/v1.0.0/schemas/control-plane/openapi.json) identifies each covered method and operation.

## What stays compatible from 1.x to 2.x

| Surface | Commitment | How to integrate |
| --- | --- | --- |
| Published control-plane operations | Preserve paths, methods, operation IDs, required inputs, response fields, revision preconditions and documented wire types. Optional fields, new endpoints and new response metadata can appear. | Decode by field name. Ignore unknown response fields. Send the expected revision on conditional writes and re-read on conflict. |
| Authentication and policy | Require a verified caller on protected routes and preserve tenant isolation. Permissions, quota and provider availability are evaluated at request time. | Treat a denial as a decision. A successful simulation, list or prior call cannot authorise a later call. |
| Access points | Preserve the documented team URLs and protocol names. Preserve per-call enforcement on managed routes. | Use `aiplex connect` or the [Anvil setup check](anvil-mcp.md). Keep provider credentials on the server. |
| CLI automation | Preserve the documented command paths and flags for identity, connection setup, access-point simulation, budgets and usage. | Use `-o json` for data. Avoid parsing terminal text, logs or Console markup. |

A patch may correct behaviour that allowed an unauthorised request, accepted invalid input or reported the wrong amount. Review security and upgrade notes even when the wire shape stays the same. Incompatible changes to covered interfaces require a new major version or a parallel interface that leaves v1 available. Deprecations belong in the changelog with a replacement and a migration example.

The compatibility boundary excludes internal Go packages, database tables, generated source layout, experimental flags, management routes absent from the published contract and provider-specific behaviour. Follow each SDK's package version for source compatibility. Anvil remains independently versioned. In 1.0 the importer targets one bundle per endpoint and selected read operations.

## Upgrade from 2.5.1

This section also applies when you upgrade from 2.3.3 or any later version. From
2.3.3 or 2.4.0, also read the section of your version. The change needs no database
migration, and replicas with and without it can run side by side.

- **Circuit breaker of models with one backend:** when its probes keep failing, a
  model is now tried again after at most `1m` instead of `5m`. Set
  `AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN` to `5m` to keep the previous limit. A
  deployment that sets only `AIPLEX_UPSTREAM_BREAKER_COOLDOWN`, to more than `1m`,
  keeps that cooldown, but it no longer doubles.
- **Alert:** if you use `deploy/observability/prometheus-rules.yaml`, load it again.
  With the shorter limit, the previous `AIPlexCircuitBreakerOpen` misses outages in
  which no single opening lasts two minutes.

## Upgrade from 2.4.0

Upgrade every replica that handles hook policy writes before allowing older
clients to edit policies. A 2.4.0 server can turn a shadow policy into an
enforcing policy when a writer omits the mode. On 2.4.1 a replacement must
explicitly keep `mode: shadow` or select `mode: enforce`. Check the revisions of
policies edited before the upgrade. The server cannot infer their prior intent.

For clients that reject new response fields, see [shadow compatibility](request-hooks.md#shadow-compatibility-and-rollback).
The response view requires 2.4.1 on the replica serving the read. Use the
[corrected usage cost schema](control-plane-contract.md#reading-usage-costs)
to validate unknown amounts. No database migration is needed from 2.4.0.

## Upgrade from 2.3.3

Replicas of 2.3.3 and of this release can use one database at the same time, so a rolling
upgrade needs no downtime, and you can go back. Schema version 9 adds one table,
`aiplex_breaker_states`, which 2.3.3 leaves alone ([persistence contracts](persistence-contracts.md)).
From 2.3.0, 2.3.1 or 2.3.2, also read [Upgrade from 2.3.0](#upgrade-from-230).

**Before the upgrade**

1. A tool connection whose `schema_pin` is in `enforce` mode now
   [quarantines a tool whose schema drifted](tool-connection-auth.md#schema-drift-quarantine): its
   calls get `TOOL_SCHEMA_QUARANTINED` until an administrator accepts the new schema. Before, the
   listing failed with `502 TOOL_SCHEMA_DRIFT` but calls of the tool still ran. Decide who
   accepts quarantined tools (`aiplex mcp connections accept-schema`, admin role) before you upgrade.

**While both versions run**

- Do not save a hook policy with any `mode` field (even `enforce`), `streaming: incremental` or `hold_back_bytes`.
  2.3.3 refuses a hook policy with a value or field it does not know, and then every call of
  that tenant that the policy covers.
- `AIPLEX_BREAKER_BACKEND=store` [shares circuit breakers](reliability-and-routing.md#shared-circuit-breakers)
  only among replicas of this release. 2.3.3 keeps its breakers to itself.
- Replicas of 2.3.3 do not read schema quarantines. They run calls of a quarantined tool.
- Replicas of 2.3.3 refuse `message/send` and `message/stream` on the A2A gateway, and do not
  answer MCP sampling requests during a tool call.

An inspection preview can include `shadow_hooks`. Past usage records and request
explanations can still contain `shadow: true` after you remove the policy.

**Rollback.** Stop policy edits. Use the newer server to remove entire shadow
policies first. Removing their mode alone would enforce them. For retained
enforcing policies omit `mode`, revert incremental streaming and remove
`hold_back_bytes`. Check the resulting previews before restoring 2.3.3 traffic.

Keep a backup and suspend cost backfills on 2.3.3 for shadow-era rows. Old
readers drop the shadow marker and can still show the underlying rule. A
backfill that rewrites the whole record through the old type can erase that
marker. The [rollback test](shadow-cross-version-acceptance.md) covers reading
the original records and adding new ones. Quarantines, A2A context owners and
client verifications stay stored and are unused by 2.3.3.

## Upgrade from 2.3.0

Replicas of 2.3.0 and of this release can use one database at the same time, so a rolling
upgrade needs no downtime, and you can go back. There is no schema migration.
This section also applies when you upgrade from 2.3.1 or 2.3.2.

**Before the upgrade**

1. With a Go memory limit (`GOMEMLIMIT`), which `values-prod.yaml` and `values-ha.yaml` set, a
   replica now limits the [request bodies that are open together](high-availability.md#load-shedding)
   to an eighth of it. Callers get `503 SERVER_OVERLOADED` or `429 RATE_LIMITED` above that and
   have to try again. If yours send long prompts together, give the pods more memory or set
   `AIPLEX_MAX_IN_FLIGHT_BODY_BYTES`.
2. With `values-ha.yaml` each API pod asks for 4 GiB instead of 1 GiB. Check that your nodes
   have room for `maxReplicas` pods, or set `api.resources` and `api.goMemLimit` yourself.
3. `values-ha.yaml` now ends
   [calls without a usage report](quotaplex-integration.md#calls-without-a-final-usage-report) by
   age. If you reconcile them by hand, set `AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER` and
   `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER` to `"0"` in `api.env`. An upgrade from 2.2.0 needs
   that too, until its last pod has stopped.
4. An access-point model with one backend now has a
   [circuit breaker](reliability-and-routing.md#models-with-one-backend). During an outage of its
   provider, its callers get `503 NO_BACKEND_AVAILABLE` with `Retry-After` from AIPlex after five
   failed calls in a row on a replica, instead of the provider's error for every call. To keep the
   previous behaviour, set `AIPLEX_UPSTREAM_BREAKER_FAILURES` to `"0"`.

**While both versions run**, do not change the quota policy. A
[handover](quotaplex-integration.md#roll-out-a-changed-policy) needs this release on both sides, so
replicas of 2.3.0 refuse every metered call as soon as a new policy is active.

**Rollback.** 2.3.0 works with the records of this release, with one exception: it does not know
`consumption` and `billing_labels` of a model surface. Take them out before you go back to it.

## Upgrade from 2.2.0

Replicas of 2.2.0 and of this release can use one database at the same time, so a rolling
upgrade needs no downtime, and you can go back. These lists name what an operator has to do,
in the order of the work. The sections after them give the reasons, and what changes for
callers.

**Before the upgrade**

1. Check that PostgreSQL is version [13 or newer](#database).
2. Let every proxy in front of the API wait [300 seconds](#upstream-calls) for the first byte,
   and render the configuration of
   [EnvoyLite](integrations-iap-wif-envoylite-mdm.md#3-envoylite-zero-kubernetes--sidecar-edge-proxy)
   again.
3. Change the Helm values that [the chart now refuses](#helm-chart), and look for variables that
   [the Deployment has twice](#variables-that-the-deployment-has-twice). They need two runs of
   `helm upgrade`.
4. With `AIPLEX_RATE_LIMIT_BACKEND=store`, compare the limits with the traffic of
   [all replicas together](#per-caller-rate-limits). On another database than PostgreSQL or
   SQLite set it to `memory`, or the API does not start.
5. If users sign in at a provider through AIPlex, set
   [`AIPLEX_OAUTH_SESSION_CACHE_TTL=30s`](#delegated-oauth-sessions) for the new version.
6. If you let calls without a usage report [end by age](#quota), leave the two settings for
   that out of the new version until step 1 below.
7. Read the texts of [budgets that have children](#budget-texts). Callers of the children see
   them now.
8. If you send all traffic with one service identity, check that
   [three quarters of the slots](#load-shedding-and-request-bodies) of a replica are enough.
9. If callers run batches on a model that a token or cost budget selects, give the create a
   [`batch-usage` binding](#model-batches-and-stored-responses).

**While both versions run**, do not

- use the new [time limits](#upstream-calls) in the connections file: 2.2.0 does not start
  with them,
- lower the [allocation of a tenant](#quota) or apply a reconciliation,
- save longer [budget texts](#budget-texts),
- repeat an [`adjustments:bulk`](#moving-data-and-bulk-adjustments) request,
- repeat a [sign-out](#delegated-oauth-sessions) that answered `502`,
- change the `endpoint` of an [agent connection](#agents-their-tasks-and-trust),
- save a [model surface](#model-batches-and-stored-responses) whose callers keep files, batches
  or stored responses,
- fetch the [results of Anthropic batches](#model-batches-and-stored-responses) with
  `batches.results(id)` of an official SDK,
- create a [memory namespace](#memory) with the ID of a deleted one.

**When the last 2.2.0 replica has stopped**

1. If you want to charge the calls that 2.2.0 left open, [reconcile them](#quota). Then take
   back what you changed for steps 5 and 6.
2. If you had raised `network.timeout` for slow models, replace it with
   [`response_header_timeout`](#upstream-calls).
3. Load the [alert rules](../deploy/observability/prometheus-rules.yaml) of this release, and
   save the [webhooks](#alert-webhooks) again that 2.2.0 had switched off.
4. Let users repeat the [sign-outs](#delegated-oauth-sessions) that answered `502` in the
   meantime.
5. Tell callers to [upload input files again](#model-batches-and-stored-responses) that they
   have not used in a batch yet.
6. If callers fetched [results of Anthropic batches](#model-batches-and-stored-responses) with
   `batches.results(id)` of an official SDK, end the tokens that they used, and let them fetch
   the results of open batches again.

**Before a rollback**

1. Shorten the [budget texts](#budget-texts) that 2.2.0 cannot read. One of them stops all
   calls of its tenant.
2. Take the new [time limits](#upstream-calls) out of the connections file.
3. Repeat [sign-outs](#delegated-oauth-sessions) that answered `502` until they answer `204`.
4. Wait until the gauge `aiplex_oauth_sessions_not_stored` is 0 on every replica. A replica
   that stops earlier loses the sessions that it could not store.
5. Look for users whose [session moved](#delegated-oauth-sessions) to another secret. They
   cannot sign in on 2.2.0 until an administrator has deleted the old one.
6. If the Deployment had [variables twice](#variables-that-the-deployment-has-twice), do not
   use `helm rollback`. It can fail, or start 2.2.0 with the chart's values instead of yours.
7. If callers have started thousands of [A2A tasks](#agents-their-tasks-and-trust), delete the
   owners, which are the records of the kind `a2a-task-owner` in `module_resources`. 2.2.0
   reads all of them for each new task on its A2A route. Whoever then sends to an old task
   becomes its owner.

### Database

- PostgreSQL 13 or newer is required. On an older server the migration fails and the
  API does not start.
- The first replica that starts brings the schema from version 5 to version 8. 2.2.0
  works on version 8.
- On PostgreSQL, version 8 replaces two indexes of `module_resources` with one. Writes to
  that table wait while the new index is built; reads do not. Before the replica removes an
  old index, it waits for every open transaction that uses the table, such as a running
  backup. The other replicas keep serving meanwhile, and a replica that is stopped while it
  waits continues at its next start.

### Quota

**Calls end differently**

- A call without a final usage report that ends by age is now booked with an
  [estimate](quotaplex-integration.md#calls-without-a-final-usage-report). 2.2.0 booked
  only what the provider had reported, often nothing. If you use
  `AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER` or
  `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER`, expect budgets to show more usage, and the
  calls that 2.2.0 had not released yet to be released soon after the upgrade. Those calls
  have no estimate and are booked as 2.2.0 would have, often with 0. To charge them,
  reconcile them before you use the settings again.
- `AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER` applies to more calls than before: also
  to those of tools, agents and metered WebSocket sessions, and to callers that close the
  connection or stop reading.
- Calls of a replica that was killed become `unknown` about a minute later. Calls that
  2.2.0 left in the state `dispatching` become `unknown` 24 hours after their dispatch.
  An alert on `aiplex_quota_unknown_attempts` can therefore fire after the upgrade for
  calls that were already stuck.
- `503 QUOTA_BUSY` is new. It replaces `503 QUOTA_UNAVAILABLE` where calls waited too
  long for the same records. Both mean that the call was not sent.

**The first audit.** Open calls are now kept in a list. After the upgrade every replica
helps to read the recorded attempts once and adds what 2.2.0 left open. Until that is
done, `aiplex quota unknown` prints "at least" and the API sets `unaudited`. The metrics
`aiplex_quota_unknown_*` are absent for so long, and on a large installation the alert
`AIPlexQuotaUnknownMetricsAbsent` can fire. The log line `quota attempt audit is complete`
says when it is over.

**While both versions run**

- Do not lower the [allocation of a tenant](organization-allocation.md). A 2.2.0 replica
  lowers it without the lock that the new replicas rely on, and the tenant could spend
  more than the new allocation.
- Calls of 2.2.0 replicas are missing from the list of open calls until the next audit,
  at most 24 hours later.
- Usage that a 2.2.0 replica stores at the very moment in which a new replica releases
  the same call by age, or applies a reviewed reconciliation to it, is not noticed. The
  release or the reconciliation stands, and the stored usage stays in
  `aiplex_quota_settlement_backlog`. A release time longer than your longest call makes
  this very unlikely. To rule it out, leave `AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER`
  and `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER` unset and apply no reconciliation until
  the last 2.2.0 replica has stopped.
- A 2.2.0 replica that changes a budget erases its count of requests settled with an
  estimate (`estimated_requests`). The count is complete for windows that begin after the
  last 2.2.0 replica has stopped.

**Rollback.** 2.2.0 can read all records of the new version. It does not know
`estimated_requests` and erases the count from the budgets it changes.

### Upstream calls

**Time limits**

- Model, tool, agent and A2A calls wait up to 300 seconds for the response headers; 2.2.0
  gave up after 15. Every proxy in front of the API has to allow as long without a byte.
  The chart's GKE and Envoy objects allow an hour. EnvoyLite with a configuration that 2.2.0
  rendered ends calls below `/api/v1/llm/`, `/api/v1/mcp/` and `/api/v1/a2a/` after 60 seconds.
  Connecting is limited to 10 seconds, for the DNS answer and all addresses of a name together.
  Other calls keep 15 seconds in total.
- Leave the connections file as it is until every replica runs this release. 2.2.0 does not
  start with `connect_timeout`, `response_header_timeout`, `request_timeout` or a duration
  written as text. Before a rollback, remove these keys and write durations as nanoseconds.
- `network.timeout` sets each [limit](connected-plexes.md#time-limits-for-upstream-calls)
  that is not set itself, so an unchanged file keeps its meaning. If you raised it to let
  slow models answer, replace it with `response_header_timeout` after the rollout, because
  `timeout` also stretches connecting and token calls. The API no longer starts with a limit
  below 100 ms or above 24 hours. A number without a unit is in nanoseconds.
- A new key changes the configuration fingerprint of the governance providers in the file,
  as a change of `timeout` does. Read and plan again before you apply.
- A replica that stops waits `AIPLEX_DRAIN_TIMEOUT`, 25 seconds by default, for its calls.
  A call that is still waiting for its first byte then is cut off.

**Answers**

- A call that gets no complete answer now has the
  [same status and code](access-points.md#response-headers) with and without quota:
  `504 UPSTREAM_TIMEOUT`, `502 UPSTREAM_UNAVAILABLE`, `502 UPSTREAM_RESPONSE_INCOMPLETE`, or
  the provider's own answer. Under quota, 2.2.0 answered `503 EXECUTION_UNAVAILABLE`. An
  answer that arrived and could not be settled is `502 UPSTREAM_RESPONSE_UNACKNOWLEDGED` or
  has a `QUOTA_` code. Change automation that matches the old code.
- `504` is also new for tools, agents and A2A calls, which had a `502` for time limits. A
  stream of A2A over its limit has the code `UPSTREAM_TIMEOUT` instead of
  `A2A_STREAM_TIMEOUT`.
- An A2A answer that quota holds back has a `QUOTA_` code instead of
  `A2A_UPSTREAM_READ_ERROR`. A tool call that quota could not record after the tool had
  answered has a JSON body with `dispatch: responded` instead of plain text.
- An SDK that honors `X-Should-Retry` no longer repeats a call by itself when the first one
  may have run.
- A client can now see a transport error, such as `unexpected EOF` or an HTTP/2 reset, where
  a broken answer used to end like a complete one. Take it as an incomplete answer. Logs of
  a load balancer can show more resets for the same reason. Let a proxy in front of the API
  speak HTTP/1.1 or HTTP/2 to it: over HTTP/1.0 a break looks like a regular end.
- A client that closes its sending side before it has the answer gets a closed connection or
  an error. 2.2.0 always answered with an error. HTTP libraries keep that side open.
- A complete answer without usage, or whose usage lacks a figure that the quota meters,
  reaches the caller under quota. Its call stays unknown and keeps its hold, as before.

**Records and metrics**

- The usage ledger has the new class `usage_missing` for such an answer. The record has the
  status `unknown` although the caller has the whole answer. Failed calls under quota are
  recorded as `timeout`, `server_error` or `upstream_error` where 2.2.0 wrote `unavailable`,
  `stream_aborted` or a `quota_` class. A WebSocket session that the provider refused is
  `upstream_error` instead of `session_usage_lower_bound`. Tool and agent calls whose caller
  left are `client_disconnected`.
- A call whose caller left before an answer no longer looks like a `502`. In
  `http_server_request_duration_seconds` it has no status but the `error_type`
  `client_disconnected`, and in the audit log the status `499`. The rate of 5xx answers can
  fall for this reason.
- Circuit breakers see provider failures under quota and refused WebSocket sessions, so one
  can open that stayed closed with 2.2.0.
- `aiplex_quota_lease_finish_failed_total` covers model, tool, agent and skill calls, and no
  longer counts calls that were recorded as unknown. Review thresholds that use it.

**Start.** Before a replica opens its port, it
[prepares its first calls](high-availability.md#first-calls-of-a-new-replica). It sends one
`HEAD /` without a credential to every origin that an identity in the connections file may
use. If an identity service or an upstream does not answer, the replica starts up to five
seconds later than before, and its log names the token or connection that is not ready.

### Per-caller rate limits

- With `AIPLEX_RATE_LIMIT_BACKEND=store` the limit now holds for all replicas
  together. On PostgreSQL, 2.2.0 logged a warning for each request and every replica
  applied the limit on its own. Check `AIPLEX_CALLER_RATE_LIMIT_RPM` and
  `AIPLEX_ADMIN_RATE_LIMIT_RPM` against the traffic of the whole deployment before you
  upgrade. The default, `memory`, counts per replica as before.
- `store` needs PostgreSQL or SQLite. With another storage backend the API no longer
  starts; 2.2.0 logged a warning and counted per replica.
- `Retry-After` on `429 RATE_LIMITED` is the time until the caller's window ends, 1 to
  60 seconds, instead of always 60. `/auth/token-hook`, `/api/v1/egress/settle` and the
  public sign-in documents are no longer limited.
- If you set `TRUSTED_PROXY_HOPS`, the limits now use it as well: callers without a valid
  token are counted by the address that your proxies recorded. If you have not set it and
  a load balancer is in front of the API, they all share one limit, as before.
- While both versions run, 2.2.0 replicas count on their own.

### Delegated OAuth sessions

**Answers**

- `POST /api/v1/mcp/connections/{id}/invoke` answers `401 DELEGATED_OAUTH_REQUIRED`
  with the reason and the sign-in path when the user has to sign in at the provider.
  2.2.0 answered `503 CREDENTIAL_UNAVAILABLE`. A Console tab or a TypeScript client of
  2.2.0 takes every `401` for the end of its own session: reload the tab and upgrade the
  package together with the API.
- A session outside the configured
  [location or key](gcp-permissions.md#delegated-oauth-session-storage) gets
  `401 DELEGATED_OAUTH_REQUIRED` on every route instead of `503`, and signing in again
  repairs it. Do not delete the old secrets first. If the old location does not answer any
  more, [delete the old secret](gcp-permissions.md#delegated-oauth-session-storage) after
  the user has signed in again.
- A live session of a user who has to sign in closes with 1008 instead of 1013.
- The status and sign-out routes no longer answer `409
  OAUTH_SESSION_STORAGE_POLICY_MISMATCH`. The status has a `reason` when there is no
  session, and leaves out `expires_at`, which was the year 1. A session that has expired
  and has no refresh token now counts as none.
- `503 CREDENTIAL_UNAVAILABLE` for a delegated session has a `Retry-After`: 10 seconds, or
  for `token_refresh_failed` the time until the replica asks the provider again, at most a
  minute.
- `DELETE /api/v1/identity/oauth-profiles/{id}/session` answers
  `502 OAUTH_REVOKE_FAILED` until the provider has revoked the grant, and can wait up
  to 15 seconds for a refresh or a sign-in that is running. The message says whether the
  user is signed out already. [Repeat the request](identityplex.md#finish-a-sign-out)
  until it answers `204`.

**Settings.** The default of `AIPLEX_OAUTH_SESSION_CACHE_TTL` is `5m`; it was `30s`. A
sign-out or a new sign-in now applies to every replica at once, whatever the value. It
limits only how long a change made outside AIPlex can go unnoticed.

**First use.** Every session gets a [record](identityplex.md#session-record) when it is
first used after the upgrade. With a location or key configured this takes one metadata
request per session, once for all replicas. If more than 600 users arrive within a
minute, that can exceed the project's default quota for a moment. Each replica then
repeats up to 64 requests at a time for up to 8 seconds. The other calls get `503` with
`session_storage_rate_limited`. The session is kept, and the next call tries again.

**Restarts.** Do not restart a replica while its gauge `aiplex_oauth_sessions_not_stored` is
above 0. It holds refreshed sessions that are
[not stored yet](identityplex.md#one-refresh-at-a-time).

**While both versions run**

- Set `AIPLEX_OAUTH_SESSION_CACHE_TTL=30s` for the new version. A change made through
  one version reaches the other only when its cache expires.
- After a sign-out through a new replica, a sign-in through a 2.2.0 replica does not
  count on the new ones. After a sign-in that failed on a new replica, the same can happen
  to a sign-in or a sign-out through a 2.2.0 replica: the new ones go on with the session
  from before. The user repeats it after the rollout.
- With a provider that replaces the refresh token on every use, a 2.2.0 replica can
  still lose a session when it refreshes at the same time as another replica. Only the
  new ones take turns.
- After a sign-out that answered `502`, a 2.2.0 replica can go on with the session. If it
  has to end at once, revoke the grant at the provider.

**Sign-outs that answered `502`.** [Finish them](identityplex.md#finish-a-sign-out) when the
last 2.2.0 replica has stopped, and before a rollback. 2.2.0 does not know a grant that waits
for its revocation: its sign-out answers `204` and destroys the grant without telling the
provider. Only the user can repeat a sign-out. This command names the users, also those who
have repeated it since:

```bash
aiplex audit list --resource-kind oauth_profile --action delete --status-code 502
```

They run `aiplex identity revoke PROFILE` again, or an administrator revokes the grant at the
provider.

**Rollback.** 2.2.0 ignores the records and looks only at the first secret of a user. If a
session moved to another secret after a change of location or key, 2.2.0 finds the first one
in the wrong place and refuses the user's calls, sign-ins and sign-outs, as it did before the
upgrade. An administrator has to delete that secret, then the user can sign in again. The log
event `oauth_session_policy_mismatch` names it in `secret_id`, and the command under
[Changing the location or key](gcp-permissions.md#delegated-oauth-session-storage) lists all
of them.

**Return to this release.** A user who had signed out on this release and then signed in on
2.2.0 has to sign in once more. When a replica uses a moved session for the first time, it
looks at the first secret once. A newer session that 2.2.0 stored there replaces the moved
one, and a sign-out that 2.2.0 recorded there ends it, unless that was less than a minute
after the last stored change of the moved session. The provider is not asked to revoke the
grant that this replaces or ends. If the first secret had been deleted, a sign-out on 2.2.0
left no trace: repeat it. While a replica cannot read the first secret, calls get `503` with
`session_storage_unavailable`. If the location is gone,
[delete the secret](gcp-permissions.md#delegated-oauth-session-storage).

### Agents, their tasks and trust

**Trust**

- Errors in a row and refused callers no longer
  [quarantine](a2a-skills-audit.md#how-trust-is-earned-and-lost) an agent, an agent
  connection or a skill. A quarantine that 2.2.0 stored for them does not hold on this
  release. One that an operator or negative feedback caused still holds. If you relied on
  the automatic one for a failing agent, quarantine it yourself, a connection with
  `aiplex a2a connections quarantine <id>`.
- Only failures of the agent or skill itself count against its tier. Refusals by a policy,
  share, scope, approval or quota do not, so a tier can be higher than on 2.2.0. A caller
  whose calls all failed does not count for a tier, so it can also be lower.
- While both versions run, a 2.2.0 replica still locks an agent after five errors in a row
  or the refusal of five callers, and refuses its calls. After a rollback these locks hold
  again. If a 2.2.0 replica serves the command that clears the quarantine of all versions,
  earlier feedback can lock them again. Repeat the command then.

**Usage ledger**

- An agent call that AIPlex could not make has the class `invocation_failed` instead of
  `upstream_error`. A server error of an agent on the invoke routes is `upstream_error`,
  whatever its number; 2.2.0 wrote `unavailable`, `timeout`, `unsupported` or
  `server_error` for some of them.
- `model_invocation_failed`, `delegate_invocation_failed` and `child_invocation_failed` of
  a shared agent now mean that what it called failed. If that call was refused, the record
  has the class of the refusal, or `forbidden` for a `403` that is not from a quota or a
  hook. The record of the refused call can have a more exact class.

**Tasks**

- On the invoke routes, too, an A2A task
  [belongs to the caller who started it](a2a-skills-audit.md#open-a2a-protocol-gateway-well-knownagentjson-and-a2aagent),
  that is the principal together with the agent that acts for it. Everybody else gets
  `403 TASK_FORBIDDEN`. Users who worked on one task together have to call with one identity.
- A task that was started on an invoke route of 2.2.0, before or during the upgrade, has no
  owner. `get` and `cancel` answer `404 TASK_NOT_FOUND`, and whoever sends to it first
  becomes its owner and can read its history. Let such tasks end before the upgrade, or let
  the caller who started one send to it once right after it.
- An owner no longer expires after a day. Each task leaves one record of a few hundred bytes
  in the database for good.
- Two agents can each have a task with the same ID. AIPlex tells agents apart by the
  `endpoint` of their connection, so save an agent under one address only.
- An owner that 2.2.0 stored counts for every agent, because the record does not say which
  agent has the task. Others who use the ID at another agent get `403 TASK_FORBIDDEN` and
  need another ID. A 2.2.0 replica refuses all but the first owner of an ID.
- While both versions run, leave the `endpoint` of agent connections as it is. A 2.2.0
  replica does not store that a task went to the new address, so another caller could get
  it there.
- `410 TASK_EXPIRED` is gone. An owner that cannot be read is `503 TASK_STORE_UNAVAILABLE`
  on every route. 2.2.0 answered `400 INVALID_TASK` when the record was damaged.
- An A2A payload that is no JSON-RPC 2.0 request of the operation is
  `400 INVALID_INVOCATION` on the invoke route. 2.2.0 answered `502 INVOCATION_FAILED`.
- A member of `params` that is `id` in other letter case is refused with `400` on every
  route. 2.2.0 passed it on.

### Model batches and stored responses

**Models of a batch**

- A batch and an uploaded input file need the
  [rights to each of their models](model-batches.md#models-of-a-batch). What 2.2.0 accepted
  can now get `403 ACTION_DENIED` or `403 ACCESS_POLICY_DENIED`. A 2.2.0 replica still takes
  every model until the rollout is over, and again after a rollback.
- If a model needs an approval, the create of the batch asks for it, once for all of its
  models. The upload of an input file asks only for rules that look at the operation, or that
  select no model.
- An OpenAI input file that was uploaded before the upgrade, or through a 2.2.0 replica, has
  no known models. The batch create answers `400` with `the models of this input file are
  unknown`. Upload the file again.
- An input file is refused with `400` if a line is no JSON object whose `body` is an object
  with a `model`, also for `/v1/moderations` and `/v1/images/generations`, where the provider
  has a default. So is a file with a byte order mark, with member names that differ at most in
  letter case, with a line that is longer than a direct request may be (8 MiB, or
  `AIPLEX_MAX_MODEL_BODY_BYTES`), or with more than 100,000 requests.
- If the temporary file of an upload cannot be made, written or read back, every multipart
  upload gets `503 UPLOAD_UNAVAILABLE` instead of `403 FORBIDDEN` or `400`.
- A Vertex AI batch job needs `model` itself. With only `baseModel` or `agent` it gets `403`.
- A budget that selects a model now also counts OpenAI batches and Anthropic batches on
  several models when they run on it. Without a
  [`batch-usage` binding](model-batches.md#admission-at-create) a token budget refuses the
  create with `403 QUOTA_BUDGET_UNSUPPORTED_OPERATION`. For a cost budget the price of such a
  create is [unknown](budgets.md#cost-and-unknown-prices), unless the price book prices the
  request itself.
- A caller who lacks a grant on a model surface gets `403` with `missing grant(s):` and the
  scopes instead of `operation denied`. The code is still `ACTION_DENIED`.

**Owners**

- What a caller made on a model surface [stays theirs](model-surfaces.md#stateful-isolation)
  when the surface is saved again. What was made through 2.2.0 is found for the next 19 saves
  of its surface. So callers can use again what a save had taken from them, and an open batch
  settles when its owner fetches the results. From the 20th save on they are refused.
- An ID at the provider stays with its first owner on that surface. On 2.2.0 a save of the
  surface forgot the owners. If a server gives out the same IDs again, for example after a
  restart or because the surface moved to another server, save the surface under a new ID.
  Otherwise the first owner can read what a later caller makes under the same ID.
- While both versions run, each owner is stored for both, so callers can go on with a
  conversation on either. A 2.2.0 replica still refuses what was made before the last save
  of the surface: leave the model surfaces as they are until the rollout is over. The same
  holds after a rollback.

**Results of Anthropic batches**

- `results_url` in the answers to create, status, cancel and list is
  [the path of the results in AIPlex](model-batches.md#settlement) instead of the
  provider's address. The official SDKs for Python and TypeScript add it to their base URL.
  A client of your own that reads the field has to do the same, with its AIPlex token.
- A 2.2.0 replica still answers with the provider's address, during the rollout and after a
  rollback, and `batches.results(id)` of these two SDKs sends the caller's AIPlex token
  there. As long as one is left, fetch the results with a request to
  `/v1/messages/batches/{id}/results` under the client's base URL. Both versions serve it.
- The provider has received the AIPlex tokens of callers who used `batches.results(id)` on
  2.2.0. Revoke opaque tokens at their issuer. A JWT is valid until it expires: if yours
  live long, replace the signing key at the issuer. All callers need a new token then, and
  AIPlex refuses the old ones [within an hour](authorization.md#layers).
- Results from the provider's address settled nothing. `aiplex llm batches list --state open`
  shows the batches that still hold quota. Only the caller who created a batch can fetch its
  results, and `aiplex usage records --operation anthropic.message-batches-create` names
  these callers. If the provider no longer has the results, settle the attempt with a
  [reviewed reconciliation](quotaplex-administration.md#reviewed-terminal-reconciliation).
- A list of Anthropic batches that AIPlex cannot read is refused with
  `502 UPSTREAM_RESPONSE_INVALID`. It was passed on.

### Memory

**Deleted namespaces**

- The delete of a memory namespace removes the entries first and the namespace last. Others
  can write to the namespace until then, and what they write goes with it.
- The delete goes on for up to an hour when the client stops waiting, as the CLI does after 30
  seconds. It is done when `aiplex memory namespaces get` does not find the namespace. If it
  fails, or if its replica stops meanwhile, repeat it.
- 2.2.0 could leave entries behind, which the next owner of the ID could read. This release
  does not show them, and deletes them when somebody creates a namespace with the same ID. To
  remove them now, create one yourself and delete it.
- An entry of 2.2.0 does not say to which namespace it belongs. If it is older than the
  namespace, it counts as left behind and is not shown. Where the clocks of two replicas were
  apart, that can hit an entry that was written right after its namespace was created: write
  it again.
- A 2.2.0 replica still shows the next owner what is left. As long as one is running, and
  after a rollback, create no namespace with the ID of a deleted one.
- On Firestore, creating and deleting a namespace needs the index
  `module_resources_by_namespace_id` of `deploy/terraform/firestore.tf`, which 2.2.0 shipped.
  Without it the answer is `503 MEMPLEX_UNAVAILABLE`.

**Values**

- In a JSON value, masks change strings only. A card number that is sent as a JSON number, and
  an e-mail address in the name of a member, are stored as they are. A secret in a name, in a
  number or in a string with JSON escapes refuses the write with `403 HOOK_DENIED`.
- A value that 2.2.0 has turned into one string stays that way. Write it again.
- The rule `credit_card` finds fewer numbers, also in the traffic of models and tools: only
  those of [the forms in this table](request-hooks.md#redact). UATP cards, GPN cards that
  begin with 1946 and Maestro cards with 13 to 15 digits are not among them. Add a rule with a
  `pattern` for those that you need.

### Requests with text that cannot be stored

A path or query that does not decode to UTF-8 without NUL is refused with
`400 INVALID_REQUEST`. On PostgreSQL it was a 500 or 503.

### Load shedding and request bodies

- Routes that any signed-in caller may use have load-shedding slots of their own now
  (lane `self_service`), as many as the admin lane.
  `aiplex_http_requests_shed_total` has the new label `lane`, so an alert that matches
  on `reason` alone sees one series per lane.
- One caller can hold at most three quarters of the gateway slots of a replica (384 of
  512) and gets `429 RATE_LIMITED` with the reason `caller_share` above that. If you
  send all traffic with one service identity and need more, raise
  `AIPLEX_MAX_IN_FLIGHT` by a third.
- A request whose body stops arriving is answered `408 REQUEST_BODY_TIMEOUT` after ten
  seconds (`AIPLEX_READ_HEADER_TIMEOUT`). 2.2.0 waited without a limit.

See [load shedding](high-availability.md#load-shedding) and
[request bodies](authorization.md#request-bodies).

### Audit log

- Requests that a rate limit or load shedding refused, requests to paths without a route,
  and callbacks without their secret no longer leave an event. 2.2.0 stored each of them.
  If you watch the audit log for refused attempts, `403` and `401` answers of existing
  routes are still there; for floods, use `aiplex_http_requests_shed_total`, the status
  429 in `http_server_request_duration_seconds` and the log line `caller reached its rate
  limit`.
- The events of refused and failed requests reach the store a moment after the answer. A
  test or a script that looks for such an event right after the request has to wait for it.
- `aiplex_audit_mutations_total` counts stored events. Events that are lost are in the new
  metric `aiplex_audit_events_lost_total`; load the alert `AIPlexAuditEventsLost` with the
  other rules.

See [audit log](authorization.md#audit-log).

### Simulation, budget status and configuration

- `aiplex access-points simulate` now applies the checks of a live call: quota bindings,
  provider limits and the streaming form of the request as well. A check with
  `--expect eligible` can fail after the upgrade for an alias whose calls already fail.
  The report names the error code.
- `aiplex budgets status` and `GET /api/v1/budgets/{id}/status` leave out top spenders
  until you ask with `--top-spenders` or `include_top_spenders=true`. 2.2.0 summed them
  for every administrator, which timed out on budgets with many calls. An integration
  that reads `top_spenders` has to add the parameter.
- Two writers that create the same resource at once get one success and one revision
  conflict. On PostgreSQL the second could get a `500` before.

### Alert webhooks

- After the upgrade each [alert webhook](alerts.md) gets one alert for every quota condition
  that stands, even if a 2.2.0 replica has sent it before. 2.2.0 replicas that still run
  keep sending their own.
- 2.2.0 saved a webhook switched off when its file had no `enabled` field, and did not say
  so. Such a webhook stays off: find it with `aiplex alerts list` and save it again, with
  `enabled: true` in the file or with this release's `aiplex`. The command of 2.2.0 sends
  `false` for a missing field.
- `quota.unknown_exposure` comes once an hour. 2.2.0 sent it every 30 seconds from every
  replica.
- `budget.exhausted` also comes for denied egress evaluations, and different alerts within
  30 seconds no longer suppress each other. A busy tenant can get more alerts than before.
- Log lines that packages write through Go's `log/slog` now have the format of all other
  lines (`LOG_FORMAT`). A collector rule that parses their old plain text has to change.

### Moving data and bulk adjustments

- `aiplex db migrate` refuses a source that does not exist, is empty or has another schema
  version. Start this release on an older database once before you copy it.
- A copy from SQLite to PostgreSQL is refused if a row has
  [text that PostgreSQL cannot store](storage-and-databases.md#text-that-postgresql-cannot-store).
  2.2.0 wrote such text into the audit log when somebody requested a path with `%00`.
  The dry run names the rows. `--escape-text` copies them with each such byte written as
  `\x` and two hex digits. `aiplex audit verify` then answers `Valid: false` for an export
  from the copy, so keep the source database as the proof.
- `aiplex db migrate --dry-run` ends with the exit code that the copy would have: `5` if the
  target holds data and `--overwrite` is missing, `2` if text needs `--escape-text`. 2.2.0
  ended with `0`. A script that only reads the plan has to allow for that.
- A PostgreSQL URL with an unescaped `@` in the password is refused, by `aiplex db migrate`
  and at the start of the API. Write it as `%40`.
- `aiplex db migrate --scope config --overwrite` now also replaces the quota policies,
  quarantined bindings and organization allocations of the target. A target that already has
  another quota policy or host configuration active keeps its own, and the report says so.
- `aiplex db migrate` writes progress lines to stderr. A script that takes any output there
  for a failure has to look at the exit code instead. The command exits with `2` if it
  refuses the source or the target, with `4` if the source file does not exist, and with `5`
  if another process uses one of the databases or the target is not empty. 2.2.0 used `1`
  for every failure of a copy except a target that is not empty.
- `aiplex export` needs no more than the `admin` role once the API runs this release. A
  2.2.0 API still asks for the grant `aiplex:governance:read:bindings`.
- `aiplex export` now always fills `skipped_sections`. A script that treated a non-empty
  list as a failure should look for entries without a reason. Only `--skip-unavailable`
  writes those.
- Bundles that 2.2.0 or earlier wrote can hold the URLs of Slack and PagerDuty webhooks,
  and URLs with a key in the query string. Whoever reads such a URL can post to the
  receiver. Keep these bundles like secrets, and replace the webhook at the receiver if a
  bundle was shared or committed. This release leaves such webhooks out and
  [says how to copy them](storage-and-databases.md#webhooks-with-a-credential-in-the-url).
- `aiplex import --dry-run` fails if a reference is neither in the bundle nor in the
  tenant. A pipeline that imports a part of a tenant needs the resources that this part
  refers to in the target first.
- `GET /api/v1/identity/oauth-profiles` also returns profiles that the server refuses to use,
  such as one with a loopback endpoint that was saved in development mode. 2.2.0 left them
  out. An export now holds them, and an import into a server that refuses one fails for it
  and names it. Correct or delete such a profile before you export.
- `access_points` now comes before `client_registrations` in a bundle. If you keep bundles
  in Git, the first export with this release shows both sections as moved.
- `aiplex budgets bulk-adjust` exits with `1` if a row was not applied or, in a dry run, is
  not valid. 2.2.0 exited with `0`. A script with `set -e` that reads the failed rows from
  the output has to allow for that.
- A bulk request may name a scope only once. 2.2.0 credited a person who was in a file
  twice with both top-ups. If both are meant, give each row its own `entry_id`.
- Repeat an `adjustments:bulk` request only when every replica runs this release. A 2.2.0
  replica can refuse a request that a new one ran with `409 IDEMPOTENCY_CONFLICT`, and it
  never finishes an interrupted run. While this release finishes one, its record has the
  field `claimed_at`, which 2.2.0 cannot read: it answers `503 BUDGETS_UNAVAILABLE` for that
  key and applies nothing. This release also
  [finishes interrupted runs](budgets.md#bulk-adjustments-adjustmentsbulk) of 2.2.0.
  Nothing is granted twice.
- The API sets `created_at` of a budget override itself, to the time when its terms last
  changed, and ignores the one in the request. A run that is finished late keeps the
  overrides that are newer than itself. 2.2.0 stored the time that the client sent, and its
  Console sent the old time with a changed limit. If a run of overrides was interrupted
  before the upgrade, check the limits that somebody has changed since before you repeat its
  request.

### Budget texts

- `refusal_message` may have 512 characters and `display_name` 128, in any script. 2.2.0
  stops at 256 and 128 bytes. One saved budget with a longer text makes a 2.2.0 replica
  refuse every managed call of that tenant with `503 QUOTA_BUDGETS_UNAVAILABLE`. Save longer
  texts only when every replica runs this release.
- Before a rollback, shorten the texts of the budgets that this prints:

  ```bash
  aiplex budgets list -o json | jq -r '.[] | select(
    ((.spec.refusal_message // "") | utf8bytelength) > 256 or
    ((.spec.display_name // "") | utf8bytelength) > 128) | .id'
  ```

  The command reads one tenant, so run it for each. 2.2.0 cannot change such a budget, but it
  can delete it. If you have rolled back already, save each budget with
  `aiplex budgets get ID -o yaml`, shorten its texts and remove the line `revision`. Delete all
  of them first. Then create them again under the same IDs, parents before their children.
  Counts and top-ups are kept. Until the last one is back, calls are refused, or run without
  these limits.
- A caller refused by a parent budget now reads that budget's `refusal_message`, and gets no
  top-up link if it sets `self_service_topup: false`. In 2.2.0 both had no effect on a budget
  that is only used through its children. Read the texts on such budgets before you upgrade.
  The parent's ID, name and amounts stay withheld.
- A WebSocket session that is refused after its start closes with the message after the error
  code (`QUOTA_BUDGET_EXHAUSTED: ...`). 2.2.0 sent the code alone, or the message alone when an
  access policy refused the session or a message in it. A close frame has room for the first
  123 bytes. A client that compares the whole reason must compare the part before the colon.
  `aiplex voice` of 2.2.0 is such a client: it says that the connection ended unexpectedly
  until you upgrade the CLI.

### Helm chart

| Value | 2.2.0 | Now |
| --- | --- | --- |
| `api.concurrency.adminMaxQueued` | `32` | `64`, as in the API |
| `api.concurrency.adminMaxInFlight` | 1 or more | `0` is accepted too: nothing is reserved for operators |
| `api.podAnnotations` in `values-ha.yaml` | none | `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`. The cluster autoscaler no longer removes a node that runs an API pod. [Turn it off](high-availability.md#node-scale-down-and-eviction) if you prefer fewer nodes. |
| `api.podAnnotations`, the values | any type | strings: quote `"true"`, `"false"` and numbers |
| `api.drainTimeout` | any text; only whole seconds and minutes were checked against the grace period | whole seconds or minutes, such as `90s` or `2m`. Anything else is refused, and so is `AIPLEX_DRAIN_TIMEOUT` in `api.env`. |
| `AIPLEX_DB_MAX_OPEN_CONNS` and the other variables of `api.storage.pool` in `api.env` | accepted | refused: set `api.storage.pool`, which the chart checks |

`helm upgrade --reuse-values` keeps the values of the installed release, such as
`adminMaxQueued: 32`.

#### Variables that the Deployment has twice

The chart of 2.2.0 wrote a variable of `api.env` that the chart sets too twice into the
Deployment. Now it is there once. Kubernetes merges these entries by name, so the first
upgrade removes both, and only a second run of the same command brings the variable back.
A pod that starts in between runs with the API's own default. Without
`AIPLEX_REQUIRE_ACCESS_POINT`, for example, it accepts calls outside access points.

This command prints the names. With `values-prod.yaml` and `values-dev.yaml` `LOG_LEVEL` is
one of them:

```bash
kubectl -n aiplex-system get deployment aiplex-api -o json \
  | jq -r '[.spec.template.spec.containers[0].env[].name] | group_by(.)[] | select(length > 1) | .[0]'
```

If it prints any, hold the rollout until both runs are done:

1. Save the variables: `kubectl -n aiplex-system set env deployment/aiplex-api --list > env-2.2.0.txt`.
2. Stop replacing pods: `kubectl -n aiplex-system rollout pause deployment/aiplex-api`.
3. Run the same `helm upgrade` twice, without `--wait` and `--atomic`.
4. List the variables again and compare them with the saved ones. Then replace the pods:
   `kubectl -n aiplex-system rollout resume deployment/aiplex-api`.

Do not go back with `helm rollback`. The chart of 2.2.0 asks for both entries again, so it can
fail with `The order in patch list … doesn't match $setElementOrder list`, after the second run
too. If it works, Kubernetes keeps one entry, which can be the chart's value instead of yours.
`helm rollback --force` replaces the Deployment, and with autoscaling the API starts again with
one replica. Do this instead:

1. Take the names out of `api.env` in your values, `LOG_LEVEL` also out of your copy of
   `values-prod.yaml`. Keep `api.drainTimeout` and `api.storage.pool`, which 2.2.0 has too.
2. Pause the rollout as above, and run `helm upgrade` with the chart of 2.2.0 and these values.
   Run it twice if a `helm rollback` has failed before.
3. Set the variables again with
   `kubectl -n aiplex-system set env deployment/aiplex-api NAME=value`, compare them with the
   saved list, and resume the rollout.

For the next upgrade to this release put the names back into the values. It needs one run.

### Go packages

For programs that import packages of this repository:

| Package | Change |
| --- | --- |
| `pkg/modelapi` | `Options.ObserveStreamReadError` is removed. `Options.OnUpstreamFailure` reports every call without a complete answer, and `Options.AbortResponse` breaks the connection to the caller. Without `AbortResponse` the gateway panics with `http.ErrAbortHandler`, so a middleware that recovers has to pass this value on. A program that sends one call to several gateways sets `Options.SentBefore` when an earlier attempt may have reached a provider, so that the answer does not call a repeat safe. With `openai.v1.files-create` or `openai.v1.batches-create`, `Options.Ownership` must also implement `BatchFiles`, which keeps the models of an input file with its owner. `Metadata.NamedModels` returns every model of a request; `Metadata.Model` is empty for a batch on several. |
| `pkg/execution` | `TraceDispatch` replaces `ConnectionTrace`. |
| `pkg/accounting` | `Finish` of a complete answer without usage, or whose usage lacks a metered counter, returns an error that also matches `execution.ErrUsageUnresolved`. The attempt is recorded as unknown then, and the answer may be delivered. |
| `pkg/alerts` | `Dispatcher.Close` sends what is queued instead of dropping it, and waits until that has ended. `Dispatcher.Shutdown` takes a context that limits the wait. |
| `pkg/identityplex` | `OAuthBroker.Close` waits for running refreshes and stores what the store has not taken yet. `OAuthBroker.Shutdown` takes a context that limits the wait. `SharedSessionStore` replaces `VersionedSessionSecretStore` and `ErrSessionRefreshUnavailable`. A store that has only the old methods is used as a plain `SessionSecretStore`: it is read for every call, stores every refresh, and its replicas do not take turns with a refresh token. While a grant waits for its revocation, it holds the value `signed-out:` followed by the sealed session. |
| `pkg/telemetry` | `Instruments.RecordHTTPShed` takes the lane before the reason. |
| `pkg/trust` | `Policy` has no `QuarantineConsecutiveErrors` and no `QuarantinePolicyDenials`: errors and refusals quarantine nothing. `QuarantineRecord.Holds` tells whether a stored record locks its version. `Service.ClearQuarantine` with an empty digest needs the digests of all versions as further parameters and stores the decision for each of them. Without them it returns `ErrInvalid`. It returns `ErrQuarantineChanged`, with the new reason, if another decision about the quarantine was stored meanwhile. |
| `pkg/a2aprotocol` | `ResourceTaskStore` keeps the owner of a task for good. An owner belongs to a task ID at one agent, which is the same `ConnectionID` or the same `Endpoint`, a new field of `TaskOwner`. `VerifyOwner` takes a `TaskOwner` and returns only an error. `MemoryTaskStore`, `TaskOwnershipStore`, `CleanupExpired`, `WithTaskTTL`, `WithMaxTasks`, `DefaultTaskTTL`, `DefaultMaxTasks`, `ErrTaskExpired` and `ErrTaskStoreFull` are removed. A `ResourceTaskStore` over `resources.NewMemoryStore()` replaces the store in memory. |
| `pkg/cloudagents` | An A2A agent serves any caller who knows the ID of a task. `Action` tells an `Authorizer` that ID as `TaskID`, and with `Dispatch` that the call goes to the agent next. |
| `pkg/accesspolicy` | `BatchFileUpload` names the operation `openai.v1.files-create`. An approval rule that selects models and does not look at the operation lets it pass, because the batch that is made of the file asks. |
| `pkg/budgets` | `Facts.Models` holds the models of a batch on several; `Facts.Model` is empty then. |
| `pkg/memplex` | A `HookFunc` gets the text of an entry and each string of its JSON value, decoded, and its answer replaces that string. It used to get the JSON text of the whole value. The names of members and the numbers come in one more call, a line each, which can only refuse them. |
| `pkg/hooks` | `NewRedactor` compiles the rules of a `RedactConfig` once for many texts. |
| `sdk/aiplex` | `AlertEventCatalog` is now an alias of `alerts.Catalog`. |

## Upgrade from 2.1.0

**Do not use `self_service_topup` or `refusal_message` on a budget until every
API replica runs 2.2.0 or later.** 2.1.0 does not know these two fields. While
one saved budget has one of them, a 2.1.0 replica refuses every call of that
tenant with `503 QUOTA_BUDGETS_UNAVAILABLE`, during a rolling upgrade and after
a rollback. Its log line `budgets unavailable` names the budget and the field.

Remove both fields in every tenant before you roll back to 2.1.0:

```bash
aiplex budgets list -o json \
  | jq -r '.[] | select(.spec | has("self_service_topup") or has("refusal_message")) | .id'
aiplex budgets get BUDGET -o yaml > budget.yaml   # delete the two lines, then:
aiplex budgets update BUDGET -f budget.yaml
```

After 2.2.0, `aiplex budgets update BUDGET --self-service-topup --refusal-message ""`
does the same: a field at its default is no longer stored. On 2.2.0,
`--self-service-topup` stores `true`, and 2.1.0 refuses that too. If only 2.1.0
replicas are left, delete the budget and create it again without the fields.

Existing access points, budgets, policies, SDKs and database schemas remain
compatible with no required schema migration. Two more features of 2.2.0 are
opt-in: shared SQL rate limiting (`AIPLEX_RATE_LIMIT_BACKEND=store`) and
automatic resolution of `client_disconnected` or aged unknown quota attempts
(`AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER`,
`AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER`).

Delegated OAuth session caching (`AIPLEX_OAUTH_SESSION_CACHE_TTL=30s`) and the
reserved control-plane load-shedding lane (`AIPLEX_ADMIN_MAX_IN_FLIGHT=64`;
`AIPLEX_ADMIN_MAX_QUEUED=64`, or 32 with the 2.2.0 Helm chart) are enabled by default; set
`AIPLEX_OAUTH_SESSION_CACHE_TTL=0` to revert to per-call Secret Manager reads.
When enabling `AIPLEX_OAUTH_SESSION_LOCATION` or
`AIPLEX_OAUTH_SESSION_KMS_KEY` on an existing deployment, grant
`roles/cloudkms.cryptoKeyEncrypterDecrypter` to the Secret Manager service
agent (`service-<PROJECT_NUMBER>@gcp-sa-secretmanager.iam.gserviceaccount.com`),
and have users sign in again. With 2.2.0, delete their incompatible
`aiplex-oauth-session-*` secrets first.

## Upgrade from 2.0.0

The [MCP task command](mcp-task.md) is opt-in. Existing MCP clients, SDKs and
`aiplex mcp code` keep their current behavior. Upgrade all API replicas to
2.1.0 before using the new CLI command. Enable QuotaPlex and check that the
replicas share the same persistent store. For dollar limits, configure a
positive USD tariff for every tool the task can call.

Plan the task. Test a passing run and a failed check under separate run keys.
Read the receipts using the same caller and access point. An older server
cannot enforce the task limits. Never fall back to separate calls on a task
error. Before rolling back, stop new tasks, wait for running ones to finish
and investigate any unresolved attempts. Keep the quota records and receipts.

## Upgrade from 1.9.0

Keep existing access-point URLs, saved contexts and MCP client registrations.
Upgrade every gateway replica before enabling [MCPlex code mode or SDK generation](mcp-code.md).
A 1.x gateway cannot supply a complete, revision-bound catalog. Test a
single access point with a known caller before enabling either for a team.
Compare the visible tools with that caller's expected grants, then verify
an allowed call and a denial in the usage records. Roll back the client
configuration before reverting a binary that runs the new commands.

The product version and Go module version are separate. The CLI, images and
chart use `2.2.0`. Go SDK users can keep the existing
`github.com/vamsiramakrishnan/aiplex/sdk/aiplex` import and the
`v1.9.0` module dependency. The repository has no `/v2` Go module.

## Upgrade from 1.6.0

Deploy 1.8.0 on each gateway before rolling out [voice](voice.md). Earlier
gateways can miss usage in binary Gemini Live messages. Historical records
remain unchanged. There is no schema migration. Existing clients can keep
using their routes. Stop new voice sessions and drain open ones before
rolling the gateway back.

Keep existing Hub gateway enrollments. [Native business sign-in](voice.md)
is a separate administrator decision for an approved cohort. A project
pin does not place requests on an AIPlex route.

Upgrade every writer before [auditing delegated sessions](gcp-permissions.md#reconcile-older-delegated-sessions).
Start with the read-only inventory. Existing grants need no migration.
Replicas can refresh independently after restart. Watch OAuth exchange
rates, metadata calls and cleanup failures. A downgrade resumes writing
unchanged access-token refreshes. It cannot undo a version retirement
or remove a tool secret's expiration.

## Upgrade from 1.5.0

Use the same rollout order for earlier 1.x releases and review each intervening release's upgrade notes. Keep new quota policy fields, the `budget_adjuster` role and keyed grant writers disabled until every API replica and policy writer has upgraded. A v1.5.0 writer cannot enforce durable revocation of a removed grant. Existing [top-ups](budgets.md) have no historical claim after removal.

1. Record the running version, namespace, chart profile and current Helm revision. Save the exact previous chart and your deployment values securely. Back up the database and verify restore in a separate environment. A Helm rollback does not undo SQL changes, external writes or role bindings.
2. Keep the same profile. Use the [portable package](kubernetes.md) for an existing portable release. Keep a full-chart deployment on the full chart. Check ownership and namespace changes before applying either one.
3. Deploy the API first. For the portable example, verify the 1.8.0 archive as shown in the install guide. Supply the complete reviewed values including the existing identity, PostgreSQL Secret reference, gateway and workload settings.

```bash
helm history aiplex -n aiplex-system
helm upgrade aiplex ./aiplex-1.8.0.tgz -n aiplex-system \
  --reset-values --values team.yaml --atomic --wait --timeout 5m
kubectl -n aiplex-system rollout status deployment/aiplex-api
```

4. Before updating clients, run `aiplex whoami --server -o json` in the private operator context. Check the expected tenant and role. Confirm an ordinary caller cannot administer the deployment. Verify the shared listener serves an access point and excludes the management API.
5. Check a known model route using `aiplex access-points simulate TEAM --model MODEL --expect eligible`. Use `aiplex mcp anvil payments --check finance --tools payments_get_payment` for the example Anvil connection. Neither command invokes a model or a business operation. For metering, make one approved test request and verify its exact request ID in `aiplex usage records --request-id ID`.
6. Roll out the CLI and SDKs in stages. Stop if tenant, caller, grant, request count or billing attribution changes unexpectedly.

For [SandboxPlex storage and delegation](sandboxplex.md#upgrade-and-roll-back-sandboxplex), upgrade all API replicas, policy writers and schedulers to compatible versions before enabling the new fields. Drain outstanding reservations before switching storage modes. Before reverting to an API older than 1.2, settle all storage holds and generation-pinned children, then remove the storage limit. Older replicas cannot update a tenant's reservations while these features are in use. A 1.1 writer talking to a 1.2 API can still erase the cap by reapplying an incomplete policy at the current revision.

For rollback, pause writes and drain reservations that depend on new policy fields before reverting. Preserve the full adjustment namespace, including grant claims. Keep grant writes paused on an older server that cannot enforce the claims. Inspect `helm history` again. Set `PREVIOUS_REVISION` to the recorded working revision. Confirm its data compatibility and operator group first. An old bootstrap setting can restore a retired grant.

```bash
helm rollback aiplex "${PREVIOUS_REVISION:?choose the recorded revision}" \
  -n aiplex-system --wait --timeout 5m
```

Repeat the identity, route and ledger checks. If data restoration is necessary, stop writes and follow the database recovery procedure. Reconcile quota and in-flight operations before resuming traffic. Never replay a tool call to repair missing evidence.

## Reproduce the release checks

Use Go, Bash, Python 3 and a full checkout. The compatibility test verifies the SHA-256 of the [v0.9.0 OpenAPI artifact](https://github.com/vamsiramakrishnan/aiplex/commit/8bda9049e5dbf530cbaa654378b303397f46d8fb) before comparing contracts. The mixed-version suite builds [v2.2.0](https://github.com/vamsiramakrishnan/aiplex/commit/c0d75d2b25007aea42df79472b9d9f07c92558e7), [v1.6.0](https://github.com/vamsiramakrishnan/aiplex/commit/bd74d1d587b2e1e94cd29d5454a4f11b3e9d34e5), the [v1.5.0 release](https://github.com/vamsiramakrishnan/aiplex/commit/2865e7e0892e9d378a42bb5de3b24282cb3415c6) and the working tree. It resolves Go dependencies first, then runs offline with loopback providers. A missing, duplicate or skipped test fails the run.

```bash
go test -tags=v1compat -count=1 ./tools/v1compat
bash tools/qualification/version-skew.sh
make resilience
```

Both mixed pairs exercise identity and client setup, streaming on four wires, Anvil discovery, shared model/tool/agent spend, provider failure and recovery, group isolation and restart. Run `bash tools/qualification/version-skew.sh v0.9.0` separately for the original four mixed-version checks.

Each v2.2.0 and v1.x journey starts with a saved Codex configuration and a three-request budget. It upgrades either the CLI or API first, then both, rolls back both and upgrades again. Each run keeps one issuer, CLI home, endpoint and SQLite database. The first three streams must settle once each. Rollback and re-upgrade must refuse the next requests without provider calls. The original request must remain verifiable and the current CLI must undo the original setup. This covers settled work under shared features.

With `AIPLEX_TEST_POSTGRES_DSN` set to a disposable PostgreSQL database, the v2.2.0 run adds a rolling upgrade. A current replica starts and migrates the database while a v2.2.0 replica answers every call. Then both spend one budget at the same time: the provider receives exactly as many calls as the budget allows, both report the same balance, and each obeys limits set through the other. At the end v2.2.0 restarts on the migrated database.

These checks do not certify v1.x replicas next to current ones, a migration that is interrupted, or a downgrade after enabling features absent from the older release.

For the following checks use Go, Helm 3, Python with PyYAML and a disposable Linux runner. The two cluster scripts also need Docker, kind, kubectl and access to their public dependencies. The mesh check uses OpenSSL and curl. Each script creates and removes its own cluster with an isolated kubeconfig.

```bash
go test -tags=qualification -count=1 ./tools/qualification/bootstrap
bash tools/qualification/kind-api.sh
bash tools/qualification/istio/check.sh
```

The database check covers a specific 0.9.0 → 1.0.0 → 0.9.0 rollout. The mesh check uses a separate, single-replica installation. [Repeat the real Anvil SDK check](https://github.com/vamsiramakrishnan/aiplex/tree/main/tools/qualification/anvil) separately. These tests do not establish a production availability target or certify a particular cloud, issuer or organisation's policies.
