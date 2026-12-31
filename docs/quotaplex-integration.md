# Managed QuotaPlex execution

QuotaPlex can now participate at the Go API's managed model and tool dispatch
boundaries. It pins verified identity, the saved connection revision, provider
authority, funding and policy before acquiring a single dispatch claim. Native
payloads and streaming frames retain their protocol semantics. The module is
opt-in; default module selection and existing gateway ownership are unchanged.

Read the [core guide](quotaplex-core.md) for accounting contracts and the
[requirements and limits](quotaplex-prerequisites.md) for deployment requirements.
The [execution coverage and regression matrix](quotaplex-execution-coverage.md)
maps actual model/tool dispatch, identities, retries, uncertainty and scheduling
to implementation contracts and test evidence.

## Enable an explicit deployment

Set both the module and its operator-owned configuration file:

```sh
export AIPLEX_MODULES=mcplex,a2aplex,llmplex,skillsplex,clientplex,networking,inspectionplex,quotaplex
export AIPLEX_QUOTA_FILE=/etc/aiplex/quota.json
export GCP_PROJECT=example-project
export FIRESTORE_DATABASE='(default)'
```

The example selects Firestore. Durable quota adapters are also available for
PostgreSQL and SQLite; see [storage backends](storage-and-databases.md) for configuration
and qualification limits. Multi-replica deployments need shared accounting state
through PostgreSQL or Firestore; SQLite uses a local database file. A process-local
reference store is accepted only in explicit development mode.
Missing files, unknown/duplicate configuration fields, expired evidence and
incompatible policy/binding revisions fail startup rather than disabling controls.
Mount the file through the existing read-only [Helm configuration](helm-identity-config.md).
No cloud resources, provider limits or directory memberships are provisioned by
loading this file.

### Generate the file from what is saved

`aiplex quota deployment-file` writes the file for you. It asks the API to render
the tenant's next deployment (`GET /api/v1/quota/deployment-plan`, admins only)
and writes the result:

```sh
aiplex quota deployment-file --out quota.json                        # first deployment, QuotaPlex off
aiplex quota deployment-file --from /etc/aiplex/quota.json --out quota.json   # later ones
```

- **Bindings.** It adds one `request-count` binding for each operation of every
  saved model surface (one per listed model, plus one for calls that name no
  model), every allowed tool of every managed tool connection, and every
  operation of every agent connection. A binding already configured for an
  operation is kept as it is, so a token profile written by hand is not replaced.
  A configured binding whose surface or connection is no longer saved is dropped
  and named.
- **Policy.** With a policy active, it renders the next revision of that policy
  with the active digest as `expected_digest`. Without one, it renders revision 1
  with one tenant-wide account and a tenant-wide limit of 64 concurrent calls
  (`--concurrency` changes it), because a policy needs at least one control. The
  limits teams need come from the [budgets](budgets.md) created afterwards.
