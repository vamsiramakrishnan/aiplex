# Fleet rollouts and device evidence

Use fleet rollouts to retrofit an existing developer estate in stages. Your MDM product (Jamf, Kandji, Intune or Fleet) delivers the enrollment bundle. AIPlex records:

- which devices are enrolled;
- which bundle each ring should have;
- the evidence each device returns;
- the operator decisions that move a rollout forward or back.

Use the fleet view to answer four questions:

- which laptops received the bundle;
- which developers completed sign-in;
- which harness made a managed model turn;
- which devices need attention.

Fleet rollouts do not deliver files, run commands on devices or change network policy. They record and check evidence.

## Resources

All fleet resources are tenant resources. The tenant comes from the caller's verified credential.

| Resource | Kind | Managed with | What it is |
| --- | --- | --- | --- |
| Ring | `fleet-ring` | `aiplex fleet rings` | A named cohort of enrolled devices and the gate a rollout must meet before it moves past the ring. |
| Rollout | `fleet-rollout` | `aiplex fleet rollouts` | One approved bundle digest per operating system, moved through an ordered list of rings, with its decision history. |
| Enrolled device | `fleet-device` | `aiplex fleet devices` | A pseudonymous device ID bound to the verified principal of one device credential, a ring and an operating system. |
| Device evidence | `fleet-evidence` | read through rollouts and devices | The latest observation of each evidence kind for one device. Receipts write it. |

Rings, rollouts and enrolled devices are revisioned. Writes take the revision in `If-Match`. A stale revision is refused with `409 REVISION_CONFLICT`. A missing revision on an update, delete or decision is refused with `428 REVISION_REQUIRED`.

### Rings

```json
{
  "id": "canary",
  "display_name": "Canary laptops",
  "gate": { "min_verified_percent": 100, "min_verified_devices": 1, "max_failed_devices": 0 }
}
```

The gate is checked over the ring's devices that receive the desired bundle:

- `min_verified_percent` (1–100) of them must be verified;
- at least `min_verified_devices` (1 or more) must be verified, so an empty ring never passes;
- at most `max_failed_devices` may be in the conflict or failed state.

Offline, stale, unknown and pending devices count against the percentage and are never treated as verified.

### Rollouts

```json
{
  "id": "claude-code-2026-12",
  "access_point": "eng",
  "bundles": [
    { "os": "macos", "digest": "<sha256 from aiplex mdm plan>", "previous_digest": "<sha256 of the approved predecessor>" }
  ],
  "rings": ["canary", "early", "broad"],
  "required_evidence": ["files", "sign_in", "inference"],
  "freshness": { "stale_after_seconds": 86400, "offline_after_seconds": 259200 }
}
```

Fields:

- `digest` is the `Bundle SHA-256` that `aiplex mdm plan|apply|verify` prints for the bundle. It is computed from the desired enrollment only.
- `previous_digest` is the approved predecessor. Rollback needs it.
- `access_point` is where a managed model turn or content-policy rehearsal must have happened to count as evidence.
- `required_evidence` must include `files`.

After creation:

- `access_point`, `bundles` and `rings` cannot change (`409 FLEET_ROLLOUT_IMMUTABLE`); create a new rollout for a new bundle.
- Only one rollout that is not yet completed or rolled back can cover a ring and operating system (`409 FLEET_ROLLOUT_OVERLAP`).

A rollout's `status` is written only by decisions. A create or update body that carries it is refused.

### Enrolled devices

Enroll a device by the verified principal of its device credential:

```bash
aiplex fleet devices enroll --principal principal-<64 hex> --ring canary --os macos
```

The device ID is derived from the tenant and that principal (`dev-` and 24 hex characters). It is pseudonymous and stable, so a repeated enrollment is refused with `409 FLEET_DEVICE_ALREADY_ENROLLED` rather than creating a duplicate. The record holds:

- the principal;
- the ring;
- the operating system;
- when it was enrolled, and by whom.

It holds no hostname, serial number, user name or machine inventory. To bind a different credential, delete the device and enroll the new principal.

