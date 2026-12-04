# Enterprise Integrations: IAP, WIF, EnvoyLite & MDM

AIPlex renders enterprise configuration and verifies configured identity and
execution policy. Generated artifacts contain credential references, not token
values. Rendering a bundle does not deploy it or establish fleet enforcement.
For normal Google sign-in, environment variables, mandatory routing, IAP and
Model Armor, start with [enforced egress](enforced-egress.md).

Every generator below is available in three places with the same underlying Go packages:

- **Console** (`/integrations`: tabs for Google IAP, WIF and OIDC, EnvoyLite, MDM fleet and OpenTelemetry)
- **CLI** (`aiplex mdm export`, `aiplex envoylite render`, `aiplex export`)
- **HTTP API** (`/api/v1/integrations/*`, `/api/v1/identity/discover`, `/internal/envoy/authorize`)

---

## 1. Google Cloud Identity-Aware Proxy (IAP)

AIPlex verifies Google Cloud IAP edge assertions (`X-Goog-Iap-Jwt-Assertion`) using ES256 against `https://www.gstatic.com/iap/verify/public_key-jwk` with strict issuer (`https://cloud.google.com/iap`) and audience pinning.

- **Fail-closed opt-in**: `X-Goog-Iap-Jwt-Assertion` is ignored unless IAP is explicitly configured (`AIPLEX_IAP_ENABLED=true` + `AIPLEX_IAP_AUDIENCE=/projects/<num>/global/backendServices/<id>`, or a `google-iap` user federation provider). Spoofed IAP headers never override `Authorization: Bearer`.
- **Required edge assertion**: `AIPLEX_IAP_REQUIRED=true` additionally requires
  one valid assertion from the explicitly pinned IAP source. Ordinary bearer-only
  requests cannot use a directly reachable backend. Restrict backend ingress as
  well; signed assertion verification does not prove a network perimeter.
- **BeyondCorp Context-Aware Access**: optional `AIPLEX_IAP_ACCESS_LEVELS` requires at least one configured level in the verified IAP JWT's `google.access_levels` (any-of).
- **Rust edge sidecar (`authz/`)**: supports ES256 and ES384 in addition to RS256, opt-in `IAP_ENABLED=true` + `IAP_AUDIENCE`, `/ap/<id>/...` edge authentication, and injects `x-jwt-sub` and `x-aiplex-auth-source` upstream headers.
- **Helm**: configure `api.iap.enabled`, `api.iap.required`, `api.iap.audience`,
  and `api.iap.accessLevels` in `deploy/helm/aiplex/values.yaml`.

Stock Antigravity gateway keys are not Google IAP credentials. A separate
compatible IAP authentication flow/broker is required; `aiplex auth token-proxy`
does not supply that broker. Although IAP supports a separate
`Proxy-Authorization` credential, current required-IAP mode uses the IAP assertion
as the application identity and does not verify or link a second app bearer.
A service-account broker therefore makes callers share the broker's principal;
preserving the human principal requires IAP to authenticate that human or a new
verified dual-identity bridge, which is not implemented. IAP protects the selected
AIPlex path, not native Google traffic that never reaches it.

---

## 2. Workforce & Workload Identity Federation (WIF)

- **OIDC Discovery & IaC Generator** (`POST /api/v1/identity/discover`, `pkg/identitydiscover`): SSRF-guarded discovery of `/.well-known/openid-configuration` (with a fast path for `https://cloud.google.com/iap`), automatic preset recommendation (`google-iap`, `google-workforce-pool`, `github-actions`, `okta`, `microsoft-entra`, `generic-oidc`), and reviewable **Terraform**, **Helm**, **gcloud**, **AWS CLI**, and **Azure CLI** snippets.
- **Outbound WIF subject token sources** (`internal/connections/`): supports `token_file` (Kubernetes projected ServiceAccount JWTs mounted on disk) and `gcp_metadata_id_token` (GKE / Compute Engine metadata server ID tokens) alongside existing `gcp-wif-sts`, `gcp-sa-impersonation`, `azure-wif`, and `aws-sts-web-identity` brokers.

---

## 3. EnvoyLite (Zero-Kubernetes & Sidecar Edge Proxy)

`pkg/envoylite` and `aiplex envoylite render` emit three configuration bundles:

| Mode | Artifacts | Use case |
| --- | --- | --- |
| `standalone` | `envoy.yaml` | Bare-metal, VM, or Cloud Run sidecar Envoy v3 bootstrap |
| `docker-compose` | `envoy.yaml`, `docker-compose.envoylite.yaml` | Local or single-host stack with `aiplex-api` + `aiplex-authz` |
| `envoy-gateway` | `envoy.yaml`, `envoy-gateway-aiplex.yaml` | Standalone reference plus Gateway and SecurityPolicy manifests; operator supplies routing and deployment |

