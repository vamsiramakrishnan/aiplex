# IdentityPlex

IdentityPlex (`Name: "identity"`, CLI `aiplex identity`, Console `/identity`) is AIPlex's shared identity module. It unifies inbound caller identity resolution, user and agent identity federation, authoritative directory group lookup, public OIDC login discovery, delegated per-user OAuth 2.0 (PKCE S256) session brokering, and native cloud agent governance (`pkg/identityplex/`, `internal/api/identityplex.go`, `internal/connections/delegated_oauth.go`). Like ClientPlex and QuotaPlex, `identity` is a cross-cutting capability module rather than a workload plane (`llmplex`, `mcplex`, `a2aplex`, `skillsplex`).

`Module.Descriptor()` registers version `1.0.0`, API prefixes `/api/v1/identity` and `/api/v1/iam/native`, and capabilities `identity.resolve`, `identity.federation.user`, `identity.federation.agent`, `identity.membership.directory`, `identity.oauth.delegated`, `identity.login.discovery`, and `identity.governance`.

## Why AIPlex does not require Google Cloud WIF

AIPlex does **not** require Google Cloud Workforce Identity Federation (WIF STS / `google-workforce-pool` / `gcp-wif-sts`) to authenticate people, enforce group policies, or forward per-user credentials to Google Workspace or other downstream connectors:

- **Inbound authentication.** Verify human callers directly via standard OIDC/JWT providers (`google-workspace`, `entra-id`, `okta`, `oidc`), Google Cloud IAP assertions (`google-iap`), or static/dev tokens. See [user identity federation](user-identity-federation.md).
- **Group authorization.** Query Google Cloud Identity transitive groups using a `gcp-adc` or `gcp-sa-impersonation` identity profile (or consume token claims / `membership-authority`) rather than requiring WIF pools.
- **Per-user Workspace OAuth forwarding.** Use the plane-agnostic `delegated-oauth` broker so downstream tool connections, A2A agents, and model surfaces carry the signed-in user's own OAuth access token (for example, to preserve Workspace connectors) alongside Cloud Identity group checks without converting workforce users into WIF STS subjects.

Use `google-workforce-pool` and `gcp-wif-sts` only when an upstream Google Cloud resource specifically requires STS token exchange against an IAM Workforce Pool.

## Supported identity shapes

`pkg/identityplex/types.go` models inbound and brokered caller shapes under canonical `IdentityShape` identifiers:

| Identity shape | Typical preset / source | Notes |
| --- | --- | --- |
| `google_workspace` | `google-workspace` | Google Workspace OIDC ID tokens; no group claim in token, pairs with `google-cloud-identity` directory or `membership-authority`. |
| `google_workforce_wif` | `google-workforce-pool` | Google Cloud Workforce Pool tokens (`gcp-wif-sts` outbound exchange when needed). |
| `entra_id` | `entra-id` | Microsoft Entra ID JWTs (`sub` or `oid`) and optional `entra-graph` directory lookups. |
| `okta` | `okta` | Okta OIDC JWTs and `okta` directory API lookups. |
| `oidc_jwt` | `oidc` | Generic HTTPS OIDC JWT issuers (`sub` or `oid` via `subject_claim`). |
| `iap_assertion` | `google-iap` | Signed `X-Goog-Iap-Jwt-Assertion` assertions (`ES256`) verified against Google IAP JWKS and access levels. |
| `workload_spiffe` | Agent identity bindings | SPIFFE / workload JWT federation for autonomous or delegated `actor` identities (`agent-identity`). |
| `delegated_oauth_session` | `OAuthProfile` (`delegated-oauth`) | Per-user PKCE S256 OAuth session brokered server-side and sealed in Secret Manager (`WithDelegatedPrincipal`). |
| `api_key_token` | Static / Hydra / dev bearer tokens | Static operator/CLI bearer credentials and Hydra device-flow tokens. |

## Multi-label Google Cloud Identity Groups and `gcp-sa-impersonation`

