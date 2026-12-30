# ClientPlex

ClientPlex owns developer-client registrations and configuration planning.
`Registry.Register(Profile, Renderer)` adds trusted host-owned client adapters per
composition. Duplicate profiles fail, metadata is copied, and no registry API
loads code from remote metadata. API hosts can select a registry with
`ClientHandler.WithProfiles`; built-in registration remains the default. It is
separate from A2APlex agent execution, LLMPlex model operations, and identity
verification. Profiles describe client-native protocols; registrations bind a
profile to a principal, a cloud project or a tenant-owned destination reference.

## API and persistence

- `GET /api/v1/clients/profiles`
- `GET /api/v1/clients/registrations`
- `GET|PUT|DELETE /api/v1/clients/registrations/{id}`
- `POST /api/v1/clients/registrations/{id}/plan`
- `POST /api/v1/clients/registrations/{id}/verification`

The module stores `client-registration` records through `pkg/resources.Store`.
Tenant selection comes from the host's verified context, never the request body.
Optional `network_profile_ref` must resolve to a network profile in that same
tenant at registration and again when planning. A deleted profile blocks plans.
PUT creation uses revision zero; updates use `If-Match: "<revision>"`. DELETE
requires the current revision. Configuration plans resolve destination references
in that same tenant, validate protocol compatibility and render fragments. They
do not execute commands, fetch credentials or write workstation files. Secret
references and target environment names are returned separately from artifacts.
The CLI's separate, opt-in `aiplex connect --write` is what edits a client's config
file ([harness onboarding](harness-onboarding.md)); ClientPlex plans never do.

The Console provides profile discovery, revision-aware registration editing and
plan review. The SDK and `aiplex clients` commands use the same API.

### Plan support status and coverage

A plan is `support_status: "configured-unverified"` unless a stored client
verification proves one request with the registration's token. Then it is
`support_status: "verified"` and `coverage.client_verification` is `observed`.
That upgrade needs all of these:

- the stored verification has status `verified`;
- its `registration_revision` equals the registration's current revision;
- its `access_point_revision` equals the current revision of the access point
  named by `destination_ref`;
- the plan has no group projection in the request.

