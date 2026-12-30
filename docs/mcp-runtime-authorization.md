# Owned MCP OAuth execution

MCP client registration and runtime authorization are separate contracts. The
registration service selects pre-registration, CIMD or DCR. The runtime
service connects that registration to a verified user's authorization-code
flow and a principal/actor-owned grant consumed by managed tool execution.

## Connection configuration

A saved `tool-connection` can explicitly select delegated OAuth instead of an
operator bearer identity:

```json
{
  "id": "example-tools",
  "resource_url": "https://tools.example.com/mcp",
  "issuer": "https://login.example.com",
  "client": {
    "id": "example-client",
    "name": "Example tool client",
    "application_type": "web",
    "redirect_uris": ["https://console.example.com/tool-callback"],
    "scopes": ["tools.read"],
    "refresh_tokens": true
  },
  "execution": {
    "id": "example-tools",
    "endpoint": "https://tools.example.com/mcp",
    "credential_mode": "delegated-oauth",
    "identity_ref": "",
    "allowed_tools": ["search"],
    "protocol_version": "2025-11-25",
    "mode": "stateless-streamable-http"
  }
}
```

Delegated OAuth is one of eight `auth` types on a tool connection. The other types
(`none`, `api_key`, `bearer`, `basic`, `oauth_client_credentials`, `token_exchange` and
`google_id_token`) use secret references or an operator identity instead of a per-user
grant. The `auth` block and the `tools` allow, deny and read-only policy are described in
[tool connection auth](tool-connection-auth.md). This page covers only `oauth_user`.

The issuer must be explicit and advertised by the resource's validated metadata.
All metadata/token/resource endpoints must pass the operator's endpoint policy.
The resource endpoint must match the saved execution endpoint. Requested provider
scopes and redirect URIs are operator-owned; authorization callers cannot expand
them. `refresh_tokens` opts into refresh grant metadata and storage/use of returned
refresh tokens. Their issuance remains the authorization server's choice.
An existing DCR registration must have persisted `refresh_token` grant capability
before refresh can be enabled. An older authorization-code-only profile requires
a newly registered profile; changing the local flag does not change remote client
metadata.

Production uses the shared revisioned resource store and exact version references
in Secret Manager. PKCE verifiers and access/refresh tokens never enter resource
JSON, API responses or logs. The memory vault is for explicit development/tests.
An opaque vault reference is bound to the tenant, principal, delegated actor,
connection revision, issuer, resource, client profile and authorization grant.

## API lifecycle

All endpoints require the host's normal verified identity plus either
`mcp:authorize:<connection-id>` or a current grant for one configured tool.
Authentication tokens accepted by Aiplex are separate from the access tokens it
obtains for the downstream MCP server. Caller bearer tokens are not passed through.

| Endpoint | Result |
| --- | --- |
| `POST /api/v1/mcp/connections/{id}/authorization` | Accepts an exact registered `redirect_uri`; returns `flow_id`, an authorization URL and expiry |
| `POST /api/v1/mcp/connections/{id}/authorization/complete` | Accepts `flow_id`, `state`, `code` and `iss`; exchanges once and returns safe grant metadata |
| `GET /api/v1/mcp/connections/{id}/authorization` | Returns this verified principal/actor's grant status, scopes and expiry; no tokens |
| `DELETE /api/v1/mcp/connections/{id}/authorization` | Locally revokes the grant and retries destruction of retired secret versions |
| `POST /api/v1/mcp/connections/{id}/invoke` | Uses the owned downstream grant after permission and quota admission checks |

The client opens the authorization URL and completes the authorization server's
own login/consent. Its approved redirect receiver then submits the code and state
to the authenticated completion endpoint as JSON. The API does not publish a
public token callback, accept a caller-selected issuer/token endpoint or put
access tokens into URLs. This contract also supports native clients whose
registered redirect receiver is an exact loopback URI.

The flow stores a random PKCE S256 verifier in the secret vault and a hash of
random state in the durable record. Completion checks the original owner and
connection revision, state, redirect/resource/client binding and exact issuer
before claiming the exchange. Issuer omission is rejected when validated server
metadata advertises issuer support; a present issuer always must match exactly.
The resource indicator is included in both authorization and token requests.

