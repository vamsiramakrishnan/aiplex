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

## Provisioned Throughput or pay-as-you-go (`consumption`)

A Google Cloud Vertex AI surface (one with no `provider`, and not
`google-businessaicode` or `google-cloudcode-pa`) can pin how Google bills its
requests with the optional `consumption` field. Vertex AI reads the choice from
the `X-Vertex-AI-LLM-Request-Type` request header
([usage formats](reference/usage-formats/google.md)):

| `consumption` | Header sent | What Google does |
| --- | --- | --- |
| absent (default) | none | Provisioned Throughput first; requests over the order spill over and are billed at pay-as-you-go rates. |
| `"dedicated"` | `dedicated` | Provisioned Throughput only. Requests over the order are refused with HTTP 429 instead of being billed at pay-as-you-go rates. |
| `"shared"` | `shared` | Pay-as-you-go only, even when the project has a Provisioned Throughput order. |

```json
{"surface": {"id": "vertex-pt", "protocol": "google-native", "origin": "https://aiplatform.googleapis.com",
  "api_version": "v1", "project": "my-project", "location": "us-central1", "publisher": "google",
  "models": ["model-a"], "consumption": "dedicated", "operations": [ ... ]}}
```

- **Validation.** Any other value is refused, and so is `consumption` on a
  provider surface (the Gemini Developer API included), on `google-businessaicode`
  and on `google-cloudcode-pa`: those services do not read the header.
