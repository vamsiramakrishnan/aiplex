# Native model surfaces

LLMPlex uses `pkg/modelapi` to expose explicit, protocol-native model operations.
A `Surface` binds an operator-approved origin, project, location, API version,
models/agents and operation allowlist. Operations contain method/path/transport,
state behavior and a primary-source documentation URL. Callers cannot supply an
arbitrary upstream URL or override the configured project/location.

The catalog is intentionally separate from availability: selecting an operation
asserts that the deployment operator has validated that model, region and account.
It is not evidence that every Model Garden model supports every operation. A new
model can be configured without changes to the transport, but no
undocumented product availability or API method is presumed.

## Native operations

`GoogleOperations` includes:

- Publisher-model generation, streaming generation, embeddings, token counting
  and token listing, predictions, raw predictions and streaming raw predictions.
- Deployed-endpoint generation/prediction/token operations.
- Interactions create/list/get/cancel/delete, background workflows, history,
  streamed creation and reconnect through native query parameters/event IDs.
- Cached-content create/list/get/update/delete.
- Batch prediction jobs create/list/get/cancel/delete.
- Tuning jobs create/list/get/cancel.
- Long-running predictions and `fetchPredictOperation`, plus operation retrieval,
  cancellation and deletion.
- Cloud OpenAI-compatible Chat Completions; opt-in Responses create/get/delete
  contract documented for supported partner models. This is not a claim that
  Gemini or future OpenAI models support Responses.
- A functional Live WebSocket relay with initial setup/model validation,
  resumption-handle ownership, bounded message size and session duration.

Cloud Interactions is supported on `global`, `us`, and `eu`, with the documented
origins. It is not mapped to a single region. The current Cloud reference uses
`v1`; a deployment may explicitly select another documented version as a separate
profile. Gemini Developer API Files is not fabricated as a Cloud `/files` route.
Cloud Storage media references and RAG media upload have distinct contracts.

## Google Cloud Business AI Code surfaces

`BusinessAICodeOperations` exposes the Google Cloud Business AI Code API
(`businessaicode.googleapis.com`), which backs Antigravity and Gemini Enterprise
[AI developer tools](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings).
A Business AI Code `Surface` is a Google Cloud surface (`surface.provider` must
be omitted) with `protocol: "google-businessaicode"` and `Surface.ProviderID()`
returning `"google-businessaicode"`.

| Field | Rules |
| --- | --- |
| `protocol` | `"google-businessaicode"` (required when `business_ai_code` is set). |
| `api_version` | Version token (`v1`, `v1alpha`, `v1beta`, `v1main`, etc.). Management operations (`fetchConfig`, `postFetchConfig`, `fetchLicenses`, `selfAssignLicense`, `sendGlobalTelemetry`) are rejected on `"v1main"`, which exposes `PredictionService` only. |
| `project`, `location` | Required Google Cloud project ID and location token (such as `"global"`, `"us"`, `"eu"`). `publisher`, `endpoint` and `agents` are not used and are rejected. |
| `origin` | Canonical HTTPS origin (`"https://businessaicode.googleapis.com"` for `global`, `"https://businessaicode.<location>.rep.googleapis.com"` for regional endpoints, or a Private Service Connect / VPC-SC / sovereign cloud origin approved in `endpointpolicy`). |
| `models` | Allowed experience/model IDs (required when generation operations are enabled), such as `"gemini-3.8-flash-low"`, `"claude-opus-5-5"` or `"claude-sonnet-5-5"`. |
| `business_ai_code.user_tier` | Optional pinned requested entitlement tier (`entitlement.userTier`), for example `"gcp-ge-standard-tier"` or `"gcp-ge-plus-tier"`. Injected when the supported wire omits it and enforced against caller-supplied values. Google independently determines the upstream identity's entitlement and billing; this field does not prove seat access. |
| `business_ai_code.allowed_user_tiers` | Optional allowlist of caller-supplied `entitlement.userTier` values (for example `["gcp-ge-standard-tier", "gcp-ge-plus-tier"]`) when `user_tier` is not pinned. Generation operations require `user_tier` or at least one `allowed_user_tiers` entry; when both are set, `user_tier` must appear in `allowed_user_tiers`. |
| `business_ai_code.client_user_agent` | Optional operator-configured `User-Agent` value (no hardcoded binary version is injected when unset). |
| `business_ai_code.user_agent_policy` | Optional `User-Agent` policy: `"passthrough"`, `"default"` (set `client_user_agent` when inbound `User-Agent` is absent), `"override"` (always set `client_user_agent`), or `"require_substring"` (set `client_user_agent` when `required_user_agent_substring` is absent). |
| `limits` | Optional per-surface `{"max_body_bytes", "max_sse_frame_bytes", "max_stream_seconds"}` overriding gateway defaults. |

