# Fleet rollouts and device evidence

Your MDM delivers the approved bundle and runs the device checks. Fleet records which enrolled laptops report the expected files, which developers present their enrollment codes, and which managed exchanges the usage ledger verifies. Operators review the results by ring. Administrators record the decision to promote, pause or roll back the rollout.

For an existing estate, select a canary with previously configured laptops for each OS and harness you deploy. Enroll each laptop with its own binding and compare the ring's enrolled count with your MDM assignment list. An unenrolled laptop is absent from the gate denominator. On the canary, preview the file changes, resolve conflicts with the policy owner, and check the effective CLI context in the developer's regular shell. Keep the current and previous approved bundles for the upgrade and rollback. See [enrolling an existing laptop fleet](integrations-iap-wif-envoylite-mdm.md#enrolling-an-existing-laptop-fleet).

## Require a current enrollment for Business AI Code

For a [cooperating Linux app](endpoint-broker.md), include the device's `spec.id` and `spec.enrollment_id` in the signed assignment and enable `require_fleet_enrollment`. The API checks the current record on each new admission. Removal invalidates that assignment. Re-enrolling the same device requires a new credential. MDM still owns software installation, key provisioning and delivery.

## Find and repair drift

A rollout can meet a 95% gate while a hundred laptops still need help. For an existing rollout, open **Fleet → Rollouts**, choose the rollout and open **Needs attention**. Or run these read-only checks as an operator.

```bash
aiplex fleet rollouts drift claude-code-2026-12
aiplex fleet rollouts drift claude-code-2026-12 --ring canary --os macos --check
aiplex fleet rollouts drift claude-code-2026-12 --action deploy_bundle -o json
```

Each invocation reads one status report. Before returning deployment pins, the CLI checks the current rollout revision, direction, stage and approved OS bundle once for the whole plan. The plan lists one next action per unverified target, starting with file evidence before developer checks. Repeat it after each fix. The server excludes later rings from delivery advice, even if they already report a different bundle.

| Next action | Who acts and what to do |
| --- | --- |
| `refresh_files`, `reconnect` | IT restores check-in and requests a [new device report](#reporting-from-a-device). An absent or stale receipt cannot establish file drift. |
| `resolve_conflict`, `review_files` | IT previews local changes with the file owner. Check the OS, ownership and bundle provenance. Keep unrecognized files intact. |
| `deploy_bundle` | IT previews the approved change on the device with the digest checks below. |
| `check_sign_in` | The assigned developer runs `aiplex mdm verify-user --bundle enrollment.json` in their own shell, corrects any context mismatch and reports sign-in. |
| `verify_inference`, `rehearse_policy` | The developer [reports a new exchange](#reporting-from-a-developer-session) after file convergence. Check the request ID and access point. |
| `check_network` | The network owner checks egress policy. IT repeats the probe. |
| `hold`, `investigate` | Confirm the rollout is active or rolling back and the ring and report are complete. Older servers supply no next action. Inspect the evidence before proceeding. |

A device can still show `stale` while its next step is `deploy_bundle`. This happens when a fresh file report shows the previous approved bundle and only the required model or policy exchanges are stale. Deliver the files first. Report convergence, then repeat the exchange. The device counts against the ring gate until verification succeeds.

**Automated checks.** The JSON includes `rollout_id`, `revision`, `generated_at`, `state`, `targeted`, `verified`, `truncated`, action counts, device rows and `ok`. Device rows omit developer identities and request IDs. The ring and OS select the scope. The action filter only narrows the displayed rows. With `--check`, exit 5 means a partial report, zero targets in scope or at least one unverified target. Exit 0 requires a complete report with every selected target verified. Check the rollout gate separately before promoting. Neither check covers laptops missing from enrollment.

### Pin an approved change

For a `deploy_bundle` device, read `expected_digest` and, when present, `baseline_digest` from the same row. Confirm both against the reviewed artifacts for that OS. Obtain the files through your trusted MDM channel. Run the preview as the device management account, with `EXPECTED` and `BASELINE` set to those approved values.

```bash
aiplex mdm plan --bundle transition.json \
  --expect-digest "$EXPECTED" --expect-previous-digest "$BASELINE"
```

For an initial install without a baseline, use `--bundle enrollment.json --expect-digest "$EXPECTED"`. For a transition, the baseline authorizes byte-matched replacements and removals. A rollback reverses the two enrollments and their pins. These are digests of the decoded enrollment payloads, so hashing the transition file itself gives the wrong value.

Review the paths. If the rollout revision, target or direction changed, refresh the plan. In the approved MDM job, change `plan` to `apply` with the same arguments, then run `verify` with those arguments and [report the files](#reporting-from-a-device). Explicit empty or missing pins in a pinned transition fail with exit 2. A digest mismatch fails with exit 5 before AIPlex inspects or changes any managed path. Existing unpinned commands still work. Pinning checks the files locally. It cannot authorize a deployment or observe a later rollout pause.

## Resources

All fleet resources are tenant resources. The tenant comes from the caller's verified credential.

| Resource | Kind | Managed with | What it is |
| --- | --- | --- | --- |
| Ring | `fleet-ring` | `aiplex fleet rings` | A named cohort of enrolled devices and the gate a rollout must meet before it moves past the ring. A ring can be retired before it is deleted. |
| Rollout | `fleet-rollout` | `aiplex fleet rollouts` | One approved bundle digest per operating system, moved through an ordered list of rings, with its decision history. |
| Enrolled device | `fleet-device` | `aiplex fleet devices` | A pseudonymous device ID, pinned at enrollment to one agent identity binding (and the principal it names), a ring and an operating system. |
| Device evidence | `fleet-evidence` | read through rollouts and devices | The latest observation of each evidence kind for one enrollment of one device. Receipts write it. |

Rings, rollouts and enrolled devices are revisioned. Writes take the revision in `If-Match`. A stale revision is refused with `409 REVISION_CONFLICT`.

- **Rings and rollouts.** `PUT` without `If-Match` (or with `0`) creates. For a ring, `PUT` of an existing ring without a revision is therefore refused with `409 REVISION_CONFLICT`, not `428`. For a rollout, `PUT` without a revision of an ID that already exists is a create retry, not a conflict: the same body resumes or returns the finished rollout, and a different body is refused with `409 FLEET_ROLLOUT_EXISTS` (see [Rollout lifecycle](#rollout-lifecycle)). A non-numeric `If-Match` on these two routes is refused with `400 INVALID_REVISION`.
- **Devices, deletes and decisions.** A missing revision on a device `PUT`, a delete or a decision is refused with `428 REVISION_REQUIRED`. Enrolling a device is `POST` and returns `201`; creating a ring or rollout returns `200`.

### Rings

```json
{
  "id": "canary",
  "display_name": "Canary laptops",
  "gate": { "min_verified_percent": 100, "min_verified_devices": 1, "max_failed_devices": 0 }
}
```

The gate counts every enrolled device in the ring whose OS has a rollout bundle, including devices that have never reported. A ring passes when it meets all three thresholds.

- `min_verified_percent` (1–100) of them must be verified;
- at least `min_verified_devices` (1 or more) must be verified, so an empty ring never passes;
- at most `max_failed_devices` may be in the conflict or failed state.

The counts are bounded: `min_verified_devices` is 1 to 100000 and `max_failed_devices` is 0 to 100000. A gate for a ring that no longer exists is never met.

Offline, stale, unknown and pending devices count against the percentage and are never treated as verified.

#### Retiring and deleting a ring

A ring is retired before it is deleted, so a reference that still names it keeps resolving.

```bash
aiplex fleet rings retire canary
aiplex fleet rings reinstate canary
```

The commands set and clear `retired` on the ring with a revision-checked `PUT`, so `PUT` with `"retired": true` does the same. A retired ring refuses new references: a rollout that lists it, an enrollment into it and a device moved into it are all refused with `409 FLEET_RING_RETIRED` (`details.ring` names it). A device that is already in the ring stays there. Existing devices and rollouts keep resolving the ring, and a report still uses its gate. Reinstating the ring accepts new references again.

Deleting a ring takes `If-Match` (`428 REVISION_REQUIRED` without it, `409 REVISION_CONFLICT` on a stale revision) and has two more preconditions, checked in this order:

1. The ring must be retired (`409 FLEET_RING_NOT_RETIRED`).
2. No enrolled device and no rollout in any state lists it (`409 FLEET_RING_IN_USE`). A completed or rolled-back rollout still counts, because it still names the ring. An unreadable or truncated scan also fails closed as `FLEET_RING_IN_USE`.

To remove a ring: retire it, delete the rollouts and devices that list it, then delete the ring.

Enroll and device move write the device and then read the ring again. If the ring was retired or deleted in between, they undo their own write (they delete the new device or restore the previous ring) and answer `409 FLEET_RING_RETIRED`. Rollout create checks its rings again after it takes its claims. These checks depend on the store serializing single-record writes and reads. There is still no multi-record transaction.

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
- `freshness` is required and a body without it, or with a value out of range, is refused. `stale_after_seconds` is from 300 (five minutes) to 2,592,000 (30 days). `offline_after_seconds` is from `stale_after_seconds` to 7,776,000 (90 days).
- `required_evidence` must include `files`.
- `content_policy` is optional. It names the hook rule a content-policy rehearsal must trip. See [Content-policy rehearsal](#content-policy-rehearsal).
- `rings` has 1 to 8 entries and `bundles` 1 to 3 (one per operating system). `display_name` is at most 128 bytes. A rollout has no `description` field (rings do), and an unknown field is refused.

After creation:

- `access_point`, `bundles`, `rings` and `content_policy` cannot change (`409 FLEET_ROLLOUT_IMMUTABLE`), and `content_policy` can be neither added nor removed; create a new rollout for a new bundle.
- Only one rollout that is not yet completed or rolled back can cover a ring and operating system (`409 FLEET_ROLLOUT_OVERLAP`). A rollout that is still `preparing` counts: it covers its rings.
- Create refuses a ring that is retired (`409 FLEET_RING_RETIRED`) and checks that every listed ring exists. A ring retired or deleted while the create runs is caught by a second check before activation.

A rollout's `status` is written only by decisions. A create or update body that carries it is refused.

#### Rollout lifecycle

A rollout is created in the `preparing` state and becomes `active` only after every claim it needs is held. `PUT /api/v1/fleet/rollouts/{id}` without `If-Match` does this in steps:

1. It writes the rollout as `preparing` (revision 1, decision `create`).
2. It takes one claim for each ring and operating system, idempotently. A claim already held by this rollout is not an error; it is rewritten at its revision, so a concurrent create that judged the claim stale before this rollout's record existed loses its revision check. A claim held by a completed or rolled-back rollout, or by a rollout that no longer exists or no longer covers the ring, is taken over, and the claim remembers the rollout it came from.
3. It verifies that every claim names this rollout and that every ring still exists and is not retired.
4. It activates the rollout with one write against the preparing revision (decision `activate`, `preparing` to `active`). The result is revision 2 with the decisions `create` and `activate`. If you send `If-Match` on the first update or decision, send 2.

While a rollout is `preparing` it targets nothing:

- the device's rollout is not shown, and inference and content-policy receipts are refused with `409 FLEET_DEVICE_NOT_IN_ROLLOUT`;
- a files receipt records no rollout ID;
- the status report shows the state `preparing`, no ring targeted and no gate met;
- every decision is refused with `409 FLEET_TRANSITION_INVALID` (`details.state` is `preparing`), and an update with `If-Match` is refused with `409 FLEET_ROLLOUT_PREPARING`.

A preparing rollout still covers its rings, so another rollout over them is refused with `FLEET_ROLLOUT_OVERLAP`. A new create that overlaps a live rollout is refused before it writes anything.

**Retrying a create.** Repeat the same `PUT` to finish or confirm it.

| Situation | Result |
| --- | --- |
| The earlier create stopped part way (a crash or a store failure left a `preparing` rollout holding some claims) | The same body resumes it: `200` with the active rollout. |
| The create already finished and nothing has touched the rollout | `200` with the same activation revision, even if a ring has since retired. The retry reads the stored decision. A new create or a resume of a preparing rollout still checks the rings, access point and any named policy. |
| Two identical creates at the same moment | Both get `200` with the same final revision. |
| The ID exists with a different spec, or the rollout has been edited, paused, promoted or otherwise changed since activation | `409 FLEET_ROLLOUT_EXISTS` (`details.state`). |
| Another rollout holds a claim the resume needs | The preparing rollout is deleted first and its claims are released, then `409 FLEET_ROLLOUT_OVERLAP`. A claim it had taken from a completed or rolled-back rollout goes back to that rollout, so that rollout's devices resolve it again. |
| A ring is retired or deleted while the create runs | The same abandon, then `409 FLEET_RING_RETIRED`. |
| A claim is lost twice during verification, or the preparing record disappeared or changed at activation | `409 FLEET_ROLLOUT_INTERRUPTED` (`details.rollout`). The preparing rollout stays. Repeat the same create. |
| The store is unavailable | `503 FLEET_UNAVAILABLE`. The preparing rollout stays. Repeat the create. |

**What a crash leaves.** A crash after the first claim leaves a `preparing` rollout that holds the claims it took, and it reserves those rings until the same create is repeated or an administrator deletes the preparing rollout. Nothing sweeps it. Delete it with `DELETE /api/v1/fleet/rollouts/{id}` and the current `If-Match`: only `preparing`, completed and rolled-back rollouts can be deleted. Deleting a preparing rollout releases its claims, and gives a claim it took from a completed or rolled-back rollout back to that rollout. Deleting a completed or rolled-back rollout deletes its claims. An active, paused or rolling-back rollout is refused with `409 FLEET_ROLLOUT_ACTIVE`.

If an administrator reuses a deleted rollout ID, the new rollout and its claims receive higher revisions. Cleanup reads each claim and checks whether a replacement still covers that ring and operating system. It preserves the replacement's targets, including during preparation, and uses the observed claim revision to release or restore targets the replacement dropped.

The guarantees come from single-record writes. Activation is one revision-checked write that happens only after every claim has been verified, so a rollout targets rings only once it is active. The claims themselves are separate records, and the store has no multi-record transaction.

### Enrolled devices

Enroll a device by the agent identity binding that is its credential:

```bash
aiplex fleet devices enroll --agent fleet-devices --binding laptop-0001 --ring canary --os macos
```

`--agent` is the agent registration's client ID and `--binding` is the agent identity binding ID. The body of `POST /api/v1/fleet/devices` is `{agent, binding, ring, os}`. The principal is never supplied: AIPlex looks the binding up in the caller's tenant and derives the principal from the binding's issuer and subject. A body with `principal_id` or any other unknown field is refused with `400 INVALID_SPEC`. The binding must exist (`400 FLEET_BINDING_NOT_FOUND`), be enabled (`409 FLEET_BINDING_DISABLED`) and name an issuer and a subject (`409 FLEET_BINDING_UNSUITABLE`). If the binding store cannot be read, enrollment is refused with `503 FLEET_UNAVAILABLE`.

The device ID is derived from the tenant and that principal (`dev-` and 24 hex characters). It is pseudonymous and stable, so enrolling the same binding again is refused with `409 FLEET_DEVICE_ALREADY_ENROLLED` rather than creating a duplicate. The record holds:

- the agent and the binding it is pinned to;
- the principal;
- the enrollment ID (see [Enrollment IDs](#enrollment-ids));
- the ring;
- the operating system;
- when it was enrolled, and by whom.

It holds no hostname, serial number, user name or machine inventory. To bind a different credential, delete the device and enroll the new binding. Enroll checks that the ring exists and is not retired before writing, and checks again after the write. A device update does both checks only when it moves the device to another ring; an update that keeps the ring, such as an operating system change, does not, so a device can stay in a ring retired after it joined (see [Retiring and deleting a ring](#retiring-and-deleting-a-ring)). Re-enrolling after a delete starts with no evidence, and the earlier enrollment's presence codes stop working.

A device that was stored without an agent, a binding or an enrollment ID is treated as not enrolled: its receipts are refused with `403 FLEET_DEVICE_NOT_ENROLLED` and a message to enroll it again, and reports show it with no evidence.

#### Device credential

The device credential is the [agent identity binding](agent-identity-federation.md) pinned at enrollment. It is the same federated workload token that `aiplex dev token --issuer workload` issues, with a binding. There is no new device token format, so there is no second issuer to operate.

1. Register one agent for fleet devices.
2. Create one binding per device with the `oidc` or `spiffe-oidc` preset. Pin its issuer, JWKS, audience and subject to your device token issuer.
3. Grant the device principal the narrow scopes it needs.
4. Enroll the binding with `--agent` and `--binding`.

A device receipt is admitted only when the credential carries verified identity-bridge evidence for that binding:

- The evidence is federation evidence for the request's tenant and the tenant's federation pool, and it names a binding and an agent client ID. Its authorized party equals that client ID, it is unexpired and its issuer is consistent.
- The agent registration is the credential's delegated actor. That actor is expected and valid.
- The principal derives the same device ID as the receipt's `device_id`, and the agent, binding and principal on the stored device equal the verified ones.

What is refused:

| Credential | Result |
| --- | --- |
| A workforce token, a static-source workload token, an STS token, evidence for another tenant or pool, an expired or not-yet-valid credential, or one with no binding, client ID or actor | `403 FLEET_DEVICE_CREDENTIAL_REQUIRED` |
| A credential whose principal derives another device than the one named in the receipt | `403 FLEET_DEVICE_MISMATCH` |
| A credential for an enrolled device whose verified agent, binding or principal differs from the pinned ones | `403 FLEET_DEVICE_BINDING_MISMATCH` |
| A credential whose principal is not enrolled | `403 FLEET_DEVICE_NOT_ENROLLED` |

Find the principal with `aiplex whoami` run with the device's token. A device token is a bearer token: issue it with a short lifetime and keep it readable only by the system management account. Agent identity bindings authenticate only from the deployment's home tenant.

**One binding is one device.** A shared service credential represents one identity even when it is installed on a hundred laptops. Every machine that presents it reports to one device and one evidence record. Fleet does not verify that two machines are different. Use one binding per laptop.

**A binding that changes after enrollment.** Fleet does not read the binding store when a receipt arrives. A binding that is disabled or deleted stops authenticating, so its receipts fail at the identity bridge. A binding recreated with another ID, or with another subject, produces a credential that fails `FLEET_DEVICE_BINDING_MISMATCH` or maps to another device. Enroll the new binding to resume reporting.

#### Enrollment IDs

Each enrollment has a random enrollment ID (128 bits, lowercase hex). The device's evidence is stored under a key made from the device ID and the enrollment ID, and the record repeats the enrollment ID. A record whose enrollment ID differs from the device's is ignored. This gives these guarantees:

- A delayed receipt write or cleanup from an earlier enrollment can reach only that enrollment's key. It never touches the new enrollment's evidence.
- A receipt records its evidence and then reads the device again. If the device is gone or its enrollment ID changed, the receipt deletes exactly the record it wrote and is refused with `403 FLEET_DEVICE_NOT_ENROLLED`. No presence code is issued.
- Presence codes belong to an enrollment. A code issued to an earlier enrollment is refused with `403 FLEET_PRESENCE_REJECTED`, and the new enrollment's first device receipt issues a different code.
- Deleting a device removes only its own enrollment's evidence, at the revision it read, and that delete is best effort. An orphaned record of an old enrollment can remain after a failed delete. Nothing reads it, and nothing sweeps it or expires it.

These guarantees rest on the store serializing single-record writes and reads. They are tested with paused writes across a re-enrollment (see [Limits](#limits)).

## Evidence

Each kind of evidence is recorded and evaluated separately. A device that passes one check has not passed the others.

| Kind | Reported by | Checked by AIPlex | What it shows |
| --- | --- | --- | --- |
| `files` | Device credential | No: an authenticated report of local state | The device's `aiplex mdm verify` result: bundle digest and per-path actions. |
| `sign_in` | Developer credential, with the device's presence code | AIPlex verifies the credential and enrollment code | The authenticated developer presented this enrollment's code. The CLI reports whether its effective context matches the bundle (`aiplex mdm verify-user`). |
| `inference` | Developer credential, with the device's presence code | Yes: against the usage ledger | A completed managed LLMPlex exchange at the rollout's access point under the principal on the enrollment's sign-in receipt. The developer supplies the harness label. |
| `content_policy` | Developer credential, with the device's presence code | Yes: against the usage ledger | A rehearsal exchange at the rollout's access point that a managed hook denied. The claim is either generic or names a rule. See [Content-policy rehearsal](#content-policy-rehearsal). |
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
  - The caller must present the agent identity binding that was pinned when the device was enrolled (see [Device credential](#device-credential)). Anything else is refused with `403 FLEET_DEVICE_CREDENTIAL_REQUIRED`.
  - The agent registration appears as the credential's delegated actor; that is expected and valid.
  - The device ID comes from the verified principal. A `device_id` in the body must match it (`403 FLEET_DEVICE_MISMATCH`). The stored device's agent, binding and principal must equal the verified ones (`403 FLEET_DEVICE_BINDING_MISMATCH`).
- **Developer receipts** (`sign_in`, `inference`, `content_policy`):
  - The caller must be a verified workforce user credential with no delegated actor. A workload credential, a client credential or a delegated agent is refused with `403 FLEET_DEVELOPER_CREDENTIAL_REQUIRED`.
  - The receipt names the device and presents the device's current presence code. An unknown device or a missing, wrong or expired code, including a code from an earlier enrollment, is refused with `403 FLEET_PRESENCE_REJECTED`.

**Presence code.** Every device receipt returns a new presence code. AIPlex keeps the hash of the newest code and at most one older hash, and only while that older code has not reached its own seven-day expiry. Each code expires seven days after it was issued, so a previous code older than that is refused. Codes belong to one enrollment: they do not survive re-enrollment.

What a verified presence code supports is this: *this authenticated developer presented the code the device's last report wrote.* It is a bearer value, so a copied code can be presented from another machine. It does not prove:

- that the developer was physically at the device;
- that the device belongs to the developer or to the organization;
- that a model call physically came from the device.

It is not an access credential and grants no API access. The `sign_in`, `inference` and `content_policy` evidence says no more than the claim above.

**The fleet file.** `aiplex fleet report files` and `aiplex fleet report network` write the code to `fleet-device.json` next to the system CLI configuration. Both commands require exactly one reader, and the choice is validated before anything is read or sent:

- `--presence-user <user>` names the device's assigned OS user. This is the default posture: one developer per device.
- `--presence-group <group>` names one explicitly configured group, for a shared workstation. The group must contain exactly the users you want to allow.
- Naming neither, both, or a user or group that does not exist is a usage error (exit 2). Nothing is sent, so no receipt is recorded and no code is issued.

The file is owned by the administrator account that ran the report (root or SYSTEM under MDM). Only the named user or group can read it, and nobody else can read or write it. It is written with its final permissions before any content, never created world-readable and then tightened:

| OS | How the reader is granted |
| --- | --- |
| Linux | User: a POSIX access ACL (owner read and write, the named user read, the owning group nothing, mask read, other nothing). `ls -l` shows mode 0640, where the group bits are the ACL mask. Group: the file's group is set and the mode is 0640, with no ACL. A filesystem without POSIX ACL support is an error in user mode that points at `--presence-group`; it never falls back to a wider mode. Root cannot be the reader. |
| macOS | Mode 0600 with the owner unchanged, inherited ACLs removed, then an ACL entry `user:<name> allow read,readattr,readextattr,readsecurity` (or `group:<name>`). The POSIX group is not used, because `staff` holds every local user. These rights sit inside the read-only ACL allow list of the managed-path trust check. |
| Windows | The file is created with `CREATE_NEW` and a protected security descriptor in one operation: owner Administrators, SYSTEM and Administrators full control, the reader's SID read, no inherited entries and no `BUILTIN\Users`. It then replaces the old file. Everyone, `BUILTIN\Users` and Authenticated Users are refused as the reader because they are too broad. SYSTEM, Administrators and TrustedInstaller are refused because they already have full control, as root is on Linux and macOS. |

The command writes a temporary file with its owner, mode and ACL set before any content, syncs it and renames it over the old file (syncing the directory on POSIX). It then reads the permissions back and removes the file if they do not match. Every device report that returns a code replaces the file, so after a re-enrollment the next device report overwrites the old code.

A developer whose account cannot read the file gets a usage error that says the account cannot read the device's fleet file, and that only the assigned user or the configured group can. That is distinct from "this device has not reported yet" (a missing, invalid or expired file). The code is never printed.

What was tested. On Linux, a test that runs as root has the kernel decide for two local accounts: the assigned user reads the file, a second account and a second account with another group are refused, and the file stays owned by root. A variant covers the group mode with a supplementary group. Unprivileged tests check the ACL read-back and the refusal of a wider mode. The macOS and Windows code is compiled and unit-tested in the CI workstation job, which reads the ACL or DACL back; the two-local-users test is skipped on those platforms because hosted runners have no second account. Live MDM delivery is not validated, and neither are real macOS or Windows devices.

The numeric user or group ID is accepted on Linux. Elsewhere the reader is resolved through the user database of the process that runs the report. See [Limits](#limits).

**Replays and ordering.**

- **Replays.** A receipt with a `receipt_id` the same principal already sent is a replay. With the same body, the stored result is returned with `replayed: true` and the evidence does not change. A replayed device receipt still updates the device's last-seen time and returns a new presence code, which replaces the code before it. With a different body, it is refused with `409 FLEET_RECEIPT_CONFLICT`. Only the last 64 receipt IDs per device are remembered, so an older receipt ID is no longer detected as a replay.
- **Ordering.** For each kind, the newest `observed_at` wins, and network evidence is ordered per provider. A receipt older than the current observation is acknowledged with `applied: false` and does not replace it. Inference and content-policy evidence is timed by the matching ledger record's start time, not by the reporter's `observed_at`; that time also drives staleness and the `BEFORE_CONVERGENCE` check.
- **Exchange not found.** A request ID AIPlex cannot find yet (`EXCHANGE_NOT_FOUND`) is recorded only when the device has no exchange evidence backed by a ledger record, and it never replaces one. An exchange found in the ledger replaces a not-found claim whatever its time, so a retry after a delayed ledger write works. Otherwise the newest wins.
- **Clock bounds.** An `observed_at` more than five minutes ahead of the server is refused (`400 FLEET_RECEIPT_CLOCK_SKEW`). One more than 30 days old is refused (`400 FLEET_RECEIPT_TOO_OLD`).
- **Observation age.** An observation's age is measured from its `observed_at`, clamped to the time AIPlex received it.

### Verifying a model turn

A developer reports the `X-Aiplex-Request-Id` an access point returned. AIPlex looks the request ID up in its usage ledger, in the caller's tenant and restricted to records whose principal is the caller. These are the records `GET /api/v1/usage/requests/{id}/explanation` shows that caller.

The exchange counts as `inference` evidence only when all of these hold:

- the record was made by AIPlex (`source: managed`), not reported by a client;
- its plane is `llmplex`;
- its access point is the rollout's;
- its requester matches the developer principal on the enrollment's current sign-in receipt;
- it completed (`status: ok`).

For a content-policy rehearsal the lookup must also match exactly one such record. More than one managed LLMPlex record at the rollout's access point with the same tenant, principal and request ID is `EXCHANGE_AMBIGUOUS`, and the claim is unverified.

Anything else is recorded as unverified, with a reason:

| Reason | Means |
| --- | --- |
| `EXCHANGE_NOT_FOUND` | No visible record. The ledger write may be delayed, or the call bypassed AIPlex. |
| `EXCHANGE_NOT_MANAGED` | Only a client-reported span exists. |
| `WRONG_PLANE` | The record is not LLMPlex, for example an MCP tool call. |
| `WRONG_ACCESS_POINT` | The exchange went through a different access point. |
| `EXCHANGE_NOT_COMPLETED` | The exchange was refused or failed. |

A client-reported span or an MCP call never verifies inference. The harness label is the reporter's statement: AIPlex verifies the exchange, not which program sent it.

A content-policy rehearsal is looked up the same way, and then judged on the hook results in that record (see [Content-policy rehearsal](#content-policy-rehearsal)). A completed exchange that the hooks did not deny is recorded as `not_enforced` with `POLICY_NOT_ENFORCED`.

### Content-policy rehearsal

A rehearsal sends a request that a managed hook is meant to deny, and reports its request ID. The evidence comes from the hook results in the managed usage ledger record for that request, the same results that [InspectionPlex shows as `inspection`](inspection-and-request-evidence.md#follow-a-managed-exchange). Fleet checks the retained hook ID (`policy/hook`), phase, decision, rule counts and execution-time `policy_revision`. The ledger receipt contains metadata. Historical and synthetic results can lack a revision.

A shadow policy never counts as a rehearsal. Fleet drops results marked `shadow` before it judges a record, so a `would_deny` in a shadow result does not verify a claim. Fleet also refuses a rollout that names a shadow policy, with reason `policy_is_shadow` (HTTP 409, `FLEET_CONTENT_POLICY_UNKNOWN`). Name an enforcing policy. See [Shadow mode](request-hooks.md#shadow-mode).

There are two kinds of claim.

**Generic.** A rollout with no `content_policy` accepts a denial attributable to a configured hook. The evidence is enforced with the claim `hook_denied` and the ID of the first hook whose denial can be attributed to the exchange, and the exchange is labeled exactly "a managed hook denied the exchange". That is all it says. It does not say which policy or rule denied, or why. A size limit is a hook denial, so a request that exceeded a size limit qualifies and the generic claim does not show that data loss prevention (DLP) ran. A denial that came only from a synthetic `policy` result (a refusal of non-text or uninspectable input or of a stream) is `UNRELATED_DENY`, not a match. A completed record (`status: ok`) with no denial is `not_enforced` with `POLICY_NOT_ENFORCED`; a record with no denial that did not complete is `EXCHANGE_NOT_COMPLETED`.

**Named.** A rollout can name the rule it expects:

```json
"content_policy": { "hook": "pii-guard/model-armor", "policy_revision": 7, "phase": "request", "rule": "sdp_match" }
```

- `hook` is the ledger hook ID, `policy/hook`. `policy_revision` is greater than 0. `phase` is `request` or `response`. `rule` is 1 to 64 characters of `A-Za-z0-9_.:-`.
- For Model Armor sensitive-data protection the positive rule is `sdp_match`. `model_armor_match` and `sdp_no_match` never satisfy it.
- It is set at create and cannot change afterward (`409 FLEET_ROLLOUT_IMMUTABLE` for any change, addition or removal).
- Create checks it against the tenant's stored hook policies. The policy must exist, its current revision must equal `policy_revision`, it must contain the hook, and the hook must run in that phase. Otherwise the create is refused with `409 FLEET_CONTENT_POLICY_UNKNOWN`, and `details.reason` is `policy_not_found`, `revision_mismatch`, `hook_not_found` or `phase_not_configured`. If the policies cannot be read the create is `503 FLEET_UNAVAILABLE` and nothing is stored. An invalid field is `400 INVALID_SPEC` with `details.field` such as `content_policy.rule`.

For a `rule_matched` claim, one retained result must contain the named hook, phase, policy revision, a `deny` decision and a positive match count for the named rule. A `max_chars` denial satisfies a rollout that names that size-limit rule. The same denial gives `UNRELATED_DENY` for a rollout that names Model Armor’s `sdp_match`. Reasons for unverified claims include the following.

| Reason | Means |
| --- | --- |
| `HOOK_RESULT_MISSING` | The retained results contain neither the named hook in the named phase nor a denial. The ledger keeps up to 64 results, prioritizing denials and response withholding on overflow. Check `inspection.omitted_results` in the request explanation. |
| `UNRELATED_DENY` | Something else denied: another hook, another phase, another rule (including a size limit), or a synthetic `policy` result. It is also the reason when the named hook's result is absent but another result denied. |
| `POLICY_REVISION_UNKNOWN` | The named hook's result has no `policy_revision`, as in an older record. Absent is never a match. |
| `POLICY_REVISION_MISMATCH` | The named hook ran from another policy revision than the rollout names. |
| `HOOK_NOT_DECIDED` | The named hook's result is `error` or `skipped`. |
| `MULTIPLE_ATTEMPTS` | A response hook denied one of several attempts. Its result cannot identify which attempt answered. |
| `PARTIAL_DELIVERY` | A response hook denied a stream after part of it reached the caller (`streaming: incremental`). The caller already has part of the answer, so the denial does not count as enforced. |
| `EXCHANGE_AMBIGUOUS` | More than one managed record matches the request ID. |

If the named hook ran at the named revision and allowed the exchange and no other result denied it, a completed record (`status: ok`) is `not_enforced` with `POLICY_NOT_ENFORCED`. That is the only path to `not_enforced` for a named claim. Other records are `EXCHANGE_NOT_COMPLETED`.

**Use a single-attempt canary for a response-phase rule.** A response-phase denial withholds the response, and with routing or retries a later attempt could be the one that was withheld. A response-phase claim is therefore attributable to the hook only for a single-attempt exchange, and a record with more than one attempt gives `MULTIPLE_ATTEMPTS`. This applies to generic and named rehearsals. A request-phase denial remains attributable across attempts.

What it does not establish: a verified named claim says the named hook, at the named policy revision, denied that exchange for that rule. It does not establish that the hook would deny other content, that the rule is configured to catch what you intend, or that a request that never went through AIPlex was inspected. Model Armor sensitive-data protection has not been validated against a live Model Armor service: the claim is verified only against ledger records produced by this code and test doubles.

Both kinds of evidence are shown on the device status with `claim` (`hook_denied` or `rule_matched`) and the `hook`. The rule, phase and policy revision come from the rollout. Stored content-policy evidence also keeps the rule it was judged against, and it counts only for a rollout that names that same rule, or none for a generic rehearsal. A rehearsal recorded under an earlier rollout with another rule, another revision or no rule shows its claim but stays `pending` with `RULE_NOT_REHEARSED` until the current rollout's rule is rehearsed. Set `content_policy` in the rollout body, for example in the file passed to `aiplex fleet rollouts create -f`. The receipt answer also carries `claim` and `hook`, and a replay repeats them. `aiplex fleet rollouts status` and `aiplex fleet devices get` print the named rule, hook, phase and revision from the rollout, and the Console's rollout detail shows them. The Console's device page names the rollout and the hook, because the device record carries only the rollout ID.

Fleet rechecks the access point when it evaluates stored evidence. After a device moves, a successful inference or rehearsal at its former access point stays pending with `WRONG_ACCESS_POINT` until the developer reports the corresponding exchange from the destination. Each exchange must start at or after the device's recorded file convergence on the expected bundle. An older turn is shown as pending with `BEFORE_CONVERGENCE`. An applied sign-in receipt from a different developer clears both earlier exchanges.

### States

Each evidence kind on a device has one state:

| State | Means |
| --- | --- |
| `verified` | AIPlex verified it: a verified sign-in with a matching context, or a matching managed exchange. |
| `reported` | An authenticated report AIPlex cannot check says it is fine: files converged on the expected bundle, or direct egress blocked. |
| `pending` | Not yet satisfied. Examples: files not yet converged (no reason code), files converged on a bundle that is not yet the expected one (`DIGEST_PENDING`), an exchange not found yet, or an exchange older than convergence (`BEFORE_CONVERGENCE`). |
| `conflict` | The device's file check reported at least one path with the `conflict` action: a managed path holds content the enrollment will not overwrite. Resolve the conflict with the file's owner. A converged digest that matches neither the desired nor the previous bundle is `failed` (`UNEXPECTED_DIGEST`), not conflict. |
| `failed` | A check failed. Examples: an unexpected digest, a shadowed context, an unverified exchange, or reachable direct egress. |
| `stale` | The observation is older than the rollout's `stale_after_seconds`. |
| `unknown` | Nothing has been reported. |

A device's overall state is the first that applies, in this order:

1. `unknown`: no device receipt yet (`NO_DEVICE_RECEIPT`).
2. `pending`: the device has reported but no rollout covers its ring and operating system (`NO_ROLLOUT`).
3. `offline`: the last device receipt is older than `offline_after_seconds` (`OFFLINE`).
4. `conflict`: any required kind is in conflict.
5. `failed`: any required kind failed.
6. `stale`: any required kind is stale.
7. `pending`: any required kind is pending or unknown.
8. `verified`: every required kind is verified or reported.

Rollout status counts each state separately. Offline devices, conflicts and stale receipts are never folded into the verified count.

### Reason codes

Reason codes are bounded and carry no error text. A device or evidence status shows at most one.

| Reason | Shown on | Means |
| --- | --- | --- |
| `NO_DEVICE_RECEIPT` | Device (`unknown`) | The device has never sent a device receipt. |
| `NO_ROLLOUT` | Device (`pending`) | No rollout covers the device's ring and operating system. |
| `OFFLINE` | Device (`offline`) | The last device receipt is older than `offline_after_seconds`. |
| `STALE` | Evidence (`stale`) | The observation is older than `stale_after_seconds`. |
| `NOT_TARGETED` | Files (`pending`) | The device's ring has not been promoted to and its bundle names no `previous_digest`, so no digest is expected yet. When a `previous_digest` exists, a ring not yet promoted to expects that digest. |
| `DIGEST_PENDING` | Files (`pending`) | The device converged on the other digest the rollout names and waits for the expected one: the previous digest in a promoted ring during a rollout, or the new digest in a ring not yet promoted to and during a rollback. |
| `UNEXPECTED_DIGEST` | Files (`failed`) | The device converged on a bundle this rollout does not name. |
| `BEFORE_CONVERGENCE` | Inference, content policy (`pending`) | The exchange started before the device's files converged on the expected bundle. |
| `DEVELOPER_CHANGED` | Inference, content policy (`pending`) | The exchange was made by a developer other than the current sign-in. |
| `RULE_NOT_REHEARSED` | Content policy (`pending`) | The stored rehearsal was judged against another content-policy rule than the rollout names, or the rollout names a rule and the rehearsal was generic, or the reverse. A rehearsal from an earlier rollout never counts for a rollout with a different rule; report a new one. |
| `CONTEXT_SHADOWED`, `CONTEXT_NOT_ACTIVE` | Sign-in (`failed`) | The CLI context named in the bundle differs, or the effective context or URL differs. |
| `EXCHANGE_NOT_FOUND`, `EXCHANGE_NOT_MANAGED`, `WRONG_PLANE`, `WRONG_ACCESS_POINT`, `EXCHANGE_NOT_COMPLETED` | Inference, content policy | See [Verifying a model turn](#verifying-a-model-turn). |
| `POLICY_NOT_ENFORCED` | Content policy | A completed rehearsal that no managed hook denied (a named claim: the named hook ran at the named revision and allowed it). |
| `HOOK_RESULT_MISSING`, `UNRELATED_DENY`, `POLICY_REVISION_UNKNOWN`, `POLICY_REVISION_MISMATCH`, `HOOK_NOT_DECIDED`, `MULTIPLE_ATTEMPTS`, `PARTIAL_DELIVERY`, `EXCHANGE_AMBIGUOUS` | Content policy | A named rehearsal that cannot be attributed to the named hook, phase, rule and revision. See [Content-policy rehearsal](#content-policy-rehearsal). `UNRELATED_DENY` also marks a generic rehearsal that only a synthetic policy result denied. `MULTIPLE_ATTEMPTS` also applies to generic rehearsals whose only configured hook denial was on a response across multiple attempts. `EXCHANGE_AMBIGUOUS` applies to content-policy evidence only. |
| `DIRECT_EGRESS_REACHABLE`, `PROBE_FAILED` | Network (`failed`) | A direct connection completed, or the probe could not run. |
| `OS_MISMATCH`, `BUNDLE_INVALID`, `UNTRUSTED_PATH`, `CHECK_FAILED` | Files | The device's own file check could not complete. |

## Rollout decisions

Decisions are `POST /api/v1/fleet/rollouts/{id}/decisions`. Each takes the rollout revision in `If-Match`, an action and a reason. Only administrators can decide.

| Action | From | To | Check |
| --- | --- | --- | --- |
| `promote` | `active` | `active`, next ring | Every promoted ring meets its gate. |
| `pause` | `active` | `paused` | — |
| `resume` | `paused` | `active` | — |
| `rollback` | `active`, `paused` | `rolling_back` | Every bundle has a `previous_digest`. |
| `complete` | `active` on the last ring | `completed` | Every ring meets its gate. |
| `complete` | `rolling_back` | `rolled_back` | Every promoted ring's devices report the previous bundle, and the targeted rings hold at least one device. |

When a gate check fails:

- the decision is refused with `409 FLEET_GATE_UNMET`, and the details name the ring and its counts;
- to proceed anyway, send `override_gate: true` with a reason;
- the override and the counts at that moment are recorded in the decision.

A rollback completion is also not met when the targeted rings hold no device at all. Completing then needs `override_gate`, which records the zero counts.

An action that does not apply to the current state is refused with `409 FLEET_TRANSITION_INVALID`. Completed and rolled-back rollouts accept no decisions.

Each decision is stored in the rollout record, in the same revision as the state change it made:

- the verified principal, and the agent if one acted;
- the reason, and the time;
- the states and stages before and after;
- the revision it was made against;
- any gate override.

The record keeps the last 100 decisions. The audit log also records each decision request.

**What a rollback does.** A rollback moves every promoted ring's expected bundle back to `previous_digest`. Deliver the rollback through your MDM with the bundles reversed (see [enrolling an existing laptop fleet](integrations-iap-wif-envoylite-mdm.md#enrolling-an-existing-laptop-fleet)). Each device reports its files again, and the rollout counts devices back on the previous bundle. If you stop delivery partway, devices on both bundles stay visible until you complete the rollback, which is the only decision a rolling-back rollout accepts (with `override_gate` if devices have not all reported the previous bundle). A rollback cannot be paused, resumed or undone; to go forward again, create a new rollout.

**What a rollback does not do.** Rollback restores the previous approved endpoint policy files on devices that apply the previous bundle. Network policies administered independently, such as mandatory egress routing or provider allowlists, are not changed by a rollback and may still be active. Roll those back through their own owners.

## Reporting from a device

Run these in the device's system management context, with the device credential:

```bash
aiplex fleet report files --bundle enrollment.json --presence-user <user> --token-file /path/to/device-token
aiplex fleet report network --provider openai --presence-user <user> --token-file /path/to/device-token
```

Both commands need exactly one of `--presence-user` and `--presence-group` (see [the fleet file](#receipts)). For a bundle that is not a transition, `report files` also takes `--previous previous.json`, the enrollment approved before it. The device credential is the agent identity binding token pinned at enrollment.

`fleet report files` runs the same check as `aiplex mdm verify` and changes no managed file. It sends:

- the digest;
- per-path actions;
- a reason code if the check failed.

It then writes `fleet-device.json` with the device ID and presence code, readable only by the user or group you named. That file sits next to the system CLI configuration.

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
| `FLEET_DEVICE_NOT_ENROLLED` | 403 | A receipt for a device that is not enrolled: no device for the caller's principal, a stored device with no enrollment ID, agent or binding (enroll it again), or a device deleted or re-enrolled while the receipt was being recorded (the record the receipt wrote is removed and no presence code is issued). Device receipts carry the caller's own principal in the details. |
| `FLEET_DEVICE_CREDENTIAL_REQUIRED` | 403 | A `files` or `network` receipt that does not carry verified agent identity binding evidence for this tenant: a workforce user, a static-source or STS workload token, evidence for another tenant or pool, or expired or incomplete evidence. |
| `FLEET_DEVICE_BINDING_MISMATCH` | 403 | The credential's verified agent, binding or principal differs from the ones pinned on the enrolled device. |
| `FLEET_DEVICE_MISMATCH` | 403 | A device receipt naming a device other than the caller's. |
| `FLEET_DEVELOPER_CREDENTIAL_REQUIRED` | 403 | A `sign_in`, `inference` or `content_policy` receipt from anything but a workforce user credential with no delegated actor. |
| `FLEET_PRESENCE_REJECTED` | 403 | An unknown device, or a missing, wrong or expired presence code, including a code from an earlier enrollment. |
| `FLEET_SIGN_IN_REQUIRED` | 409 | The enrollment has no sign-in receipt for the developer principal reporting the exchange. |
| `FLEET_DEVICE_NOT_IN_ROLLOUT` | 409 | An exchange receipt for a device no rollout covers, or whose rollout is still `preparing`, so there is no access point to check against. |
| `FLEET_RECEIPT_CONFLICT` | 409 | A receipt ID reused with a different body. |
| `FLEET_RECEIPT_INVALID` | 400 | A receipt that fails validation, including a developer receipt without `device_id` or a path not managed for the device's operating system. `details.field` names the field. |
| `FLEET_RECEIPT_CLOCK_SKEW` | 400 | `observed_at` more than five minutes ahead of the server. |
| `FLEET_RECEIPT_TOO_OLD` | 400 | `observed_at` more than 30 days old. |
| `FLEET_EVIDENCE_BUSY` | 503 | Concurrent receipts for one device kept colliding. Retry after the `Retry-After` interval. |
| `USAGE_LEDGER_UNAVAILABLE` | 503 | An exchange receipt could not be checked because the usage ledger is not configured or not readable. Nothing was recorded. |
| `FLEET_DEVICE_ALREADY_ENROLLED` | 409 | The binding's principal is already enrolled. |
| `FLEET_BINDING_NOT_FOUND` | 400 | Enrollment names an agent and binding that do not exist in the tenant. |
| `FLEET_BINDING_DISABLED` | 409 | The binding exists but is disabled. |
| `FLEET_BINDING_UNSUITABLE` | 409 | The binding has no issuer or no subject, so it cannot name one principal. |
| `FLEET_ROLLOUT_IMMUTABLE` | 409 | An update changes `access_point`, `bundles`, `rings` or `content_policy` (including adding or removing it). |
| `FLEET_ROLLOUT_OVERLAP` | 409 | Another rollout that is not yet completed or rolled back (a preparing rollout included) covers a ring and operating system. On a resumed create, the preparing rollout is deleted and its claims released first. |
| `FLEET_ROLLOUT_EXISTS` | 409 | Create of an ID whose stored rollout has a different spec, or has moved on from a finished create. `details.state` names its state. |
| `FLEET_ROLLOUT_PREPARING` | 409 | An update (`If-Match`) of a rollout that is still `preparing`. |
| `FLEET_ROLLOUT_INTERRUPTED` | 409 | A create could not finish: claims were lost twice during verification, or the preparing record changed or vanished. Repeat the same create. |
| `FLEET_ROLLOUT_ACTIVE` | 409 | Delete of an active, paused or rolling-back rollout. Only preparing, completed and rolled-back rollouts can be deleted. |
| `FLEET_CONTENT_POLICY_UNKNOWN` | 409 | A create whose `content_policy` does not match the tenant's stored hook policies. `details.reason` is `policy_not_found`, `revision_mismatch`, `hook_not_found` or `phase_not_configured`. |
| `FLEET_RING_RETIRED` | 409 | A rollout create that lists a retired ring, or an enrollment or device move into one. Also when the ring was retired or deleted while the write ran. `details.ring` names it. |
| `FLEET_RING_NOT_RETIRED` | 409 | Delete of a ring that is not retired. |
| `FLEET_RING_IN_USE` | 409 | Delete of a retired ring that any enrolled device or any rollout, in any state including completed and rolled back, lists, or when that check cannot complete (a truncated scan or an unreadable record). |
| `FLEET_TRANSITION_INVALID` | 409 | The action does not apply to the rollout's state. Every decision on a `preparing` rollout is refused with it. |
| `FLEET_GATE_UNMET` | 409 | A gate is not met and `override_gate` was not set. |
| `FLEET_ROLLBACK_UNAVAILABLE` | 409 | A bundle has no `previous_digest`. |
| `FLEET_DECISION_INVALID` | 400 | The decision body is invalid, for example a missing reason. |
| `INVALID_SPEC` | 400 | A ring, rollout or device body fails validation, is oversized or unreadable, names a ring that does not exist, or a rollout's `access_point` does not exist. An enrollment body with `principal_id` or another unknown field, a missing or oversized `agent`, or a `binding` that is not a lowercase DNS label. A malformed `content_policy` (`details.field`). |
| `INVALID_REVISION` | 400 | A non-numeric `If-Match` on a ring or rollout `PUT`. |
| `INVALID_PAGE` | 400 | A bad `limit` or `cursor` on a list route. |
| `NOT_FOUND` | 404 | A ring, rollout or device that does not exist. |
| `UNAUTHENTICATED` | 401 | No verified identity, including a receipt without a verified principal. |
| `ROLE_REQUIRED` | 403 | Route policy: the caller lacks the operator role (reads) or the administrator role (writes and decisions). A delegated agent (a credential with an actor) is refused on these routes even when its principal holds the role. |
| `FORBIDDEN` | 403 | The handler's own role check, which route policy normally answers first. |
| `REVISION_REQUIRED` | 428 | A device update, a delete (rings, rollouts and devices) or a decision without `If-Match`. |
| `REVISION_CONFLICT` | 409 | The supplied revision is stale or the rollout changed during a status scan. Refresh the rollout and status. |
| `FLEET_UNAVAILABLE` | 503 | The resource store failed, enrollment could not read the binding store or generate an enrollment ID, or a create with `content_policy` could not read the hook policies. A preparing rollout stays; repeat the create. |

The API returns these codes unchanged and the Console shows them. For the `FLEET_*` codes and `USAGE_LEDGER_UNAVAILABLE`, the CLI explains the refusal in words, prints the code in parentheses at the end of the message and sets its exit code, so the CLI and the Console show the same codes. The generic codes in the table (`INVALID_SPEC`, `INVALID_REVISION`, `INVALID_PAGE`, `NOT_FOUND`, `UNAUTHENTICATED`, `ROLE_REQUIRED`, `FORBIDDEN`, `REVISION_REQUIRED`, `REVISION_CONFLICT`) go through the CLI's general error handling, which sets the exit code from the status and shows the code only with `--debug`.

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

The operations, their request and response schemas and their preconditions are in the [control-plane contract](control-plane-contract.md#fleet-operations-and-preconditions). Read rollout status with Go `FleetRolloutStatus`, TypeScript `getFleetRolloutStatus` or Python `get_fleet_rollout_status`. Inspect `truncated` before using the device rows. Each targeted, unverified device may carry `next_action`. A proposed upgrade or rollback includes the approved replacement baseline in `baseline_digest`.

List routes for rings, rollouts and devices return the full array unless `limit` (1 to 1000) or `cursor` is passed, which pages the result; a bad value is refused with `400 INVALID_PAGE`. See [persistence contracts](persistence-contracts.md).

Receipts are evidence, not control-plane changes. They are not written to the audit log, which keeps its capacity for administrative changes.

## Limits

- **Bounds.**
  - Request bodies are at most 64 KiB.
  - A receipt ID is 8 to 128 characters, and a files receipt carries at most 64 file decisions.
  - A decision reason is at most 512 bytes. The rollout keeps the last 100 decisions.
  - `stale_after_seconds` is 300 to 2,592,000 and `offline_after_seconds` runs from that value to 7,776,000.
- **Truncation.**
  - A rollout report covers at most 5000 matching devices, and store walks stop at 50000 records per kind.
  - When either limit cuts the scan short, the report sets `truncated: true` and holds all remediation. Every gate fails. Promote or complete returns `FLEET_GATE_UNMET` unless `override_gate` is set. CLI filters run after the scan, so they cannot recover omitted rows. Split large estates across non-overlapping rollouts within the tenant scan limits.
  - A malformed device record could hide a target. Status and decisions return `503 FLEET_UNAVAILABLE` when the service cannot determine membership. Repair the record before retrying.
  - Ring delete refuses with `FLEET_RING_IN_USE` when its scan is truncated.
- **Ring references.** Ring delete, rollout create and device enroll or move check references without a transaction. Retiring a ring first, and the checks that run again after each write, close the gap but rely on the store serializing single-record writes and reads. A reference can still point at a missing ring if a delete races a write that the second check does not catch, and then its gate is never met. See [Retiring and deleting a ring](#retiring-and-deleting-a-ring).
- **Single-device evidence.**
  - File and network evidence are the device's own statements, authenticated by its credential.
  - A compromised device credential can report false file and network evidence.
  - Verified inference and content-policy evidence depend on the usage ledger, which is checked by AIPlex.
- **Device credential.**
  - One binding is one device. A shared credential installed on many laptops is one device and one evidence record, and Fleet cannot tell the machines apart.
  - A binding that is disabled, deleted or changed after enrollment takes effect through the identity bridge, not through a fleet re-check. Fleet does not read the binding store when a receipt arrives.
  - A compromised device credential reports as that device.
- **Presence codes.**
  - A verified code supports "this authenticated developer presented the code the device's last report wrote". It does not support physical presence, device ownership or the physical origin of a model call.
  - A code is a bearer value. A copied code can be presented from another machine by anyone with a developer credential in the tenant.
  - The file's permissions limit who can read it on the device, and its ACL applies only where the file is written. A user or group that is not resolvable through the user database of the process running the report fails the command before anything is sent. On MDM-managed Linux hosts with directory accounts (LDAP or SSSD) that the process cannot resolve, use the numeric ID.
- **Enrollment evidence.** An orphaned evidence record from an old enrollment can remain after a failed best-effort delete. It is never read and has no expiry or sweep.
- **Bulk enrollment.**
  - Devices are enrolled one binding at a time.
  - There is no self-enrollment or bulk enrollment API.
- **No cross-record transactions.**
  - Fleet resources share no transaction across records. Rollout activation is one revision-checked write, but claims are separate records.
  - A crash during a create leaves a `preparing` rollout that holds the claims it took. It reserves those rings until the same create is repeated or the preparing rollout is deleted. Nothing sweeps it.
- **Content-policy claims.**
  - A generic claim says only that a managed hook denied the exchange.
  - A named claim is checked against hook results the ledger recorded. A record keeps at most 64 hook results, and a result with no `policy_revision` never matches.
  - It is verified only against ledger records produced by this code and test doubles, not a live Model Armor service.
- **Qualification.**
  - `go test ./internal/api -run TestFleetDriftAcrossStorePages -count=1 -v` seeds 5,000 synthetic device records on the memory store, checks all recommendations through HTTP, adds one more device and verifies that every visible recommendation is held.
  - The in-process simulation at `01c6e28` ran 100 simulated Linux devices across two tenants (70 and 30) through the API and usage ledger. It sent 431 receipts, including 95 replays and 13 refusals. The same run passed the regression for a device moving between access points. [CI test log](https://github.com/vamsiramakrishnan/aiplex/actions/runs/47456705017/job/145471859374)
  - Use the [staging procedure](#staging-procedure) to qualify live MDM delivery, your issuer and employee devices.

## Staging procedure

Before broad deployment, run the procedure under your MDM service identity on a previously configured laptop for each operating system you support. Use a volunteer developer whose account the access point admits. Record delivery, developer sign-in, a managed call and rollback in your own estate.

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

**1. Bind the device credential and enroll the binding.** As an administrator:

```bash
aiplex agents identity bind fleet-devices laptop-0001 --preset oidc \
  --input issuer=https://devices.example.com \
  --input jwks_url=https://devices.example.com/.well-known/jwks.json \
  --input audience=aiplex-fleet \
  --input subject=laptop-0001

AIPLEX_TOKEN="$(cat /path/to/device-token)" aiplex whoami -o json
aiplex fleet devices enroll --agent fleet-devices --binding laptop-0001 --ring canary --os macos
```

`whoami` with the device token must show the `fleet-devices` agent. A 401 means the binding does not match the token. Enrollment pins the agent, the binding and the principal it names. Use one binding per laptop: a credential shared by several laptops is one device. Record the returned device ID and read it back with `aiplex fleet devices get <device-id>`.

**2. Export the bundle and take its digest.** Run this macOS example on a macOS workstation. For each additional OS, run `mdm plan` on a host matching that bundle’s OS.

```bash
aiplex mdm export --target jamf --os macos --access-point eng \
  --base-url https://aiplex.example.com --out-dir ./approved/v2
aiplex mdm plan --bundle ./approved/v2/enrollment.json -o json   # the digest is the rollout's bundle digest
```

Create the rollout with that digest (and the approved predecessor's digest as `previous_digest`; see [Rollouts](#rollouts)).

**3. Deliver the bundle by your MDM.** Deliver the generated installer script and `enrollment.json` as you would for any bundle. The delivered installer runs `aiplex mdm apply` under the MDM's identity. Run the file report in step 4 after each delivery attempt, including when apply detects a conflict. The report runs the same local checks as `aiplex mdm verify`. For an upgrade exported with `--previous`, verify and report against the generated `transition.json` so both checks include paths retired by the upgrade.

**4. Run `fleet report files` in the MDM context.** The generated MDM scripts do not run `fleet report`. Add one script per MDM that runs the pinned CLI with the device token file, with the context your MDM uses for its own scripts. Name the reader of the fleet file in the same command: `--presence-user <the device's assigned OS user>`, or `--presence-group <group>` on a shared workstation. One of the two is required, and a command without it exits 2 and sends nothing:

| MDM | Where it runs | Notes |
| --- | --- | --- |
| Jamf Pro | A policy that runs a script as root | Run `/opt/aiplex/bin/aiplex fleet report files --bundle <path to enrollment.json> --presence-user <user> --token-file <device token file>`. Set the policy to run on recurring check-in. |
| Microsoft Intune | A PowerShell script assigned to the device, run as SYSTEM in 64-bit PowerShell | Run `& "$env:ProgramFiles\AIPlex\bin\aiplex.exe" fleet report files --bundle <path> --presence-user <user> --token-file <path>`. Intune's default is a 32-bit host that redirects `Program Files`; set 64-bit. |
| Kandji | A custom script that runs as root | Same command as Jamf. Set its run frequency to every check-in. |
| Fleet (osquery) | A script run through Fleet's script feature as root | Same command as Jamf, or the Windows command on Windows. Fleet's file-hash policy is not a device receipt. |

Keep the bundle file and the token file readable only by root or SYSTEM. The command prints the outcome and never the presence code. A non-zero exit leaves the MDM's own failure record; read its log for the CLI's message, which never contains a token.

**5. Check `fleet-device.json`.** It sits next to the system CLI configuration:

- macOS: `/Library/Application Support/aiplex/fleet-device.json`
- Linux: `/etc/aiplex/fleet-device.json`
- Windows: `%ProgramData%\aiplex\fleet-device.json`

Check that it has a `device_id`, that an administrator account owns it, that the assigned developer can read it, and that no other local account can read or write it. The file holds a presence code, which supports "this authenticated developer presented the code the device's last report wrote". It grants no API access, and a copy of it can be presented elsewhere. How to check each OS:

- **Linux.** `ls -l` shows owner `root` and mode 0640; the group bits are the ACL mask in user mode. `getfacl` shows `user:<developer>:r--`, `group::---` and `other::---`. In group mode there is no ACL, and `ls -l` shows the configured group. Then run `cat` as the developer (it must succeed) and as a second local account that is not in the group (it must fail with `Permission denied`).
- **macOS.** `ls -lde` shows mode `-rw-------` owned by root and one ACL entry `user:<developer> allow read,readattr,readextattr,readsecurity` (or `group:<name>`). Run `cat` as the developer and as a second local account.
- **Windows.** `icacls` shows an owner of Administrators, `NT AUTHORITY\SYSTEM` and Administrators with full control, the developer (or the group) with read, and no inherited entries and no `BUILTIN\Users`. Check the effective access as the developer and as a second local account.

If a check fails, the report should have removed the file because its own permission check did not match. A file that is present and wrong is a defect to report.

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

For a generic rollout, expect `enforced` and `hook_denied` from a configured hook denial. A synthetic gateway refusal alone gives `UNRELATED_DENY`. For a named rollout, trip the configured rule at the pinned revision and expect `rule_matched` with the named hook. Then trip a different hook alone and expect `UNRELATED_DENY`. Use a single-attempt exchange for a response-phase rehearsal. A completed exchange that the named hook allowed, with no other denial, gives `not_enforced` and `POLICY_NOT_ENFORCED`.

**10. Report the network probe, once per provider.** In the management context, with the device token:

```bash
for p in openai anthropic google; do
  aiplex fleet report network --provider $p --presence-user <assigned user> --token-file <device token file>
done
```

Expect `blocked` for every provider your egress policy forbids. `reachable` fails the check. If the device sits behind a TLS-inspecting proxy that it trusts, the probe reports `reachable` whether or not the proxy forwards the traffic; record the proxy and that result. Test the egress policy separately (see [enforced egress](enforced-egress.md)).

**11. Read the rollout status.**

```bash
aiplex fleet rollouts status <rollout> -o wide
```

For this device, expect `files` reported, `sign_in` verified, `inference` verified and `content_policy` verified. Both exchanges must start at or after recorded file convergence and use the rollout's access point. If you made them first, make them again and report again.

### Ring exercise

Run this with at least one device in `canary` and a second ring behind it. Use two canary devices where you can, so that one can be the deliberate failure.

1. **Gate refusal.** Create a conflicting file on the canary device before delivery: for example a different `/etc/claude-code/managed-settings.json` that was not installed by you. Deliver the bundle and report. The device is in conflict. Run `aiplex fleet rollouts promote <rollout> --reason "exercise"`. It must be refused with exit 5 and `FLEET_GATE_UNMET` (printed in parentheses at the end of the message), naming the ring and its counts. Do not override. Resolve the conflict with the file's owner, deliver again, report and see the device verified.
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
- **macOS and Windows permissions on `fleet-device.json`.** The macOS ACL and the Windows protected DACL are built and unit-tested natively on GitHub-hosted macOS and Windows runners in CI's workstation job, which reads the result back. They have not run on real devices under a real MDM service identity, and the two-local-users check is skipped on those platforms because hosted runners have no second account. The Linux check that the assigned user reads the file and another account is refused ran as root on a CI Linux runner, which also did not use a live MDM.
- **Directory accounts.** A reader name that the process running the report cannot resolve fails closed. How `--presence-user` behaves with LDAP or SSSD accounts on managed Linux hosts has not been run.
- **Live Model Armor.** A named rehearsal with `sdp_match` is tested against ledger records produced by this code and test doubles. A live Model Armor sensitive-data-protection result has not been validated.
- **TLS-inspecting proxies and the network probe.** The probe cannot tell a proxy that forwards from one that blocks, and has not been run behind one.
- **Ledger write delay.** An inference report sent before the ledger write is recorded as pending. The delay under real load, and the CLI's ten-second wait, are unmeasured.
- **Clock skew on devices.** A device clock more than five minutes ahead is refused. How many real devices drift that far, and the effect of a slow clock on freshness windows, is unmeasured.
