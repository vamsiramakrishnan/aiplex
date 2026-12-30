# Request hooks

Request hooks inspect model and tool traffic on its way through AIPlex. A hook can
**allow** it, **deny** it with a safe public message, or **transform** it by
replacing text. Hooks run in two phases:

- `request`: before anything is sent upstream (after identity, admission and
  capacity checks, before the quota lease and the provider credential).
- `response`: before any byte of a successful response reaches the caller.

They apply to two planes: `llmplex` (model requests through managed native
handlers, the per-surface gateway and access points) and `mcplex` (MCP
`tools/call` through managed tool connections, directly or through an access
point).

On tool calls, [policy rules](tool-policy-rules.md) run first and decide allow or deny
from structured facts (the tool, its arguments, the caller, the time). They do not look
at content or change it; hooks do. A call a rule refuses never reaches the hook chain,
and hooks see the arguments of a call the rules allowed.

This page states what is implemented, what is inspected and what is not. Read
the [limits](#limits-and-what-has-not-been-validated) before relying on hooks
for compliance.

## Hook policies

A hook policy is a tenant resource of kind `hook-policy`. It binds an ordered list
of hooks to one scope:

| `scope.kind` | Applies to |
| --- | --- |
| `tenant` | Every exchange of the tenant (both planes unless `planes` narrows it). |
| `access_point` | Exchanges that entered through access point `scope.id`. |
| `model_surface` | Model exchanges on surface `scope.id`. |
| `tool_connection` | Tool calls on connection `scope.id`. |

```yaml
id: pii-guard
description: Mask email addresses; refuse private keys.
scope: {kind: tenant}
planes: [llmplex, mcplex]      # optional; default both
streaming: deny                 # deny (default) | buffer | passthrough_uninspected
non_text: allow                 # allow (default) | deny
hooks:
  - id: redact
    type: redact
    phases: [request, response]   # required
    timeout_ms: 2000              # default 2000, at most 30000
    on_uninspectable: deny        # deny (default) | allow
    message: "The request contains a private key."   # optional safe public message
    redact:
      rules:
        - {id: email, builtin: email, action: mask}
        - {id: private_key, builtin: private_key, action: deny}
        - {id: employee, pattern: 'EMP-[0-9]{6}', action: mask, placeholder: '[EMPLOYEE_ID]'}
```

**Scopes add; they never remove.** Every policy whose scope matches an exchange
applies: tenant policies first, then access point, then model surface or tool
connection; within a scope, in policy id order. A narrower scope cannot remove
or weaken a broader policy's hooks: there is no removal syntax, a policy must
list at least one hook, and `streaming` and `non_text` take the most restrictive
value across all matching policies (`deny` over `buffer` over `incremental` over
`passthrough_uninspected`; `deny` over `allow`). Among matching `incremental`
policies the largest `hold_back_bytes` applies. A tenant policy's default
`streaming: deny` therefore holds even if an access-point policy says `buffer`.

Hooks run in order. The first `deny` wins and later hooks do not run. A
`transform` is visible to the hooks after it.

**Validation at save.** Unknown fields at any level and unknown hook types are
refused. Every regex is compiled (RE2; a pattern that does not compile, matches
the empty string or is longer than 1024 bytes is refused). At most 16 hooks per
policy and 64 rules per redact hook. Sidecar endpoints are checked against the
outbound endpoint policy (below), and a sidecar secret reference is checked to
exist when the secret store can prove it. Model Armor's template, required
fail-closed settings, dedicated Google identity, and regional destination are
validated together.

### Who can read and write policies

Operators (`admin` or `deployer`) read, write and dry-run policies. Callers
cannot read them: a policy names detection rules, patterns and sidecar endpoints,
which would help a caller shape content to slip past it. A caller learns of a
policy only from a refusal's safe public message.

## Hook types

### `redact`

Deterministic pattern rules. Each rule has an `action`: `mask` replaces every
match with a placeholder, `deny` refuses the exchange (deny rules are checked on
every match before overlaps are resolved, so a mask rule cannot hide a deny
match). Overlapping masks keep the earliest, longest match.

| `builtin` | Placeholder | Notes |
| --- | --- | --- |
| `email` | `[EMAIL]` | |
| `phone` | `[PHONE]` | North American `(415) 555-0123` style and `+` followed by 8 to 15 digits. Many national formats are not matched. |
| `credit_card` | `[CREDIT_CARD]` | Numbers that begin and are written like those of payment cards, see the table below. Kept only when the Luhn check passes. |
| `iban` | `[IBAN]` | Kept only when the ISO 13616 mod-97 check passes. |
| `us_ssn` | `[US_SSN]` | `ddd-dd-dddd`, excluding area 000, 666 and 9xx, group 00 and serial 0000. |
| `ipv4` | `[IP_ADDRESS]` | |
| `ipv6` | `[IP_ADDRESS]` | Candidates are confirmed with Go's address parser. |
| `aws_access_key_id` | `[AWS_ACCESS_KEY_ID]` | `AKIA`, `ASIA`, `ABIA`, `ACCA` prefixes. Secret access keys are not matched. |
| `github_token` | `[GITHUB_TOKEN]` | `ghp_`, `gho_`, `ghu_`, `ghs_`, `ghr_`, `github_pat_`. |
| `jwt` | `[JWT]` | Three base64url segments, the first two starting `eyJ`. |
| `private_key` | `[PRIVATE_KEY]` | PEM `-----BEGIN ... PRIVATE KEY-----` blocks (and a lone header). |
| `bearer_token` | `[BEARER_TOKEN]` | `Bearer` followed by at least 16 token characters. |
| `google_api_key` | `[GOOGLE_API_KEY]` | `AIza` followed by 35 characters. |

Operator rules use `pattern` (RE2 syntax only: no backreferences or lookaround)
and an optional `placeholder` (default `[RULE_ID]`). The rule id
`partial_delivery` is reserved.

**Card numbers.** One number in ten passes the Luhn check by chance, so the
`credit_card` rule also reads how a number begins and how it is written. One space
or dash can stand between two groups:

| Digits | Begins with | Written |
| --- | --- | --- |
| 16 or 19 | 22 to 27, 30, 35, 36, 38, 39, 4, 5, 6, 81, 82, 8600, 9704, 9792, 9860 | In a row or in groups of four. 19 digits that begin with 62 also as 6-13 |
| 15 | 34, 37 | In a row, 4-6-5 or 4-4-4-3 |
| 14 | 30, 36, 38, 39 | In a row, 4-6-4 or 4-4-4-2 |
| 13 | 4 | In a row |
| 17 or 18 | 5, 6 | In a row |

Other cards are not found, such as UATP cards, GPN cards that begin with 1946 and
Maestro cards with 12 to 15 digits. Add a rule with a `pattern` for those that you
need. Unix times of the years 1993 to 2038 do not match, in milliseconds,
microseconds or nanoseconds. Other numbers of a form in the table still match one
time in ten, for example a .NET time in ticks.

**This is pattern matching, not a guarantee.** It finds text shaped like the
patterns. It misses personal data and secrets in other shapes, split across
parts, encoded (base64, URL encoding, Unicode look-alikes), in images or files,
or in fields AIPlex does not inspect, and it can match text that is not
sensitive. Use it to reduce accidental exposure, not as a control that personal
data cannot leave.

A redact hook refuses the exchange with `inspect_limit` if the input or
transformed text exceeds 4 MiB, or if the rules together produce more than
65,536 candidate matches. The limits apply across all parts in one hook run.
Candidates count before checksum checks and overlap removal. No partial
transformation is forwarded on refusal.

### `size_limit`

`max_chars` (Unicode code points over all text parts) and `max_parts` (text plus
uninspected parts). Exceeding either denies with rule `max_chars` or `max_parts`.

### `http` (sidecar)

Calls an operator-run sidecar. `format` selects the contract:

| `format` | Calls | Notes |
| --- | --- | --- |
| `aiplex` (default) | `POST {endpoint}` once per phase with every part | The AIPlex contract below. |
| `presidio` | `POST {endpoint}/analyze` once per text part; optionally `POST {anonymizer_endpoint}/anonymize` | `presidio.action: mask` (default) replaces each detected span with `[ENTITY_TYPE]`, or uses the Anonymizer's text when `anonymizer_endpoint` is set; `deny` refuses on any detection. `language` (default `en`), `entities`, `score_threshold`. |
| `llm-guard` | `POST {endpoint}/analyze/prompt` (request) or `/analyze/output` (response) once per text part; `/scan/...` with `llm_guard.mode: scan` | `is_valid: false` denies (rule: the first scanner with a score above 0); in `analyze` mode the sanitized text replaces the part. `scanners_suppress` is passed through. The output scanners receive an empty `prompt`: the request prompt is not kept for the response phase. |

```yaml
  - id: presidio
    type: http
    phases: [request]
    timeout_ms: 1500
    http:
      endpoint: https://presidio-analyzer.hooks.svc.cluster.local
      format: presidio
      auth_secret_ref: presidio-token     # optional; sent as Authorization: Bearer
      fail_open: false                     # default
      presidio: {entities: [EMAIL_ADDRESS, PERSON], score_threshold: 0.5}
```

**Endpoint policy.** Every sidecar URL must be approved by the deployment's
outbound endpoint policy, the same policy that approves tool connection token
endpoints (`connections.network`: an explicit origin allowlist, private CIDRs
only when listed, loopback only when `allow_loopback` is set, cloud metadata
addresses never). It is checked when the policy is saved and on every call (the
HTTP client dials only approved, re-resolved addresses). Redirects are never
followed: a 3xx is an error. With `aiplex dev`, approve a local sidecar with
`aiplex dev --allow-origin http://127.0.0.1:5005`. The policy's `request_timeout`
also ends a sidecar call, after 15 seconds by default, so a `timeout_ms` above
15000 needs a higher `request_timeout` in the connections file
([time limits](connected-plexes.md#time-limits-for-upstream-calls)). The same holds
for Model Armor.

**Credentials.** `auth_secret_ref` names a tenant secret; only the reference is
stored. The value is sent as `Authorization: Bearer <value>` and never logged.

**Fail closed.** A timeout, a refused or reset connection, a non-200 status, a
non-JSON or ambiguous body (duplicate keys), a body that does not match the
contract (unknown fields, an unknown decision, a transform naming an unknown
part), a missing secret: each is an `error`, and the exchange is refused with
HTTP 503 `hook_unavailable`. `fail_open: true` is an explicit per-hook choice:
the exchange then continues without that hook's decision, and every affected
ledger record carries `hooks.fail_open_used: true` and the span
`aiplex.hooks.fail_open_used=true`. Use it only when availability matters more
than the check.

#### The AIPlex sidecar contract (`aiplex.hooks.v1`)

Request (`POST`, `Content-Type: application/json`):

```json
{
  "version": "aiplex.hooks.v1",
  "phase": "request",
  "plane": "llmplex",
  "operation": "openai.v1.chat-completions",
  "provider": "openai",
  "model": "gpt-4.1-mini",
  "caller_kind": "user",
  "principal_id": "principal-…",
  "access_point_id": "local",
  "parts": [
    {"index": 0, "locator": "messages[0].content", "role": "system", "kind": "system", "text": "Be brief."},
    {"index": 1, "locator": "messages[1].content[0].text", "role": "user", "kind": "text", "text": "Mail jane@example.com"}
  ],
  "uninspected": [{"locator": "messages[1].content[1]", "type": "image_url"}]
}
```

`kind` is `text`, `system`, `tool_arguments` or `tool_result`. For tool calls
`plane` is `mcplex`, `provider` is `mcp`, `operation` is `tools/call` and `tool`
names the tool. Empty fields are omitted.

Response (`200`, `Content-Type: application/json`; unknown fields are refused):

```json
{"decision": "allow"}
{"decision": "deny", "reason": "confidential"}
{"decision": "transform", "parts": [{"index": 1, "text": "Mail [EMAIL]"}], "rules": [{"id": "email", "count": 1}]}
```

`reason` and `rules[].id` are recorded only when they are short lowercase
identifiers (`[a-z0-9][a-z0-9_.-]{0,62}`); anything else is recorded as
`sidecar`. The caller never sees them: a denial shows the hook's `message`, or
the default "the request was refused by a content policy". A sidecar's
replacement text is trusted as given.

`examples/hooks/sidecar` is a reference implementation in Go (standard library
only).

#### Presidio and LLM Guard adapter status

The `presidio` and `llm-guard` adapters were written from each project's
published API documentation and source (Presidio's `api-docs.yml`; LLM Guard's
`llm_guard_api` schemas and client documentation), read on 2026-11-10, and are
tested against hand-written example payloads in `pkg/hooks/testdata`. **They have
not been run against real Presidio or LLM Guard services.** Presidio's `start`
and `end` are treated as Unicode code point offsets (the service is Python); a
span outside the text is an error. Verify both against your deployment with
`aiplex hooks policies test` before relying on them.

### model_armor

`model_armor` calls Google Cloud Model Armor through its generated Go v1 REST
client (`cloud.google.com/go/modelarmor` v1.0.0). Google
provides the detector; AIPlex makes the admission decision from the returned
execution and match states. This adapter is **block-only**: a clean completed
inspection allows the unchanged body, a match denies, and an inspection that
cannot establish a decision refuses with `HOOK_UNAVAILABLE`. It does not claim
that an unscanned body, or a successful scan against a particular template, is
universally free of personal data.

```yaml
id: model-armor-pii
scope: {kind: model_surface, id: coding}
planes: [llmplex]
streaming: buffer
non_text: deny                 # explicit and required for model_armor
hooks:
  - id: inspect
    type: model_armor
    phases: [request, response]
    timeout_ms: 5000           # includes credential acquisition and API call
    on_uninspectable: deny
    model_armor:
      template: projects/security-project/locations/us-central1/templates/pii
      identity_ref: model-armor-scanner
      action: deny            # explicit; mask/deidentify are not supported
```

The template must enable Sensitive Data Protection **inspection**. Use an SDP
inspection template or basic SDP configuration, not a deidentification-only
template. Select the infoTypes, likelihood thresholds, and any additional
filters in the Google template. Configure separate hooks with different
`phases` and templates when input and output policies differ. A template change
in Google changes detector behavior; manage and review that configuration as
part of the policy. AIPlex does not snapshot or create the Google template.

**Credentials and destination binding.** Add the regional origin to the
deployment's [connections configuration](connected-plexes.md) and to the
dedicated identity's `allowed_origins`:

```json
{
  "network": {
    "allowed_origins": ["https://modelarmor.us-central1.rep.googleapis.com"]
  },
  "identities": [{
    "id": "model-armor-scanner",
    "tenant_id": "team",
    "type": "gcp-adc",
    "scopes": ["https://www.googleapis.com/auth/cloud-platform"],
    "allowed_origins": ["https://modelarmor.us-central1.rep.googleapis.com"]
  }]
}
```

Merge these entries with the origins and identities already needed by model and
tool connections. Authentication uses existing operator-owned Google ADC,
service-account impersonation, or workload WIF/STS profiles. A workload WIF
profile must obtain its subject token from an operator environment reference,
file, or metadata identity; `inbound_jwt` is refused for the scanner. Plain
`bearer-env` and non-Google identities are also refused. The client never forwards
the caller's authorization header, IAP assertion, cookies, or subject token to
Model Armor. Profile and origin permissions are checked on policy save and
again before every inspection. Token exchanges use the existing credential
runtime and its approved endpoints; their required origins must also be present
in the deployment network policy.

The resource name has exactly
`projects/PROJECT/locations/LOCATION/templates/TEMPLATE`. AIPlex derives
`https://modelarmor.LOCATION.rep.googleapis.com`; there is no caller-selected
endpoint override. Global location, URL escapes, additional paths, query strings,
fragments, and credentials in configuration are refused. The identity needs the
`cloud-platform` OAuth scope and the applicable IAM permissions
`modelarmor.templates.useToSanitizeUserPrompt` and
`modelarmor.templates.useToSanitizeModelResponse`. The Google service must also
have permission to use any referenced SDP templates. See Google's
[regional endpoint requirements](https://docs.cloud.google.com/model-armor/data-residency),
[sanitization API](https://docs.cloud.google.com/model-armor/sanitize-prompts-responses),
and [SDP troubleshooting](https://docs.cloud.google.com/model-armor/troubleshooting).

**Decision contract.** An HTTP 200 or an aggregate `NO_MATCH_FOUND` is insufficient.
AIPlex requires all of the following before allowing:

- `sanitizationResult.invocationResult: SUCCESS`.
- An explicit `filterResults.sdp.sdpFilterResult.inspectResult` with
  `executionState: EXECUTION_SUCCESS` and `matchState: NO_MATCH_FOUND`.
- Every returned filter has a recognized type, successful execution, and a
  recognized clean match state; aggregate and individual states agree.
- No truncated SDP findings, findings contradicting a clean state, unknown
  states, or warning/error messages undermining the result.

| Result | AIPlex decision | Ledger rule |
| --- | --- | --- |
| Complete clean SDP and all other returned filters clean | Allow unchanged | `sdp_no_match` |
| Complete result with an SDP match | Deny, HTTP 403 | `sdp_match` |
| Complete result with another configured filter match | Deny, HTTP 403 | `model_armor_match` |
| Missing SDP, skipped/partial/failed/unknown result, unsupported deidentification result, inconsistent or malformed response | Refuse, HTTP 503 | Hook decision `error`; no clean SDP assertion |
| Missing/unauthorized credentials, non-200 API answer, timeout, cancellation, oversized input or answer | Refuse, HTTP 503 | Hook decision `error`; no clean SDP assertion |

These rules follow Google's documented
[execution and match states](https://docs.cloud.google.com/model-armor/reference/rest/v1/SanitizationResult).
The template's detector result is evidence under that configuration; it is not
a universal `PII-free` label. Unknown additional informational metadata is
ignored by the generated client; unknown filter types or decision states never
allow. The adapter performs no automatic retry and follows no redirect.

**Complete structured-text inspection.** Unlike the transformable-parts
extractors used by other hook types, Model Armor receives additional views of
each supported JSON body. One API request per phase contains:

1. All assembled text parts concatenated without a separator. This includes
   provider-specific assembly across chunks and repeated response content.
2. A newline, then all decoded JSON scalar values in wire order, including
   strings, numbers, booleans and nulls.
3. A newline, then all decoded JSON object keys in wire order.

This covers tool definitions, descriptions, schemas, object keys, numeric
arguments, metadata, and JSON-RPC error messages/data in addition to normal
prompt and response text. JSON objects/arrays encoded inside strings, such as
OpenAI function arguments, also contribute their decoded values and keys;
duplicate keys, structure beyond the JSON depth bound, or more than eight nested
encoding layers refuses inspection. Ordinary non-JSON code remains inspected as
text. For buffered SSE, the
structured view covers every parsed event plus comments and other transmitted
event metadata. Earlier text transformations in the policy are reflected in
all views. The generated representation is only an inspection input and is
never written into the native payload.

Concatenating values detects secrets split across adjacent fields, but can
produce conservative matches across unrelated fields and removes some original
sentence boundaries. These overlapping views duplicate some text and therefore
consume additional inspection capacity. This composition targets SDP blocking;
validate additional prompt-injection/RAI filters against representative coding
traffic before enabling them. There is no per-string API fanout and no partial
prefix scan.

**Bounds and unsupported content.** The entire combined representation is
limited to **500,000 UTF-8 bytes**, including both structured views, with at most
4,096 extracted parts. The original prompt can reach this bound well before
500,000 bytes because views overlap. The cap is selected for Google's
documented [0.5 MB SDP payload limit](https://docs.cloud.google.com/model-armor/quotas).
The API response is bounded to 4 MiB. Hook timeout and request cancellation
bound the inspection; a failure never becomes a clean result. The adapter has
no `fail_open` option. Saving `on_uninspectable: allow`, omitted/allowing
`non_text`, `passthrough_uninspected`, or an action other than explicit `deny`
is refused.

Recognized binary, image, audio, file, cached-content and other opaque parts
remain refused by `non_text: deny`; they are not decoded, downloaded, OCRed or
uploaded as files. Arbitrary base64, encryption, custom encodings, URI parameters
and HTTP headers are not general-purpose decoded content. Traffic outside the
managed LLM/MCP paths, A2A, unsupported wire formats and WebSocket sessions are
outside this adapter's inspection coverage. Full JSON views do not turn it into
a general arbitrary-protocol DLP gateway.

**Phases and accounting.** LLM input uses `sanitizeUserPrompt`; successful LLM
output uses `sanitizeModelResponse`. Both managed MCP request and response
phases use `sanitizeUserPrompt`: tool output is input to the next model call.
A complete valid JSON-RPC error envelope is inspected too. Model Armor sees the
whole inspected phase, not the original user prompt paired with a response.

Request denial happens before the quota lease and provider dispatch. Response
inspection runs after original provider usage/terminal evidence is acknowledged;
denial does not refund generated tokens or completed tool work. When a Model
Armor response hook applies, model-provider non-2xx bodies are withheld because
they have no model-response extractor. The gateway returns fixed
`UPSTREAM_ERROR_WITHHELD` JSON, keeps the original status and a validated
`Retry-After`, and retains existing accounting and authentication-error handling.
No raw provider error header or body is copied by this path. The ledger records
`skipped` with `provider_error_withheld`; it never records a clean SDP result for
that error. Non-2xx/malformed tool responses already use the gateway's safe
`UPSTREAM_RESPONSE_INVALID` projection. This does not imply that success
response headers receive DLP inspection.

An empty generation body or an operation without an extractor fails closed.
This includes native BAIC configuration, quota-status, licensing and telemetry
control operations under a matching strict policy. Some BAIC clients need these
operations during startup. Plan separate explicitly scoped surfaces/policies
for supported generation and required control operations; an AP-wide or
tenant-wide policy cannot be weakened by a narrower exception. Verify the
client's complete initialization flow before making it mandatory.

**Validation performed.** Mocked transport tests exercise the real generated
client and a real credential-runtime IAM impersonation flow against a local
mock. They cover complete/partial/skipped results, nested tool arguments,
split secrets, structured fields, binary refusal, bounds, cancellation,
credential isolation, deny-before-dispatch, response-denial accounting and
uninspected provider errors. Content and credentials are excluded from hook
results and logs, including Google SDK debug logging. No live Model Armor,
real SDP template, or cloud credential qualification has been performed.

## What is inspected, per wire format

A part is a JSON string extracted from the native body with a stable locator.
A transform rewrites exactly those string literals: every other byte (key order,
whitespace, unknown fields, number spelling, escapes) is unchanged, and a body
no hook transformed is forwarded byte for byte.

The table describes the transformable parts exposed to `redact`, `size_limit`,
and `http` hooks. The block-only `model_armor` hook also inspects decoded values
and keys across the entire supported JSON body, including fields outside this
table; see [its structured-text contract](#model_armor).

| Wire format (operations) | Request parts | Response parts | Streamed response |
| --- | --- | --- | --- |
| OpenAI Chat Completions (OpenAI, Azure OpenAI, OpenAI-compatible, Vertex OpenAI endpoint) | `messages[].content` (string, or `text` parts), `refusal`, `tool_calls[].function.arguments`, legacy `function_call.arguments` | `choices[].message` the same fields | `buffer` supported: `delta.content`, `delta.refusal`, `delta.tool_calls[].function.arguments` |
| OpenAI Responses (`response.create`, Azure, Vertex) | `instructions`, `input` (string or items: message `content` text parts, `function_call.arguments`, `function_call_output.output`) | `output[]` the same item types | `buffer` supported: output text and refusal deltas, `function_call` arguments and `custom_tool_call` input, with every repeated copy (see [Buffered streams that repeat content](#buffered-streams-that-repeat-content)) |
| Anthropic Messages (Anthropic, Vertex `rawPredict`/`streamRawPredict` for the anthropic publisher, Anthropic-shaped Bedrock `InvokeModel`, `count_tokens`) | `system` (string or text blocks), `messages[].content` (string, `text`, `tool_use.input` string leaves, `tool_result` content) | `content[]` the same block types | `buffer` supported: `text_delta`, `input_json_delta` |
| Gemini `generateContent` / `streamGenerateContent` / `countTokens` (Vertex and Gemini Developer API) | `systemInstruction`/`system_instruction` parts, `contents[].parts[]`: `text`, `functionCall.args` and `functionResponse.response` string leaves, `executableCode.code`, `codeExecutionResult.output` | `candidates[].content.parts[]` the same (also the JSON-array form of `streamGenerateContent`) | `buffer` supported, as server-sent events (`alt=sse`) and as the JSON array: `text` parts of a candidate assembled across chunks, `functionCall.args` leaves, `executableCode.code`, `codeExecutionResult.output` |
| Bedrock Converse / ConverseStream | `system[].text`, `messages[].content[]`: `text`, `toolUse.input` leaves, `toolResult.content` (`text`, `json` leaves) | `output.message.content[]` the same | Not supported (event stream): refused under `buffer` |
| OpenAI embeddings and moderations | `input` (string or strings; token arrays are uninspected) | No text (vectors, scores) | — |
| MCP `tools/call` | `params.arguments` string leaves | `result.content[]` `text`, `resource.text`, `result.structuredContent` string leaves (JSON or one SSE event) | — |

**Uninspected parts.** Images, audio, files, documents, `inlineData`/`fileData`,
`cachedContent` references, reasoning and thinking blocks, and block types the
extractor does not know are reported as uninspected parts with their type. With
`non_text: allow` (default) the exchange continues and the ledger counts them in
`hooks.uninspected_parts`; `non_text: deny` refuses it.

**Cannot inspect.** An operation with no extractor (Bedrock `InvokeModel` with a
non-Anthropic body, Vertex `predict`, OpenAI images and audio, batches, files,
cached contents, Interactions, multipart uploads, opaque non-JSON bodies) or a
body that does not parse as its format is uninspectable. Each applicable hook's
`on_uninspectable` decides: `deny` (default) refuses the exchange (`hook_denied`,
rule `uninspectable`); `allow` records the hook as `skipped`. When a response
hook applies to an operation with no response extractor, the decision is made
before the request is sent.

**Ambiguity is refused.** A body with duplicate keys at any depth, a field
spelled differently only by letter case (`Messages` beside `messages`, which a
case-insensitive upstream parser could read), or Gemini's camelCase and
snake_case spellings of the same field both present is uninspectable. This keeps
AIPlex from inspecting one value while the provider reads another.

### What is not inspected

- For `redact`, `size_limit`, and `http`: tool definitions (`tools`,
  `functions`, `toolConfig`) and their descriptions, JSON schema,
  `response_format`, `prediction`, metadata, object keys and numeric values.
  `model_armor` includes these in its additional structured views.
- Text inside images, audio, PDFs or files; content referenced by ID (stored
  responses, cached contents, file IDs, `previous_response_id`).
- Model-provider error bodies have no model-response extractor. They pass
  through with other hook types; a matching Model Armor response hook withholds
  them and returns a fixed error, preserving the status and validated
  `Retry-After`. Valid JSON-RPC tool error messages/data are outside the
  transformable-parts extractor, but Model Armor's structured view inspects them.
- `tools/list`, `initialize` and other MCP methods; agent (A2A) traffic.
- WebSocket sessions (OpenAI Realtime, Responses WebSocket mode, Gemini Live):
  client messages are not inspected one by one. **A WebSocket session on a scope
  with any applicable hook is refused at connect** (`hook_denied`, before the
  upgrade).

## Streaming

When a response hook applies and the request streams (`stream: true`, or a
`stream*` operation), the effective `streaming` setting decides:

| `streaming` | Behaviour |
| --- | --- |
| `deny` (default) | Refused before the request is sent: HTTP 403 `hook_denied` with a message asking for a non-streaming request. |
| `buffer` | OpenAI Chat SSE, Anthropic Messages SSE, OpenAI Responses SSE and Gemini `streamGenerateContent` (SSE or JSON array) only. The whole stream is read (bounded by the 8 MiB body limit) through the same usage observers as an unbuffered stream, so metering is unchanged. A stream that breaks off is not shown to the hooks: the caller gets the [`502` or `504`](access-points.md#response-headers) of an answer that broke off. The response hooks see the assembled text of each choice or block; the stream is then re-emitted with every event in place. A transformed part's full text goes into its first fragment and the later fragments become empty strings. Time to first token becomes the time to the whole response. Any other streamed format is refused (Bedrock ConverseStream, for one). Responses and Gemini streams have extra rules: see below. |
| `passthrough_uninspected` | The stream is relayed unchanged and uninspected; the response hooks are recorded as `skipped` with rule `streaming_passthrough`. |
| `incremental` | OpenAI Chat Completions SSE and Anthropic Messages SSE (`text/event-stream`) only. AIPlex forwards events as they arrive and holds back the newest text. Response hooks must be deny-only. The settings `hold_back_bytes` (default 1024, from 256 to 8192) sets how much text is held. See [Incremental inspection](#incremental-inspection). |

Request hooks run on streaming requests as on any other.

### Incremental inspection

`streaming: incremental` lets a client see a stream before it ends. It is a
bound, not a proof that no secret reaches the caller.

- **Release.** AIPlex forwards each SSE event as it arrives, except that it holds
  any event whose text ends within the last W bytes of text seen. W is
  `hold_back_bytes`. The response hooks run over all text seen each time W/2 new
  bytes arrive, and once more at the end of the stream.
- **The bound.** Before an event that carries part of a deny match of at most W
  bytes is released, a check has seen the whole match and at least one byte
  after it. This is a bound, not a proof. It does not hold for:
  - matches longer than W (PEM blocks, long regex hits);
  - matches split across choices or tool calls;
  - rules whose result depends on text further ahead;
  - a rule that matches a prefix (`\b`, `$`), which can deny early.
  In these cases part of the match can reach the caller before the deny.
- **Latency.** An event is released only after about W bytes of text follow it.
  The added delay is therefore about W bytes of generated text. This has not been
  measured.
- **Cost.** Each check rescans all the text seen so far. The cost grows with the
  square of the text length. This has not been measured.
- **Deny-only hooks.** Every response-phase hook must be a `redact` hook with only
  `deny` rules, or a `size_limit` hook. Its `on_uninspectable` must be `deny`.
  `mask` rules are refused (use `buffer` for masking). `http` hooks are refused,
  because they are the only type with `fail_open` and their per-window calls are
  out of scope. `model_armor` response hooks are refused for the same reason.
  Request-phase hooks are not affected.
- **Wires.** Only OpenAI Chat Completions and Anthropic Messages SSE. OpenAI
  Responses, Gemini, Bedrock and MCP streams are refused. A response of another
  media type, or one wrapped in an envelope, is buffered and inspected whole
  instead.
- **Refusal before any byte.** The caller gets an ordinary HTTP 403 (deny) or 503
  (error). No stream bytes are sent.
- **Refusal after bytes.** The caller gets the protocol's error event, and then
  the connection is aborted. The upstream is still read to the end unless the
  caller disconnects, so metering is the same as `buffer`.
- **Fail closed.** A hook error, a hook timeout, an event that does not parse, a
  stream that ends inside an event, a transform, more than 128 KiB of text or
  more than 1 MiB of held events all refuse the stream. Bound failures report the
  rule `inspect_limit`. Events with no inspected text (Anthropic thinking deltas,
  pings, `message_start`, role-only chunks) are held too, until enough text
  follows them, and they count toward the 1 MiB limit of held events. So a
  stream that starts with long reasoning sends nothing to the caller until text
  arrives. If the held events pass 1 MiB first, it is refused with HTTP 403
  (rule `inspect_limit`) before any byte. Use `buffer` for such streams.
- **128 KiB.** A stream with more than 128 KiB of text is cut with an error event.
  Bytes already sent stay sent, so this is a partial delivery. A stream longer
  than that cannot finish under this mode.
- **Records.** A refusal after any byte was delivered carries the rule
  `partial_delivery` on the refusing result. The record does not say `withheld`,
  because the caller received part of the answer. Fleet does not count such a
  denial as `enforced`; it reports `unverified` with `PARTIAL_DELIVERY`.
- **Precedence.** When policies match, `buffer` is stricter than `incremental`,
  which is stricter than `passthrough_uninspected`. Among `incremental` policies
  the largest `hold_back_bytes` wins. Setting `hold_back_bytes` at all, the default
  value 1024 included, requires `streaming: incremental`; a policy that sets it
  with another `streaming` value is refused.
- **State.** Each stream keeps its held text in memory only. Nothing is shared
  between streams, so replicas work. Non-streamed responses are unchanged.
- **Egress callout.** The egress callout does not read `streaming`. It keeps
  buffering whole responses.
- **Rollback.** Older binaries refuse a policy that uses `incremental` or
  `hold_back_bytes`, because they fail closed. Change the policy back before
  rolling back the binary.
- **Not validated.** This mode has not been validated against live providers or
  SDKs.

### Buffered streams that repeat content

Chat Completions and Anthropic streams carry each piece of text once. OpenAI
Responses and Gemini streams repeat it, so a redaction that rewrote only the
deltas would leave the original in a later event. For these two formats:

- **Every copy is rewritten.** A Responses stream sends the text as
  `response.output_text.delta` events and again whole in
  `response.output_text.done`, `response.content_part.done`,
  `response.output_item.done` and the `output` of `response.completed`
  (likewise refusals, `function_call` arguments and `custom_tool_call` input).
  The assembler registers every one of those copies. A copy whose text equals
  the assembled deltas (or an earlier copy) is inspected once with them, and a
  transform writes the whole replacement into the first delta (the later deltas
  become empty strings) and into each repeated copy. A copy that differs from
  everything before it is inspected as a part of its own, so no copy escapes the
  hooks whatever its event says. All text parts of a Gemini candidate
  (answer text and thought text apart), across chunks and around any function
  call or other part between them, are one part, because the SDKs' text
  accessors join them; a transform writes the whole replacement into the first
  text part and empties the others. The non-streamed Gemini extractor joins a
  candidate's text parts the same way.
- **Characters split across deltas** are joined from their escaped form before
  the hooks see them, so a surrogate pair written as two `\u` escapes in two
  events is one character.
- **Error events are inspected.** The `message` of a Responses `error` event or
  failed response, and of a Gemini `{"error": ...}` chunk, is a part like any
  other (its code and status are left as sent).
- **Metering is unchanged.** Only the string literals of text are rewritten.
  Usage, ids, finish reasons and terminal events are the provider's bytes, and
  every event is re-emitted in its place; an unchanged stream is returned byte
  for byte. The conformance tests run the usage observers over the original and
  the re-emitted fixtures and compare the observations.
- **Comments and padding are dropped when a stream is rewritten.** A
  server-sent-event comment line (`: ...`) is removed from every event of a
  stream the hooks changed, and a Responses delta's `obfuscation` padding is
  emptied, so neither can carry a copy of replaced text. Other provider
  metadata (ids, names, status and finish reasons, usage) is relayed as sent;
  a message from a role other than `assistant` (Responses) or `model` (Gemini)
  is refused.

Anything the assembler does not read is refused (`hook_denied`, rule
`uninspectable`, unless the hook's `on_uninspectable` is `allow`), rather than
passed on:

- Responses: an event type that is not one of the lifecycle, output item,
  content part, text, refusal, function call, custom tool call, reasoning,
  tool-status, audio or `error` events; any field an event, item or part does
  not list (for example a `text` key on a delta, or an unknown item type);
  `response.output_text.annotation.added` and non-empty `annotations` or
  `logprobs` (they index into or repeat the text, which a transform changes);
  an `output_text` field on the response; an `event:` line that does not name the
  event's `type`.
- Gemini: a chunk, candidate, content, part, `functionCall`, `executableCode` or
  `codeExecutionResult` with a field not listed in the extractor (so
  `groundingMetadata`, `logprobsResult` and streamed call arguments
  `partialArgs`/`willContinue` are refused); a `text` that is not a string; an
  `error` chunk with other fields.
- Every streamed format (including Chat Completions, Anthropic and MCP): an
  event that is not unambiguous JSON, a stream whose last event is not
  terminated by a blank line, and a carriage return that is not part of a CRLF
  (the SSE specification ends a line at a lone CR, and a client that follows it
  would read a different stream than the one inspected). CRLF-framed streams
  work and are inspected. For Responses and Gemini also: a duplicate or
  differently cased key in a field the assembler reads, and an SSE field other
  than `data` (and `event` for Responses).
- Buffers over the 8 MiB bound are refused before the hooks run (HTTP 502), as
  for every format.

**The `response` object of a Responses stream.** What the provider or model
produces is inspected: the output items and every repeat of them, refusals,
tool-call arguments, `error` (including `error.message`), `incomplete_details`,
and any field the guide does not list, whatever its name. A number, boolean or
null in an unlisted field passes; a string is a text part that a transform
rewrites in place; an array or object is walked and each string in it is a part
(at most 8 levels and 2000 strings in each field, beyond which the stream is refused). The
provider's own identifiers, enumerations and numbers (`id`, `object`, `status`,
`model`, `service_tier`, `truncation`, `previous_response_id`, `created_at`,
`completed_at`, `max_output_tokens`, `max_tool_calls`, `temperature`, `top_p`,
`top_logprobs`, `parallel_tool_calls`, `store`, `background`) are relayed as
sent while they have their expected JSON type; with another type they are
treated as unlisted fields. No list of allowed values is kept. The caller's own
request, echoed back (`instructions`, `tools`, `tool_choice`, `text`,
`reasoning`, `prompt`, `conversation`, `metadata`, `user`,
`safety_identifier`, `prompt_cache_key`, `billing`, `input`), is relayed as sent:
the transformable-parts extractor does not inspect it as model output or report
it as uninspected. The non-streamed Responses extractor reads only `output` and
treats these fields the same way, so a streamed and a non-streamed response with
the same content get the same decision, the same redacted text and the same
uninspected reports (a test checks this under `non_text: deny` and `allow`).
Model Armor's additional structured views include these echoed fields in both
formats.

Two behaviours differ from before and are deliberate. When a redaction applies
to a Gemini candidate whose text surrounds a function call, the whole
replacement is written into the first text part, so text that followed the call
now comes before it (nothing is duplicated or dropped; a stream no hook changed
is returned byte for byte). And when the transfer of a stream without quota ends
properly in the middle of an event, the partial last event is refused in every
streamed format; Chat Completions and Anthropic used to relay it unseen. Other
broken streams do not get as far as the hooks (see the table above).

Reasoning summaries, reasoning text, audio, code interpreter and MCP call
payloads, image data and `inlineData`/`fileData` parts are reported as
uninspected parts (the ledger's `hooks.uninspected_parts`; `non_text: deny`
refuses them), exactly as the non-streamed extractor reports the same output
items. They are relayed as sent, so a hook never sees or redacts text that only
appears in them.

## Refusals

| Situation | HTTP | Code |
| --- | --- | --- |
| A hook denied (including `uninspectable`, `non_text`, streaming and WebSocket refusals) | 403 | `hook_denied` |
| A hook could not decide and is not `fail_open` | 503 | `hook_unavailable` |
| Hook policies could not be read, or a stored policy no longer validates | 503 | `hook_policy_unavailable` |
| Model Armor response policy withholds an uninspected model-provider error body | Original upstream error status | `UPSTREAM_ERROR_WITHHELD` |

Through an access point the refusal uses the caller's protocol:

| Wire | Shape |
| --- | --- |
| OpenAI Chat, Responses, embeddings | `{"error": {"message", "type": "permission_error", "param": null, "code": "hook_denied"}}` |
| Anthropic Messages | `{"type": "error", "error": {"type": "permission_error", "message", "code": "hook_denied"}}` |
| Gemini | `{"error": {"code": 403, "message", "status": "PERMISSION_DENIED", "details": [{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "HOOK_DENIED", "domain": "aiplex"}]}}` |
| Bedrock | `{"message", "code": "hook_denied"}` with `X-Amzn-ErrorType: AccessDeniedException` |
| MCP `tools/call` | JSON-RPC error `-32001` with `data.reason: "hook_denied"` (or `hook_unavailable`) and the request's `id` |

Every refusal also carries `X-Aiplex-Error-Code` with the upper-case code (`HOOK_DENIED`, `HOOK_UNAVAILABLE`, `HOOK_POLICY_UNAVAILABLE`); the lower-case `code` in the bodies above is unchanged. On the managed native routes
(`/api/v1/llm/native/...`) the body is AIPlex's `{"code": "HOOK_DENIED",
"message": ...}`. The message is the hook's `message` or a fixed default; it
never contains the matched text or any part of the request.

## Order and quota

Where hooks sit among the other checks, for models and for tools, is in
[request lifecycle](request-lifecycle.md). In short: request hooks run after
admission and the grants, before the quota and budget lease, and response hooks
run before the response is delivered. A request refused by a hook reserves no
quota and calls no provider.

For a routed model, request hooks run once, on the first attempt, with the
policies of every backend's surface; later attempts reuse the hooked body (see
[reliability and routing](reliability-and-routing.md#request-and-response-hooks)).
When a hook withholds a provider response, the ledger still records observed
provider usage. A response policy can also refuse an unsupported stream before
the gateway calls the provider.

## Recording

When the gateway records hook observations, the managed ledger record includes
a [`hooks` summary](usage-ledger.md#record-fields) with up to 64 individual
results in execution order. Each result records the
`policy/hook` ID, type, phase, decision (`allow`, `deny`, `transform`, `error`,
`skipped`), matched rule IDs and counts, `duration_ms` and `fail_open_used`.
The aggregate decision and fail-open flag cover every evaluated result.
`omitted_results` counts detail rows discarded at the limit.

A hook result carries the stored `policy_revision` used for that run when
known. Historical results can lack a revision, and synthetic `policy` results
such as `policy/non_text` and `policy/streaming` carry none. A configured hook
that refuses uninspectable input records its own ID and policy revision.
[Fleet rollouts](fleet-rollouts.md#content-policy-rehearsal) verify a named
rehearsal against the recorded hook, phase, rule and revision. A missing
revision leaves the named claim unverified. See [named inspection
rehearsals](inspection-and-request-evidence.md#verify-a-named-inspection-policy)
for historical and routed exchanges.

Filter with `hook_decision` and group
with `group_by=hook_decision` (CLI: `--hook-decision`, `--by hook`). The exchange
span carries `aiplex.hooks.decision`, `aiplex.hooks.count`,
`aiplex.hooks.denied_rule` and `aiplex.hooks.fail_open_used`; metrics
`aiplex.hooks.decisions` and `aiplex.hooks.duration` are labelled by hook type,
phase and decision only ([observability](observability.md)). None of these hold
content or matched text; a test plants a marker in a prompt and in a tool
argument and checks it appears in no record, span, log line, metric label or
error body, masked or denied.

## Shadow mode

A hook policy with `mode: shadow` runs its hooks and records what they would have
done, without changing any traffic. `mode: enforce` is the default. Any other value
is refused at save. Older binaries refuse a policy that has a `mode` field.

```yaml
id: pii-guard-trial
description: See how often the email rule would deny before enforcing it.
scope: {kind: tenant}
mode: shadow
hooks:
  - id: redact
    type: redact
    phases: [request, response]
    redact:
      rules:
        - {id: email, builtin: email, action: mask}
```

- **Separate from enforcement.** Shadow hooks are kept apart from enforcing hooks.
  A shadow policy is skipped before the streaming, `hold_back_bytes`, `non_text`,
  WebSocket refusal, error withholding and coverage rules are applied, so it cannot
  change any of them. An enforcing `incremental` policy keeps its hold-back size
  whatever a shadow policy in the same scope says. A dry run of a shadow policy
  still shows its decisions.
- **Cannot change traffic.** A shadow run returns only ledger results. It returns
  no outcome and no body. A shadow response hook gets a copy of a body that is
  already whole in memory and has no return value. A shadow policy never makes
  AIPlex buffer or inspect a response it would otherwise relay.
- **One hook at a time, on the original content.** Each shadow hook runs alone on
  the caller's original content, not on the output of an enforcing hook. Each one
  writes one result to the receipt with `shadow: true`. The decision is `allow`
  or `skipped`. The first rule is one of these markers, followed by the hook's own
  rules:
  - `would_deny`: the hook would have denied. The decision is `allow`.
  - `would_transform`: the hook would have replaced text. The decision is `allow`.
    The replacement text is not shown.
  - `would_error`: the hook would have failed, for example an unreachable `http`
    sidecar without `fail_open`, or a service that fails open. The decision is
    `skipped`.
  - A body that cannot be inspected is recorded as `would_deny` followed by rule
    `uninspectable` (decision `allow`), because `on_uninspectable` defaults to
    `deny`; when the hook sets `on_uninspectable: allow` it is recorded as
    `skipped` with rule `uninspectable` and no marker.
- **Failures never refuse.** A shadow hook cannot deny, error or transform a
  request or response. A shadow policy that does not decode still fails closed,
  like any stored policy.
- **Request phase.** Shadow request hooks run on the caller's original body. They
  also run when enforcement refuses the request. On a routed model they run once per
  exchange, on the first attempt's body as sent to the backend.
- **Response phase.** A shadow response hook runs when the body is whole in memory
  anyway: a non-streamed JSON response, or a stream that an enforcing policy already
  buffers. Otherwise it is recorded as `skipped` with rule `shadow_not_read`. That
  covers a relayed stream and an `incremental` stream. A raw body (not JSON and not a
  stream) is recorded as `shadow_not_read` only when it is relayed. That is when the
  exchange has no quota lease and the call does not create a resource. Otherwise the
  body is read whole and the shadow hooks run on it. It is then recorded as an
  uninspectable body, as described above (`would_deny` + `uninspectable` by default;
  `skipped` + `uninspectable` with `on_uninspectable: allow`). A provider error or a
  refused request has no response result.
- **Not run on some paths.** Shadow hooks are ignored by the egress callout and
  `ext_proc` paths, which read only enforcing hooks. On a cache hit, shadow response
  hooks run on the cached answer only when an enforcing response hook already inspects
  it. Otherwise the cache hit has no shadow response result.
- **Cost.** Shadow hooks run synchronously before delivery and add their run time.
  Each is bounded by its `timeout_ms`, so the worst case is the sum of them. There
  is no time budget across shadow hooks. `http` and `model_armor` shadow hooks send
  the content to the sidecar or Google's API, as enforcing hooks do.
- **The record.** A shadow result never changes the record's hook decision, its
  fail-open flag or `delivery=withheld`. A record whose only results are shadow
  results has hook decision `none` in the filters. Shadow results count toward the
  64-result receipt cap. They are dropped first and never evict an enforcing result.
- **Metric.** `aiplex.hooks.decisions` uses the existing decision label with the
  values `would_deny`, `would_transform` and `would_error`.
- **Reading the result.** `aiplex requests explain` shows a shadow result as
  `shadow` followed by its decision, for example `shadow allow would_deny (1)`. In
  `-o json` the result has `shadow: true`. The hooks column of the `aiplex usage`
  list leaves shadow rules out. The Console request explanation (Inspection column)
  does not mark shadow results yet. A shadow result appears there like an enforcing
  one, so read `shadow: true` in `aiplex requests explain -o json`.
- **Preview and listing.** The coverage preview has a `shadow_hooks` list, separate
  from `hooks`. `aiplex hooks policies list` has a MODE column, and the detail output
  has a `Mode` line. Policies without a `mode` read as `enforce`. The Console's
  policy list does not show the mode yet.
- **Fleet.** Fleet ignores shadow results when it judges a
  [content-policy rehearsal](fleet-rollouts.md#content-policy-rehearsal). It refuses a
  rollout that names a shadow policy, with reason `policy_is_shadow`.
- **Not validated.** Shadow mode has not been run against live scanners, Model
  Armor or any other live service. Its latency has not been measured.

## API and CLI

| Route | Who | Purpose |
| --- | --- | --- |
| `GET /api/v1/hooks/policies` | operator | List policies with revisions. |
| `GET /api/v1/hooks/policies/{id}` | operator | One policy and its revision. |
| `PUT /api/v1/hooks/policies/{id}` | operator | Create (`If-Match: 0`) or replace (current revision). |
| `DELETE /api/v1/hooks/policies/{id}` | operator | Delete at the current revision. |
| `POST /api/v1/hooks/policies/{id}/test` | operator | Test: `{"texts": [...], "phase": "request", "plane": "llmplex"}` returns the decision, each hook's result and the output texts. The sample is not stored or logged; `http` hooks call their sidecar and `model_armor` calls Google's API. |

```bash
aiplex hooks policies set -f examples/hooks/policy.yaml
aiplex hooks policies list -o wide
aiplex hooks policies test pii-guard --text "mail jane@example.com"
aiplex hooks policies delete pii-guard --yes
aiplex usage records --hook-decision deny -o wide
```

The test route does not dispatch to a model/tool provider or reserve its quota.
It does make real calls to configured hook services, including Model Armor,
which can consume their quota and incur their normal charges. It tests supplied
text samples, not native-body extraction or a complete client initialization
flow.

The Console has a **Hooks** screen (operators only, like the routes): it lists
policies with scope, hooks and revision, creates, replaces and deletes them at the
revision it read (a conflict is shown, never overwritten), and dry-runs a sample
against a chosen policy. The editor takes the JSON document the API returns; a YAML
file is applied with the CLI (`aiplex hooks policies set -f FILE`). The server's
validation message is shown verbatim beside the editor. The sample is sent only to the test route and is kept in
memory only; it is cleared when you leave the screen or choose another policy.

The Go SDK has `ListHookPolicies`, `GetHookPolicy`, `PutHookPolicy`,
`DeleteHookPolicy` and `TestHookPolicy`. `aiplex dev` starts with no hook
policy. See `examples/hooks/`.

## Shadow compatibility and rollback

The v2.3.3 Go, Python and TypeScript SDKs accept responses with shadow
evidence. The old Go type drops the marker. Use a current reader if you need
to distinguish individual observations. Removing a shadow policy leaves
historical results in the ledger.

Strict validators with the v2.3.3 schema reject new keys. Prefer the current
schema. For a reader that must keep the old inspection shape, send
`X-AIPlex-Inspection-View: enforcing` on the affected requests, either from
the reader or its gateway. For example, add the header to
`GET /api/v1/usage/records/{id}`. In 2.4.1 this omits whole shadow results
from usage lists, details and explanations, and omits `shadow_hooks` from
previews. Productivity receipts have no hooks today. The header changes only
the response. It preserves enforcement, accounting and stored evidence.
Default responses still include shadow results. The header cannot repair the
old schema's separate [unknown cost error](control-plane-contract.md#reading-usage-costs).

The v2.3.3 Go SDK drops the policy mode on read. Saving that typed object on
2.4.0 can activate enforcement. On 2.4.1 an edit to a shadow policy must
explicitly set `mode: shadow` or `mode: enforce`. Otherwise the server returns
400 `INVALID_SPEC` without changing the stored revision. Legacy creates and
edits to enforcing policies can still omit the mode.

Follow the [upgrade and rollback steps](compatibility.md#upgrade-from-233).
A 2.3.3 server refuses policies containing any mode. Delete shadow policies
through the newer server before rollback. Never remove just their mode.

## Provider-side guardrails

AIPlex hooks are separate from provider guardrails (Bedrock `guardrailConfig`,
Azure content filters, Gemini safety settings). Those fields are relayed to the
provider like any other field and are not interpreted by hooks. One existing
limit is unrelated to hooks: a Bedrock Converse request on a surface with
token-metered QuotaPlex bounds refuses `guardrailConfig` and other fields whose
token cost cannot be bounded before dispatch.

## Limits and what has not been validated

- Performance has not been measured. Each exchange with an applicable policy
  reads the tenant's hook policies from the resource store, and a `redact` hook
  compiles its operator patterns on each run.
- The Presidio and LLM Guard adapters have not been run against the real
  services (see above).
- Model Armor is qualified against mocked transport using the official client,
  including the existing credential runtime. No live Google API or SDP template
  qualification has been performed. It supports explicit block-only decisions;
  the 500,000-byte bound covers all overlapping inspection views, not just the
  original prompt.
- `buffer` holds the whole response in memory (up to 8 MiB) and removes
  streaming's latency benefit.
- `incremental` holds back up to `hold_back_bytes` of text, and a deny can still
  reach the caller in part when a match is longer than that, is split across
  choices or tool calls, or depends on text further ahead. Streams over 128 KiB
  of text are cut after a partial delivery. Neither the latency nor the cost of
  rescanning has been measured. Live providers and SDKs have not been tested.
- Masking a tool argument string inside a JSON-encoded argument string (OpenAI
  `function.arguments`) replaces text inside that JSON; an operator pattern that
  matches quotes can make it invalid JSON.
- A WebSocket session cannot be used on a scope with any hook (this includes the
  Responses WebSocket mode and Gemini Live).
- Buffered Responses and Gemini streams were tested against the repository's
  recorded fixtures and hand-built streams, not against the live services.
  Server-side grounding (`groundingMetadata`), log probabilities and
  annotations make a stream be refused under `buffer` rather than inspected.
  Object keys inside tool arguments are outside the transformable-parts
  extractor; Model Armor's additional structured view includes them.
  After a transform, offsets that the provider computed on the original text
  (Gemini `citationMetadata` indexes) are not adjusted.
- Hook decisions are not part of QuotaPlex replay: a retried request with the
  same idempotency key runs the hooks again.