#### Device credential

Use an [agent identity binding](agent-identity-federation.md) with the `oidc` or `spiffe-oidc` preset for the device credential:

1. Register one agent for fleet devices.
2. Create one binding per device. Pin its issuer, JWKS, audience and subject to your device token issuer.
3. Grant the device principal the narrow scopes it needs.

Find the principal with `aiplex whoami` run with the device's token, or read it from the `FLEET_DEVICE_NOT_ENROLLED` refusal the device receives on its first report. Agent identity bindings authenticate only from the deployment's home tenant. A device token is a bearer token: issue it with a short lifetime and keep it readable only by the system management account.

## Evidence

Each kind of evidence is recorded and evaluated separately. A device that passes one check has not passed the others.

| Kind | Reported by | Checked by AIPlex | What it shows |
| --- | --- | --- | --- |
| `files` | Device credential | No: an authenticated report of local state | The device's `aiplex mdm verify` result: bundle digest and per-path actions. |
| `sign_in` | Developer credential, with the device's presence code | The developer's identity is verified; the context check is reported | A developer signed in to this deployment on this device. The report also says whether the CLI context on the device matches the bundle (`aiplex mdm verify-user`). |
| `inference` | Developer credential, with the device's presence code | Yes: against the usage ledger | A managed LLMPlex exchange at the rollout's access point, made by the developer who signed in on this device. |
| `content_policy` | Developer credential, with the device's presence code | Yes: against the usage ledger | A rehearsal exchange at the rollout's access point that a request hook denied. |
| `network` | Device credential | No: AIPlex cannot observe network policy | The device's probe of a direct connection to a provider. |

### Receipts

Devices and developers send receipts to `POST /api/v1/fleet/receipts`. A receipt carries:

- a reporter-chosen `receipt_id`;
- the evidence kind and `observed_at`;
- the kind's bounded fields: digests, enumerated actions and reason codes, allowlisted system paths, request IDs and harness labels.

Receipts never carry:

- error text, file content or tokens;
- prompts;
- per-user paths;
- host names.

A files report may name only system paths that the enrollment renderer manages for the device's operating system. Those paths contain no user name.

**Origin.** Receipt origin is authenticated:

- **Device receipts** (`files`, `network`):
  - The caller must be a workload credential (not a workforce user) whose verified principal is enrolled in the caller's tenant.
  - The device ID comes from that principal. A `device_id` in the body must match it (`403 FLEET_DEVICE_MISMATCH`).
- **Developer receipts** (`sign_in`, `inference`, `content_policy`):
  - The caller must be a workforce user or client and not a delegated agent.
  - The receipt names the device and presents the device's current presence code. An unknown device or a missing, wrong or expired code is refused with `403 FLEET_PRESENCE_REJECTED`.

**Presence code.** Every device receipt returns a new presence code. AIPlex keeps only the hashes of the current and previous codes, and each code expires after seven days. `aiplex fleet report` writes the code to `fleet-device.json` next to the system CLI configuration, readable by local users. A developer receipt presenting the code shows the report came from someone with local access to that device since its last check-in. It does not prove which person sat at the device, and it is not an access credential: it grants no API access.

**Replays and ordering.**

- **Replays.** A receipt with a `receipt_id` the same principal already sent is a replay. With the same body, the stored result is returned with `replayed: true` and nothing changes. With a different body, it is refused with `409 FLEET_RECEIPT_CONFLICT`.
- **Ordering.** For each kind, the newest `observed_at` wins. A receipt older than the current observation is acknowledged with `applied: false` and does not replace it.
- **Clock bounds.** An `observed_at` more than five minutes ahead of the server is refused (`400 FLEET_RECEIPT_CLOCK_SKEW`). One more than 30 days old is refused (`400 FLEET_RECEIPT_TOO_OLD`).
- **Observation age.** An observation's age is measured from its `observed_at`, clamped to the time AIPlex received it.

### Verifying a model turn