Model routes disable the total route timeout and emit `X-Accel-Buffering: no`.
Content hooks and external processing can still buffer or refuse a stream.
Authorization is fail-closed (`aiplex-authz` or the unified API check at
`/internal/envoy/authorize`). HTTP `ext_authz` preserves the original method and
appends its path to that prefix; the API accepts the exact endpoint and suffix
routes. It verifies the caller token, including the path-specific native SDK key
header, without copying the request body. `ENVOY_AUTHZ_TOKEN` is no longer used:
one `Authorization` header cannot be both an independent shared secret and the
caller credential. Other internal callbacks retain their own secret guards.
The check establishes identity only; the destination handler still enforces
resource grants and access-point admission. Rust AP routes also disable the body
copy, while legacy body-dependent Rust routes retain their 64 KiB bound.

`--require-access-point` restricts a standalone/Compose execution ingress to
access-point paths and exact GET/HEAD health probes. Configure
`AIPLEX_REQUIRE_ACCESS_POINT=true` on the API too; Compose emits it automatically.
`--iap` emits a required IAP filter and, in Compose, the corresponding required
API assertion setting. The generated TLS clusters verify the CA chain and
destination name using `/etc/ssl/certs/ca-certificates.crt`.

`--ext-proc-upstream` adds a synchronous fail-closed gRPC processor after
authorization. It requires AP-only ingress, HTTPS (except loopback), and a
separately deployed processor. Complete request/response buffering is the default;
`--ext-proc-response-mode passthrough_uninspected` explicitly omits response-body
inspection. WebSocket upgrades are disabled with a processor. Envoy Gateway mode
refuses these enforcement options rather than omitting their behavior. See the
[processor configuration and qualification contract](enforced-egress.md#external-processing-at-envoy).

```bash
aiplex envoylite render \
  --mode docker-compose \
  --upstream http://aiplex-api:8081 \
  --iap \
  --iap-audience /projects/123456789/global/backendServices/987654321 \
  --out-dir ./envoylite
```

---

## 4. Enterprise MDM Fleet Distribution

`pkg/mdm` and `aiplex mdm export` generate **strictly zero-secret** fleet deployment packages for:

- **MDM Platforms**: Jamf Pro (`.mobileconfig` XML + script), Kandji (Custom Profile + remediation), Microsoft Intune (OMA-URI JSON + PowerShell detection/remediation), FleetDM / osquery (YAML policy + drift compliance query), and raw OS system files (Ansible/Chef/Puppet/Nix).
- **Operating Systems**: macOS (`/Library/Application Support/...` + `LaunchAgent`), Linux (`/etc/...` + `systemd --user`), Windows (`C:\ProgramData\...` + Task Scheduler XML).
- **Clients**: Claude Code (`managed-settings.json`), Codex (`requirements.toml` + `managed_config.toml`), Gemini CLI (system `settings.json`), Antigravity (`admin_settings.json`), Antigravity ACP, and Branchyard (`branchyard.toml`), plus the loopback `aiplex auth token-proxy` daemon.
- **Enterprise CLI fallback**: `aiplex` automatically merges read-only enterprise contexts from `/Library/Application Support/aiplex/config.json` (macOS), `/etc/aiplex/config.json` (Linux), or `%ProgramData%\aiplex\config.json` (Windows) when the user has not configured a local context.

```bash
aiplex mdm export \
  --target jamf \
  --os macos \
  --access-point eng \
  --base-url https://aiplex.example.com \
  --clients claude-code,codex,gemini-cli,antigravity \
  --out-dir ./mdm-bundle
```

---

## Validation Status

- **Validated hermetically (automated unit & integration tests)**:
  - Go tests (`go test -race`) covering `pkg/mdm`, `pkg/envoylite`, `pkg/identitydiscover`, `pkg/userfederation` (`google-iap`), `internal/auth` IAP opt-in + BeyondCorp access levels, `internal/api` MDM/EnvoyLite/OIDC/EnvoyAuthorize handlers, and `cmd/aiplex-cli` offline `mdm export` / `envoylite render`.
  - Rust `authz/` tests (`cargo test --locked`) covering ES256 P-256 verification, algorithm-confusion rejection, opt-in `X-Goog-Iap-Jwt-Assertion`, `/ap/<id>/...` paths, and `x-jwt-sub` header injection.
- **Validated with actual Envoy and local fixtures**: the `envoy-ingress` CI job
  runs the generated bootstrap in the renderer's Envoy image, pinned to its
  resolved digest for the job. It checks a 128 KiB prompt, empty API authz body,
  original method/path handling, credential/query isolation, request and buffered
  response denial, AP-only routing, exact health exceptions, and processor
  outage. The job retains the image identity and test log as an artifact.
- **Not validated against live external services**: live Google Cloud IAP load balancer, live Jamf Pro / Kandji / Intune / FleetDM enrollment, live AWS/Azure/GCP WIF exchanges, or a production Envoy/processor deployment.

Generated Envoy bootstraps are decoded and validated against official Envoy v3
protobuf types in regression tests. This checks configuration structure and
enforcement choices; it does not replace traffic qualification against the exact
Envoy image, processor and managed client used in production.
