# Run the AIPlex API on Kubernetes

Use the portable package for a **new** API deployment on Kubernetes 1.30 or later. Start with a private ClusterIP, two API replicas, a service account and a disruption budget, plus the [egress bridge](#the-egress-bridge-is-on-by-default), which is on by default. Add an existing Gateway, Istio and an Anvil connection only when you need them. No cloud account, in-chart identity server, cluster role or console image is required.

**Existing installations** should keep the full chart and their existing namespace choices. Switching a full installation to the portable package can remove resources, including namespaces managed by older charts. The full chart now marks chart-created namespaces for retention on uninstall. Check ownership before reinstalling. Merge overrides with current defaults rather than reusing stale values.

For more than one API replica, zone spread, autoscaling and the Envoy Gateway
and ext_proc settings that go with them, follow
[high availability and concurrency](high-availability.md).

## Install privately

1. Prepare the `aiplex-system` namespace, an existing PostgreSQL database and a Secret named `aiplex-postgres` in that namespace. Its `url` key holds the database connection string. Use your secret manager. Override `api.storage.databaseUrlSecret` to reuse another name or key.
2. Save this file as `team.yaml`. Replace the issuer, JWKS, audience, tenant and administrator group with your own values. The administrator group must match a verified workforce group in the issuer's tokens.

```yaml
api:
  env:
    AIPLEX_TENANT_ID: engineering
    JWT_ISSUER: https://login.example.com
    JWT_AUDIENCE: aiplex-api
    JWT_JWKS_URL: https://login.example.com/keys
  bootstrapAdminGroup: aiplex-operators
```

3. Download the chart and verify its checksum. Helm waits for the API readiness probe. Use your intended Kubernetes context.

```bash
version=2.5.2
base="https://github.com/vamsiramakrishnan/aiplex/releases/download/v$version"
chart="aiplex-$version.tgz"
curl -fsSLO "$base/$chart" &&
curl -fsSLO "$base/helm-checksums.txt" &&
sha256sum -c helm-checksums.txt &&
helm upgrade --install aiplex "./$chart" \
  --namespace aiplex-system --values team.yaml --wait --atomic &&
kubectl -n aiplex-system rollout status deployment/aiplex-api &&
kubectl -n aiplex-system port-forward svc/aiplex-api 8080:8080
```

In another shell, check `curl -fsS http://127.0.0.1:8080/readyz`. For management commands use this loopback address or a private management endpoint and a verified token with the right audience. Confirm the operator role with `aiplex whoami`. Readiness alone cannot verify caller grants.

`api.bootstrapAdminGroup` creates a deployment-managed binding named `aiplex-bootstrap-admin` pinned to the JWT issuer and workforce pool. It is optional when you already have an operator. Each API startup reapplies the binding. To retire it, establish another administrator, remove the value, wait for rollout and delete the saved binding with `aiplex iam role-bindings delete aiplex-bootstrap-admin`. For several issuers use [mounted configuration](helm-identity-config.md) and [explicit role bindings](authorization.md).

To build the same package from a checkout, run `bash tools/render-chart.sh --package .` with Helm 3, Python 3 and PyYAML. The package omits the optional Ory dependencies. The source chart retains its original GKE defaults.

**Pin the image by digest.** Every image value (`api`, `console`, `authz`, `opa`, `otel`, `egress`, `egress.envoy`) takes `repository`, `tag` and `digest`. With `digest` set, the reference is `repository@sha256:...` and the tag is ignored, so a moved tag cannot change what runs:

```yaml
api:
  image:
    digest: sha256:<the release image digest>
```

The chart refuses a digest that is not `sha256:` and 64 lowercase hex characters. The OPA, OpenTelemetry collector and Envoy images ship pinned by digest.

**Values are schema-checked.** The chart carries `values.schema.json`. Helm refuses an unknown key in a section the chart owns, so a typo such as `api.replcas` fails the install instead of being ignored. The Ory subchart sections, `global` and Kubernetes pass-through maps (`env`, `resources`, `nodeSelector`, `tolerations`, `affinity`, annotations) stay open.

**Overload.** Each API replica runs at most `api.concurrency.maxInFlight` gateway requests (default 512) and queues up to `maxQueued` (256) for at most `queueTimeout` (2s); beyond that it answers `503 SERVER_OVERLOADED` with `Retry-After`. Operator routes and callers' self-service routes each have slots of their own (`adminMaxInFlight`, `adminMaxQueued`, 64 each). Probes are exempt. See [load shedding](high-availability.md#load-shedding) before you change them.

## The egress bridge is on by default

Both the full chart and the portable package install `aiplex-egress`: Envoy and
`aiplex-egress-extproc` in one pod, wired to the chart's own `aiplex-api`
Service. Harnesses that keep their native provider sign-in send model calls
through it, and each call is admitted, policy-checked, quota-reserved and
settled by the API before Envoy forwards it. What it enforces, and what the
network must still enforce, is in
[enforced egress](enforced-egress.md#the-egress-bridge-in-the-helm-chart).
`helm upgrade --wait` also waits for these pods, so the
`aiplex-egress-extproc` image of the same release (and `envoyproxy/envoy`) must
be pullable from the cluster.

| Value | Default | Meaning |
| --- | --- | --- |
| `egress.enabled` | `true` | `false` leaves the bridge out entirely. |
| `egress.replicas` / `egress.autoscaling` | `2` / off | Two or more pods add a disruption budget, spread and surge-only rollouts. The HPA scales on the Envoy container's CPU. |
| `egress.identityHeader` | `x-aiplex-caller-token` | Header carrying the caller's own AIPlex token. Envoy strips it before any provider or token endpoint. Required; provider credential headers are refused. |
| `egress.accessPoint` | `""` | Access point sent with every evaluation. |
| `egress.governedHosts` / `egress.exemptAuthHosts` | envoylite defaults | Provider hosts the bridge governs, and token endpoints passed through uninspected. Other hosts get `403`. |
| `egress.timeoutMs`, `maxRequestBodyBytes`, `streamIdleTimeoutSeconds` | `5000`, 8 MiB, `1800` | Decision deadline, buffered request limit, stream idle limit. |
| `egress.allowNonHumanWorkload` | `false` | Refuse service-account callers unless `true`. |
| `egress.requireBaicTokenBudget` | `false` | Require a confirmed per-user USD budget for Business AI Code generation. |
| `egress.clientNamespaces` | `[]` | With `mesh.enabled`: namespaces admitted to the bridge. Empty admits any workload with a mesh identity. |
| `egress.port` | `8080` | Envoy listener and Service port. |
| `egress.image` | `<global.registry>/aiplex-egress-extproc:<appVersion>` | The bridge, also used by the init container that renders `envoy.yaml`. |
| `egress.envoy.image`, `maxHeapBytes`, `resources` | `v1.40.2` by digest, 384 MiB, 512Mi limit | Envoy; keep the heap ceiling at about 75–85% of the memory limit. |

The chart installs no NetworkPolicy. Blocking direct provider access from
harness namespaces is the cluster's job.

## Require an approved Antigravity process on GKE

Enable this only when the [endpoint broker](endpoint-broker.md) and mandatory egress route are ready. It covers **every API replica** in the deployment. Keep ordinary quota enforcement independent. Use chart and API version 1.5.0 or later for this [verifier configuration](business-ai-code-process-verification.md). The v1.4.0 chart ignores this new values field. Check the rendered Deployment before sending traffic.

1. Use shared PostgreSQL or Firestore for replay state. For Firestore set `api.storage.backend: firestore` and `global.projectId` to your project. Retain the API's existing database permissions.
2. For device enrollment, run the issuer under a separate Kubernetes service account using [Workload Identity Federation for GKE](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/workload-identity). Grant only the issuer [Cloud KMS CryptoKey Signer](https://docs.cloud.google.com/iam/docs/roles-permissions/cloudkms) on the dedicated CryptoKey. Pin the signing version in the issuer. The API and workstations need no KMS permissions.
3. Create a versioned, immutable ConfigMap in `aiplex-system`. Store only the verifier's public configuration in its `verifier.json` key. Restrict who can change the deployment and replace the ConfigMap. Merge these values into `team.yaml`.

```yaml
api:
  baicProcessVerifier:
    name: aiplex-baic-v1
    key: verifier.json
```

The chart mounts that key read-only at `/etc/aiplex/baic/verifier.json` and sets `AIPLEX_BAIC_PROCESS_VERIFIER_FILE` to the same path. Omit the shortcut if you already mount the file through `api.env` and `api.extraVolumeMounts`. Missing keys prevent pod startup. The API rejects invalid pins at startup.

**Activate and rotate.** Pause protected traffic during first activation. Change the ConfigMap name for each revision to trigger a rollout. For planned rotation, deploy overlapping public keys to every replica before switching the issuer. Retire old pins after the old enrollments and proofs expire. Wait for rollout completion and test a valid request plus a missing proof on each replica before reopening traffic. The latter must fail before reservation or provider dispatch.

**Roll back safely.** Keep the route closed if a rollout stalls or Helm restores a revision without enforcement. Restore the last working image and verifier reference that still trust only approved keys. Keep one replay mode across replicas. Pause issuance and drain outstanding proofs plus the clock-skew window before changing replay mode in either direction.

## Schedule a delegated session audit on GKE

The optional CronJob audits delegated OAuth session versions across the entire Secret Manager project. Use a chart and unified CLI image that support `aiplex identity reconcile-sessions`. Pre-create a dedicated service account in `aiplex-system` with Workload Identity and [operator permissions](gcp-permissions.md) for metadata reads. The chart adds no credentials or IAM grants. Verify `global.projectId` before enabling the job because the API also uses this setting.

```yaml
global:
  projectId: example-project
sessionReconciliation:
  enabled: true
  image: registry.example.com/aiplex:reviewed-tag
  serviceAccountName: session-operator
```

Replace the image with a pinned build of the unified CLI. By default the job runs at 02:17 UTC and emits JSON counts without modifying versions. Check failed jobs, incomplete scans and skipped versions. Keep one scheduler per project. Kubernetes prevents overlapping runs of the same CronJob and the job has no automatic retries.

Because overlapping runs are forbidden, a run without a deadline could block every later run. Kubernetes stops a run after `activeDeadlineSeconds` (default 1800) and skips a run that cannot start within `startingDeadlineSeconds` (default 300, at least 10) of its schedule. Raise the active deadline if a large project's audit needs longer; at four requests per second, 1800 seconds covers about 7,200 requests. The pod runs as UID 65532 with a read-only root filesystem, no capabilities, the `RuntimeDefault` seccomp profile and a 64 MiB `/tmp`. `resources` (default requests 50m CPU and 64Mi memory, limit 256Mi memory), `podSecurityContext` and `securityContext` are merged over the chart defaults, so override a key rather than removing it.

After reviewing the audit, grant destruction permission only to the operator and set both `apply: true` and an integer `maxDestroy` from 1 to 10000 under `sessionReconciliation`. The limit caps destruction requests per invocation. Treat them as irreversible. Remove both settings and revoke that permission to resume audits.

## Attach an existing Gateway and Istio

The [example values](https://github.com/vamsiramakrishnan/aiplex/blob/main/deploy/helm/istio-anvil.yaml) combine these options. Keep the identity and database settings on each upgrade. For a shared ingress, configure the HTTPS listener's `allowedRoutes` to accept HTTPRoutes from `aiplex-system`. Use the actual service account of the gateway pods. The controller owns the load balancer and certificate.

```yaml
gateway:
  existing:
    enabled: true
    name: public
    namespace: istio-ingress
    sectionName: https
    hostname: ai.example.com
    serviceAccount: public-istio
mesh:
  enabled: true
api:
  autoscaling:
    enabled: true
```

Merge these keys into the same values file. Set `api.env.AIPLEX_PUBLIC_URL` to `https://ai.example.com`. Enable sidecar injection in the existing namespace **before** starting the pods, and use a mesh-enrolled ingress with mTLS. This profile requires an Istio release whose v1 AuthorizationPolicy supports `source.serviceAccounts`. Only `/ap` reaches the API through this HTTPRoute. The gateway identity receives access to `/ap/*` on port 8080. An explicit denial covers other API paths. The API still verifies each caller. Keep administrative traffic private. For a controller without Istio, leave mesh disabled and omit `serviceAccount`. Then only the HTTPRoute path filter and AIPlex controls apply.

- Check `kubectl -n aiplex-system describe httproute ap-route` for Accepted and ResolvedRefs on the selected listener. Verify an authenticated access-point call, anonymous refusal and absence of a public management route. Verify injected proxies separately. Rendering policy alone cannot create a mesh.
- The chart sets no time limits on a Gateway that it does not own. Allow the Service `aiplex-api` there at least the [`response_header_timeout`](connected-plexes.md#time-limits-for-upstream-calls) of the connections file, five minutes by default, without a byte from the backend, and longer for a whole stream. On GKE that is `timeoutSec` of a `GCPBackendPolicy`, with Envoy Gateway `requestTimeout` of a `BackendTrafficPolicy`.
- Choose one owner for retries. Disable ingress and intermediate retries for tool calls, streaming requests and other operations with side effects. Istio policy checks workload identity. AIPlex owns caller decisions, admission, metering and model fallback.
- Autoscaling needs container CPU metrics from `metrics.k8s.io`. The HPA targets the API container at 70% of its CPU request, with 2–10 pods by default. It ignores injected proxy CPU. The disruption budget allows one voluntary eviction. Rolling updates use zero unavailable pods and one surge pod. Node and zone spread are preferences. Do not install the standalone HPA or PDB alongside the chart.
- The portable package disables the cluster deployer roles and automatic Kubernetes API token mount. It serves existing endpoints. Use the full chart to deploy managed instances into plane namespaces.

## Give AIPlex an identity for Anvil

Start with one existing Anvil service behind trusted HTTPS. Add this block only after configuring Anvil to verify the workload. Keep the Anvil endpoint private to authorised workloads.

```yaml
anvil:
  enabled: true
  origin: https://payments.example.com
  audience: anvil-payments
  # For a private address, add the exact approved Service IP.
  # privateCIDRs: ["10.88.4.7/32"]
```

The chart projects a 600-second service-account token and generates the operator connections file for identity `anvil`. The token is scoped to the dedicated audience. AIPlex rereads it on every upstream exchange and restricts its use to the configured tenant and exact HTTPS `/mcp` endpoint. Anvil verifies the signature, issuer, audience and authorised principal. AIPlex records the human or agent separately. This setup does not delegate the employee's credentials to Anvil.

For the payments example configure Anvil with the cluster's actual issuer and trusted public HTTPS JWKS endpoint. Verify that Anvil can fetch it. Private-only issuer discovery may require a different identity adapter. Use an explicit principal directory, including the issuer and service account subject.

```yaml
ANVIL_INBOUND_AUTH_MODE: oidc
ANVIL_INBOUND_ISSUER: https://issuer.example.com
ANVIL_INBOUND_JWKS_URI: https://issuer.example.com/keys
ANVIL_INBOUND_AUDIENCE: anvil-payments
ANVIL_INBOUND_RESOURCE: https://payments.example.com/mcp
ANVIL_PRINCIPALS: '{"https://issuer.example.com:system:serviceaccount:aiplex-system:aiplex-api":{"id":"aiplex-api","scopes":["payments.read"]}}'
```

Restrict traffic to the Anvil listener to the AIPlex workload using the upstream mesh or network policy. This chart governs ingress to AIPlex. It does not install policy on an existing Anvil deployment. In the [tested Anvil version](https://github.com/vamsiramakrishnan/anvil/tree/91770d95efe7c8d011ec452044a697f0be075b34), an unlisted subject with a valid token for the same audience could still initialise a session and list tools directly on Anvil. The principal directory blocked execution.

Check all three boundaries before granting access.

1. Confirm other workloads cannot reach the Anvil listener, including its discovery endpoint.
2. Confirm Anvil rejects tokens for a different audience. For a valid token from an unlisted principal, verify that a dry run fails. Check the MCP result for `isError` even when the HTTP status is 200.
3. Confirm the AIPlex workload can run a permitted dry run and that the employee sees only the selected tools at the access point.

Keep downstream credentials in Anvil. The convenience option owns the whole connections file. If you already mount one, keep that file and define the projected identity and dedicated volume yourself. The chart rejects conflicting mounts. No tool is published until an administrator [selects and connects operations](anvil-mcp.md).

[Reproduce the release checks](compatibility.md#reproduce-the-release-checks) for operator handover, a PostgreSQL upgrade and rollback, and a separate Istio cluster. Verify your own workload issuer, database recovery, network restrictions and production load before rollout.
