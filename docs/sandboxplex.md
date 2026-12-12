# Limit concurrent sandboxes with SandboxPlex

Use SandboxPlex when several runners share a compute budget. For example, give
one tenant two slots, four CPUs and 8 GiB across all active reservations.
A third job waits for capacity or receives a refusal from its scheduler.
An idle sandbox still occupies capacity. Model requests have independent
[QuotaPlex limits](quotaplex-core.md).

AIPlex records the reservation. The scheduler creates and destroys the runtime.
AIPlex needs no cluster credentials, terminal access or workspace contents.
For model routing alone, start with [Branchyard](branchyard.md).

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
  "max_per_actor": 1,
  "max_cpu_millis": 4000,
  "max_memory_mib": 8192,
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

Choose a concurrency limit from 1 to 256 and a maximum lifetime from one
second to seven days. The optional per-actor limit cannot exceed the tenant
limit. A renewal measures the requested duration from now and must extend the
deadline within the maximum total lifetime measured from the original reservation.
A delegated reservation uses the same actor, provider, image and egress policy
as its parent. Cancelling a parent also requests cancellation of its children.
Each child needs its own termination evidence before its capacity returns.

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

[Branchyard's managed container guide](https://github.com/vamsiramakrishnan/branchyard/blob/main/docs/sandboxplex.md)
covers the host settings. Give the scheduler a verified operator identity on one tenant
and keep its credential outside the guest. Use a token file that the host can
refresh before expiry. The development identity is only for local tests. Reserve administrative access for
policy changes and reconciliation. A trusted scheduler is responsible for the
truth of its runtime reports. AIPlex cannot independently observe Docker.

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
An unknown outcome keeps capacity reserved. Omitted measurements mean
unknown usage. Compute limits do not establish actual provider charges.
