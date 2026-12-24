# Mount identity and connection configuration

The API requires pinned identity configuration before startup. `aiplex platform apply`
checks Helm values before changing infrastructure. Configure either the
`JWT_ISSUER`, `JWT_AUDIENCE`, and HTTPS `JWT_JWKS_URL` environment variables, or
`AIPLEX_IDENTITY_PROVIDERS_FILE` pointing to a mounted provider configuration.

Operator configuration files are mounted from existing Kubernetes ConfigMaps or
Secrets. The chart accepts `api.extraVolumes` and `api.extraVolumeMounts`, limits
sources to ConfigMaps and Secrets, and makes every mount read-only. Credentials
belong in their managed credential source; do not place token values in Helm values.

Example `operator-values.yaml`:

```yaml
api:
  env:
    AIPLEX_IDENTITY_PROVIDERS_FILE: /etc/aiplex/identity/providers.json
    AIPLEX_CONNECTIONS_FILE: /etc/aiplex/connections/providers.json
    AIPLEX_TENANT_ID: example-tenant
  extraVolumes:
    - name: identity-config
      configMap:
        name: aiplex-identity-providers
    - name: connection-config
      secret:
        secretName: aiplex-connection-providers
  extraVolumeMounts:
    - name: identity-config
      mountPath: /etc/aiplex/identity
      readOnly: true
    - name: connection-config
      mountPath: /etc/aiplex/connections
      readOnly: true
```

Provision the ConfigMap and Secret in the API namespace (`aiplex-system` by
default), each with a `providers.json` key containing its documented configuration
format. Values contain resource names and mounted paths, never file contents.
The caller identity used by the CLI is separate from these server identity and
provider configurations.

```bash
aiplex platform apply --values operator-values.yaml
```

The preflight checks static source/mount/path consistency. It does not check that
Kubernetes resources exist, retrieve their contents, exchange credentials, or
establish upstream readiness. Those conditions are checked by Kubernetes and the
configured providers during deployment and use.

A single file can instead be mounted with `subPath`; then `mountPath` must equal
the corresponding environment-variable file path. Directory mounts receive
Kubernetes configuration updates; a `subPath` mount requires a pod restart to
receive updated Secret/ConfigMap content. Restart the API after changing identity
or provider configuration, since these are loaded at startup.

## Time limits for model, tool and agent calls

These limits belong to the connections file, not to the Helm values. The chart
mounts the file and does not read it. This `providers.json` waits up to ten
minutes for an upstream to start its answer:

```json
{
  "network": {
    "allowed_origins": ["https://aiplatform.googleapis.com"],
    "response_header_timeout": "10m"
  },
  "identities": [{
    "id": "models-adc",
    "tenant_id": "example-tenant",
    "type": "gcp-adc",
    "allowed_origins": ["https://aiplatform.googleapis.com"]
  }]
}
```

