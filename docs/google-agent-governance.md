# Google native agent governance

The `pkg/governance/google` adapters call Google's actual Agent Registry, IAP,
Agent Identity and Agent Identity Credentials APIs. They import public Aiplex
contracts only. Authentication identity, registry inventory, topology bindings,
and access policy are separate constructs.

| Construct | Meaning | Implementation |
| --- | --- | --- |
| Agent Identity | SPIFFE identity, native signed assertion and optional certificate binding | Existing inbound `pkg/agentidentity`; outbound `NewNativeClient` below |
| Agent Registry Service | User-managed registration resulting in a Google-generated Agent, MCP server or Endpoint resource | Native create/get/list/patch/delete |
| Registry Binding | Directed source Agent URN to target Agent/MCP/Endpoint URN; optional auth-provider association | Native create/get/list/patch/delete |
| Discovery resource | Google-assigned resource name and immutable registry identifier | Native Agent/MCP/Endpoint list/get using v1; Skill list/get using the documented v1alpha surface |
| Registry application policy | Administrative access to an `aiApplications` resource | Native get/set IAM policy |
| IAP destination policy | IAM authorization evaluated for registered-destination egress | Native get/set policy through `iap.googleapis.com` |
| Auth provider | Managed external OAuth/API-key credential configuration | Credential-sensitive Agent Identity v1 library driver |
| Delegated user credential | Credential requested for an explicitly authorized user by an explicitly authorized agent | Typed Credentials API retrieve/finalize library client |
| Agent Gateway | Routing/enforcement infrastructure that must actually be attached to workload traffic | Typed `GovernanceLink` reference; this package does not provision a gateway or claim that enforcement is active |

## Host configuration and native operations

Construct a `nativeapi.Client` with an explicit constrained HTTP transport and an
operator-selected credential adapter. Select the correct origin for each driver:

| Constructor | API origin | Configuration |
| --- | --- | --- |
| `google.New` | `https://agentregistry.googleapis.com` | Exact project ID/number and location |
| `google.NewIAP` | `https://iap.googleapis.com` | Exact numeric project number and registry resource location |
| `google.NewIdentityManager` | `https://agentidentity.googleapis.com` | Exact project/location; credential-sensitive operations only |
| `google.NewCredentialsClient` | `https://agentidentitycredentials.googleapis.com` | Exact project/location, exact allowed agent principals, mandatory delegated-user authorizer |

`Config` supports `project`, `location`, `allowed_identifiers`,
`allowed_agent_principals`, `allowed_roles`, and
`allow_non_atomic_mutations`. Allowlisted registry identifiers are exact URNs.
Allowlisted agent principals are exact `principal://agents.global.../resources/...`
identities. Allowlisted roles are exact predefined role names such as
`roles/iap.egressor`; project-custom roles are currently rejected.

`Registry.Operations()` exposes:

- `services.{list,get,create,patch,delete}` and the corresponding `bindings` operations;
- `agents.{list,get}`, `mcpServers.{list,get}`, `endpoints.{list,get}`, `skills.{list,get}`;
- `operations.get` to observe a returned long-running operation;
- `aiApplications.{getIamPolicy,setIamPolicy}`.

`IAP.Operations()` exposes `egress.getIamPolicy` and `egress.setIamPolicy`.
An IAP operation takes the canonical Registry resource name as `Resource`, for
example `projects/123456/locations/global/mcpServers/target`; the adapter derives
the documented IAP `iap_web/agentRegistry/mcpServers/target` path. It supports
per-destination policy only; it does not broaden a request to a registry-wide or
unregistered-destination policy.

All drivers implement pure `ValidateOperation` before any credentials or RPC.
Operation paths cannot select another configured project/location, another API
host, an encoded separator, or an RPC suffix. The host controller must authorize
the tenant, operation, saved resource and reviewed plan before executing a driver.
Opaque Agent Cards and MCP specifications must additionally pass the host's
public-payload secret filter; they are never credential configuration channels.

A create/patch payload uses a stable adapter envelope:

```json
{
  "resource": {
    "name": "projects/example/locations/global/services/my-agent",
    "displayName": "Example agent",
    "agentSpec": {"type": "NO_SPEC"}
  },
  "requestId": "531d05b9-c62c-4b72-9f4c-a6c77fa62d17"
}
```

