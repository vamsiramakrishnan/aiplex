# Require an approved Antigravity process for Business AI Code

Set `AIPLEX_BAIC_PROCESS_VERIFIER_FILE` to a deployment-owned JSON file to require a signed process assertion on Business AI Code requests. The check applies to native model calls, client façades, access-point inference and control operations, and egress evaluations. An access-point route with any Business AI Code backend requires an assertion even when it selects another backend. AIPlex still requires the usual authentication, access grants, and quota admission.

A trusted OS broker identifies the sending process, checks the approved executable and binds the request to the authenticated caller. It forwards the request without returning the assertion or signing key to the client. Use the [Linux endpoint broker](endpoint-broker.md) with a cooperating application, or integrate an independently trusted broker using the contract below. The Linux implementation checks the executable digest against an administrator-approved signed package. It does not intercept stock Antigravity traffic.

Deploy the same pins on all API replicas. Use a durable resource store for replay protection and share the store across replicas. Keep broker and API clocks synchronized. Route provider traffic through the governed proxy and block direct network paths to Business AI Code. Keep the assertion header out of proxy and application logs. EnvoyLite forwards it to ext_proc and removes it before provider dispatch. With standalone Envoy, add the header to the ext_proc header allowlist and strip it before upstream dispatch.

## Verifier configuration

| Field | Value |
| --- | --- |
| `issuer` | Dedicated process broker issuer, separate from the deployment's user identity issuer |
| `audience` | Value unique to this AIPlex deployment |
| `public_key` | Single signing authority mode. Standard Base64 of a P-256 broker public key in DER SubjectPublicKeyInfo format. |
| `enrollment_keys` | Device mode. Map of 1–8 key IDs to authority public keys in the same format. Use exactly one of this field and `public_key`. |
| `require_fleet_enrollment` | Device mode only. Require a matching active Fleet enrollment on every new admission. Defaults to false. |
| `revoked_devices` | Device mode only. Array of denied device IDs across this deployment. Reload by rolling all API replicas. |
| `replay_store` | Existing `shards` format by default. Use `nonce` for a conditional insert per proof. Follow the [migration procedure](process-replay.md) before changing formats. |
| `antigravity_signer` | Broker's canonical identifier for the verified Antigravity code signer |
| `antigravity_builds` | Array of approved Antigravity build SHA-256 digests in lowercase hex |

Configuration failures abort startup. Development mode and in-memory storage are incompatible with enforcement. To approve overlapping builds during a rollout, include both digests until the fleet update is complete.

## Assertion contract

Send the broker-signed JWT in one `X-Aiplex-Process-Assertion` header. Its JOSE header must specify `alg: ES256` and `typ: aiplex-process+jwt`. Its maximum encoded size is 4,096 bytes.

| Claim | Value |
| --- | --- |
| `iss`, `aud` | Configured issuer and sole audience |
| `sub`, `tenant_id`, `actor_id` | AIPlex's verified canonical principal and tenant, plus verified actor ID when present |
| `iat`, `exp` | Issuance and expiration in UTC epoch seconds, with at most 30 seconds between them |
| `jti` | Fresh 16-byte random nonce encoded as unpadded Base64URL |
| `app`, `signer`, `build_sha256` | `antigravity`, the verified code signer, and the approved executable digest |
| `route` | Exact request binding from the table below |
| `enrollment` | Device mode requires the signed assignment below. Omit in single signing authority mode. |

### Device enrollment

The nested compact JWT is at most 2,048 bytes and counts toward the 4,096-byte outer limit. Its header contains only `typ: aiplex-device+jwt`, `alg: ES256` and a pinned `kid`. The authority signs `iss`, one `aud`, `iat`, `exp`, `sub`, `tenant_id`, optional `actor_id`, `device_id`, optional `fleet_enrollment_id` and the device's `public_key` in standard Base64 DER SubjectPublicKeyInfo. Use a dedicated P-256 device key. The credential lasts at most 24 hours. See the [enrollment command](../cmd/aiplex-broker-enroll/README.md).

The device signs the outer JWT. Both identities must match the verified caller, including the tenant and any actor. Both tokens must be valid at admission. The API checks the device against the current Fleet record whenever an enrollment ID is present, even if the deployment allows devices without Fleet. Missing or superseded membership fails closed. An unavailable Fleet store returns HTTP 503.

### Request binding

| `route` field | Managed HTTP | Evaluated egress |
| --- | --- | --- |
| `channel` | `managed` | `egress` |
| `method` | HTTP method | Provider HTTP method |
| `target` | AIPlex path and raw query exactly as sent | `https://` plus lowercase normalized provider hostname and path, excluding query |
| `body_sha256` | Lowercase hex SHA-256 of original request body bytes | Lowercase hex SHA-256 of the JSON body with insignificant whitespace removed, preserving field order and string escapes |
| `access_point` | Omit | Include the evaluated access point when present |
| `proxy` | Omit | Include the evaluating proxy ID |
| `query_sha256` | Omit | Include lowercase hex SHA-256 of the raw query after the first `?` when present |

Use the hash of the empty byte string for an absent request body. The egress proxy computes the query digest from the actual outbound request target and sets `X-Aiplex-Destination-Query-Sha256` only on its evaluation call. The query itself stays out of the callout. Request a fresh assertion for each client retry. Route retries inside the same managed exchange reuse that exchange's admission.

An absent, mismatched, expired, or replayed assertion returns `403 APPROVED_PROCESS_REQUIRED` before credit reservation or model dispatch. Unavailable replay state returns `503 PROCESS_VERIFICATION_UNAVAILABLE`.
