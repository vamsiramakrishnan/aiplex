# Connected Plexes

Native identity directories, registry APIs, delegation brokers and reviewed
policy apply are documented in [Native agent governance](native-agent-governance.md).
Modules share trusted identity, revisioned resource storage and endpoint policy;
they retain ownership of their own domain objects.

| Object | Module | API |
|---|---|---|
| Model surface + identity/network references | LLMPlex | `/api/v1/llm/surfaces/{id}` |
| Native operation catalog | LLMPlex | `/api/v1/llm/operations` |
| Native provider HTTP/SSE/Live request | LLMPlex | `/api/v1/llm/native/{id}/...` |
| Client wire facade | LLMPlex | `/api/v1/llm/gateway/{id}/...` |
| Cloud agent connection | A2APlex | `/api/v1/a2a/connections/{id}` |
| Native agent invocation | A2APlex | `/api/v1/a2a/connections/{id}/invoke` |
| Tool endpoint + OAuth client profile | MCPlex | `/api/v1/mcp/connections/{id}` |
| Issuer-bound OAuth registration | MCPlex | `/api/v1/mcp/connections/{id}/registration` |
| Developer client registration/plan | ClientPlex | `/api/v1/clients/registrations/{id}` |
| Explicit external gateway destination | ClientPlex | `/api/v1/clients/destinations/{id}` |
| Native network provisioning profile | Networking | `/api/v1/network/profiles/{id}` |
| Missing-construct deployment intent | Networking | `/api/v1/network/deployment-intents/{id}` |
| Approved Anvil operation bindings | Networking | `/api/v1/network/deployment-providers/{provider}/bindings` |
| Saved intent → Anvil dry-run plan | Networking | `/api/v1/network/deployment-intents/{id}/plan` |
| Access point and its QoS quota plan | Access points | `/api/v1/access-points/{id}`, `/api/v1/access-points/{id}/quota-plan` |
| Model price used for estimated cost | Usage ledger | `/api/v1/usage/prices/{id}` |
| User identity provider | Identity | `/api/v1/identity/user-providers/{id}` |
| Agent identity binding | Identity | `/api/v1/agents/{clientId}/identities/{id}` |

Resource PUT bodies are the module specification, not a caller-supplied tenant
wrapper. Create uses `If-Match: 0`; updates/deletes use the current revision.
Read returns `{tenant_id,kind,id,revision,spec}` plus ETag. Deleted identifiers
retain revision tombstones, so stale writers cannot overwrite a recreated
resource. Missing/cross-tenant references fail closed.

## Identity and provider configuration