Use the exact resource name as `Operation.Resource`. A create derives
`serviceId`/`bindingId` from the final path component. A patch also requires an
explicit writable `updateMask`, such as `displayName`. A delete accepts only an
optional `requestId` in its payload. List uses the exact
`projects/PROJECT/locations/LOCATION` parent and optional pageSize/pageToken/filter/orderBy.
Pagination is explicit; a single list call does not claim a complete inventory.
Mutations can return a native long-running Operation rather than a ready
resource; observe its outcome before declaring reconciliation successful.

## Concurrency and policy scope

Google's documented Service, Binding and AuthProvider schemas do not contain a
resource ETag. Their patch/delete contracts do not document an atomic `If-Match`
or ETag precondition. This adapter does not invent one.

Creates use caller-selected unique resource IDs, so an existing resource is not
silently overwritten. Existing-resource mutations are disabled by default. An
operator can explicitly enable `allow_non_atomic_mutations`; an update/delete
then requires the `sha256:` fingerprint returned in `Result.ETag` by the prior
get. The adapter re-reads and compares that canonical observation before the
write. This catches stale reviewed plans. It **cannot** prevent another writer
from changing the resource between the read and write. The durable journal
prevents duplicate execution of the same saved action; it does not serialize
independently created plans or external writers. Restrict concurrent writers
where this non-atomic mode is acceptable. This fingerprint is not a Google ETag.

IAM policies support real provider concurrency. A set-policy envelope contains
`policy` and an optional `updateMask`; `policy.etag` must equal `Operation.ETag`.
Conditional bindings require policy version 3. The driver obtains a fresh
version-3 policy, checks the same provider ETag, and compares grants individually.
New, removed or condition-changed grants require both an exact allowlisted agent
principal and an exact allowlisted role. Unchanged unmanaged grants can remain;
removing or changing unmanaged grants or audit configuration is rejected. The
native set includes the ETag so Google rejects a subsequent concurrent change.
Registration and registry topology bindings do not grant IAP egress permission.

## Auth manager and delegated users

`IdentityManager` calls the v1 auth-provider list/get/create/patch/delete,
enable/disable and IAM policy operations. Every operation is marked
`Credential: true`, including reads, and must remain outside generic public
governance HTTP routes. Secret-bearing provider parameters belong in an approved
credential workflow, never an inventory specification or plan preview.

`CredentialsClient` deliberately does not implement the generic Driver interface.
Its typed `Retrieve` and `Finalize` methods call the real
`/authProviders/PROVIDER/credentials:retrieve` and `credentials:finalize` APIs.
`Delegation.AgentPrincipal` and `Delegation.UserID` remain separate. The host must
derive the agent and user from trusted authentication/session state and supply
a mandatory authorizer for their relationship, provider and scopes before a
credential request. The request sends the documented `userId`; it does not
replace the agent's Google authentication token with the user's identity.

Retrieve returns success, pending, consent-required or consent-rejected states.
Consent metadata preserves `authorizationUri`, `consentNonce` and `uid`.
The host owns user-interactive consent, callback authentication and durable
nonce/state correlation. Finalize requires the validated state and nonce.
There is no automatic polling, token logging, public credential-response route
or automatic application of retrieved headers to an arbitrary destination.
Outbound adapters must bind the credential to its approved provider/destination
and verify that granted scopes meet their needs.

## Outbound certificate-bound native identity

`NewNativeClient` creates a transport for a single HTTPS origin and a single
native agent subject/audience. It requires an explicit constrained
`*http.Transport`, a client-certificate trust pool, a `CertificateProvider`, a
real `NativeTokenProvider`, and a cryptographic `agentidentity.ClaimsVerifier`.

The provider supplies a real native Google certificate-bound **JWT ID token**
for the requested audience and selected certificate. The adapter validates the
client certificate chain, issuer, audience, exact SPIFFE subject, `cnf`
certificate fingerprint and certificate URI SAN before sending anything. It
presents that certificate through the standard-library TLS client-certificate
hook with TLS 1.3. Certificates are reselected per request; connection pools are
isolated by certificate fingerprint so rotation cannot pair a new bound token
with an old authenticated TLS session. Redirects and ambient proxies are off.
`FileCertificateProvider` reloads PEM credentials; a host can inject a more
efficient runtime-aware rotating provider.