A developer reports the `X-Aiplex-Request-Id` an access point returned. AIPlex looks the request ID up in its usage ledger, in the caller's tenant and restricted to records whose principal is the caller. These are the records `GET /api/v1/usage/requests/{id}/explanation` shows that caller.

The exchange counts as `inference` evidence only when all of these hold:

- the record was made by AIPlex (`source: managed`), not reported by a client;
- its plane is `llmplex`;
- its access point is the rollout's;
- its requester is the developer who signed in on the device;
- it completed (`status: ok`).

Anything else is recorded as unverified, with a reason:

| Reason | Means |
| --- | --- |
| `EXCHANGE_NOT_FOUND` | No visible record. The ledger write may be delayed, or the call bypassed AIPlex. |
| `EXCHANGE_NOT_MANAGED` | Only a client-reported span exists. |
| `WRONG_PLANE` | The record is not LLMPlex, for example an MCP tool call. |
| `WRONG_ACCESS_POINT` | The exchange went through a different access point. |
| `EXCHANGE_NOT_COMPLETED` | The exchange was refused or failed. |

A client-reported span or an MCP call never verifies inference. The harness label is the reporter's statement: AIPlex verifies the exchange, not which program sent it.

A content-policy rehearsal is verified the same way, except the record must show a request-hook denial (`hooks.decision: deny`). A completed exchange with no denial is recorded as `not_enforced` with `POLICY_NOT_ENFORCED`.

Inference and content-policy evidence must be newer than the device's file convergence on the expected bundle. An older turn is shown as pending with `BEFORE_CONVERGENCE`. When a different developer signs in on the device, earlier inference and content-policy evidence is cleared.

### States

Each evidence kind on a device has one state:

| State | Means |
| --- | --- |
| `verified` | AIPlex verified it: a verified sign-in with a matching context, or a matching managed exchange. |
| `reported` | An authenticated report AIPlex cannot check says it is fine: files converged on the expected bundle, or direct egress blocked. |
| `pending` | Not yet satisfied. Examples: files waiting for delivery (`DIGEST_PENDING`), an exchange not found yet, or an exchange older than convergence. |
| `conflict` | Files differ from both the desired and the approved previous bundle. Resolve the conflict with the file's owner. |
| `failed` | A check failed. Examples: an unexpected digest, a shadowed context, an unverified exchange, or reachable direct egress. |
| `stale` | The observation is older than the rollout's `stale_after_seconds`. |
| `unknown` | Nothing has been reported. |

A device's overall state is the first that applies, in this order:

1. `unknown`: no device receipt yet.
2. `offline`: the last device receipt is older than `offline_after_seconds`.
3. `conflict`: any required kind is in conflict.
4. `failed`: any required kind failed.
5. `stale`: any required kind is stale.
6. `pending`: any required kind is pending or unknown.
7. `verified`: every required kind is verified or reported.

Rollout status counts each state separately. Offline devices, conflicts and stale receipts are never folded into the verified count.

## Rollout decisions

Decisions are `POST /api/v1/fleet/rollouts/{id}/decisions`. Each takes the rollout revision in `If-Match`, an action and a reason. Only administrators can decide.

| Action | From | To | Check |
| --- | --- | --- | --- |
| `promote` | `active` | `active`, next ring | Every promoted ring meets its gate. |
| `pause` | `active` | `paused` | — |
| `resume` | `paused` | `active` | — |
| `rollback` | `active`, `paused` | `rolling_back` | Every bundle has a `previous_digest`. |
| `complete` | `active` on the last ring | `completed` | Every ring meets its gate. |
| `complete` | `rolling_back` | `rolled_back` | Every promoted ring's devices report the previous bundle. |

When a gate check fails:

- the decision is refused with `409 FLEET_GATE_UNMET`, and the details name the ring and its counts;
- to proceed anyway, send `override_gate: true` with a reason;
- the override and the counts at that moment are recorded in the decision.

An action that does not apply to the current state is refused with `409 FLEET_TRANSITION_INVALID`. Completed and rolled-back rollouts accept no decisions.

Each decision is stored in the rollout record, in the same revision as the state change it made:

