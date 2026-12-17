# Keep native sign-in and govern Business AI Code per user

Use this preset when Antigravity keeps its normal sign-in and your enterprise
proxy can inspect approved Business AI Code (BAIC) traffic. Envoy calls a
**trusted identity service you operate** before AIPlex decides whether the
request can proceed. You no longer need to patch generated Envoy YAML.

**This service receives the user's native OAuth access token.** Enable it only
if your security team approves that disclosure and you can verify the token
through a supported identity system. AIPlex supplies the filter configuration.
Your organization supplies the verifier, short-lived AIPlex credentials, TLS
inspection and client routing. The flow requires no refresh-token store.

## Render the policy

```sh
aiplex envoylite render --mode standalone \
  --egress-proxy-ext-authz-upstream https://identity.corp.example:8443 \
  --egress-proxy-ext-proc-upstream https://processor.corp.example:9443 \
  --egress-proxy-governed-hosts businessaicode.googleapis.com \
  --out-dir ./envoy-egress
```

Use `egress_proxy.ext_authz_upstream` in JSON. List each approved regional
endpoint explicitly, for example `businessaicode.us.rep.googleapis.com`.
The renderer rejects multi-provider defaults, custom exempt hosts, upstream
overrides, IAP, identity headers and other metadata namespaces in this mode.
The normal Google token hosts bypass both checks. Other unlisted hosts get
HTTP 403. Inventory the client's other destinations before routing traffic here.

By default the generated listener accepts HTTP behind your trusted TLS terminator.
Restrict it to the inspecting proxy and prevent direct egress around it.
Both gRPC upstreams require HTTPS except on loopback. Restrict processor access
to the trusted Envoy instance. Protect its connection to the AIPlex API and
require user authentication on that API.

## Connect a managed broker directly

For the [Linux broker pilot](endpoint-broker.md), run a dedicated standalone
Envoy listener behind a private TCP load balancer. The broker authenticates
the listener at `verified-ingress.example.com`, and Envoy selects its route
using the provider Host. Keep the TLS connection intact through the load
balancer. The following command matches the [example broker policy](../examples/process-broker/broker.json).

```sh
aiplex envoylite render --mode standalone \
  --name egress-west --access-point ide --listen-port 8443 \
  --egress-proxy-downstream-mtls \
  --egress-proxy-ext-authz-upstream https://identity.corp.example:8443 \
  --egress-proxy-ext-proc-upstream https://processor.corp.example:9443 \
  --egress-proxy-governed-hosts businessaicode.googleapis.com \
  --out-dir ./verified-egress
```

Forward the example origin's TCP port 443 to 8443. In JSON, set
`egress_proxy.downstream_mtls` to true. Mount these PEM files read-only,
for example from a Kubernetes Secret volume in the Envoy pod.

| Path under `/etc/envoy/mtls/` | Purpose |
| --- | --- |
| `tls.crt` | Server certificate chain for the origin hostname, trusted by the broker |
| `tls.key` | Matching server private key, accessible only to Envoy |
| `ca.crt` | Dedicated CA for broker transport client certificates |

Envoy requires a client certificate on the only filter chain, including
auth hosts. Any valid client certificate trusted by this CA can reach the
HTTP layer. Restrict issuance accordingly. Use separate trust for device
proofs and verify the bearer identity independently. Set the processor's
proxy ID to `egress-west` and access point to `ide`. Restart Envoy after
rotating these static mounts. Before admitting traffic, verify that a
missing client certificate, an untrusted certificate and plaintext all
fail at the listener. A valid TLS session without a process assertion
must still fail at the API when enforcement is enabled.

## Implement the identity check

Implement Envoy v3 `envoy.service.auth.v3.Authorization/Check`.

1. Read `CheckRequest.attributes.request.http.headers["authorization"]`.
   Require one unambiguous bearer credential. Envoy sends no request body and
   allowlists only this header. Standard check attributes still include the
   request target, which can carry sensitive query parameters.
2. Verify the token and its intended use, validity period and organization
   using an approved verifier. Resolve a stable human principal. Reject
   unverified callers and unavailable verification. Ignore caller-supplied
   identity headers. A valid user credential alone cannot prove which binary
   sent it.
3. Return an OK `CheckResponse` with an empty `ok_response` and the following
   fields in **top-level** `dynamic_metadata`. Obtain the AIPlex credential
   from a trusted issuer. Its verified principal and tenant must match your
   mapping. Keep the lifetime short enough to reflect group revocation.

```json
{
  "status": {"code": 0},
  "ok_response": {},
  "dynamic_metadata": {
    "principal_id": "user-42",
    "bearer_token": "<short-lived AIPlex credential for user-42>"
  }
}
```

Envoy passes this metadata to `aiplex-egress-extproc` under
`envoy.filters.http.ext_authz`. Set `AIPLEX_EGRESS_METADATA_NAMESPACES` to
that namespace and leave `AIPLEX_EGRESS_ALLOW_NON_HUMAN_WORKLOAD=false`.
Keep credentials out of logs, request mutations, denial bodies and traces.
Never copy the native bearer into metadata. The processor authenticates to
AIPlex with the separate credential. BAIC receives the native bearer.

## Verify before rollout

| Probe | Required result |
| --- | --- |
| Valid user and available budget | One BAIC dispatch with original OAuth, no AIPlex credentials upstream |
| Missing identity metadata | Processor denies with HTTP 401, zero dispatches |
| Identity service unreachable | Envoy returns HTTP 503, zero dispatches |
| Denied or over-budget caller | Zero dispatches |
| OAuth token exchange | Neither gRPC service receives a check |

Run the existing Docker-backed Envoy qualification with a locally available
image on Linux. The identity fixture uses synthetic credentials and loopback
upstreams.

```sh
AIPLEX_TEST_ENVOY_IMAGE=envoyproxy/envoy:v1.40.2@sha256:8de97e654644827d62afdbf7e1d3dc9fee01a8690d410dd1c63a30dc6b6cecbb \
  go test ./pkg/envoylite -run '^TestEnvoyProxyIntegration$' -count=1
```

Both gRPC checks are on the request path. Measure their latency and error
rates separately and provision redundancy before enforcing the policy.
`--egress-proxy-timeout-ms` applies per identity check and per processor
decision. During rollback restore a previously verified policy and retain
the network restriction. See [enforced egress](enforced-egress.md) for
network and client requirements.
