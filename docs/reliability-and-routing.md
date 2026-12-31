# Reliability and routing

An [access point](access-points.md) model can be served by more than one
backend. AIPlex then retries a failed request on the same backend, falls over
to the next backend, keeps a circuit breaker per backend, can choose the
cheapest backend first, and can answer an exact repeat of an earlier request
from a response cache. This page states the safety rules exactly, what each
setting does, what is recorded, and the limits. Read the
[limits](#limits-and-what-has-not-been-validated) before relying on it.

A model entry that has only `surface_ref` and `native_model` is not routed: it
has no retries, fallback or cache. It has a circuit breaker, set for the whole
process ([models with one backend](#models-with-one-backend)). Routing applies to
a model with a `backends` list, a `routing` block or a `cache` block.

## Preview a route before deployment

An administrator can check a model without sending a prompt. Try the two
backends of the local mock model.

```bash
aiplex dev --detach --quota-tariff
eval "$(aiplex dev env)"
aiplex access-points simulate local --model mock-gpt-ha --expect eligible -o json
```

On a fresh stack, both `local-models` and `local-models-b` should match
`dev-team-daily`. Each comparison price is USD 1.05 for the default weights
of three million input tokens and one million output tokens. AIPlex sends
no traffic to either backend and reserves no funds.

| If you see | What to check |
| --- | --- |
| One backend is blocked but the result is `eligible` | The route still reaches a backend that passed. Review each `decision` before relying on failover. [Test a draft rule on both backends](access-policies.md#check-a-draft-against-both-model-backends). |
| `code` | The `X-Aiplex-Error-Code` that a call gets from this backend, for example `QUOTA_COVERAGE_UNAVAILABLE` when no quota binding names the model. See [what the codes mean](access-points.md#admission-is-not-a-grant). |
| `Not reached` in the explanation | An earlier backend refuses the call with an error that does not [move to the next backend](#safety-rules), so the route ends there. Fix the earlier backend first. |
| `reason: excluded_price_unknown` | The route requires a comparable price. Check the model and surface price selectors. A known price in another currency also falls outside the comparison. |
| `breaker: half_open` | A live call must test the recovering backend. The preview leaves that probe available. Breakers belong to the answering replica. |
| `budget_known: false` | A preceding check stopped evaluation, or budget selection was inconclusive. An empty list in this case says nothing about coverage. |
| `reason: dynamic` | Weights or prompt affinity choose the live order. The preview shows candidates in configuration order, with any price exclusions last. |

The preview takes the first wire that every backend of the alias serves and
builds its smallest request, once plain and once streaming. It passes both
through the checks a call has to pass before anything is reserved or sent: the
access point, grants, access policies, the quota binding with its provider
limits, and the matching budgets. These are the checks of a live call, not a
copy of them. A call they refuse is `blocked` here with the same code. Many
clients stream by default, so a backend whose streaming operation is installed
but not covered is blocked too.

`eligible` is not a promise that the next call succeeds. The preview can't know
what is left of budgets, rates and concurrency, or whether credentials, hooks,
capacity and the provider work. It doesn't check the approved process that a
Business AI Code call can need. It uses the signed-in caller, so another
person's grants need their own check. Other operations of the alias, such as a
stateful follow-up, can have other grants and policies: compare `operation`. If
no representative request can be built, the result is `uncertain`. The preview
covers model aliases, not tools or agents.

A simulation never creates an approval or records model usage. Control-plane
auditing records the `simulate` action.

## Configuration

```yaml
id: ide
caller_kinds: [user, agent]
models:
  - name: gpt                       # what callers send as "model"
    backends:                       # tried in this order (strategy priority)
      - {surface_ref: openai, native_model: gpt-4o-mini}
      - {surface_ref: azure-east, native_model: gpt-4o-mini, priority: 1}
    routing:
      strategy: priority            # priority (default) | weighted | lowest_cost
      retry: {}                     # same-backend retries: off unless present
      fallback: {}                  # moving to the next backend: on by default
      breaker: {failure_threshold: 5, open_ms: 30000}
      deadline_ms: 30000
    cache: {ttl: 10m}               # exact-match response cache: off unless present
```

`aiplex access-points create` builds the common cases from flags:

```bash
aiplex access-points create ide \
  --backend gpt=openai:gpt-4o-mini --backend gpt=azure-east:gpt-4o-mini \
  --retry gpt --cache gpt=10m
aiplex access-points routing ide          # live breaker state (operators)
aiplex access-points purge-cache ide      # drop cached answers (admins)
```

### `backends`

| Field | Default | Meaning |
| --- | --- | --- |
| `surface_ref` | required | A saved model surface of the tenant. |
| `native_model` | required | The model the surface is asked for. It may differ per backend; only the model name in the request is rewritten. |
| `bridge` | none | Optional cross-protocol bridge for this backend (`genai-to-anthropic`, `openai-chat-to-anthropic`, `anthropic-to-openai-chat`, or `anthropic-to-genai`). Lets mixed-protocol backends share one routed model when their effective client wires intersect. |
| `weight` | 1 | Share of first attempts under `weighted` (0 to 1000; 0 means only ever a fallback). At least one backend needs a weight above 0. |
| `priority` | 0 | Order under `priority` (lower first; list order within a priority) and tie-break under `lowest_cost`. |

At most 8 backends; a backend (surface and native model, plus optional `bridge`) may be listed once.
A model uses either `surface_ref`/`native_model` or `backends`, not both.

**Backends must share a common client wire protocol after optional per-backend bridging.** Unbridged backends serve their native wire protocol; bridged backends serve the bridge's source wire protocol (`anthropic-messages`, `openai-chat-completions`, or `google-genai`) when the backend's surface speaks the bridge's target wire protocol. When the access point is saved, AIPlex intersects the effective served client wires across all backends (and checks that each bridged backend's source wire sits in that common set); a backend that leaves the intersection empty or targets an incompatible surface is refused with a message that names it and both wire lists, for example:

```text
model "gpt" backend 2 (emb/m) serves openai-embeddings, but backend 1 (a/m) serves openai-chat-completions: every backend of a model must speak the same client wire protocols natively (AIPlex does not translate between protocols)
```

### `routing`

| Field | Default | Meaning |
| --- | --- | --- |
| `strategy` | `priority` | `priority`, `weighted` (one weighted random pick first, then the others in priority order) or `lowest_cost` (below). |
| `retry` | absent: no retries | Present (even `{}`): retries on the same backend with the defaults below. |
| `retry.max_attempts` | 2 | Attempts per backend, the first included (1 to 5). |
| `retry.on` | `connect_error, rate_limited, overloaded, unavailable` | Outcome classes retried. May add `server_error` (500), `bad_gateway` (502), `gateway_timeout` (504), `request_timeout` (408). |
| `retry.base_backoff_ms`, `retry.max_backoff_ms` | 200, 2000 | Exponential backoff from the base, capped, with equal jitter (half fixed, half random). |
| `retry.max_retry_after_ms` | 5000 | The longest provider `Retry-After` AIPlex will wait for on the same backend (below). |
| `fallback.disabled` | false | Only the first chosen backend is tried. |
| `fallback.on` | `connect_error, rate_limited, overloaded, unavailable, capacity_refused` | Outcome classes that move to the next backend. May add the opt-in retry classes. |
| `fallback.on_quota_denied` | `fail` | `next_backend` lets a QuotaPlex denial on one backend fall through to the next (below). |
| `fallback.on_rate_limited` | unset (follows `fallback.on`) | `fail` refuses upstream HTTP 429 instead of failing over (conflicts if `fallback.on` includes `rate_limited`); `next_backend` enables spillover failover across backends. |
| `breaker.failure_threshold`, `breaker.open_ms` | 5, 30000 | Consecutive failures that open a backend's breaker, and how long it stays open before one probe. `breaker.disabled: true` turns it off. |
| `lowest_cost.input_weight`, `lowest_cost.output_weight` | 3, 1 | Weighting of input and output token rates. |
| `lowest_cost.require_price` | false | Exclude backends whose price is unknown instead of trying them last. |
| `affinity.mode` | none | Set to `"prefix_hash"` for stateless prompt-cache stickiness using HRW Rendezvous ordering over `EffectiveWeight()`. |
| `affinity.max_prefix_bytes` | 4096 | Byte cap over canonical prompt-bearing JSON keys (`system`, `systemInstruction`, `instructions`, `tools`, `messages`, `contents`, `input`, `prompt`, etc.) up to `65536`. Zero prompt bytes are retained in memory or logs. |
| `deadline_ms` | 30000 | From the start of the exchange, the time within which a retry or fallback may still start (at most 10 minutes). Further bounded by the caller's own context. It never cuts an attempt that is already running. That attempt ends at the [limits of the connections file](connected-plexes.md#time-limits-for-upstream-calls) or at the gateway's stream duration. |

An omitted `on` list selects the defaults. Set `retry.on: []` to disable
same-backend retries or `fallback.on: []` to clear the fallback classes.
The explicit `on_rate_limited` and `on_quota_denied` settings still apply.
AIPlex preserves empty lists when saving the access point. If an older client
dropped an empty list, reapply it after upgrading.

### Prefix-hash affinity (`routing.affinity`)

Setting `routing.affinity.mode: "prefix_hash"` steers repeated requests that share the same prompt prefix (for example, large system prompts, tool catalogs, or conversation history prefixes) toward the same healthy backend to maximize upstream prompt-cache reuse:

- **Stateless and content-free (`pkg/routing/order.go`)**: `PrefixHash` hashes up to `max_prefix_bytes` (default `4096`, max `65536`) across prompt-bearing JSON keys (`system`, `systemInstruction`, `system_instruction`, `instructions`, `tools`, `tool_choice`, `toolConfig`, `tool_config`, `messages`, `contents`, `input`, `prompt`, `prefix`, `suffix`), ignoring `model`, `stream`, `stream_options`, `aicode`, and `entitlement`. Only the SHA-256 hash (`"aiplex.prefix.v1\x00"`) enters Rendezvous (HRW) ordering (`"aiplex.hrw.v1\x00"`), retaining zero prompt bytes.
- **Circuit-breaker failover and mixed-protocol compatibility**: `OrderWithAffinity` preserves HRW order across weighted/positive-weight candidates (recording `affinity_prefix` on the primary choice and `affinity_fallback` on subsequent candidates), respects `lowest_cost.require_price` exclusions, and keeps `weight: 0` backups last. When the top-affinity backend's circuit breaker opens or a pre-commit error triggers retry/fallback, traffic shifts automatically to the next healthy backend—even when that backup uses a per-backend `bridge` (`anthropic-to-openai-chat` or `anthropic-to-genai`).

Unknown fields are refused at every level.

## Safety rules

The gateway decides whether an attempt may be replayed when it writes its
status, before any byte of that attempt reaches the caller. For a retryable
failure it **holds back** the status, headers and up to 1 MiB of body until
it knows which attempt will answer. For a success or terminal failure,
`routeWriter` commits the response and begins forwarding it. **A success
status from the provider rules out all retries and failover.** The caller
gets that status with the first body byte. If the answer breaks before it,
the caller gets a [`502` or `504`](access-points.md#response-headers) and
the exchange ends there, because the provider has begun to answer.

The breaker uses the delivery outcome when the attempt ends. If a provider
drops a stream after its first byte, the current caller keeps the partial
answer, which [ends with an error](access-points.md#response-headers), and
the next caller may use a different backend. A short write or failed
flush stops delivery immediately. A caller disconnect leaves the failure
count unchanged and releases a half-open probe.

After a success status, these endings count as `stream_aborted`: a read error,
the time limit of the whole call, an error event of the provider and, under
quota, a stream that ends without the last event of its protocol. Without
quota such an end leaves the outcome `ok`, because a server that nobody
meters may never send that event; the ledger still records the usage as
incomplete. Missing usage is no failure of the backend, and neither is an
answer that AIPlex refuses because it is too large or contradicts itself.
An error of the provider counts by its status, also when its text breaks off.

A call under quota is classified by what the backend did, like any other. Its
quota attempt can end as unknown ([quota per
attempt](#grants-quota-and-capacity-per-attempt)), but that does not turn a
provider's `5xx` or a time limit into `refused`: the breaker counts the failure,
and `retry.on` and `fallback.on` apply to it.

A WebSocket session has one attempt, because the caller's upgrade comes before the
connection to the provider. Its outcome is what became of that connection:
`connect_error`, `transport_error`, the class of the status with which the provider
refused the session, or `ok`. A session that AIPlex refuses after the upgrade and
before that connection is `not_granted`, `capacity_refused` or `refused`. How an open
session ends changes neither the outcome nor the [breaker](#circuit-breakers).

| Outcome class | What it is | Same-backend retry | Next backend | Breaker |
| --- | --- | --- | --- | --- |
| `connect_error` | The connection to the provider could not be established, or not within the connect or TLS limit, so no request byte was written (proven: the transport failed before a connection was obtained). | Default | Default | Failure |
| `rate_limited` | Upstream 429. | Default | Default | Failure |
| `overloaded` | Upstream 529 (Anthropic's overloaded status). | Default | Default | Failure |
| `unavailable` | Upstream 503. | Default | Default | Failure |
| `server_error` | Upstream 500. | Opt-in | Opt-in | Failure |
| `bad_gateway` | Upstream 502. | Opt-in | Opt-in | Failure |
| `gateway_timeout` | Upstream 504. | Opt-in | Opt-in | Failure |
| `request_timeout` | Upstream 408. | Opt-in | Opt-in | Failure |
| `transport_error` | The request was sent (or may have been), then the connection failed or a [time limit](connected-plexes.md#time-limits-for-upstream-calls) ended before the response head was read. | Never | Never | Failure |
| `stream_aborted` | An answer with a success status, streamed or not, failed after its response head: it broke off, the time limit of the whole call ended, or the provider reported an error inside its stream. | Never | Never | Failure |
| `client_disconnected` | The caller canceled an in-flight request, reached its own deadline or stopped accepting the answer. | Never | Never | No effect |
| `upstream_error` | Any other upstream status (400, 401, 403, 404, 422, ...). | Never | Never | No effect |
| `capacity_refused` | AIPlex's [capacity gate](model-providers.md#capacity-policy) refused the backend (`CAPACITY_COOLDOWN`, `CAPACITY_SHED`). The provider was not called. | Never | Default | No effect |
| `quota_denied` | QuotaPlex refused admission (`QUOTA_*`, 429 or 403). The provider was not called. | Never | Only with `on_quota_denied: next_backend` | No effect |
| `not_granted` | The caller lacks the model or surface grant of this backend. The provider was not called. | Never | Skipped (always) | No effect |
| `breaker_open` | The backend's breaker is open. Not called. | — | Skipped (always) | — |
| `refused` | Any other AIPlex refusal: a hook denial, a body the surface refuses, an ownership check, an observation or settlement failure after the provider answered. | Never | Never | No effect |
| `body_mismatch` | Only when a payload cannot retain a canonical post-hook client body and the fallback backend requires an incompatible non-model body rewrite relative to attempt 1 (see [hooks](#request-and-response-hooks)). Not called. | Never | Skipped | No effect |
| `backend_unavailable` | The backend's surface could not be read, or `require_price` excluded it. Not called. | — | Skipped | — |
| `deadline_exceeded` | The deadline passed before the next attempt could start. | — | — | — |

The defaults retry only signals that say the request was not executed (no
connection, 429, 503, 529). Retrying 500, 502, 504 or 408 is opt-in because the
provider may already have run the request.

**Stateful requests never fall over to a different backend**, and are retried
on the same backend only after a `connect_error` (provably unsent). A request is
stateful when:

- the operation catalogue marks it stateful or it is a WebSocket session: the
  operation tables in `pkg/modelapi` mark Responses API create, retrieve,
  cancel and delete (OpenAI, Azure OpenAI, Vertex), batches (OpenAI, Anthropic
  Message Batches, Gemini, Vertex), files (OpenAI), cached contents (Gemini,
  Vertex), Interactions, long-running prediction operations, tuning jobs, and
  the WebSocket sessions (OpenAI Realtime, Responses WebSocket mode, Gemini and
  Vertex Live); or
- the body continues or creates provider-held state: `previous_response_id`,
  `conversation`, `cachedContent`/`cached_content`, `container`,
  `previous_interaction_id`, or a Responses request without `store: false`
  (Responses are stored by default).

A follow-up that names a stored response or cached content goes only to the
backend whose surface owns it (the ownership record AIPlex keeps when the
resource was created). Batches, files and other resource routes are not routed
at all: they keep using the existing access-point resource handlers.

A stateful request may still skip a backend it was never sent to
(`not_granted`, `breaker_open`), but once one backend has been asked, no other
is.

### Retry-After

A provider's `Retry-After` (seconds or an HTTP date) or `Retry-After-Ms` is
honoured, never shortened: the retry waits at least the hint (or the backoff,
if longer). A hint above `retry.max_retry_after_ms`, or a wait that would not
leave the retry inside the deadline, means "do not retry here": AIPlex moves to
the next backend at once, or ends the exchange. The hint is recorded on the
attempt (`retry_after_ms`). AIPlex caps the recorded hint at 24 hours,
including numeric overflow. A value above that ceiling always rules out a
same-backend retry. If a held error exceeds 1 MiB, the gateway replaces its
body with a bounded error and preserves both `Retry-After` and
`Retry-After-Ms` when present.

One parser reads these headers everywhere in AIPlex (`pkg/retry`): routing, the
provider-limit observations, the egress proxy's client and the Go SDK. It
accepts delay-seconds (fractions included) and HTTP-dates, caps the result at
24 hours, and treats an empty, negative, NaN or unparseable value as absent,
never as "retry now". Responses that AIPlex writes carry whole seconds, rounded
up. The same package holds the backoff schedule above and the bounded retry
loop used for tool transport retries.

### Idempotency and double billing

Model generation is not idempotent for billing. A retried or failed-over request
**may be billed twice** by providers if the first attempt actually ran, for
example when a 503 or a timeout came back after generation started. The
defaults limit retries to "not executed" signals, but a provider can still have
done work before answering 429, 503 or 529.

AIPlex sends no idempotency key to any provider, and **never forwards a
caller's `Idempotency-Key` to any provider**. Provider documentation as of 2026-11-10:

- OpenAI: the API reference documents no idempotency header for Chat
  Completions or Responses, and the official Python SDK leaves its idempotency
  header unset (`_idempotency_header = None` in `openai/_base_client.py`; the
  OpenAI client does not override it). See
  <https://github.com/openai/openai-python/blob/main/src/openai/_base_client.py>.
- Anthropic: the errors page (<https://platform.claude.com/docs/en/api/errors>)
  documents 429, 500, 504 and 529 and SDK retries, and no idempotency key; the
  official Python SDK leaves its idempotency header unset.
- Amazon Bedrock Runtime: `InvokeModel` (and `Converse`) take no client request
  token
  (<https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_InvokeModel.html>);
  tokens exist only on control-plane and asynchronous operations such as
  `StartAsyncInvoke`.
- Gemini API: no idempotency or client-token parameter is documented for
  `generateContent` (<https://ai.google.dev/api/generate-content>); the
  response carries a `responseId` only.

The caller's `Idempotency-Key` keeps its existing meaning: it is QuotaPlex's
attempt identity. A retry on the same backend uses a key derived from it
(`aiplex-retry-` and a hash of the key, backend and attempt number), so each
retry is a new quota attempt while a client that replays the whole exchange
with the same key still maps onto the same attempts. A fallback to another
backend is a different quota attempt because the attempt identity includes the
surface.

## Circuit breakers

Each backend of each access-point model has a breaker (keyed by tenant, access
point, model name, surface and native model). After `failure_threshold`
consecutive breaker failures (table above) it opens: the backend is skipped
(`breaker_open`) for `open_ms`. Then exactly one request at a time is let
through as a probe (`half_open`); success closes the breaker, failure reopens
it. An outcome that is not the backend's fault (a refusal by AIPlex, a client
error, a skip) does not count either way.

A WebSocket session tells the breaker only whether the provider opened it, and at that
moment. As the probe, an opened session closes the breaker. Otherwise it makes up for
sessions that did not open, but not for calls that failed, because the model has not
answered yet.

A breaker that opens between attempts can stop a retry. The last dispatched
outcome still determines whether the request may move to another backend.
For example, with `retry: {}`, `fallback.disabled: true` and a failure threshold
of one, a 503 opens the breaker and AIPlex returns that 503 to the caller.

**Breakers are in memory, per API process, by default.** Replicas do not share
them unless `AIPLEX_BREAKER_BACKEND=store` is set (see below). With the default
`memory`, a restart closes every breaker. With `store`, a restarted replica opens
again from a stored deadline that has not passed yet, but its failure counts
start at zero. When every backend is skipped, the caller gets 503
`NO_BACKEND_AVAILABLE` in the caller's protocol. Its `Retry-After` is the time
until the first of the skipped breakers lets a probe through, in whole seconds
rounded up, and `1` when a probe is under way or no breaker was the reason.

`GET /api/v1/access-points/{id}/routing` (operators; CLI `aiplex access-points
routing <id>`) shows each backend's state, consecutive failures, when it will
half-open, and its last eight outcomes, for the process that answered.

### Shared circuit breakers

`AIPLEX_BREAKER_BACKEND` (default `memory`) decides who learns that a breaker
opened. With `store`, a replica that opens a breaker, for a routed backend or a
single-backend model, writes the time the breaker stays open until to the SQL
store (table `aiplex_breaker_states`). Before each breaker-guarded attempt, the
other replicas read that row and refuse until then, without sending their own
failures first. The store is PostgreSQL or SQLite only. The API does not start
with `store` on the memory or Firestore storage backends.

What is shared and what is not:

- Only the open deadline is shared. Failure counts and half-open probes stay per
  replica. Each replica sends its own probe after the cooldown, so a recovering
  provider sees one probe per replica, not one for the deployment.
- A successful probe closes that replica's breaker and deletes the row, so
  replicas that have not read the row yet do not open from it. For a model with
  one backend the response head of the probe is enough; if its answer then breaks
  off, the replica writes a new row. A replica that
  already took the deadline stays open until its own deadline (at most the
  policy's longest cooldown) and then sends its own probe. If the delete is lost,
  a replica that had not read the row can still open until the old deadline.
- Replicas compare the deadline with their own clocks.
- A row keeps a backend off for at most the policy's longest cooldown, counted
  from the first time that replica reads the row. Later reads of the same row do
  not extend it. Without this limit a bad clock or a bad write could keep a
  backend off for ever, because no replica would probe it.
- Rows are deleted when they are closed and swept an hour after their deadline.
- Each attempt costs one primary-key read in the database. The added latency
  was not measured.
- The store call has a 250 ms bound. A slow or failing store is counted in
  `aiplex_routing_breaker_shared_fallbacks_total` with reason `timeout` or
  `store_error`, and the replica uses its own breaker. After a timeout or error
  the replica makes no store calls for 5 s. The replica never treats a backend as
  healthy because the store is down. The breaker is not a security control.
- The routing admin view and route simulation show the state of the replica that
  answered, not the shared state.
- The response cache stays per replica.

Not validated under load, with clock skew, or in a real cluster. The PostgreSQL
tests run only with `AIPLEX_TEST_POSTGRES_DSN` set.

### Models with one backend

A model with only `surface_ref` and `native_model` has no other backend to move
to. During an outage of its provider every call would still take a quota
reservation and a place among the caller's open calls, be sent, and fail. Its
breaker refuses those calls early instead. It has the same key as a routed
backend's (tenant, access point, model name, surface and native model), and its
settings apply to the whole process:

| Setting | Default | What |
| --- | --- | --- |
| `AIPLEX_UPSTREAM_BREAKER_FAILURES` | `5` | Consecutive failures of the provider that open the breaker, at most 1000. `0` turns it off. |
| `AIPLEX_UPSTREAM_BREAKER_COOLDOWN` | `30s` | How long it stays open before one probe is let through, `1s` to `1h`. |
| `AIPLEX_UPSTREAM_BREAKER_MAX_COOLDOWN` | `1m`, or the cooldown if that is longer | Each probe that fails doubles the time, up to this, which is at least the cooldown and at most `1h`. Set it to the cooldown to keep the time fixed. |

These count as failures of the provider: its `500`, `502`, `503`, `504` and `529`; a
connection that could not be made, or that broke or reached a time limit before
the response head (`connect_error`, `transport_error`); and an answer with a
success status that broke off, reached the time limit of the whole call, or
carried an error event of the provider (`stream_aborted`). These do not count
either way: `429` and `408`, which say something about the caller's traffic that
the caller gets from the provider with its `Retry-After` (a [capacity
policy](model-providers.md#capacity-policy) acts on rate limits); any other `4xx`; a
caller that cancelled or left; a refusal of AIPlex (grant, access policy, quota,
capacity, hook); and an answer that AIPlex refused to deliver (too large, no
usage, contradicting itself). A `2xx` success sets the count back to zero. An opened
WebSocket session takes back only the [sessions that did not open](#circuit-breakers).

While the breaker is open, a call gets `503 NO_BACKEND_AVAILABLE` in the caller's
protocol with `Retry-After`, the time until the probe in whole seconds rounded up.
The refusal comes before the grants check, quota admission and the capacity gate,
so the call takes no reservation and no concurrency place, and nothing is sent. It
is recorded like the other refusals of an access point: one ledger record with
`error_class` `breaker_open` and `not_sent`, without a price, and it counts in
`aiplex.routing.breaker.refusals`. After the cooldown one call is sent as the
probe; others that arrive meanwhile are refused with `Retry-After: 1`. Its success
closes the breaker, and its failure opens it again for twice as long. The `2xx`
response head of an HTTP call is enough to close it, so the others do not wait
until a long answer has been streamed. If that answer breaks off before another
call has ended well, the probe has failed after all. A probe that AIPlex refuses
before sending, or whose caller leaves before the response head, decides nothing,
and the next call is the probe. Opening and closing are logged (a warning and an
information line naming the tenant, access point, model and surface), each at most
once a minute per breaker; `lines_left_out` counts the lines that were not written.

Limits:

- By default, like the breakers of routed models, it is per replica. With several
  replicas each one opens its own breaker, so up to five failed calls per replica
  reach the provider before all of them refuse, and each replica sends its own
  probes. With `AIPLEX_BREAKER_BACKEND=store` a replica that opens the breaker
  shares the deadline, see [shared circuit breakers](#shared-circuit-breakers).
  With the default `memory`, a restart closes it. With `store`, a restarted
  replica opens again from a stored deadline that has not passed yet, but its
  failure count starts at zero.
- A breaker belongs to one model of one access point. Two access points that use
  the same surface open separately.
- It counts consecutive failures. A provider that fails only some of the calls,
  one in two for example, does not open it.
- It is shared by every caller of the model on the access point. A caller whose
  requests make the provider answer `500` (a request the provider cannot handle)
  can open it for the others for a cooldown, as with routed models. Its own
  failed calls show in the ledger with the provider's status; set
  `AIPLEX_UPSTREAM_BREAKER_FAILURES=0` where one access point serves callers that
  must not affect each other this way.
- `GET /api/v1/access-points/{id}/routing` and the [preview](#preview-a-route-before-deployment)
  show routed models only, not the state of this breaker.
- It applies to calls through an access point. The direct routes under
  `/api/v1/llm` have none.

The breakers of routed models keep their own settings (`routing.breaker`): their
`open_ms` does not grow after a failed probe, and `429` and `408` count, because
another backend can take the call.

## `lowest_cost`

Backends are ordered by their configured price for the provider and model the
ledger would record: the estimated cost of `input_weight` million input tokens
plus `output_weight` million output tokens under the tenant's
[model prices](usage-ledger.md#prices) (default weighting 3:1). Ties keep the
priority order. A backend whose price is unknown is **never assumed cheap**: it
is tried after every priced backend, or excluded with `require_price: true`
(recorded as `backend_unavailable` with reason `excluded_price_unknown`).
The first priced backend in priority order sets the comparison currency.
Prices in other currencies follow the same rules as unknown prices.
When a follow-up names provider-held state, `require_price: true` still applies.
If the owner is excluded, AIPlex returns 503 `NO_BACKEND_AVAILABLE` without
contacting any backend. Breakers still apply. Each attempt
records why its backend was in the order (`reason`: `priority`,
`weighted_pick`, `weighted_fallback`, `lowest_cost`, `price_unknown`,
`price_other_currency`, `state_owner`).

## Grants, quota and capacity per attempt

Each attempt is one full pass through the managed model path for its backend,
so each attempt independently enforces:

- **Grants.** The caller needs the grants of the backend actually used
  (`llm:model:{model}` and `llm:surface:{surface}:{operation}`). A backend the
  caller is not granted is skipped (`not_granted`) without contacting it and
  the next one is tried. A caller is never served by a backend it lacks grants
  for. When no backend is granted, the refusal is the one the first backend
  would give (403 naming that backend's missing grants, the same message as for
  a single-backend model); other backends are not named.
- **Capacity admission.** A backend's capacity gate refusal falls over to the
  next backend by default (capacity is about the backend).
- **Quota lease (`surface`, `provider`, `model`).** QuotaPlex admits each
  attempt separately (the lease's target binds the backend's surface,
  provider, billing account, region, and model). A quota denial is **final by
  default**: quota rules mostly limit the caller (per principal, per access
  point, per tenant budgets), and trying another backend would only find another
  way around the caller's limit. Rules or budgets scoped by backend dimensions
  (`resource_id` / `members.surfaces`, `provider`, `billing_account`, `region`,
  or `members.model_prefixes` / `members.models`) can make a denial specific to
  one backend; set `fallback.on_quota_denied: next_backend` when failing over
  to an alternate backend (for example failing over from a `google-businessaicode`
  seat pool to a `google-vertex` PayGo surface). A failed attempt settles as
  before: a documented not-processed rejection (429 everywhere, 529 for
  Anthropic, and the other statuses listed under
  [provider rejections](model-providers.md#provider-rejections)) as one request
  with zero consumption, and a `connect_error` as **zero** (no request reached
  the provider). A 503 or any other failure after dispatch settles as uncertain,
  as it always has. Request-count quotas therefore see each attempt that was
  dispatched.
- **Credential.** Each backend's surface supplies its own credential.

### Strict routing invariants

1. **Request hooks once with union of backend policies:** Request hooks execute **once** before attempt 1 with the union of every backend surface's hook policies (`routedFirstAttempt`). Secondary attempts never skip another surface's hook rules and never invoke request hooks a second time.
2. **Independent admission per attempt:** Every attempt checks caller grants, the backend's capacity gate, and its own QuotaPlex admission lease (surface, provider, billing account, region, and model) before dispatching upstream.
3. **Zero failover after first byte:** Once `routeWriter` commits response headers or writes the first response byte to the caller, no retry or failover occurs.

## Request and response hooks

[Request hooks](request-hooks.md) run **once** per exchange, before attempt 1,
using the **union of every backend surface's hook policies** (scopes add, never
remove). For canonical JSON payloads (`canonical: true`), `routedFirstAttempt`
retains the **canonical post-request-hook client body (`canonicalOut`)**
alongside attempt 1's upstream-translated body:

- Secondary attempts (including cross-wire failover under
  `fallback.on_quota_denied: next_backend`, such as falling back from a
  `google-businessaicode` surface to a `google-vertex` PayGo backend, or from an
  unbridged backend to a `backends[].bridge` backend) read `canonicalOut` via
  `hookedClientBody()` and re-translate cleanly for their target wire, bridge,
  `native_model`, and surface parameters (`accessPointBackendRequest` ->
  `ClientGateway`). That preserves all request-hook redactions and mutations
  without raising spurious `body_mismatch` errors across differing surface wires.
- Only when a payload cannot preserve a canonical post-hook client representation
  (`canonical: false`) and a later backend would rewrite the request body beyond
  the model name relative to attempt 1 (for example adding
  `stream_options.include_usage` on one surface only) is that backend skipped
  with `body_mismatch` rather than sent an unhooked body.

Response hooks run once, on the response that is delivered. A held-back
failure is a provider error body, which hooks never inspect.

The order of checks for one routed exchange, with the other checks around it,
is in [request lifecycle](request-lifecycle.md#models).

## Response cache

Off unless the model has a `cache` block. **Exact match only**; there is no
semantic or similarity cache.

| Field | Default | Meaning |
| --- | --- | --- |
| `ttl` | required | A Go duration, 1s to 24h. |
| `scope` | `principal` | `principal`: an answer is only ever served to the principal whose request stored it. `access_point`: shared by every caller of the access point. |
| `max_entry_bytes` | 1048576 | The largest response kept (at most 4 MiB). |

**`scope: access_point` shares answers between callers.** One caller's
prompt-and-answer pair is returned to anyone who sends the same request through
the access point. Use it only for prompts that hold no personal or confidential
data, and never on an access point shared by people who must not see each
other's answers. It must be set explicitly.

The key is a SHA-256 over the tenant, the access point, the model name callers
use (not a backend's native name), the client wire protocol, the client path,
the scope (and the principal for `principal`), the request body **after request
hooks** in canonical form (sorted keys, no insignificant whitespace, the model
replaced by the access-point name), and the `anthropic-version` and
`anthropic-beta` headers. No request content is stored outside the cache entry
itself.

The lookup runs after identity, grants, capacity admission, the request hooks
and the quota lease, so a hit still passes all of them.

**What is cached.** Only a request that is:

- on OpenAI Chat Completions, Anthropic Messages, GenAI `generateContent`,
  Bedrock Converse or OpenAI embeddings (Responses API requests are stateful
  and always bypass);
- not streamed (`"stream": true`, a stream operation or a session bypasses);
- not stateful (above);
- free of per-user identifiers the provider must receive (`user`,
  `safety_identifier`, `metadata.user_id`);
- free of provider-executed tools (any tool that is not a caller-run function:
  web search, code execution, Gemini `googleSearch`, and so on);
- not sent with `Cache-Control: no-store` (bypass) or `no-cache` (no lookup,
  but the answer may be stored);

and whose response is a complete `200` JSON answer, within `max_entry_bytes`,
with **no tool or function call** anywhere in it (and no Anthropic
`pause_turn`). The provider's answer is stored as it came, before response
hooks; a response the response hooks deny is never stored, and on every hit the
response hooks run again for that caller.

**A hit** answers without calling a provider, with the stored status, body and
`Content-Type`. It:

- takes the quota lease and settles it as **one request and zero tokens**,
  with every money meter at zero (request-count limits and request-count
  [budgets](budgets.md) apply; token and cost quotas and budgets are not
  charged, even where a price book prices requests);
- is recorded as its own ledger record with `cache.status: hit`, `usage` all
  zero (the provider produced nothing for this exchange), the original usage in
  `cached_response_usage`, and cost `{"basis": "cached", "amount": "0"}`.
  Summaries count it in `cached_response_records`, never as provider usage or as
  unknown cost.

Every response of a cached model carries `X-AIPlex-Cache: hit`, `miss` or
`bypass`; the ledger's `cache.reason` says why a request bypassed
(`streaming`, `stateful`, `no_store`, `user_identifier`, `server_tools`,
`operation`, `size`, `no_principal`) or why a miss was not stored
(`not_stored_tool_calls`, `not_stored_size`, ...).

**Storage** is an in-memory LRU bounded to 64 MiB per API process, behind an
interface (`routing.CacheStore`). Replicas do not share it and a restart empties
it; there is no Redis or other shared store.
`POST /api/v1/access-points/{id}/cache/purge[?model=]` (admins; CLI
`aiplex access-points purge-cache`) empties the access point's entries in the
process that answers.

## Errors

When every attempt fails, the caller gets the **last upstream error** in the
provider's own shape (backends of one model speak the same protocol), or an
AIPlex refusal in the caller's protocol. Every routed response carries
`X-AIPlex-Attempts`: the number of attempts that were dispatched to a provider
(0 for a cache hit). An AIPlex refusal has `X-Should-Retry: true` only if no
attempt [reached a provider](access-points.md#response-headers). Responses never
name a backend; neither do error messages, except the existing missing-grant
explanation for the first backend.

## Recording

One [ledger record](usage-ledger.md) per exchange: the attempt whose response
the caller got. Its `provider`, `resource_id`, `model_id`, usage and cost are
that backend's. It adds:

| Field | Meaning |
| --- | --- |
| `attempts` | Every attempt in order: `surface_ref`, `native_model`, `outcome` (class above), `upstream_status`, `retry_after_ms`, `duration_ms`, `breaker_state` (when admitted), `reason`. No bodies. |
| `backend` | `{surface_ref, native_model}` that served (absent when none did). |
| `routing_strategy` | The strategy. |
| `cache` | `{status, reason, scope}` when the model has a cache. |
| `cached_response_usage` | On a hit, the original usage (not provider usage of this exchange). |

`started_at`, `finished_at` and `latency_ms` cover the whole exchange, including
the wait before AIPlex delivers a held error if a retry cannot run. **Usage
of failed attempts that the provider billed is unknowable**: a provider that ran
a request and then answered 503, or was cut off, reports no usage to AIPlex, so
it is in no record. The record shows such attempts as failures; it cannot say
what they cost.

A caller reading its own records (not an admin) sees attempts with their order,
outcomes and timings, but backends are numbered (`backend-1`, ...) instead of
named.

Traces: the record's `span_id` is an INTERNAL span `aiplex.route {model}`
covering the exchange. Each attempt that reached the managed path has its own
CLIENT span under it, with `aiplex.routing.attempt`, `aiplex.routing.outcome`,
`aiplex.routing.backend`, `aiplex.routing.breaker_state` and
`aiplex.routing.retry_after_ms`. Metrics `aiplex.routing.attempts`,
`aiplex.routing.retries`, `aiplex.routing.fallbacks`,
`aiplex.routing.breaker.transitions`, `aiplex.routing.breakers` and
`aiplex.cache.lookups` carry outcome classes, breaker states and cache results
only. See [observability](observability.md#routing-and-the-response-cache).

## Tools

For MCP tools there is no fallback and no cache. AIPlex sends a request once
more (after 100 ms) when its transport failed (no HTTP response was read) for:

- `tools/list` (it only reads);
- `tools/call` of a tool whose gateway-observed MCP annotation `readOnlyHint`
  is `true` (the same observation the connection `read_only` policy uses).

Every other call, any HTTP status and any JSON-RPC error is never retried. A
tool's `idempotentHint` is not consulted. The access point answers
`initialize` itself; nothing is sent upstream for it, so there is nothing to
retry.

## Trying it locally

`aiplex dev` starts a second mock provider (its URL is printed as `Mock B`;
its replies start with `[b]`) and, with the mock provider, a surface
`local-models-b` on it serving `mock-gpt` (on no access point; with `--quota`
it is bound like `local-models`), so `mock-gpt` can be routed across
`local-models` and `local-models-b`. Both mocks fail on demand when the model name
contains `fault` and dash-separated options:

| Option | Effect |
| --- | --- |
| `s<status>` | Answer with this status (default 503). |
| `n<count>` | Fail only the first `count` requests for this model name and path. |
| `ra<seconds>` | Send `Retry-After`. |
| `d<ms>` | Wait before answering. |
| `dropbefore` | Close the connection without a response (a `transport_error`). |
| `dropafter` | Answer 200 `text/event-stream`, send one event, then close. |

For example a surface on the first mock listing `gpt-fault-s503-n1` and a
surface on Mock B listing `gpt`, as two backends of one model, show a fallback;
`gpt-fault-s503-n1` alone with `routing.retry` shows a retry. The e2e test
`tests/e2e/routing_test.go` drives each case.

## Limits and what has not been validated

- Performance and added latency have not been measured.
- Breakers and the cache are per process and in memory. This includes the
  breakers of [models with one backend](#models-with-one-backend).
- The behaviour has been tested against the local mock providers and in unit
  tests, not against real providers' failure modes. Whether a given provider
  billed a request it answered with 429, 503 or 529 is the provider's to say.
- Quota denials and cross-wire `fallback.on_quota_denied: next_backend`
  retranslation (for example falling back from a `google-businessaicode` quota
  denial to a `google-vertex` backend using the retained canonical post-hook
  client body without `body_mismatch`) are exercised end to end against local
  mock providers and in-memory stores under `-race`
  (`tests/e2e/routing_quota_test.go`,
  `internal/api/workstream2_routing_fallback_test.go`). Falling through helps
  when the quota or budget rule narrows by backend dimensions (such as
  `members.surfaces`, `provider`, `billing_account`, `region`, or
  `members.models` / `members.model_prefixes`), whereas a caller-wide budget
  exhausts every backend equally. Live vendor quota rejections and PayGo
  failover were not called in CI.
- A held-back error body larger than 1 MiB is replaced by a short AIPlex error
  if it turns out to be the answer.
- The model name is rewritten in the body of OpenAI Chat, Responses,
  embeddings and Anthropic Messages, and in the path of GenAI and Bedrock;
  canonical JSON payloads retranslate cleanly across bridged and native wires via
  retained `canonicalOut`, while wires that relay a body verbatim (multipart
  uploads) cannot cross incompatible request rewrites (`body_mismatch`).
- Routing configuration is not part of the rendered gateway (Envoy) routes in
  `internal/deploy`; it is enforced by the API process.
- Mixed-protocol `backends[].bridge` routing and `routing.affinity.mode = "prefix_hash"`
  (including zero prompt-byte retention, `affinity_prefix`/`affinity_fallback` ordering,
  and circuit-breaker failover across bridged protocols) are tested against hermetic mock
  upstreams (`internal/api/wave2a_cohesion_test.go`, `pkg/routing/`); live vendor
  prompt-cache hit-ratio benchmarks were not run in CI.