- the verified principal, and the agent if one acted;
- the reason, and the time;
- the states and stages before and after;
- the revision it was made against;
- any gate override.

The record keeps the last 100 decisions. The audit log also records each decision request.

**What a rollback does.** A rollback moves every promoted ring's expected bundle back to `previous_digest`. Deliver the rollback through your MDM with the bundles reversed (see [enrolling an existing laptop fleet](integrations-iap-wif-envoylite-mdm.md#enrolling-an-existing-laptop-fleet)). Each device reports its files again, and the rollout counts devices back on the previous bundle. If you stop delivery partway, devices on both bundles stay visible until you complete or resume it.

**What a rollback does not do.** Rollback restores the previous approved endpoint policy files on devices that apply the previous bundle. Network policies administered independently, such as mandatory egress routing or provider allowlists, are not changed by a rollback and may still be active. Roll those back through their own owners.

## Reporting from a device

Run these in the device's system management context, with the device credential:

```bash
aiplex fleet report files --bundle enrollment.json [--previous previous.json] --token-file /path/to/device-token
aiplex fleet report network --provider openai --token-file /path/to/device-token
```

`fleet report files` runs the same check as `aiplex mdm verify` and changes no managed file. It sends:

- the digest;
- per-path actions;
- a reason code if the check failed.

It then writes `fleet-device.json` with the device ID and presence code. That file sits next to the system CLI configuration.

`fleet report network` attempts a direct TLS connection to the provider's public API host. It reports one of:

- `blocked`, if the connection does not complete;
- `reachable`, if it completes;
- `failed`, with `PROBE_FAILED`, if the probe could not run.

A completed connection through a TLS-inspecting proxy that the device trusts is reported as reachable. The probe cannot see where the proxy sends the traffic.

## Reporting from a developer session

Run these as the developer, in the developer's normal shell, after `aiplex login`:

```bash
aiplex fleet report sign-in --bundle enrollment.json
aiplex fleet report inference --request-id <X-Aiplex-Request-Id> --harness claude-code
aiplex fleet report content-policy --request-id <X-Aiplex-Request-Id>
```

`fleet report sign-in` runs the `aiplex mdm verify-user` check and reports its booleans and URL source, without the context name. Both reports read the device ID and presence code from `fleet-device.json`.

`fleet report inference` first waits briefly for the request to appear in `aiplex requests explain` for the developer.

## Refusals

