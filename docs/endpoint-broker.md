# Verify the app before it spends a dollar

A developer signs in on an enrolled laptop. An approved Linux app can send a Business AI Code request. Another program using the same credentials must fail before AIPlex reserves money or contacts the provider.

**Pilot for cooperating Linux clients.** The approved executable must submit the request itself over a local socket. Stock Antigravity has no verified integration here. A wrapper, an MCP server or a proxy setting cannot establish which program initiated a request. For a fleet running unmodified clients, start with [USD limits and the portal block switch](business-ai-code-spend.md). Both work independently of process verification.

## Download the pilot tools

Choose the `aiplex-broker` Linux archive for amd64 or arm64 from the
[AIPlex release](https://github.com/vamsiramakrishnan/aiplex/releases). Verify
the archive against the signed `checksums.txt` before extraction. Install
`aiplex-broker` on the workstation. Run `aiplex-broker-enroll` only on the
trusted administrator system. Keep the ordinary AIPlex CLI and API on the
same release. The default installer does not activate a privileged service.

## Try it without a cloud account

Use Linux 6.5 or newer, Go 1.26.12 or newer and the source tree. These checks use temporary keys, child processes, local TLS servers, SQLite and simulated Google services.

```sh
make build-broker qualify-broker
go test -v ./internal/api -run '^TestBAICDeviceForward' -count=1
```

The egress test admits one synthetic generation, settles it once, rejects a replay and denies a fresh request after budget exhaustion. The managed test exercises a signed access-point request over TLS. See [qualification status](project-status.md) before designing a pilot.

## Where each decision happens

| Decision | Owner | Evidence |
| --- | --- | --- |
| Who may use this key? | Enrollment job | An administrator approves the device key, tenant, user and Fleet enrollment. Cloud KMS signs the assignment at issuance and renewal. |
| Which app sent this request? | Linux broker | The kernel identifies the sender. The broker checks the assigned UID and executable digest, then signs and forwards one request. The app never receives an assertion to reuse. |
| Is the caller still authorized? | AIPlex API | The API verifies both signatures, compares the independently authenticated identity, reads the active Fleet enrollment and claims the nonce in the shared database. |
| Can this call spend money? | QuotaPlex | Normal grants, model policy, admission, reservation and settlement still apply. A valid device proof grants no additional budget. |

The KMS key stays off the request path. The broker never needs Google Cloud IAM privileges. In native egress mode it forwards the caller's existing bearer token through your trusted ingress. The private ingress, identity service and broker can see sensitive data. Keep assertions, tokens, prompts, responses and raw URLs out of access logs, traces and crash dumps.

## 1. Reserve a pilot route

Verification covers every protected Business AI Code route served by an enabled API deployment. Use a separate, access-controlled pilot deployment. Prevent pilot identities from using unprotected routes or calling the provider directly. Keep the production quota policy in place.

Choose one route per broker policy.

- **Native egress.** Set `forward.origin` to your private TLS ingress. The broker verifies its certificate against that hostname and sends the provider's HTTP `Host`. Preserve that Host, method, raw target, body, Authorization and assertion through to Envoy. Use the [EnvoyLite mutual TLS listener](egress-identity.md#connect-a-managed-broker-directly) or terminate TLS at a trusted private ingress and isolate the internal hop. The default listener accepts plaintext. The general AIPlex access-point HTTPRoute cannot serve this role. Match the proxy ID and optional access point to the actual evaluation. Configure the [identity service](egress-identity.md) and strip the proof before provider dispatch.
- **Managed access point.** Replace the whole `forward` object with `{"channel":"managed","origin":"https://api.example.com","access_point":"ide"}`. Use the caller's AIPlex sign-in and send the request to that exact origin under `/ap/ide/`. Review backend credentials and enterprise client policies separately.

For both paths, prohibit redirects, automatic retries, body transformations and query rewriting. Match timeout and size limits end to end. The local protocol accepts one HTTP/1.1 request up to 128 KiB including headers, a GET without a body or a JSON POST. Responses can stream. The broker allows five seconds for the peer exchange and ten minutes for forwarding. Within the ten minutes it sets no limit on the wait for the response headers. Qualify large prompts and long streams before rollout.

## 2. Assign one laptop and one developer

Start with the [three example files and systemd units](../examples/process-broker/). Replace every placeholder. The example uses mutual TLS and requires live Fleet membership.

1. Use your existing [Fleet rollout](fleet-rollouts.md) and MDM to enroll the laptop. Verify its machine identity and the assigned developer independently. Copy the device record's `spec.id` and `spec.enrollment_id` into [assignment.json](../examples/process-broker/assignment.json). Set the tenant and the human's canonical AIPlex principal. Include `actor_id` only when the authenticated identity supplies one.
2. Provision a unique P-256 key in a [dedicated device signing service](../pkg/processproof/agentkey/README.md). Verify its origin, protection and proof of possession before approving its public key. AIPlex cannot attest hardware protection. Never sign an assignment submitted directly by a workstation.
3. Follow [Cloud KMS enrollment](../cmd/aiplex-broker-enroll/README.md) to export the issuer pin and issue a one-hour credential. Run the administrator job with Workload Identity Federation for GKE or another approved ADC identity. Only that job needs signing permission. Deliver the resulting credential through MDM as `/etc/aiplex/device.jwt`.
4. Verify the vendor signature on the approved package during intake. Record its canonical signer and the lowercase SHA-256 of the installed executable in both [broker.json](../examples/process-broker/broker.json) and [verifier.json](../examples/process-broker/verifier.json). Both files also need the same issuer pin, key ID, audience and issuer. The broker measures the running file. It relies on the administrator's signer-to-digest mapping.

## 3. Configure the Linux host

Integrate the [Go HTTP transport or packet protocol](../pkg/processproof/linuxpeer/README.md) into the approved application. Set `uid` to its assigned, non-root Unix user. Give only that account access to the `aiplex-clients` group on this machine. The example supports one configured assignment per socket.

Install the broker as `/usr/local/libexec/aiplex-broker`. Protect all paths with root ownership, no symlinks and no group or world writes. Use mode 0600 for the enrollment and transport private key. The latter must be separate from the device signing key. Supply both mTLS files together. Omit both only if the ingress uses another approved client authentication mechanism. Omitting `ca_file` selects system trust.

```sh
sudo /usr/local/libexec/aiplex-broker -config /etc/aiplex/broker.json -check
sudo install -m 0644 examples/process-broker/aiplex-broker.socket \
  examples/process-broker/aiplex-broker@.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now aiplex-broker.socket
```

The preflight checks local policy, enrollment, TLS material and a device signature without contacting an upstream. Each connection starts a fresh service and rereads policy. The unit limits concurrent connections to 32 and needs privileged procfs access in the same PID, mount and user namespaces as the caller. Review the capabilities and local process protections before deployment. A compromised root, injected code or an untrusted plugin in an approved process can defeat the trust assumption. macOS and Windows need their own OS adapters.

## 4. Enable the verifier on GKE

Configure [shared replay storage](process-replay.md) before opening the route. For Firestore Native, use the same project and database on every replica and configure expiry on `aiplex_nonces.expires_at`. Include one Fleet read and one successful nonce write in the capacity estimate for each admitted proof. Cloud SQL for PostgreSQL uses the additive nonce migration.

Mount the public verifier policy using the [GKE chart settings](kubernetes.md#require-an-approved-antigravity-process-on-gke). Confirm every API replica loads it. An older chart can silently ignore an unknown value. Inspect the rendered mount and environment, then prove an unsigned request fails on each replica. Keep clocks synchronized across the enrollment job, devices and API.

## 5. Prove the policy with a mock upstream

| Test | Required result |
| --- | --- |
| Approved app, matching user and available budget | One dispatch, one settlement, no process header at the provider |
| Unapproved executable or different local UID | Local refusal before upstream contact |
| Wrong authenticated user, changed body or target, expired credential, or same proof on another replica | HTTP 403 before reservation or dispatch |
| Delete the Fleet enrollment and enroll the same machine again | Old credential fails on a fresh request. A newly issued assignment works. |
| Block access to the replay or Fleet store | HTTP 503 on the affected check. No alternate route. |
| Exhaust the developer budget | A fresh, otherwise valid request returns HTTP 429 |
| Interrupt a stream | Inspect the ledger and reconcile uncertain usage before retrying |

Use the API's [error codes](business-ai-code-process-verification.md) for diagnosis. The broker removes upstream error bodies. A local disconnect can indicate peer denial. Check the service journal, UID, namespaces, kernel support, executable hash and signing socket. For an intermittent 403, check clock offset and compare the issuer pin, current Fleet enrollment, authenticated subject and exact request target. Never log the assertion itself.

## Renew, revoke or roll back

- **Renew** before expiry with staggered scheduling. Recheck assignments, install the new credential atomically and run `-check`. A KMS outage blocks renewal. Existing valid credentials work until expiry or revocation.
- **Revoke one laptop** by removing its required Fleet enrollment. New admission checks reject the old credential even after re-enrollment. Already admitted requests may finish. For an emergency denylist, add its device ID to `revoked_devices` and roll the verifier across every replica. Block ingress during that rollout if immediate coverage is required.
- **Rotate an issuer or build** by distributing both approved pins or digests first. Switch issuance or binaries, then retire the old value once outstanding credentials or requests expire. For compromise, close ingress and remove the affected trust immediately.
- **Roll back** with protected traffic paused. Drain requests, reconcile open holds and restore a previously verified combination of client, broker, API and verifier. Follow the [90-second replay transition](process-replay.md#switch-formats-or-roll-back) before switching stores or formats. Keep traffic closed if the old version cannot enforce the policy. Verify one allowed and one denied request per replica before resuming.
