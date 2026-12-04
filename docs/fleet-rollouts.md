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
- `freshness` is required. `stale_after_seconds` is from 300 (five minutes) to 2,592,000 (30 days). `offline_after_seconds` is from `stale_after_seconds` to 7,776,000 (90 days).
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
| `pending` | Not yet satisfied. Examples: files not yet converged (no reason code), files converged on a bundle that is not yet the expected one (`DIGEST_PENDING`), an exchange not found yet, or an exchange older than convergence (`BEFORE_CONVERGENCE`). |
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

The API returns these codes unchanged and the Console shows them. The CLI explains each refusal in words and sets its exit code; it prints the API code with `--debug`.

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

Run this procedure once per supported operating system, on one real device each, before you roll a bundle out to a ring of employees. Nothing in this repository has run it: the unit, API, simulation and end-to-end tests use a loopback token issuer, mock upstreams and a Linux test environment where the bundle's system paths do not exist. The procedure is how you replace that gap with evidence of your own.

You, the deployment operator, own the parts this repository cannot reach: the live MDM tenant and its credentials, the device token issuer, the employee devices and the people who sign in on them. AIPlex records the evidence you send it. It does not enroll devices in your MDM, deliver files or run the commands below.

Use one device per operating system (macOS, Windows, Linux) and one developer who has volunteered, with an account that your access point admits.

### Prerequisites