- **Prices.** It renders `price_books` from the tenant's saved `model-price`
  records (the [usage ledger's prices](usage-ledger.md)), so a price is saved
  once and budgets and the ledger read the same one. See
  [price books from saved prices](#price-books-from-saved-prices).
- **Checks.** The API runs the checks a replica runs at boot on the result, and
  the active policy's lineage check when one is active. If they fail, nothing is
  written.
- **Merging.** With `--from`, the rest of the current file is kept unchanged:
  other tenants, `actors`, `scheduling`, `provider_limits`, durations.

It activates nothing. Token profiles still need `provider_limits` evidence and
the token bindings themselves, written by hand. Mount the file on every replica
and restart them; the file is read only at boot. The [end-to-end test](../tests/e2e/quota_deployment_test.go) generates
the file with QuotaPlex off, starts a server on it, and checks that a one-request
budget admits one call and refuses the next.

#### Price books from saved prices

A price book matches a call by plane, provider, surface (`resource_id`) and
`model_version`. Admission sets the call's model version from its binding, so a
book can tell one model's calls from another's only on bindings that set
`model_version`. That is every token-profile binding, and no generated
`request-count` binding. The plan renders one book for each surface and model
version whose bindings can all be priced exactly, with the id
`price-<surface>-<model>`:

- **Which price.** The saved price the ledger would apply to a standard,
  non-batch call of that model now: same `model_id`, a matching or empty
  `provider`, and a price that names the provider wins over one that does not.
- **Which meters.** Each policy meter the binding maps gets the rate of the
  ledger meter that charges the same tokens, in the way the ledger prices a
  record: uncached input at `input_tokens`, cached input at `cache_read_tokens`
  (or `input_tokens` when no cache-read rate is saved), output at
  `output_tokens`, thought tokens at `reasoning_tokens`, cache writes at
  `cache_write_tokens` or the TTL's own rate, and `requests` when the price has
  a per-request rate. The mapping is a reviewed table in
  `internal/api/quota_deployment_prices.go`; profiles that are not in it
  (realtime, Live, media, batch and the extended profiles) are not priced.
- **Revisions.** A book whose price is unchanged keeps its id, revision and
  content, as QuotaPlex requires. A changed price gets a revision higher than
  the active book's and at least the new policy revision. Books of the policy
  that the plan does not render are kept as they are.
- **Money meter.** A book prices into the policy's one money meter in the
  price's currency and scale. A policy without money meters gets one (named
  after the currency in lower case, for example `usd`) when every price that
  can be applied shares one currency and scale.

Prices are never converted and never guessed. A model is listed in the plan's
`unpriced` (`resource`, `model`, `reason`) and gets no book when:

- no saved price applies, or several apply equally;
- the price has context-length `tiers`, a `batch`, `service_tier` or image
  selector, an `effective_from` in the future or any `effective_until`;
- the binding counts a quantity the price does not price (for example thought
  tokens without a `reasoning_tokens` rate), or the price charges a non-zero
  rate for something the binding does not count (modality splits, server tools,
  per-token rates on a `request-count` binding);
- the binding has no `model_version` (every generated `request-count` binding),
  so no book can select the model, even when the price is per request only;
- the bindings of one model version map different meters, or name different
  models;
- the currency or scale differs from the policy's money meter, or the prices
  use several currencies and the policy has none;
- a book already in the policy matches the same calls, or the policy would hold
  more than 64 books.

A book the plan rendered earlier whose price can no longer be applied is left
out, with a warning, so those calls become unknown cost rather than keep the old
price. The calls of an unpriced model are unknown cost: a cost budget refuses
them, or admits and flags them under `allow_and_flag`
([unknown cost](budgets.md#cost-and-unknown-prices)). `aiplex quota
deployment-file` prints how many books it rendered and the first unpriced
models. The books have been checked by the boot and lineage checks and by unit
tests, not against provider invoices.

The [request-count example](../examples/quota/request-count.json) defines shared
request budgets, an independent seven-day principal cap, a tool-call calendar
budget, a tenant arrival rate and a concurrency limit. Its binding names must
match saved model surfaces/tool connections and resolved billing/region facts.
It contains no token or monetary enforcement claim.

JSON `time.Duration` fields use integer **nanoseconds**: `1000000000` is one
second; `300000000000` is five minutes. `recovery_interval` instead uses a Go
duration string and must be between `1s` and `1h`; its default is `5s`.
`unknown_warn_after` is also a Go duration string, between `1m` and `720h`
(default `1h`): the age of the oldest attempt in the `unknown` state at which
the recovery worker logs a warning (see
[quota administration](quotaplex-administration.md#attempts-in-the-unknown-state)).

Each tenant supplies `host.tenants[].policy`, `activate` and, for an upgrade,
`expected_digest`. First activation uses revision 1 and no previous digest.
Reusing the exact active document is safe on restart. A changed binding, maximum
membership age or provider-bound authority requires a new policy revision and
the previous active policy digest. The durable host-configuration head prevents
old replicas from silently dispatching under replaced bindings. Deploy the same
revision across replicas; stale replicas fail readiness/dispatch checks, at once or
after a [handover](#roll-out-a-changed-policy).

### Roll out a changed policy

The new revision is active as soon as the first new replica has started. What the replicas
do that still run the previous one depends on `AIPLEX_QUOTA_POLICY_HANDOVER` of the new
replicas (`api.rollout.policyHandover` in the chart):

- **`0`** (default). They refuse every metered call with `503 QUOTA_CONFIGURATION_INACTIVE`
  until they are replaced. `maxUnavailable: 0` does not prevent that.
- **A duration of up to `1h`** (`10m` in `values-ha.yaml`). They keep serving for that long,
  or until the rollout replaces them. Choose more than a rollout takes.

During a handover both policies take from the same budgets, rates and limits on open calls,
each with its own limits, prices and bindings. A lower limit or a new rule therefore covers all
calls only when the last old replica has stopped. To make a change apply at once, set the
duration to `0` for that rollout. That also ends handovers that are still running.

A handover needs the version that introduced it on both sides, so upgrade first and change the
policy afterwards. Tenants with [`scheduling`](#membership-configuration-and-administration-mechanisms)
have none: calls to a scheduled pool are refused on old replicas as before. Loans and organization
allocations change only through replicas with the active policy.

`helm rollback` does not bring an earlier policy back. New replicas do not start with a
revision below the active one, while the running ones keep serving. To undo a change,
publish the earlier content with a higher revision.

### Planned: replicas that follow the active policy

Not implemented. This records the design that would replace the handover, so that a policy
change needs no rollout at all.

**Why.** Each replica enforces the policy of its own quota file, so every change is a
rollout, and during the rollout two policies are in force (with a handover) or the old
replicas refuse (without one). The store already holds every activated policy in full
(`policy` records, keyed by id and revision) and each replica reads the active head on
every check. What it does not hold is the rest of a tenant's host configuration: the
bindings, funding accounts, membership settings and bound authority are known to the store
only by their digest.

**Design.**

1. Activation stores the whole tenant host configuration next to the policy, keyed by its
   digest, in the same transaction that moves the head.
2. A replica whose check finds a newer head loads that configuration from the store,
   validates it with the same code that validates a file at start, and builds a new tenant
   (engine, bindings, coverage) beside the one in use.
3. New calls take the new tenant once it is built. Calls already admitted keep the tenant
   that admitted them until they settle, as they do during a handover today.
4. `helm rollback`, and undoing a change in general, becomes the activation of an earlier
   stored revision under a new revision number. The quota file becomes the way to propose
   a revision, not the copy that each replica enforces.

**Fails closed.** A replica that cannot read, validate or build the stored configuration,
for example because it is older than the version that wrote it, refuses metered calls with
`503 QUOTA_CONFIGURATION_INACTIVE`, as an old replica does today. Prices, bindings and
secrets references come only from activated, digest-checked records. A stored configuration
names identities and secret references, never secret values.

**What it would remove.** `AIPLEX_QUOTA_POLICY_HANDOVER` and the window in which two
policies are in force; the refusals of old replicas when the handover is `0`; the need to
roll pods for a policy change.

**Tests it needs.** A change under steady calls on several replicas with no refused call
and no call priced by the replaced policy after it is built; a replica that cannot build
the new configuration refusing; an undo to an earlier revision; a crash between storing and
moving the head; a rollback of the binary to a version that only knows the handover.

For Antigravity, [choose what happens when included credits run out](business-ai-code-spend.md). The optional `host.tenants[].business_ai_code` setting is part of the host configuration digest.

## Exact coverage

| Path | Enabled coverage |
| --- | --- |
| `/api/v1/llm/native/{surface}/*` | Explicit operation coverage with request-count or supported native token profiles; see [model metering profiles](model-metering-profiles.md) |
| `/api/v1/llm/gateway/{surface}/*` | Client facade only when it resolves to the same supported native operation and surface; it reuses the same admission path |
| `/api/v1/mcp/connections/{connection}/invoke` | Allowlisted stateless JSON or bounded finite SSE `tools/call`, with operator or owner-bound delegated OAuth credentials |
| Other model operations | Unsupported operations fail closed. Request-count can cover cataloged job/cache exchanges; it does not meter their internal work. Live and unbounded token profiles remain unsupported. |
| `/api/v1/a2a/connections/{connection}/invoke` | Explicit `a2aplex` request-count bindings govern the native HTTP exchange; opaque internal model/tool work and job lifetime remain outside this profile |
| Direct provider, Envoy-deployed routes, external/native client modes and skill servers | No automatic coverage; their existing paths are not rewritten into this Go API integration |

An enabled host requires a matching binding for each managed invocation. Missing
coverage is not an advisory bypass. This also means enabling QuotaPlex can make
previously available managed operations unavailable until supported bindings exist.
Registration, WIF, registry metadata and a configured network route do not prove
that every billable call crosses the protected path.

The model adapter preserves exact upstream payloads, identity headers and native
JSON/SSE framing. It does not infer compatibility from a provider label. Installed operation/profile contracts now include Gemini generation, model-backed
Interactions, OpenAI Chat/Responses and Anthropic Messages. A protocol label alone
does not install a metering contract or establish model availability.

## Request-count and tool profiles

An operator binding selects `profile: "request-count"` and maps the normalized
`requests` counter to a policy meter with unit `requests`. Tool bindings may also
map `tool_calls` to a distinct `calls` meter. The request costs one accepted call;
HTTP errors do not imply a refund. An incomplete transport retains exposure.
With explicit per-call prices, monetary caps can enforce that configured tariff;
they do not measure an LLM provider's token-based bill. The example has no prices.

### Tool response size and duration (`tool-usage`)

A tool binding may also meter a call's response size and duration. It opts in
with `profile: "tool-usage"` and maps `requests`, optionally `tool_calls`
(unit `calls`), and at least one of:

| Native counter | Meter unit | What is measured |
| --- | --- | --- |
| `tool_response_bytes` | `bytes` | The upstream response body as the gateway read it (after HTTP transfer decoding), for a complete response only. A request hook that rewrites the response afterwards does not change it. |
| `tool_duration_milliseconds` | `milliseconds` | The gateway's monotonic clock from the first dispatch (a transport retry is included) to the end of the response body, in whole milliseconds rounded up, at least 1 for a call that ran. Wall-clock time is not used. |

The binding must be a managed MCP `tools/call` operation (`plane: "mcplex"`,
`provider: "mcp"`). A deployment action, a model or agent operation, a meter
of another unit, or a binding that maps neither counter is refused at API
start. A binding with `profile: "request-count"` is unchanged: it admits,
settles and stores exactly what it did before these meters existed (a golden
of its stored state is checked in `TestToolCallOptOutStoredStateIsUnchanged`).

**Bounds.** Admission reserves the connection's own bounds:
`execution.max_response_bytes` (1 to 67108864) and
`execution.max_duration_seconds` (1 to 1800, reserved as milliseconds). The
gateway's defaults (8 MiB, 5 minutes) are not a configured bound. A mapped
meter whose bound the connection does not set is refused with `503
QUOTA_BOUNDS_UNAVAILABLE` before the tool server sees anything. Saving such a
connection is also refused while a loaded binding meters it. The binding comes
from the quota deployment file loaded at API start, so a binding added later
is caught at admission. The bounds apply to every call on the connection,
metered or not. A tool server that needs more than five minutes to start its
answer also needs a higher `response_header_timeout` in the connections file
([time limits](connected-plexes.md#time-limits-for-upstream-calls)).

**Settlement**, by ending (every meter of a call settles together, or none
does, as for the token profiles):

| Ending | Ledger record | Quota settlement (`tool-usage`) |
| --- | --- | --- |
| Complete response (JSON, or finite SSE in `stateless-streamable-http` mode) | Exact bytes and duration | Requests, calls, bytes and duration as observed |
| HTTP 200 carrying a JSON-RPC error (the tool's own error result) | Exact bytes and duration | Complete: requests, calls, bytes and duration as observed |
| Body larger than `max_response_bytes` (the gateway stops reading at the bound; the caller gets 502) | Bytes and duration unknown; the record's status is unknown as today | Unknown, holding the whole reservation. The true size is only known to exceed the bound, so nothing is charged as a total. |
| Connection reset mid-body | Unknown | Unknown, holding the reservation |
| Time limit reached after the call was sent: `max_duration_seconds`, or `response_header_timeout` while waiting for the answer (the caller gets 504) | Unknown | Unknown, holding the reservation |
| Upstream error status with a body (for example 500) | Unknown | Unknown, holding the reservation |
| Refused before processing: a complete response with 400, 401, 403, 404 or 429 | Unknown | One request; calls, bytes and duration 0 |
| Not sent: the dispatch failed before a connection was obtained | Unknown | Zero |

A refusal before processing settles one request and zero tool calls, zero
bytes and zero duration: the tool did not run. "Not sent" includes a
credential that could not be resolved for the send and an endpoint-policy
refusal at the dial. Refusals before dispatch (a policy rule or hook denial,
argument validation, a missing or revoked grant, a credential that cannot be
resolved before the claim, a connection changed after admission) never claim
the attempt: the reservation is released and nothing appears in the unknown
report.

A compressed response is measured, and bounded, by its decompressed size: the
HTTP client decodes the transfer encoding before the gateway counts the body
against `max_response_bytes`. The duration of a call retried after a transport
failure (read-only tools only) runs from the first try's dispatch, so it covers
both attempts and the pause between them.

The last two rows follow the never-started rule shared with model exchanges
and seconds-metered sessions (`pkg/execution` `TraceDispatch` and
`RejectedBeforeProcessing`). They apply only to `tool-usage` bindings. A
request-count binding for `tools/call` keeps every such ending unknown. One for a
[governed primitive](access-points.md#tool-requests) (`resources/*`, `prompts/*`)
settles at zero when the request was not sent and keeps the rest unknown.

A complete response can never exceed the reserved bytes, because the gateway
does not read beyond the bound. Duration cannot exceed the bound either: the
call's deadline is `max_duration_seconds` from when the gateway received the
request, before dispatch, so a body read completely ended before it. A
measurement above the bound can only be the delay between the last byte and
the clock read, and it is settled at the bound. It is never a usage overrun
and never quarantines the binding.

A cost budget with `include_tool_calls` draws priced byte and duration meters
as money, like the per-call price. Unpriced ones follow `on_unknown_cost`,
and deployment actions stay excluded ([budgets](budgets.md)). An unknown call
appears in `aiplex quota unknown` with its held `bytes` and `milliseconds`.

**Not validated against a real tool server.** These rules are exercised
against fake MCP servers in the tests and the dev stack's mock MCP server.
Three things are assumptions, not observations:
* how real servers use HTTP 4xx (taken here as refusals before processing),
* whether a provider bills by decoded bytes, and
* how the gateway-measured duration compares with a tool provider's own
  billing clock.

Request/s buckets debit accepted calls; token-exposure/s buckets debit the full
admitted bound. Their burst must fit the supported single-request demand, and
accepted rate debits are not refunded when actual usage is smaller. Concurrency
limits outstanding HTTP/RPC work and retained uncertain exposure. These controls
provide neither stream-token pacing, provider-wide reserved TPS nor minimum
throughput guarantees.

Managed MCP execution is separate from OAuth registration. The saved connection
needs an explicit `execution` object with matching `id`/`endpoint`, an approved
operator `identity_ref` or delegated OAuth mode, an explicit `mode` and `protocol_version`, and
`allowed_tools`. The endpoint must match `resource_url` and both network and
credential-origin policies. The adapter sends one JSON-RPC request and accepts a
bounded JSON response with its matching ID. The `stateless-streamable-http` mode additionally supports bounded finite native SSE.
Batch calls, notification-only invocations, initialization and `MCP-Session-Id` are
not inferred from registration. A valid JSON-RPC error still consumes a call. See
[delegated MCP runtime authorization](mcp-runtime-authorization.md).

## Token and monetary exposure

`profile: "gemini-text"` is a stricter, version-pinned generation subset. It needs
all five disjoint mappings: `requests`, `uncached_input_tokens`, `cached_tokens`,
`output_tokens` and `thought_tokens`. Monetary budgets additionally require the
core's explicit versioned prices for the enabled billable meters. Native total
tokens and their subsets are not added together.

The body must contain one text-only user content, optional text system
instruction and supported generation/safety settings. `maxOutputTokens` must be
positive; at most one candidate is supported. Text/JSON response formats and a
bounded thinking configuration are allowed. Media, external files, function/tool
work, explicit `cachedContent`/cache operations, multi-turn content and unknown
exposure-affecting fields are refused.
Implicit provider caching can still occur and is represented by `cached_tokens`.
Streaming requires exactly `alt=sse`; partial-response and unknown query options
are refused for this profile.

`provider_limits` supplies **operator attestations of provider-enforced bounds**.
Each entry pins tenant/binding, provider, model/model version, billing account,
region, input ceiling, combined-output ceiling, source reference and an explicit
issued/expiry interval. The deployment must verify those facts against its actual
provider/version contract. A configured maximum, prompt byte count, tokenizer
estimate or caller claim is not such evidence. The built-in adapter neither
discovers nor enforces an upstream provider limit by declaring one here. The
[estimate for calls without a final report](#calls-without-a-final-usage-report)
is a separate thing: it never widens or replaces an admission bound.

The requested output limit must fit the attested combined output ceiling. The
reservation conservatively covers each input/output subset; terminal settlement
uses the provider's normalized disjoint actual counters. Authority identity,
version, expiry and configuration digest are checked again at dispatch. Missing,
expired or mismatched evidence blocks the protected token path.
These bounds can reserve substantially more than the eventual observed usage;
they are an exposure guarantee, not an estimate of typical request cost.

Business AI Code gateway operators can opt into
[combined token bounds](model-metering-profiles.md#combined-token-bounds-for-business-ai-code)
when the provider enforces both shared ceilings. This changes the reservation
and preserves the price of every actual token.

### Renew evidence without interrupting other bindings

The worker logs a warning once per replica on entering the seven days before
expiry and again at expiry. Filter on `provider limit evidence expires soon` or
`provider limit evidence expired` and group by `tenant`, `binding` and
`expires_at`. An [alert webhook](alerts.md) that subscribes to
`quota.provider_limit_expiry` gets each of the two once, whatever the number of
replicas and restarts. The first pass checks already expired entries. A restart loads
a well-formed expired attestation into the same immutable manifest. Only calls
depending on that evidence fail with `503 QUOTA_BOUNDS_UNAVAILABLE`.
Malformed intervals, future issue times, duplicate bindings and missing
provenance still reject the deployment.

**Upgrading a shared deployment from v1.5.0.** First deploy the new binary
with the original quota file unchanged, even if an attestation has expired.
The API verifies the previous deployment-wide digest before saving each
tenant's own digest. This preserves active generations and quarantines.
Wait for this rollout to finish before changing evidence.

To renew limits, verify the evidence, increment the affected tenant's policy
revision and set its `expected_digest` to its active policy digest. Leave
other tenants' revisions unchanged. Roll out the same configuration to every
replica. A replica serving a stale policy fails its readiness check.
Then run `aiplex access-points simulate` for each model alias. It uses the same
checks as admission: the binding, its declared limits, and the billing project
and region of the saved connection, for the plain and the streaming operation.
For Business AI Code, add `--expect-baic-version` to compare the version pins
too. Simulation cannot verify that the upstream enforces the limits.

### Respond to an overrun

By default, an exposure violation quarantines that binding generation. The
gateway still records complete, trusted usage at the pinned version. Missing
usage stays unresolved. A version mismatch always stops new dispatches and
keeps the original evidence for review. A new policy revision can restore
service after verification. It cannot settle outstanding attempts.

Business AI Code text bindings can continue after an overrun if the operator
has **independent evidence** for a second, full provider ceiling. For example,
the provider might guarantee an absolute model output limit even if its
implementation of the smaller per-request cap changes. Add this optional
object to the corresponding `provider_limits` entry only after checking the
full input and combined output maxima. These numbers are illustrative.

```json
{
  "overrun_fallback": {
    "input_ceiling": 1048576,
    "combined_output_ceiling": 65536,
    "source_ref": "verified-model-contract/absolute-limits-v2"
  }
}
```

The fallback uses the same target and validity interval, requires a distinct
source reference and cannot reduce either ceiling. Never lower the primary
ceiling to make the fallback look larger. Both sets of limits need evidence.

| Observation | Next dispatch on the same binding |
| --- | --- |
| All counters fit the original proof | Apply the usual reservation. |
| A primary limit fails and usage still fits the independent limits | Log `using_full_provider_limits`. Reserve the full fallback input for each input subset and the full fallback output for each output subset, even when the request asks for less. Disable combined pricing for this binding generation. |
| No fallback, the fallback also fails, or the model version changes | Log `quarantined` and refuse with `503 QUOTA_CONFIGURATION_INACTIVE`. |

Both transitions are durable across replicas. An admitted call must pass the
same check again before dispatch. A partial stream can tighten the restriction
immediately. Later observations can never relax it. Alert on the log message
`quota binding exposure changed` or subscribe an [alert webhook](alerts.md) to
`quota.binding_exposure_changed`. Reconcile the affected attempts, then install
verified evidence under a fresh policy revision. Expiry of a timer cannot restore a
disproven bound.

## Identity, funding and retries

Quota memberships derive from verified signed `iat`/`exp` and an authoritative
group array. Missing/null/malformed/overage groups are not an empty membership.
Issuer and pool determine a source-qualified namespace; snapshots bind tenant
and canonical principal. Request arrival does not create membership freshness.
Verified request-bound mTLS can shorten usable expiry to the certificate expiry;
a certificate alone supplies no directory group authority.
Service-account/native OIDC credentials that omit complete signed groups still
need a principal membership authority; configure the signed principal-directory authority described below; enabling WIF
alone does not install one. Principal and actor queries stay independent.

`host.max_membership_age` defaults to five minutes and is bounded from one second
to 24 hours. Effective membership expiry is the earlier of that age and credential
expiry. A still-valid authentication token can therefore require refreshed group
evidence for quota admission. Reusing the request does not refresh its timestamp.

Delegated agent actors require an independent `actors` snapshot or an injected
authoritative actor resolver. Each configured actor has its own canonical ID,
source-qualified groups, reference and issued/expiry interval. The configured
`groups` array must be explicit; `[]` is valid, missing/null is not. Human groups never
supply an actor's funding eligibility. Configuration attests those groups; it is
not a live synchronization with a native cloud registry or IdP directory.

Claim-time checks reread saved connection/network/credential configuration and
re-resolve current manual/role grants from the registry using the verified caller.
Role/manual-grant refresh itself does not query an IdP. With a configured signed
directory authority, quota membership is separately refreshed within its bounded
cache/revocation contract. Missing access refresh on a protected host fails closed.

`X-Aiplex-Funding-Account` requests a payer; it cannot grant eligibility or override
an operator-pinned payer. `Idempotency-Key` identifies a billable attempt within
the verified subject/operation scope. A repeated key cannot dispatch again;
changed payload, configuration or immutable identity facts conflict. A fresh
billable retry/fallback uses a new key. `X-Aiplex-Operation-Id` links logical work
without combining separate provider charges. These headers are not forwarded as
provider authority. The response exposes the opaque `X-Aiplex-Attempt-ID`.

## Tenant budgets

Saved [tenant budgets](budgets.md) (team and project limits with a parent/child tree) are not rules in the
operator policy file. The quota host resolves the budgets a request draws from, from the verified token's
groups, the principal, the actor, the access point and its administrator-set `project`, and passes them in
the demand as `budgets`. QuotaPlex checks and reserves them in the same admission transaction as the policy's
budgets, rates and concurrency, and settles them with the same terminal usage. The operator policy must still
define the meters a budget counts (a `requests` meter, token meters through the binding profile, and a money
meter with a price book for cost budgets) and every operation still needs its binding. Budget counters are
QuotaPlex counters in the configured store.

## Acknowledgement and recovery

Dispatch, observation and finish use the shared acknowledged execution lifecycle.
An uncertain post-claim error never becomes an undispatched abort. The provider's ID
of a batch is stored before the caller gets it. The ID of any other answer is stored
when it arrives or, if the store does not take it then, with the end of the call.
Terminal evidence is immutable and bound to the attempt, producer, configuration and
actual model proof.

If the dispatch acknowledgement is lost and the attempt cannot be marked
unknown, the caller receives `503 QUOTA_UNKNOWN_UNACKNOWLEDGED`. Inspect
the attempt before any retry. A cancelled scheduled request releases a
reservation only when the engine confirms that dispatch has not occurred.
Cancellation and abort errors propagate to the caller of the scheduler.

A call's terminal evidence is accepted and settled in one transaction, before its
final frame or answer is released. If that transaction cannot commit within its time,
the evidence alone is stored, the call is answered, and the recovery worker settles it
later. Until then its acknowledgement is `pending` and its hold remains. `settled`
confirms that the ledger settlement committed. Settlement can retry after restart
without re-dispatching the provider. SSE terminal frames and terminal tool responses are
not released until their evidence is durably acknowledged. Cancellation uses a
bounded durability context rather than discarding already received usage.

For SSE, earlier frames and the HTTP `200` may already be visible when the stream
breaks or its evidence contradicts itself. The final frame is then withheld. The
caller gets an error event in its own protocol and a transfer that does not end
properly ([access points](access-points.md#response-headers)); a harness that reads
only the HTTP status takes such an answer for a success.

An answer that is complete except for its usage is not a broken one. The same holds
if its usage lacks a figure that the binding meters, such as the cached part of the
input. The attempt is first recorded as `unknown` and keeps its hold, which is the
most the request can cost. The figures that did arrive prove the least it used. Then
the caller gets the whole answer, because refusing it would make a client repeat a
call that was answered, and hold and pay for it again. The usage ledger has the class
[`usage_missing`](usage-ledger.md#error-classes) and the log has
[one warning](observability.md#failed-upstream-calls). Reconcile such an attempt
like any other unknown one. If one provider often omits usage, its holds add up
until they are reconciled or expire.

The answer stays withheld if the unknown state cannot be recorded
(`503 QUOTA_UNKNOWN_UNACKNOWLEDGED`), if the model version is not the one that the
binding admits, or if the usage contradicts itself or shows consumption that the
binding does not meter. The refusal has `X-Should-Retry: false`, because a repeat
runs the call again.

The store can be out of reach at the end of a call, for example while a database
fails over. The caller then gets no complete answer, because nothing would show what it
used. The replica keeps the usage, or the reason why there is none, in its memory. It
tells the store again in every pass of the worker below and once more before it stops,
so the call is booked like any other when the store is back. The log says how many
calls wait. Only a replica that ends before the store is back loses this. Its calls
become `unknown`.

The module-owned worker runs on every replica at each `recovery_interval`, without a
leader. For each tenant it settles stored evidence, recovers provably expired
**undispatched** admissions, moves dispatches that nobody can report on any more to
`unknown`, returns unused expired loans and finishes interrupted organization
allocations. It goes on reading pages of 100 while they contain something to do, for
at most 10 seconds per tenant and kind of work in a pass, so a backlog goes down as
fast as the store can write. An item that fails is retried with a growing delay and
does not stop the ones after it. Workers share fenced leases and backoff so duplicate
work cannot consume or refund twice. Restart begins another scan without discarding
durable evidence or work state.

The built-in deployment supplies no native job-status resolver: uncertain
provider work without terminal evidence remains held. Token profiles never
manufacture a final usage report from EOF, timeout or a disconnected client.

### Evidence that waits for its settlement

The worker publishes how much stored evidence waits and how old the oldest is:
`aiplex_quota_settlement_backlog` and `aiplex_quota_settlement_oldest_age_seconds`
([observability](observability.md#quotaplex-unknown-attempts)). It logs a warning when
the oldest has waited for more than a minute, and `aiplex doctor` reports
`QUOTA_SETTLEMENT_BACKLOG`. A few events that come and go are normal while the
database is busy. A growing number means that calls end faster than the database can
book them: their budgets are held for longer than necessary, and callers can be
refused although the money is there.

### Calls without a final usage report

A call can end without terminal evidence: the client disconnects before the provider
has reported its final usage, the stream breaks, or the replica that served it is gone.
AIPlex cannot know what the provider did or billed, so the attempt becomes `unknown` and
keeps its full hold until terminal evidence or a
[reviewed reconciliation](quotaplex-administration.md#reviewed-terminal-reconciliation)
settles it. That is the default and the safe choice. It also means that a team whose
calls are often cancelled can run out of a budget it has not spent.

Who ended the call decides about its place in the limits on open calls:

- **The provider, tool server or agent** (reason `provider_ended`): it answered with an
  error or without usage, reported an error in its stream, or the connection to it broke.
  The call is over, and its place is free at once, or when the last
  [nested call](quotaplex-core.md) that shares it is over.
- **The caller, a time limit or AIPlex.** The call may still run at the provider, so it keeps
  its place, like the calls of a lost replica. A caller at the limit gets
  `429 QUOTA_CONCURRENCY_EXHAUSTED`, even if it no longer waits for any of its calls.

AIPlex does not support MCP tasks. It ignores `params.task` on `/ap/{id}/mcp`. If a tool
server returns a task handle anyway, no handle is delivered. On `POST /ap/{id}/mcp` the caller
gets a JSON-RPC error with code `UPSTREAM_TASK_UNSUPPORTED` (HTTP `200`,
`error.data.http_status` `502`, `dispatch: responded`). On
`POST /api/v1/mcp/connections/{id}/invoke` the answer is HTTP `502 UPSTREAM_TASK_UNSUPPORTED`.
The work may still run at the tool server. The attempt stays `unknown` with its
full hold and its place in the limits on open calls. It ends only by a
[reviewed reconciliation](quotaplex-administration.md#reviewed-terminal-reconciliation) or,
if `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER` is set, after that time. That setting is off by
default, so until then such calls can use up a budget or a concurrency limit. AIPlex has no
polling and no cancel for them. It does not detect job ids inside ordinary tool results.
This is not the same as [verified tasks](mcp-task.md). Not validated against a live MCP
server that creates tasks.

Two settings let such attempts end by age. Both are off by default and take a Go
duration from `1m` to `720h`:

| Environment variable | Quota file | Ends |
| --- | --- | --- |
| `AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER` | `client_disconnect_settle_after` | Attempts whose client disconnected |
| `AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER` | `unknown_auto_expire_after` | All unknown attempts, also those whose client disconnected if this time passes first. Those that the provider ended (`provider_ended`) do not wait for it: the next recovery pass ends them, by default within 5 seconds |

A client has disconnected if it cancels the request, closes its connection or no longer
takes the answer. That goes for models, tools, agents and metered WebSocket sessions.

Neither ends an attempt that waits for batch results, that was answered by another
model than the admitted one, or that has stored evidence.

The attempt is then settled provisionally, with the larger of two figures for each
meter:

- what the provider reported before the call ended, in full, and
- for text profiles, an **estimate**, but not more than the admission reserved: four
  bytes of text count as one token. Input is every string, name and number of the
  request, unless the provider already reported it, and counts as uncached. Output is
  the text that arrived, in a stream or as a complete answer.

The estimate leaves out what the gateway cannot see: a conversation the provider
stores (`previous_response_id`), cached content referred to by name, and reasoning
that was never sent. It also leaves out the output of an answer that was not streamed
and broke off. A meter with neither figure, such as those of a Realtime response
that was cut off, is settled as zero and marked `unknown` in the attempt's `usage_basis`. Budget views show how many requests were
settled with an estimate (`estimated_requests`).

Before you turn a setting on:

- A provisional settlement is **final**. A usage report that arrives later is
  refused, and the attempt cannot be corrected. Choose a time that is longer than your
  longest call.
- Until that time is over, the calls hold their full reservation and their place in the
  limits. A budget or a limit that many callers share needs room for all of them: the calls
  cancelled per second, times this time. Suppose 5% of 20 calls per second are cancelled.
  With a release after one hour they take 3,600 places and as many reservations, and a
  limit of 1,000 open calls is full after 17 minutes, for every caller. With a release
  after five minutes they take 300.
- Whether a provider bills a cancelled call, and for how much, is between you and the
  provider. AIPlex cannot tell. Compare the estimate with your invoice.

### Replicas that stop in the middle of a call

Every replica signs its dispatches and shows every 15 seconds that it is running. When
a replica is killed or loses its node, the others notice after 60 to 75 seconds, and
its open calls become `unknown` with the reason `replica_lost` in the next recovery
pass. They are then visible to `aiplex quota unknown`, the metrics and the settings
above. Two things are lost with the replica: the text that it had already streamed, so an
estimate covers only the input, and the call's record in the usage ledger, which is written
when a call ends. A replica that is shut down in the normal way gives open calls time to finish
([graceful shutdown](production-qualification.md#graceful-shutdown-and-drain)), and
books those it has to cut off before it stops.

A replica that had only lost its connection to the database reports its calls after
all. A final usage report then settles the call. If there is none, the reason and the
usage that the replica saw replace the assumption, and the time since the call became
`unknown` goes on.

Inspect a caller-owned attempt, or an administratively visible tenant attempt:

```sh
aiplex quota attempt attempt-<opaque-id>
# Equivalent API: GET /api/v1/quota/attempts/{attempt-id}
```

The SDK exposes `GetQuotaAttempt`. Reads preserve both human and agent ownership
boundaries. [Quota administration](quotaplex-administration.md) now provides scoped inspection,
policy validation/export, audited loans and reviewed reconciliation. Corrections
require exact state/digest/model proof and settle at original prices while
preserving original evidence. There is no arbitrary repricing or quarantine-clear
endpoint. A corrected attempt does not reopen its binding generation.

## Deployment gates

Verify real provider limits/prices, identity refresh, required grants, endpoint
coverage, shared-store permissions, recovery lag, unknown-hold alerts and restore
behavior before enabling a path. The local tests exercise mechanisms and native
protocol fixtures; they do not prove live billing equivalence or deployed routing.
Minimum-throughput guarantees, native capacity reservation,
preemption, remote admission RPC, direct-route interception and additional
specialized model/tool/agent adapters remain explicit work.

## Membership, configuration and administration mechanisms

[Signed membership authority](membership-authority.md) can supply complete, expanded
source-qualified principal and actor snapshots independently of JWT group claims.
Configure `membership_authority` with its pinned HTTP signing keys, allowed sources,
endpoint, host identity reference and optional bounded cache. Resolver failure does
not fall back to claims. This custom authority protocol does not install a native
Google/Entra/AWS directory synchronizer or grant new execution scopes.

`administration.allow_self_approval` is operator policy, default false. The Console
module exposes policy/inventory inspection, reviewed draft export, loans and
reconciliation. Mutations retain stable operation IDs after uncertain responses;
browser-unsafe integers require the exact CLI/API path instead of rounding.

The optional `scheduling` array binds a `SchedulerConfig` to exact resource, operation
and selected payer routes. The host derives flow identity after funding eligibility
resolution; callers cannot select protected partitions. Queue selection, capacity
credit debit and ordinary quota admission commit atomically. Dispatch still rechecks
current grants, membership and capacity evidence before claiming once.

Each entry includes `config`, `routes`, optional `poll_interval` (default 100ms) and
`expected_digest` for evidence renewal. Routes contain `resource_id`, `operation_id`,
optional `payer_id` and `flow_id`; overlapping routes fail startup. Queue `max_wait`
bounds how long managed requests wait. Cancellation aborts only definitely
undispatched holds. The scheduler inventory exposes the previous scheduler digest.
Evidence renewal and quantity-only quota revisions preserve queue history and spent
credits; changes to funding eligibility, flow mapping or capacity structure require
explicit migration. Protected admission credits are not upstream reserved capacity,
stream token pacing or a minimum decode-throughput guarantee.

Every call of a pool changes the same queue record, and each replica admits one call of
a pool at a time. That bounds the rate of a pool: in a [local load
test](production-qualification.md#calls-that-share-one-budget) with four replicas, all
calls ran at 8 calls per second, and 80% of them at 16 calls per second. Measure your
own rate before you put a busy route behind a scheduler. Routes without one are not
affected.

[Production qualification](production-qualification.md) includes real-emulator CI,
reference benchmarks and exact local billing-evidence comparison.

## Native cloud-agent exchanges

The native Google Runtime, Bedrock/AgentCore, Foundry and Copilot invoker uses the
same acknowledged execution lifecycle under an explicit `request-count` binding.
Set plane `a2aplex`, exact connection `resource_id`, native invocation
`operation_id` and provider identifier. The profile maps `requests`; it does not
accept token estimates for the opaque agent. Scope, saved target/governance/network
records and independent caller/actor memberships are rechecked before dispatch.
AWS credential acquisition and signing-account attestation occur after admission.

HTTP exchange completion settles one request. Native binary/SSE data streams
without transformation; the bounded transport tail/EOF waits for acknowledgement.
This is transport finality, not a guarantee that every earlier native business
final event is withheld or that an upstream background job is complete. Truncated
or cancelled exchanges retain unknown exposure. Controlled sessions separate
different actors delegated by the same human; legacy unprotected session
namespaces remain compatible.
