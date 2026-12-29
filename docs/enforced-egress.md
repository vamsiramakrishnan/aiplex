# Enforce model and tool traffic through approved gateways

Use three controls together: configure the client, prevent alternate network
paths, and require policy at the execution boundary. A gateway URL or an MCP
server entry establishes none of these controls by itself.

This guide separates native Google sign-in from Antigravity Enterprise Gateway
mode, explains environment variables and IAP, and describes AIPlex's enforcement
switches and content inspection. External product contracts were checked on
4 December 2026. Local regression tests do not establish a deployed network
perimeter, a live subscription entitlement, or a classifier's accuracy.

Deployments can additionally require broker-verified Antigravity process
identity on Business AI Code routes. See
[Business AI Code process verification](business-ai-code-process-verification.md).

## Choose the authentication and billing path first

| Requirement | Deployment | What still needs qualification |
| --- | --- | --- |
| Retain Antigravity's normal Google sign-in | Keep native authentication; force supported outbound traffic through an enterprise forward proxy or managed egress gateway (`ext_proc`) | Every installed client's proxy behavior, TLS inspection compatibility, upstream identity, and actual subscription usage |
| Route supported model calls directly through AIPlex | Configure Antigravity Enterprise Gateway mode or Access Point Gateway mode with an AIPlex access point | Client model turn, credential setup, upstream permissions, and gateway billing |
| Use the implemented GenAI-to-BAIC adapter with delegated workforce identity | Configure a BAIC surface and a supported, verified AIPlex caller JWT for outbound STS | Live Google acceptance and seat/billing treatment; the adapter is not proof of either |

### Deployment Path Trade-offs

| Capability | (a) Envoy `ext_proc` + `/api/v1/egress/evaluate` + `/settle` (Native Client Sign-In) | (b) Access Point Gateway Mode (Reverse-Proxy Routing) |
| --- | --- | --- |
| **Client auth & billing model** | Native IDE/CLI OAuth tokens and seat/subscription entitlements stay untouched on the wire (`authorization`, `x-goog-api-key`, `x-api-key`, cookies are never forwarded to `ext_proc` or AIPlex) | AIPlex holds upstream surface credentials/grants (or delegated WIF/STS) and acts as the reverse-proxy client to providers |
| **Auth host handling** | Token/OAuth hosts (`sts.googleapis.com`, `oauth2.googleapis.com`, `accounts.google.com`, `iamcredentials.googleapis.com`) bypass payload inspection and `jwt_authn` | Auth and token exchange are owned server-side by the gateway/surface configuration |
| **Governance & QuotaPlex** | Enforces identical AccessPoint models, compiled CEL `AccessPolicy` 1P/3P RBAC, request/response hooks, and QuotaPlex custom windows (`window.anchor`, `surfaces`, `model_prefixes`) across all 6 wires (`businessaicode`, `cloudcode-pa`, `genai`, `anthropic`, `openai`, `antigravity-web`) | Same AccessPoint, CEL `AccessPolicy`, hooks, and QuotaPlex enforcement across all managed planes (`llmplex`, `mcplex`, `a2aplex`, `skillsplex`) |
| **Multi-backend failover & payload bridging** | Single-hop forward/egress proxy strictly scoped to admission, `AccessPolicy` + hook enforcement, and bounded streaming telemetry: native pre-dispatch `429` (`Retry-After`) or `403` blocks return directly to the client with zero upstream bytes; no multi-backend failover, no model-picker or Anthropic `cache_control` breakpoint rewriting, and no client OAuth token forwarding/proxying | Supports multi-backend `routing`, prefix-hash `affinity`, `fallback.on_quota_denied: next_backend` + `fallback.on_rate_limited: next_backend` (including cross-wire retranslation, e.g., BAIC to Vertex PayGo), and protocol/prompt-caching bridges ([reliability and routing](reliability-and-routing.md)) |
| **Response & streaming hooks** | `ResponseBodyMode: STREAMED` inspects/parses usage in bounded `O(1)` memory without buffering full SSE answers; mid-stream disconnects settle `usage_unknown=true` | Full request/response hooks run inline (subject to response-buffering configuration for response scanners) |
| **Ledger source & billing tier** | Recorded with `source = "egress_callout"` and `billing_tier` (`unknown` whenever a matched BAIC surface enables `allow_overage`, mixed billing, or mixed 1P/3P model families) | Recorded with `source = "managed"` and `billing_tier` (`included_pool`, `paygo`, or `unknown` when overage/mixed billing applies) |