### Operation catalog

Operators select an explicit subset of `BusinessAICodeOperations` on each surface:

| Operation ID | Method and path | Transport | Action | Quota metering | Notes |
| --- | --- | --- | --- | --- | --- |
| `businessaicode.generateContent` | `POST /{version}/projects/{project}/locations/{location}:generateContent` | `http` | `invoke` | Request count, `gemini-text` token profile | Flat allowlisted Gemini body + `aicode.experience` + `entitlement.userTier`. |
| `businessaicode.streamGenerateContent` | `POST /{version}/projects/{project}/locations/{location}:streamGenerateContent` | `sse` | `invoke` | Request count, `gemini-text` token profile | Streamed SSE (`X-Accel-Buffering: no`). |
| `businessaicode.queryConfig` | `POST /{version}/projects/{project}/locations/{location}:queryConfig` | `http` | `read` | Request count | `PredictionService.QueryConfig`. |
| `businessaicode.getQueryConfig` | `GET /{version}/projects/{project}/locations/{location}:queryConfig` | `http` | `read` | Request count | GET variant; rejects non-empty request bodies. |
| `businessaicode.fetchQuotaStatus` | `POST /{version}/projects/{project}/locations/{location}:fetchQuotaStatus` | `http` | `read` | Request count | `PredictionService.FetchQuotaStatus`. |
| `businessaicode.getQuotaStatus` | `GET /{version}/projects/{project}/locations/{location}:fetchQuotaStatus` | `http` | `read` | Request count | GET variant; rejects non-empty request bodies. |
| `businessaicode.fetchConfig` | `GET /{version}/projects/{project}/locations/{location}:fetchConfig` | `http` | `read` | Request count | `ManagementService.FetchConfig` (`v1alpha` / `v1beta` only). |
| `businessaicode.postFetchConfig` | `POST /{version}/projects/{project}/locations/{location}:fetchConfig` | `http` | `read` | Request count | POST variant (`v1alpha` / `v1beta` only). |
| `businessaicode.fetchLicenses` | `GET /{version}:fetchLicenses` | `http` | `read` | Request count | `ManagementService.FetchLicenses`; permitted only on `location: "global"` (`https://businessaicode.googleapis.com`) and `v1alpha` / `v1beta`. |
| `businessaicode.selfAssignLicense` | `POST /{version}/projects/{project}/locations/{location}:selfAssignLicense` | `http` | `invoke` | Request count | `ManagementService.SelfAssignLicense` (`v1alpha` / `v1beta` only). Omit to block developer seat self-assignment. |
| `businessaicode.sendTelemetry` | `POST /{version}/projects/{project}/locations/{location}:sendTelemetry` | `http` | `invoke` | Request count | Regional telemetry (`PredictionService` / `TelemetryService`). |
| `businessaicode.sendGlobalTelemetry` | `POST /{version}:sendTelemetry` | `http` | `invoke` | Request count | Global telemetry (`v1alpha` / `v1beta` only). |

**Blocking seat self-assignment at the gateway.** Google Cloud's predefined IAM roles for AI developer tools bundle `businessaicode.locations.selfAssignLicense` alongside inference permissions, forcing organizations that disallow self-service seat claims to author and maintain custom GCP IAM roles. Because `pkg/modelapi` fails closed (`404 UNSUPPORTED_OPERATION`) on any operation absent from `surface.operations` before acquiring upstream credentials, omitting `businessaicode.selfAssignLicense` from the surface blocks developer seat self-assignment directly at AIPlex while keeping standard predefined IAM roles upstream.