This package does not invent an STS exchange, discover pod credentials by
guessing paths, disable certificate binding, or turn ordinary ADC bearer tokens
into native agent credentials. The token provider must use the runtime's
documented mechanism. The JWT transport is appropriate for a receiving service
that accepts a native ID token and enforces binding. Google APIs such as Agent
Registry generally require OAuth access tokens: do not send a JWT ID token to
such an API as a substitute. Cert-bound OAuth access-token acquisition remains
the responsibility of the explicitly injected Google runtime credential adapter.

## Gemini Enterprise AI developer tools governance

AIPlex has adapters for [Gemini Enterprise AI developer tools](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings)
when the client routes supported requests to an AIPlex access point. Client
sign-in, traffic steering, upstream entitlement and gateway budget enforcement
are separate mechanisms. Start with [enforced egress](enforced-egress.md) before
claiming complete client coverage.

### Business AI Code surfaces (`businessaicode.googleapis.com`)

Gemini Enterprise subscriptions expose AI developer tools on
`businessaicode.googleapis.com` (global and `:fetchLicenses`) and
`businessaicode.<location>.rep.googleapis.com` (regional locations such as `us`
and `eu`), alongside `discoveryengine.googleapis.com`. AIPlex constrains the
configured experience and requested entitlement tier; Google determines whether
the actual upstream identity has access and how usage is billed. Configuring a
tier or billing project is not evidence that a gateway request consumes a user's
included seat allowance. Live subscription and invoice behavior has not been
qualified in this repository.

