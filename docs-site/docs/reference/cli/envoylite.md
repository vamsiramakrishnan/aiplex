---
title: aiplex envoylite
sidebar_label: envoylite
description: "Render standalone EnvoyLite or Envoy Gateway edge bundles"
---

This page is generated from the output of `aiplex --help` for the CLI built from `cmd/aiplex-cli`. Regenerate it with `npm run gen:cli` in `docs-site/`.

```text
Generate fail-closed Envoy v3 bootstrap configs, Docker Compose sidecar
stacks, or Envoy Gateway manifests tuned for AI SSE/WebSocket streaming,
Google Cloud IAP JWT verification, and OpenTelemetry tracing.

Usage:
  aiplex envoylite [flags]
  aiplex envoylite [command]

Examples:
  aiplex envoylite render --mode standalone --upstream http://aiplex-api:8081

Available Commands:
  render      Render EnvoyLite configuration artifacts

Flags:
  -h, --help[=true|false]   help for envoylite

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Use "aiplex envoylite [command] --help" for more information about a command.

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

### `aiplex envoylite render`

```text
Render EnvoyLite configuration artifacts.

Flags you leave out come from the CLI's own configuration: --upstream from the
API the CLI targets (--url, AIPLEX_URL or the current context; not in
docker-compose mode, which runs its own API container), and --access-point from
the current context (aiplex config set-context --access-point) or a running
aiplex dev. --egress renders the egress bridge with the bridge on loopback next
to Envoy and callers' tokens in the x-aiplex-caller-token header. Explicit flags
always win. There is no tenant setting: the API takes the tenant from each
caller's verified token.

Usage:
  aiplex envoylite render [flags]

Examples:
  aiplex envoylite render --egress --out-dir ./egress
  aiplex envoylite render --mode standalone --upstream http://aiplex-api:8081 --out-dir ./envoy
  aiplex envoylite render --mode docker-compose --upstream http://aiplex-api:8081 --iap --iap-audience /projects/123/global/backendServices/456
  aiplex envoylite render --mode standalone --egress-proxy-ext-proc-upstream https://egress-extproc.internal:9443 --out-dir ./envoy-egress

Flags:
      --access-point string                            Access point ID (default: the current context's saved access point, or a running aiplex dev's)
      --admin-port int                                 Envoy loopback admin port (default 9901)
      --allow-egress-callout[=true|false]              Expose /api/v1/egress/ alongside access points when --require-access-point is set (standalone and docker-compose modes)
      --authz-mode string                              ext_authz target: aiplex-authz, aiplex-api, or none (default "aiplex-authz")
      --authz-upstream string                          Upstream ext_authz origin (defaults to API upstream for aiplex-api, localhost:9191 for Rust)
      --browser-origins strings                        Exact canonical browser origins permitted for CORS and OPTIONS preflight (HTTPS, or loopback HTTP)
      --egress[=true|false]                            Render the egress bridge preset with defaults (standalone: bridge at http://127.0.0.1:9443)
      --egress-proxy-downstream-mtls[=true|false]      Require client certificates on the standalone egress listener (mount tls.crt, tls.key and ca.crt under /etc/envoy/mtls)
      --egress-proxy-exempt-auth-hosts strings         Auth/token DNS hostnames bypassing ext_proc payload inspection in forward-proxy egress mode
      --egress-proxy-ext-authz-upstream string         Trusted gRPC identity service receiving the Authorization header for explicitly governed Business AI Code hosts (HTTPS or loopback)
      --egress-proxy-ext-proc-upstream string          Operator-managed gRPC aiplex-egress-extproc HTTPS origin (HTTP allowed on loopback) for forward-proxy egress
      --egress-proxy-governed-hosts strings            Outbound AI provider DNS hostnames governed by ext_proc in forward-proxy egress mode
      --egress-proxy-identity-header string            Optional non-credential caller identity header forwarded to and stripped by egress ext_proc
      --egress-proxy-max-request-body-bytes int        Egress forward-proxy connection buffer limit in bytes (1024..67108864) (default 8388608)
      --egress-proxy-stream-idle-timeout-seconds int   Egress forward-proxy SSE stream idle timeout in seconds (60..86400) (default 1800)
      --egress-proxy-timeout-ms int                    Deadline for each egress ext_proc decision in forward-proxy mode (1..30000 ms) (default 5000)
      --ext-proc-max-body-bytes int                    External processing connection buffer limit in bytes (1024..67108864) (default 8388608)
      --ext-proc-response-mode string                  Response inspection: buffer or explicit passthrough_uninspected (default "buffer")
      --ext-proc-timeout-ms int                        Deadline for each external processing decision (1..30000 ms) (default 2000)
      --ext-proc-upstream string                       Operator-managed gRPC ext_proc HTTPS origin (HTTP allowed on loopback); requires --require-access-point
  -h, --help[=true|false]                              help for render
      --iap[=true|false]                               Enable Google Cloud IAP JWT verification filter
      --iap-audience string                            Required Google Cloud IAP audience when --iap is set
      --listen-port int                                Envoy listener port (default 8080)
      --mode string                                    Output mode: standalone, docker-compose, or envoy-gateway (default "standalone")
      --name string                                    Deployment or Gateway name (default "aiplex-edge")
      --namespace string                               Kubernetes namespace (envoy-gateway mode) (default "aiplex-system")
      --otlp[=true|false]                              Enable Envoy OpenTelemetry tracing export
      --otlp-endpoint string                           OTLP gRPC collector address (default "http://otel-collector:4317")
      --out-dir string                                 Write rendered artifacts under this directory
      --require-access-point[=true|false]              Expose only access-point paths and exact health probes; also requires API-side enforcement
      --upstream string                                Upstream aiplex-api origin (default: the API the CLI targets, else localhost:8080; aiplex-api:8080 in Compose)

Global Flags:
      --context string          Use this CLI context for one command (env: AIPLEX_CONTEXT)
      --debug[=true|false]      Show debug output, including raw API errors
      --no-color[=true|false]   Disable colour (also: NO_COLOR=1)
  -o, --output string           Output format: table, wide (every column, untruncated), json or yaml (default "table")
      --token string            Bearer token (env: AIPLEX_TOKEN)
      --url string              AIPlex API URL (env: AIPLEX_URL)

Exit codes:
  0  success
  1  error (including server errors)
  2  invalid input: bad flags or arguments, or a specification the server rejected
  3  not signed in, token rejected, or not permitted
  4  not found
  5  conflict: the resource changed since it was read, or already exists
  6  the API could not be reached
```

