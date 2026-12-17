# Run AIPlex for high availability and high concurrency

This guide is the supported path for running AIPlex with more than one API replica, across zones, under sustained concurrent load. It covers the Helm chart, the optional Envoy Gateway policies, the standalone `aiplex-egress-extproc` bridge and the raw Istio manifests.

**Validation status.** Every setting here is rendered and checked by `tools/check-chart-overlays.py`, and the Envoy Gateway resources were validated against the Envoy Gateway v1.4.1 CRD schemas with unknown fields rejected. None of it has been load-tested on a live multi-zone cluster. No throughput figure in this guide is a measurement; treat the numbers as starting points to tune against your own traffic.

## The path

Layer the overlays in this order:

```bash
helm upgrade --install aiplex deploy/helm/aiplex \
  --values deploy/helm/aiplex/values.yaml \
  --values deploy/helm/aiplex/values-prod.yaml \
  --values deploy/helm/aiplex/values-ha.yaml \
  --values my-environment.yaml
```

`my-environment.yaml` must name a shared store, PostgreSQL or Firestore (see [storage and databases](storage-and-databases.md)):

```yaml
global:
  projectId: acme-prod            # required for Firestore
api:
  storage:
    backend: postgres             # or firestore
    databaseUrlSecret: {name: aiplex-database-url, key: url}
    pool:
      serverMaxConnections: 500   # the server's max_connections
```

Requirements: at least three zones, `metrics.k8s.io`, and Kubernetes 1.30+ (the native `preStop.sleep` handler). `matchLabelKeys` and `unhealthyPodEvictionPolicy` need 1.27+.

## What the chart refuses

The chart fails at render time instead of deploying something that breaks under load:

| Refused | Why |
| --- | --- |
| More than one API replica (fixed or autoscaled) whose store resolves to `memory` or `sqlite` | Each pod would keep its own quota, reservations and replay state. `auto` is resolved the way the server does: database secret → PostgreSQL, `sqlitePath` → SQLite, `global.projectId` → Firestore, otherwise memory. |
| `terminationGracePeriodSeconds` ≤ `drainTimeout` + `preStopSeconds` | The kubelet would kill in-flight metered calls before the drain finishes. |
| `maxReplicas × pool.maxOpenConns` above 80% of `pool.serverMaxConnections` | Scale-out would exhaust database connections. The check applies only when you set `serverMaxConnections`. |
| `gateway.envoyGatewayPolicies` with OPA but no `opa.jwt.issuer` and `opa.jwt.jwks` | The policy would deny every request. |
| A malformed `goMemLimit`, `zoneSpread` or `unhealthyPodEvictionPolicy` | |

## API replicas

| Setting (`values-ha.yaml`) | Effect |
| --- | --- |
| `autoscaling.minReplicas: 3` | One replica per zone. A zone loss leaves two thirds of capacity. |
| `autoscaling.behavior.scaleUp` | No stabilization window: double, or add 3 pods, every 30s, whichever is more. The Kubernetes default is slower for bursts. |
| `availability.zoneSpread: DoNotSchedule`, `minZones: 3` | Hard zone spread. The scheduler leaves a pod pending rather than stack a zone. Host spread stays soft. |
| `availability.matchLabelKeys: [pod-template-hash]` | Spreads each ReplicaSet on its own, so old pods do not skew a rollout. |
| `availability.unhealthyPodEvictionPolicy: AlwaysAllow` | A node drain can evict a crash-looping pod instead of blocking on the disruption budget. |
| `rollout.maxSurge: 25%`, `minReadySeconds: 10` | Surge-only rollouts (`maxUnavailable: 0`) that move faster than one pod at a time. A new pod must stay ready for 10s before the rollout continues. |
| `goMemLimit: 920MiB` with a 1Gi limit | A soft Go heap limit, about 90% of the container limit. Under memory pressure the garbage collector works harder instead of the kernel OOM-killing in-flight streams. |
| `drainTimeout: 55s`, `preStopSeconds: 10`, `terminationGracePeriodSeconds: 75` | Long model streams get time to finish during rollouts. |

Probes apply in every profile. A startup probe on `/healthz` allows up to 120s, which covers migrations and the first store ping. Liveness (`/healthz`) checks only the process. Readiness (`/readyz`) flips to 503 when draining starts. Override any of them under `api.probes`.

### Autoscale on concurrency, not only CPU