For `google-workspace` and `google-iap` providers (or any `google-cloud-identity` directory configuration), Google ID tokens do not carry groups. AIPlex resolves transitive group membership on demand through `pkg/directory/google.go` (`memberships:searchTransitiveGroups`, `pageSize=1000`, capped at `maxGroups=1024`, and `maxGroups*4` raw results prior to deduplication):

- **Directory credentials (`gcp-adc` or `gcp-sa-impersonation`).** `userDirectories` (`internal/apiserver/user_federation.go`) accepts both `gcp-adc` and `gcp-sa-impersonation` identity profiles named by `directory.credential.identity_ref`. Outbound token acquisition validates the target host against the connection's `allowed_origins` (`CheckDestination`). `delegated-oauth` profiles are rejected for server-side directory queries.
- **Multi-label filtering (`directory.group_labels`).** Accepts one or more allowlisted Cloud Identity group labels:
  - `cloudidentity.googleapis.com/groups.discussion_forum` (the default when `group_labels` is omitted)
  - `cloudidentity.googleapis.com/groups.security`
  - `cloudidentity.googleapis.com/groups.dynamic`
  Unknown labels or malformed values fail closed at validation time. When multiple labels are supplied, AIPlex builds a bounded CEL filter (`member_key_id == '<email>' && ('...' in labels || ...)`) and deduplicates group IDs across matching labels.
- **Fail-closed membership broker.** `MembershipBroker` (`pkg/identityplex/membership_broker.go`) wraps `membership.Authority` and an optional process-local cache (default TTL 1m, maximum TTL/MaxAge 5m, max 1024 subjects per provider). Missing, expired, overage, or failed directory views are treated as unavailable—never empty—so group-gated access policies and role bindings deny closed.

## Public login discovery and OAuth profiles

### `GET /.well-known/aiplex-auth`

`IdentityPlexHandler` mounts `GET /.well-known/aiplex-auth` at the server root as a `RoutePublic` tenant-scoped discovery endpoint (`Cache-Control: no-store`).

- **Tenant resolution.** Accepts an explicit `?tenant=<id>` query parameter or falls back to the deployment's `DefaultTenant` (`AIPLEX_TENANT_ID`, or `"development"` when dev mode is enabled). Outside development mode, a request with neither `?tenant=` nor a configured default tenant returns `400`.
- **Merged discovery payload (`LoginDiscovery`).** Combines enabled `userfederation.Provider` records whose `login.enabled` flag is `true` with tenant `OAuthProfile` records (`token_use: "delegated_oauth"`, `shape: "delegated_oauth_session"`), alongside `hydra_enabled` and `device_endpoint` metadata.
- **Zero secrets exposed.** `LoginProviderMethod` exposes only public OAuth metadata (`provider_id`, `display_name`, `preset`, `shape`, `issuer`, `authorization_endpoint`, `token_endpoint`, `device_authorization_endpoint`, `client_id`, `scopes`, `token_use`, `pkce_required`, `hosted_domain`). `client_secret_ref`, signing keys, and tokens never appear.

Do not confuse `GET /.well-known/aiplex-auth` (public client login discovery) with `POST /api/v1/identity/discover` (`RouteOperator`, handled by `IntegrationsHandler` in `internal/api/integrations_api.go`), which performs SSRF-guarded OIDC discovery and emits reviewable WIF/federation IaC snippets.

### OAuth profiles (`/api/v1/identity/oauth-profiles`)

Tenant `OAuthProfile` resources (`kind: "identity-oauth-profile"`, `pkg/identityplex/oauth_broker.go`) declare OAuth 2.0 client configurations for delegated user authorization:

| Route | Access | Purpose |
| --- | --- | --- |
| `GET /api/v1/identity/oauth-profiles` | admin, deployer (`RouteOperator`) | List saved OAuth profiles in the verified tenant. |
| `GET /api/v1/identity/oauth-profiles/{id}` | admin, deployer (`RouteOperator`) | Fetch one OAuth profile with its `ETag` revision. |
| `PUT /api/v1/identity/oauth-profiles/{id}` | admin (`RouteAdmin`) | Create (`If-Match: 0`) or replace at current `If-Match` revision (`DisallowUnknownFields`, max 64 KiB body). |
| `DELETE /api/v1/identity/oauth-profiles/{id}` | admin (`RouteAdmin`) | Delete at non-zero `If-Match` revision (`428 REVISION_REQUIRED` if `If-Match: 0` or omitted). |

