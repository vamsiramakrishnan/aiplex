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

### Generated configuration and resource limits

The Envoy bootstrap is built from Envoy's typed protobuf messages
(`github.com/envoyproxy/go-control-plane`) and rendered to YAML only after the
whole tree passes Envoy's validation rules, including inside typed extension
configs, and contains no deprecated field. Render returns an error instead of
an invalid bootstrap. Fail-closed and inspection settings that equal the proto
default (`failure_mode_allow: false`, the ext_proc `processing_mode`) are still
written out so a reviewer sees them.

Every generated bootstrap (ingress and egress) carries these limits:

| Setting | Value |
| --- | --- |
| Overload manager | `fixed_heap` monitor (`limits.max_heap_bytes`, default 1 GiB; `67108864..274877906944`); `shrink_heap` at 90 % and `stop_accepting_requests` at 95 % of it, refreshed every 250 ms. Set the heap to about 85 % of the container memory limit |
| Downstream connections | `global_downstream_max_connections` monitor (`limits.max_downstream_connections`, default 10000; `1..1000000`) |
| Connection buffers | `per_connection_buffer_limit_bytes: 1048576` (1 MiB) on the listener and every cluster |
| Whole-body inspection bound | `request_body_buffer_limit` on the virtual hosts whose ext_proc filter buffers bodies: `max_body_bytes` (ingress) or `max_request_body_bytes` (governed egress hosts). It bounds each buffered request, and in `buffer` response mode each buffered response, independently of the 1 MiB connection buffers |
| Downstream HTTP | `max_request_headers_kb: 60`, `request_headers_timeout: 10s`, `common_http_protocol_options.idle_timeout: 3600s`, `headers_with_underscores_action: REJECT_REQUEST`, `normalize_path`, `merge_slashes`, `path_with_escaped_slashes_action: REJECT_REQUEST` |
| Downstream HTTP/2 | `max_concurrent_streams: 100`, `initial_stream_window_size: 65536`, `initial_connection_window_size: 1048576` |
| Stream idle timeout | 1800 s on ingress (was 300 s; a long non-streamed reasoning call can be silent for minutes) and the egress `stream_idle_timeout_seconds` (default 1800 s) |
| Upstream gRPC (ext_proc, ext_authz) | The same HTTP/2 limits plus `connection_keepalive` every 30 s with a 10 s timeout (at or above the bridge's 10 s `--keepalive-min-time`) |
| Upstream clusters | Circuit breakers (1024 connections, 1024 pending, 2048 requests); outlier detection after 5 consecutive gateway failures (502/503/504 and connection errors), not for other 5xx answers, at most 50 % of hosts ejected, 30 s base ejection |
| Retries | At most one, and only on `connect-failure,refused-stream,reset-before-request`: failures where the upstream cannot have received the request, so a metered POST is never sent twice |

The `limits` object is part of `envoylite.Request` (API and SDKs); the CLI
renders the defaults. Limits on what these values mean in practice:

- Envoy enforces the body bound at flow-control chunk granularity, so a body a
  few KiB over the limit can still be buffered and inspected. A body well over
  it gets `413` (request, never sent to the provider) or `500` (response, never
  released). `TestEnvoyBufferLimitsIntegration` checks a 3 MiB request and
  response through a 4 MiB bound and refusals 1 MiB over it against Envoy.
- The clusters are single-endpoint `LOGICAL_DNS` clusters. Ejecting the only
  host would exceed the 50 % cap (`always_eject_one_host` is off), so Envoy
  never ejects it and outlier detection changes nothing in the generated
  topology; it takes effect only where the operator adds endpoints.
- The overload thresholds are Envoy's guidance, not a measurement of this
  workload. No load test of these limits has been recorded.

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

### One command for the whole upload: `aiplex mdm bundle`

`aiplex mdm bundle` writes everything an MDM administrator uploads, for macOS, Windows and Linux at once, from the current CLI context:

```bash
aiplex mdm bundle --access-point eng --out ./mdm-eng
```

- **Access point.** It comes from `--access-point`, or is the only access point the current context can see. With neither (several visible, or none), the command fails and lists the access points you can see; it never assumes one. The access point must exist and admit you (`GET /api/v1/access-points/{id}`); a missing one fails with exit code 4 and the list of visible ones. Without a selected context (or `--url`) the command cannot list or check access points and refuses.
- **Harnesses.** Each harness is checked against the access point with the same call `aiplex connect` uses (`GET /api/v1/overview/access-points/{id}/connect?client=…`). By default the bundle covers `claude-code`, `codex`, `gemini-cli` and `antigravity` and leaves out, with a note, any the access point says it cannot serve. A harness named in `--clients` that the access point cannot serve fails the command. A sign-in failure or outage fails the command rather than dropping harnesses.
- **Output.** `README.txt` (upload steps, the CLI install line, the verify commands and the canary note) and one directory per OS, each the unchanged output of the `mdm export` renderers: `macos/` (`--macos-target`, default `jamf`: `.mobileconfig` and install script), `windows/` (`--windows-target`, default `intune`: OMA-URI JSON with PowerShell remediation and detection scripts), `linux/` (`--linux-target`, default `files`: managed files and install script). Each directory has its own `enrollment.json` and `README.md`. The output directory must be empty or absent, so a bundle never mixes with an older one.
- **No secrets.** Payloads carry the access point URL and the token helper command (`aiplex --context enterprise auth print-token`), never a credential. Before writing, the command refuses any file that contains the caller's own token or anything shaped like a signed token, and names the file, not the value.
- **Policy from a URL.** The payloads hold the small managed files themselves. AIPlex does not serve managed harness settings at a URL, so no harness is pointed at one; serving them is future work.
- **Laptop URL.** `--base-url` sets the public URL laptops use when it differs from the API URL of your context.

**Push to a canary group first.** Assign the profiles to a small test group, a few laptops per OS and harness, before the whole fleet. A malformed managed-settings file can stop a harness from launching for everyone who receives it. Expand after the verify step in `README.txt` (`mdm verify` as administrator, then `mdm verify-user`, `login` and `whoami --server` as the developer, then one model request per harness) passes on those laptops. [Fleet rollouts](fleet-rollouts.md) record the rings.

The bundle has been run against `aiplex dev` and tested against a fake API; it has not been uploaded to a live Jamf, Kandji or Intune tenant.

### Per-target export: `aiplex mdm export`

`aiplex mdm export` renders one MDM target and OS at a time, with every option. `--access-point` has no default: without it, the command uses the only access point the current context can see, or fails with the list (earlier releases silently used `default`). With `--access-point` it renders offline and does not check that the access point exists.

```bash
aiplex mdm export \
  --target jamf \
  --os macos \
  --access-point eng \
  --base-url https://aiplex.example.com \
  --clients claude-code,codex,gemini-cli,antigravity \
  --model-discovery dynamic \
  --out-dir ./mdm-bundle
```

For Antigravity clients (`antigravity` / `antigravity-acp`), `--model-discovery dynamic` omits static `models.list` from the rendered MDM settings (keeping `gateway` and optional `defaultModelId`) so Tier 3 runtime discovery via `/v1beta/models` stays authoritative, while `--model-discovery static` (or the default when static `AllowedModels` is configured without dynamic mode) emits `models.list`. Pinned client background/utility models (such as Flash-Lite tier models) are checked against every active caller ACL (`clientplex.MissingPinnedModels`) so background client calls do not fail with `403`.

---

## Validation Status

- **Validated hermetically (automated unit & integration tests)**:
  - Go tests (`go test -race`) covering `pkg/mdm`, `pkg/envoylite`, `pkg/identitydiscover`, `pkg/userfederation` (`google-iap`), `internal/auth` IAP opt-in + BeyondCorp access levels, `internal/api` MDM/EnvoyLite/OIDC/EnvoyAuthorize handlers, `cmd/aiplex-cli` offline `mdm export` / `envoylite render`, and `mdm bundle` / `mdm export` access point resolution against a fake API (`cmd/aiplex-cli/cmd_mdm_bundle_test.go`).
  - Rust `authz/` tests (`cargo test --locked`) covering ES256 P-256 verification, algorithm-confusion rejection, opt-in `X-Goog-Iap-Jwt-Assertion`, `/ap/<id>/...` paths, and `x-jwt-sub` header injection.
- **Validated with actual Envoy and local fixtures**: Compose stacks run
  `envoylite.EnvoyImage`, Envoy `v1.40.2` pinned by the digest of its
  multi-architecture index; the CI workflows use the same reference and
  `TestEnvoyImageIsPinnedEverywhere` keeps them equal. The `Envoy
  configuration` workflow runs `envoy --mode validate` on every generated
  variant (failing on deprecation warnings too) and the buffer-bound test.
  The `envoy-ingress` CI job runs the generated bootstrap in that image. It checks a 128 KiB prompt, empty API authz body,
  original method/path handling, credential/query isolation, request and buffered
  response denial, AP-only routing, exact health exceptions, and processor
  outage. The job retains the image identity and test log as an artifact.
- **Not validated against live external services**: live Google Cloud IAP load balancer, live Jamf Pro / Kandji / Intune / FleetDM enrollment, live AWS/Azure/GCP WIF exchanges, live Antigravity client Tier 1 vs. Tier 3 `/v1beta/models` precedence against an external desktop client build, or a production Envoy/processor deployment.

Generated Envoy bootstraps are validated against official Envoy v3 protobuf
types when they are rendered, and every configuration variant is decoded again
from its YAML in regression tests (`pkg/envoylite/config_validation_test.go`). This checks configuration structure and
enforcement choices; it does not replace traffic qualification against the exact
Envoy image, processor and managed client used in production.

## Enrolling an existing laptop fleet

Choose an access point for each workforce cohort. Publish the AIPlex binary and its matching exported bundle through your existing MDM software channel. Keep the current and previous approved `enrollment.json` in your deployment repository. The MDM channel authenticates these files. The SHA-256 in the device report identifies the desired system configuration.

On the device, run the following in its system management context. An MDM installation script embedded in the bundle uses the same apply command. Deploy the reviewed binary to `/opt/aiplex/bin/aiplex` on macOS and Linux, owned by root with no group or other write access along the path. On Windows, deploy it to `Program Files\AIPlex\bin\aiplex.exe` under administrator control and run Intune scripts in 64-bit PowerShell on 64-bit Windows. Give developers a separate CLI entry point on their normal PATH. The generated management scripts use the package’s absolute path.

```bash
aiplex mdm plan --bundle enrollment.json -o json
aiplex mdm apply --bundle enrollment.json -o json
aiplex mdm verify --bundle enrollment.json -o json
```

| Device state | Behavior |
| --- | --- |
| Fresh system path | Apply creates the approved file. A repeat apply reports it current. |
| Existing policy from another administrator | Plan and apply report a conflict. The preflight checks the whole bundle before changing any policy. Agree on the effective policy with its owner. |
| Previously enrolled | Pass `--previous previous.json` to plan and apply. Replacement and removal require the installed bytes to match the approved baseline. A local edit blocks the rollout. |
| Interrupted upgrade | Rerun with the same two bundles. Each individual file is replaced atomically. A device can have mixed revisions until verification succeeds. |
| Rollback | Use `aiplex mdm apply --bundle previous.json --previous enrollment.json`, then verify against `previous.json`. Conflicting later edits require review. |
| Personal or repository files | System enrollment leaves these for the developer. Handle Antigravity ACP settings and project-level Branchyard configuration in their own user or repository context. |
| Offline laptop | MDM can redeliver when the device next checks in. [Fleet rollouts](fleet-rollouts.md) count it as offline once its last device receipt is older than the rollout's offline window, never as verified, until it reports again. |

The verifier checks approved file bytes and POSIX modes on supported system paths. The installer requires administrator-controlled paths. On Windows, test the local ACLs and delivered package under the intended Intune service identity. Fleet/osquery compares file hashes. On Windows its generated query assumes standard known-folder locations. Use native `mdm verify` for redirected locations. See the [managed client path and qualification matrix](managed-client-paths.md). A green file check establishes the installed configuration on that machine.

For an unattended upgrade, export the next profile with its approved predecessor. The installer and detection script embed the same transition, including paths to retire. Run `mdm verify --bundle transition.json` after deployment. Reverse the two revisions to generate the rollback package.

```bash
aiplex mdm export --target jamf --os macos --access-point eng \
  --base-url https://aiplex.example.com --clients claude-code,gemini-cli \
  --previous ./approved/v1/enrollment.json --out-dir ./approved/v2
```

**Complete the user session.** The old exporter wrote a YAML CLI configuration. The CLI loads a system `config.json`. Deploy the corrected bundle on previously provisioned machines as well. Existing user profiles can select another context, shadow a managed context with the same name, or override its endpoint in the environment. In the developer's normal shell, run:

```bash
aiplex mdm verify-user --bundle enrollment.json
aiplex --context enterprise login
aiplex --context enterprise whoami --server
```

Run the first command with the shell and flags your client usually uses. For a shell with a personal default, compare with `aiplex --context enterprise mdm verify-user --bundle enrollment.json` to verify an explicitly selected managed context. The first command compares the effective CLI endpoint and context with the approved bundle locally. Resolve a conflict before signing in. Use a distinct context name and fresh login when moving to a different identity or origin. Restart the actual harness, make an authorized model call, and match its request ID, access point and managed model exchange. Verify mandatory inspection and direct-egress controls independently in staging. Retain separate evidence for file adoption, identity and traffic.

**Roll out in rings.** Include one previously configured device per OS and harness in the first ring. Exercise an upgrade, an interrupted apply and a rollback before expanding. Count offline devices, conflicts and stale receipts separately from verified devices. [Fleet rollouts](fleet-rollouts.md) automate that bookkeeping: rings with gates, an approved bundle digest per operating system, authenticated device and developer receipts, and recorded promote, pause, rollback and complete decisions. They do not deliver files, run commands on devices or change network policy: your MDM still delivers the bundle and runs `aiplex fleet report files` and `aiplex fleet report network` with the device's agent identity binding credential and exactly one of `--presence-user` (the device's assigned OS user) or `--presence-group` (a shared workstation's group). The report writes `fleet-device.json` next to the system CLI configuration, owned by the administrator account and readable only by that user or group (a POSIX ACL on Linux, a `chmod +a` ACL on macOS, a protected DACL on Windows), so the MDM script must name the reader. The macOS and Windows permissions have not been run on real devices. Egress controls are rolled back by their own owners. Live Jamf, Kandji, Fleet and Intune enrollment requires qualification in the target estate; the guide's [staging procedure](fleet-rollouts.md#staging-procedure) lists the checks to run, and none of them has been run against live services.