Any other case, including a failed verification, a store error or a missing
access point, leaves the plan `configured-unverified`. Unless the request has a group
projection, the plan then carries a `verification` object with the latest
result, or a warning when that result cannot be read. See [Verify a client](#verify-a-client).

Plans always include an additive `coverage` object:

```json
{
  "model_routing": "gateway-plan",
  "other_traffic": "outside-plan",
  "client_verification": "not-observed",
  "bypass_enforcement": "not-established"
}
```

`model_routing` is `direct-provider` for a direct registration and `gateway-plan`
for a gateway registration. `client_verification` is `observed` only while the
verification above matches. The remaining fields describe what this planner
has not established, even for a managed registration or a destination marked
`configured`. They are not admission inputs, readiness checks or security
attestations. Installing artifacts, connecting MCP, or receiving reported
telemetry does not promote these states. Network bypass and required-inspection
failure tests are separate controls. The Go SDK exposes the object as
`ClientTrafficCoverage` within `ClientConnectionPlan`.

## Verify a client

`aiplex clients verify <registration-id>` checks that a client's token reaches
the registration's access point and that AIPlex records the request. It sends
one small model request, then asks the API to judge it from the usage ledger.
The request is billable.

```bash
aiplex clients verify cursor-team --credential-env CURSOR_AIPLEX_TOKEN
aiplex clients verify cursor-team --credential-context <context-name> --model <model-id>
```

The client's token comes from `--credential-env` (a variable that holds it) or
`--credential-context` (a CLI context that holds it). Pass exactly one. The
operator credential for the API comes from `--token`, `AIPLEX_TOKEN` or the
context, as usual. The CLI never runs the registration's `token_helper`, and
never reads the variable named by its `credential_env` by itself. There is no
other fallback. The model comes from `--model`, else the registration's
`model_id`; the command does not guess one.

The steps are:

1. The CLI sends one request to the access point with the client's token. It
   refuses a credential that would go to a non-HTTPS URL, unless the host is
   loopback. It does not follow redirects, and it sends no retry.
2. The response carries `X-Aiplex-Request-Id`. Without it, the command stops
   with "nothing was verified".
3. The CLI posts that request id and the registration's current revision to
   `POST /api/v1/clients/registrations/{id}/verification`. It repeats only this
   call, every 250 ms for up to 10 s, while the request is not yet in the
   ledger. Ledger writes complete asynchronously. The model request is never
   sent again.
4. The API reads its own ledger in the caller's tenant. It needs one managed
   LLM record with status `ok`, that request id, that access point and that
   client id, all on the same record. The client id is the token's `azp`.

The protocols the CLI can request are `anthropic-messages`, `openai-responses`,
`openai-chat` and `google-genai`. Other protocols, and `direct` mode, are
refused before anything is sent.

### What a verification proves

Proves: one request with a token whose `azp` is this registration reached this
access point and succeeded, as recorded in the tenant's usage ledger.

Does not prove: that the installed client sent it, that its config files are
right, that other processes do not use AIPlex, that bypass is blocked, or that
later access-policy, IAM or destination changes still allow calls.

It also does not prove which revisions served the request. Both revisions are
bound when the verification is posted, not when the request was served. The API
cannot tell whether the request was made before or after the latest registration
or access point change, because stored resources carry no change time. So a
request id up to 15 minutes old can be verified against a revision that was
saved after the request ran. After a change, send a new request with
`aiplex clients verify`.

### Fail-closed cases

The API stores nothing and answers `409` in these cases:

- `VERIFICATION_UNSUPPORTED`: the registration is in direct mode, its
  destination is not an access point, or its saved document cannot be verified.
- `REVISION_CONFLICT`: `registration_revision` is not the current revision.
- `VERIFICATION_REQUEST_NOT_FOUND`: no ledger record of a managed LLM request
  with that id exists in the tenant, or the page of records is incomplete and
  does not prove success.
- `VERIFICATION_REQUEST_TOO_OLD`: the only matching records finished more than
  15 minutes ago. Send a new request. A record dated more than one minute after
  the check is not accepted either.

No usage ledger configured answers `503 VERIFICATION_UNAVAILABLE`.

A ledger record that matches the request id but has a different client id or
access point, or did not succeed, is stored as `failed` with reason
`wrong_client`, `wrong_access_point` or `request_not_successful` respectively.
A token with no `azp`, or an `azp` other than the registration id, therefore
fails with `wrong_client`.

### Stored state

- The result is stored as resource kind `client-verification`, tenant scoped,
  with the registration id as its id. It holds the status, reason, check time,
  request id, both revisions and the access point id. It holds no token and no
  ledger record.
- The latest result wins. A later failure replaces an earlier success.
- The state is shared by replicas to the same degree as other `resources.Store`
  records.
- `aiplex export` does not include these records. They are derived state.
- Deleting a registration does not delete its verification record. The record
  cannot match again, because revisions are not reused.

### Client identity is attribution

The ledger's client id is the `azp` claim of the verified token, copied as is.
AIPlex does not limit it to registered clients, so the API compares it with the
registration id. A public OAuth client id is attribution, not a security
boundary: any caller that holds a token for that client can send its `azp`. Do
not treat a verification as proof of which program holds the token.

### Not validated

Verification has not been validated against a live identity provider or a real
client. The tests use mock upstreams and an in-memory ledger.

## Client contracts

An Anthropic Messages destination can expose an installed native Messages
operation or explicit Vertex rawPredict operations. The native operation keeps
its body/path/headers; Vertex translation validates the original JSON before
re-encoding it. Protocol compatibility checks include transport, action and
resource ownership semantics, not just an operation name.

Console plan/save responses stay bound to their original review/editor intent.
A late result cannot replace a newer plan or reopen a discarded editor. Completed
mutations still refresh the saved registration inventory.

| Profile | Direct Google Cloud | Gateway |
|---|---|---|
| Antigravity App/CLI | ADC or enterprise workforce sign-in | `google-genai`, `google-businessaicode`, `google-cloudcode-pa`, or `openai-chat-completions` (`gateway-key` or `delegated-oauth`) |
| Antigravity ACP | ADC; interactive workforce sign-in is not rendered | `google-genai`, `google-businessaicode`, or `google-cloudcode-pa` (`gateway-key` or `delegated-oauth`) |
| Antigravity Web (`antigravity-web`) | Hosted `antigravity.google` interactive Google Workspace sign-in (no native `gateway.enabled`) | `managed-egress` (Chrome/Edge SWP PAC + `AllowedDomainsForApps`) or `gateway-bridge` (MV3 companion extension targeting CORS-enabled `/ap/{id}`) |
| Codex | Built-in `gcp` provider, project/location, optional ADC file | Responses-compatible endpoint |
| Claude Code | Vertex provider configuration with ADC | Anthropic Messages, Vertex rawPredict, or native Claude apps gateway |
| Gemini CLI | Not offered | Google GenAI, gateway key only |
| Claude Desktop | Native Claude apps gateway bootstrap | Native gateway only |

Codex's GCP provider and custom authentication are documented in
[official OpenAI configuration docs](https://learn.chatgpt.com/docs/config-file/config-advanced).
A configurable model name does not prove launch availability or project access.
Product availability announcements do not change behaviour: only the documented, configured operations are used.

Antigravity Enterprise Gateway replaces normal Google sign-in. Google's
documented service-account gateway deployment uses consumption billing rather
than included seat quotas. AIPlex can translate GenAI generation to configured
Business AI Code (`google-businessaicode`) or Cloud Code PA (`google-cloudcode-pa`,
which maps to Antigravity `wireProtocol: "genai"` in rendered gateway settings)
upstreams, and supports `auth_mode: "delegated-oauth"` (`credential_ref` naming
a tenant `OAuthProfile` authorized with `aiplex identity authorize <profile-id>`,
requiring no GCP WIF). Neither implementation establishes upstream seat entitlement
or billing treatment. Plans identify attribution and streaming requirements without
claiming live qualification. See [gateway deployment](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/deploy-enterprise-gateway).

Direct Antigravity plans leave native Google authentication and requests outside
AIPlex. They list `businessaicode.googleapis.com`, `cloudcode-pa.googleapis.com`
and enterprise discovery dependencies separately from the model host. ADC plans
emit the selected `GOOGLE_CLOUD_LOCATION`; no native BAIC endpoint override is
invented. Standard corporate proxy variables, trusted certificates and enforced
egress are a separate deployment path. A gateway API key or a local AIPlex token
proxy is not an IAP credential. See the [environment and authentication matrix](harness-onboarding.md#environment-variables-and-authentication)
for source dates, minimum gateway versions, IDE exceptions and live-test limits.

### Antigravity Web (`antigravity-web`) and browser access-point CORS

Because hosted `antigravity.google` uses interactive Google Workspace sign-in and
exposes no native `gateway.enabled` switch, the `antigravity-web` profile
(`surface: "web"`, protocols `google-businessaicode`, `google-cloudcode-pa`,
`google-genai`) emits `chrome/managed-policy.json` with zero secrets for two
browser integration modes:

- **`managed-egress`** (`auth_mode: "oidc"`). Configures Chrome/Edge
  `AllowedDomainsForApps`, `ProxyMode: "pac_script"`, and `ProxyPacUrl` pointing
  to an enterprise forward proxy / Secure Web Proxy (SWP) that preserves native
  Google Workspace sign-in and Workspace connectors while calling
  [`POST /api/v1/egress/evaluate`](enforced-egress.md#egress-callouts-evaluate-and-settle).
- **`gateway-bridge`** (`auth_mode: "oidc"` or `"gateway-key"`). Configures the
  zero-secret Manifest V3 companion extension (`integrations/chrome-enterprise/`)
  to call a browser-enabled AIPlex access point (`/ap/{id}`). Companion policy
  storage alone does not inspect raw browser network traffic; unproxied egress
  control still requires SWP and network policy ([enforced egress](enforced-egress.md)).

To allow managed browser callers onto `/ap/{apid}/...` without exposing wildcard
CORS, set `AccessPoint.browser_policy` on the access point (`internal/api/access_point.go`):

- `allowed_origins` — up to 64 exact `https://` origins or literal loopback
  `http://` origins (`127.0.0.1`, `localhost`, `[::1]`; no wildcards, userinfo,
  paths, queries, or fragments).
- `allow_credentials`, `max_age_seconds` (`0..86400`, default `3600`).

`AccessPointBrowserPreflight` runs at the router root before global middleware for
`OPTIONS /ap/{apid}/...` when `browser_policy` is set (returning `204` with
`Vary: Origin` and echoed origin or `403 ORIGIN_NOT_ALLOWED`), while
`accessPointBrowserCORS` enforces the same origin allowlist on non-`OPTIONS`
requests without bypassing authentication, admission, quota, or ledger recording.
For local browser testing via loopback, `aiplex auth token-proxy` accepts repeatable
`--cors-origin` flags with strict `Origin` and `Sec-Fetch-Site: cross-site` CSRF
enforcement ([harness onboarding](harness-onboarding.md#aiplex-credentials-loopback-and-iap)).
Access-point connect snippets (`GET /api/v1/overview/access-points/{id}/connect`)
also emit `cloudcodepa` and OpenAI/FIM `completions` snippets where exposed on the access point.

Claude Code's generic gateway [protocol guide](https://code.claude.com/docs/en/llm-gateway-protocol)
requires provider-native paths, streaming events and beta/version headers.
[Claude apps gateway](https://code.claude.com/docs/en/claude-apps-gateway) has its
own sign-in and bootstrap protocol. CLI managed login settings and Desktop's
`bootstrapUrl` are rendered separately. Browser sign-in is required; unattended
CI should use provider credentials directly.

## Shared configuration for connect

The Claude Code (Anthropic Messages gateway), Gemini CLI and Codex Responses
gateway fragments are rendered by `pkg/harnessfragment`, the same code
`aiplex connect --write` uses to edit those files. Claude Code and Gemini CLI
tests compare the fragment bytes. Codex tests compare parsed provider and
authentication settings because the writer preserves existing comments and
adds managed blocks. The fragment package has no other repository dependencies.
Antigravity and Claude Desktop fragments remain outside this guarantee.

The writer selects a trusted planner from `internal/harness`'s target registry;
discovery, API client selection and execution use that same entry. A writable
target is distinct from a ClientPlex registration profile: Branchyard has a
writer without a registration, and print-only profiles acquire no filesystem
access merely by appearing in profile discovery.

- **Codex gateway.** One structured TOML fragment defines the Responses provider,
  its owned paths and exactly one authentication source. Gateway-key mode writes
  `env_key` and `requires_openai_auth = false`. Token-helper mode writes only the
  provider's `auth` table, with distinct quoted command/argument strings,
  `timeout_ms` defaulting to 5000 and `refresh_interval_ms` defaulting to 0. An
  explicit registration timing value is retained. Existing `connect --write`
  helper blocks gain those timing values and drop `requires_openai_auth` on the
  next reviewed write; credentials are never executed or resolved by rendering.
  A print-only plan retains `web_search = "disabled"`; the workstation writer
  leaves the user's web-search setting unowned. The provider display label names
  the access point in a local write and the gateway in a registration plan.
  Direct Google Cloud mode retains its separate `gcp` provider, project/location
  and optional ADC file; no gateway settings are introduced into that mode.
- **Claude Code token helper.** `auth_mode: token-helper` is accepted for the
  Messages protocol and renders `apiKeyHelper` as one POSIX-quoted command line
  built from `token_helper.command` (an absolute path) and `args`. The plan
  carries no `ANTHROPIC_AUTH_TOKEN` binding, because that variable would take
  precedence over the helper. `apiKeyHelper` has no timeout or refresh setting,
  and the helper supplies the credential, so `timeout_ms`, `refresh_interval_ms`
  and `credential_ref` are refused for this combination rather than ignored.
  `aiplex` or the helper executable must exist on the workstation; ClientPlex
  does not run or check it. The Vertex rawPredict protocol does not use a
  helper and refuses `token-helper`.
- **Gemini CLI.** Gateway mode with Google GenAI and a gateway key. The plan has
  the `~/.gemini/settings.json` fragment (API-key auth method and model name),
  the `GOOGLE_GEMINI_BASE_URL` environment line, and a credential binding from
  `credential_ref` to `GEMINI_API_KEY`. When `credential_env` names another
  variable, the plan adds a `workstation shell` line copying it into
  `GEMINI_API_KEY`, because Gemini CLI reads only that one. Only
  `auth_mode: gateway-key` is accepted; every other value is refused with a
  message naming `auth_mode` (tested for every value). Gemini CLI has no credential helper setting, so
  `token-helper` is refused with that reason. `managed` is refused because
  nothing is rendered for it. The settings fragment was observed working with
  Gemini CLI 0.67 through `connect --write`; a ClientPlex plan has not been
  validated against a running client.
- **`platform` is removed.** It was validated and never read: `connect --write`
  does not vary what it writes by operating system, and plan targets are
  display paths. A registration stored with `platform` still reads, lists and
  plans (the stored value is ignored). A PUT whose body carries `platform` is
  refused with `400 INVALID_REGISTRATION` and a message saying it is no longer a
  registration field and must be removed (every other unknown member keeps the
  decoder's generic message), so a document read back from the API must drop
  `platform` before it is written again; the replacement then no longer holds
  it. This holds for the in-memory store and
  for Firestore, which keep the registration as an opaque JSON string; it was
  tested against the in-memory store only.
- **No field is accepted and then silently dropped.** One rule applies to every
  profile, for the Antigravity profiles too:
  - A field the plan uses is accepted (for example `managed` moves the Claude
    Code and Antigravity settings fragment to the managed-settings target, and
    in Claude Code's native apps-gateway mode it also adds
    `parentSettingsBehavior: merge` and drops the user-file version
    requirement).
  - A field that promises control over the client, where the plan would not
    deliver it and nothing else enforces it, is refused when written (`400`,
    naming every refused field and what to remove), and a stored record that carries it
    reads but gets no plan (`409`, the same message): `allowed_models` in direct
    mode, because the client calls Google Cloud itself and no gateway restricts
    its models, and `managed` for Codex, Gemini CLI and Antigravity direct mode,
    which have no managed configuration the plan renders.
  - Any other field with no effect in that profile and mode is accepted and
    named in one plan warning each: for example `project_id` and `location` on a
    non-Vertex gateway, `credential_env` and `credential_ref` in direct mode,
    `model_id` and the credential and project fields in the native apps-gateway
    mode, `credential_env` on a Codex token helper. A registration valid when
    stored therefore keeps its plan.
  - `managed` on Claude Desktop and Antigravity ACP is accepted without a
    warning: their plans are already the managed configuration.
  - The Gemini CLI profile and the Claude Code token helper are new, so no
    stored registration can carry their unused fields; those stay strict
    (`project_id`, `location`, and for the Claude Code helper `credential_env`
    and `credential_ref`).
- **`destination_ref` can target an access point directly.** `ResolveDestination` checks `model-surface`, `client-destination`, and `access-point` records in the caller's tenant. An access point resolves to `https://<public-url>/ap/<id>` with its aggregated served protocols and declared model aliases. Collisions where the same ID exists across more than one of those three resource kinds fail closed as ambiguous.
- **`allowed_models` is not enforced by the client configuration.** In a gateway
  mode it is only checked against the destination's declared model ids when the
  registration is saved or planned, and the plan says so. What the client may
  actually use is decided by the destination's own model list and [access policies](access-policies.md):
  an Aiplex access point checks tenant, access-point, and model-surface
  `access-policy` rules (`403 ACCESS_POLICY_DENIED`, `503 ACCESS_POLICY_UNAVAILABLE`)
  and answers `404 MODEL_NOT_FOUND` for a model outside its list
  (`internal/api/access_point_models.go`, the unknown-model branch after the
  lookup in `ap.Models`), and a model surface refuses one outside its allowlist
  (`pkg/modelapi/gateway.go`, `allowedModel`, `403 model is not allowed`). A
  destination that is some other gateway decides for itself; Aiplex cannot say.
  The registration's list is read nowhere at request time
  (`internal/api/access_point_caller.go` only looks the registration up to
  attribute the client). Antigravity renders the list into the client's model
  list, so it is used there; `clientplex.ProjectAntigravityModels` (or
  `aiplex policies project --format antigravity`) derives that list directly
  from an access point's per-group `access-policy` evaluation and emits warnings
  when conditional request-time rules cannot be rendered statically. The Overview
  connect page does not pass the list for the other profiles, so its notes do not
  carry the warning.
- **`credential_env`.** For Claude Code, Gemini CLI and Antigravity gateway mode
  it is where the launcher already holds the credential. Those clients read one
  fixed variable, so when the names differ the plan binds `credential_ref` to
  `credential_env` and adds a `workstation shell` line that copies it into
  `ANTHROPIC_AUTH_TOKEN`, `GEMINI_API_KEY` or `AGY_LLM_GATEWAY_API_KEY`, the same step `aiplex connect` prints. A launcher that
  follows the binding and runs the line ends up with the credential.
- **Upgrade.** Stored registrations are not rewritten and always read. Their
  plans gain the warnings above; one that carries `allowed_models` in direct
  mode, or `managed` where it is refused, returns `409 CLIENT_PLAN_UNAVAILABLE`
  until the field is removed with a `PUT` at the current revision. A document
  read back from the API that still holds `platform` must drop that member
  first; the `400` says so.

Boundaries are unchanged: ClientPlex writes no workstation files, installs
nothing, issues no credentials and never runs a helper. A plan is
`configured-unverified` unless a matching client verification exists (see
[Verify a client](#verify-a-client)), and plans hold references, never secret
values.

## Claude apps gateway server artifacts

A native gateway registration can include a complete `gateway_server` spec.
`RenderClaudeGateway` then renders `gateway.yaml`, the command arguments, secret
bindings and network requirements for the separately supplied Claude binary.
`ProjectClaudeGatewayPolicies` (and `aiplex policies project --format claude-gateway`)
converts per-group `access-policy` projections (`[]accesspolicy.GroupProjection`)
into deterministic `GroupModelRule` entries—merging groups with identical allowed
model sets and warning on conditional CEL/request-time rules or groups with zero
allowed models. `POST /api/v1/clients/registrations/{id}/plan` (via optional
`group`, `groups`, `access_point_id`, and `desktop` request body fields;
`PlanClientConnectionForGroups` in Go) and `aiplex mdm export --group` /
`POST /api/v1/integrations/mdm/render` project these group policies automatically
for Antigravity (`models.list`), Branchyard (`allow`), and Claude Apps Gateway
server artifacts while refusing denied explicit `model_id` / `default_model` values
fail-closed (`409` / `400`).
The renderer requires a pinned corporate OIDC issuer, group claim and scopes,
distinct environment references for secrets, a private ingress allowlist,
PostgreSQL hostname, explicit model mappings, group rules and HTTPS OTLP collector.
The Vertex upstream uses ADC. Metrics are enabled; logs/traces require explicit
opt-in. Partial configurations produce errors rather than runnable-looking YAML.

The server artifact follows [Anthropic's gateway config](https://code.claude.com/docs/en/claude-apps-gateway-config)
and [Google Cloud deployment example](https://code.claude.com/docs/en/claude-apps-gateway-on-gcp).
Aiplex does not distribute the licensed binary or emulate its sign-in service.
Actual installed-version schema, group matching, IAM and model access must be
verified before deployment. Google Workspace ID tokens do not carry groups;
organizations must supply a reviewed directory integration when using that IdP.