Google documents Enterprise Gateway as centralized service-account PAYG, without
the included seat allowance. It replaces interactive Google sign-in. Native
sign-in and that gateway mode cannot be combined merely by setting a URL.
See [Google's gateway contract](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/deploy-enterprise-gateway).

**AIPlex is not an HTTP CONNECT forward proxy or a transparent TLS interceptor.**
Pointing `HTTPS_PROXY` at `/ap/engineering` does not work. When enforcing native
client sign-in behind a forward proxy / SWG, terminate TLS at Envoy (or an
equivalent SWP/proxy layer) and wire Envoy's `ext_proc` filter to
`aiplex-egress-extproc`, which calls `/api/v1/egress/evaluate` and `/settle`
([below](#envoy-egress-bridge-for-native-client-sign-in)). On
reverse-proxy Access Point routes, AIPlex's saved surface and connection determine
upstream identity rather than arbitrary incoming OAuth credentials. See
[model surfaces](model-surfaces.md) and [Google governance](google-agent-governance.md).

## Environment variables steer cooperating clients

| Setting | Intended effect | Boundary |
| --- | --- | --- |
| `GOOGLE_GEMINI_BASE_URL` plus `GEMINI_API_KEY` | Gemini CLI's configured API-key model path can call an AIPlex access point | Does not establish a native Antigravity Google-sign-in override |
| `AGY_LLM_GATEWAY_URL` plus `AGY_LLM_GATEWAY_API_KEY` | Antigravity gateway mode selects the enterprise model gateway | Gateway credentials and billing semantics apply; this does not preserve normal sign-in |
| Managed `gateway.enabled`, `gateway.url`, `gateway.wireProtocol` | Configure supported Antigravity clients through managed settings | Use the actual installed version's precedence rules; rendered files are not installed policy |
| `HTTP_PROXY` / `HTTPS_PROXY` | Select a forward proxy in clients that honor those settings | AIPlex access points are not forward-proxy endpoints; support differs by runtime/client |
| `NO_PROXY` | Exclude destinations from proxy use in clients that support it | An exception can defeat steering. It must not create a route around the network perimeter |
| `NODE_EXTRA_CA_CERTS` | Add an approved trust bundle for a Node runtime that honors it | Not a universal IDE, subprocess, Chromium, or operating-system trust setting |

The maintained [client configuration guide](harness-onboarding.md) records
supported settings and verification limits. Google's
[Antigravity deployment guide](https://docs.cloud.google.com/docs/security/compliance/deploy-antigravity-us-public-sector)
documents proxy/CA configuration and specifically excludes the Visual Studio
extension from its HTTP proxy mechanism. Do not infer uniform support across
App, CLI, VS Code, Visual Studio, JetBrains, Zed, and their child processes.

Example for an already configured Gemini CLI API-key profile:

```bash
export GOOGLE_GEMINI_BASE_URL='https://aiplex.example.com/ap/engineering'
export GEMINI_API_KEY="$AIPLEX_TOKEN"
```

`AIPLEX_TOKEN` must come from an approved runtime login/token source. Do not put
its value in MDM policy, shell history, a repository, or a rendered artifact.
The generated Gemini MDM launcher resolves the credential at launch or uses an
explicitly provisioned loopback token proxy. A GUI app started by the desktop
does not necessarily inherit exports from a terminal.

For a separately deployed enterprise forward proxy, a client that supports the
conventional variables can be launched with:

```bash
export HTTPS_PROXY='http://egress.corp.example:3128'
export HTTP_PROXY="$HTTPS_PROXY"
export NO_PROXY='localhost,127.0.0.1,::1'
```

These are steering settings, not enforcement. A user or subprocess may clear
them, choose another HTTP library, use a direct IP, or select another network
interface. Required enforcement must remain effective in those cases.

Do not disable certificate verification to make interception work. Install the
approved trust root through the supported client/OS mechanism. A tunnel that
leaves HTTPS encrypted provides destination control, not content DLP. Unsupported
or pinned connections need an explicit deny/exception decision; an inspection
bypass must not be reported as inspected traffic.

## Make the approved network path mandatory

The deployment invariant is: the managed execution environment can reach its
approved gateway, but cannot successfully reach protected destinations through
another path. Apply it to the workstation or sandbox network, not only the IDE
process. The gateway's own identity and network are allowed to reach approved
providers and scanners.

1. Inventory inference, authentication, license discovery, telemetry, tool
   servers, agent subprocesses, uploads, and updates separately. Approving a
   login or update endpoint must not create a general uninspected tunnel.
2. Install the required client configuration through endpoint management.
   Restrict user changes where the client supports managed settings.
3. Enforce outbound policy for IPv4, IPv6, alternate interfaces, direct IP
   access, and alternate transports such as QUIC where relevant. Proxy
   environment variables alone cannot enforce these properties.
4. Block direct provider/tool access or require the approved egress path. Keep
   narrowly justified exceptions visible in the coverage inventory.
5. Restrict direct access to AIPlex's API backend as well as its public edge.
   A second ingress, port-forward, public service URL, or permissive cluster
   Service must not bypass the intended identity and policy boundary.
6. Test from the actual managed environment after changing client settings,
   clearing proxy variables, and attempting direct connections. A successful
   proxied request alone is not a bypass test.

Google's [Secure Web Proxy authorization guide](https://docs.cloud.google.com/secure-web-proxy/docs/setup-authz-policies)
describes Model Armor/custom processor bindings and TLS inspection for agentic
egress. That feature is documented as Preview. Confirm protocol coverage for
native BAIC; a model-compatible JSON parser is not automatically a native BAIC
parser. AIPlex does not provision or attest this perimeter from `connect`.

## Require access-point admission inside AIPlex

Set this on the API deployment:

```bash
export AIPLEX_REQUIRE_ACCESS_POINT=true
```

Helm exposes the same control as `api.requireAccessPoint`.

The default remains `false` for compatibility. When enabled, model, managed tool,
and agent execution needs an in-process admission proof created by the real
access-point gate. The proof binds the handler, tenant, principal, actor, access
point, and revision. Caller-supplied headers or a path-looking string cannot
create it. Execution rechecks the admission before dispatch, including retries.
This governs new dispatch boundaries; it does not continuously reauthorize or
retroactively terminate an already dispatched stream or session.

Direct native/per-surface model routes and direct tool/agent execution are
refused with `ACCESS_POINT_REQUIRED`. Routes with no access-point façade,
including direct native asynchronous operations, are unavailable in this mode.
Review operational retrieval/cancellation requirements before enabling it.
Read-only configuration/discovery is not itself authority to execute.

Also bind required content policy at tenant or surface/tool-connection scope.
Scopes compose additively: an access-point policy can add protection but cannot
remove a tenant policy. Use AP-only policy for additional team restrictions,
not as the sole deployment-wide policy when direct routes remain enabled.
See [request hooks](request-hooks.md).

For a separate execution ingress, EnvoyLite can restrict routes and enable explicit browser CORS:

```bash
aiplex envoylite render \
  --mode standalone \
  --upstream https://aiplex-api.internal.example \
  --authz-mode aiplex-api \
  --require-access-point \
  --access-point engineering \
  --allow-egress-callout \
  --browser-origins https://antigravity.google \
  --out-dir ./execution-edge
```

This permits only `/ap/engineering/` (or the `/ap/` subtree without `--access-point`), `/api/v1/egress/` when `--allow-egress-callout` is set (available in `standalone` and `docker-compose` modes), and exact GET/HEAD health probes. All other paths receive a local refusal. Serve administration and telemetry through separately controlled ingress as needed. The API switch still matters if the backend is reachable by another route.

When `--browser-origins` is supplied (up to 64 exact `https://` or literal loopback `http://` origins), EnvoyLite enables `envoy.filters.http.cors` with `allow_credentials: false` and permits **only** exact `:method == OPTIONS` preflight requests on exposed paths (`/ap/` and, when enabled, `/api/v1/egress/`) to bypass `jwt_authn`, `ext_authz`, and `ext_proc`. All non-`OPTIONS` calls remain subject to authentication and policy checks.

Envoy Gateway mode refuses `--require-access-point` (and `--allow-egress-callout` when paired with it) rather than silently ignoring them. Configure restrictive Gateway API HTTPRoutes and the API switch explicitly, or use the standalone Envoy configuration as a sidecar.

## Use IAP to protect the AIPlex boundary

IAP authenticates access to the application behind it. It does not redirect a
workstation's requests to Google, make `/ap/` mandatory, or classify prompt data.
It is useful after the network and client select the AIPlex path.

For a deployment whose clients can authenticate to IAP:

```bash
export AIPLEX_IAP_ENABLED=true
export AIPLEX_IAP_REQUIRED=true
export AIPLEX_IAP_AUDIENCE='/projects/123456789/global/backendServices/987654321'
export AIPLEX_IAP_ACCESS_LEVELS='accessPolicies/123456789/accessLevels/managed_device'
export AIPLEX_REQUIRE_ACCESS_POINT=true
```

Use the actual signed-header audience of your protected resource. The sample
is a load-balancer backend audience. Helm exposes `api.iap.enabled`, `required`,
`audience`, and `accessLevels`.

`AIPLEX_IAP_ENABLED` enables verification of IAP as an identity source.
`AIPLEX_IAP_REQUIRED` additionally rejects a request without exactly one valid
IAP assertion; a valid ordinary bearer token is insufficient. The assertion must
have the pinned issuer, audience, signature, lifetime, and required access
levels (at least one configured level, matching the existing any-of policy).
The application uses the verified IAP identity, not unsigned email or
tenant headers. Basic health probes and the existing independently authenticated
internal callbacks retain their separate handling.

Google recommends signed assertion verification alongside restrictions on direct
backend access. See [signed headers](https://docs.cloud.google.com/iap/docs/signed-headers-howto)
and [IAP backend precautions](https://docs.cloud.google.com/iap/docs/concepts-overview).
Requiring a signed assertion is defense in depth, not proof of the physical path
of every request: a bearer assertion remains replayable within its valid scope
and lifetime. Keep the backend private and protect the internal callback plane.

### An Antigravity gateway key is not an IAP token

Stock gateway mode sends a gateway key in `Authorization`. It does not mint the
Google credential IAP expects. Google's gateway guide warns against putting such
a client directly behind IAP or a conflicting IAM invoker layer.

IAP supports a separate `Proxy-Authorization` credential when the application
needs its own `Authorization` header. A separately implemented, approved broker
could attach that credential, refresh it, and retain the app header. Keeping both
headers does not make AIPlex verify or link both identities. The current
`aiplex auth token-proxy` does not implement such an IAP credential broker.
Do not imply that configuring `--iap` makes stock Antigravity work.
See [programmatic IAP authentication](https://docs.cloud.google.com/iap/docs/authentication-howto).

Two audiences are involved: the credential presented **to IAP** and the signed
edge assertion issued **by IAP to AIPlex**. They are not interchangeable. The
same IAP guide limits human programmatic access to Google identities; it does not
support Workforce Identity Federation users for that flow. A service-account
broker authenticates as that service account, which is not automatic proof of
the developer's identity or included seat entitlement.

In current required-IAP mode, the signed IAP assertion determines AIPlex's
application principal. A separate app bearer does not supply the caller's user,
groups, or tenant, and is not available as a delegated outbound workforce JWT.
A broker authenticating to IAP with one service account therefore makes its users
share that service account's AIPlex principal; it does not preserve per-user
group authorization or quota attribution. Preserving the human principal requires
IAP to authenticate that human, or a separately designed and verified bridge
between the edge identity and the application identity. That dual-identity bridge
is not implemented. Delegated BAIC identity would also need an explicit binding.
For stock gateway clients without a compatible identity flow, use private ingress
and supported network/device authentication with AIPlex's own verified caller
authentication.

## Decide content policy from inspection evidence

Use an inspection engine such as Model Armor's Sensitive Data Protection filter
or Presidio for detection. Keep the allow/deny policy deterministic. An optional
LLM judge may supplement detection but must not turn missing evidence into an
allow decision.

| Evidence | Meaning | Required-policy outcome |
| --- | --- | --- |
| A configured sensitive-data rule matches | Detected under this policy | Deny, or use an explicitly supported redaction path |
| Required inspection completed without a finding | No finding in the inspected representation under the configured template | Allow only for the recorded coverage; do not label the original input universally PII-free |
| Missing SDP result, timeout, quota error, skipped filter, unsupported content, partial scan, or oversize input | Unknown | Refuse; do not call this non-PII |

The `model_armor` hook uses a dedicated Google scanner identity, a fixed regional
template, and the official Google SDK. The initial adapter is block-only. See
[the Model Armor hook](request-hooks.md#model_armor) for the exact policy example,
decision rules, limits, and extraction boundaries.

Template configuration is part of the effective policy. Restrict who can edit
templates, select the required information types and thresholds, and qualify
those choices on a labeled corpus. A successful RPC is not a clean inspection.
Sensitive-data detection, prompt-injection detection, and authorization are
separate decisions; a non-sensitive tool instruction can still be malicious or
unauthorized.

Request inspection runs before quota reservation/provider dispatch. Response
inspection happens after original provider usage is observed, so withholding an
answer does not refund already incurred generation. Never emit raw content,
detected secrets, credentials, or unrestricted scanner responses in audit logs.

## External processing at Envoy

The application hook directly integrates Model Armor into managed execution.
For an operator-deployed standard gRPC processor, render:

```bash
aiplex envoylite render \
  --mode standalone \
  --upstream https://aiplex-api.internal.example \
  --authz-mode aiplex-api \
  --require-access-point \
  --ext-proc-upstream https://inspection.internal.example:8443 \
  --ext-proc-timeout-ms 2000 \
  --ext-proc-max-body-bytes 8388608 \
  --ext-proc-response-mode buffer \
  --out-dir ./inspection-edge
```

This is configuration for the Envoy protocol, not deployment of a processor.
A `sanitizeUserPrompt` REST URL cannot be substituted for the gRPC endpoint.
Google-managed [Service Extensions](https://docs.cloud.google.com/service-extensions/docs/configure-extensions-to-google-services)
is another deployment option; qualify its supported wire formats separately.

The renderer puts caller verification before inspection, uses HTTP/2 for the processor,
requires HTTPS except on loopback, verifies the upstream certificate chain and
destination name, and omits authorization/cookie/IAP headers and `:path` from the
processor header allowlist. Query parameters can carry credentials, so the
processor must use trusted deployment configuration and the body protocol, not
the original URL, to select its policy. Generated access logs omit raw URLs too.
The CA bundle is `/etc/ssl/certs/ca-certificates.crt`; provide the approved trust
roots at that path. The inspected body remains sensitive data.

The unified edge check verifies identity; access-point membership and resource
grants are checked inside AIPlex. A valid caller refused there may already have
incurred an edge scan. Prefer the in-process hook when scanning must follow the
application's full admission decision, and bound edge callouts separately.

Processing is synchronous, without fail-open, observation-only mode, partial
body acceptance, processor mode override, or routing-header mutations. Health
probes and locally refused routes do not call the inspector. WebSocket upgrades
are disabled because HTTP body inspection does not inspect subsequent messages.
The processor must understand the selected wire, reject unsupported encodings,
and enforce its template from trusted configuration.

`buffer` holds the complete response. It changes time to first token and is not
compatible with a promise of immediate SSE delivery. The hold is bounded per
stream by `--ext-proc-max-body-bytes` (the virtual host's
`request_body_buffer_limit`), not by the 1 MiB connection buffers: a larger
request gets `413` before dispatch and a larger response gets `500` without
releasing its bytes. Each in-flight request can therefore hold up to
`max_body_bytes` for its request and again for its response; size the
`limits.max_heap_bytes` overload bound and the container memory for that.

This mode stays `BUFFERED` on purpose. The processor here is an operator's
content inspector, not AIPlex usage settlement: usage for these requests is
recorded by the AIPlex API behind Envoy, so nothing depends on the processor
seeing the stream. A `STREAMED` response would release each chunk after the
processor saw only that chunk, so a refusal could no longer withhold content
already sent, which breaks the contract that a refused response releases no
provider bytes. The egress preset below streams responses because its
processor settles usage and does not withhold content. The alternative,
`passthrough_uninspected`, explicitly omits response-body inspection. Neither
choice claims real-time streaming redaction. Envoy Gateway mode refuses this
configuration rather than emitting a SecurityPolicy that drops the processor.

Body-independent API authorization no longer buffers prompts at 64 KiB. Rust
authorization retains the bound for legacy body-dependent routes; AP routes
disable that body copy because the API handles resource authorization. Align the
edge buffer, application limits, and scanner limits instead of assuming that
raising one limit raises the others.

For protocol details see the [Envoy external processor contract](https://www.envoyproxy.io/docs/envoy/v1.40.2/api-v3/extensions/filters/http/ext_proc/v3/ext_proc.proto).
Resource limits shared by every generated bootstrap are listed in
[EnvoyLite resource limits](integrations-iap-wif-envoylite-mdm.md#generated-configuration-and-resource-limits).

### Third-party APIs and tool traffic

AIPlex applies the built-in hook to supported model calls and managed MCP
`tools/call` exchanges. Installing its stdio MCP server only adds AIPlex tools to
the client; it does not redirect the client's model traffic, other MCP servers,
browser requests, or subprocess network calls. Access-point admission for an
agent also does not inspect every network request that agent later makes.

For another HTTP API, put a compatible processor on its enforced reverse-proxy
or forward-proxy path and define its request/response schema explicitly. The
EnvoyLite profile above routes AIPlex access points; it does not turn AIPlex into
a generic third-party API proxy. Files, uploads, compressed bodies, bidirectional
streams, and opaque encodings each need supported extraction or an explicit
refusal. Destination control without TLS termination cannot run content DLP.

## Egress callouts (evaluate and settle)

When an enterprise forward proxy, Google Cloud Secure Web Proxy (SWP), Envoy `ext_proc`, or managed browser companion inspects outbound AI requests whose wire remains external to AIPlex access points, it can delegate admission, policy, hook scanning, quota reservation, and usage ledger accounting to two fail-closed tenant-scoped endpoints (`pkg/egresscallout/`, `internal/api/egress_callout.go`):

- **`POST /api/v1/egress/evaluate`** (`RouteAuthenticated`, body capped at `MaxBodyBytes = 8 MiB`, `DisallowUnknownFields`, duplicate JSON keys rejected):
  - Identity (`tenant_id`, `principal_id`) is derived strictly from the server-verified credential (`caller-supplied tenant_id` / `principal_id` fields fail closed).
  - Supports `wire_format` values `businessaicode`, `cloudcode-pa`, `genai`, `anthropic`, `openai`, and `antigravity-web` alongside `proxy_id`, `destination_host`, `destination_path`, `method`, optional `access_point_id`, `model`, and `body`.
  - For native Business AI Code generation send `require_baic_token_budget: true` and require `baic_token_budget: true` with the allow. This guards against disabled quotas or a flat tariff. [Set up per-user USD limits](business-ai-code-spend.md#reserve-a-weekly-allowance-per-developer).
  - Evaluates access-point admission (including caller kinds and `ap.Models`), compiled `access-policy` rules, request hooks, and QuotaPlex reservations, persisting an ownership-bound single-use `reservation_id` via `ResourceReservationStore` (`resources.Store` CAS `Put(..., 0)` + revision-checked `Claim` returning `ErrAlreadySettled` on concurrent or duplicate settlement, enforcing exact `(tenant, principal)` ownership, `MaxReservations = 16384`, default TTL `15m`; falls back to process-local storage only when no durable store is wired). Returns `decision: "allow" | "deny"`, `reservation_id`, `policy_id`, `policy_rule`, `audit_policy_rules`, `hook_decision`, `budget_ids`, and `observed_model` / `observed_provider`. Policy and budget denials send `policy.denial` and `budget.exhausted` [alerts](alerts.md), and settled `egress_callout` records appear alongside `managed` gateway telemetry in [marketplace analytics](marketplace.md).
- **`POST /api/v1/egress/settle`** (`RouteAuthenticated`, ownership-bound single-use consumption of `reservation_id`):
  - Accepts `reservation_id`, `http_status`, `aborted`, `latency_ms`, optional `response_body`, and optional `observed_usage` (`input_tokens`, `output_tokens`, `cached_tokens`, `cache_write_tokens`, `thought_tokens`, `total_tokens`, `usage_unknown`, preserving `nil` vs `0`).
  - Runs response hooks, settles or releases the QuotaPlex reservation, and writes a usage ledger record with **`source = "egress_callout"`** (`usageledger.SourceEgressCallout`). Missing, foreign-owned (`403`), expired (`409`), or duplicate settlements fail closed.

### Envoy egress bridge for native client sign-in

`cmd/aiplex-egress-extproc` (`aiplex-egress-extproc`) and the `envoylite.EgressProxy` preset (`pkg/envoylite/egress_proxy.go`) bridge Envoy HTTP external processing directly to `/api/v1/egress/evaluate` and `/settle` so enterprises can keep native IDE/CLI OAuth tokens untouched while enforcing identical QuotaPlex custom windows and 1P/3P `AccessPolicy` rules across all 6 wires (`businessaicode`, `cloudcode-pa`, `genai`, `anthropic`, `openai`, `antigravity-web`).

The [Helm chart](#the-egress-bridge-in-the-helm-chart) runs the bridge by
default. Outside Kubernetes, render a standalone Envoy config with one flag:

```bash
aiplex envoylite render --egress --out-dir ./egress
```

`--egress` puts the bridge on loopback next to Envoy
(`--egress-proxy-ext-proc-upstream http://127.0.0.1:9443`) and, when neither
`--iap` nor `--egress-proxy-ext-authz-upstream` supplies identity, reads each
caller's AIPlex token from the `x-aiplex-caller-token` header
(`--egress-proxy-identity-header`). Flags you leave out come from the CLI's own
configuration, and the command prints each one it filled in and where from:

| Flag | Default source |
| --- | --- |
| `--upstream` | The API the CLI targets: `--url`, `AIPLEX_URL`, then the current context. Not in `--mode docker-compose`, which runs its own `aiplex-api` container. A URL with a base path is refused; pass the origin. |
| `--access-point` | The current context's saved access point (`aiplex config set-context <name> --access-point <id>`) when the CLI targets that context's API, else the access point a running `aiplex dev` seeded when the CLI targets it. |

Explicit flags always win. There is no tenant setting: the API takes the tenant
from each caller's verified token. In standalone mode the command also prints
the matching `aiplex-egress-extproc` command line (API URL, identity header,
access point). Settings that are still missing are listed together in one
error, for example `--egress-proxy-ext-proc-upstream` in Compose mode, where
the bridge runs in its own container and needs an `https://` origin, and
`--iap-audience` with `--iap`.

A Docker Compose sidecar bundle with every option spelled out:

```bash
aiplex envoylite render \
  --mode docker-compose \
  --upstream https://aiplex-api.internal.example \
  --iap \
  --iap-audience /projects/123456789/global/backendServices/987654321 \
  --egress-proxy-ext-proc-upstream https://aiplex-egress-extproc.internal:9443 \
  --egress-proxy-timeout-ms 5000 \
  --egress-proxy-max-request-body-bytes 8388608 \
  --egress-proxy-stream-idle-timeout-seconds 1800 \
  --out-dir ./egress-proxy
```

* **Identity header:** the configured `identity_header` carries the caller's
  own AIPlex token (`Bearer <token>` or the bare token). The bridge passes it
  to `/api/v1/egress/evaluate`, where the API verifies it. Envoy removes it
  before dispatch on governed hosts and, since this release, on exempt token
  hosts too, so a client that sends it on every request does not disclose it
  to `sts.googleapis.com` or the other exempt endpoints.
* **Preset constraints and defaults:** `EgressProxy` is supported in `--mode standalone` (`envoy.yaml`) and `--mode docker-compose` (`envoy.yaml` plus `docker-compose.envoylite.yaml` containing the `aiplex-egress-extproc` service). It is rejected in `--mode envoy-gateway`, mutually exclusive with `--ext-proc-upstream`, and defaults `--authz-mode` to `none` (refusing HTTP `ext_authz` because identity is read from verified dynamic metadata such as `jwt_authn` IAP or gRPC `ext_authz`). `ext_proc_upstream` requires `https://` unless pointing at loopback (`127.0.0.1`, `localhost`, or `[::1]`).
* **Exact `aiplex envoylite render` flags and `EgressProxy` fields:** `--egress` (the defaults above; any `--egress-proxy-*` flag overrides its default), [`--egress-proxy-downstream-mtls`](egress-identity.md#connect-a-managed-broker-directly) (`downstream_mtls`, standalone mode, default off), [`--egress-proxy-ext-authz-upstream`](egress-identity.md) (`ext_authz_upstream`, optional trusted gRPC service for explicitly selected BAIC hosts), `--egress-proxy-ext-proc-upstream` (`ext_proc_upstream`), `--egress-proxy-timeout-ms` (`timeout_ms`, `1..30000`, default `5000`), `--egress-proxy-max-request-body-bytes` (`max_request_body_bytes`, `1024..67108864`, default `8388608` / 8 MiB; the per-request `request_body_buffer_limit` on governed hosts, while listener and cluster connection buffers stay at 1 MiB), `--egress-proxy-stream-idle-timeout-seconds` (`stream_idle_timeout_seconds`, `60..86400`, default `1800`), `--egress-proxy-exempt-auth-hosts` (`exempt_auth_hosts`), `--egress-proxy-governed-hosts` (`governed_hosts`), and `--egress-proxy-identity-header` (`identity_header`). In JSON/YAML `envoylite.Request`, `egress_proxy` also supports `upstream_overrides` and `metadata_namespaces`.
* **Auth host bypass & fail-closed host allowlist:** By default, token/OAuth hosts (`sts.googleapis.com`, `oauth2.googleapis.com`, `accounts.google.com`, `iamcredentials.googleapis.com`) bypass both `jwt_authn` and `ext_proc` so client token exchanges are never body-inspected. Default governed model hosts are `businessaicode.googleapis.com`, `cloudcode-pa.googleapis.com`, `generativelanguage.googleapis.com`, `aiplatform.googleapis.com`, `api.anthropic.com`, and `api.openai.com`. Overlap between `exempt_auth_hosts` and `governed_hosts` is rejected at render time, and any unlisted destination host hits a catch-all virtual host returning `403`.
* **`aiplex-egress-extproc` flags, env vars, and health probes:**

| Flag | Environment variable | Default / Purpose |
| --- | --- | --- |
| `--listen-addr` | `AIPLEX_EGRESS_LISTEN_ADDR` | `:9443` (gRPC Envoy v3 `ExternalProcessor`) |
| `--health-addr` | `AIPLEX_EGRESS_HEALTH_ADDR` | `:9444` (`/healthz`, `/readyz`; Compose shifts to `:9445` if listener uses `:9444`) |
| `--aiplex-url` | `AIPLEX_EGRESS_AIPLEX_URL` | Required AIPlex API base URL for `/api/v1/egress/evaluate` & `/settle` |
| `--proxy-id` | `AIPLEX_EGRESS_PROXY_ID` | `envoy-ext-proc` |
| `--access-point` | `AIPLEX_EGRESS_ACCESS_POINT` | Optional access point ID passed to `/evaluate` |
| `--identity-header` | `AIPLEX_EGRESS_IDENTITY_HEADER` | Forwarded caller bearer header (read from Envoy request headers; stripped before upstream) |
| `--metadata-namespaces` | `AIPLEX_EGRESS_METADATA_NAMESPACES` | Trusted Envoy dynamic metadata namespaces (`envoy.filters.http.ext_authz`, `envoy.filters.http.jwt_authn`) |
| `--exempt-auth-hosts` | `AIPLEX_EGRESS_EXEMPT_AUTH_HOSTS` | Comma-separated auth hosts exempt from evaluation |
| `--host-wire-overrides` | `AIPLEX_EGRESS_HOST_WIRE_OVERRIDES` | `host=wire_format` overrides for any of the 6 supported wires |
| `--allow-non-human-workload` | `AIPLEX_EGRESS_ALLOW_NON_HUMAN_WORKLOAD` | `false`; permit service-account callers instead of failing closed |
| `--require-baic-token-budget` | `AIPLEX_EGRESS_REQUIRE_BAIC_TOKEN_BUDGET` | `false` by default. Require confirmed per-user USD token admission for BAIC generation. Control calls retain their own policy. |
| `--allow-request-transform` | `AIPLEX_EGRESS_ALLOW_REQUEST_TRANSFORM` | `true`; allow redaction/hook transforms on request bodies |
| `--proxy-service-account` | `AIPLEX_EGRESS_PROXY_SERVICE_ACCOUNT` | Optional explicit proxy SA identity to reject on human traffic |
| `--max-request-body-bytes` | `AIPLEX_EGRESS_MAX_REQUEST_BODY_BYTES` | `8388608` (8 MiB) |
| `--max-unary-usage-bytes` | `AIPLEX_EGRESS_MAX_UNARY_USAGE_BYTES` | `1048576` (1 MiB) |
| `--evaluate-timeout` / `--settle-timeout` | `AIPLEX_EGRESS_EVALUATE_TIMEOUT` / `AIPLEX_EGRESS_SETTLE_TIMEOUT` | `5s` / `5s` |
| `--max-concurrent-streams` | `AIPLEX_EGRESS_MAX_CONCURRENT_STREAMS` | `0` (gRPC default, unbounded). Caps ext_proc streams per Envoy HTTP/2 connection |
| `--keepalive-time` / `--keepalive-timeout` | `AIPLEX_EGRESS_KEEPALIVE_TIME` / `AIPLEX_EGRESS_KEEPALIVE_TIMEOUT` | `30s` / `10s`. Server pings idle Envoy connections and closes dead ones |
| `--keepalive-min-time` | `AIPLEX_EGRESS_KEEPALIVE_MIN_TIME` | `10s`. Shortest client ping interval accepted. Keep it at or below the Envoy cluster's `connection_keepalive.interval`; gRPC's own default (5m) answers Envoy keepalive pings with `GOAWAY too_many_pings` |
| `--max-connection-age` / `--max-connection-age-grace` | `AIPLEX_EGRESS_MAX_CONNECTION_AGE` / `AIPLEX_EGRESS_MAX_CONNECTION_AGE_GRACE` | `0` / `0` (off). With several bridge replicas, set an age (e.g. `5m`) so Envoy reconnects and rebalances after a scale-out, and a grace longer than your longest stream (e.g. `1h`) |
| `--tls-cert`, `--tls-key`, `--static-bearer-env`, `--log-level` | `AIPLEX_EGRESS_TLS_CERT`, `AIPLEX_EGRESS_TLS_KEY`, `AIPLEX_EGRESS_STATIC_BEARER_ENV`, `AIPLEX_EGRESS_LOG_LEVEL` | Bridge mTLS/TLS listener, fallback service token env name, and log level (`info`) |

* **Identity isolation & shared-SA guard:** Envoy strips caller-spoofable headers (`x-jwt-sub`, `x-aiplex-caller-kind`, `x-aiplex-tenant`, `x-aiplex-auth-source`, `x-aiplex-principal`, `x-aiplex-groups`, `x-goog-iap-jwt-assertion`, and the configured `identity_header` before upstream dispatch). Envoy's `forward_rules.allowed_headers` forwards only safe headers (`:authority`, `:method`, `:path`, `:status`, `content-type`, `content-encoding`, `accept`, `x-request-id`, `traceparent`, `anthropic-version`, `x-goog-api-client`, `x-envoy-upstream-service-time`, plus optional `identity_header`) and **never** sends `authorization`, `x-api-key`, `x-goog-api-key`, `cookie`, `set-cookie`, or raw IAP JWT assertions to `ext_proc`. `ExtractVerifiedCaller` accepts verified identity from `envoy.filters.http.ext_authz` or `envoy.filters.http.jwt_authn` metadata and refuses shared service-account identities (`*.iam.gserviceaccount.com`, `serviceAccount:...`, `system:serviceaccount:...`, `is_service_account`, `workload_kind: service_account`, or matching `--proxy-service-account`) with `403 SHARED_PROXY_SA_FORBIDDEN` unless `--allow-non-human-workload` is set.
* **Streaming SSE settlement, pre-dispatch blocks, and fail-closed disconnects:**
  * Envoy runs synchronous fail-closed `ext_proc` (`failure_mode_allow: false`, `observability_mode: false`, `allow_mode_override: false`, `disable_clear_route_cache: true`, `disable_immediate_response: false`) with `RequestBodyMode: BUFFERED` and `ResponseBodyMode: STREAMED` (WebSocket upgrades disabled).
  * A request body message that does not end the stream is refused with `400 INVALID_REQUEST` before evaluation. In `BUFFERED` mode that happens only when request trailers follow, and `request_trailer_mode: SKIP` never delivers them, so continuing would have sent the request upstream without admission. Send buffered requests without trailers.
  * Pre-dispatch denials (`429` or `403`) return an immediate response in the target protocol with zero bytes sent upstream. The proxy forwards a positive `Retry-After` when known. Both `QUOTA_BUDGET_EXHAUSTED` and legacy `QUOTA_EXCEEDED` carry `X-Should-Retry: false`. Only a confirmed budget refusal can offer a top-up link. Rate and concurrency limits keep their own codes.
  * For SSE responses, `SSEUsageAccumulator` (`pkg/egresscallout/sse_usage.go`) parses chunks in bounded `O(1)` memory (`DefaultMaxSSELineBytes = 256 KiB`, `DefaultMaxSSEEventBytes = 512 KiB`) without buffering the full stream in RAM. Framing is the shared WHATWG decoder in `pkg/sse` (CR, LF and CRLF line endings, also split across chunks); an oversized line or event is skipped and makes the usage unknown.
  * When Envoy fails before reaching upstream (for example HTTP `503` without `x-envoy-upstream-service-time`, or a stream closed before `allow` was committed), `abortPreDispatch` releases the reservation (or settles `aborted: true, usage_unknown: true` when no abort hook applies). On any mid-stream client/upstream disconnect, truncated SSE stream, unsupported `content-encoding`, or decompressed unary overflow, `aiplex-egress-extproc` settles `aborted: true` with `usage_unknown: true`, retaining unknown quota exposure (`status: "unknown"`, `error_class: "egress_aborted"` or `"usage_unknown"`, `source: "egress_callout"`) instead of counting zero.
* **Single-hop scope invariants & BAIC overage attribution:** `aiplex-egress-extproc` is strictly scoped to single-hop admission, policy enforcement, and bounded streaming telemetry (`egress_callout`). It never performs multi-backend failover (`:authority` / `:path` / host rewriting), never injects model-picker or Anthropic `cache_control` breakpoints, and never proxies, mints, or reads client `Authorization` OAuth credentials. When a matched `google-businessaicode` surface has `allow_overage: true`, `billing_mode: "mixed"`, or mixed 1P/3P model families, both managed gateway routes and `egress_callout` records stamp `billing_tier: "unknown"` and emit `BAIC_OVERAGE_BILLING_TIER_UNKNOWN` diagnostics (even with delegated OAuth or direct WIF STS) rather than attributing potential pay-as-you-go spillover to `included_pool`.

### The egress bridge in the Helm chart

The chart (`deploy/helm/aiplex`) runs the bridge by default
(`egress.enabled: true`, `templates/egress.yaml`). Each pod of the
`aiplex-egress` Deployment holds:

* an init container, `aiplex-egress-extproc render-envoy`, that renders
  `envoy.yaml` from the `aiplex-egress` ConfigMap with the same renderer as
  `aiplex envoylite render` (`pkg/envoylite`). The ConfigMap is built from the
  values: governed and exempt hosts, timeouts, body limit, identity header and
  access point. An invalid request stops the pod from starting;
* Envoy (`envoyproxy/envoy:v1.40.2@sha256:8de97e654644827d62afdbf7e1d3dc9fee01a8690d410dd1c63a30dc6b6cecbb`,
  the release `pkg/envoylite` is validated against) listening on `egress.port` (8080);
* `aiplex-egress-extproc` from the same release as the chart, listening for
  Envoy on `127.0.0.1:9443` only, with `/healthz` and `/readyz` on 9444. It
  calls the chart's own API Service,
  `http://aiplex-api.aiplex-system.svc.cluster.local:8080`.

The `aiplex-egress` Service exposes port 8080 inside the cluster. The chart
publishes it on no Gateway. With `mesh.enabled`, the AuthorizationPolicy
`allow-egress-clients` admits workloads from `egress.clientNamespaces`, or any
workload with a mesh identity when the list is empty. Two replicas get a
disruption budget, zone and host spread and surge-only rollouts;
`egress.autoscaling` scales on the Envoy container's CPU. Both containers run
as non-root with a read-only root filesystem and no capabilities, and neither
mounts a service-account token.

The chart holds no secret for the bridge. Callers send their own AIPlex token
in `egress.identityHeader` (default `x-aiplex-caller-token`). Without IAP or an
ext_authz identity service in front, that header is the only identity source,
so the chart refuses an empty value or a provider credential header.

Turn it off with `--set egress.enabled=false`. The image is
`<global.registry>/aiplex-egress-extproc:<appVersion>` by default; mirror it
next to `aiplex-api`, or set `egress.image.repository`/`digest`. The Cloud
Build pipeline (`deploy/cloudbuild/cloudbuild.yaml`) builds, signs and deploys
it by digest, and the Terraform Binary Authorization policy admits
`docker.io/envoyproxy/*`.

What the in-chart bridge does and does not do:

* It enforces admission, access policy, hooks, QuotaPlex reservation and
  settlement for requests that reach it on a governed host, and answers `403`
  for any other host.
* It listens on plain HTTP and routes by the request's `Host`/`:authority`. A
  client must send the request with the provider's host as authority, for
  example through a TLS-terminating forward proxy or an egress gateway that
  forwards to the Service. A harness base URL pointing at
  `http://aiplex-egress...:8080` alone does not work: the authority would be
  the Service name, and Envoy refuses it.
* It is not an HTTP CONNECT proxy and does not intercept TLS. `HTTPS_PROXY`
  pointing at it does not work.
* It does not block anything by existing. The workstation, sandbox or pod
  network must still block direct paths to providers
  ([above](#make-the-approved-network-path-mandatory)), for example with a
  Kubernetes NetworkPolicy or mesh egress policy on the harness namespaces; the
  chart installs none.
* It is reachable only inside the cluster. Laptops and workstations need their
  own path to it (an internal load balancer with downstream mTLS, or a
  standalone render) and their own network controls.
* The pod has not been run in a cluster. The chart's request is rendered and
  turned into `envoy.yaml` by `tests/e2e/helm_egress_test.go`, the manifests are
  checked by `tools/check-chart-overlays.py`, `check-mesh.py` and
  `check-portable.py`, and the same request is the `egress-helm-chart-default`
  variant that `.github/workflows/envoy-config.yml` validates with the Envoy
  binary. The kind qualifications (`tools/qualification/`) install the chart
  with `egress.enabled=false`, because they build only the API image.

## Managed Chrome and Edge MDM with the MV3 companion

For hosted `antigravity.google` (`antigravity-web`), AIPlex renders zero-secret Chrome Enterprise and Microsoft Edge Enterprise MDM policies alongside the companion Manifest V3 scaffold (`pkg/mdm/browser.go`, `integrations/chrome-enterprise/`):

- **Platforms and target artifacts (`aiplex mdm export`):**
  - **Linux:** `/etc/opt/chrome/policies/managed/aiplex-browser-policy.json` and `/etc/opt/edge/policies/managed/aiplex-browser-policy.json`
  - **macOS:** Jamf Pro / Kandji `.mobileconfig` payloads (`com.google.Chrome`, `com.microsoft.Edge`, and `3rdparty` extension managed storage) plus staged JSON under `/Library/Application Support/aiplex/browser/`
  - **Windows:** Intune ADMX OMA-URI descriptors (`./Device/Vendor/MSFT/Policy/Config/Chrome~Policy~googlechrome/...` and `Edge~Policy~microsoft_edge/...`) plus `.reg` files under `C:\ProgramData\aiplex\browser\`
- **Zero-secret managed schema (`integrations/chrome-enterprise/managed_schema.json`):** `aiplex_base_url`, `access_point_id`, `egress_callout_url`, `mode` (`managed-egress` | `gateway-bridge`), and `allowed_workspace_domains` (mapped to `AllowedDomainsForApps` and `RestrictSigninToPattern`).
- **Companion service worker (`integrations/chrome-enterprise/policy_bridge.js`):** Reads `chrome.storage.managed`, validates endpoints (`https://` or loopback `http://`), and fails closed when calling `<egress_callout_url>/evaluate` with a caller-supplied runtime OIDC bearer token; never stores or fabricates credentials.
- **Enforcement boundaries:**
  1. Hosted `antigravity.google` has **no native `gateway.enabled` switch** and keeps interactive Google Workspace login.
  2. The MV3 companion extension **does not inspect or block raw browser network traffic on its own**; full payload inspection and blocking require a corporate forward proxy / SWP configured via `ProxyMode: pac_script` / `ProxyPacUrl` (calling `/api/v1/egress/evaluate`) plus OS/network egress blocks against unproxied traffic.
  3. Chrome/Edge `URLBlocklist` is unconditional and cannot gate access on whether the extension or PAC proxy is healthy—pair `--block-unmanaged-antigravity-web` with SWP rules rather than relying on `URLBlocklist` alone.

## Prove enforcement before enabling it for a fleet

| Test | Required evidence |
| --- | --- |
| Normal model/tool turn | Actual installed client completes through the expected route, with matching request/usage records |
| Clear gateway/proxy variables or change client settings | Direct protected-provider request fails from the managed environment |
| Direct API backend with ordinary bearer | Refused when IAP-required is configured; direct network reachability also restricted |
| Valid IAP assertion for another audience, expired assertion, forged identity headers | Refused |
| Direct native/per-surface/tool execution with broad grants | `ACCESS_POINT_REQUIRED` before dispatch |
| Revoke admission while a hook or credential acquisition waits | No later billable dispatch, including retries |
| PII split across input parts or streamed output | Detection/refusal consistent with the documented representation and buffering policy |
| Scanner timeout, skipped SDP, missing result, wrong template, oversized input | Refusal with safe diagnostics and no upstream request on request-phase failure |
| Response-phase refusal | Protected content withheld; actual provider usage remains recorded |
| Files, tool definitions, provider errors, A2A, and unmanaged subprocesses | Each has explicit tested coverage or an explicit block/exception; no implied coverage |

Use synthetic test data. Do not upload customer PII merely to prove a detector
works. In this repository, Go unit, `-race`, E2E, and container integration
tests verify the `ext_proc` bridge and `EgressProxy` Envoy wiring against mock
upstreams (`pkg/egresscallout/extproc/server_test.go`,
`internal/api/workstream3_egress_extproc_e2e_test.go`,
`pkg/envoylite/egress_proxy_test.go`, and live Envoy container execution via
`TestEnvoyProxyIntegration` / `runEgressExtProcPresetTest` in
`pkg/envoylite/proxy_integration_test.go`), as well as MDM/wiring suites
(`pkg/mdm/browser_test.go`, `internal/apiserver/enterprise_wiring_test.go`).
Live provider hosts, customer Secure Web Proxy / corporate SWG appliances, IdP
JWT / IAP integration, Model Armor scanners, and enrolled Chrome/Edge
Enterprise browser fleets are **not** run here and require operator
qualification against your target environment. The Chrome Enterprise MV3 companion
scaffold in `integrations/chrome-enterprise/` has not been published to the
Chrome Web Store or run inside an enrolled browser fleet here.

See [project status](project-status.md) for the current qualification inventory.
