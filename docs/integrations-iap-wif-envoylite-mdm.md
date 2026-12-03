# Enterprise Integrations: IAP, WIF, EnvoyLite & MDM

AIPlex ships turnkey, zero-secret enterprise integration primitives under the **Apache 2.0** licence so platform teams can onboard single-tenant and multi-tenant developer fleets without enterprise paywalls or proprietary agents.

Every generator below is available in three places with the same underlying Go packages:

- **Console** (`/integrations`: tabs for Google IAP, WIF and OIDC, EnvoyLite, MDM fleet and OpenTelemetry)
- **CLI** (`aiplex mdm export`, `aiplex envoylite render`, `aiplex export`)
- **HTTP API** (`/api/v1/integrations/*`, `/api/v1/identity/discover`, `/internal/envoy/authorize`)

---

## 1. Google Cloud Identity-Aware Proxy (IAP)

AIPlex verifies Google Cloud IAP edge assertions (`X-Goog-Iap-Jwt-Assertion`) using ES256 against `https://www.gstatic.com/iap/verify/public_key-jwk` with strict issuer (`https://cloud.google.com/iap`) and audience pinning.

- **Fail-closed opt-in**: `X-Goog-Iap-Jwt-Assertion` is ignored unless IAP is explicitly configured (`AIPLEX_IAP_ENABLED=true` + `AIPLEX_IAP_AUDIENCE=/projects/<num>/global/backendServices/<id>`, or a `google-iap` user federation provider). Spoofed IAP headers never override `Authorization: Bearer`.
- **BeyondCorp Context-Aware Access**: optional `AIPLEX_IAP_ACCESS_LEVELS` requires every listed `google.access_levels` entry on the verified IAP JWT before granting access.
- **Rust edge sidecar (`authz/`)**: supports ES256 and ES384 in addition to RS256, opt-in `IAP_ENABLED=true` + `IAP_AUDIENCE`, `/ap/<id>/...` edge authentication, and injects `x-jwt-sub` and `x-aiplex-auth-source` upstream headers.
- **Helm**: configure `api.iap.enabled`, `api.iap.audience`, and `api.iap.accessLevels` in `deploy/helm/aiplex/values.yaml`.

---

## 2. Workforce & Workload Identity Federation (WIF)

- **OIDC Discovery & IaC Generator** (`POST /api/v1/identity/discover`, `pkg/identitydiscover`): SSRF-guarded discovery of `/.well-known/openid-configuration` (with a fast path for `https://cloud.google.com/iap`), automatic preset recommendation (`google-iap`, `google-workforce-pool`, `github-actions`, `okta`, `microsoft-entra`, `generic-oidc`), and reviewable **Terraform**, **Helm**, **gcloud**, **AWS CLI**, and **Azure CLI** snippets.
- **Outbound WIF subject token sources** (`internal/connections/`): supports `token_file` (Kubernetes projected ServiceAccount JWTs mounted on disk) and `gcp_metadata_id_token` (GKE / Compute Engine metadata server ID tokens) alongside existing `gcp-wif-sts`, `gcp-sa-impersonation`, `azure-wif`, and `aws-sts-web-identity` brokers.

---

## 3. EnvoyLite (Zero-Kubernetes & Sidecar Edge Proxy)

Not every team wants a full Kubernetes Envoy Gateway control plane. `pkg/envoylite` and `aiplex envoylite render` emit three ready-to-run topologies:

| Mode | Artifacts | Use case |
| --- | --- | --- |
| `standalone` | `envoy.yaml` | Bare-metal, VM, or Cloud Run sidecar Envoy v3 bootstrap |
| `docker-compose` | `envoy.yaml`, `docker-compose.envoylite.yaml` | Local or single-host stack with `aiplex-api` + `aiplex-authz` |
| `envoy-gateway` | `gateway.yaml`, `securitypolicy.yaml` | Kubernetes Gateway API + Envoy Gateway `SecurityPolicy` |

All rendered Envoy configs disable route timeouts (`timeout: 0s`) and proxy buffering (`X-Accel-Buffering: no`) for SSE token streams, enable WebSocket upgrades, wire fail-closed `ext_authz` (`aiplex-authz` or unified `POST /internal/envoy/authorize`), and optionally attach the Envoy JWT filter for Google Cloud IAP and OTLP tracing.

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
- **Not validated against live external services**: live Google Cloud IAP load balancer, live Jamf Pro / Kandji / Intune / FleetDM enrollment, live AWS/Azure/GCP WIF exchanges, or live Envoy proxy container traffic.