| Code | Status | When |
| --- | --- | --- |
| `FLEET_DEVICE_NOT_ENROLLED` | 403 | A device receipt from a principal that is not enrolled in the tenant. The details carry the caller's own principal so an administrator can enroll it. |
| `FLEET_DEVICE_CREDENTIAL_REQUIRED` | 403 | A `files` or `network` receipt from a workforce user, or from a delegated credential (an agent acting for the device's principal). |
| `FLEET_DEVICE_MISMATCH` | 403 | A device receipt naming a device other than the caller's. |
| `FLEET_DEVELOPER_CREDENTIAL_REQUIRED` | 403 | A `sign_in`, `inference` or `content_policy` receipt from a workload or a delegated agent. |
| `FLEET_PRESENCE_REJECTED` | 403 | An unknown device, or a missing, wrong or expired presence code. |
| `FLEET_SIGN_IN_REQUIRED` | 409 | An exchange receipt from a developer with no current sign-in on the device. |
| `FLEET_DEVICE_NOT_IN_ROLLOUT` | 409 | An exchange receipt for a device no rollout covers, so there is no access point to check against. |
| `FLEET_RECEIPT_CONFLICT` | 409 | A receipt ID reused with a different body. |
| `FLEET_RECEIPT_INVALID` | 400 | A receipt that fails validation. `details.field` names the field. |
| `FLEET_RECEIPT_CLOCK_SKEW` | 400 | `observed_at` more than five minutes ahead of the server. |
| `FLEET_RECEIPT_TOO_OLD` | 400 | `observed_at` more than 30 days old. |
| `FLEET_EVIDENCE_BUSY` | 503 | Concurrent receipts for one device kept colliding. Retry after the `Retry-After` interval. |
| `USAGE_LEDGER_UNAVAILABLE` | 503 | An exchange receipt could not be checked because the usage ledger is not configured or not readable. Nothing was recorded. |
| `FLEET_DEVICE_ALREADY_ENROLLED` | 409 | The principal is already enrolled. |
| `FLEET_ROLLOUT_IMMUTABLE` | 409 | An update changes `access_point`, `bundles` or `rings`. |
| `FLEET_ROLLOUT_OVERLAP` | 409 | Another rollout that is not yet completed or rolled back covers a ring and operating system. |
| `FLEET_ROLLOUT_ACTIVE` | 409 | Delete of a rollout that is not completed or rolled back. |
| `FLEET_RING_IN_USE` | 409 | Delete of a ring that such a rollout lists. |
| `FLEET_TRANSITION_INVALID` | 409 | The action does not apply to the rollout's state. |
| `FLEET_GATE_UNMET` | 409 | A gate is not met and `override_gate` was not set. |
| `FLEET_ROLLBACK_UNAVAILABLE` | 409 | A bundle has no `previous_digest`. |
| `FLEET_DECISION_INVALID` | 400 | The decision body is invalid, for example a missing reason. |
| `INVALID_SPEC` | 400 | A ring, rollout or device body fails validation, or names a ring that does not exist. |
| `REVISION_REQUIRED` | 428 | An update, delete or decision without `If-Match`. |
| `REVISION_CONFLICT` | 409 | `If-Match` is not the current revision. |
| `FLEET_UNAVAILABLE` | 503 | The resource store failed. |

The CLI and Console show these codes unchanged.

## Routes

| Route | Access |
| --- | --- |
| `GET /api/v1/fleet/rings`, `GET /api/v1/fleet/rings/{id}` | Operator |
| `PUT`, `DELETE /api/v1/fleet/rings/{id}` | Administrator |
| `GET /api/v1/fleet/rollouts`, `GET /api/v1/fleet/rollouts/{id}`, `GET /api/v1/fleet/rollouts/{id}/status` | Operator |
| `PUT`, `DELETE /api/v1/fleet/rollouts/{id}` | Administrator |
| `POST /api/v1/fleet/rollouts/{id}/decisions` | Administrator |
| `GET /api/v1/fleet/devices`, `GET /api/v1/fleet/devices/{id}` | Operator |
| `POST /api/v1/fleet/devices`, `PUT`, `DELETE /api/v1/fleet/devices/{id}` | Administrator |
| `POST /api/v1/fleet/receipts` | Any verified caller; the handler checks the origin |

Receipts are evidence, not control-plane changes. They are not written to the audit log, which keeps its capacity for administrative changes.

## Limits

- **Single-device evidence.**
  - File and network evidence are the device's own statements, authenticated by its credential.
  - A compromised device credential can report false file and network evidence.
  - Verified inference and content-policy evidence depend on the usage ledger, which is checked by AIPlex.
- **Presence codes.**
  - The presence code shows local access to the device, not which person used it.
  - Anyone with a developer credential in the tenant and read access to that device's fleet file can attach their sign-in to the device.
- **Bulk enrollment.**
  - Devices are enrolled one principal at a time.
  - There is no self-enrollment or bulk enrollment API.
- **No cross-record transactions.**
  - Fleet resources share no transaction across records.
  - A crash between creating a rollout's ring claims and the rollout leaves a claim that the next rollout for that ring takes over.
- **Not in the generated contract.** The fleet routes are not yet in the generated control-plane contract (`schemas/control-plane/openapi.json`) or the Python and TypeScript SDKs. The Go SDK and the Console use them directly.
- **Not validated against live services.**
  - The simulation runs 100 devices against the real API handlers and usage ledger in one process.
  - Live MDM delivery, real device credentials and employee devices have not been validated. See the [staging procedure](#staging-procedure).

## Staging procedure

<!-- Filled in by the staging slice. -->