**Request normalization.** Business AI Code generation endpoints reject top-level `"model"`, `"project"` and `"safetySettings"` fields with `400` and instead select the model through `{"aicode":{"experience":"<id>"}}` and the seat tier through `{"entitlement":{"userTier":"<tier>"}}`. Both native Business AI Code requests and translated Google GenAI client requests (`TranslateGenAIToBusinessAICode`) enforce a strict top-level field allowlist (`contents`, `systemInstruction` / `system_instruction`, `tools`, `toolConfig` / `tool_config`, `generationConfig` / `generation_config`, `labels`, `aicode`, `entitlement`), verify that `aicode.experience` (and any GenAI inline `model`) matches the surface allowlist and bound path model, strip `model`, `project` and `safetySettings` on translated GenAI calls, and reject unrecognized or unvalidated fields (such as `cachedContent` or case-colliding security field spellings) fail-closed before dispatch. Inbound `X-Aicode-Trajectory-Id` and `X-Aicode-Request-Id` headers are validated (`[A-Za-z0-9._:-]{1,256}`) and preserved.

### Example `model-surface` with delegated WIF STS

Pair the surface with a `gcp-wif-sts` identity profile (`subject_token_source: "inbound_jwt"`) in `AIPLEX_CONNECTIONS_FILE` so AIPlex exchanges the caller's verified workforce JWT for a user-scoped Google Cloud token (allowing `businessaicode.googleapis.com` to verify the user's seat license) and stamps `billing_project` as `X-Goog-User-Project` for overage billing (see [Google native agent governance](google-agent-governance.md) and [harness onboarding](harness-onboarding.md)):

```json
{
  "surface": {
    "id": "baic-global",
    "protocol": "google-businessaicode",
    "origin": "https://businessaicode.googleapis.com",
    "api_version": "v1beta",
    "project": "ge-prod",
    "location": "global",
    "models": [
      "gemini-3.8-flash-low",
      "claude-opus-5-5",
      "claude-sonnet-5-5"
    ],
    "business_ai_code": {
      "user_tier": "gcp-ge-plus-tier",
      "allowed_user_tiers": [
        "gcp-ge-standard-tier",
        "gcp-ge-plus-tier"
      ],
      "client_user_agent": "antigravity/cli/1.2.15 (aidev_client; auth_method=gcp)"
    },
    "operations": [
      {
        "id": "businessaicode.generateContent",
        "method": "POST",
        "path": "/{version}/projects/{project}/locations/{location}:generateContent",
        "transport": "http",
        "action": "invoke",
        "source_url": "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings"
      },
      {
        "id": "businessaicode.streamGenerateContent",
        "method": "POST",
        "path": "/{version}/projects/{project}/locations/{location}:streamGenerateContent",
        "transport": "sse",
        "action": "invoke",
        "source_url": "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings"
      },
      {
        "id": "businessaicode.fetchQuotaStatus",
        "method": "POST",
        "path": "/{version}/projects/{project}/locations/{location}:fetchQuotaStatus",
        "transport": "http",
        "action": "read",
        "source_url": "https://docs.cloud.google.com/gemini/enterprise/docs/business-audit-logging"
      },
      {
        "id": "businessaicode.fetchConfig",
        "method": "GET",
        "path": "/{version}/projects/{project}/locations/{location}:fetchConfig",
        "transport": "http",
        "action": "read",
        "source_url": "https://docs.cloud.google.com/gemini/enterprise/docs/business-audit-logging"
      },
      {
        "id": "businessaicode.fetchLicenses",
        "method": "GET",
        "path": "/{version}:fetchLicenses",
        "transport": "http",
        "action": "read",
        "source_url": "https://docs.cloud.google.com/gemini/enterprise/docs/business-audit-logging"
      }
    ]
  },
  "identity_ref": "ge-workforce-wif-sts",
  "billing_project": "ge-overage-billing"
}
```

## Authorization and credentials

`NewGateway` requires a trusted request-context resolver, an authorizer, a
server-side token source and a network-policy HTTP client. Request context must
bind `ResourceID` to the surface ID. The authorizer sees the exact path/body
model or agent, requested resource, referenced history/cache/operation resources,
and Cloud Storage URIs before credentials or upstream network activity.