- **The reviewed CLI at the protected path.** `/opt/aiplex/bin/aiplex` on macOS and Linux, `Program Files\AIPlex\bin\aiplex.exe` on Windows, delivered by your package manager. See [managed workstation paths](managed-client-paths.md#management-executable). The developer also has `aiplex` on `PATH`. Record `aiplex version` from both.
- **A device token issuer** that you control, with a public JWKS.
  - It issues one short-lived token per device, with a stable `sub` for that device.
  - Use RS256 if device tokens cross the gateway: the `aiplex-authz` check on the gateway path verifies RS256 only. The `oidc` preset on its own also accepts ES256 and ES384.
  - A device token is a bearer token. Deliver it to a file that only root or SYSTEM can read, and refresh it before it expires.
- **One agent registration for devices.** For example `aiplex agents register fleet-devices --name "Fleet devices"`. Receipts are checked by the fleet route's origin rules, not by a model grant, so the device credential needs no model scopes: give it the narrowest scopes your registration requires and no model or tool scopes.
- **One agent identity binding per device.** Use the `oidc` preset (or `spiffe-oidc`) and pin the issuer, JWKS, audience and the device's subject. See [agent identity federation](agent-identity-federation.md). Bindings authenticate only from the deployment's home tenant.
- **A ring and a rollout** that you will use for the exercise (see [Ring exercise](#ring-exercise)).
- **An access point for the exercise** that admits the volunteer developer and has a request hook you can trip on purpose, for a content-policy rehearsal.

### Per device

Run the steps in this order. Record the result of each in the [results table](#what-to-record).

**1. Bind the device credential, find its principal and enroll it.** As an administrator:

```bash
aiplex agents identity bind fleet-devices laptop-0001 --preset oidc \
  --input issuer=https://devices.example.com \
  --input jwks_url=https://devices.example.com/.well-known/jwks.json \
  --input audience=aiplex-fleet \
  --input subject=laptop-0001

AIPLEX_TOKEN="$(cat /path/to/device-token)" aiplex whoami -o json   # read identity.principal_id
aiplex fleet devices enroll --principal <principal> --ring canary --os macos
```

`whoami` with the device token must show the `fleet-devices` agent. A 401 means the binding does not match the token.

**2. Export the bundle and take its digest.** On an administrator's workstation:

```bash
aiplex mdm export --target jamf --os macos --access-point eng \
  --base-url https://aiplex.example.com --out-dir ./approved/v2
aiplex mdm plan --bundle ./approved/v2/enrollment.json -o json   # the digest is the rollout's bundle digest
```

Create the rollout with that digest (and the approved predecessor's digest as `previous_digest`; see [Rollouts](#rollouts)).

**3. Deliver the bundle by your MDM.** Deliver the generated installer script and `enrollment.json` as you would for any bundle. The delivered installer runs `aiplex mdm apply` under the MDM's identity. Check the device with `aiplex mdm verify --bundle enrollment.json` before you report: a device that reports before delivery shows as pending, which is correct but wastes a check.

**4. Run `fleet report files` in the MDM context.** The generated MDM scripts do not run `fleet report`. Add one script per MDM that runs the pinned CLI with the device token file, with the context your MDM uses for its own scripts:

| MDM | Where it runs | Notes |
| --- | --- | --- |
| Jamf Pro | A policy that runs a script as root | Run `/opt/aiplex/bin/aiplex fleet report files --bundle <path to enrollment.json> --token-file <device token file>`. Set the policy to run on recurring check-in. |
| Microsoft Intune | A PowerShell script assigned to the device, run as SYSTEM in 64-bit PowerShell | Run `& "$env:ProgramFiles\AIPlex\bin\aiplex.exe" fleet report files --bundle <path> --token-file <path>`. Intune's default is a 32-bit host that redirects `Program Files`; set 64-bit. |
| Kandji | A custom script that runs as root | Same command as Jamf. Set its run frequency to every check-in. |
| Fleet (osquery) | A script run through Fleet's script feature as root | Same command as Jamf, or the Windows command on Windows. Fleet's file-hash policy is not a device receipt. |

Keep the bundle file and the token file readable only by root or SYSTEM. The command prints the outcome and never the presence code. A non-zero exit leaves the MDM's own failure record; read its log for the CLI's message, which never contains a token.

**5. Check `fleet-device.json`.** It sits next to the system CLI configuration:

- macOS: `/Library/Application Support/aiplex/fleet-device.json`
- Linux: `/etc/aiplex/fleet-device.json`
- Windows: `%ProgramData%\aiplex\fleet-device.json`

On macOS and Linux its mode must be 0644 (`ls -l`) and its owner root. Check that it has a `device_id` and that the developer can read it but not write it. On Windows, read its ACL (`icacls`): the file is created by the MDM service identity, and what Users can do with it depends on the inherited ACL of `ProgramData\aiplex`; record what you see. The file holds a presence code, which shows local access to the device and grants no API access.

**6. The developer signs in.** As the developer, in a normal shell:

```bash
aiplex mdm verify-user --bundle enrollment.json
aiplex --context enterprise login
aiplex fleet report sign-in --bundle enrollment.json
```

If `verify-user` exits non-zero, the developer's own configuration shadows the managed context. Resolve it with the developer before continuing: a sign-in receipt then records a context mismatch, and the device fails.

**7. Restart the harness and make a model call.** Restart the actual harness (Claude Code, Codex or Gemini CLI), make one authorized model request through the access point, and read its request ID from `X-Aiplex-Request-Id` (the harness's debug log, or the request IDs that `aiplex usage records` lists for the developer). Do not use a curl call for this step: it proves the access point, not the harness.

**8. Report the inference.**

```bash
aiplex fleet report inference --request-id <X-Aiplex-Request-Id> --harness claude-code
```

Expect `verified`. If the outcome is `unverified`, the reason code says why (see [Verifying a model turn](#verifying-a-model-turn)). The usage ledger can lag: run the command again after a minute and record the delay.

**9. Rehearse the content policy.** Send a request the access point's request hook is designed to deny (for example text matching a deny rule you wrote for the exercise), then:

```bash
aiplex fleet report content-policy --request-id <X-Aiplex-Request-Id>
```

Expect `enforced`. A completed exchange is `not_enforced` with `POLICY_NOT_ENFORCED`: the hook did not deny it.

**10. Report the network probe, once per provider.** In the management context, with the device token:

```bash
for p in openai anthropic google; do
  aiplex fleet report network --provider $p --token-file <device token file>
done
```

Expect `blocked` for every provider your egress policy forbids. `reachable` fails the check. If the device sits behind a TLS-inspecting proxy that it trusts, the probe reports `reachable` whether or not the proxy forwards the traffic; record the proxy and that result. Test the egress policy separately (see [enforced egress](enforced-egress.md)).

**11. Read the rollout status.**

```bash
aiplex fleet rollouts status <rollout> -o wide
```

For this device, expect `files` reported, `sign_in` verified, `inference` verified and `content_policy` verified. The inference and content-policy turns count only if they happened after files converged. If you made them first, make them again and report again.

### Ring exercise

Run this with at least one device in `canary` and a second ring behind it. Use two canary devices where you can, so that one can be the deliberate failure.

1. **Gate refusal.** Create a conflicting file on the canary device before delivery: for example a different `/etc/claude-code/managed-settings.json` that was not installed by you. Deliver the bundle and report. The device is in conflict. Run `aiplex fleet rollouts promote <rollout> --reason "exercise"`. It must be refused with exit 5 and `FLEET_GATE_UNMET` (shown with `--debug`), naming the ring and its counts. Do not override. Resolve the conflict with the file's owner, deliver again, report and see the device verified.
2. **Promotion.** Promote with the gate met. Deliver the bundle to the next ring and read its counts.
3. **Interrupted rollback.** Run `aiplex fleet rollouts rollback <rollout> --reason "exercise"` and deliver the reversed bundles to only some devices. Read the status: devices on both bundles stay visible, and the rollback is not complete. Leave the rest undelivered until you have seen those devices counted as pending, and, if you wait past the rollout's freshness windows, as stale or offline, never as verified. Then deliver to the rest.
4. **Completion.** Run `aiplex fleet rollouts complete <rollout> --reason "exercise"` on the rolling-back rollout once every promoted ring's devices report the previous bundle, and check that it reaches `rolled_back`. Then run a second rollout to completion on the last ring.

The rollback does not change network policy. Check that your egress controls are still in the state you expect after step 3 and record it.

### What to record

One row per device and operating system. Keep the CLI output, the request IDs and the record IDs with it.

| OS | MDM | CLI version | Files outcome | Sign-in | Inference (request ID, record ID) | Content policy | Network (per provider) | Rollback | Notes |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| macOS |  |  |  |  |  |  |  |  |  |
| Windows |  |  |  |  |  |  |  |  |  |
| Linux |  |  |  |  |  |  |  |  |  |

Add the time you delivered, the time of each report and the ledger delay. Do not record tokens, presence codes, prompts or user names.

### Gaps that remain until this is run

Nothing in this repository validates these. Treat each as unqualified until your own run shows otherwise.

- **Live MDM delivery.** No Jamf, Kandji, Intune or Fleet tenant has delivered a bundle or run `fleet report` in this repository's tests.
- **Real device token issuers.** The tests use a loopback issuer. A production issuer's lifetimes, refresh, RS256 keys and subject stability are untested.
- **Windows ACLs on `fleet-device.json`** under the MDM service identity. The file is written with mode 0644; Windows ignores mode bits, and the resulting ACL has not been observed.
- **TLS-inspecting proxies and the network probe.** The probe cannot tell a proxy that forwards from one that blocks, and has not been run behind one.
- **Ledger write delay.** An inference report sent before the ledger write is recorded as pending. The delay under real load, and the CLI's ten-second wait, are unmeasured.
- **Clock skew on devices.** A device clock more than five minutes ahead is refused. How many real devices drift that far, and the effect of a slow clock on freshness windows, is unmeasured.