Model, MCP and agent streams hold a connection for seconds to minutes while using little CPU, so CPU lags behind real load. `api.autoscaling.extraMetrics` accepts any `autoscaling/v2` MetricSpec, for example a Pods metric served by prometheus-adapter or KEDA. **AIPlex does not yet export an in-flight request gauge**, so today the metric has to come from the mesh or gateway (for example Envoy's `upstream_rq_active` for the API cluster).

### Size the database pool

Each replica opens its own PostgreSQL pool (`api.storage.pool`, default 25 open and 10 idle, idle connections closed after 5m). Plan for `maxReplicas × maxOpenConns` plus every other client of the database. With `values-ha.yaml` that is `12 × 25 = 300`. Set `pool.serverMaxConnections` so the chart checks this for you, and lower `maxOpenConns` or put a pooler (PgBouncer, or the AlloyDB managed pooler) in front if it does not fit.

### Per-replica limits

The OTLP ingest limits and the in-process caller rate limits apply per replica. The effective limit is the configured value × the current replica count, and it changes as the autoscaler scales. Budgets and quota reservations are shared through the store and do not have this problem.

## OPA ext_authz

OPA is in the path of every gated request, and it fails closed. The chart:

- Supplies `data.aiplex.issuer`, `audience` and `jwks` from `opa.jwt` in a separate `opa-data` ConfigMap. Set `opa.jwt.jwks` to the issuer's JWKS document. The pods roll when it changes (`checksum/data`). Update it when the issuer rotates keys, because OPA does not fetch keys itself.
- Gates readiness on `/health?plugins` (the ext_authz gRPC plugin is serving), on a diagnostic port separate from the loopback-only policy API.
- With more than one replica, adds a disruption budget, zone and host spread, and surge-only rollouts. `values-ha.yaml` runs three replicas.

Before this change the policy passed its key set under a `jwks` constraint that `io.jwt.decode_verify` does not accept, so OPA denied every token. `policies/aiplex_authz_test.rego` now signs real tokens and runs the unstubbed rule.

## Envoy Gateway

With `gateway.envoyGatewayPolicies: true`, the chart renders:

- **`ClientTrafficPolicy aiplex-client-traffic`.**
  - Strips client-supplied identity headers (`x-jwt-sub`, `x-aiplex-tenant`, `x-aiplex-caller-kind`, `x-aiplex-auth-source`, `x-aiplex-principal`, `x-aiplex-groups`) before any filter runs. ext_authz sets them from a verified token, and the rate limit keys on `x-jwt-sub`. Without the strip, a caller could pick its own rate-limit bucket on routes without ext_authz.
  - Rejects escaped slashes and headers with underscores.
  - Bounds request receipt (`requestReceivedTimeout: 60s`).
  - Optional settings: a connection limit, HTTP/2 stream and window settings, and trusted `X-Forwarded-For` hops, under `gateway.envoy.client`.
- **`BackendTrafficPolicy global-rate-limit`.**
  - Rate-limit rules come from `gateway.envoy.rateLimitRules`.
  - The route timeout is 1h. Envoy's 15s default would cut model streams, and the GKE path already allows 1h.
  - Load balancing is least-request.
  - Retries happen **only** on `connect-failure` and `refused-stream`, which never reach a backend. Model and tool calls are metered POSTs, so replaying a 5xx could call a provider twice.
  - Passive outlier detection is on, and `gateway.envoy.backend.circuitBreaker` is optional.

## The ext_proc bridge behind Envoy

`aiplex-egress-extproc` serves long-lived gRPC streams to Envoy. Run more than one replica behind a headless Service (`STRICT_DNS` in Envoy) and set:

| Flag | Recommended | Why |
| --- | --- | --- |
| `--keepalive-min-time` | ≤ Envoy's `connection_keepalive.interval` (default `10s`) | gRPC's own 5-minute minimum answers Envoy's keepalive pings with `GOAWAY too_many_pings`, which drops every stream on the connection. |
| `--max-connection-age` / `--max-connection-age-grace` | `5m` / longer than your longest stream (e.g. `1h`) | Envoy holds HTTP/2 connections indefinitely, so new replicas receive no streams after a scale-out until connections recycle. |
| `--max-concurrent-streams` | Size from memory: each stream may buffer up to `--max-request-body-bytes` | Bounds memory per connection. |

On the Envoy side, configure HTTP/2 `connection_keepalive` for the ext_proc cluster, and keep `failure_mode_allow: false`.

## Istio (raw manifests)

`deploy/k8s/mesh/traffic-management.yaml`:

- Has no route timeout (the previous 30s cut long streams).
- Retries only on `connect-failure,refused-stream`. The previous `gateway-error,unavailable` replayed metered POSTs.
- Raises the per-proxy connection cap from 100 to 4096. HTTP/1.1 uses one connection per in-flight stream.
- No longer recycles connections every ten requests.

## Not covered yet

- No in-flight request metric or process-wide load shedding in the API (requests queue rather than fail fast under overload).
- The generated EnvoyLite configuration (`pkg/envoylite`) sets `per_connection_buffer_limit_bytes` to the full body limit (8 MiB per connection) and has no overload manager. See the [quality audit](quality-audit-2026-12-16.md).
- No `values.schema.json`; validation is done by template `fail` calls.