Without the key the limit is five minutes. Every proxy in front of the API must
wait at least that long without a byte; the chart's GKE and Envoy objects set an
hour. [Time limits for upstream calls](connected-plexes.md#time-limits-for-upstream-calls)
lists the other keys, their defaults and when to change them.

With `anvil.enabled: true` the chart writes the connections file and the defaults
apply. To set limits, disable the add-on and mount your own file.

## Required routing and IAP

For lifecycle enforcement, see [tenant authority and suspension](tenant-authority.md).
`api.requireRegisteredTenant: true` requires an active directory entry for the
deployment home as well as other tenants. Registered suspensions are always
enforced; enable strict registration after registering the home tenant.

See [enforced egress](enforced-egress.md) before enabling mandatory access-point
admission or IAP. These settings enforce the API boundary; they do not configure
a workstation proxy, install managed settings, or preserve native Google seat
billing. Stock Antigravity gateway keys need a separately compatible IAP
credential flow; the loopback token proxy does not supply one.

```yaml
api:
  requireAccessPoint: true
  iap:
    enabled: true
    required: true
    audience: /projects/123456789/global/backendServices/987654321
    accessLevels:
      - accessPolicies/123456789/accessLevels/managed_device
```

This example is for clients already able to authenticate through IAP. Restrict
direct backend ingress and keep operator/internal callback access separately
protected. Enabling the settings does not deploy an IAP load balancer.

## Server environment variables

These variables are read by the API at startup from `api.env`. The names are exact. The API
reads `HOST` and `PORT`, not `AIPLEX_HOST` or `AIPLEX_PORT`.

| Variable | Default | Meaning |
| --- | --- | --- |
| `HOST` | `0.0.0.0` | Address the API listens on. With `AIPLEX_DEV_MODE=true` and `HOST` unset, the default is `127.0.0.1`. Development mode accepts only a loopback `HOST` (`127.0.0.1`, `::1` or `localhost`). Any other value stops startup. |
| `PORT` | `8080` | Port the API listens on. |
| `CONSOLE_ORIGINS` | empty | Comma-separated list of full browser origins (scheme, host and optional port) allowed to read API responses cross-origin. When empty and development mode is off, cross-origin browser access is disabled. When empty and development mode is on, only loopback HTTP origins (`http://localhost:*`, `http://127.0.0.1:*`, `http://[::1]:*`) are allowed (no wildcard `*` default). Set it explicitly in production. |
| `AIPLEX_TENANT_ID` | empty | The tenant this deployment serves. It is the single-tenant binding for deployment-wide state and for live federation. Live federation requires it unless development mode is on. With development mode on and this empty, the tenant is `development`. |
| `AIPLEX_DEV_MODE` | `false` | Local development mode. See the warning below. |
| `AIPLEX_REQUIRE_ACCESS_POINT` | `false` | Require genuine access-point admission for managed model/tool/agent execution, including direct native routes. Helm: `api.requireAccessPoint`. Routes without an AP façade become unavailable. |
| `AIPLEX_IAP_ENABLED` | `false` | Enable the explicitly configured IAP identity source. Helm: `api.iap.enabled`. |
| `AIPLEX_IAP_REQUIRED` | `false` | Require one verified IAP assertion; ordinary bearer-only access is refused. Requires IAP enabled, an exact audience, and production authentication mode. Helm: `api.iap.required`. |
| `AIPLEX_IAP_AUDIENCE` | empty | Exact signed-header audience for the protected backend. Helm: `api.iap.audience`. |
| `AIPLEX_IAP_ACCESS_LEVELS` | empty | Comma-separated required access levels in the verified IAP assertion. Helm: `api.iap.accessLevels`. |
| `TRUSTED_PROXY_HOPS` | `0` | How many reverse proxies sit in front of the API and append to `X-Forwarded-For`. `0` ignores `X-Forwarded-For`, `Forwarded` and `X-Real-IP` and uses the connection's peer address. `N` (1 to 16) takes the client address `N` entries from the right of `X-Forwarded-For`; the entries further left are written by the client and are ignored. If there is no address at that position, the peer address counts. Set it to exactly the number of trusted proxies in the path, and only then. The [rate limits](authorization.md#rate-limits) count requests without a verified identity by this address, so behind a load balancer everybody who is not signed in shares one limit until it is set. |

Development mode (`AIPLEX_DEV_MODE=true`) is for one developer on one machine. It changes these
behaviours:

- The API binds to loopback only. A non-loopback `HOST` stops startup.
- Requests without a verified identity are admitted to the routes that otherwise require one,
  including the route policy. Handlers still apply their own checks where they need a verified
  identity or tenant.
- An anonymous request that carries `X-Forwarded-For`, `Forwarded` or `X-Real-IP` is refused with
  `403 PROXIED_DEVELOPMENT_REQUEST`, because it came through a proxy. See [authorization](authorization.md).
- An anonymous request with a non-loopback `Host` header is refused with `403 DEV_HOST_REFUSED`, and an
  anonymous browser request from a disallowed `Origin` is refused with `403 DEV_ORIGIN_REFUSED`. Loopback
  HTTP origins (`http://localhost:*`, `http://127.0.0.1:*`, `http://[::1]:*`) and explicitly configured
  `CONSOLE_ORIGINS` are allowed (no wildcard `*` default).
- The per-caller rate limit is 1200 requests per minute, not 200.
- Connection configuration may allow loopback upstreams (`network.allow_loopback`).
- Instance deployment uses a no-op Kubernetes client, even when the shell inherits
  Kubernetes service environment variables. It records simulated instances without
  applying workload manifests or discovering capabilities.

Startup logs record the `CONSOLE_ORIGINS` choice. Do not set `AIPLEX_DEV_MODE` in a Helm values
file for a shared or networked deployment.

## Kubernetes deployment credentials

With development mode off, instance deployment always uses the live Kubernetes
client. Inside a cluster it uses the pod's service account. Outside a cluster it
uses the current context from `KUBECONFIG` (the first file if a list is provided),
or `~/.kube/config` when that variable is unset. Kubeconfigs must use a token, a
token file or a client certificate with verified TLS; executable credential
plugins and legacy auth-provider helpers are not supported by the API client.

The client resolves its connection when Kubernetes work is requested. An API used
only for models or existing connections can still start without Kubernetes
credentials. A request to deploy an instance without usable credentials returns
`500 DEPLOY_ERROR` and records a failed instance and deployment history. The
absence of `KUBERNETES_SERVICE_HOST` does not enable simulated deployments.

## Tape operator actions

Set `TAPE_URL` to enable run actions against a Tape server. The API creates the
client at startup and connects on demand. Without `TAPE_URL`, run reads remain
available; redrive, reconcile, cancel, signal, compensate and compact return
`503 TAPE_UNAVAILABLE`. These attempts record failed operator audit entries and do
not mark a run compacted or report an accepted runtime mutation.

Development mode (`AIPLEX_DEV_MODE=true`) behaves the same way: there is no
simulated success for operator actions. `GET /api/v1/runs/_health` reports
`operator_actions_available: false`, and the Console disables the actions and shows
the reason. Setting `TAPE_URL` selects the live client in either mode.

## Run retention reactor

The run retention reactor compacts settled runs older than each instance's
`runtime.retention.compact_after_days` through Tape. It needs `TAPE_URL` and
`AIPLEX_RETENTION_ENABLED=1` (exactly `1`; any other value leaves it off). It ticks every
`TAPE_RETENTION_INTERVAL`, a Go duration such as `15m` (the default; an invalid or non-positive value
also gives `15m`). When `TAPE_URL` is unset the reactor is not started and the API logs a warning.

## Federation environment variables

These variables are read by the API at startup. Set them under `api.env` with the other
environment variables. Each federation switch accepts `enabled`, `disabled` or `multi-tenant`
(live authentication without `AIPLEX_TENANT_ID`). An unset value means disabled. Any other
value stops startup. The audience and cache TTL variables
have the defaults shown.

| Variable | Default | Meaning |
| --- | --- | --- |
| `AIPLEX_AGENT_FEDERATION` | off | `enabled` turns on live authentication with agent identity bindings. Requires `AIPLEX_TENANT_ID` unless development mode is on. See [agent identity federation](agent-identity-federation.md). |
| `AIPLEX_USER_FEDERATION` | off | `enabled` turns on live authentication with user identity providers. Requires `AIPLEX_TENANT_ID` unless development mode is on. See [user identity federation](user-identity-federation.md). |
| `AIPLEX_AGENT_FEDERATION_AUDIENCE` | `AIPLEX_PUBLIC_URL` | Default `audience` that agent identity presets suggest for new bindings. Stored bindings keep their own audience. See [agent identity federation](agent-identity-federation.md). |
| `AIPLEX_USER_DIRECTORY_CACHE_TTL` | `1m` | Lifetime of a resolved directory group view. At most `5m`. |
