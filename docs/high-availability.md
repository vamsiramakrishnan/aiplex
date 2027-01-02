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
| A `drainTimeout` that is not whole seconds or minutes (`90s`, `2m`), or `AIPLEX_DRAIN_TIMEOUT` in `api.env` | The chart could not compare it with the grace period. |
| `maxReplicas × pool.maxOpenConns` above 80% of `pool.serverMaxConnections` | Scale-out would exhaust database connections. The check applies only when you set `serverMaxConnections`. |
| `gateway.envoyGatewayPolicies` with OPA but no `opa.jwt.issuer` and `opa.jwt.jwks` | The policy would deny every request. |
| A malformed `goMemLimit`, `zoneSpread` or `unhealthyPodEvictionPolicy` | |
| `api.concurrency` outside its range | See [load shedding](#load-shedding). |
| The variables of `api.concurrency`, `api.storage.pool` or `api.goMemLimit` in `api.env`, and a `PORT` other than 8080 | The chart checks these values. Any other entry of `api.env` replaces what the chart sets under that name. |
| OPA or `aiplex-authz` autoscaling with `minReplicas` below 2, `maxReplicas` below `minReplicas`, or no CPU request | Both fail closed, so one pod is an outage during a disruption. |
| An image `digest` that is not `sha256:` and 64 lowercase hex characters | |
| A `podAnnotations` value that is not a string | Kubernetes refuses it. Quote `"true"`, `"false"` and numbers. |
| An unknown key in a section the chart owns, or a value of the wrong type | `values.schema.json`. A typo such as `api.replcas` would otherwise be ignored silently. |

## API replicas

| Setting (`values-ha.yaml`) | Effect |
| --- | --- |
| `autoscaling.minReplicas: 3` | One replica per zone. A zone loss leaves two thirds of capacity. |
| `autoscaling.behavior.scaleUp` | No stabilization window: double, or add 3 pods, every 30s, whichever is more. The Kubernetes default is slower for bursts. |
| `env.AIPLEX_QUOTA_CLIENT_DISCONNECT_SETTLE_AFTER: 5m`, `env.AIPLEX_QUOTA_UNKNOWN_AUTO_EXPIRE_AFTER: 10m` | Cancelled calls, and calls without a usage report, give back their budget and their place at the latest after this time and are booked with an [estimate](quotaplex-integration.md#calls-without-a-final-usage-report). Without these settings a few failed calls can lock a caller out until someone reconciles them. |
| `availability.zoneSpread: DoNotSchedule`, `minZones: 3` | Hard zone spread. The scheduler leaves a pod pending rather than stack a zone. Host spread stays soft. |
| `availability.matchLabelKeys: [pod-template-hash]` | Spreads each ReplicaSet on its own, so old pods do not skew a rollout. |
| `availability.unhealthyPodEvictionPolicy: AlwaysAllow` | A node drain can evict a crash-looping pod instead of blocking on the disruption budget. |
| `rollout.maxSurge: 25%`, `minReadySeconds: 10` | Surge-only rollouts (`maxUnavailable: 0`) that move faster than one pod at a time. A new pod must stay ready for 10s before the rollout continues. |
| `goMemLimit: 3686MiB` with a 4Gi limit | A soft Go heap limit, about 90% of the container limit. Under memory pressure the garbage collector works harder instead of the kernel OOM-killing in-flight streams. See [memory and long prompts](#memory-and-long-prompts). |
| `drainTimeout: 55s`, `preStopSeconds: 10`, `terminationGracePeriodSeconds: 75` | Long model streams get time to finish during rollouts. The 10 seconds that remain are for [booking the calls that are cut off](production-qualification.md#graceful-shutdown-and-drain). |
| `podAnnotations`: `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` | The cluster autoscaler leaves nodes alone that run an API pod. See [node scale-down and eviction](#node-scale-down-and-eviction). |
| `rollout.policyHandover: 10m` | Pods with the previous [quota policy](quotaplex-integration.md#roll-out-a-changed-policy) keep serving until the rollout replaces them. |

Probes apply in every profile. A startup probe on `/healthz` allows up to 120s, which covers migrations, the first store ping and the five seconds for [the first calls](#first-calls-of-a-new-replica). Liveness (`/healthz`) checks only the process. Readiness (`/readyz`) flips to 503 when draining starts. Override any of them under `api.probes`.

### Node scale-down and eviction

A cluster autoscaler empties an underused node by evicting the pods on it, at any time of day. An evicted API pod stops like any other: it refuses new calls and lets open ones finish for `drainTimeout`. A stream that still runs then is cut: its caller gets an incomplete answer, and its quota reservation [stays held](budgets.md#reservation-settlement-and-the-overshoot-bound), because the provider had not reported the usage yet. Three settings work together:

| Setting | What it does | What it does not do |
| --- | --- | --- |
| `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` | Keeps the cluster autoscaler from removing a node that runs an API pod. | Stop a rollout, a replica scale-in, `kubectl drain`, a node upgrade or repair, a spot reclaim or a node failure. |
| Disruption budget (`maxUnavailable: 1`) | Lets one API pod at a time be evicted, whoever asks: the autoscaler, `kubectl drain` or a node upgrade. | Protect the calls on that pod, or apply to rollouts, replica scale-in and node failures. |
| `drainTimeout`, `preStopSeconds`, `terminationGracePeriodSeconds` | Give open calls time to finish whenever a pod is told to stop. | Save a call that needs longer, or help when a node dies without notice. |

The annotation has a cost: a node that runs an API pod is not removed however little it is used, so up to `autoscaling.maxReplicas` nodes stay. If that costs more than an occasional cut stream, set the value to `"true"` in your own values file.

Managed clusters add rules of their own. How long the annotation is honored, whether it needs a certain kind of node, and how much of `terminationGracePeriodSeconds` a scale-down or a spot reclaim really waits for differ by provider and by mode (GKE Autopilot, for example); check the provider's documentation. An autoscaler other than the cluster autoscaler reads its own annotation.

**Streams longer than the drain window.** Set `drainTimeout` above the longest stream you want to protect and `terminationGracePeriodSeconds` to at least `drainTimeout` + `preStopSeconds` + 10 seconds: after the drain the process still [books the calls it cut off](production-qualification.md#graceful-shutdown-and-drain). The gateway route allows streams of an hour; a drain window that long holds up node drains and upgrades, so choose the length you want to protect and expect longer streams to be cut. A process that had to cut calls logs `open_attempts` with their number and exits with an error.

The gateway's own proxy pods carry the same streams. The gateway controller creates them, not this chart, so set their annotation, disruption budget and drain time there.

CI renders these settings; no eviction has been run on a live cluster.

### Autoscale on concurrency, not only CPU

Model, MCP and agent streams hold a connection for seconds to minutes while using little CPU, so CPU lags behind real load. Each replica exports its in-flight request count as `aiplex_http_requests_in_flight` on `/metrics` (see [load shedding](#load-shedding)). `api.autoscaling.extraMetrics` accepts any `autoscaling/v2` MetricSpec, so the HPA can scale on it as a `Pods` metric:

```yaml
api:
  autoscaling:
    extraMetrics:
    - type: Pods
      pods:
        metric:
          name: aiplex_http_requests_in_flight
        target:
          type: AverageValue
          averageValue: "300"   # about 60% of api.concurrency.maxInFlight (512)
```

The HPA cannot read Prometheus by itself. The metric must reach the custom metrics API (`custom.metrics.k8s.io`) through an adapter: [prometheus-adapter](https://github.com/kubernetes-sigs/prometheus-adapter) over a Prometheus that scrapes `/metrics` (with the `AIPLEX_METRICS_TOKEN` bearer secret), KEDA, or on GKE the Custom Metrics Stackdriver Adapter with Managed Service for Prometheus. The adapter's naming rules decide the metric name the HPA sees; keep them in step with the example. `values-ha.yaml` carries the example commented out, because an HPA whose metric cannot be read stops scaling down. With several metrics the HPA takes the largest proposal, so CPU still applies. This path is rendered and schema-checked, not run against a live adapter.

Set the target below `api.concurrency.maxInFlight`, so the autoscaler adds replicas before a replica starts queueing or shedding.

### First calls of a new replica

Before a replica opens its port, it spends at most five seconds on what its first calls would wait for (`internal/connections/warm.go`):

- **Tokens.** It fetches the token of each identity in the connections file that needs no caller: `gcp-adc`, `gcp-sa-impersonation` and `azure-default`, and `gcp-wif-sts`, `azure-wif` and `aws-sts-web-identity` unless they exchange the caller's own token (`inbound_jwt`).
- **Network connections.** It opens one to each origin that an identity in the file may use and `network.allowed_origins` approves, also if the token for it comes with the caller. To do that it sends `HEAD /` without a credential, a query or a body, and any answer will do. This is not a model call, but the upstream's access log shows one such request for each replica that starts.

It fetches at most 32 tokens and opens at most 32 connections, in the order of the file and eight at a time. A private endpoint is treated like any other if `network.allow_private_cidrs` has its range.

The result never decides whether the replica starts or becomes ready. The log has one line `upstream warm-up finished` with the counts, and a warning for each identity or origin that failed. The first call that needs the token or the connection tries again.

Limits:

- An unused connection is closed after 90 seconds, or earlier by the upstream. This helps only a replica that gets calls soon after its start.
- It opens only one connection to each origin. Concurrent calls over HTTP/1.1 open the others when they need them.
- It does not prepare tokens that belong to a caller, the first read of a user's OAuth session, the credential in the [`auth` block of a tool connection](tool-connection-auth.md), `aws-default` credentials, or anything for a `projected-token` identity.
- Development mode prepares nothing.
- The time that this saves has not been measured.

### Memory and long prompts

A model call keeps its prompt in memory [until the provider has answered](#load-shedding), and needs several times its size for a moment while it is checked. Long prompts that arrive together add up.

Measured on one replica of `aiplex dev` (in-memory store, mock model, OpenAI chat), 16 concurrent prompts of 6 MB each (96 MB together) raised the peak memory of the API process by 267 to 341 MB in two runs, about three times the prompts. Before AIPlex checked valid JSON on its own bytes and stopped reading a prompt a second time just before dispatch, the same test raised it by 482 to 488 MB. This is one measurement on one machine, not a capacity: the multiple depends on the protocol, the profile and the garbage collector, so load-test your own traffic. `TestLongPromptIsNotCopiedOverAndOver` keeps the copies of a Gemini call from growing back. A pod that exceeds its memory limit is killed, and every call it serves ends with it. Before that the pod gets slow, because its CPUs have to check every prompt.

If your callers send long prompts together, give each pod more memory (`api.resources` together with `api.goMemLimit`), run more pods, or lower `api.concurrency.maxInFlight`.

### Size the database pool

Each replica opens its own PostgreSQL pool (`api.storage.pool`, default 25 open and 10 idle, idle connections closed after 5m). Plan for `maxReplicas × maxOpenConns` plus every other client of the database. With `values-ha.yaml` that is `12 × 25 = 300`. Set `pool.serverMaxConnections` so the chart checks this for you, and lower `maxOpenConns` or put a pooler (PgBouncer, or the AlloyDB managed pooler) in front if it does not fit.

### Per-caller rate limits

The API refuses a caller's requests beyond a fixed number per minute, so one caller's flood does not take a replica from the others (`internal/api/ratelimit.go`). Each class is counted separately:

| Class | Routes | Setting | Default |
| --- | --- | --- | --- |
| Gateway | `/ap/...`, `/api/v1/egress/evaluate`, `/otlp/...` | `AIPLEX_CALLER_RATE_LIMIT_RPM` | `200` (development mode: `1200`) |
| Control plane | Every other route, such as `/api/v1/...` and `/auth/...` | `AIPLEX_ADMIN_RATE_LIMIT_RPM` | `600`, or the gateway limit if that is higher |
| Discovery | `/.well-known/aiplex-auth`, where a client asks how to sign in | `AIPLEX_ADMIN_RATE_LIMIT_RPM` | As above, counted separately |
| Not limited | `/healthz`, `/readyz` and `/metrics`; `/internal/...` and `/auth/token-hook`, which have a shared secret, except for `/internal/envoy/authorize`, where a gateway asks about each request with its caller's token; `/api/v1/egress/settle`; `/auth/login`, `/join/...` and the OAuth and MCP client documents, which are public and read nothing from the store | | |

The chart has no values for these settings. Set them under `api.env`, for example `AIPLEX_CALLER_RATE_LIMIT_RPM: "1000"`.

- **Caller.** The verified identity. A service identity that calls for many users is one caller. A request without a verified identity counts for its client address, and an IPv6 address for its /64 network. Behind a load balancer that is the balancer's address, so everybody without a valid token is one caller there. Set [`TRUSTED_PROXY_HOPS`](authorization.md#rate-limits) to the number of proxies in front of the API to tell them apart.
- **Window.** It opens with the caller's first request and lasts one minute, so up to twice the limit can pass around the end of a window. A limit that must hold exactly belongs in QuotaPlex, for example [`qos.limits`](access-points.md#qos-and-quota) on an access point.
- **Refusal.** `429 RATE_LIMITED` with `Retry-After`, the seconds until the window ends (1 to 60). Model routes under `/ap/...` answer in the caller's protocol. The request that crosses the limit is logged as `caller reached its rate limit` with `principal_id`, `rate_limit_class` and `limit`. In `http.server.request.duration` these refusals have status 429 and no `http.route`, because they happen before routing. A refusal reads nothing from the database and leaves no event in the [audit log](authorization.md#audit-log).
- **Size.** Set each limit above what the busiest legitimate caller sends in a minute. An agentic session sends one request for each model step, and its tool calls, token counts and model lists through `/ap/...` count too. The defaults are not measured for any workload: raise them until the log line above names only callers you want to stop. With [`gateway.envoyGatewayPolicies`](#envoy-gateway) and `aiplex-authz`, Envoy counts the same requests against limits of its own.

`AIPLEX_RATE_LIMIT_BACKEND` says where requests are counted:

- **`memory`** (default). Each replica counts for itself. A caller can send up to the limit to every replica. A client that keeps one connection open may send everything to one of them, so do not divide the limit by the number of replicas.
- **`store`**. The replicas count verified callers together in the SQL store (table `aiplex_caller_windows`), so the limit holds for the whole deployment: size it for all replicas. Each allowed request adds one short write through the replica's connection pool; refused requests add none. Replicas use their own clocks, and only clocks more than a minute apart make them count separately. Requests without a verified identity are still counted by each replica and never written. The API does not start with `store` when its storage backend is not PostgreSQL or SQLite.

When the database cannot count, each replica applies the limit on its own, as with `memory`. The limit is never lifted, and no request is refused because of the failure. A request waits at most 250 ms for its count. After a failure the replica counts alone for 5 seconds, and then one request tries the database again. `aiplex_http_rate_limit_fallbacks_total` counts the requests that a replica counted alone, by `reason` (`timeout`, `store_error`). The log says `shared caller rate limit unavailable` with the reason and the error, at most once a minute. The alert `AIPlexSharedRateLimitUnavailable` is in `deploy/observability/prometheus-rules.yaml`.

[OTLP ingest](observability.md#harness-telemetry-received-over-otlp) has limits of its own, which stay per replica. Budgets and quota reservations are always shared through the store.

### Provider outages

When a provider keeps failing, each replica stops sending it calls for a while: the [circuit breaker](reliability-and-routing.md#circuit-breakers) of the backend opens after consecutive failures, five by default (`5xx`, broken connections and streams). A routed model moves on to its next backend. A model with one backend refuses with `503 NO_BACKEND_AVAILABLE` and the time until the next probe as `Retry-After`, before quota admission and before anything is sent ([models with one backend](reliability-and-routing.md#models-with-one-backend), `AIPLEX_UPSTREAM_BREAKER_FAILURES`). By default, breakers are per replica and in memory: with ten replicas up to fifty failed calls reach the provider before all of them refuse, and a restarted replica starts with closed breakers. `AIPLEX_BREAKER_BACKEND=store` shares open deadlines between replicas and across restarts, see [shared circuit breakers](reliability-and-routing.md#shared-circuit-breakers). `aiplex_routing_breakers` shows the open breakers of each replica.

## Load shedding

Each API process runs a limited number of requests at once, in three separate lanes (`internal/apiserver/loadshed.go`). A request takes one slot of its lane until its handler returns. When every slot is taken it waits in the lane's FIFO queue for at most `AIPLEX_QUEUE_TIMEOUT`.

| Lane | Routes | Slots, queue |
| --- | --- | --- |
| `gateway` | Callers' model, tool, agent and telemetry traffic: `/ap/...`, the invocation routes under `/api/v1`, `/api/v1/egress/...`, `/otlp/...` and `/internal/...`. Also `GET /events/stream`, because every open Console tab holds its stream. | `AIPLEX_MAX_IN_FLIGHT`, `AIPLEX_MAX_QUEUED` |
| `admin` | Routes that need the operator or admin role, a budget adjuster's grant or a shared secret. | `AIPLEX_ADMIN_MAX_IN_FLIGHT`, `AIPLEX_ADMIN_MAX_QUEUED` |
| `self_service` | Every other route: what any signed-in caller, or anyone, may use. Examples are `/api/v1/me/...`, decisions on top-up requests, `whoami` and login. | The same two settings, for slots of its own |

The lane follows the route's [policy class](authorization.md#policy-classes), so a new route gets its lane with its policy entry, and the [route table](authorization.md#the-machine-readable-table) lists the lane of every route. Neither gateway traffic nor ordinary callers can take the slots that operators and connectors need. The reverse also holds: a route that ordinary callers may use never runs in the admin lane, even when an operator calls it.

**One caller's share.** In the gateway and self-service lanes one caller may hold at most three slots for every slot that is still free. Alone it can hold 384 of 512 gateway slots or 48 of 64 self-service slots, and fewer as other callers fill the lane. Requests over the share get `429 RATE_LIMITED` with `Retry-After: 1` and the reason `caller_share`. The caller is the same as for the [rate limit](#per-caller-rate-limits). `POST /api/v1/egress/settle` counts in a share of its own, so the calls that a caller has running do not keep the ended ones from being booked. If one service identity needs more than 384 concurrent requests on a replica, raise `AIPLEX_MAX_IN_FLIGHT` to four thirds of that number. The admin lane has no share: a connector's burst waits in the queue. The share counts requests, whatever their cost. Memory, CPU and the database connections of a replica are not divided between lanes, so many expensive reports of one caller can slow down the requests of others.

**Long prompts.** A model call needs several times the size of its request body while it is checked. So a replica with free slots can still run out of memory, and then all its calls end. The gateway lane therefore also limits the sum of the request bodies that are open, with `AIPLEX_MAX_IN_FLIGHT_BODY_BYTES`. The default is an eighth of the Go memory limit: 115 MiB with `GOMEMLIMIT=920MiB`. A process without a memory limit has no limit on bodies either, unless you set one. A request whose body does not fit is refused with the reason `body_limit` and does not wait in the queue. One caller may hold three bytes for every byte that is still free, so alone three quarters of the limit. Above that it gets `429 RATE_LIMITED` with the reason `caller_body_share`.

A body counts with its `Content-Length` once its caller is verified, before anything of it is read. One of unknown length counts as `AIPLEX_MAX_MODEL_BODY_BYTES` until it has arrived, and then as what it was. It counts until the request ends, or until the handler closes it because nothing needs its content any more. No body counts for more than one caller may hold alone, so a request larger than the limit still runs when little else does. The bodies of requests for the other lanes and of `POST /api/v1/egress/settle` do not count, also when all requests share one lane.

**Slow clients.** A client that stops sending its request body loses its slot after `AIPLEX_READ_HEADER_TIMEOUT` (see [request bodies](authorization.md#request-bodies)). A client that stops reading a long response keeps its slot, within its share.

A request that finds its lane's queue full, whose wait times out or whose body does not fit gets:

- HTTP `503` with `Retry-After` set to the queue timeout rounded up to whole seconds (`2` by default),
- `X-Aiplex-Error-Code: SERVER_OVERLOADED`,
- on `/ap/...` model gateway routes, a **protocol-native 503 error payload** matching the caller's protocol (Google/BAIC/Vertex `UNAVAILABLE` with `google.rpc.ErrorInfo` metadata `retryable=true`, OpenAI `server_error`, Anthropic `overloaded_error`, Bedrock `ServiceUnavailableException`),
- on control-plane routes, the API's JSON error body: `{"code":"SERVER_OVERLOADED","message":"server is overloaded; retry the request","details":{"retryable":true,"reason":"queue_full"},"request_id":"...","trace_id":"..."}` (`reason` is `queue_full`, `queue_timeout` or `body_limit`).

A queued request whose caller disconnects leaves the queue at once; it is not counted as shed. Many clients read nothing before they have sent their whole body. A refusal with the reason `body_limit` or `caller_body_share` therefore comes when the body has arrived. The body is dropped, and the request keeps its slot meanwhile. A client that sends `Expect: 100-continue` is refused before it sends the body.

| Setting | Chart value | Default | Accepted |
| --- | --- | --- | --- |
| `AIPLEX_MAX_IN_FLIGHT` | `api.concurrency.maxInFlight` | `512` | 1 to 1048576 |
| `AIPLEX_MAX_QUEUED` | `api.concurrency.maxQueued` | `256` | 1 to 1048576 |
| `AIPLEX_MAX_IN_FLIGHT_BODY_BYTES` | none: set it in `api.env` | `0`: an eighth of `GOMEMLIMIT` | 0 to 1099511627776 |
| `AIPLEX_ADMIN_MAX_IN_FLIGHT` | `api.concurrency.adminMaxInFlight` | `64` | 0 to 1048576 |
| `AIPLEX_ADMIN_MAX_QUEUED` | `api.concurrency.adminMaxQueued` | `64` | 1 to 1048576 |
| `AIPLEX_QUEUE_TIMEOUT` | `api.concurrency.queueTimeout` | `2s` | more than 0, at most `60s` |

The API refuses to start with a value outside these ranges, and the chart refuses to render one. `AIPLEX_ADMIN_MAX_IN_FLIGHT=0` puts every request in the gateway lane, so nothing is reserved for operators. The defaults are not measured capacities. They bound goroutines, open upstream connections and buffered request bodies per replica. A model call needs several times its request body for a moment while it is checked. It holds the body while it waits for the provider, and a second copy for the next attempt when its model has several backends. Once the provider has begun to answer, it holds nothing of it, however long the answer is streamed. The upload of a [batch file](model-batches.md#models-of-a-batch) goes through a temporary file. Its check reads one line at a time and needs as much for that line as for a model call of the same size. While the upload waits for the provider, it holds next to nothing. 512 waiting calls with bodies of 1 MiB hold 512 MiB, and so do 64 calls at the body limit (8 MiB for model requests by default). Size `maxInFlight` from the pod's memory limit and your traffic, then load-test.

What the limit covers:

- **Exempt.** `/healthz`, `/readyz` and `/metrics` never queue and are never counted. A replica that sheds stays ready, so the load balancer does not move its load onto the others, and Prometheus can still scrape the metrics that show the shedding.
- **Counted.** Every other request, from the moment it passes CORS until its handler returns, including the whole life of long-lived streams (SSE, WebSocket sessions and streamed model responses). CORS preflights are answered before the limiter and are not counted. A path that matches no route takes a gateway slot until it is answered `404` or `405`.
- **One gateway limit, not a separate stream pool.** A streamed model call is a `POST` whose `stream` flag is in the body, so the middleware cannot tell it from a short call without reading the body first, and a header-based split would let a caller choose its pool. A stream also holds what the limit protects: a goroutine, an upstream connection and its buffers. So streams share the gateway lane, and `maxInFlight` must cover your peak concurrent streams plus short calls. Watch `aiplex_http_requests_in_flight` against the limit.
- **Order.** The limiter runs after request IDs, tracing, logging and CORS, and before authentication and the per-caller rate limit. Refusing is cheap, but every request, also one that ends in `401` or `403`, takes a slot of its route's lane while its caller is being verified. Then come the share, the limit on request bodies and the per-caller rate limit, before anything is read from the database for the request. Only the token of a [federated user](user-identity-federation.md) or [agent](agent-identity-federation.md) costs a read earlier, because the store holds the providers that the API trusts.
- **Draining.** Shedding is separate from the drain after `SIGTERM`: `/readyz` reports draining, never shedding. A drain waits for request bodies that are still arriving. One that has stalled ends within `AIPLEX_READ_HEADER_TIMEOUT` (10 s), so keep the drain timeout above that. Live-update streams (`/events/stream`) end within five seconds and the Console reconnects.

Metrics (each replica's own view; see [observability](observability.md#metrics)):

| Prometheus name | Type | Labels |
| --- | --- | --- |
| `aiplex_http_requests_in_flight` | gauge | none |
| `aiplex_http_lane_requests_in_flight` | gauge | `lane`: `gateway`, `admin`, `self_service` |
| `aiplex_http_requests_queued` | gauge | none |
| `aiplex_http_requests_shed_total` | counter | `lane`; `reason`: `queue_full`, `queue_timeout`, `caller_share`, `body_limit`, `caller_body_share` |
| `aiplex_http_queue_wait_duration_seconds` | histogram | `outcome`: `admitted`, `timeout`, `canceled` |

Refusals are also logged, with at most one warning per lane and reason every ten seconds: `load shedding: requests refused`, with `lane`, `reason`, `refused_since_last_line`, `in_flight`, `max_in_flight` and `queued`. `busiest_caller` and `busiest_caller_in_flight` name the caller that holds the most slots of the lane, by principal ID (or `addr:` and the peer address for anonymous requests). In the gateway lane `body_bytes`, `max_body_bytes`, `largest_caller` and `largest_caller_body_bytes` say the same for the request bodies. Nothing of a body is logged.

Alert on a sustained rate of `aiplex_http_requests_shed_total`, and autoscale before it (above). With `reason="caller_share"` compare `busiest_caller_in_flight` with `in_flight` in the log. If one caller holds most of the slots, that caller is the cause. If it holds a small part, many callers together fill the lane, and the total load is the cause. The same holds for `caller_body_share` with `largest_caller_body_bytes` and `body_bytes`. With `reason="body_limit"` the prompts that arrive together are too large for the replica: give it more memory, with a higher `GOMEMLIMIT`, or add replicas. The limit is in process memory, so the cluster-wide limit is `maxInFlight` × the replica count.

## OPA ext_authz

OPA is in the path of every gated request, and it fails closed. The chart:

- Supplies `data.aiplex.issuer`, `audience` and `jwks` from `opa.jwt` in a separate `opa-data` ConfigMap. Set `opa.jwt.jwks` to the issuer's JWKS document. The pods roll when it changes (`checksum/data`). Update it when the issuer rotates keys, because OPA does not fetch keys itself.
- Gates readiness on `/health?plugins` (the ext_authz gRPC plugin is serving), on a diagnostic port separate from the loopback-only policy API.
- With more than one replica, or with `opa.autoscaling.enabled`, adds a disruption budget, zone and host spread, and surge-only rollouts.
- Optionally autoscales on the OPA container's CPU (`opa.autoscaling`: `minReplicas`, `maxReplicas`, `targetCPUUtilizationPercentage`, `behavior`; off by default). Scale-down defaults to one pod every 2 minutes after a 5-minute window, like the API. `values-ha.yaml` turns it on with 3 to 9 replicas at 60% CPU.

The optional Rust `aiplex-authz` gets the same treatment (`authz.autoscaling`, a disruption budget, spread and surge-only rollouts with more than one replica). It had no disruption budget before. `values-ha.yaml` turns its autoscaling on as well; it applies only with `authz.enabled`.

## OpenTelemetry collector

`otel.replicas` sets the in-chart collector's replica count. With more than one, the chart adds a disruption budget, zone and host spread, and surge-only rollouts. `values-ha.yaml` runs two.

Several replicas are safe with the shipped configuration: the traces, metrics and logs pipelines are stateless (`memory_limiter`, `batch`, `resource`, then the Google Cloud exporter; no tail sampling, span-to-metric or delta conversion), so any replica can take any export. Two conditions keep metrics correct:

- Each API pod exports `service.instance.id` set to its pod name (`OTEL_RESOURCE_ATTRIBUTES`, unless you set that variable in `api.env`). Without it every API replica would write the same Cloud Monitoring time series, whatever the collector count.
- A pod pushes each metric series once per export interval (60s by default), longer than the collector's batch timeout (10s), so its points reach Cloud Monitoring in order whichever replica forwards them. If you shorten `OTEL_METRIC_EXPORT_INTERVAL` below the batch timeout, run one collector or add a load balancer that keeps each API pod on one collector.

This has not been run against live Cloud Monitoring with several collectors.

## Images by digest

Each image value (`api.image`, `console.image`, `authz.image`, `opa.image`, `otel.image`) takes `repository`, `tag` and `digest`. One helper (`aiplex.imageRef` in `_helpers.tpl`) renders `repository@digest` when `digest` is set and ignores the tag, otherwise `repository:tag`. The OPA and collector images ship pinned by digest (`opa.image` and `otel.image` are now maps, not strings). Set the AIPlex images' digests from the release you deploy.

Before this change the policy passed its key set under a `jwks` constraint that `io.jwt.decode_verify` does not accept, so OPA denied every token. `policies/aiplex_authz_test.rego` now signs real tokens and runs the unstubbed rule.

## Envoy Gateway

With `gateway.envoyGatewayPolicies: true`, the chart renders:

- **`ClientTrafficPolicy aiplex-client-traffic`.**
  - Strips client-supplied identity headers (`x-jwt-sub`, `x-aiplex-tenant`, `x-aiplex-caller-kind`, `x-aiplex-auth-source`, `x-aiplex-principal`, `x-aiplex-groups`) before any filter runs. `aiplex-authz` sets `x-jwt-sub` and `x-aiplex-auth-source` from a verified token, and the rate limit keys on `x-jwt-sub`. Without the strip, a caller could pick its own rate-limit bucket on routes without ext_authz.
  - Rejects escaped slashes and headers with underscores.
  - Bounds request receipt (`requestReceivedTimeout: 60s`).
  - Optional settings: a connection limit, HTTP/2 stream and window settings, and trusted `X-Forwarded-For` hops, under `gateway.envoy.client`.
- **`BackendTrafficPolicy global-rate-limit`.**
  - Rate-limit rules come from `gateway.envoy.rateLimitRules`: by default 200 requests a minute and 5,000 an hour for each `x-jwt-sub`. Only `aiplex-authz` sets that header. With OPA, the default, these rules count nothing. With `aiplex-authz` they apply on top of the API's own [limits](#per-caller-rate-limits), so raise both. AIPlex neither logs nor counts a request that Envoy refuses.
  - The route timeout is 1h. Envoy's 15s default would cut model streams, and the GKE path already allows 1h. Any proxy in front of the API must allow at least the `response_header_timeout` of the connections file without a byte, five minutes by default ([time limits](connected-plexes.md#time-limits-for-upstream-calls)).
  - Load balancing is least-request.
  - Retries happen **only** on `connect-failure` and `refused-stream`, which never reach a backend. Model and tool calls are metered POSTs, so replaying a 5xx could call a provider twice.
  - Passive outlier detection is on. After five answers in a row with 502, 503 or 504, Envoy leaves a replica out for 30 seconds, longer if it happens again, and never more than half of the replicas. It counts every such answer, so a provider that is down or a replica that sheds load can cause this too.
  - `gateway.envoy.backend.circuitBreaker` is optional.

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

## In-cluster upstreams

A model server, tool server or agent in the cluster usually has a ClusterIP Service in front of it. The Service chooses a pod for each network connection, not for each call. With HTTP/2, AIPlex opens one connection for each origin and replica. Concurrent calls share it until they reach the number of streams that the upstream allows on one connection, and only then does AIPlex open another. So a few API replicas can keep a few pods of the upstream busy while the others have nothing to do.

What helps, in this order:

1. **Balance every request.** Put a layer-7 proxy in front of the upstream, for example the gateway of a service mesh. It has to end the TLS connection, because AIPlex calls upstreams only over `https`. A sidecar that passes the encrypted connection on still balances connections.
2. **Offer only HTTP/1.1 on the upstream.** Every call then has a connection of its own while it runs, and the Service spreads them.
3. **Lower the stream limit of the upstream** (`SETTINGS_MAX_CONCURRENT_STREAMS`) to the number of calls that one pod should serve at the same time, and limit the age of its connections, so that new pods get some.

A headless Service alone does not help, because AIPlex connects to the first address that answers. AIPlex has no setting for this: Go's HTTP client has none that spreads HTTP/2 calls. The connections file must approve the address range of the Service (`network.allow_private_cidrs`).

`TestHTTP2StreamsFollowServerLimit` checks the number of connections against a local server. Twenty concurrent streamed calls use one connection, four when the server allows five streams on each, and twenty when it offers only HTTP/1.1. How calls spread over pods has not been measured in a cluster.

## Not covered yet

- Circuit breakers are per replica by default. With `AIPLEX_BREAKER_BACKEND=store` a replica that opens a breaker writes its deadline to PostgreSQL or SQLite, and the others refuse until then. Failure counts and probes stay per replica, and the sharing has not been measured in a cluster. See [shared circuit breakers](reliability-and-routing.md#shared-circuit-breakers).
- Load shedding is a fixed per-replica limit, not adaptive concurrency: it does not lower the limit when latency rises. The limits and the in-flight autoscaling example have not been load-tested.
- `values.schema.json` checks types and unknown keys. Range checks that already had a precise template message (replica counts, pool sizes, booleans the templates check with their own message) stay in the templates.
- The Console has no disruption budget or autoscaling.
