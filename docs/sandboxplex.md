# Limit concurrent sandboxes with SandboxPlex

Use SandboxPlex when several runners share a compute budget. For example, give
one tenant two slots, four CPUs, 8 GiB of memory and 512 MiB of scratch storage
across all outstanding reservations.
A third job waits for capacity or receives a refusal from its scheduler.
An idle sandbox still occupies capacity. Model requests have independent
[QuotaPlex limits](quotaplex-core.md).

AIPlex records the reservation. The scheduler creates and destroys the runtime.
AIPlex needs no cluster credentials, terminal access or workspace contents.
For model routing alone, start with [Branchyard](branchyard.md).

See the [package compatibility results](https://github.com/vamsiramakrishnan/branchyard/blob/main/docs/status.md) before mixing versions. Check the exact versions tested. A source build or a later release needs its own qualification.

## Try a policy locally

Use a fresh local context. This exercise changes the local development tenant.
It launches no container and sends no model requests. On a shared installation,
have an administrator review the tenant and policy first.

```bash
aiplex dev --detach --no-console
cat >policy.json <<'JSON'
{
  "providers": ["container"],
  "max_concurrent": 2,
  "max_per_actor": 2,
  "max_cpu_millis": 4000,
  "max_memory_mib": 8192,
  "max_storage_mib": 512,
  "max_lifetime_seconds": 900
}
JSON
aiplex sandboxes policy apply -f policy.json --expected-revision 0
aiplex sandboxes policy get
```

Revision zero creates a policy. For changes use the revision you just read.
If the revision has changed, review the newer policy before retrying.
The actor is the authenticated scheduler principal. A fleet using a single
service account shares a single actor limit. Use separate principals when
you need separate limits. Optional `image_digests` and `egress_digests`
allow-lists restrict the exact approved content and network policy.
For a Kubernetes Agent Sandbox runner, use `"providers": ["agent-sandbox"]`
and change `provider` in the request below to match. Branchyard requires a
positive storage reservation for managed Kubernetes runs. List both providers
only if they may share this tenant's capacity.

Choose a concurrency limit from 1 to 256 and a maximum lifetime from one
second to seven days. The optional per-actor limit cannot exceed the tenant
limit. A renewal measures the requested duration from now and must extend the
deadline within the maximum total lifetime measured from the original reservation.

## Set a storage budget

Set `max_storage_mib` to the total concurrent storage budget in MiB. Every
admission and reservation must specify a positive integer `storage_mib`.
Both values must be at most 2^40. AIPlex checks the sum again on activation
and renewal. It counts expired, canceling and uncertain holds until it
records evidence of teardown. Reducing a limit blocks new work and extensions
that exceed it. Existing workloads still need a scheduler to stop them.

Leave both storage fields unset for the legacy Docker profile. A positive
request requires a budget. While a hold from the previous mode remains,
even a request matching the new policy can receive HTTP 429. A successful
policy change alone does not establish that the fleet has drained.

The scheduler enforces the storage limit on its chosen runtime. Check the
provider's storage class, mount and eviction rules independently. AIPlex
never turns the reserved MiB into `storage_bytes_seconds` or a charge.
Omit that receipt field unless the scheduler measured usage.

## Upgrade and roll back SandboxPlex

**Retire AIPlex 1.1 policy writers before enabling storage.** The 1.1 CLI
and Python SDK omit `max_storage_mib` when reading a 1.2 policy. If an
administrator edits another limit and writes that copy back, the 1.2 API
accepts the current revision and removes the cap. Branchyard 0.8 also
ignores the runner storage setting on an uncapped pool.

1. Pause new admissions, delegation and policy automation. Keep cleanup
   available at the original API origin with the same scheduler identity.
   Upgrade every API replica, CLI and policy writer to AIPlex 1.2 and every
   scheduler to Branchyard 0.9. Leave storage and generation pins off
   during the rollout.
2. For each affected tenant, use `aiplex whoami -o json` to verify admin
   access. Require an empty `leases` array from `aiplex sandboxes list -o json`.
   Verify teardown for each parent and child, including expired and uncertain
   holds. A successful cleanup command alone does not prove that capacity returned.
3. Start from `aiplex sandboxes policy get -o json`, retain restrictions,
   set the cap and apply with the reviewed revision. Read the policy back
   before setting runner storage. Verify one canary reservation and receipt
   before reopening admissions.

For rollback, drain again on 1.2 and 0.9. Save the full 1.2 receipts.
Retire managed Kubernetes placements and unset the runner storage setting.
Use a 1.2 writer to set `max_storage_mib` to zero. Verify the new revision,
an absent or zero cap and no outstanding holds for every affected tenant.
Keep Branchyard 0.8 writers out of 0.9 managed yards. Use fresh yards for 0.8.

A 1.1 replica can start but return HTTP 503 `SANDBOX_UNAVAILABLE` when a
budget, a metered hold or a generation pin remains. Restore 1.2 on the
same store and inspect the pool. If 1.2 also fails, investigate storage.
Never edit the stored capacity record to force a downgrade.

See the [cross-release tests and read-only preflight](https://github.com/vamsiramakrishnan/branchyard/tree/main/tools/sandboxplex_compat)
for the Linux package matrix, interrupted transitions and rollback procedure.

## Check a request without taking a slot

```bash
cat >request.json <<'JSON'
{
  "attempt_id": "build-42",
  "provider": "container",
  "image_digest": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  "egress_digest": "sha256:140bedbf9c3f6d56a9846d2ba7088798683f4da0c248231336e6a05679e4fdfe",
  "cpu_millis": 1000,
  "memory_mib": 1024,
  "storage_mib": 256,
  "lifetime_seconds": 300
}
JSON
aiplex sandboxes admit -f request.json
aiplex sandboxes list
```

The image digest is illustrative. The egress digest identifies the bytes
`none`. Admission previews a decision. The list should remain empty on this
fresh tenant. Only a successful reservation holds capacity. Stop the disposable
stack with `aiplex dev stop` after testing.

## Connect a scheduler

[Branchyard's managed sandbox guide](https://github.com/vamsiramakrishnan/branchyard/blob/main/docs/sandboxplex.md)
covers the host settings. On a compatible runner, set
`BRANCHYARD_SANDBOXPLEX_STORAGE_MIB=256` for a 256 MiB reservation per
sandbox under the example policy. Docker scratch mounts use memory. Leave
room in the memory limit for the harness and its processes.
Give the scheduler a verified operator identity on one tenant
and keep its credential outside the guest. Use a token file that the host can
refresh before expiry. The development identity is only for local tests. Reserve administrative access for
policy changes and reconciliation. A trusted scheduler is responsible for the
truth of its runtime reports. AIPlex cannot independently observe Docker or Kubernetes.

The HTTP API is under `/api/v1/sandboxes`. The scheduler must preserve the
attempt ID across retries and use a new ID for each new attempt.

| Operation | When to use it |
| --- | --- |
| POST `/admit` | Preview a request without holding capacity. |
| POST `/reserve` | Submit the same fields to hold capacity before launch. Persist the lease ID, generation and deadline. |
| POST `/activate` | Bind the lease to the verified runtime ID before starting work. |
| POST `/renew` | Request an extension before expiry. Use the returned generation on later writes. |
| POST `/cancel` | Ask to stop work. The scheduler must still terminate the runtime. |
| POST `/settle` | Submit an idempotent receipt after verifying termination or a known failure to launch. Report uncertainty as `unknown`. |
| POST `/reconcile` | Resolve uncertain state using independently verified termination evidence. |

## Delegate a reservation

After activating the parent, read its `id`, `generation` and `expires_at`.
Use a fresh attempt ID and the same scheduler principal, provider, image
digest and egress digest. Include `parent_id` and the current positive
`parent_generation` in the child's admission and reservation. Use the
child's own ID and generation for its subsequent operations.

For example, a parent holding 256 MiB of scratch space can delegate one
256 MiB child under the policy above. Both count against the tenant's
512 MiB and occupy both slots. Direct children together must fit within
their parent's CPU, memory and storage. Choose a duration that fits the
parent's **remaining** lifetime. Give teardown time to finish.

An old parent generation is refused. A parent cannot renew while a pinned
child is reserved or active. Renew the parent first, then create children.
Older clients may omit `parent_generation` and use the active parent by
ID. Replaying an attempt with a different pin or storage amount conflicts.
When the parent cancels or settles, AIPlex marks its runnable descendants
as canceling in the same transaction. The scheduler must terminate each
runtime. Every child needs its own receipt before its capacity returns.

Use `aiplex sandboxes list -o wide` to find parent IDs and inspect a child
with `aiplex sandboxes get LEASE_ID -o json`. If admission fails, check
the policy and parent on HTTP 403, the current generation and outstanding
children on 409, and all outstanding reservations on 429. An administrator
can see holds belonging to other scheduler principals.

## When a slot appears stuck

1. Run `aiplex sandboxes list` and `aiplex sandboxes get LEASE_ID`. Match the
   attempt and runtime IDs with the scheduler's records.
2. Inspect the runtime on the owning host. An expired deadline or failed
   network request cannot establish termination. If the runtime still exists,
   stop and remove it through its owner before releasing capacity.
3. Once you have proof, put the lease ID, current generation and receipt in
   a file as below. Replace every example value. Use the same receipt ID
   when retrying the same operation.

```json
{
  "id": "LEASE_ID",
  "generation": 1,
  "receipt": {
    "id": "PROOF_ID",
    "runtime_id": "RUNTIME_ID",
    "outcome": "destroyed"
  }
}
```

An administrator can submit `aiplex sandboxes reconcile -f receipt.json --yes`
and re-read the lease. Keep the provider's evidence with the incident.
If the reply is lost, retry the same operation with the same lease ID, generation
and complete receipt. An exact match returns the stored decision without
changing capacity or usage, even if the receiving replica’s clock lags behind
the reservation. A new receipt must still pass the generation and time checks.

An unknown outcome keeps capacity reserved. Omitted measurements mean
unknown usage. Compute limits do not establish actual provider charges.