- **The operator picks the track, never the caller.** The gateway always removes a
  caller-sent `X-Vertex-AI-LLM-Request-Type` and, when `consumption` is set, sends
  the surface's value on every upstream request of the surface: native passthrough,
  requests translated by a [bridge](#opt-in-cross-protocol-bridges-accesspointmodelbridge-and-backendsbridge)
  (they reach Vertex through the same gateway) and the Live WebSocket upgrade.
  With `consumption` unset no value is sent. The caller's header was already not
  forwarded before this field existed (the gateway forwards an allowlist of
  request headers), so surfaces without `consumption` behave as before.
- **Quota.** The field is part of the stored surface, so changing it changes the
  [QuotaPlex](quotaplex-core.md) configuration digest of the model connection, and
  attempts pinned to the old configuration are not replayed.
- **Billing labels.** According to Google's Provisioned Throughput documentation, request billing labels are not applied
  to traffic served by Provisioned Throughput; use them for pay-as-you-go
  attribution only.
- **Not implemented.** The usage ledger does not record the consumption mode and does
  not read Vertex's reported `trafficType`, so a record does not say whether
  Provisioned Throughput or pay-as-you-go served it; `billing_tier` stays `1p_payg`
  (or what [`model_labels`](usage-ledger.md#server-derived-attribution-billing_tier-workflow_loop-actor_origin)
  say), and a price-based cost estimate for Provisioned Throughput traffic is the
  pay-as-you-go price, not what the order costs. Provisioned Throughput capacity
  (GSUs) is not converted into AIPlex rate limits or quota; configure limits
  yourself. Nothing here has been validated against a live Provisioned Throughput
  order; the header behaviour is covered by hermetic tests
  (`pkg/modelapi/consumption_test.go`).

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

## Google Cloud Code PA surfaces (`google-cloudcode-pa`)

`CloudCodePAOperations` (`pkg/modelapi/cloudcodepa.go`) exposes the Google Cloud Code PA API (`cloudcode-pa.googleapis.com`), which serves Code Assist / Gemini CLI / IDE generation, code completion, onboarding, quota, and metrics operations using `protocol: "google-cloudcode-pa"`, `api_version` in `v1internal`, `v1alpha`, or `v1beta`, and optional `cloud_code_pa` `User-Agent` policy configuration (`client_user_agent`, `user_agent_policy`, `required_user_agent_substring`).

| Operation ID | Method and path | Transport | Action | Metering / behavior |
| --- | --- | --- | --- | --- |
| `cloudcodepa.generateContent` | `POST /{version}:generateContent` | `http` | `invoke` | Enveloped `{"model","project","request"}` (`gemini-text` / `gemini-agentic-text` bounds). |
| `cloudcodepa.streamGenerateContent` | `POST /{version}:streamGenerateContent` | `sse` | `invoke` | Streamed SSE generation with immediate flush (`X-Accel-Buffering: no`). |
| `cloudcodepa.completeCode` | `POST /{version}:completeCode` | `http` | `invoke` | Code completion generation (enveloped body). |
| `cloudcodepa.generateCode` | `POST /{version}:generateCode` | `http` | `invoke` | Code generation (enveloped body). |
| `cloudcodepa.countTokens` | `POST /{version}:countTokens` | `http` | `read` | Stateless control operation (`request-count` only). |
| `cloudcodepa.loadCodeAssist` | `POST /{version}:loadCodeAssist` | `http` | `read` | Stateless onboarding/configuration discovery (`request-count` only). |
| `cloudcodepa.onboardUser` | `POST /{version}:onboardUser` | `http` | `invoke` | Stateless user onboarding control op (`request-count` only). |
| `cloudcodepa.retrieveUserQuota` | `POST /{version}:retrieveUserQuota` | `http` | `read` | Stateless quota status read (`request-count` only). |
| `cloudcodepa.recordCodeAssistMetrics` | `POST /{version}:recordCodeAssistMetrics` | `http` | `invoke` | Stateless telemetry/metrics write (`request-count` only). |

Access points expose both the native `google-cloudcode-pa` wire at `/ap/{id}/v1internal:{method}` (injecting `native_model` into code-assist payloads when absent) and a Google GenAI facade via `TranslateGenAIToCloudCodePA` (`generateContent`, `streamGenerateContent`, `countTokens`), enforcing camelCase normalization and rejecting mismatched path/body `model` or `project` values fail closed.

## Legacy FIM `/v1/completions` operations

`pkg/modelapi/ops_openai_utility.go` supports Fill-In-the-Middle (FIM) text completion routes alongside Chat Completions and Responses:

- `openai.v1.completions` — `POST /v1/completions` (`ProviderOpenAI`)
- `azure.v1.completions` — `POST /openai/deployments/{model}/completions` (`ProviderAzureOpenAI`)
- `compat.completions` — `POST {base}/completions` (`ProviderOpenAICompatible`, requiring `provider.usage_semantics: "openai"` or `"deepseek"` under token profiles)

On token-metered surfaces (`openai-text` / `openai-agentic-text`), `quotaOpenAICompletionsOutput` requires an inline string `prompt` (or 1..16 strings), optional `suffix`, `n=1` (when present), `max_tokens > 0`, and `stream_options.include_usage: true` when `stream: true`. Usage is recorded cumulatively on SSE streams and unary responses.

## Opt-in cross-protocol bridges (`AccessPointModel.bridge` and `backends[].bridge`)

An access-point model can configure `bridge` (`pkg/modelapi/bridge/`) at the top level (`AccessPointModel.bridge`) or per backend on a routed model (`backends[].bridge`) to translate requests, unary responses, and incremental SSE streams between supported client and provider wire protocols:

- **`genai-to-anthropic`** — Accepts Google GenAI `generateContent` and `streamGenerateContent` requests (JSON or SSE), translates system instructions, contents/parts, function tools, `generationConfig`, and thinking controls (`thinkingBudget` or `thinkingLevel` -> Anthropic `thinking` + `output_config.effort`) into Anthropic Messages (`anthropic-messages` / `vertex-anthropic-messages`), and translates Anthropic unary or incremental SSE responses back into GenAI responses/SSE chunks. Other GenAI methods and unsupported fields (`cachedContent`, `safetySettings`, `responseMimeType != "text/plain"`, etc.) fail closed (`400`).
- **`openai-chat-to-anthropic`** — Accepts OpenAI Chat Completions requests (`/v1/chat/completions`), translates messages, tool calls/choices, `max_completion_tokens` / `max_tokens`, stop sequences, and `reasoning_effort` (`minimal`/`low`/`medium`/`high`/`xhigh` -> `thinking: {"type": "adaptive"}` + `output_config.effort`), and translates Anthropic unary or incremental SSE responses back into Chat Completions JSON/SSE (`anthropic-messages` / `vertex-anthropic-messages`). Requests with `store: true`, `n != 1`, non-`text` `response_format`, or `parallel_tool_calls` fail closed (`400`).
- **`anthropic-to-openai-chat`** — Accepts Anthropic Messages requests (`anthropic-messages`) and translates `system`, `messages` (text, base64 images, `thinking`, `redacted_thinking`, `tool_use`, `tool_result`), `max_tokens`, `temperature`, `top_p`, `stop_sequences`, `tools`, `tool_choice` (including `disable_parallel_tool_use` -> `parallel_tool_calls`), `thinking` / `output_config.effort` (-> `reasoning_effort`), and `metadata.user_id` into OpenAI Chat Completions (`openai-chat-completions`), converting unary and SSE responses back to Anthropic Messages. Valid `cache_control` annotations (top-level or block-level) are accepted, validated (still rejected on `thinking`/`redacted_thinking`), and stripped when translating to OpenAI. Requests carrying `top_k` or unsupported top-level fields (`context_management`, `service_tier`, `anthropic_version`, `mcp_servers`, `container`) fail closed (`400`).
- **`anthropic-to-genai`** — Accepts Anthropic Messages requests (`anthropic-messages`) and translates `system` (-> `systemInstruction`), `messages` (`user`/`model` roles, text, `inlineData`, `thought`/`thoughtSignature`, `functionCall`, `functionResponse`), `tools` (-> `functionDeclarations`), `tool_choice` (-> `toolConfig.functionCallingConfig`), and `generationConfig` (`maxOutputTokens`, `temperature`, `topP`, `topK`, `stopSequences`, and `thinkingConfig`) into Google GenAI (`google-genai`), converting GenAI unary and incremental SSE responses back to Anthropic Messages. Valid `cache_control` annotations (top-level or block-level) are accepted, validated, and stripped when translating to GenAI. Requests carrying `metadata`, `disable_parallel_tool_use: true`, or unsupported top-level fields (`context_management`, `service_tier`, `anthropic_version`, `mcp_servers`, `container`) fail closed (`400`).

**Mixed-protocol routing, failover, and streaming invariants.** Bridge compatibility is validated at access-point save time (`validateModelBridgeSurface` for single-backend models; `validateRoutedModel` for `backends[].bridge`), allowing a routed model to pair native and bridged backends (for example, failing over an Anthropic Messages route across native Anthropic, `anthropic-to-openai-chat`, and `anthropic-to-genai` backends). Inside `bridge.ResponseWriter`, upstream HTTP errors (`status >= 400`, `< 200`, or `3xx`) pass through without response synthesis or fabricated completions. A stream that breaks off, or that has an event without a translation, ends with an error event in the caller's protocol and a [broken transfer](access-points.md#response-headers), never with a synthesized stop. `serveRoutedModel` retries or fails over before committing headers to the client (`rw.committed`). See [reliability and routing](reliability-and-routing.md).

## Model capabilities and dynamic discovery (`/v1/models` and `/v1beta/models`)

Surfaces and access-point model aliases can declare capability bounds and default tier hints without synthesizing zero values when unknown (`pkg/modelapi/catalog.go`, `internal/api/access_point_models.go`):

- **Surface & access-point schema (`Surface.model_capabilities`, `AccessPointModel.capabilities`).** A `Surface` accepts up to 256 `model_capabilities` entries keyed by native model ID, each containing optional `input_token_limit` (`1..100,000,000`), `output_token_limit` (`1..100,000,000`), `thinking_supported` (`bool`), and `default_tier` (`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`, for example `"primary"`, `"flash"`, or `"flashLite"`). An access-point entry (`models[].capabilities`) overrides individual fields via `modelapi.MergeModelCapabilities`; unset fields remain `nil`/omitted and are never reported as `0` or `false`.
- **Wire projections (`Cache-Control: no-store`).**
  - `GET /ap/{id}/v1/models` (OpenAI shape, or Anthropic shape when `anthropic-version` is set) attaches `"capabilities": {"input_token_limit", "output_token_limit", "thinking_supported", "default_tier"}` when at least one capability field is known.
  - `GET /ap/{id}/v1beta/models` (Google GenAI shape) projects known fields onto top-level `"inputTokenLimit"`, `"outputTokenLimit"`, `"thinking"`, and `"defaultTier"`.
- **Dynamic `AccessPolicy` filtering.** `listedModels` evaluates the tenant's compiled `AccessPolicy` rules on every discovery request against the verified caller (`caller.kind`, verified `groups` with fail-closed `groups_known`), `AccessPoint`, `ModelFacts`, and `SurfaceFacts` (matching direct invocation checks). Disallowed models disappear from `/v1/models` and `/v1beta/models` immediately without waiting for MDM re-push; if compiled policies fail to load, discovery fails closed by returning an empty list.

```sh
# Configure capabilities at the surface level and override per access-point model
aiplex llm surfaces create anthropic-vertex --provider anthropic \
  --models claude-sonnet-5-5 \
  --input-token-limit 200000 --output-token-limit 16384 \
  --thinking-supported --default-tier primary \
  --model-label claude-sonnet-5-5:billing_tier=3p_payg \
  --secret-ref anthropic-api-key

aiplex access-points create eng --allow-groups platform-eng \
  --model claude-fast=anthropic-vertex:claude-sonnet-5-5 \
  --input-token-limit 200000 --output-token-limit 8192 --thinking-supported
```

## Opt-in Anthropic prompt-cache breakpoint injection (`prompt_cache_injection`)

Surfaces targeting Anthropic Messages (`anthropic-messages` or `vertex-anthropic`) can configure `prompt_cache_injection`: `"off"` (default) or `"auto"` (rejected at surface validation on all other protocols):

- **CLI flag:** `aiplex llm surfaces create ... --prompt-cache-injection auto` (or `off`).
- **Bridged request application:** When requests arrive over `genai-to-anthropic` or `openai-chat-to-anthropic` targeting an eligible surface with `prompt_cache_injection: "auto"`, `TranslateRequestWithOptions` invokes `InjectAnthropicPromptCache` (`pkg/modelapi/bridge/prompt_cache.go`).
- **Deterministic 4-breakpoint budget:** Preserves any caller-supplied `cache_control` markers and counts them toward Anthropic's `4`-breakpoint limit. Remaining capacity is injected in deterministic order:
  1. System prompt (`system` string wrapped as a `text` block, or the last eligible `text` block in `system[]`).
  2. The last definition in `tools[]`.
  3. The latest eligible message content block (`text`, `tool_result`, `tool_use`, or `image`; `thinking`, `redacted_thinking`, and empty `text` blocks are skipped).

## Billing labels on Vertex AI calls (`billing_labels`)

Google Cloud surfaces stamp server-set `aiplex_surface`, `aiplex_access_point` and `aiplex_tenant` labels on outgoing calls: in the body `labels` of `models.generateContent` and `models.streamGenerateContent` for `publisher: google`, and in the `X-Vertex-AI-Labels` header of `models.rawPredict` and `models.streamRawPredict` for `publisher: anthropic`. A caller's `aiplex_*` labels are removed. `"billing_labels": false` on the surface stops AIPlex adding labels; the field is refused on Business AI Code, Cloud Code PA and provider surfaces, which never carry them. Keys, sanitizing and limits (pay-as-you-go only, the partner header unverified, nothing validated against a live billing export) are in [Billing labels on Vertex AI calls](usage-ledger.md#billing-labels-on-vertex-ai-calls).

## Authorization and credentials

`NewGateway` requires a trusted request-context resolver, an authorizer, a
server-side token source and a network-policy HTTP client. Request context must
bind `ResourceID` to the surface ID. The authorizer sees the exact path/body
model or agent, requested resource, referenced history/cache/operation resources,
and Cloud Storage URIs before credentials or upstream network activity.

Bodies and native response fields remain unchanged (except for the explicit
allowlisted `google-businessaicode` normalization documented above and the
[`results_url` of an Anthropic batch](model-batches.md#settlement)). Duplicate JSON keys,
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
reconnect explicitly. A longer lifetime does not extend the wait for the response
headers, which has its own limit of five minutes by default
([time limits](connected-plexes.md#time-limits-for-upstream-calls)).

## Stateful isolation

Stateful surfaces require an `Ownership` adapter. Bind/check keys include tenant,
principal, surface, resource kind and upstream ID. Successful creation responses
are bound before delivery; streamed creation IDs are bound before forwarding the
creation event. Reads, updates, deletion, cancellation, prior interaction/response
IDs, cached-content references, long-running prediction operation names and Live
resumption handles require matching ownership. Cross-tenant or cross-principal
resource reuse fails before upstream credential acquisition.

The API keeps one owner for each surface, resource kind and upstream ID. Saving the
surface again, also with other settings, changes no owner: callers go on using
their files, batches, stored responses and caches. An ID stays with its first owner
on that surface. If the provider gives the same ID to a second caller, that answer
is withheld: a server may let its clients choose IDs. A server that numbers its
responses repeats IDs after a restart, and a surface that moves to another such
server meets them again. Save the surface under a new ID then. Otherwise the first
owner can read what a later caller makes under the same ID.

Native list endpoints expose shared provider resources, so they require an
explicit `AllowShared` authorization decision in addition to ordinary operation
authorization. Deployment-wide list visibility is not implied by owning one ID.

An ownership adapter must be durable for production. The in-memory test adapter
is a fixture, not a restart-safe ownership authority. If binding a newly created
provider ID fails, the response is withheld; operators need reconciliation for
the already-created upstream resource rather than pretending the create rolled
back. Background Interactions cancellation can still incur consumed-token cost.

## Saved surfaces are decoded once per change

Every model call reads the saved surface from the store. Each API process keeps the decoded and
validated form, and uses it only while the stored specification is byte for byte the same, so a
change, a delete or a recreation applies to the next call. Failures are not kept. The cache holds at
most 4096 surfaces and 16 MiB of specifications and evicts arbitrary entries when full. A
specification over 64 KiB is decoded on every call.

## A request body is read and checked once

An access point reads a JSON model request once and checks it in one pass: valid JSON, no object with
a repeated key (also when two keys differ only in case or in escapes), and at most 128 nested objects
and arrays. The same pass finds the top-level fields, and the model gateway behind the access point
uses them instead of reading the body again. This holds for the wires whose JSON body names the model.
Where the path names it (GenAI, Bedrock, Azure deployment routes), the model gateway copies the body
once more, and its own pass is the one that checks it; an Azure deployment route checks it twice.
Replacing an alias by the native model name and adding `stream_options.include_usage` each copy the
body once and check only what they put in. Every other byte reaches the provider as it was sent.

A hook that changes a request, a bridge and the response cache work on a body of their own and check
it again. Quota checks of token-metered surfaces still decode the messages of a request.

A declared `Content-Length` takes at most 64 KiB of memory before any of the body has arrived. After
that, memory is at most four times what was received and never more than the body limit needs.

## Usage observations

Observers receive upstream-reported counters only. Input/output/thought/cache
counters stay separate; missing usage is unknown rather than an invented zero.
Native SSE frames are preserved exactly. The stream reader bounds each frame
together with any withheld tail. A short write or reported flush failure stops
the relay before another upstream read. A disconnect before the provider's last
event cannot create final usage or a refund. From that event on the reported usage is
final, even if the caller leaves before the end of the answer has reached it.

The gateway checks the provider's event sequence before publishing final usage.
Chat Completions requires `[DONE]`. Messages requires an ordered `message_start`,
a final `message_delta` with output usage and `message_stop`. Bedrock ConverseStream
requires `messageStop` with a stop reason before its single usage metadata event.
This ordering follows the local fixtures and remains unverified against live AWS.
Image streams must complete exactly the requested number of images.
Error events, malformed frames
and data after a closing sentinel invalidate terminal evidence. Advisory SSE
relays preserve native bytes. Under an execution lease, the gateway withholds
the final frames until a clean end and durable acknowledgement. Without them the
stream ends with an error event and a broken transfer
([access points](access-points.md#response-headers)).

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

Google Cloud and `google-businessaicode` surface validation, `google-cloudcode-pa` (`v1internal`) code-assist & GenAI translation, FIM `/v1/completions`, all four symmetric cross-protocol bridges (`genai-to-anthropic`, `openai-chat-to-anthropic`, `anthropic-to-openai-chat`, `anthropic-to-genai`) plus per-backend `backends[].bridge` mixed-protocol routing, opt-in `prompt_cache_injection` (4-breakpoint cap preserving caller `cache_control` markers), Vertex AI `consumption` header pinning (no live Provisioned Throughput order was used), `model_capabilities` / `AccessPointModel.capabilities` merge preserving unknown `nil` fields, live `AccessPolicy` discovery filtering on `/v1/models` and `/v1beta/models`, response-wrapped SSE unwrapping, seat-tier enforcement, and QuotaPlex lease settlement are validated against hermetic mock upstreams under `-race`. Live Google Cloud `businessaicode.googleapis.com`, `cloudcode-pa.googleapis.com`, Vertex AI, OpenAI `/v1/completions` / Chat Completions, and Anthropic endpoints were not called in CI.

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