`AIPLEX_TENANT_ID` is an operator-owned single-tenant binding. For multi-tenant
instances, verified `aiplex:tenant:<id>` grants supply tenancy; ambiguous multiple
tenant grants are rejected. Request bodies and custom headers never select a
tenant. Native invocation additionally requires resource/action grants, e.g.
`llm:surface:flash:models.generateContent` and `llm:model:gemini-example`.
Interactions selecting an agent also need `llm:agent:<id>`. Shared upstream list
operations need `llm:surface:<id>:shared-admin`; stateful resources belong to the
principal, tenant and surface that created them
([stateful isolation](model-surfaces.md#stateful-isolation)).

Set `AIPLEX_CONNECTIONS_FILE` to an operator-owned configuration file:

```json
{
  "network": {
    "allowed_origins": ["https://aiplatform.googleapis.com"],
    "allow_private_cidrs": []
  },
  "identities": [{
    "id": "models-adc",
    "tenant_id": "example",
    "type": "gcp-adc",
    "allowed_origins": ["https://aiplatform.googleapis.com"],
    "scopes": ["https://www.googleapis.com/auth/cloud-platform"]
  }]
}
```

Credential adapters are Google ADC (`gcp-adc`), Google WIF RFC 8693 STS token
exchange with optional service-account impersonation (`gcp-wif-sts`), Google
service-account impersonation (`gcp-sa-impersonation`), AWS default SDK
chain/SigV4 (`aws-default`), AWS STS web-identity federation (`aws-sts-web-identity`),
Azure DefaultAzureCredential (`azure-default`), Azure Entra WIF assertion
exchange (`azure-wif`), and explicit host bearer environment references
(`bearer-env`). Per-caller STS adapters (`subject_token_source: "inbound_jwt"`)
receive the caller's verified bearer token only after inbound verification, key
their bounded in-memory caches (`<= 1024` entries; when full, expired tokens
are dropped first, then the least recently used) by tenant, identity profile,
canonical principal ID and `sha256(subject_token)`, and clamp cached lifetime
to `min(upstream_exp, caller_exp)`. Inbound opaque or federated STS tokens can
also be verified via RFC 7662 introspection (`introspect_url` +
`introspect_client_auth_env` on an identity source). Native cloud agent
connections (`pkg/cloudagents`) include `google-gemini-enterprise` on Discovery
Engine resources (`assist`, `stream-assist`, `search`, `answer`, `converse`,
with optional `billing_project` sent as `X-Goog-User-Project`). Each identity
separately restricts its credential destination origins; the global egress
allowlist is not itself permission to attach a credential. Credential caches
are tenant/profile scoped, use host-lifetime bounded transports, and reuse
upstream HTTP connections. A replica fetches the first tokens and opens the first
connections [before it opens its port](high-availability.md#first-calls-of-a-new-replica).

All metadata/inference transports verify TLS, reject redirects, validate and pin
DNS at dial time, and prohibit cloud metadata addresses. Explicit corporate
private CIDRs can allow private endpoints; they never permit metadata endpoints.
Mount corporate CA roots through the operating-system trust configuration where
required. Configuring an endpoint does not provision its private DNS or routing.

Native Google Agent Identity is a distinct verified identity source. An identity
source can include `native_agent_identity` with exact STS issuer, audience,
trust domain, SPIFFE subject allowlist and explicit binding mode. Required bound
mode needs `TLS_CERT_FILE`, `TLS_KEY_FILE` and `CLIENT_CA_FILE`; the server verifies
actual mTLS chains and the token's certificate fingerprint. Mixed human and agent
clients can share that listener. Forwarded certificate headers are not proof.
GCP's automatic cert-bound outbound token acquisition is not implied by ordinary
Go ADC. Supply an appropriate native transport when that mode is required.

## Time limits for upstream calls

The `network` object of the connections file also sets how long AIPlex waits for
an upstream. Leave a key out to keep its default.

```json
{
  "network": {
    "allowed_origins": ["https://aiplatform.googleapis.com"],
    "connect_timeout": "5s",
    "response_header_timeout": "10m"
  }
}
```

| Key | What it bounds | Default | Calls |
| --- | --- | --- | --- |
| `connect_timeout` | The DNS answer and the TCP connection, for all addresses of a name together | `10s` | All |
| `response_header_timeout` | The wait from the end of the request to the response headers | `300s` | Models, MCP tools, agent connections and A2A |
| `request_timeout` | The whole call, including its body | `15s` | All others: token exchanges, OAuth for tools and users, keys of identity providers, governance, hooks, quota membership, deployment observations |
| `timeout` | The older key. It sets each of the three above that is not set itself. | not set | All |

When to change them:

- **`connect_timeout`.** Ten seconds cover the retries Linux sends after 1, 3 and
  7 seconds, and leave time for a second backend within the router's default
  `deadline_ms` of 30 seconds. A name with several addresses gives each an equal
  share, at least two seconds. Lower the limit for upstreams in the same cluster.
  Raise it for a slow private link.
- **`response_header_timeout`.** A model that answers in one piece sends its
  headers only when the whole answer is ready, and a long prompt delays the first
  byte of a stream too. Raise the limit for models that think longer without
  sending anything. Lower it to notice a hung model server sooner: until the limit
  ends, the call holds a concurrency slot and its quota reservation.
- **`request_timeout`.** Raise it for a slow token, governance or hook endpoint.
  Some calls stop earlier on their own: a hook at its `timeout_ms`, quota
  membership and deployment observations after 10 seconds. OAuth sign-in for users
  accepts up to 30 seconds and uses 15 when the limit is higher.

Write durations as text, such as `"300s"` or `"1m30s"`, here and for every other
duration in the file. A bare number still means nanoseconds, as in older files. A
missing key, `null` and `0` mean the default. A value of one of these four keys
below 100 ms or above 24 hours stops the API at start, because it is usually a
wrong unit; the message names the file and the key. Once the file is accepted, the
API logs the limits in force as `upstream limits`, in milliseconds.

These limits are set elsewhere:

- **The whole of a model, tool or agent call.** `max_stream_seconds` on the model
  surface (30 minutes by default), `max_duration_seconds` on the tool connection (5
  minutes by default), 30 minutes for an agent call and 5 minutes for an A2A
  stream. A higher value there does not help an upstream that sends its headers
  late. Raise `response_header_timeout` as well.
- **Every proxy in front of the API.** It must allow at least
  `response_header_timeout` without a byte. The chart's GKE and Envoy objects set an
  hour, and the Istio manifest sets no limit.
- **An API process that stops.** It waits `AIPLEX_DRAIN_TIMEOUT` for open calls, 25
  seconds by default (`api.drainTimeout` in the chart), and then cuts them off. A
  rollout can therefore end a call that still waits for its headers.
- **TLS.** The handshake has a fixed limit of 10 seconds. A model session over
  WebSocket has 10 seconds for connecting, TLS and the upgrade together.
- **Calls that do not use this file.** Alert webhooks, the Google metadata server,
  and the `azure-default` and `aws-default` credential chains have their own limits.

### When a limit ends a call

The caller gets `504 UPSTREAM_TIMEOUT`. The message says how long AIPlex waited and
whether the request was sent, so the caller can tell whether a repeat can run and be
billed twice ([access points](access-points.md#response-headers)). Quota keeps the
reservation of a call that was sent as unknown. A call that never got a connection
settles at zero, except a `tools/call` whose binding only counts requests
([QuotaPlex](quotaplex-integration.md#request-count-and-tool-profiles)).

The API logs `upstream call failed` with the name of the limit and its value
([failed upstream calls](observability.md#failed-upstream-calls)). Use that line to
decide which limit to raise.

### Dead connections

A call on a dead connection does not have to wait for the header limit:

- **HTTP/2.** After 30 seconds without a byte AIPlex sends a PING. Without an
  answer within 15 seconds it closes the connection, and every call on it fails.
- **HTTP/1.1.** TCP keep-alive closes a silent connection about a minute after the
  other side has gone.

They have limits of their own:

- Both test only the next hop, which can be a load balancer. An answer does not
  show that the model is working. A hung model server is noticed at the header
  limit.
- When an HTTP/1.1 connection dies before the request is acknowledged, TCP repeats
  the request and keep-alive stays silent. The call then ends at the header limit.
  While a large body is still being sent it ends when TCP gives up, or at the limit
  of the whole call.
- An upstream that forbids frequent PINGs, as some gRPC servers do, could close the
  connection. No such server was tested.

### Change the limits of a running deployment

Restart the API after a change, because the file is read at start. Version 2.2 and
earlier do not start with the three new keys or with a duration written as text.
Leave the file as it is until every replica runs a later version, and take them out
again before a rollback.

A changed limit changes the configuration fingerprint of the
[governance providers](native-agent-governance.md) in the file, as every change of
`network` does. Read and plan again before you apply. A file that has not changed
keeps its fingerprints across the upgrade.

If you once set `timeout` to a large value to let slow models answer, replace it
with `response_header_timeout`. `timeout` also stretches connecting and every token
call.

## Client compatibility

Set `AIPLEX_PUBLIC_URL` to the trusted Aiplex HTTPS origin before generating plans
for its facade. A model-surface destination resolves to the Aiplex facade, never
to the raw Google upstream. Supported facades adapt GenAI v1beta model paths,
OpenAI chat/Responses, native Vertex Anthropic paths and Anthropic Messages to
an explicitly compatible Cloud surface. Unknown protocols fail locally.

Aiplex accepts its configured verifier credentials, not arbitrary opaque gateway
keys. A ClientPlex credential reference targeting Aiplex must resolve to an
accepted JWT/native credential or an explicitly installed authentication adapter.
Client registration alone does not issue tokens. Client plans identify credential
bindings and emit reviewable fragments; they never overwrite workstation files.

Antigravity's `businessaicode.googleapis.com` and `cloudcode-pa.googleapis.com`
license/catalog traffic remains distinct from inference. Direct enterprise mode
uses the native client's supported sign-in; gateway mode preserves attribution
headers and uses the selected gateway billing mode. These control-plane APIs are
not fabricated as interchangeable model endpoints.

Codex gateway mode requires Responses; chat-only destinations are rejected.
Claude Apps Gateway uses the licensed native gateway service and OIDC/bootstrap
contract, separate from generic Anthropic Messages/Vertex proxies. ClientPlex can
render its native server configuration and client policy from complete approved
inputs. It does not reimplement the proprietary sign-in service.

Future model availability is not encoded as a current capability. Model names
and operation sets are administrator-controlled, and upstream availability must
be verified for the target project and release.

## MCP OAuth registration

Configure allowed resource/issuer/metadata origins and any public CIMD documents
in the provider file. Registration selects issuer-bound pre-registration, CIMD,
then advertised DCR, with PKCE S256 and exact resource/issuer/redirect binding.
The configured server hosts CIMD documents at their exact public URLs. It never
advertises an authorization-server registration endpoint it cannot actually issue.

Production DCR secrets go to Secret Manager as tenant/issuer/profile-bound
version-specific references. Only NotFound permits new registration; permission
or network failures fail closed. Concurrent calls coalesce within a host, while
immutable secret versions prevent cross-host client/secret confusion. Owner-bound PKCE callbacks, code exchange, refresh rotation and revocation
feed managed execution through the optional runtime. See
[MCP runtime authorization](mcp-runtime-authorization.md).

## Invoking agents and reading delegations from the CLI

Create an agent connection with the generic resource command (the spec carries
references, never credentials), then use the guided commands:

```bash
aiplex resources apply agent-connection bedrock -f connection.yaml
aiplex a2a connections list
aiplex a2a connections get bedrock
aiplex a2a invoke bedrock --operation invoke --session s-1 --payload '{"input":"hello"}'
aiplex a2a invoke bedrock --operation invoke --payload-file request.json -o json
aiplex a2a connections delete bedrock --yes

aiplex a2a delegations list --agent research-agent --limit 20
aiplex a2a delegations get d-1
aiplex a2a delegations chain d-1
aiplex a2a delegations update d-1 --status failed --error 'upstream timeout'
```

`invoke` requires `--operation` (the provider's: `invoke` for Google and
AgentCore runtimes, `agent-responses` for Foundry, `start-conversation` and
others for Copilot Studio) and the grant `a2a:agent:<connection>:<operation>`.
The reply is the provider's own bytes, written to stdout as they arrive, so a
streamed reply appears incrementally; `-o json|yaml` waits for the whole reply
(up to 32 MiB) and prints `{status, content_type, request_id, body}`. The
payload (at most 1 MiB, valid JSON) is sent as given and is not logged or
repeated in errors. The Go SDK has `InvokeAgent`, which returns the unbuffered
body and is not bound by the client's HTTP timeout, and
`ListDelegationsWithOptions` (agent and limit filters).

`delegations update` replaces the record's error text, so a record that already
has one is refused (exit 2) until you pass `--error` or `--clear-error`. A
completed or failed record is final (exit 5). A delegation is reported history:
the caller, callee and user it names are as reported and not verified, and it is
not proof that a call happened or was authorized. The one verified identity on
it is `reported_by`, the verified principal of the request that created it (in a
delegated call, the principal the actor acts for; the actor is not recorded). `delegations
list` shows it in the default table as `REPORTED BY` (`unknown` when the record
has none), and `delegations get` shows it as `Reported by` next to `Reported
caller`, `Reported callee` and `Reported user`; `-o json` is unchanged. The
`aiplex list delegations` and `aiplex get delegation` commands still
work and show the same fields, the same `--agent` and `--limit` filters, and
the same note when the list is as long as the limit (the API returns the 50
most recent by default and has no cursor). The Go SDK's `ListDelegations` is
that default page, not every recorded delegation.

An agent connection's endpoint is a pinned `https` origin. Only in development
mode (`aiplex dev`), where the endpoint policy has `allow_loopback`, may it also
be plain `http` on a literal loopback host (`127.0.0.0/8`, `::1`, `localhost`); a
name that resolves to loopback, `0.0.0.0`, a link-local or metadata address and a
URL with userinfo are refused in both modes, and a redirect from the agent is not
followed. `aiplex dev` seeds `local-agent`, a connection to a deterministic mock agent
runtime on the Google Agent Runtime query wire, so the connection, grant and
usage-record path can be tried locally (see [local development](local-development.md#agents-a2aplex)).
The mock is not a cloud agent: it serves one operation (`query`), runs no tools and
reports no token counts, so its usage records show usage as `null` and cost as `unknown`.

Limits: no connected cloud agent (Google, AWS, Foundry, Copilot Studio) is
reachable locally and none was exercised end to end; only the mock runtime was.
The CLI does not create connections itself; use `resources apply`.

## Native networking and Anvil fallback

`POST .../network/profiles/{id}/plan` renders validated executable native artifacts
for GKE agent identity, AWS PrivateLink, Azure Foundry private endpoint/DNS, or
Kubernetes egress isolation. A network reference records intended provisioning;
the effective Go outbound boundary remains the operator's endpoint policy.
Applying and observing the desired infrastructure are separate operations.

Use `deployment.Intent` when a native profile lacks a construct. Its provider and
binding reference must resolve to an operator-pinned Anvil bundle/operation whose
ResourceID equals the intent ID. Inputs come from the saved CAS-versioned intent.
`POST .../deployment-intents/{id}/plan` requires `Idempotency-Key` and an explicit
`aiplex:deployment:plan:<resource>` grant. Plans bind caller/actor, input bytes,
intent/network revisions, bundle snapshot, executable, Anvil build and expiry.
Public previews omit credentials and raw business payloads.

Anvil's own deploy/publish commands prepare connector artifacts; they do not prove
cloud apply or readiness. The HTTP integration exposes operator-enabled approved execution and separately
configured native health observations. Durable approval and invocation records
preserve ambiguous effects as `unknown`; none are automatically retried. See [Anvil provider](anvil-deployment-provider.md).

## Validation scope

Hermetic tests cover signed JWT/mTLS, real HTTP/SSE/WebSocket relays, SDK SigV4,
OAuth discovery/registration, client wire compatibility, tenant/owner/revision
isolation, network artifacts, and real local Anvil CLI dry-run/hash compatibility.
Target cloud IAM, private connectivity, model billing/availability, production
IdP sign-in and licensed Claude gateway deployment require live environment
validation. No live cloud infrastructure has been applied.
QuotaPlex allocation and accounting remain a separate module; see
[QuotaPlex requirements and limits](quotaplex-prerequisites.md).

See [configuration consistency](configuration-consistency.md), [membership authority](membership-authority.md), [quota administration](quotaplex-administration.md) and [model metering profiles](model-metering-profiles.md) for the completed shared mechanisms and their boundaries.