A saved profile that the server refuses to use stays visible, so that you can replace or delete it. An example is a profile with an `http://127.0.0.1` endpoint that was saved in development mode. Authorization, callback, status and sign-out answer `409 OAUTH_PROFILE_INVALID` for it.

Validation enforces presets `google-workspace` (auto-populating Google OAuth endpoints, and setting `access_type=offline` + `prompt=consent` when `access_type_offline: true`) or `oidc`, requires `pkce_required: true`, caps `scopes` at 64 entries, and validates `redirect_uris` (1..32 exact `https://` URIs or literal loopback `http://127.0.0.1` / `localhost` / `[::1]` URIs). Secret values are rejected; only `client_secret_ref` is stored.

## Plane-agnostic `delegated-oauth` PKCE S256 broker

`OAuthBroker` (`pkg/identityplex/oauth_broker.go`) and `internal/connections/delegated_oauth.go` implement a server-side PKCE S256 OAuth broker usable across **any** AIPlex plane (MCP tools, A2A agents, and LLMPlex model surfaces) when an outbound connection identity uses `type: "delegated-oauth"` and `oauth_profile_ref`:

1. **Authorization initiation (`POST /api/v1/identity/oauth-profiles/{id}/authorize`).** Authenticated callers (`RouteAuthenticated`) request an authorization URL (`Referrer-Policy: no-referrer`). The server generates a fresh PKCE S256 code verifier (retained exclusively server-side, never returned to the client) and records a cryptographic state nonce in `ResourcePendingStateStore` (backed by `resources.Store` under kind `identity-oauth-pending-state` and platform tenant `_platform`, keyed by SHA-256 `PendingStateResourceID` digest so raw state tokens are never stored as resource IDs, CAS `Put(..., 0)` + single-use revision-checked `Delete` with constant-time digest check; default TTL 10m, FIFO bounded at 4096 entries; falls back to process-local `PendingStateStore` only when no store is wired) bound to `(state, tenant, principal, profile_id)`.
2. **Callback exchange (`POST /api/v1/identity/oauth-profiles/{id}/callback`).** Consumes the pending state once (`subtle.ConstantTimeCompare` on state and exact tenant/principal/profile verification; replay fails closed), validates the redirect URI against the profile's allowlist, exchanges the authorization code directly with the provider's `token_endpoint` without following HTTP redirects (response body capped at 1 MiB), stores a `SealedSessionEnvelope` (v1) in the [secret of the session](gcp-permissions.md#secret-of-a-user) in Secret Manager (`aiplex-oauth-session-<sha256>`, `SecretManagerSessionStore`), and names the stored version in the [session record](#session-record). If the session cannot be stored, the answer is `502 OAUTH_CALLBACK_FAILED` with `details.reason` and `details.authorize_path`. The code is spent by then, so the user starts again.
3. **Status and sign-out (`GET /api/v1/identity/oauth-profiles/{id}/status`, `DELETE /api/v1/identity/oauth-profiles/{id}/session`).** Callers inspect whether an active delegated session exists, or end it. When there is none, the status gives the `reason` ([list](#recover-a-delegated-session)). A sign-out first ends the session in the session record, which stops every replica. It then asks the provider's RFC 7009 `revocation_endpoint`, when the profile has one, to revoke the grant, and destroys the secret versions that hold it. A deletion marker stays in the secret. `502 OAUTH_REVOKE_FAILED` means that a step is missing: [repeat the request](#finish-a-sign-out).
4. **Outbound forwarding.** `outboundTokenContextWithTenant` attaches the verified tenant and principal, including when the caller used a Google Cloud IAP assertion. A token in use is refreshed [before it expires](#access-tokens). A call that finds a token with less than 60 seconds left refreshes it first. Concurrent requests for the same session and profile on one broker share the refresh, including any error. A cancelled caller returns immediately. The broker finishes a pending rotation so a disconnect cannot discard a new refresh token. After a failed refresh it [leaves the provider alone](#access-tokens) for a while.
5. **Consent challenge.** When only the user can repair the session, dispatch stops. AIPlex returns `401 DELEGATED_OAUTH_REQUIRED`, `Cache-Control: no-store` and a `WWW-Authenticate: Bearer` challenge with the profile and authorization path. Access points also set `X-Aiplex-Error-Code: DELEGATED_OAUTH_REQUIRED`, include recovery instructions in the client's native error message, and attach `details.reason` ([list](#recover-a-delegated-session)) and `details.authorize_path` in the structured error payload (including `google.rpc.ErrorInfo.metadata` on Google/BAIC/Vertex protocols). `/ap/{id}/mcp` answers with HTTP 200 and puts them into the JSON-RPC `error.data` as `detail_reason` and `authorize_path`. A live WebSocket session closes with 1008 and the text `DELEGATED_OAUTH_REQUIRED`; the status route has the reason.
6. **Temporary failure.** A session that cannot be used for now is not a reason to sign in again. AIPlex returns `503 CREDENTIAL_UNAVAILABLE` with `details.reason` and `Retry-After`, and a live session closes with 1013 and the text `CREDENTIAL_UNAVAILABLE`.

### Recover a delegated session

`401 DELEGATED_OAUTH_REQUIRED` means that the user has to sign in again. For profile `google-ws`, run `aiplex identity authorize google-ws`. API clients can POST the registered `redirect_uri` to the challenge's `authorize_path` and open the returned authorization URL. Every call on every replica, and the status route, give the same reason until then.

| `details.reason` | Cause |
| --- | --- |
| `session_required` | There is no session, or it expired and has no refresh token. Or its secret was deleted, or the profile names another issuer now. Or the secret or the [session record](#session-record) cannot be used, because it is damaged, comes from a later release or belongs to another project (log event `oauth_session_unreadable`). |
| `signed_out` | The user signed out. |
| `invalid_rapt` | The provider answered HTTP 400 or 401 with `error=invalid_grant` and `error_subtype=invalid_rapt`: an administrator's session policy requires a new sign-in. Check the [Google Cloud session control policy](https://developers.google.com/identity/protocols/oauth2#expiration) if this recurs. |
| `invalid_grant` | The provider answered HTTP 400 or 401 with another `invalid_grant`. |
| `session_storage_policy_mismatch` | The session is stored outside `AIPLEX_OAUTH_SESSION_LOCATION` or `AIPLEX_OAUTH_SESSION_KMS_KEY`. The next sign-in stores a new session in the right place. If the setting is wrong, correct it instead: nothing was destroyed and the sessions work again. The log event `oauth_session_policy_mismatch` names the secret and both storages. |
| `principal_required` | The request has no verified user whose session could be used. Signing in does not change that. |

`503 CREDENTIAL_UNAVAILABLE` with one of these reasons keeps the session. The user does not have to sign in, unless a new refresh token [was lost](#one-refresh-at-a-time). `Retry-After` is 10 seconds, or for `token_refresh_failed` the time until this replica asks the provider again.

| `details.reason` | Cause | What to do |
| --- | --- | --- |
| `token_refresh_failed` | The provider answered `invalid_client`, HTTP 429 or something unreadable, or did not answer in time. Or the client secret of the profile could not be read. Or another replica has [begun the refresh](#one-refresh-at-a-time) and not finished it. | The log event `oauth_token_refresh_failed` has the cause. Check the OAuth client configuration, its secret and provider health. |
| `session_storage_unavailable` | The resource store or Secret Manager failed, the KMS key of the stored version is disabled, or a refused grant could not be recorded. Or another replica has refreshed the session and [cannot store the result](#one-refresh-at-a-time) yet. | Look for the log event `oauth_session_storage_error` on every replica. It has the phase, and the secret with the gRPC code or the error of the resource store. Do not restart a replica while its gauge `aiplex_oauth_sessions_not_stored` is [above 0](#one-refresh-at-a-time). |
| `session_storage_rate_limited` | Secret Manager answered `RESOURCE_EXHAUSTED`, also when AIPlex repeated the request. | Compare the load with the [Secret Manager quotas](gcp-permissions.md#version-cleanup-and-offboarding). |
| `session_cleanup_pending` | A replaced secret version cannot be destroyed, so the grant is not exchanged. A token stays in use until 60 seconds before it expires. | Look for the log event `oauth_session_cleanup_failed`. It has the secret and the gRPC code. Check the permission `secretmanager.versions.destroy`. If the secret is in a location that does not work any more, [delete it](gcp-permissions.md#delegated-oauth-session-storage). |

AIPlex omits provider descriptions and unknown error subtypes from the challenge.

### Finish a sign-out

The sign-out route and `aiplex identity revoke` succeed when no replica uses the session any more, the provider has revoked the grant and Secret Manager does not hold it any more. `502 OAUTH_REVOKE_FAILED` says what is missing. Repeat the request: it continues where the last one stopped. The log event `oauth_revoke_failed` has the cause, for example the HTTP status of the provider, or the phase and the gRPC code of a failed storage request. For the phase `record`, the log event `oauth_session_storage_error` has the error of the resource store.

| Message | What is true |
| --- | --- |
| "the sign-out could not be recorded, so the session may still be in use" | The resource store did not confirm the change. Calls may go on with the session. |
| "signed out in AIPlex, but the provider has not revoked the grant yet" | No new call uses the session. Its grant stays in Secret Manager, because the provider needs the refresh token for the revocation. The provider refused or did not answer, Secret Manager could not be read, or a [refresh](#one-refresh-at-a-time) has not finished. In the last case wait for a minute, or until Secret Manager takes writes again. |
| "signed out in AIPlex, but the stored grant has not been removed yet" | No new call uses the session. The provider has revoked the grant, if the profile has a `revocation_endpoint`. |

A provider can refuse every time. And AIPlex sends no grant to a provider that did not issue it, for example after the `issuer` of the profile has changed. The grant then stays until

- the user signs in again, which replaces it, or
- an administrator removes `revocation_endpoint` from the profile, and the user repeats the sign-out, or
- [`reconcile-sessions --apply`](gcp-permissions.md#reconcile-older-delegated-sessions) destroys it. An hour after the sign-out the command takes the grant for a replaced version. This does not work for a session that is stored outside the configured location or key. [Delete its secret](gcp-permissions.md#delegated-oauth-session-storage) instead.

AIPlex does not revoke the grant in any of these cases. Remove it at the provider.

### Session record

For each session the resource store holds a session record (kind `identity-oauth-session`, platform tenant `_platform`). It names the exact secret version in use and where that version is stored, or the reason why the session ended. After a sign-out it names the grant that the provider still has to revoke. It holds no token and no user name. A replica reads the record before every use of a token, and changes it only at the revision it has read.

Once a sign-out or a new sign-in has returned, or a refused grant is recorded, no replica starts a call with the old session. The limits of this guarantee are:

- Calls, streams and live sessions that already have their access token go on. The provider decides how long it accepts that token.
- A change made outside AIPlex, such as a secret deleted by an administrator, is noticed within `AIPLEX_OAUTH_SESSION_CACHE_TTL`.
- A 2.2.0 replica does not read the record ([upgrade](compatibility.md#delegated-oauth-sessions)).

When the resource store refuses the read, delegated calls get `503`.

### Access tokens

Secret Manager stores the grant. A refresh that changes only the access token, its expiry or the ID token (such as Google's `openid` scope) stays in the memory of the replica and writes no secret version. A changed refresh token or changed scopes are stored first. If that fails, the replica uses the new token all the same and [keeps the grant](#one-refresh-at-a-time) until the store takes it.

Each replica keeps up to 4,096 access tokens and 8 MiB of token data, and evicts the least recently used first. `AIPLEX_OAUTH_SESSION_CACHE_TTL` (default `5m`, max `5m`) is how long it uses a token without reading the secret again; `0` reads the secret for every call. When an upstream answers `401`, the next call refreshes the token, once for each token. AIPlex does not repeat the refused call. An upstream `403` changes nothing, because it says that the token is valid.

A token that a call has used is refreshed in the background, 6 to 11 minutes before it expires if it lives for an hour, so that calls do not wait for the provider. A token that no call has used is left alone. If a call uses it after that time, the refresh starts then. A replica runs at most 16 of these refreshes at a time. A failed one keeps the current token and is tried again. A refused one ends the session on every replica.

After a failed refresh the replica does not ask the provider again for this session until the provider's `Retry-After` has passed, up to a minute, or for 5 seconds if there is none. A token with more than 60 seconds left stays in use. Without one, calls get `503` with `token_refresh_failed` at once. Each replica and each session has its own pause, so a provider that throttles the whole client still gets one request for each of them.

Replicas do not share access tokens, because that would store them outside Secret Manager. The first call of a user on each replica, also after a restart, can therefore wait for a refresh. Allow for this provider traffic when sizing replicas.

### One refresh at a time

Some providers replace the refresh token on every use, and end the whole grant when they see a used one again ([RFC 9700](https://www.rfc-editor.org/rfc/rfc9700.html#section-4.14.2)). A replica therefore claims the exchange of a refresh token in the session record, and the other replicas wait for its result. When the last exchange for a profile returned the same refresh token, as Google does, a replica asks without a claim. Two exchanges at once do no harm then.

A sign-in that completes during a refresh wins, and the result of the refresh is discarded. A sign-out takes effect at once. It then waits up to 15 seconds for the refresh, because the refresh token that comes out of it is the one that the provider has to revoke. If the user signs in again during this wait, the new session stays. The sign-out then succeeds, but the provider is not told about the old grant.

These cases remain:

- **A replica is killed during the exchange.** Its claim ends after a minute. Until then a call that needs a new access token waits for up to 30 seconds and can get `503` with `token_refresh_failed`, and a sign-out can answer `502`. If the provider had replaced the refresh token already, the new one is lost, and the user has to sign in again. The same is true when the provider's answer does not arrive.
- **The new refresh token cannot be stored** after the exchange. The replica then has the only copy. It keeps the grant in memory, renews its claim and tries again every 10 seconds, with up to 16 sessions at a time. Its own calls go on with the new access token until that expires. Other replicas answer `503` with `token_refresh_failed` when they need a new one, and a sign-out answers `502`. The grant is lost if the replica crashes or is killed first. A replica that shuts down [tries once more](production-qualification.md#graceful-shutdown-and-drain). The grant can also be lost if the resource store fails at the same time for more than a minute: the claim runs out, and another replica may send the used refresh token. Do not restart replicas while the log event `oauth_session_storage_error` has the phase `write`. A replica that keeps 4,096 such sessions or 8 MiB begins no further refresh.
- **A provider replaces the refresh token only now and then.** Replicas ask it without a claim, so it can see a used refresh token again. If it ends the grant for that, the user has to sign in again. And a sign-out at that moment can miss the new refresh token.
Do not restart a replica while its gauge `aiplex_oauth_sessions_not_stored` is above 0. It counts the refresh tokens that only this replica has, also after Secret Manager has recovered. The replica logs the number as `oauth_sessions_not_stored` every 10 seconds, and as `oauth_sessions_lost` if some are left when it stops. The [alert rule](../deploy/observability/prometheus-rules.yaml) `AIPlexOAuthSessionsNotStored` fires after a minute.


The version that a new one replaces is destroyed after the new one is stored. See [session storage settings](gcp-permissions.md#delegated-oauth-session-storage) and [version cleanup and offboarding](gcp-permissions.md#version-cleanup-and-offboarding).

## CLI workflows

### `aiplex identity`

```sh
# Inspect public login discovery for the active context (or explicit tenant)
aiplex identity discover
aiplex identity discover --tenant acme -o json

# Manage OAuth profiles for delegated-oauth (admin / deployer)
aiplex identity oauth-profiles list
aiplex identity oauth-profiles get google-ws
aiplex identity oauth-profiles set google-ws --file ./oauth-google-ws.yaml
aiplex identity oauth-profiles delete google-ws --if-match 2 --yes

# Authorize, check, and revoke your own delegated OAuth session
aiplex identity authorize google-ws
aiplex identity authorize google-ws --redirect-uri http://127.0.0.1:9123/callback --timeout 5m
aiplex identity authorize google-ws --no-browser --code "$CODE" --state "$STATE"
aiplex identity status google-ws
aiplex identity revoke google-ws

# Manage inbound user federation providers and directory lookups
aiplex identity user-providers presets
aiplex identity user-providers list
aiplex identity user-providers apply -f okta.yaml
aiplex identity user-providers plan okta
aiplex identity user-providers verify --provider okta --token-file token.txt
aiplex identity user-providers invalidate-membership okta --subject 00u1abcd
```

`aiplex identity authorize <profile-id>` uses the profile's single registered redirect URI. If the profile defines multiple redirects, choose one with `--redirect-uri`. For a registered loopback address the CLI can listen for the callback, verify the state, then POST the code to `/api/v1/identity/oauth-profiles/<profile-id>/callback`. Use `--no-browser` to print the authorization URL or `--no-listen` to complete the callback manually.

### `aiplex login` PKCE discovery flow

`aiplex login` (`cmd/aiplex-cli/cmd_login.go`) discovers the tenant's sign-in providers automatically:

```sh
aiplex login                      # query GET /.well-known/aiplex-auth and run PKCE S256
aiplex login --context prod       # target a named CLI context
aiplex login --provider okta      # choose a specific discovered provider
aiplex login --device             # skip PKCE discovery and use OAuth 2.0 Device Grant (RFC 8628)
aiplex login --token "$TOKEN"     # store an explicit bearer token directly
```

When `--device` is not passed, `aiplex login` fetches `GET /.well-known/aiplex-auth`, filters out delegated downstream profiles (`token_use == "delegated_oauth"`), runs an S256 PKCE flow with a local `127.0.0.1:0/callback` listener, exchanges the authorization code directly with the provider's `token_endpoint` (redirects disabled), selects `id_token` or `access_token` per `token_use`, validates token expiry, and saves credentials to `~/.aiplex/credentials.json`. When no interactive PKCE provider is available or `--device` is set, it falls back to Hydra `/oauth2/device/auth`.

## Not implemented, and not validated

- **Live Google Workspace / Cloud Identity / Secret Manager & multi-replica end-to-end tests.** `IdentityPlex` discovery, `OAuthProfile` CRUD and CAS, PKCE S256 authorization/callback/refresh/revocation via durable `ResourcePendingStateStore` (`resources.Store`, SHA-256 `PendingStateResourceID` keys, single-use CAS `Delete`), multi-label `google-cloud-identity` CEL filtering, `gcp-sa-impersonation` directory wiring, `delegated-oauth` `401 DELEGATED_OAUTH_REQUIRED` challenges, `aiplex login`, and `aiplex identity` commands are validated against hermetic/in-memory stores, `-race` unit/API suites (`pkg/identityplex/`, `internal/api/identityplex_test.go`, `internal/apiserver/enterprise_wiring_test.go`), CLI tests (`cmd/aiplex-cli/cmd_identity_test.go`, `cmd_login_test.go`), and mock OAuth/OIDC/Directory servers. `PendingStateStore` stays in-memory only when no durable store is wired. Live Google Workspace OIDC sign-in, live `cloudidentity.googleapis.com` transitive queries, live GCP Secret Manager session persistence (`SecretManagerSessionStore` outside dev mode), live multi-replica rollouts, and live Workspace connector execution with delegated tokens have **not** been run in CI.
- **Hosted `antigravity.google` login override.** Delegated OAuth forwarding operates on AIPlex connections and access points; hosted `antigravity.google` retains Google's native browser sign-in flow ([enforced egress](enforced-egress.md)).