Bodies and native response fields remain unchanged (except for the explicit
allowlisted `google-businessaicode` normalization documented above). Duplicate JSON keys,
ambiguous security field spellings and conflicting path/body models are denied.
The gateway strips inbound credentials and untrusted billing/identity headers,
injects its configured upstream token and optional administrator-pinned
`X-Goog-User-Project`/`X-Goog-Request-Params`, refuses redirects and does not retry
mutating calls. Use the narrowest server/agent credentials the upstream supports.

`Surface.DataPrefixes` explicitly permits Cloud Storage URI prefixes used by
media, batch input/output and tuning datasets. The default permits none. Prefix
comparison respects bucket/path boundaries and rejects ambiguous traversal. The
body validator conservatively treats JSON string values beginning `gs://` as
resource references, including a user text value consisting of such a URI.

Use `endpointpolicy.Policy.StreamingClient` for HTTP/SSE. Streamed `text/event-stream`
responses set `X-Accel-Buffering: no` (and `Cache-Control: no-cache, no-transform`
when absent) and flush frames immediately so reverse proxies do not buffer token
streams. `NewLiveDialer` accepts the same policy's dial-time network boundary and an
optional verified TLS config; it never enables ambient proxies. A Live operation
cannot be enabled without a functional WebSocket transport. Stream lifetime defaults
to 30 minutes and is configurable from one second to 24 hours; long sessions
reconnect explicitly.

## Stateful isolation

Stateful surfaces require an `Ownership` adapter. Bind/check keys include tenant,
principal, surface, resource kind and upstream ID. Successful creation responses
are bound before delivery; streamed creation IDs are bound before forwarding the
creation event. Reads, updates, deletion, cancellation, prior interaction/response
IDs, cached-content references, long-running prediction operation names and Live
resumption handles require matching ownership. Cross-tenant or cross-principal
resource reuse fails before upstream credential acquisition.

Native list endpoints expose shared provider resources, so they require an
explicit `AllowShared` authorization decision in addition to ordinary operation
authorization. Deployment-wide list visibility is not implied by owning one ID.

An ownership adapter must be durable for production. The in-memory test adapter
is a fixture, not a restart-safe ownership authority. If binding a newly created
provider ID fails, the response is withheld; operators need reconciliation for
the already-created upstream resource rather than pretending the create rolled
back. Background Interactions cancellation can still incur consumed-token cost.

## Usage observations

Observers receive upstream-reported counters only. Input/output/thought/cache
counters stay separate; missing usage is unknown rather than an invented zero.
Native SSE frames are preserved exactly. A disconnected stream without terminal
usage does not manufacture a completion or refund.

`Cumulative=true` marks stateful resource/session snapshots. Repeated retrieval
of the same interaction is not additional spend. An accounting consumer must
reconcile/deduplicate cumulative snapshots by resource and event semantics rather
than summing every observation. `Observe` is telemetry; it is not a quota ledger
or reservation protocol. Admission, budgets and settlement are the job of
[QuotaPlex](quotaplex-core.md), a separate, opt-in module.

## Validation status

For client steering, mandatory access-point admission, IAP and inspection, see
[enforced egress](enforced-egress.md). Native BAIC protocol support does not
redirect an installed client's Google requests or preserve its original login.

Google Cloud and `google-businessaicode` surface validation, GenAI-to-Business-AI-Code
translation, response-wrapped SSE unwrapping, seat-tier enforcement and QuotaPlex
lease settlement are validated against hermetic mock upstreams under `-race`. Live
Google Cloud `businessaicode.googleapis.com` subscription endpoints and Vertex AI
endpoints were not called in CI.

## Primary references

- https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings
- https://docs.cloud.google.com/gemini/enterprise/docs/business-audit-logging
- https://docs.cloud.google.com/iam/docs/roles-permissions/businessaicode
- https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/models/interactions-api
- https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/capabilities/interactions
- https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/start/openai
- https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/partner-models/grok/responses
- https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/models/live-api
- https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/rest
- https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/rest/v1/projects.locations.publishers.models/embedContent
- https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/rest/v1/projects.locations.cachedContents