A CAS transition precedes each code exchange or rotating refresh request. Other
replicas cannot reuse the same code or refresh generation. A timeout/lost response
is retained as uncertain and requires a new authorization; it is not replayed.
Missing refresh rotation, broadened scopes, changed resource, invalid token type
or missing/invalid access-token expiry fails closed. Refresh never extends the
original local grant lifetime. Exact session-commit readback handles a lost store
acknowledgement without destroying the committed live token.

For new tool OAuth writes, Secret Manager creates a separate expiring secret
for each PKCE verifier and each token generation. The verifier expires with the
flow and all token generations use the original grant deadline. Storage adds
two minutes for [Secret Manager's 60-second minimum](https://docs.cloud.google.com/secret-manager/docs/creating-and-managing-expiring-secrets)
and request latency. This does not extend local authorization. A completed or
failed exchange also attempts immediate verifier destruction. A repeated
callback can retry that cleanup without repeating the exchange. Provider
expiration covers abandoned flows and failed cleanup. Existing secrets and
shared client registrations keep their previous retention policy.

New authorization replaces a prior grant only through its saved session revision.
A flow created before revocation cannot silently restore that revoked generation.
Revocation blocks new dispatch immediately after its durable CAS; failed secret
cleanup remains retryable without restoring access. It does not claim RFC 7009
revocation at the remote authorization server or cancellation of already committed
tool work.

## Managed transport and quota

`stateless-json` retains its existing single JSON response contract.
`stateless-streamable-http` accepts either a JSON result or a bounded finite SSE
response for one `tools/call`. SSE may contain progress/log notifications and must
end with exactly the matching terminal JSON-RPC response. Native bytes are
buffered and released after terminal accounting acknowledgement. A truncated
stream, unmatched response, server-initiated RPC, session header or missing final
response retains unknown exposure. So does a server request that AIPlex does not
answer: the call fails with `UPSTREAM_SERVER_REQUEST_UNSUPPORTED` (see
[Sampling during a tool call](#sampling-during-a-tool-call)). A call that reaches a [time
limit](connected-plexes.md#time-limits-for-upstream-calls) after it was sent, which
answers `504 UPSTREAM_TIMEOUT`. There is no automatic GET reconnect or replay.
The stream is parsed with the shared WHATWG decoder (`pkg/sse`), so it is
validated with the line endings a client uses: a lone CR ends a line, and a data
line cannot hide after a comment or an `id` field on the same CR-separated line.
Fields other than `data`, `event`, `id` and `retry` are refused.
When `sampling` is active for a call, an SSE answer is re-encoded before release.
Comments, `retry` lines and the server's request events are dropped. The tool
response bytes meter counts the relayed bytes, not the bytes the server sent.
`max_response_bytes` still bounds the stream as the server sent it.

Both profiles target operator-declared servers that support independent calls;
they do not perform legacy protocol initialization or negotiate stateful sessions.
An OAuth grant is an identity/consent session, not an MCP protocol session. The
adapter does not infer session, elicitation or async-task support from
registration metadata or a protocol-version string. Sampling is enabled only by the
operator's `sampling` block, described below.

Before dispatch, the adapter rereads the owned grant and current Aiplex tool
permission. Quota-protected calls also pin the grant ID into their configuration
fingerprint. Refresh may rotate a token under the same grant; revocation or a new
authorization generation invalidates the pinned dispatch contract. Request and
call counters cover this RPC's lifetime, not opaque internal tool jobs.

## Sampling during a tool call

A tool server can ask AIPlex for a model answer while one `tools/call` runs. This
is off unless the operator sets a `sampling` block on the tool connection:

```json
"sampling": {"model": "chat-model", "max_tokens": 64, "max_requests": 2}
```

All three fields are required. There are no defaults.

- `model`: 1 to 256 bytes, no control characters. The server cannot choose the model.
- `max_tokens`: 1 to 32768. Each request's `maxTokens` is capped to this value.
- `max_requests`: 1 to 8. The number of sampling requests one tool call may make.

The block needs `execution.mode` `isolated-session`. AIPlex starts each call in
its own upstream session with protocol version `2025-06-18`. It declares the
sampling capability in that session's `initialize` only for a `tools/call`.

Sampling works only for a `tools/call` made through `/ap/{id}/mcp`. It does not
work for:

- a direct invoke at `POST /api/v1/mcp/connections/{id}/invoke`
- a code-mode call
- a verified task
- `tools/list` or any other MCP method

Without an access point, or without a `sampling` block, the capability is not
declared. A server request then fails the call with
`UPSTREAM_SERVER_REQUEST_UNSUPPORTED`. No model call is made.

### Who runs the model call

The model call runs as the caller, through the same access point. The tenant,
principal, actor and caller kind are the caller's. The access policy, quota and
usage ledger apply as they do to a direct call by that caller. The model record's
`parent_request_id` is the request ID of the tool call.

The model must be listed on the access point. If the model is not listed, the
caller lacks the model scope, or quota refuses the call, the server gets a
JSON-RPC error. No model call is made, and the refusal body is never returned to
the server. The tool call still completes.

A caller whose concurrency limit is 1 cannot use sampling. The tool call holds its
concurrency permit while the model call waits for another one, so every sampling
request is refused.

### Limits per tool call

- At most `max_requests` sampling requests.
- At most 256 KiB of params per request.
- At most 128 messages per request.
- `max_tokens`, as above.
- The reply stream stays within the connection's `execution.max_response_bytes`.
  The bound applies to the bytes the server sent.
- An SSE answer is re-encoded before release. Comments, `retry` lines and the
  server's request events are dropped. The tool response bytes meter counts the
  relayed bytes, not the bytes the server sent.
- The whole call stays within `execution.max_duration_seconds`. The model call
  runs on the tool call's context, so it ends when the tool call ends.

A crash during the call leaves the tool attempt unknown, as for any call. The
whole exchange stays on the replica that runs the call.

### Review

No person reviews the prompts or the answers. Configuring `sampling` lets that
tool server spend the caller's model budget up to the limits above. It also lets
the server read the model's answers. The operator's opt-in and the access policy
are the only controls. The MCP specification suggests a human stays in the loop.
AIPlex does not relay sampling requests to the end user's client.

### Request and result shape

- Params are decoded strictly against the `CreateMessageRequestParams` fields of
  MCP 2025-11-25.
- Only text content is accepted. Image, audio, tool use and tool result content
  are refused.
- `tools`, `toolChoice` and `task` are refused.
- `includeContext` is accepted only when it is absent, empty or `none`.
- `systemPrompt`, `temperature` and `stopSequences` (at most 16) are used.
  `modelPreferences`, `metadata` and `_meta` are accepted and ignored.
- Message roles are `user` and `assistant` only.
- The result is text. `endTurn` and `maxTokens` are the only stop reasons. A
  finish reason such as a tool call or a content filter is an error.

### Other server requests

- `ping` gets an empty result.
- Elicitation, and any other server request, gets JSON-RPC error `-32601`. The
  call continues without it, up to the limit below.
- A request with more than 256 KiB of params gets `-32600`.
- A request past the limit gets `-1`. The model is not called.

One tool call may send at most 8 server requests of any kind, counting pings and
refused ones. A ninth fails the call with 502 `UPSTREAM_RESPONSE_INVALID`.
Authorization and admission are checked again before each answer. If that check
fails, or the tool server does not accept the reply with 202, the call fails with
502 `UPSTREAM_RESPONSE_INVALID` and its outcome stays unknown. If the call's time
limit has passed, it answers 504 `UPSTREAM_TIMEOUT` instead.

### Not supported

- No GET stream, no client-facing stateful session and no `Last-Event-ID` resume.
- Sampling `tools` and `toolChoice`, image or audio content, `includeContext` other
  than `none`, and task-augmented sampling.
- Elicitation pass-through.
- The `sampling` block is not in the SDK `ToolConnection` type, the CLI or the
  Console. Set it through the resource API.
- Not validated against third-party MCP servers. The tests use local test servers.

## Evidence and remaining qualification

Tests cover real local authorization/token/resource HTTP, PKCE/resource/issuer
binding, owner/actor/tenant isolation, one-shot callbacks, cross-replica refresh
fencing, uncertain responses, revocation, retryable secret cleanup, lost store
acknowledgements, native JSON/SSE preservation and actual quota settlement/abort.
They do not establish production IdP consent, native cloud broker acquisition,
upstream audience validation, live Secret Manager permissions or private routing.

Primary protocol references:

- [MCP authorization, 2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization)
- [MCP Streamable HTTP, 2025-11-25](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports)
- [OAuth security best current practice, RFC 9700](https://www.rfc-editor.org/rfc/rfc9700.html)
