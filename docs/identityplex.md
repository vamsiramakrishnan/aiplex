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
2. **Callback exchange (`POST /api/v1/identity/oauth-profiles/{id}/callback`).** Consumes the pending state once (`subtle.ConstantTimeCompare` on state and exact tenant/principal/profile verification; replay fails closed), validates the redirect URI against the profile's allowlist, exchanges the authorization code directly with the provider's `token_endpoint` without following HTTP redirects (response body capped at 1 MiB), and stores a `SealedSessionEnvelope` (v1) keyed by `SessionStoreKey` (SHA-256 over `tenant + principal + profile_id`) in Secret Manager (`aiplex-oauth-session-<sha256>`, `SecretManagerSessionStore`).
3. **Status and revocation (`GET /api/v1/identity/oauth-profiles/{id}/status`, `DELETE /api/v1/identity/oauth-profiles/{id}/session`).** Callers inspect whether an active delegated session exists or revoke it; revocation calls the provider's RFC 7009 `revocation_endpoint` (when configured) and deletes/tombstones the sealed session envelope (`Deleted: true`, destroying superseded Secret Manager versions).
4. **Outbound forwarding.** `outboundTokenContextWithTenant` attaches the verified tenant and principal, including when the caller used a Google Cloud IAP assertion. `Runtime.Token` starts a refresh within 60 seconds of expiry. Concurrent requests for the same session and profile on one broker share the in-flight refresh, including any error. A cancelled caller returns immediately. The broker finishes a pending rotation so a disconnect cannot discard a new refresh token. A later call can retry after a transient failure.
5. **Consent challenge.** A missing, expired or rejected grant stops dispatch. AIPlex returns `401 DELEGATED_OAUTH_REQUIRED`, `Cache-Control: no-store` and a `WWW-Authenticate: Bearer` challenge with the profile and authorization path. Access points also set `X-Aiplex-Error-Code: DELEGATED_OAUTH_REQUIRED`, include recovery instructions in the client's native error message, and attach `details.reason` (such as `invalid_rapt`, `invalid_grant` or `session_required`) and `details.authorize_path` in the structured error payload (including `google.rpc.ErrorInfo.metadata` on Google/BAIC/Vertex protocols).

### Recover a delegated session

| Refresh / read result | What AIPlex does | What to do |
| --- | --- | --- |
| HTTP 400 or 401 with `error=invalid_grant` and `error_subtype=invalid_rapt` | Retires the rejected session. The challenge identifies administrator session policy and the API sets `details.reason` to `invalid_rapt` and includes `authorize_path`. | Sign in again. Check the [Google Cloud session control policy](https://developers.google.com/identity/protocols/oauth2#expiration) if this recurs. |
| HTTP 400 or 401 with another explicit `invalid_grant` | Retires the rejected session and reports `details.reason=invalid_grant` and `authorize_path`. | Authorize the profile again. |
| Pre-existing secret violates `AIPLEX_OAUTH_SESSION_LOCATION` or `AIPLEX_OAUTH_SESSION_KMS_KEY` | Logs a warning naming the secret and the mismatch. Managed calls return `503 CREDENTIAL_UNAVAILABLE` with `details.reason=session_storage_policy_mismatch`, `identity_ref`, `oauth_profile_ref` and `authorize_path`; the profile's callback, status and session routes return `409 OAUTH_SESSION_STORAGE_POLICY_MISMATCH`. There is no consent challenge, because signing in again cannot replace the secret. | Delete the incompatible `aiplex-oauth-session-*` secret and authorize the profile again. |
| `invalid_client`, an unreadable or ambiguous reply, a timeout, HTTP 429 or a provider outage | Keeps the saved grant and fails the call. The model gateway returns 503 without a consent challenge. | Check the OAuth client configuration and provider health before retrying. |
| Secret Manager cannot confirm retirement of the preceding version before refresh | Keeps the saved grant. The broker stops before contacting the provider or writing a new version. | Check Secret Manager access and retry. No sign-in is required. |
| Secret Manager cleanup fails after a refresh commits | Reports the failure and retains the rotated grant. Ordinary calls can use the new access token. | Retry the call. The next refresh attempts cleanup again before exchanging the grant. |

For profile `google-ws`, run `aiplex identity authorize google-ws`. API clients can POST the registered `redirect_uri` to the challenge's `authorize_path` and open the returned authorization URL. Requests sharing the rejected refresh receive the same cause. Later requests see a missing session until the user authorizes again. AIPlex omits provider descriptions and unknown error subtypes from the challenge.

### Access-token lifetime, session cache and durable grants

Secret Manager stores the initial grant. When refresh changes only the access token, its expiry, and/or a rotated `id_token` (such as Google's `openid` scope), the broker keeps that renewal in memory and creates no new secret version. Changes to the `refresh_token` or granted scopes require a durable write before forwarding. Stores that do not implement `VersionedSessionSecretStore` persist every refresh.

To avoid a Secret Manager round trip on every proxied model/tool call, each replica caches verified delegated sessions in memory for `AIPLEX_OAUTH_SESSION_CACHE_TTL` (default `30s`, max `5m`, set `0` to read Secret Manager on every call). A refresh, sign-out/revocation, re-consent or upstream HTTP `401` (which triggers one forced uncached retry) drops the entry at once on the replica that handles it. Other replicas can use their entry until the TTL ends. When reading Secret Manager, the broker verifies the tenant, principal, profile and issuer, and caches replication/CMEK compliance per immutable concrete version name so steady-state reads use `AccessSecretVersion` without consuming `GetSecretVersion` quota on every call. An unreadable session stops dispatch.

Each broker keeps up to 4,096 access tokens and 8 MiB of token data, evicting the least recently used entries first. Status reports the local expiry when available. Another replica, a restarted broker or a broker that evicted a token can perform its own provider refresh if the stored access token is near expiry. Allow for that provider traffic when sizing replicas.

Interactive consent and revocation can complete while the provider handles a refresh. The broker serializes writes per session and rechecks the stored grant after the provider responds. It discards an obsolete refresh result when it sees a newer session or revocation. This check cannot make a Secret Manager read and write atomic across replicas.

Before a provider exchange, the broker uses the version from its existing session read to check only the immediate predecessor in Secret Manager. This limits accumulation during sequential refresh retries. Ordinary token reads, interactive consent, initial revocation and persistence of an already rotated grant skip this check. Repeating sign-out checks the predecessor of the existing tombstone and accepts scheduled destruction without writing another version. Older versions left by previous releases or concurrent writes need separate cleanup. See [session storage settings](gcp-permissions.md#delegated-oauth-session-storage) and [version cleanup and offboarding](gcp-permissions.md#version-cleanup-and-offboarding).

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