- **Delegated WIF user token exchange (`gcp-wif-sts`).** Configure a
  [`google-businessaicode` surface](model-surfaces.md#google-cloud-business-ai-code-surfaces)
  referencing an `AIPLEX_CONNECTIONS_FILE` identity with `type: "gcp-wif-sts"`
  and `subject_token_source: "inbound_jwt"` (plus optional `billing_project` sent
  as `X-Goog-User-Project`). AIPlex verifies the caller's federated workforce
  token first, exchanges it through Google STS for a user-scoped access token
  whose cached lifetime is clamped to `min(upstream_exp, caller_exp)`. Google must
  independently accept that federated identity for the configured BAIC resource.
  An opaque gateway key cannot supply this assertion; service-account
  impersonation changes the upstream identity to the service account. Required
  IAP authentication does not verify a second bearer token for delegated STS.
- **Multi-interval rolling seat-pool and partner-model PAYG budgets.**
  [QuotaPlex budgets](budgets.md) run synchronously before upstream credential
  exchange. Operators can pair a 7-day (`168h`) rolling budget per user or team
  (`window: {"kind": "rolling", "hours": 168}`, `partition: "per_principal"` or
  `"shared"`) with a
  separate strict daily or monthly PAYG cost budget scoped to third-party partner
  models via `members.models: ["claude-opus-5-5", "claude-sonnet-5-5"]`:

  ```json
  [
    {
      "id": "ge-seat-pool-7d",
      "display_name": "Gemini Enterprise 7-day rolling pool",
      "partition": "per_principal",
      "limit": {"unit": "tokens", "amount": "5000000"},
      "window": {"kind": "rolling", "hours": 168},
      "members": {
        "access_points": ["ide-ge"],
        "providers": ["google-businessaicode"]
      }
    },
    {
      "id": "ge-partner-payg",
      "display_name": "Partner models PAYG cap",
      "partition": "shared",
      "windows": [
        {
          "id": "daily",
          "limit": {"unit": "cost", "currency": "USD", "amount": "50.00"},
          "window": {"kind": "calendar", "unit": "day", "time_zone": "UTC"}
        },
        {
          "id": "monthly",
          "limit": {"unit": "cost", "currency": "USD", "amount": "500.00"},
          "window": {"kind": "calendar", "unit": "month", "time_zone": "UTC"}
        }
      ],
      "members": {
        "access_points": ["ide-ge"],
        "models": ["claude-opus-5-5", "claude-sonnet-5-5"]
      }
    }
  ]
  ```

- **Per-team model allowlists and seat self-assignment governance.** Each team's
  access point and `google-businessaicode` surface restrict permitted experiences
  through `surface.models`, access-point `models[]`, and `llm:model:<experience>`
  scope grants, while `business_ai_code.user_tier` (or `allowed_user_tiers`)
  pins permitted seat tiers. Omitting `businessaicode.selfAssignLicense` from
  `surface.operations` blocks developer seat self-assignment at the gateway
  (`404 UNSUPPORTED_OPERATION`) without authoring or maintaining custom GCP IAM
  roles.
- **BAIC runtime guardrails:**
  - **Safe default User-Agent passthrough (`user_agent_policy`).** `business_ai_code.user_agent_policy` supports `""` / `"default"`, `"override"`, `"passthrough"`, and `"require_substring"` (paired with `client_user_agent` and `required_user_agent_substring`). Under default settings (or `"passthrough"`), `applyCodeAssistHeaders` preserves the caller's validated single `User-Agent` header verbatim and suppresses Go's default `Go-http-client/1.1` string when absent (`out["User-Agent"] = []string{""}`). Single-value `X-Aicode-Trajectory-Id` and `X-Aicode-Request-Id` headers are pattern-validated before forwarding.
  - **`entitlement.userTier` pinning.** Every `google-businessaicode` generation surface requires `business_ai_code.user_tier` or `business_ai_code.allowed_user_tiers`. On generation and `selfAssignLicense` requests, AIPlex stamps the pinned tier or verifies caller-supplied `entitlement.userTier` against the allowlist before dispatch, refusing mismatched tiers with HTTP `403` and zero upstream calls.
  - **Model-to-experience aliasing.** Access-point `models[]` entries map caller-facing model aliases (`name`) to pinned upstream `native_model` experiences on `google-businessaicode` (`rewriteBusinessAICodeExperience`). AIPlex validates `aicode.experience` against the requested alias or pinned upstream experience and rewrites it to `backend.native_model` in place, so callers cannot steer requests onto unapproved upstream experiences or break failover aliases across surfaces.
  - **Protocol-native non-retryable HTTP `429` + `Retry-After` + `self_service_topup_url` deep-link.** When a quota or budget cap is exhausted (`QUOTA_BUDGET_EXHAUSTED`), AIPlex returns HTTP `429` with `Retry-After`, `X-Should-Retry: false`, and `X-Aiplex-Error-Code: QUOTA_BUDGET_EXHAUSTED` formatted in the protocol's native error schema so compliant client SDKs stop retrying immediately: Google / BAIC / Vertex (`RESOURCE_EXHAUSTED` with `google.rpc.ErrorInfo` `reason: "QUOTA_BUDGET_EXHAUSTED"`, `domain: "aiplex"`, `metadata: {"retryable": "false", "self_service_topup_url": "..."}`), OpenAI (`insufficient_quota` + `self_service_topup_url`), Anthropic (`rate_limit_error` + `self_service_topup_url`), and Bedrock (`X-Amzn-ErrorType: ServiceQuotaExceededException`, `code: "quota_budget_exhausted"`). When tenant `self_service_topup_url` or `AIPLEX_SELF_SERVICE_TOPUP_URL` is configured (falling back to `<AIPLEX_PUBLIC_URL>/me/budgets`), responses also include `X-Aiplex-Top-Up-URL` and `Link: <url>; rel="quota-topup"` headers (plus `X-Aiplex-Budget-ID` and `?request_topup=1&budget_id=<id>` only on direct member refusals; omitted on indirect ancestor refusals). See [budgets](budgets.md#what-a-refusal-reveals).
  - **Shared service-account + `per_principal` budget diagnostic (`BAIC_SHARED_SA_WITH_PER_PRINCIPAL_BUDGET`).** Using a shared service-account identity (`gcp-wif` without per-user STS, or static SA credentials) on a `google-businessaicode` surface routed behind a `per_principal` budget keeps AIPlex partitions per caller, but collapses Google's upstream seat accounting onto one shared service account. AIPlex surfaces `OperatorWarning` code **`BAIC_SHARED_SA_WITH_PER_PRINCIPAL_BUDGET`** across four endpoints: `GET /api/v1/overview/diagnostics` (and `aiplex doctor` for `admin`/`deployer`), `POST /api/v1/budgets/preview` (`notes[]`), `GET /api/v1/overview/access-points/{id}` (`notes[]`), and `POST /api/v1/access-points/{id}/quota-plan` (`warnings[]`). Use `gcp-wif-sts` per-user WIF/STS or route PayGo overflow onto `google-vertex` (`fallback.on_quota_denied: next_backend`).

### Antigravity Enterprise Gateway mode

Google's documented [Antigravity Enterprise Gateway](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/deploy-enterprise-gateway)
uses centralized service-account PAYG rather than the included seat allowance.
AIPlex also implements custom GenAI-to-BAIC and delegated-STS mechanisms, but
those are not proof of a different vendor billing contract. An access point
implements the following explicitly configured routes; installed Antigravity
model turns and complete control-plane coverage still need live qualification:

- **Short GenAI and OpenAI/Anthropic discovery paths:** `POST /ap/<id>/v1beta/models/<model>:*`,
  `GET /ap/<id>/v1beta/models`, and `GET /ap/<id>/v1/models`. Model discovery filters models live per request against compiled `AccessPolicy` rules (failing closed if policy state cannot load) and projects merged surface/access-point capability bounds (`inputTokenLimit`, `outputTokenLimit`, `thinking`, `defaultTier` on `/v1beta/models`; `capabilities` on `/v1/models`; preserving `nil` unknown vs `0`). See [model surfaces](model-surfaces.md#model-capabilities-and-dynamic-discovery-v1models-and-v1betamodels).
- **Full Gemini Platform paths:**
  `POST /ap/<id>/v1beta1/projects/<project>/locations/<location>/publishers/<publisher>/models/<model>:*`
  and `POST /ap/<id>/v1/projects/<project>/locations/<location>/publishers/<publisher>/models/<model>:*`.
- **Native `businessaicode` paths:**
  `/ap/<id>/v1beta/projects/<project>/locations/<location>:*` (including
  `:generateContent`, `:streamGenerateContent`, `:queryConfig`,
  `:fetchQuotaStatus`, `:fetchConfig` and `:sendTelemetry`, plus `v1alpha` /
  `v1main` variants where supported) and `GET /ap/<id>/v1beta:fetchLicenses`.
- **Selected telemetry and streaming:** explicitly configured acknowledgment
  verbs validate caller admission and bounded JSON before returning a local
  response. Native `sendTelemetry` requires its installed BAIC operation and
  follows managed request accounting. Unbuffered streams flush events, while
  mandatory response hooks can buffer or refuse them. `X-Accel-Buffering: no`
  does not override content policy.
- **ACP and rotating caller credentials:** the loopback token proxy injects a
  signed-in AIPlex token for clients configured to use it. It is not a universal
  proxy, an IAP credential broker, or proof of included subscription access.
  QuotaPlex enforces configured limits only on supported admitted execution.
  See [harness onboarding](harness-onboarding.md#gemini-enterprise-ai-developer-tools-and-antigravity).

## 1P and 1P-hosted 3P governance end to end

Enterprise rollouts of **Antigravity**, **Gemini CLI**, and **Claude Code on Vertex** commonly pair Google 1P models (`gemini-*` on `google-vertex` and `google-businessaicode`) with Google-hosted 3P models (`claude-*` publisher models on Vertex AI and BAIC) under one QuotaPlex cost policy, CEL `AccessPolicy` RBAC, and either `ext_proc` egress or Access Point Gateway enforcement.

### 1. Operator QuotaPlex `price_books` for 1P, utility, and 3P models (`AIPLEX_QUOTA_FILE`)

Under `on_unknown_cost: "deny"`, every 1P model, 1P-hosted 3P model, lightweight utility model (for example `gemini-3.8-flash-low`), and BAIC control operation that can match a cost budget requires an explicit `PriceBook` entry (declared zero is distinct from unpriced):

```json
{
  "meters": {
    "requests": {"id": "requests", "unit": "requests"},
    "control_calls": {"id": "control_calls", "unit": "requests", "billable": true},
    "uncached_input_tokens": {"id": "uncached_input_tokens", "unit": "tokens", "billable": true},
    "cached_tokens": {"id": "cached_tokens", "unit": "tokens", "billable": true},
    "output_tokens": {"id": "output_tokens", "unit": "tokens", "billable": true},
    "thought_tokens": {"id": "thought_tokens", "unit": "tokens", "billable": true},
    "usd": {"id": "usd", "unit": "money", "currency": "USD", "scale": 6}
  },
  "price_books": [
    {
      "id": "vertex-gemini-flash-utility",
      "revision": 1,
      "match": {"plane": "llmplex", "provider": "google-vertex", "model_version": "gemini-3.8-flash-low"},
      "prices": [
        {"meter_id": "uncached_input_tokens", "money_meter_id": "usd", "numerator": 300, "denominator": 1000},
        {"meter_id": "cached_tokens", "money_meter_id": "usd", "numerator": 75, "denominator": 1000},
        {"meter_id": "output_tokens", "money_meter_id": "usd", "numerator": 1200, "denominator": 1000},
        {"meter_id": "thought_tokens", "money_meter_id": "usd", "numerator": 1200, "denominator": 1000}
      ]
    },
    {
      "id": "vertex-claude-3p",
      "revision": 1,
      "match": {"plane": "llmplex", "provider": "google-vertex", "model_version": "claude-opus-5-5"},
      "prices": [
        {"meter_id": "uncached_input_tokens", "money_meter_id": "usd", "numerator": 5000, "denominator": 1000},
        {"meter_id": "cached_tokens", "money_meter_id": "usd", "numerator": 500, "denominator": 1000},
        {"meter_id": "output_tokens", "money_meter_id": "usd", "numerator": 25000, "denominator": 1000},
        {"meter_id": "thought_tokens", "money_meter_id": "usd", "numerator": 25000, "denominator": 1000}
      ]
    },
    {
      "id": "baic-fetch-licenses-zero",
      "revision": 1,
      "match": {"plane": "llmplex", "provider": "google-businessaicode", "operation": "baic.fetchLicenses"},
      "prices": [{"meter_id": "control_calls", "money_meter_id": "usd", "numerator": 0, "denominator": 1}]
    }
  ]
}
```

### 2. Split 1P and 3P QuotaPlex budgets and enforce CEL `AccessPolicy` RBAC

Create split 1P (`model_prefixes: ["gemini-"]`) and 3P (`model_prefixes: ["claude-"]`) cost budgets scoped to `surfaces: ["vertex-shared", "baic-global"]` (see the full multi-window playbook in [budgets](budgets.md#non-uniform-custom-group-windows--1p3p-split-playbook)), then gate model access by group and check effective posture:

```bash
# Separate 1P vs 3P cost tracks on shared Vertex/BAIC surfaces
aiplex budgets create track-1p-gemini \
  --unit cost --currency USD --amount 120.00 \
  --window 336h --anchor 2026-03-10T06:00:00Z \
  --surface vertex-shared --surface baic-global \
  --model-prefix gemini- --group eng-all --group-provider corp-oidc

aiplex budgets create track-3p-claude \
  --unit cost --currency USD --amount 80.00 \
  --window month --timezone Asia/Singapore \
  --surface vertex-shared --surface baic-global \
  --model-prefix claude- --group eng-3p-eligible --group-provider corp-oidc

# CEL AccessPolicy RBAC restricting 3P Claude models to approved groups
aiplex policies deny-model contractors-no-3p \
  --group contractors --group-provider corp-oidc \
  --surface vertex-shared --surface baic-global \
  --model "claude-*" \
  --message "contractors may invoke approved 1P Gemini models only"

# Inspect BAIC/per_principal posture via overview diagnostics and doctor
aiplex doctor
```

### 3. Choose Envoy `ext_proc` or Access Point Gateway enforcement

Both deployment topologies enforce identical QuotaPlex budgets, `AccessPolicy` RBAC, `self_service_topup_url` HTTP `429` responses, and `billing_tier` / `actor_origin` attribution:

* **Native IDE / CLI OAuth sign-in (`ext_proc`):** Steer `businessaicode.googleapis.com`, `cloudcode-pa.googleapis.com`, `generativelanguage.googleapis.com`, and `aiplatform.googleapis.com` through Envoy + `aiplex-egress-extproc` (`aiplex envoylite render --mode docker-compose --egress-proxy-ext-proc-upstream ...`), leaving Google OAuth token hosts (`sts.googleapis.com`, `oauth2.googleapis.com`) exempt so native login and seats stay untouched while `/api/v1/egress/evaluate` and `/settle` enforce the exact same 1P/3P budgets and `AccessPolicy` rules. On direct budget exhaustion, `ext_proc` emits `retry-after` when the delay is known, `x-should-retry: false`, `x-aiplex-top-up-url`, `link: <url>; rel="quota-topup"`, and `self_service_topup_url` in the native protocol JSON error (`google.rpc.ErrorInfo.metadata.self_service_topup_url` for Google/BAIC/CloudCodePA, or top-level error field for OpenAI/Anthropic). See [enforced egress](enforced-egress.md#envoy-egress-bridge-for-native-client-sign-in).
* **Access Point Gateway Mode (Reverse-Proxy Routing & BAIC `included_pool` -> Vertex `1p_payg` Spillover):** Expose `/ap/{id}/v1{,beta}/models` with dynamic `AccessPolicy` discovery filtering and explicit `model_capabilities` (`inputTokenLimit`, `outputTokenLimit`, `thinking`, `defaultTier`). Route `coding-primary` first to `google-businessaicode` (`billing_tier=included_pool`, `priority: 1`) and fall back on quota exhaustion onto `google-vertex` PayGo (`billing_tier=1p_payg`, `priority: 2`) with `routing.fallback.on_quota_denied: next_backend`, while keeping 3P partner models (`claude-*`) on isolated `3p_payg` budgets with optional opt-in `prompt_cache_injection: auto`. See [reliability and routing](reliability-and-routing.md#grants-quota-and-capacity-per-attempt) and [model surfaces](model-surfaces.md#model-capabilities-and-dynamic-discovery-v1models-and-v1betamodels).

```json
{
  "name": "coding-primary",
  "capabilities": {"input_token_limit": 1000000, "output_token_limit": 65536, "thinking_supported": true, "default_tier": "primary"},
  "backends": [
    {"surface_ref": "baic-global", "native_model": "gemini-3.8-flash-low", "priority": 1},
    {"surface_ref": "vertex-shared", "native_model": "gemini-2.5-pro", "priority": 2}
  ],
  "routing": {
    "strategy": "priority",
    "fallback": {"on_quota_denied": "next_backend"}
  }
}
```

### 4. Pin background tier (`models.tiers.flashLite`) in MDM & ClientPlex

Background summarization and auxiliary tasks in Antigravity follow `models.tiers.flashLite` in `admin_settings.json`, preventing lightweight turns from drifting onto frontier 1P or 3P models:

- **MDM Fleet Export (`pkg/mdm`):** Pass `--flash-lite-model <id>` to `aiplex mdm export` (or set `model_tiers.flash_lite` in the MDM request) alongside `--access-point`, `--default-model`, and `--group`. `buildAntigravityModelsConfig` projects `models.tiers.flashLite` into `admin_settings.json` and appends the pinned model to `models.list` without duplication when `allowed_models` or `model_tiers` is configured.
- **ClientPlex registrations (`pkg/clientplex`):** Setting `flash_lite_model` on a `clientplex` registration similarly populates `models.tiers.flashLite`, verifies destination inclusion when `ModelIDs` are declared, and leaves enforcement of server-side model restrictions on AIPlex's dynamic `AccessPolicy` discovery and dispatch checks.

```bash
aiplex mdm export --target jamf --os macos --access-point eng \
  --base-url https://ai.example.com --clients antigravity \
  --default-model gemini-2.5-pro --flash-lite-model gemini-2.5-flash-lite \
  --group eng-all --group-provider corp-oidc --out-dir ./mdm-jamf
```

### 5. Self-service HTTP `429` top-up loop & FinOps BigQuery attribution

1. **429 deep-link -> self-service request -> manager approval:** Configure tenant `self_service_topup_url` (or `AIPLEX_SELF_SERVICE_TOPUP_URL`) and `AIPLEX_TOPUP_APPROVER_GROUPS`. When a developer hits a `per_principal` cap (`QUOTA_BUDGET_EXHAUSTED`), the HTTP `429` deep-link directs them to Console `/me` or the CLI (`aiplex me budgets`, `aiplex me top-up-request --budget track-3p-claude --amount 50.00 --justification "release verification"`). Managers decide pending requests via Console or `aiplex top-ups approve <tur_id>` (atomic two-phase CAS write, self-approval and agent callers blocked, Ed25519 `TopUpReceipt` attached, `budget.topup.decided` alert emitted). See [budgets](budgets.md#self-service-mebudgets-and-receipted-top-up-requests).
2. **FinOps dashboards & non-blocking BigQuery export:** Every ledger record captures server-derived `billing_tier` (`included_pool|1p_payg|3p_payg|unknown`), `workflow_loop` (`inner_loop|outer_loop|unknown`), `actor_origin` (`human|agent|unknown`), optional active `contract-discount` (`gross_cost_usd` / `net_cost_usd`), and productivity metrics (`POST /api/v1/usage/productivity` or OTLP `aiplex.tool.*` / `aiplex.pr.correlated`). Finance teams query read-only masked exports (`finops_viewer` via `aiplex usage export --format csv --include-zero-usage-seats`) or stream metadata-only rows asynchronously into BigQuery (`AIPLEX_BIGQUERY_PROJECT`, `AIPLEX_BIGQUERY_DATASET`, `AIPLEX_BIGQUERY_TABLE`). See [usage ledger](usage-ledger.md#finops-attribution-discounts-export--bigquery-tee).

## Operational boundaries

The library provides real API calls and scoped policy updates, not an autonomous
fleet reconciler. It does not enable APIs, configure cross-project management
boundaries, apply the GKE registration patch, deploy Agent Gateway, attach
Service Extensions, install gateway trust roots in agent containers, or verify
that all workload traffic actually traverses the gateway. `GovernanceLink`
stores the relationships needed to connect those mechanisms without conflating
their identifiers. Provision/apply and observed readiness require the separate
network/deployment lifecycle and cloud integration tests with operator-provided
credentials.

* **Hermetic-verified:** Unit and `-race` integration suites using local native-protocol HTTP, real mTLS fixtures, loopback gRPC Envoy `ext_proc` streams, SQLite WAL, tmpfs PostgreSQL (`00004_finops_dimensions.sql`), and hermetic mock upstreams (`internal/api/baic_guardrails_test.go`, `internal/api/businessaicode_enterprise_test.go`, `internal/api/budgets_custom_windows_1p3p_test.go`, `internal/api/access_point_discovery_caps_test.go`, `pkg/clientplex/clientplex_test.go`, `pkg/mdm/mdm_test.go`, `pkg/egresscallout/extproc/topup_429_test.go`, and `pkg/usageledger/` BigQuery loopback tests).
* **Not live-cloud-qualified:** Live Google Cloud `businessaicode.googleapis.com`, live `cloudcode-pa.googleapis.com`, live Vertex AI models/billing, live BigQuery streaming `insertAll`, live Cloud Identity directory APIs, and live production Envoy forward-proxy or Jamf/Intune/Antigravity workstation deployments have NOT been executed in CI.

## Primary API contracts

- [Gemini Enterprise AI developer tools settings](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings) and [Antigravity Enterprise Gateway deployment](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/deploy-enterprise-gateway)
- [Business AI Code audit logging](https://docs.cloud.google.com/gemini/enterprise/docs/business-audit-logging) and [Business AI Code IAM permissions](https://docs.cloud.google.com/iam/docs/roles-permissions/businessaicode)
- [Agent Registry REST reference](https://docs.cloud.google.com/agent-registry/reference/rest)
- [Service schema](https://docs.cloud.google.com/agent-registry/reference/rest/v1/projects.locations.services) and [patch contract](https://docs.cloud.google.com/agent-registry/reference/rest/v1/projects.locations.services/patch)
- [Binding schema](https://docs.cloud.google.com/agent-registry/reference/rest/v1/projects.locations.bindings)
- [Registry identity and identifiers](https://docs.cloud.google.com/agent-registry/identity-and-identifiers)
- [IAP policy API](https://docs.cloud.google.com/iap/docs/reference/rest/v1/TopLevel/setIamPolicy) and [Agent Gateway policy troubleshooting](https://docs.cloud.google.com/gemini-enterprise-agent-platform/troubleshooting/troubleshoot-agent-gateway)
- [Agent Identity v1 auth providers](https://docs.cloud.google.com/iam/docs/reference/agentidentity/rest/v1/projects.locations.authProviders)
- [Credential retrieval](https://docs.cloud.google.com/iam/docs/reference/agentidentitycredentials/rest/v1/projects.locations.authProviders.credentials/retrieve) and [finalization](https://docs.cloud.google.com/iam/docs/reference/agentidentitycredentials/rest/v1/projects.locations.authProviders.credentials/finalize)
- [Native agent identity for external services](https://docs.cloud.google.com/iam/docs/auth-agent-own-identity-external)
