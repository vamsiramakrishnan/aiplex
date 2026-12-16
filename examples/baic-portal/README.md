# Pause one developer’s BAIC calls

Keep USD accounting in your portal. When it flags a user, set that principal’s request limit to zero on a dedicated AIPlex budget. Release the hold after the portal authorizes a reset. Other budgets, counters and users stay in effect.

This limits new admissions after detection and propagation. Previously admitted calls can still spend. Keep a durable backstop and budget for that exposure.

## Set up once

Use [enforced egress](../../docs/enforced-egress.md) with fail-closed routing. Bind the trusted caller identity to the account being charged. AIPlex cannot infer that binding from the forwarded Google token. Use the **exact verified AIPlex principal ID** from admission records. Reject client-supplied identity headers and block direct access.

In the intended tenant, have an administrator create an independent budget. The example adds a real limit of 10,000 requests per principal per UTC day. Size it for your workload.

```sh
aiplex budgets create baic-portal --partition per_principal \
  --unit requests --amount 10000 --window day --access-point agy \
  --provider google-businessaicode --model-prefix gemini- --model-prefix claude-
```

Only those case-sensitive model prefixes on that provider and access point match. Verify each model and alias before rollout. If you change selectors, change `MEMBERS` too. Reserve this budget for the adapter. Top-ups can raise a zero limit. The adapter refuses foreign adjustments and never edits other budgets.

## Limit the worker to this budget

Give the worker its own verified identity. An administrator can save the following binding as
`portal.yaml` and run `aiplex iam role-bindings apply -f portal.yaml`. Replace the issuer, pool,
group and `acme` with the worker’s real values. Use a dedicated group with no other privileged roles.

```yaml
id: baic-portal-worker
provider: https://idp.example.com
pool_id: workload
group: quota-portal-workers
role: budget_adjuster
scopes:
  - aiplex:budget:adjust:acme:baic-portal
```

[Budget adjusters](../../docs/authorization.md#budget-adjusters) can manage adjustments for
every principal on the named budget. The scope checks the tenant selected by the verified
identity. Confirm the worker can read `baic-portal` and gets `403` when it reads another
budget’s definition. Keep portal approval and generation checks in the worker.

## Preview and apply

Run from the repository root with Python 3.10+ and the [SDK dependencies](../../sdk/python/README.md). Pin `AIPLEX_URL` to the approved HTTPS endpoint and `PORTAL_TENANT` to its tenant ID. Inject the worker’s `AIPLEX_TOKEN` from a secret store. Allow only authenticated portal decisions, fix the budget and endpoint in deployment, and restrict worker egress to GET on this budget and GET/PUT on its adjustments. Never pass the token to developers or the portal UI.

```sh
export PYTHONPATH=sdk/python/src
python3 examples/baic-portal/portal.py block corp:alex 37
# Apply only if the preview reported adjustment revision 0 (first write).
python3 examples/baic-portal/portal.py block corp:alex 37 --apply-at-revision 0

# After an authorized reset, preview and use the returned revision, here 1.
python3 examples/baic-portal/portal.py release corp:alex 37
python3 examples/baic-portal/portal.py release corp:alex 37 --apply-at-revision 1
```

Omit `--apply-at-revision` for a read-only preview. The portal assigns each new hold a strictly increasing positive integer per tenant and principal, here `37`. Persist this number and release only that hold. Identical retries return `unchanged`. Release expires the override and retains the number to reject delayed events. Never delete this record. On conflict or timeout, re-read the portal decision and preview again. Never retry a stale release with a newer revision. The revision guards the adjustment only. Freeze budget edits during use.

## Verify enforcement on every replica

In v1.3.1 a replica can cache an adjustment or its absence for five seconds. In this checkout, when the tenant has a Business AI Code spend policy, BAIC admissions read matching partitioned budget and override-group adjustments directly from the shared store. This includes control calls if their selectors match. The example's model prefixes keep model-less configuration calls outside the hold. The budget definition still uses its normal cache. Confirm the budget is active on each replica before enabling the portal.

Allow for an extra registry read per matching partitioned budget and another per override group. The registry must provide read-after-write consistency. A failed adjustment read refuses admission. Keep the registry highly available and upgrade every replica before relying on this behavior. Without a spend policy the standard cache still applies.

A saved decision confirms storage. Test unary and streaming generation on every replica, another user, configuration calls, registry failure and recovery. Measure end-to-end delay before choosing a spend buffer.

## Offline tests

The Python tests exercise the SDK against a mock HTTP store, including a release racing a newer hold. The Go test runs the egress handler with a simulated second replica, stale cache entries and a registry outage. Neither test needs provider credentials.

```sh
PYTHONPATH=sdk/python/src python3 -B -m unittest discover -s examples/baic-portal -v
go test ./internal/api -run '^TestBAICSpendReadsCommittedAdjustmentsAcrossReplicas$' -count=1
```
