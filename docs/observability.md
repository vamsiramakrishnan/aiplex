# Observability (OpenTelemetry)

`aiplex-api` emits OpenTelemetry traces and metrics. Traces and metrics are
exported over OTLP only when you configure an endpoint; Prometheus text is served
at `GET /metrics` either way. The code is in [`pkg/telemetry`](../pkg/telemetry).
Span, attribute and metric names are constants there, most of them in
[`semconv.go`](../pkg/telemetry/semconv.go), and a test compares the metric tables
on this page with the instruments.

The GenAI and MCP semantic conventions that AIPlex follows have **Development**
status. Their names have changed between releases and will change again. AIPlex
records the revision it follows (the `open-telemetry/semantic-conventions-genai`
commit `e6658f14c9d9ea0760825f029cb82e7673f48fab` of 2026-11-06, and core
conventions v1.45.0 for HTTP and `error.type`). A rename is a change to that one
file, and it will be listed in the release notes. Dashboards built on these names
may need updating when that happens.

## What is emitted

| Signal | What |
| --- | --- |
| SERVER span | One per HTTP request. |
| CLIENT span | One per managed model, tool or agent exchange (the same exchanges the [usage ledger](usage-ledger.md) records). It is a child of the request's SERVER span. For a routed access-point model, one per attempt, under an INTERNAL `aiplex.route` span (see [below](#routing-and-the-response-cache)). |
| Trace context | `traceparent` and `tracestate` on upstream model, tool and agent requests, taken from the CLIENT span. |
| Ledger correlation | Every [usage record](usage-ledger.md) carries `trace_id` and `span_id`. For a managed record, `span_id` is the CLIENT span; for a routed access-point model, the `aiplex.route` span. |
| Log correlation | Every `request started` log line carries `trace_id`. API error bodies carry `trace_id`. |
| Failed upstream calls | One log line per model, tool or agent call that got no complete answer, with the phase and the time limit that ended it. See [failed upstream calls](#failed-upstream-calls). |
| Upstream warm-up | At start, one log line `upstream warm-up finished` with `identities`, `tokens_ready`, `origins`, `connections_ready` and `elapsed_ms`, and one warning for each identity (`tenant`, `identity`) or `origin` that failed. See [first calls of a new replica](high-availability.md#first-calls-of-a-new-replica). |
| Panics | One log line at level `error` with the message `recovered from panic`, the request id, the panic and its stack. The caller gets `500 INTERNAL`, or a broken transfer if the response had begun. |
| Metrics | Request and exchange durations, token counters, cost, unknown cost and usage, quota denials and errors. See [metrics](#metrics). |

When export is off, trace and span identifiers are still generated. Ledger
records, logs and error bodies therefore correlate without a collector. Nothing
is sent anywhere.

### SERVER span

The span name is `{method} {route}`, where the route is the mounted route
pattern, for example `POST /ap/{apid}/*` or `GET /api/v1/usage/records`. When no
route matched, the name is `{method}` only. The raw path and the query string are
never recorded, because a query string can carry a key.

| Attribute | Value |
| --- | --- |
| `http.request.method` | The method, or `_OTHER` for a non-standard one. |
| `http.route` | The route pattern. |
| `http.response.status_code` | The status sent to the caller. Absent when the caller left before an answer. |
| `error.type` | The status code when it is 5xx; the span status is then `Error`. `client_disconnected` when the caller left before an answer. |

### CLIENT span

The CLIENT span covers a managed exchange from admission to the end of the
upstream response. For a stream or a WebSocket session, it ends when the stream
or session ends. Its start and end are the ledger record's `started_at` and
`finished_at`.

A refused exchange (no grant, quota denial) still has a CLIENT span. Its
`aiplex.status` is `denied` and its `error.type` is set, so the ledger record's
`span_id` always points at a span. No upstream request was made in that case.

| Plane | Span name |
| --- | --- |
| Models | `{gen_ai.operation.name} {gen_ai.request.model}`, for example `chat gpt-4o-mini` or `generate_content gemini-2.5-flash`. |
| Tools (MCP) | `{mcp.method.name} {gen_ai.tool.name}`, for example `tools/call echo`, or `tools/list`. |
| Agents | `invoke_agent`. |

Attributes follow. **An unknown value is an absent attribute, never `0`.** A
token count that the provider did not report is not on the span. A reported zero
is `0`.

| Attribute | Value |
| --- | --- |
| `gen_ai.operation.name` | `chat`, `generate_content`, `embeddings`, `text_completion`, `realtime_inference`, `fetch_response`, `execute_tool` or `invoke_agent`. A native operation without a well-known value keeps its native ID (for example `models.countTokens`). |
| `gen_ai.provider.name` | `openai`, `anthropic`, `aws.bedrock`, `azure.ai.openai`, `gcp.gemini` or `gcp.vertex_ai`. Other providers keep AIPlex's provider ID (for example `openai-compatible`). Not set for MCP. |
| `gen_ai.request.model` | The model ID, set only when the surface recognised it. |
| `gen_ai.response.model` | The model version the provider reported. |
| `gen_ai.request.stream` | Model plane only: `true` for a streamed response. |
| `gen_ai.response.time_to_first_chunk` | Streamed model exchanges only: seconds from the start of the exchange to the first bytes written to the caller. |
| `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens`, `gen_ai.usage.cache_read.input_tokens`, `gen_ai.usage.cache_write.input_tokens`, `gen_ai.usage.reasoning.output_tokens` | The ledger record's normalized counters. `input_tokens` includes cached tokens, as in the ledger. |
| `mcp.method.name` | `tools/call` or `tools/list`. |
| `gen_ai.tool.name` | The upstream tool name. |
| `error.type` | The ledger `error_class` (for example `rate_limited`, `upstream_error`, `quota_budget_exhausted`), only when the status is not `ok`. The span status is then `Error`. |
| `aiplex.plane` | `llmplex`, `mcplex` or `a2aplex`. |
| `aiplex.operation` | The native operation ID. |
| `aiplex.provider` | AIPlex's own provider label. |
| `aiplex.resource.id` | The model surface, tool connection or agent connection. |
| `aiplex.access_point.id`, `aiplex.caller.kind` | Set when the exchange entered through an access point. |
| `aiplex.principal.id`, `aiplex.actor.id`, `aiplex.client.id` | The verified caller (canonical IDs only; no email or display name). |
| `aiplex.request.id` | The request ID. |
| `aiplex.status` | The ledger status: `ok`, `error`, `denied` or `unknown`. |
| `aiplex.response.status_code` | The HTTP status AIPlex sent to the caller. This is not necessarily the upstream's status. |
| `aiplex.streaming`, `aiplex.session` | Tool and agent planes: streamed response. Any plane: WebSocket session. |
| `aiplex.usage.total_tokens` | The ledger's total, when known. |
| `aiplex.usage.bound` | `lower_bound`, `ambiguous` or `partial` when the counters are not final. See [bounded usage](usage-ledger.md#bounded-usage). |
| `aiplex.usage.record_id` | The usage ledger record ID. |
| `aiplex.cost.basis` | `settled`, `estimated` or `unknown`. |
| `aiplex.cost.amount`, `aiplex.cost.currency` | The exact cost as a decimal string (for example `0.000014`) and its currency, only when the cost is known. |
| `aiplex.quota.attempt_id` | The QuotaPlex attempt. |
| `aiplex.quota.decision` | `denied` for a quota refusal; `admitted` when an attempt exists and quota did not refuse. |
| `aiplex.hooks.decision` | The exchange's [request-hook](request-hooks.md) decision (`deny`, `error`, `transform`, `allow` or `skipped`), when a hook ran. |
| `aiplex.hooks.count` | The number of hook runs on the exchange (both phases). |
| `aiplex.hooks.denied_rule` | The rule identifier of a denying hook (an operator-chosen identifier such as `private_key`, never the matched text). |
| `aiplex.hooks.fail_open_used` | `true` when a `fail_open` hook failed and the exchange continued without its decision. |
| `aiplex.tool_policy.decision` | `tool_policy_denied` or `tool_policy_error`, on a tool call a [policy rule](tool-policy-rules.md) refused. |
| `aiplex.tool_policy.rule` | The identifier of the rule that decided (an operator-chosen identifier, never arguments); absent for the default deny. |

The span ends after the cost is resolved (settlement or price), on the ledger's
background writer, with the exchange's own finish time. It can therefore arrive
at the collector slightly after the SERVER span.

### What is never recorded

Prompts, completions, system instructions, tool definitions, tool arguments and
tool results are never recorded. The opt-in content attributes of the conventions
(`gen_ai.input.messages`, `gen_ai.tool.call.arguments` and others) are not
implemented. `Authorization`, provider key headers (`x-api-key`,
`x-goog-api-key`, `api-key`), cookies, query strings and request bodies are
never recorded. Neither are email addresses or display names. Every attribute
comes from the finished usage ledger record or the route pattern, and the record
itself holds no payload.

Tests plant a secret in the prompt, the caller's token, the query string and a
provider key header, and fail if it appears in any exported span:
`internal/api/telemetry_spans_test.go` and `tests/e2e/telemetry_test.go`.
Request hooks add no content either: `internal/api/hooks_test.go` plants a marker
in a prompt and a tool argument and fails if it appears in a span, ledger record,
log line, metric label or error body, whether the hook masked it or denied it.

## Trace context

- A valid inbound W3C `traceparent` is continued, and its `tracestate` is kept.
  An invalid or absent one starts a new trace. Only W3C Trace Context is read;
  `baggage` is neither read nor forwarded.
- With the default sampler (`parentbased_always_on`), a caller's sampled flag
  is honoured. A caller can therefore ask for its requests to be sampled. Set
  `OTEL_TRACES_SAMPLER` (for example `parentbased_traceidratio` with
  `OTEL_TRACES_SAMPLER_ARG=0.1`) to bound that.
- **Upstream propagation is on by default.** Model providers, MCP servers and
  agent runtimes receive `traceparent` (and the caller's `tracestate`, if any)
  for the CLIENT span. A third-party provider therefore learns a random trace ID
  and span ID per request, and the caller's `tracestate` if one was sent. It
  learns nothing about the tenant or caller. The default is chosen so that
  traces continue into self-hosted models, MCP servers and agents.
  `AIPLEX_TRACE_PROPAGATE_UPSTREAM=false` turns it off; AIPlex then strips
  `traceparent` and `tracestate` from every upstream request. The ledger and
  telemetry are unchanged.
- MCP: for a managed `tools/call`, trace context goes in the HTTP headers and also in
  `params._meta.traceparent` (and `tracestate`), which the MCP specification reserves for
  OpenTelemetry trace context
  ([modelcontextprotocol.io/specification/draft/basic/index](https://modelcontextprotocol.io/specification/draft/basic/index),
  "General fields", `_meta`). The values are the exchange's CLIENT span, the same as the
  header. The edit changes only that `_meta` object: AIPlex splices text into the caller's
  JSON-RPC body and copies every other byte, so large integers, floats, escapes, key order and
  spacing are unchanged (tested with 30-digit integers, `1.0e+100`, surrogate pairs and a
  nested `_meta` inside arguments). A `traceparent` or `tracestate` the caller put in
  `_meta` is replaced; a caller's `baggage` is removed, because baggage is neither read nor
  forwarded. With `AIPLEX_TRACE_PROPAGATE_UPSTREAM=false` they are removed from `_meta`
  as they are from the headers. Other `_meta` keys (`progressToken`, `by_branch`, `sj_run`,
  and similar correlation fields) are preserved on both the direct
  `/api/v1/mcp/connections/{id}/invoke` path and the access-point `/ap/{id}/mcp` path for
  `tools/call` and `tools/list`. A `_meta` that is not a JSON object, or a duplicated key,
  is refused (`400` / JSON-RPC `-32602`).
- Tool credential configuration still refuses `traceparent` and `tracestate` as
  credential header names (`pkg/toolcredential`). That rule is about operator
  credential configuration and does not affect propagation.

## Harness telemetry received over OTLP

AIPlex has an OTLP/HTTP receiver, so a coding harness can report what it did to the usage
ledger. It is separate from AIPlex's own export above.

| Route | Content |
| --- | --- |
| `POST /otlp/v1/logs` | Log events. Recognized usage events become `source=reported` ledger records. |
| `POST /otlp/v1/metrics` | Accepted, counted, not recorded. |
| `POST /otlp/v1/traces` | Accepted, counted, not recorded. |

Set the harness's `OTEL_EXPORTER_OTLP_ENDPOINT` to `<AIPlex URL>/otlp` (the exporter appends
`/v1/logs`) and send the AIPlex token as `Authorization: Bearer` in
`OTEL_EXPORTER_OTLP_HEADERS`. Both `application/x-protobuf` and `application/json` work, with
or without `Content-Encoding: gzip`.

**Identity.** The sender is authenticated like any other caller. The route policy is
`authenticated, tenant-scoped`: any verified caller of the tenant may report its own
telemetry, and nothing else. Tenant, principal, client and caller kind (`agent`, `user` or
`client`) come from the verified token only. Resource and record attributes (`user.email`,
`user.account_uuid`, `organization.id`, `session.id`, anything named `aiplex.*`) are untrusted
labels: only the documented subset is stored as `reported_attributes`, and none of them can
change who the record belongs to. Development mode accepts an unauthenticated sender on its
loopback listener, like every other route, and its records have no principal.

**One source of truth.** Per-request log events are the only signal turned into records.
Metrics (cumulative or delta counters) and traces (Claude Code's `llm_request` spans) describe
the same requests, so storing them as well would count a request twice; they are accepted and
dropped. A harness that exports only metrics therefore produces no ledger records.
`aiplex connect --with-telemetry` enables logs.

**What is mapped** (from the harnesses' documentation; see
[harness onboarding](harness-onboarding.md#observed-with-real-clients) for what has
been observed with a real client):

| Harness | Event | Ledger record |
| --- | --- | --- |
| Claude Code | `claude_code.api_request` | `model`, `input_tokens` + `cache_read_tokens` + `cache_creation_tokens` as `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_creation_tokens` as `cache_write_tokens`, cost `cost_usd_micros` (exact) or `cost_usd` with basis `reported`, `duration_ms`, `session.id`, `client_request_id`, `request_id` (kept as an attribute), `prompt.id`, `query_source`, `speed`, `effort` |
| Claude Code | `claude_code.api_error` | A record with status `error`, `error_class` `upstream_error` (`rate_limited` for 429), `status_code`, `duration_ms`, no usage and unknown cost. The error text is never stored. |
| Codex | `codex.sse_event` with `event.kind=response.completed` | `model`, `input_token_count`, `output_token_count`, `cached_token_count` as cache read, `cache_write_token_count`, `reasoning_token_count`, `conversation.id` as the session. Codex exports no cost, and no duration is used (the `duration_ms` on that event is not a request latency). |
| Gemini CLI | `gemini_cli.api_response` | `model`, `input_token_count`, `output_token_count`, `cached_content_token_count` as cache read, `thoughts_token_count` as reasoning, `total_token_count`, `status_code`, `duration_ms`, `session.id`, `prompt_id`. `tool_token_count` is not mapped. |
| Gemini CLI | `gemini_cli.api_error` | A record with status `error`, as for Claude Code. |
| Antigravity | `antigravity.api_request`, `antigravity.api_response`, `antigravity.llm_request` | `model` (`model`, `gen_ai.response.model` or `gen_ai.request.model`), `input_token_count` / `input_tokens` / `gen_ai.usage.input_tokens`, `output_token_count` / `output_tokens` / `gen_ai.usage.output_tokens`, `cached_content_token_count` / `cache_read_tokens` / `gen_ai.usage.cache_read_input_tokens`, `cache_creation_tokens` / `gen_ai.usage.cache_creation_input_tokens`, `thoughts_token_count` / `reasoning_tokens`, `total_token_count` / `total_tokens`, `status_code`, `duration_ms`, `session.id` / `conversation.id`, `request_id`, `client_request_id`, `prompt.id`, `effort` / `thinking_level`, cost `cost_usd_micros` or `cost_usd`. |
| Antigravity | `antigravity.api_error`, `antigravity.llm_error` | A record with status `error`, `error_class` `upstream_error` (`rate_limited` for 429), `status_code`, `duration_ms`, no usage and unknown cost. |
| Business AI Code (Cloud Logging) | `type.googleapis.com/google.cloud.businessaicode.logging.v1.InferenceResponseLog` / `businessaicode.googleapis.com/inference_response` | `experience` (or `labels.model`) as `model`, `promptTokenCount` as `input_tokens`, `candidatesTokenCount` as `output_tokens`, `cachedContentTokenCount` as `cache_read_tokens`, `thoughtsTokenCount` as `reasoning_tokens`, `totalTokenCount` as `total_tokens` (unknown-never-zero), plus `trajectory_id`, `request_id`, `quotaType` and `model_provider` (`Google` / `Anthropic`). Prompt-only `InferenceRequestLog` entries are ignored. |

**Gemini Enterprise Cloud Logging (`InferenceResponseLog`).** Organizations running
[Gemini Enterprise AI developer tools](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings)
can forward Cloud Logging inference audit/response logs
([`businessaicode.googleapis.com/inference_response`](https://docs.cloud.google.com/gemini/enterprise/docs/business-audit-logging),
protobuf `@type` `type.googleapis.com/google.cloud.businessaicode.logging.v1.InferenceResponseLog`)
through an OpenTelemetry Collector to `POST /otlp/v1/logs`. AIPlex maps each
`InferenceResponseLog` into a `source=reported` usage record:

- **Model resolution:** `experience` (the selected Business AI Code experience ID,
  such as `gemini-3.8-flash-low`, `claude-opus-5-5` or `claude-sonnet-5-5`),
  falling back to `labels.model`.
- **Token counters (unknown is never zero):** `promptTokenCount` (`input_tokens`),
  `candidatesTokenCount` (`output_tokens`), `cachedContentTokenCount`
  (`cache_read_tokens`), `thoughtsTokenCount` (`reasoning_tokens`), and
  `totalTokenCount` (`total_tokens`). Omitted or null counters remain unknown
  (`null`), never `0`; negative counts reject the log record.
- **Correlation and quota metadata:** `trajectory_id` (session/trajectory
  identifier), `request_id`, `quotaType` (seat vs overage / pay-as-you-go quota
  tier), and `model_provider` (`Google` or `Anthropic`).
- **Content-free omission of `InferenceRequestLog`:** Prompt-only
  `InferenceRequestLog` entries
  (`type.googleapis.com/google.cloud.businessaicode.logging.v1.InferenceRequestLog`
  / `businessaicode.googleapis.com/inference_request`) are deliberately ignored —
  never recorded in the ledger and never storing prompt payloads — keeping
  AIPlex's ledger content-free and preventing double-counting.

Every other event (prompts, tool results and decisions, startup, config) is accepted and not
recorded. A missing token count stays unknown; a negative one rejects that record
(`rejected_log_records` in the OTLP partial-success response, with a content-free reason).
Events whose time is in the future (by more than 10 minutes) or older than the ledger retains
are rejected.

**Idempotency.** A record's id is a hash of the sender and the event's identity (session,
timestamp, name, sequence, prompt and request ids), so the same event sent again, even to
another replica, is stored once. A retried export answers `200` as before.

**Limits and statuses.** Bodies are bounded (8 MiB as sent, `AIPLEX_OTLP_MAX_BODY_BYTES`,
and four times that decompressed), as are log records, metrics and spans per request (1000,
`AIPLEX_OTLP_MAX_RECORDS_PER_REQUEST`) and rates per principal (20 requests and 2000
records a second, `AIPLEX_OTLP_REQUESTS_PER_SECOND` and `AIPLEX_OTLP_RECORDS_PER_SECOND`; in
process, so per replica). Refusals use OTLP's status body (`google.rpc.Status` as protobuf or
JSON): `413` for too large, `429` with `Retry-After` for rate limits, `415` for an unsupported
content type or encoding, `400` for a body that is not an OTLP request, `401` and `403`
without a verified identity or tenant, `503` with `Retry-After` when the ledger cannot be
written (the exporter retries; the deterministic ids make the retry safe).

**Native harness skill events and allowlisted Delta metrics.** On `/otlp/v1/logs`, AIPlex maps
native harness skill and plugin telemetry (`claude_code.skill_activated`, `plugin_installed`,
`plugin_loaded`, `Skill`-only `tool_result`, optional `skill.name` on `api_request`,
`gemini_cli.tool_call` skill loaders, `gen_ai.skill.*`, and `codex.skill_invocation`) into
`plane=skillsplex`, `source=reported` records with normalized `trigger` (`explicit`, `proactive`,
`nested`, `unknown`) and stripped prompt/file text. On `/otlp/v1/metrics`, only strictly allowlisted
Delta (`AGGREGATION_TEMPORALITY_DELTA`) `codex.skill.injected` datapoints with finite integer counts
`[1..10000]` become `plane=skillsplex`, `source=reported` records (carrying exemplar trace/span IDs
when present); Cumulative skill sums and all LLM token/cost/request metrics remain unrecorded and
eligible for forwarding so LLM usage is never double-counted. `aiplex connect --with-telemetry aiplex`
and `aiplex mdm export` enable `OTEL_LOG_TOOL_DETAILS=1`, `CLAUDE_CODE_PROPAGATE_TRACEPARENT=1`, and
`CLAUDE_CODE_ENHANCED_TELEMETRY_BETA=1` for Claude Code (leaving `OTEL_LOG_USER_PROMPTS` off) and emit
`[otel] metrics_exporter` (`/v1/metrics`) for Codex so skill events carry propagated trace context
without changing harness behavior. Trace-corroboration against managed `PlaneLLM` calls happens at
analytics read time (`ManagedTraceEvidence`), never on the hot path.

**Forwarding.** With `AIPLEX_OTLP_FORWARD=true`, what AIPlex does not record (unmapped log
events, all metrics and traces) is sent on to your collector (`OTEL_EXPORTER_OTLP_ENDPOINT`
or the per-signal endpoints, `http/protobuf`, the headers in `OTEL_EXPORTER_OTLP_HEADERS`).
The verified identity is added as resource attributes (`aiplex.principal.id`,
`aiplex.tenant.id`, `aiplex.caller.kind`, `aiplex.client.id`); any `aiplex.*` attribute the
sender supplied is removed first. The sender's `Authorization` header is never forwarded.
Forwarding is best effort (a bounded queue, a 5 second timeout) and never fails the sender's
export. A replica that shuts down sends what is queued, as long as it has [time](production-qualification.md#graceful-shutdown-and-drain). Default off; a misconfiguration (no endpoint, `grpc`) stops startup. Do not point it
at AIPlex's own `/otlp`.

Counters: `aiplex.otlp.ingest` by signal, harness (`claude-code`, `codex`, `gemini-cli`,
`antigravity`, `unknown`) and outcome (`recorded`, `duplicate`, `rejected`, `dropped`,
`forwarded`, `forward_failed`, `rate_limited`, `too_large`, `malformed`), and
`aiplex.usage.tags_rejected` by reason. Neither carries a principal, session or request id.

## Metrics

Metric names follow the conventions where one exists. Prometheus names
(`GET /metrics`) replace dots with underscores and add unit and `_total`
suffixes. For example, `gen_ai.client.inference.duration` is served as
`gen_ai_client_inference_duration_seconds`.

Attributes are bounded: `aiplex.plane`, `gen_ai.provider.name`,
`gen_ai.operation.name`, `gen_ai.request.model`, `mcp.method.name`,
`aiplex.access_point.id`, `aiplex.caller.kind` and `aiplex.status`, plus
`error.type`, currency and basis where noted. **No principal, request, record or
trace ID is ever a metric attribute**, and exemplars are off.

| Metric | Type | Unit | Notes |
| --- | --- | --- | --- |
| `http.server.request.duration` | histogram | s | Every request. Attributes: `http.request.method`, `http.route`, `http.response.status_code`, and `error.type` on 5xx. A request whose caller left before an answer has no status and the `error.type` `client_disconnected`. |
| `gen_ai.client.inference.duration` | histogram | s | Managed model exchanges, with `error.type` when not `ok`. |
| `gen_ai.client.inference.time_to_first_chunk` | histogram | s | Streamed model exchanges, when bytes were written. |
| `mcp.client.operation.duration` | histogram | s | Managed tool requests. |
| `gen_ai.client.invoke_agent.duration` | histogram | s | Managed agent invocations. |
| `aiplex.skills.operation.duration` | histogram | s | Managed skill calls. |
| `gen_ai.client.inference.usage.input_tokens`, `.output_tokens`, `.cache_read.input_tokens`, `.cache_write.input_tokens`, `.reasoning.output_tokens` | counter | `{token}` | Model plane only, and only for counters that are known and final. |
| `aiplex.usage.cost` | counter | currency units | Known cost only, by `aiplex.cost.currency` and `aiplex.cost.basis`. This is a float approximation; the ledger keeps the exact amount. |
| `aiplex.usage.unknown_cost` | counter | `{exchange}` | Exchanges whose cost is unknown. They are not added to `aiplex.usage.cost`. |
| `aiplex.usage.unknown_usage` | counter | `{exchange}` | Exchanges with unknown usage (`aiplex.usage.bound="unknown"`) or non-final usage (`lower_bound`, `ambiguous`). Their tokens are not added to the token counters. |
| `aiplex.usage.record_write_failed` | counter | `{record}` | Usage records that could not be stored, by `plane` and `reason` (`store_error`, `timeout`, `conflict`, `invalid`, `build_error`, `panic`). While it grows, usage and cost in the ledger are understated. |
| `aiplex.usage.tags_rejected` | counter | `{tag}` | Caller-supplied tags that were not stored, by `aiplex.tag.reason` (`not_allowed`, `invalid`, `overflow`). |
| `aiplex.otlp.ingest` | counter | `{record}` | Records, data points and spans received from harnesses, by `aiplex.otlp.signal`, `aiplex.harness` and `aiplex.otlp.outcome` (values [above](#harness-telemetry-received-over-otlp)). |
| `aiplex.budget.threshold_crosses` | counter | `{event}` | Budget thresholds reached and calls refused by an exhausted budget, by `aiplex.budget.threshold` (`50`, `80`, `100`, `exhausted`, or `other` for any other percentage). |
| `aiplex.quota.denials` | counter | `{exchange}` | Exchanges refused by QuotaPlex admission, by `error.type`. A provider's own 429 is not counted here. |
| `aiplex.quota.lease_finish_failed` | counter | `{lease}` | Quota leases of model, tool, agent and skill calls that could not be settled, by bounded `aiplex.quota.plane` label. If the quota store did not answer, the replica [reports the end of the call again](quotaplex-integration.md#acknowledgement-and-recovery) until the store takes it. An attempt that was recorded as [unknown](#quotaplex-unknown-attempts) is not counted. |
| `aiplex.quota.binding_exposure_changes` | counter | `{change}` | Binding quarantines and fallbacks to the full provider limits, by `aiplex.quota.exposure_state` (`quarantined`, `using_full_provider_limits`) and bounded `aiplex.quota.reason` (also emitted as `quota.binding_exposure_changed` alert webhooks). |
| `aiplex.quota.provider_limit.expired` | gauge | `{binding}` | Active provider limits past their `expires_at` timestamp across served tenants (also emitted as `quota.provider_limit_expiry` alert webhooks and surfaced by `aiplex doctor`). |
| `aiplex.quota.provider_limit.expiring_soon` | gauge | `{binding}` | Active provider limits that expire within 7 days. |
| `aiplex.quota.recovery.pending_failures` | gauge | `{failure}` | Quota recovery work that has failed and is tried again, at the last complete recovery scan. |
| `aiplex.quota.settlement.backlog` | gauge | `{event}` | Usage reports of finished calls that wait to be booked, at the last complete recovery scan. The calls still hold their budget and permits. Not reported before the first complete scan. |
| `aiplex.quota.settlement.oldest_age` | gauge | s | How long the oldest of them has waited. Not reported when none waits or when it is unknown. |
| `aiplex.quota.unavailable_errors` | counter | `{error}` | Calls refused before dispatch because the quota store failed, by bounded `aiplex.quota.reason`: `serialization_conflict` (`503 QUOTA_BUSY`: calls that share a budget waited too long for each other), and `pool_timeout`, `context_canceled`, `deadline_exceeded`, `not_ready` or `store_error` (`503 QUOTA_UNAVAILABLE`). |
| `aiplex.quota.auto_reconciled` | counter | `{attempt}` | Unknown quota attempts settled without a final usage report ([calls without a final usage report](quotaplex-integration.md#calls-without-a-final-usage-report)), by `aiplex.quota.reason` (`client_disconnected`, `provider_ended`, `unknown_expired`). |
| `aiplex.alerts.deliveries` | counter | `{delivery}` | Results of [alert webhook](alerts.md) deliveries, by `aiplex.alert.event` (the event type) and `aiplex.alert.outcome`: `delivered`, `retried` (another attempt follows), `failed` (refused, or not delivered in the time allowed) and `dropped` (never sent). The tenant and the webhook are in the log, not in a label. The bundled rule `AIPlexAlertDeliveryFailed` fires on `failed` and `dropped`. |
| `aiplex.upstream.errors` | counter | `{exchange}` | Exchanges that ended in `error` or `unknown`, by `error.type`. This includes upstream errors passed through to the caller. |
| `aiplex.hooks.decisions` | counter | `{decision}` | One per [request-hook](request-hooks.md) run, by `aiplex.hook.type` (`redact`, `size_limit`, `http`, `model_armor`, `policy`), `aiplex.hook.phase` (`request`, `response`) and `aiplex.hook.decision` (`allow`, `deny`, `transform`, `error`, `skipped`). No policy, hook or rule identifier is a label. |
| `aiplex.hooks.duration` | histogram | s | Duration of one hook run, with the same three attributes. |
| `aiplex.tool_policy.decisions` | counter | `{decision}` | One per rule-set evaluation on a tool call (the connection's and the access point's are separate evaluations), by `aiplex.tool_policy.decision` (`allow`, `deny`, `error`). No rule, tool, principal or connection is a label. |
| `aiplex.access_policy.decisions` | counter | `{decision}` | One per [access policy](access-policies.md) evaluation, by `aiplex.access_policy.plane` (`model`, `tool`, `skill`, `agent`), `aiplex.access_policy.mode` (`enforce`, `audit`) and `aiplex.access_policy.decision` (`allow`, `deny`, `error`). |
| `aiplex.iap.verifications` | counter | `{verification}` | Google Cloud IAP assertions checked, by `aiplex.iap.outcome` (`verified`, `rejected`). |
| `aiplex.audit.mutations` | counter | `{mutation}` | Events stored in the [audit log](authorization.md#audit-log), by `aiplex.audit.resource_kind`, `aiplex.audit.action` and `aiplex.audit.outcome` (`ok`, `denied`, `error`). |
| `aiplex.audit.events_lost` | counter | `{event}` | Events that did not reach the audit log, by `aiplex.audit.reason`: `backlog_full` (more than 10,000 were waiting), `rejected` (the store does not accept the event) and `shutdown` (still waiting when the replica had to exit). The bundled rule `AIPlexAuditEventsLost` fires on any of them. A scrape misses the count of a replica that has exited, so for `shutdown` the log line `audit events lost` is the signal. |
| `aiplex.http.requests_in_flight` | up-down counter (Prometheus gauge `aiplex_http_requests_in_flight`) | `{request}` | Requests executing under the process-wide [concurrency limit](high-availability.md#load-shedding). Streams count while they run. Operator probes (`/healthz`, `/readyz`, `/metrics`) are not counted. No attributes. |
| `aiplex.http.lane.requests_in_flight` | up-down counter (`aiplex_http_lane_requests_in_flight`) | `{request}` | Requests executing per load-shedding `lane` (`gateway`, `admin`, `self_service`). |
| `aiplex.http.requests_queued` | up-down counter (`aiplex_http_requests_queued`) | `{request}` | Requests waiting for an in-flight slot. |
| `aiplex.http.requests_shed` | counter (`aiplex_http_requests_shed_total`) | `{request}` | Requests refused because their lane was full or their body did not fit (`503 SERVER_OVERLOADED`), or because one caller held too much (`429 RATE_LIMITED`), by `lane` and `reason` (`queue_full`, `queue_timeout`, `body_limit`, `caller_share`, `caller_body_share`). |
| `aiplex.http.queue_wait.duration` | histogram (`aiplex_http_queue_wait_duration_seconds`) | s | Wait for a slot, for requests that queued, by `outcome` (`admitted`, `timeout`, `canceled`). |
| `aiplex.http.rate_limit_fallbacks` | counter (`aiplex_http_rate_limit_fallbacks_total`) | `{request}` | Requests that one replica counted on its own because the shared [per-caller rate limit](high-availability.md#per-caller-rate-limits) failed, by `reason` (`timeout`, `store_error`). |
| `aiplex.oauth.token_refreshes` | counter (`aiplex_oauth_token_refreshes_total`) | `{refresh}` | Refreshes of [delegated OAuth access tokens](identityplex.md#access-tokens), by `aiplex.oauth.trigger` (`call`: a call waited for it, `ahead`: in the background) and `aiplex.oauth.outcome` (`refreshed`, `refused`, `failed`). |
| `aiplex.oauth.session_storage_errors` | counter (`aiplex_oauth_session_storage_errors_total`) | `{error}` | Failed requests for the storage of delegated OAuth sessions, by `aiplex.oauth.phase` (`record`, `read`, `metadata`, `write`, `destroy`) and `aiplex.oauth.reason` (`session_storage_unavailable`, `session_storage_rate_limited`). |
| `aiplex.oauth.sessions_not_stored` | up-down counter (`aiplex_oauth_sessions_not_stored`) | `{session}` | Refreshed delegated OAuth sessions that only this replica has, because the storage has not taken them. [Do not restart the replica](identityplex.md#one-refresh-at-a-time) while this is above 0. |

`GET /metrics` serves one replica's view. Scrape every replica, or use OTLP
metrics export (each replica pushes its own).

### `/metrics` access

`GET /metrics` is a shared-secret internal route, like `/internal/*`. The
scraper sends `Authorization: Bearer <AIPLEX_METRICS_TOKEN>`. When
`AIPLEX_METRICS_TOKEN` is unset the route answers 503, so it fails closed.
Development mode without a token serves it to the local developer, as it serves
everything else on its loopback-only listener.

The public gateway does not route `/metrics`. Scrape the `aiplex-api` service
inside the cluster. The route is not public because metrics reveal access point and model names
and traffic volumes, and it is not role-based because a scraper would then
need an AIPlex identity token that expires.

## Failed upstream calls

When a model provider, tool server or agent gives no complete answer, the API logs
one line at level `warn` with the message `upstream call failed`:

```json
{"level":"warn","request_id":"req-0d3f5a7c9b1e2f40-812","tenant":"example","plane":"llmplex","access_point":"ide","resource_id":"chat","model":"chat-model","operation":"openai.chat-completions","attempt_id":"attempt-example","kind":"timeout","phase":"headers","dispatch":"unknown","elapsed_ms":300002,"limit":"response_header_timeout","limit_ms":300000,"error":"net/http: timeout awaiting response headers","message":"upstream call failed"}
```

| Field | Value |
| --- | --- |
| `tenant`, `plane`, `access_point`, `resource_id`, `model`, `operation` | What was called, as the usage ledger names it. `access_point` and `model` are left out when the call has none. |
| `request_id`, `trace_id` | The request's own, to find its ledger record and its spans. |
| `attempt_id` | The quota attempt, when there is one. Read it with `aiplex quota attempt <id>`. |
| `kind` | `timeout`: a time limit ended the call. `transport`: no connection, or it was lost before the response headers. `incomplete`: the answer broke off, or a stream under quota ended without the last event of its protocol. `provider_error`: the provider reported an error inside its stream, after a success status, or did not accept a WebSocket session. `unacknowledged`: the answer arrived and AIPlex could not deliver it, because it is a redirect, is too large, contradicts itself or needs an ownership or batch record that could not be written. `usage_missing`: see below. |
| `phase` | How far the call had come: `connect` (DNS and TCP), `tls`, `headers` (connected, no response headers yet) or `body`. Left out for the last three kinds. |
| `dispatch` | `not_sent`: no connection was obtained. `unknown`: the request may have been sent. `responded`: the response headers had arrived. Left out for the last three kinds. |
| `provider_status` | The HTTP status of the response. Left out when there was none. |
| `elapsed_ms` | The time since the call was dispatched. |
| `limit`, `limit_ms` | The time limit that ended the call, by name, and its value. Left out when it was none of AIPlex's: the operating system gives up on a dead connection too. |
| `error` | The cause as the transport or AIPlex reports it, up to 200 bytes. It can name the host and the address of the upstream. Quoted text in it is replaced by `"..."`, because it can repeat bytes the upstream sent. Of a provider's error event it has the short code and never the text. |

| `limit` | Set by |
| --- | --- |
| `connect_timeout`, `response_header_timeout` | The [connections file](connected-plexes.md#time-limits-for-upstream-calls) |
| `max_stream_seconds` | The model surface |
| `max_duration_seconds` | The tool connection |
| `tls_handshake_timeout` | Fixed: 10 seconds |
| `agent_call_limit` | Fixed: 30 minutes for an agent call or an A2A call without streaming, 5 minutes for an A2A stream |

The caller never sees the cause or the address. It gets a code and a message that
say whether a repeat can run twice
([access points](access-points.md#response-headers)).

A complete answer without usage is not a failed call, and the caller has it. Under
a token profile it still gets one line, with the message `upstream usage missing` and
the kind `usage_missing`, because its quota attempt is `unknown` and keeps its hold
until it is reconciled or expires. The same line is written if the usage lacks a
figure that the profile meters. Such lines from one provider again and again mean
that holds add up there ([unknown attempts](#quotaplex-unknown-attempts)).

The line is not written for these:

- A provider's own `4xx` or `5xx` to a request. That is an answer. The usage ledger
  records it.
- A call that ended because its caller left. The ledger records
  `client_disconnected`.
- A call for which AIPlex got no credential or token. Nothing was sent. The caller
  gets `CREDENTIAL_UNAVAILABLE` or, for an agent, the code of its route.
- An answer of a tool server or an A2A agent that arrived and that AIPlex refuses,
  because it is too large or not valid in its protocol. The ledger records
  `upstream_error` for a tool and a code such as `a2a_invalid_json` for an agent.
- An answer that the quota control refuses, for example because of its model
  version. The ledger has the `quota_` code.
- A complete answer that a [bridge](model-surfaces.md#opt-in-cross-protocol-bridges-accesspointmodelbridge-and-backendsbridge)
  cannot translate for its caller. It has a line of its own,
  `bridge response finish failed`, with the request id.
- A stream without quota whose transfer ends properly, but without the last event of
  its protocol or without usage. The ledger records `stream_aborted` or
  `usage_missing`.
- A WebSocket session that ends after the provider has accepted it.

Each attempt of a routed model writes its own line. A read-only tool call that was
tried twice writes one, and none if the second try got an answer.

## Configuration

AIPlex reads the standard OpenTelemetry environment variables. The SDK and the
OTLP exporters read most of them directly.

| Variable | Default | Meaning |
| --- | --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | empty | Collector base URL. Export is off unless this (or a per-signal endpoint) is set. |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | empty | Per-signal endpoints. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` (and the per-signal `_PROTOCOL` variables) | `http/protobuf` | `http/protobuf` or `grpc`. With an endpoint set, any other value stops startup. |
| `OTEL_EXPORTER_OTLP_HEADERS` | empty | Collector headers (for example an API key). Values are never logged. |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | `aiplex-api` | Resource attributes. |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | `parentbased_always_on` | Sampling. |
| `OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER` | `otlp` | `none` turns a signal's export off. `prometheus` is accepted for metrics; `/metrics` is always served. |
| `OTEL_SDK_DISABLED` | `false` | `true` turns OTLP export off. Identifiers and `/metrics` remain. |
| `OTEL_BSP_*`, `OTEL_METRIC_EXPORT_INTERVAL` | SDK defaults | Batch queue size, export delay and interval. |
| `OTEL_ENDPOINT` | empty | Deprecated alias of `OTEL_EXPORTER_OTLP_ENDPOINT`, used only when the standard variable is unset. A warning is logged. |
| `AIPLEX_TRACE_PROPAGATE_UPSTREAM` | `true` | `false` strips trace context from upstream requests. Any value other than a boolean stops startup. |
| `AIPLEX_METRICS_TOKEN` | empty | Bearer secret for `GET /metrics`. |
| `AIPLEX_TRACE_URL_TEMPLATE` | empty | A trace viewer link for the Console, for example `https://tempo.example/trace/{trace_id}`. Must contain `{trace_id}` and be an `http` or `https` URL without credentials; anything else stops startup. The Console shows "Open in trace viewer" on a record. |
| `AIPLEX_OTLP_FORWARD` | `false` | Forward the harness telemetry AIPlex does not record to your collector. See above. |
| `AIPLEX_OTLP_MAX_BODY_BYTES`, `AIPLEX_OTLP_MAX_RECORDS_PER_REQUEST`, `AIPLEX_OTLP_REQUESTS_PER_SECOND`, `AIPLEX_OTLP_RECORDS_PER_SECOND` | `8388608`, `1000`, `20`, `2000` | Receiver bounds. A decompressed body may be four times the first. |
| `AIPLEX_TAG_KEYS_ALLOWED`, `AIPLEX_TAG_MAX_VALUES` | empty, 500 | Caller-supplied record tags (see the [usage ledger](usage-ledger.md#tags)). |
| `AIPLEX_FEEDBACK_COMMENTS` | `false` | Accept free-text comments on record feedback. |

The startup log says what is in effect: `telemetry configured
traces_exported=... metrics_exported=... upstream_trace_propagation=...`.

Export is designed not to fail or block a request. Spans go through a bounded batch queue
(2048 by default; spans are dropped when it is full) and are exported on a
background goroutine. Metrics are exported periodically on another. The first
export error is logged once, with any configured header values redacted, and
later errors are not logged. Whether that holds under a slow or failing collector
has not been measured (see the limits below).

## Turn it on locally

```bash
# Any OTLP/HTTP collector on 4318 works; for example Jaeger all-in-one, then
# open its UI on :16686.
aiplex dev --otel http://127.0.0.1:4318
```

`--otel` sets `OTEL_EXPORTER_OTLP_ENDPOINT` for the local API. `OTEL_*`
variables already in your environment are passed through unchanged (for example
`OTEL_EXPORTER_OTLP_PROTOCOL=grpc` with port 4317). The `aiplex dev` summary
shows the endpoint. Every usage record shows its `trace_id` and `span_id` in
`aiplex usage get <id>` (and in `-o json`), so you can look a request up in the
trace UI.

Without a collector, `curl -s http://127.0.0.1:8080/metrics` shows the metrics.
Development mode needs no token.

A coding harness can send its own telemetry to the same collector:
`aiplex connect <access-point> --client <client> --write --with-telemetry <endpoint>`
sets the client's OpenTelemetry export (Claude Code, Codex, Gemini CLI). That is the
client's telemetry, not AIPlex's. To read it into the usage ledger instead, send it to AIPlex
itself: `--with-telemetry aiplex` (see
[harness telemetry received over OTLP](#harness-telemetry-received-over-otlp) and
[harness onboarding](harness-onboarding.md)).

## Turn it on in GKE (Helm)

```yaml
otel:
  enabled: true              # sets OTEL_EXPORTER_OTLP_* on the API Deployment
  endpoint: ""               # empty: the chart's collector, http://otel-collector.aiplex-system:4318
  protocol: http/protobuf
  propagateUpstream: true    # false strips traceparent from upstream requests
  collector: true            # run the chart's collector (Cloud Trace and Cloud Monitoring)
  replicas: 1                # 2+ adds a disruption budget and spread (high-availability.md)
  image:                     # pinned by digest; the tag is ignored when digest is set
    repository: otel/opentelemetry-collector-contrib
    tag: 0.164.0
    digest: sha256:340c9ca6a36617084c6661bdc4f0fe92b7cda5a805d61673ec8db375fddc522b
api:
  metricsTokenSecret:
    name: aiplex-metrics     # an existing Secret; the chart never holds the value
    key: token
```

Usage ledger settings are under `usage:` in the chart values: `traceUrlTemplate`,
`feedbackComments`, `tagKeysAllowed`, `tagMaxValues` and `otlp.*` (receiver bounds and
`forward`), each passed to the API as the `AIPLEX_*` variable of the same name. The Gateway
routes `/otlp/` to the API. The GKE Gateway has no request-body-size setting, so none is
configured; the receiver's own bound (8 MiB as sent by default) applies, and the load
balancer's limits apply in front of it. Feedback collections need Firestore TTL on
`usage_feedback_latest` and `usage_feedback_events` (`firestore.tf`). CI renders the chart
templates and checks them against Kubernetes schemas; it does not install them on a cluster.

The chart's collector exports to Cloud Trace and Cloud Monitoring in
`global.projectId`. It runs as its own `otel-collector` Kubernetes service
account (no mounted token, non-root, read-only root filesystem), mapped by
Workload Identity to the `aiplex-otel-collector` Google service account.
Terraform creates that account with `roles/cloudtrace.agent` and
`roles/monitoring.metricWriter` on the project when `otel_collector = true`
(the default, matching the chart's `otel.enabled` and `otel.collector`
defaults); both roles can only be granted at project level. It does not use the
API's identity. To use a collector you already run, set `otel.endpoint` to its
URL and `otel.collector: false`, and `otel_collector = false` in
`terraform.tfvars`. See [Google Cloud permissions](gcp-permissions.md).

The raw manifests in `deploy/k8s` carry a `PROJECT_ID` placeholder. Substitute it
before applying (see the comment at the top of `deploy/k8s/otel-collector.yaml`).

## Limits and what has not been validated

- The OTLP receiver is exercised by unit tests on payloads built from the harnesses'
  documentation, an end-to-end test against `aiplex dev`, and a real Claude Code 2.1.322
  exporting to a local `aiplex dev` (see
  [harness onboarding](harness-onboarding.md#observed-with-real-clients)). Codex,
  Gemini CLI and Antigravity client mappings (as well as native skill logs,
  Delta `codex.skill.injected` metrics, and read-time trace corroboration) are verified
  hermetically under `-race` and have not been run against live client processes.
  Gemini Enterprise Business AI Code `InferenceResponseLog` OTLP ingestion (and
  `InferenceRequestLog` omission) is validated against hermetic mock upstreams and OTLP
  payloads under `-race`; live Google Cloud `businessaicode.googleapis.com` subscription
  endpoints and live Cloud Logging sinks were not called in CI. The receiver has not been
  measured under load.
- Export has been verified only against the in-process OTLP/HTTP receiver in
  `tests/e2e/telemetry_test.go`. It has **not** been run against a real
  collector, Jaeger, Cloud Trace or Cloud Monitoring. The gRPC exporter path has
  no end-to-end test. CI renders the Helm templates but does not run the collector.
- The conventions are in Development status, and names may change (see the top
  of this page).
- The CLIENT span covers admission as well as the upstream call, so its duration
  is the ledger's `latency_ms` and not only the provider's time.
- Agent invocations use the GenAI `invoke_agent` client convention (matching
  `docs/gen-ai/client-invoke-agent.md`: operation name, provider name, usage attributes and
  `gen_ai.client.invoke_agent.duration` match; the span carries `gen_ai.agent.id`, the agent
  connection id). The convention names the span `invoke_agent {gen_ai.agent.name}` when the
  name is known; AIPlex has no agent name and uses `invoke_agent`, which the convention
  allows. The A2A protocol conventions (`docs/gen-ai/a2a.md`: `a2a.method.name`,
  `a2a.task.id`, ...) describe A2A protocol messages and are not emitted, because the managed
  agent connections call native agent runtimes rather than A2A endpoints.
- `mcp.session.id` is never set: managed tool execution is stateless and opens no
  MCP session.
- The token counters (`gen_ai.client.inference.usage.*`) are told apart by
  `gen_ai.operation.name`, so they cover model exchanges (`chat`, `generate_content`, ...) and
  agent exchanges (`invoke_agent`) when the ledger record has known, final usage. An agent
  runtime that reports no usage adds nothing to the counters and is counted in
  `aiplex.usage.unknown_usage`. MCP exchanges have no tokens. The conventions define no
  `invoke_agent`-specific token metric; the counters are the generic ones.
- Time to first chunk is measured to the first bytes AIPlex writes to the
  caller, not to the first upstream byte.
- Upstream model requests are made by AIPlex's own HTTP client. No HTTP-level
  child span is created for an upstream request; the CLIENT span covers it. A
  routed access-point model has one CLIENT span per attempt (see
  [routing](#routing-and-the-response-cache)); a tool call's transport retry
  stays inside its one CLIENT span.
- No performance measurement of the telemetry overhead has been recorded.

## Routing and the response cache

An exchange of a routed access-point model ([reliability and
routing](reliability-and-routing.md)) has an INTERNAL span named
`aiplex.route {model}` under the request's SERVER span. It covers the whole
exchange, waits between attempts included, and is the span the ledger record's
`span_id` names. Each attempt that reached the managed path has its own CLIENT
span under it, with the attributes above for its backend. Only the attempt whose
response was delivered records the exchange metrics (durations, tokens, cost);
the other attempts' CLIENT spans are named `attempt {operation}` and add no
exchange metrics. A backend that was skipped (breaker open, not granted, priced
out) has no span; it is in the record's `attempts`.

| Attribute | Span | Value |
| --- | --- | --- |
| `aiplex.routing.strategy` | route | `priority`, `weighted` or `lowest_cost`. |
| `aiplex.routing.attempts` | route | Number of entries in the record's `attempts`. |
| `aiplex.routing.backend` | route, attempt | The backend surface that served (route) or was tried (attempt). Spans are operator data; this is never a metric label. |
| `aiplex.cache.status` | route | `hit`, `miss` or `bypass`, when the model has a cache. |
| `aiplex.routing.attempt` | attempt | The attempt's number on its backend (1 is the first). |
| `aiplex.routing.outcome` | attempt | The attempt's outcome class. |
| `aiplex.routing.breaker_state` | attempt | The backend's breaker state when the attempt was admitted. |
| `aiplex.routing.retry_after_ms` | attempt | The provider's `Retry-After`, when it sent one on a failure. |

| Metric | Type | Unit | What |
| --- | --- | --- | --- |
| `aiplex.routing.attempts` | counter | `{attempt}` | One per attempt (skips included), by `aiplex.routing.outcome`. |
| `aiplex.routing.retries` | counter | `{retry}` | Retries on the same backend, by the outcome that caused them. |
| `aiplex.routing.fallbacks` | counter | `{fallback}` | Moves to the next backend, by the outcome that caused them. |
| `aiplex.routing.breaker.transitions` | counter | `{transition}` | Breakers entering `aiplex.routing.breaker_state` (`closed`, `open`, `half_open`), of routed models and of [models with one backend](reliability-and-routing.md#models-with-one-backend). |
| `aiplex.routing.breaker.refusals` | counter | `{call}` | Calls of a model with one backend that its open breaker refused before anything was sent, by `aiplex.routing.breaker_state` (`open`, or `half_open` while a probe is under way). A routed model's skipped backend is an attempt with the outcome `breaker_open` instead. |
| `aiplex.routing.breaker.shared_fallbacks` | counter | `{fallback}` | Breaker checks that used only this replica's own state because the shared breaker store timed out (`timeout`) or failed (`store_error`), by `reason`. Only counted with `AIPLEX_BREAKER_BACKEND=store`. |
| `aiplex.routing.breakers` | gauge | `{backend}` | Backends tracked by this process, by breaker state. Per process. |
| `aiplex.cache.lookups` | counter | `{lookup}` | Response-cache decisions by `aiplex.cache.status`. |

Labels are bounded sets; no backend, model, principal or access point is a
metric label.

The span tree of a routed exchange is therefore SERVER `POST /ap/{apid}/*` →
INTERNAL `aiplex.route {model}` → one CLIENT span per attempt. Each attempt's
upstream request carries that attempt's CLIENT span in `traceparent`. The
record's `trace_id` is the request's trace (the caller's, when it sent a valid
`traceparent`) and its `caller_span_id` is the caller's span, as for any managed
record, so a harness's reported records correlate with a routed record exactly as
with an unrouted one.

## QuotaPlex unknown attempts

When the [QuotaPlex](quotaplex-administration.md#attempts-in-the-unknown-state)
runtime is on, the API exports gauges about attempts in the `unknown` state:
dispatched, outcome never learned, still holding budget. Values come from the
last complete recovery scan of each tenant this process serves and are summed
across those tenants. Like every other metric, no tenant, principal or attempt
identifier is a label.

| Metric | Type | Unit | What |
| --- | --- | --- | --- |
| `aiplex.quota.unknown.attempts` | gauge | `{attempt}` | Attempts in the `unknown` state. |
| `aiplex.quota.unknown.oldest_age` | gauge | s | Age since dispatch of the oldest one, at its tenant's last complete scan. Not reported when there is none, or when an undated attempt makes it unknown. |
| `aiplex.quota.unknown.undated` | gauge | `{attempt}` | Unknown attempts without a valid dispatch time. |
| `aiplex.quota.unknown.unreadable` | gauge | `{attempt}` | Attempt records the scan could not read. While nonzero, the other gauges may be understated. |
| `aiplex.quota.unknown.exposure` | gauge | `{quantity}` | Admitted bound held, in the meter's own unit (money in minor units at `aiplex.quota.scale`). With `aiplex.quota.exposure.complete="false"` the value is only the known part. |
| `aiplex.quota.unknown.exposure_uncomputed` | gauge | `{attempt}` | Attempts whose exposure on that meter could not be computed and is missing from `aiplex.quota.unknown.exposure`. |
| `aiplex.quota.unknown.scan_age` | gauge | s | Time since the last complete scan the other gauges come from (the stalest tenant). It grows while scans keep failing, so fresh figures can be told from kept ones. |

Exposure attributes: `aiplex.quota.meter` (the policy's meter identifier, or
`unknown` when the plan did not name one), `aiplex.quota.unit` (`tokens`,
`requests`, `calls`, `milliseconds`, `bytes`, `rows`, `money`, `unknown` or
`other`), `aiplex.quota.currency` and `aiplex.quota.scale` for money, and
`aiplex.quota.exposure.complete` on the exposure gauge.

Cardinality: the meter identifier is operator configuration, treated like
`aiplex.access_point.id` and `gen_ai.request.model`: it is used as written and
not folded into `other`. A policy declares at most 64 meters, so a process
serving N tenant policies emits at most 64 × N meter values (plus `unknown`)
per exposure gauge, each with at most a few unit, currency and scale
combinations. Entries that map to the same label set (for example two
non-standard units, both `other`) are summed into one observation; the result
is incomplete if any of them is.

Unknown is not reported as zero. Nothing is observed until every tenant the
process serves has completed one scan. An amount that cannot be computed is
counted in `exposure_uncomputed` and marks the exposure series incomplete; it
is not added as 0. A meter on which no attempt has a known amount has no
`aiplex.quota.unknown.exposure` series at all, only its
`exposure_uncomputed` count. Each replica scans the same shared store, so replicas
report the same figures: take one replica's value, or the maximum, and do not
sum across replicas.

A scan reads the open attempts, not all recorded ones, so the gauges are usually
one recovery interval old. A process that serves more than 1,000 open attempts of a
tenant needs several passes for one scan. The API also logs a warning per tenant
when the oldest unknown attempt is older than
`unknown_warn_after` (default `1h`); see the
[administration guide](quotaplex-administration.md#attempts-in-the-unknown-state).

**A stale scan or absent metric means unknown exposure, never zero.** While scans
keep failing, the gauges retain the previous complete scan's figures while
`aiplex_quota_unknown_scan_age_seconds` keeps climbing; before the first complete
scan (or if reporting stops), the gauge family is omitted altogether rather than
emitting `0`. The bundled Prometheus rules in `deploy/observability/prometheus-rules.yaml`
include three alerts for this family, and one for the settlement backlog:

- `AIPlexQuotaUnknownExposureAging`: fires when `aiplex_quota_unknown_oldest_age_seconds > 900` for `5m`.
- `AIPlexQuotaUnknownScanStale`: fires when `aiplex_quota_unknown_scan_age_seconds > 300` (5 minutes, against the 5-second default `recovery_interval`) for `5m`.
- `AIPlexQuotaUnknownMetricsAbsent`: fires when `aiplex_quota_unknown_scan_age_seconds` or `aiplex_quota_unknown_attempts` is `absent()` for `10m` while `aiplex-api` is `up` (disable this rule if QuotaPlex is intentionally off).
- `AIPlexQuotaSettlementBacklog`: fires when the usage of a finished call has waited for more than a minute to be booked, or a backlog has an unknown age, for `5m`. See [evidence that waits for its settlement](quotaplex-integration.md#evidence-that-waits-for-its-settlement).

These gauges and rules have not been run against a live Prometheus server. CI checks
the structure of the rules file (`tests/prometheus_rules_test.go`) and not the
expressions: these were checked by hand with `promtool`, on recorded series for the
settlement backlog, alert deliveries, the shared rate limit and OAuth sessions that are
not stored.
